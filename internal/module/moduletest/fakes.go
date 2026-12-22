// Package moduletest holds the fakes that tests of the modules share.
package moduletest

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

// Store opens an empty database for one test.
func Store(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// Bus is a core.Bus without clients.
type Bus struct {
	// Answer replies to Call; without it every client is offline.
	Answer func(role proto.Role, op string, body any) (any, error)

	mu       sync.Mutex
	handlers map[string]core.Handler
	topics   map[string]func(context.Context, string) (any, error)
	changed  []string
	online   map[proto.Role]bool
	presence []func(core.Client, bool)
	unseen   map[string]bool
}

func (b *Bus) Handle(op string, h core.Handler) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.handlers == nil {
		b.handlers = map[string]core.Handler{}
	}
	b.handlers[op] = h
}

func (b *Bus) HandleOnce(op string, h core.Handler) { b.Handle(op, h) }

func (b *Bus) Topic(name string, load func(context.Context, string) (any, error)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.topics == nil {
		b.topics = map[string]func(context.Context, string) (any, error){}
	}
	b.topics[name] = load
}

func (b *Bus) Changed(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.changed = append(b.changed, name)
}

// Watched is true for every topic except those given to Close.
func (b *Bus) Watched(name string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.unseen[name]
}

func (b *Bus) Close(topic string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.unseen == nil {
		b.unseen = map[string]bool{}
	}
	b.unseen[topic] = true
}

func (b *Bus) Emit(proto.Role, string, any)                    {}
func (b *Bus) EmitTo(string, string, any)                      {}
func (b *Bus) OnAudio(func(core.Client, proto.AudioFrame))     {}
func (b *Bus) OnPresence(fn func(from core.Client, open bool)) { b.presence = append(b.presence, fn) }

func (b *Bus) Call(_ context.Context, role proto.Role, op string, body, answer any) error {
	if b.Answer == nil {
		return proto.Fail(proto.PhoneOffline, "offline")
	}
	value, err := b.Answer(role, op, body)
	if err != nil || answer == nil {
		return err
	}
	text, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(text, answer)
}

func (b *Bus) Online(role proto.Role) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.online[role]
}

// Come connects or disconnects a client with the role.
func (b *Bus) Come(role proto.Role, online bool) {
	b.mu.Lock()
	if b.online == nil {
		b.online = map[proto.Role]bool{}
	}
	b.online[role] = online
	b.mu.Unlock()
	for _, fn := range b.presence {
		fn(core.Client{DeviceID: string(role), Role: role}, online)
	}
}

// Changes returns the topics that changed since the last call, each once.
func (b *Bus) Changes() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	changed := b.changed
	b.changed = nil
	slices.Sort(changed)
	return slices.Compact(changed)
}

// Do calls an operation the way a client does. answer may be nil.
func (b *Bus) Do(ctx context.Context, role proto.Role, op string, body, answer any) error {
	b.mu.Lock()
	h := b.handlers[op]
	b.mu.Unlock()
	if h == nil {
		return errors.New("no operation " + op)
	}
	text, err := json.Marshal(body)
	if err != nil {
		return err
	}
	value, err := h(core.WithOrigin(ctx, ids.New()), core.Client{DeviceID: string(role), Role: role}, text)
	if err != nil || answer == nil {
		return err
	}
	return again(value, answer)
}

// Load reads a topic the way a client does.
func (b *Bus) Load(ctx context.Context, name string, value any) error {
	b.mu.Lock()
	load := b.topics[name]
	if prefix, _, ok := strings.Cut(name, ":"); ok && load == nil {
		load = b.topics[prefix+":"]
	}
	b.mu.Unlock()
	if load == nil {
		return errors.New("no topic " + name)
	}
	loaded, err := load(ctx, name)
	if err != nil {
		return err
	}
	return again(loaded, value)
}

func again(from, to any) error {
	text, err := json.Marshal(from)
	if err != nil {
		return err
	}
	return json.Unmarshal(text, to)
}

// Settings is a core.Settings that tests may change.
type Settings struct {
	Lang     proto.Lang
	Location *time.Location

	onChange []func(proto.Settings)
}

func (s *Settings) Get() proto.Settings { return proto.Settings{Lang: s.Lang} }

func (s *Settings) Zone() *time.Location {
	if s.Location == nil {
		return time.UTC
	}
	return s.Location
}

func (s *Settings) OnChange(fn func(proto.Settings)) { s.onChange = append(s.onChange, fn) }

func (s *Settings) Speak(lang proto.Lang) {
	s.Lang = lang
	for _, fn := range s.onChange {
		fn(s.Get())
	}
}

// Plans is a core.Plans that keeps every draft.
type Plans struct {
	mu     sync.Mutex
	drafts map[string]core.Draft
}

func (p *Plans) Offer(d core.Draft) proto.Plan { return p.Add(d) }

func (p *Plans) Add(d core.Draft) proto.Plan {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.drafts == nil {
		p.drafts = map[string]core.Draft{}
	}
	d.Plan.ID = ids.New()
	p.drafts[d.Plan.ID] = d
	return d.Plan
}

func (p *Plans) Run(ctx context.Context, id, choice string) (proto.Outcome, error) {
	p.mu.Lock()
	d, ok := p.drafts[id]
	delete(p.drafts, id)
	p.mu.Unlock()
	if !ok {
		return proto.Outcome{}, proto.Fail(proto.Expired, "expired")
	}
	return d.Run(core.WithOrigin(ctx, id), choice)
}

func (p *Plans) Drop(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.drafts, id)
}

// Alert is one call of Alerts.Raise.
type Alert struct{ Topic, Title, Body string }

// Alerts records the pop-ups. While Fail is set it raises nothing.
type Alerts struct {
	mu     sync.Mutex
	fail   error
	raised []Alert
}

func (a *Alerts) Fail(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.fail = err
}

func (a *Alerts) Raise(_ context.Context, topic, title, body string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fail != nil {
		return a.fail
	}
	a.raised = append(a.raised, Alert{topic, title, body})
	return nil
}

// Raised returns the pop-ups since the last call.
func (a *Alerts) Raised() []Alert {
	a.mu.Lock()
	defer a.mu.Unlock()
	raised := a.raised
	a.raised = nil
	return raised
}
