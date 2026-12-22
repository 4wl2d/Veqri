package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

type emitted struct {
	event string
	body  any
}

type fakeBus struct {
	core.Bus // the rest is not used here
	mu       sync.Mutex
	ops      map[string]core.Handler
	load     func(context.Context, string) (any, error)
	events   []emitted
}

func (b *fakeBus) HandleOnce(op string, h core.Handler) { b.ops[op] = h }
func (b *fakeBus) Topic(_ string, load func(context.Context, string) (any, error)) {
	b.load = load
}
func (b *fakeBus) Changed(string) {}
func (b *fakeBus) Emit(role proto.Role, event string, body any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, emitted{string(role) + "/" + event, body})
}

func (b *fakeBus) emitted() []emitted {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]emitted(nil), b.events...)
}

type fakeSettings struct {
	mu     sync.Mutex
	value  proto.Settings
	change func(proto.Settings)
}

func (s *fakeSettings) Get() proto.Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value
}
func (s *fakeSettings) Zone() *time.Location             { return time.FixedZone("Europe/Moscow", 3*3600) }
func (s *fakeSettings) OnChange(fn func(proto.Settings)) { s.change = fn }
func (s *fakeSettings) setBrain(brain string) {
	s.mu.Lock()
	s.value.Brain = brain
	s.mu.Unlock()
	s.change(s.Get())
}

type fakePlans struct {
	core.Plans
	mu    sync.Mutex
	added []core.Draft
}

func (p *fakePlans) Offer(d core.Draft) proto.Plan {
	p.mu.Lock()
	defer p.mu.Unlock()
	d.Plan.ID = ids.New()
	p.added = append(p.added, d)
	return d.Plan
}

// model is an agent.Provider whose sessions answer with reply.
type model struct {
	id proto.AgentID

	mu       sync.Mutex
	reply    func(s *session, text string)
	check    error
	sessions []*session
}

func (m *model) ID() proto.AgentID { return m.id }
func (m *model) Label() string     { return string(m.id) }
func (m *model) Check(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.check
}

func (m *model) answer(reply func(s *session, text string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reply = reply
}

func (m *model) Open(ctx context.Context, o agent.Options) (agent.Session, error) {
	if o.Talk == nil || o.Dir != "" {
		return nil, errors.New("not a conversation")
	}
	s := &session{model: m, talk: *o.Talk, events: make(chan agent.Event, 100), interrupted: make(chan struct{}, 10), closed: make(chan struct{})}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions = append(m.sessions, s)
	return s, nil
}

// chats returns the sessions opened for the chat, not for quick answers.
func (m *model) chats() []*session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var found []*session
	for _, s := range m.sessions {
		if s.talk.System == chatSystem {
			found = append(found, s)
		}
	}
	return found
}

type session struct {
	model       *model
	talk        agent.Talk
	events      chan agent.Event
	interrupted chan struct{}
	closed      chan struct{}

	mu   sync.Mutex
	sent []string
	over bool
}

func (s *session) Thread() string { return "thread" }
func (s *session) Send(_ context.Context, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over {
		return errors.New("closed")
	}
	s.sent = append(s.sent, text)
	s.model.mu.Lock()
	defer s.model.mu.Unlock()
	go s.model.reply(s, text)
	return nil
}
func (s *session) Answer(_ context.Context, _, choice string, _ []proto.QuestionAnswer) error {
	s.say(agent.EventActivity, "answered "+choice)
	return nil
}
func (s *session) Interrupt(context.Context) error {
	s.interrupted <- struct{}{}
	return nil
}
func (s *session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.over {
		s.over = true
		close(s.closed)
		close(s.events)
	}
	return nil
}
func (s *session) Events() <-chan agent.Event { return s.events }

func (s *session) say(kind agent.EventKind, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.over {
		s.events <- agent.Event{Kind: kind, Text: text}
	}
}

func (s *session) questions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

// waits is a reply that says a few words and goes on until it is interrupted.
func waits(s *session, _ string) {
	s.say(agent.EventDelta, "Думаю")
	select {
	case <-s.interrupted:
		s.say(agent.EventStopped, "")
	case <-s.closed:
	}
}

// says is a reply that takes some time before its first words.
func says(text string, after time.Duration) func(*session, string) {
	return func(s *session, _ string) {
		time.Sleep(after)
		s.say(agent.EventDelta, text)
		s.say(agent.EventMessage, text)
		s.say(agent.EventDone, text)
	}
}

func asked(text string) string {
	_, rest, _ := strings.Cut(text, "<owner>\n")
	question, _, _ := strings.Cut(rest, "\n</owner>")
	return question
}

type world struct {
	t        *testing.T
	store    *store.Store
	bus      *fakeBus
	settings *fakeSettings
	plans    *fakePlans
	codex    *model
	claude   *model
	tools    []core.Tool
	heard    string
	log      *slog.Logger
	stop     func()
	*Assistant
}

// newWorld opens a world in which both models answer "Готово.", first Codex.
func newWorld(t *testing.T) *world {
	s, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return &world{
		t: t, store: s, plans: &fakePlans{},
		settings: &fakeSettings{value: proto.Settings{Lang: proto.Russian, Brain: "codex"}},
		codex:    &model{id: proto.Codex, reply: says("Готово.", 100*time.Millisecond)},
		claude:   &model{id: proto.Claude, reply: says("Готово.", 100*time.Millisecond)},
		log:      slog.New(slog.DiscardHandler),
	}
}

// run starts the core, as after every start of the program.
func (w *world) run() {
	w.bus = &fakeBus{ops: map[string]core.Handler{}}
	w.Assistant = New(Options{
		Store: w.store, Bus: w.bus, Settings: w.settings, Agents: []agent.Provider{w.codex, w.claude}, Plans: w.plans,
		Tools: func() []core.Tool { return w.tools }, Heard: func() string { return w.heard }, Log: w.log,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = w.Run(ctx)
	}()
	w.stop = sync.OnceFunc(func() {
		cancel()
		<-done
	})
	w.t.Cleanup(w.stop)
	synctest.Wait()
}

func (w *world) call(op, origin string, body any) (any, error) {
	w.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.bus.ops[op](core.WithOrigin(w.t.Context(), origin), core.Client{}, data)
}

func (w *world) ask(text string) string {
	w.t.Helper()
	answer, err := w.call("chat.send", ids.New(), proto.ChatSend{Text: text})
	if err != nil {
		w.t.Fatal(err)
	}
	return answer.(proto.MessageID).MessageID
}

func (w *world) shown() proto.Chat {
	w.t.Helper()
	chat, err := w.bus.load(w.t.Context(), topic)
	if err != nil {
		w.t.Fatal(err)
	}
	return chat.(proto.Chat)
}

// answers returns "state: text" of every answer.
func (w *world) answers() []string {
	w.t.Helper()
	var found []string
	for _, m := range w.shown().Messages {
		if m.Role == "assistant" {
			found = append(found, m.State+": "+m.Text)
		}
	}
	return found
}
