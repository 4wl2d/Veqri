package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech"
)

// world plays every part that voice talks to and writes down what happened.
type world struct {
	core.Bus // only what voice uses is there
	handlers map[string]core.Handler
	receive  func(core.Client, proto.AudioFrame)

	mu       sync.Mutex
	events   []string
	partials []string
	drafts   []core.Draft
	listened []uint32

	settings proto.Settings
	hear     func(ctx context.Context, pcm []int16, o speech.Options) (speech.Text, error)
	projects []proto.Project
	tasks    []proto.Task
	request  *proto.AgentRequest // open in every task
	talks    map[string]bool     // paths of views that take speech
	failAsk  error
}

func (w *world) note(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.events = append(w.events, fmt.Sprintf(format, args...))
}

func (w *world) take() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	all := strings.Join(w.events, "; ")
	w.events = nil
	return all
}

func (w *world) Handle(op string, h core.Handler)     { w.handlers[op] = h }
func (w *world) HandleOnce(op string, h core.Handler) { w.handlers[op] = h }
func (w *world) OnAudio(fn func(core.Client, proto.AudioFrame)) {
	w.receive = fn
}
func (w *world) EmitTo(device, event string, body any) {
	partial := body.(proto.SpeechPartial)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.partials = append(w.partials, fmt.Sprintf("%s %s %d: %s", device, event, partial.Stream, partial.Text))
}

type fakeSettings struct{ *world }

func (s fakeSettings) Get() proto.Settings         { return s.settings }
func (fakeSettings) Zone() *time.Location          { return time.UTC }
func (fakeSettings) OnChange(func(proto.Settings)) {}

type fakeRecognizer struct{ *world }

func (r fakeRecognizer) Transcribe(ctx context.Context, pcm []int16, o speech.Options) (speech.Text, error) {
	return r.hear(ctx, pcm, o)
}

func (r fakeRecognizer) Partial(ctx context.Context, pcm []int16, o speech.Options) (speech.Text, error) {
	return r.hear(ctx, pcm, o)
}

func (fakeRecognizer) Check() error { return nil }

type fakePlans struct {
	core.Plans
	*world
}

func (p fakePlans) Add(d core.Draft) proto.Plan {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.drafts = append(p.drafts, d)
	d.Plan.ID = fmt.Sprint("plan-", len(p.drafts))
	return d.Plan
}

type fakeTasks struct{ *world }

func (t fakeTasks) Start(context.Context, proto.TaskStart) (string, error) {
	return "", errors.New("voice starts nothing by itself")
}
func (t fakeTasks) Follow(context.Context, proto.TaskFollow) error {
	return errors.New("voice continues nothing by itself")
}
func (t fakeTasks) Cancel(_ context.Context, id string) error {
	t.note("cancel %s", id)
	return nil
}
func (t fakeTasks) Answer(_ context.Context, a proto.TaskAnswer) error {
	t.note("answer %s %s %v", a.RequestID, a.Choice, a.Answers)
	return nil
}
func (t fakeTasks) List(context.Context) ([]proto.Task, error) { return t.tasks, nil }
func (t fakeTasks) Detail(_ context.Context, id string) (proto.TaskDetail, error) {
	for _, task := range t.tasks {
		if task.ID == id {
			return proto.TaskDetail{Task: task, Request: t.request}, nil
		}
	}
	return proto.TaskDetail{}, proto.Fail(proto.NotFound, "no task")
}
func (t fakeTasks) Agents(context.Context) []proto.AgentStatus { return nil }
func (t fakeTasks) DraftStart(_ context.Context, id proto.AgentID, project, text string) (core.Draft, error) {
	if id == "" {
		id = "usual"
	}
	plan := proto.Plan{Title: string(id) + " → " + project, Text: text, Confirm: "auto", Choice: project}
	for _, p := range t.projects {
		plan.Choices = append(plan.Choices, proto.Choice{ID: p.ID, Label: p.Name})
	}
	return core.Draft{Plan: plan}, nil
}
func (t fakeTasks) DraftFollow(_ context.Context, id, text string) (core.Draft, error) {
	return core.Draft{Plan: proto.Plan{Title: "follow " + id, Text: text, Confirm: "auto"}}, nil
}

type fakeProjects struct{ *world }

var (
	weatherName = regexp.MustCompile(`(?i)[ ,]*(в проекте |в |in (the )?)?(погод[аеуы]|weather( project)?)`)
	unclearName = regexp.MustCompile(`(?i)лавк|shop`)
)

func (p fakeProjects) List(context.Context) ([]proto.Project, error) { return p.projects, nil }
func (p fakeProjects) Match(_ context.Context, spoken string) ([]proto.Project, string, bool, error) {
	if weatherName.MatchString(spoken) {
		return p.projects[:1], strings.TrimLeft(weatherName.ReplaceAllString(spoken, ""), " ,."), true, nil
	}
	if unclearName.MatchString(spoken) {
		return []proto.Project{p.projects[2], p.projects[1]}, spoken, false, nil
	}
	return nil, spoken, false, nil
}

type fakeAssistant struct{ *world }

func (a fakeAssistant) Quick(context.Context, string, string) (string, error) {
	return "", errors.New("routing needs no model")
}
func (a fakeAssistant) Ask(ctx context.Context, text string) (string, error) {
	a.note("ask %q from %s", text, core.Origin(ctx))
	return "message", a.failAsk
}

type fakeModules struct{ *world }

func (m fakeModules) Talk(_ context.Context, where proto.VoiceContext, text string) (proto.VoiceResult, bool, error) {
	if !m.talks[where.Path] {
		return proto.VoiceResult{}, false, nil
	}
	return proto.VoiceResult{Receipt: &proto.Receipt{Title: "saved in " + where.Path, Detail: text}}, true, nil
}

type fakeConversation struct{ *world }

func (c fakeConversation) Audio(f proto.AudioFrame) { c.listened = append(c.listened, f.Seq) }

func ago(d time.Duration) *time.Time {
	at := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC).Add(-d)
	return &at
}

func newWorld(t *testing.T) *world {
	w := &world{
		handlers: map[string]core.Handler{},
		settings: proto.Settings{Lang: proto.Russian, Speech: "auto", Countdown: 3},
		projects: []proto.Project{
			{ID: "weather", Name: "Погода", LastUsed: ago(48 * time.Hour)},
			{ID: "garden", Name: "garden-site", LastUsed: ago(time.Hour)},
			{ID: "shop", Name: "Лавка"},
		},
		tasks: []proto.Task{
			{ID: "t1", Agent: proto.Codex, ProjectID: "weather", Project: "Погода", CreatedAt: *ago(3 * time.Hour)},
			{ID: "t2", Agent: proto.Claude, ProjectID: "garden", Project: "garden-site", CreatedAt: *ago(2 * time.Hour)},
		},
		talks: map[string]bool{"notes": true, "maps/place": true},
	}
	w.hear = func(context.Context, []int16, speech.Options) (speech.Text, error) {
		return speech.Text{Text: "Что завтра?", Lang: "ru"}, nil
	}
	New(Options{
		Bus: w, Settings: fakeSettings{w}, Recognizer: fakeRecognizer{w}, Plans: fakePlans{world: w}, Tasks: fakeTasks{w},
		Projects: fakeProjects{w}, Assistant: fakeAssistant{w}, Modules: fakeModules{w}, Conversation: fakeConversation{w},
		Log: slog.New(slog.DiscardHandler),
	})
	return w
}

var glasses = core.Client{DeviceID: "glasses-1", Role: proto.RoleGlasses}

func (w *world) call(ctx context.Context, origin, op string, body any) (proto.VoiceResult, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return proto.VoiceResult{}, err
	}
	answer, err := w.handlers[op](core.WithOrigin(ctx, origin), glasses, data)
	result, _ := answer.(proto.VoiceResult)
	return result, err
}

// code returns the code of a failure for the client.
func code(err error) proto.Code {
	var known *proto.Error
	if errors.As(err, &known) {
		return known.Code
	}
	if err != nil {
		return "unknown: " + proto.Code(err.Error())
	}
	return ""
}
