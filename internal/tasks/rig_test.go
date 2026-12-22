package tasks

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/agenttest"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

// bus is a core.Bus without clients. Methods the tasks do not use are missing.
type bus struct {
	core.Bus
	mu      sync.Mutex
	ops     map[string]core.Handler
	topics  map[string]func(context.Context, string) (any, error)
	changes map[string]int
	glasses bool
}

func (b *bus) Handle(op string, h core.Handler)     { b.ops[op] = h }
func (b *bus) HandleOnce(op string, h core.Handler) { b.ops[op] = h }
func (b *bus) Topic(name string, load func(context.Context, string) (any, error)) {
	b.topics[name] = load
}

func (b *bus) Changed(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.changes[name]++
}

func (b *bus) changed(name string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.changes[name]
}

func (b *bus) Online(role proto.Role) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return role == proto.RoleGlasses && b.glasses
}

type settings struct{ lang proto.Lang }

func (s *settings) Get() proto.Settings           { return proto.Settings{Lang: s.lang, Countdown: 3} }
func (s *settings) Zone() *time.Location          { return time.FixedZone("home", 3*3600) }
func (s *settings) OnChange(func(proto.Settings)) {}

type alerts struct {
	mu      sync.Mutex
	raised  []string
	recalls int
}

func (a *alerts) Raise(_ context.Context, topic, title, body string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if title == "" && body == "" {
		a.recalls++
		return nil
	}
	a.raised = append(a.raised, title+": "+body)
	return nil
}

func (a *alerts) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	raised := a.raised
	a.raised = nil
	return raised
}

func (a *alerts) recalled() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.recalls
}

// deaf is an agent that does not take answers while err is set.
type deaf struct {
	*agenttest.Provider
	err error
}

func (d *deaf) Open(ctx context.Context, o agent.Options) (agent.Session, error) {
	session, err := d.Provider.Open(ctx, o)
	return deafSession{session, d}, err
}

type deafSession struct {
	agent.Session
	agent *deaf
}

func (s deafSession) Answer(ctx context.Context, id, choice string, answers []proto.QuestionAnswer) error {
	if s.agent.err != nil {
		return s.agent.err
	}
	return s.Session.Answer(ctx, id, choice, answers)
}

// rig is the service with fake agents and two projects, lamp and orbit.
type rig struct {
	*Service
	t             *testing.T
	ctx           context.Context
	bus           *bus
	settings      *settings
	alerts        *alerts
	codex, claude *agenttest.Provider
	lamp, orbit   proto.Project
	halt          func()
}

// inRig runs a test with a fake clock.
func inRig(t *testing.T, test func(r *rig)) {
	synctest.Test(t, func(t *testing.T) {
		db, err := store.Open(t.Context(), ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		r := &rig{t: t, ctx: t.Context(), alerts: &alerts{}, settings: &settings{proto.Russian}}
		r.boot(db)
		home := t.TempDir()
		r.lamp, r.orbit = r.add(filepath.Join(home, "lamp")), r.add(filepath.Join(home, "orbit"))
		r.start()
		t.Cleanup(func() { r.halt() })
		test(r)
	})
}

// boot makes a service as after a start of the core.
func (r *rig) boot(db *store.Store) {
	r.bus = &bus{ops: map[string]core.Handler{}, topics: map[string]func(context.Context, string) (any, error){}, changes: map[string]int{}}
	r.codex, r.claude = agenttest.New(proto.Codex), agenttest.New(proto.Claude)
	r.Service = New(Options{Store: db, Bus: r.bus, Settings: r.settings, Agents: []agent.Provider{r.codex, r.claude},
		Alerts: r.alerts, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
}

func (r *rig) start() {
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	r.halt = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			r.t.Errorf("Run = %v", err)
		}
	})
	synctest.Wait()
}

// reboot ends the core and starts it again with new agents. before may change
// what the first run left.
func (r *rig) reboot(before func()) {
	r.halt()
	if before != nil {
		before()
	}
	r.boot(r.store)
	r.start()
}

func (r *rig) add(dir string) proto.Project {
	r.t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	project, err := r.projects.Add(r.ctx, dir, "", nil)
	if err != nil {
		r.t.Fatal(err)
	}
	return project
}

func (r *rig) begin(agent proto.AgentID, project proto.Project, text string) string {
	r.t.Helper()
	id, err := r.Start(r.ctx, proto.TaskStart{Agent: agent, ProjectID: project.ID, Text: text})
	if err != nil {
		r.t.Fatal(err)
	}
	synctest.Wait()
	return id
}

func (r *rig) follow(id, text string) {
	r.t.Helper()
	if err := r.Follow(r.ctx, proto.TaskFollow{TaskID: id, Text: text}); err != nil {
		r.t.Fatal(err)
	}
	synctest.Wait()
}

// play lets the agent of the newest session act, and waits until it is stored.
func (r *rig) play(p *agenttest.Provider, events ...agent.Event) {
	p.Last().Emit(events...)
	r.pass(time.Second)
}

func (r *rig) pass(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func (r *rig) detail(id string) proto.TaskDetail {
	r.t.Helper()
	detail, err := r.Detail(r.ctx, id)
	if err != nil {
		r.t.Fatal(err)
	}
	return detail
}

func (r *rig) want(id string, state proto.TaskState) proto.TaskDetail {
	r.t.Helper()
	detail := r.detail(id)
	if detail.State != state {
		r.t.Fatalf("the task is %s, want %s (error %q)", detail.State, state, detail.Error)
	}
	return detail
}

// do calls an operation the way a client does.
func (r *rig) do(origin, op string, body any) (string, error) {
	r.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	answer, err := r.bus.ops[op](core.WithOrigin(r.ctx, origin), core.Client{}, raw)
	if err != nil {
		return "", err
	}
	text, err := json.Marshal(answer)
	if err != nil {
		r.t.Fatal(err)
	}
	synctest.Wait()
	return string(text), nil
}

func (r *rig) load(topic string) any {
	r.t.Helper()
	name, _, family := strings.Cut(topic, ":")
	if family {
		name += ":"
	}
	value, err := r.bus.topics[name](r.ctx, topic)
	if err != nil {
		r.t.Fatal(err)
	}
	return value
}

func code(err error) proto.Code {
	if known, ok := err.(*proto.Error); ok {
		return known.Code
	}
	return ""
}

func texts(log []proto.LogEntry) string {
	var out []string
	for _, e := range log {
		out = append(out, string(e.Kind)+" "+e.Text)
	}
	return strings.Join(out, "\n")
}
