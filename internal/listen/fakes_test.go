package listen

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech"
	"github.com/veqri/veqri/internal/store"
)

type fakeBus struct {
	core.Bus
	ops  map[string]core.Handler
	load func(context.Context, string) (any, error)
}

func (b *fakeBus) HandleOnce(op string, h core.Handler) { b.ops[op] = h }
func (b *fakeBus) Topic(_ string, load func(context.Context, string) (any, error)) {
	b.load = load
}
func (b *fakeBus) Changed(string) {}

type fakeSettings struct{}

var moscow = time.FixedZone("Europe/Moscow", 3*3600)

func (fakeSettings) Get() proto.Settings {
	return proto.Settings{Lang: proto.Russian, TranslateTo: proto.Russian}
}
func (fakeSettings) Zone() *time.Location          { return moscow }
func (fakeSettings) OnChange(func(proto.Settings)) {}

// ear is a recognizer that knows a phrase by its loudness: said[5] is what a
// voice with the peak 5000 says.
type ear struct {
	mu    sync.Mutex
	said  map[int]speech.Text
	takes time.Duration
	err   error
	parts int // calls for a phrase that is still spoken
	given int // cancelled calls
}

func (e *ear) Partial(ctx context.Context, pcm []int16, o speech.Options) (speech.Text, error) {
	e.mu.Lock()
	e.parts++
	e.mu.Unlock()
	return e.Transcribe(ctx, pcm, o)
}

func (*ear) Check() error { return nil }

func (e *ear) Transcribe(ctx context.Context, pcm []int16, o speech.Options) (speech.Text, error) {
	e.mu.Lock()
	takes, err := e.takes, e.err
	peak := 0.0
	for _, sample := range pcm {
		peak = max(peak, math.Abs(float64(sample)))
	}
	text := e.said[int(math.Round(peak/1000))]
	e.mu.Unlock()
	if o.Lang != "auto" {
		return speech.Text{}, errors.New("the language must be found out")
	}
	select {
	case <-ctx.Done():
		e.mu.Lock()
		e.given++
		e.mu.Unlock()
		return speech.Text{}, ctx.Err()
	case <-time.After(takes):
		return text, err
	}
}

func (e *ear) fail(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.err = err
}

// mind is a Quick that answers by the kind of work.
type mind struct {
	mu        sync.Mutex
	translate string
	hint      string
	summary   []string // one after another, the last one stays
	repair    string
	err       error
	asked     []string // kinds of work, in order
	data      []string
}

func (m *mind) Quick(ctx context.Context, system, prompt string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	kind, answer := "", ""
	switch {
	case strings.HasPrefix(system, "Translate"):
		kind, answer = "translate", m.translate
	case strings.HasPrefix(system, "Help"):
		kind, answer = "hint", m.hint
	case strings.HasPrefix(system, "Summarise"):
		kind, answer = "summary", m.summary[0]
		if len(m.summary) > 1 {
			m.summary = m.summary[1:]
		}
	default:
		kind, answer = "repair", m.repair
	}
	m.asked = append(m.asked, kind)
	m.data = append(m.data, prompt)
	return answer, m.err
}

func (m *mind) count(kind string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, asked := range m.asked {
		if asked == kind {
			n++
		}
	}
	return n
}

func (m *mind) set(change func(*mind)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change(m)
}

// house is everything a follow-up can turn into.
type house struct {
	core.Plans
	mu        sync.Mutex
	drafts    map[string]core.Draft
	notes     []string
	reminders []string
	started   []proto.TaskStart
	events    []proto.Event
	err       error
}

func (h *house) Add(d core.Draft) proto.Plan {
	d.Plan.ID = ids.New()
	h.drafts[d.Plan.ID] = d
	return d.Plan
}

type tasks struct {
	core.Tasks
	house *house
}

func (tasks) Agents(context.Context) []proto.AgentStatus {
	return []proto.AgentStatus{{ID: proto.Codex, Label: "Codex", Problem: "нет входа"}, {ID: proto.Claude, Label: "Claude", Ready: true}}
}
func (t tasks) Start(_ context.Context, start proto.TaskStart) (string, error) {
	t.house.started = append(t.house.started, start)
	return "task-1", t.house.err
}

type projects struct{}

func (projects) Match(context.Context, string) ([]proto.Project, string, bool, error) {
	return nil, "", false, nil
}

func (projects) List(context.Context) ([]proto.Project, error) {
	return []proto.Project{{ID: "p1", Name: "маяк"}, {ID: "p2", Name: "ракета"}}, nil
}

func (h *house) AddNote(_ context.Context, text string) (proto.Receipt, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return proto.Receipt{}, h.err
	}
	h.notes = append(h.notes, text)
	return proto.Receipt{Title: "Записано"}, nil
}
func (h *house) AddReminder(_ context.Context, text string, due *time.Time) (proto.Receipt, error) {
	h.reminders = append(h.reminders, text+" "+due.Format(time.RFC3339))
	return proto.Receipt{Title: "Напомню"}, nil
}
func (h *house) Events(context.Context, time.Time, time.Time) ([]proto.Event, error) {
	start := time.Date(2000, 1, 1, 12, 0, 0, 0, time.UTC)
	return []proto.Event{{Title: "Созвон", Start: start, End: start.Add(time.Hour)}}, nil
}
func (h *house) PlanCreate(_ context.Context, event proto.Event) (core.Draft, error) {
	return core.Draft{Plan: proto.Plan{Title: event.Title, Confirm: "tap"}, Run: func(context.Context, string) (proto.Outcome, error) {
		h.events = append(h.events, event)
		return proto.Outcome{Receipt: &proto.Receipt{Title: "Создано"}}, h.err
	}}, nil
}

type world struct {
	t     *testing.T
	store *store.Store
	bus   *fakeBus
	ear   *ear
	mind  *mind
	house *house
	room  room
	stop  func()
	*Service
}

const goodSummary = `{"text":"Обсудили отчёт.","agreements":["Отчёт к пятнице."],"followUps":[
{"text":"Купить кабель","kind":"note"},
{"text":"Отправить отчёт","kind":"reminder","when":"2000-01-07T12:00"},
{"text":"Созвон с Леной","kind":"event","when":"2000-01-05T15:00","minutes":30},
{"text":"Починить вход в маяке","kind":"task"}]}`

func newWorld(t *testing.T) *world {
	s, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return &world{t: t, store: s, room: room{20},
		ear: &ear{takes: 200 * time.Millisecond, said: map[int]speech.Text{
			3: {Text: "Я думаю, да.", Lang: "ru"},
			5: {Text: "Когда будет готов отчёт?", Lang: "ru"},
			7: {Text: "Let us meet on Friday.", Lang: "en"},
		}},
		mind: &mind{translate: "Давайте встретимся в пятницу.", hint: `{"kind":"fact","text":"В пятницу вы свободны."}`,
			summary: []string{goodSummary}},
		house: &house{drafts: map[string]core.Draft{}},
	}
}

func (w *world) run() {
	w.bus = &fakeBus{ops: map[string]core.Handler{}}
	w.Service = New(Options{Store: w.store, Bus: w.bus, Settings: fakeSettings{}, Recognizer: w.ear, Quick: w.mind,
		Plans: w.house, Tasks: tasks{house: w.house}, Projects: projects{}, Calendar: w.house, Keeper: w.house, Log: slog.New(slog.DiscardHandler)})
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

func (w *world) call(op string, body any) (any, error) {
	w.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.bus.ops[op](w.t.Context(), core.Client{}, data)
}

func (w *world) must(op string, body any) any {
	w.t.Helper()
	answer, err := w.call(op, body)
	if err != nil {
		w.t.Fatal(op, err)
	}
	return answer
}

func (w *world) begin(translate bool) string {
	w.t.Helper()
	return w.must("listen.start", proto.ListenStart{Translate: &translate}).(proto.ItemID).ID
}

func (w *world) shown() proto.Listen {
	w.t.Helper()
	value, err := w.bus.load(w.t.Context(), topic)
	if err != nil {
		w.t.Fatal(err)
	}
	return value.(proto.Listen)
}

// play sends sound as fast as it is spoken.
func (w *world) play(pcm []int16, hint byte) {
	const frame = 40 * rate / 1000
	for len(pcm) >= frame {
		data := make([]byte, 2*frame)
		for i, sample := range pcm[:frame] {
			binary.LittleEndian.PutUint16(data[2*i:], uint16(sample))
		}
		w.Audio(proto.AudioFrame{Speaker: hint, PCM: data})
		clear(data) // the connection uses its buffer again
		pcm = pcm[frame:]
		time.Sleep(40 * time.Millisecond)
	}
	synctest.Wait()
}

// say speaks for two seconds, which the ear knows by the level, and pauses.
func (w *world) say(level int, hint byte) {
	w.play(w.room.voice(2000, float64(level*1000)), hint)
	w.play(w.room.silence(1000), hint)
}

// lines returns the captions as "who: text".
func (w *world) lines() []string {
	var lines []string
	for _, caption := range w.shown().Captions {
		line := caption.Who + ": " + caption.Text
		if !caption.Final {
			line += "…"
		}
		lines = append(lines, line)
	}
	return lines
}
