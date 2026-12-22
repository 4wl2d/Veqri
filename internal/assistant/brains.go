package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	speedKey    = "assistant.speed"
	keepTimes   = 20
	enoughTimes = 3
	downFor     = 5 * time.Minute
	openLimit   = 30 * time.Second
)

var errNoBrain = errors.New("no model is available")

// brains chooses the model that answers and opens its sessions. Without a choice
// by the owner it is the one that has been faster to its first words on this
// computer.
type brains struct {
	agents []agent.Provider
	store  *store.Store
	log    *slog.Logger

	mu       sync.Mutex
	speed    speed
	failures map[proto.AgentID]failures
	open     map[*talk]bool
}

type failures struct {
	count int
	last  time.Time
}

// speed is kept in the store.
type speed struct {
	Best  proto.AgentID             `json:"best"`
	Times map[proto.AgentID][]int64 `json:"times"` // milliseconds, newest last
}

func newBrains(agents []agent.Provider, s *store.Store, log *slog.Logger) *brains {
	b := &brains{agents: agents, store: s, log: log, failures: map[proto.AgentID]failures{}, open: map[*talk]bool{}}
	if _, err := s.Get(context.Background(), speedKey, &b.speed); err != nil {
		log.Warn("the measured times of the models are lost", "error", err)
	}
	b.speed.Best = cmp.Or(b.speed.Best, proto.Codex)
	if b.speed.Times == nil {
		b.speed.Times = map[proto.AgentID][]int64{}
	}
	return b
}

// order lists the models, the one to use first. With trial a model that was
// hardly measured gets its turn once the best one is known well enough.
func (b *brains) order(setting string, trial bool) []agent.Provider {
	b.mu.Lock()
	defer b.mu.Unlock()
	first := proto.AgentID(setting)
	if setting == "auto" {
		first = b.speed.Best
		if trial && len(b.speed.Times[first]) >= enoughTimes {
			for _, p := range b.agents {
				if len(b.speed.Times[p.ID()]) < enoughTimes {
					first = p.ID()
				}
			}
		}
	}
	rank := func(p agent.Provider) int {
		n := 0
		if p.ID() != first {
			n++
		}
		if f := b.failures[p.ID()]; f.count > 0 && time.Since(f.last) < downFor {
			n += 2
		}
		return n
	}
	return slices.SortedStableFunc(slices.Values(b.agents), func(x, y agent.Provider) int {
		return cmp.Compare(rank(x), rank(y))
	})
}

func (b *brains) first(setting string) proto.AgentID {
	if order := b.order(setting, false); len(order) > 0 {
		return order[0].ID()
	}
	return proto.Codex
}

// start opens a session with the first model that is ready.
func (b *brains) start(ctx context.Context, setting string, trial bool, options agent.Talk) (*talk, error) {
	errs := []error{errNoBrain}
	b.mu.Lock()
	before := maps.Clone(b.failures)
	b.mu.Unlock()
	for _, p := range b.order(setting, trial) {
		t, err := b.startWith(ctx, p, options)
		if err == nil {
			t.setting, t.failures = setting, before[p.ID()].count
			return t, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		b.log.Warn("a model is not available", "agent", p.ID(), "error", err)
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

func (b *brains) startWith(ctx context.Context, p agent.Provider, options agent.Talk) (*talk, error) {
	// The session may live as long as ctx, so only a slow start ends it.
	ctx, cancel := context.WithCancel(ctx)
	limit := time.AfterFunc(openLimit, cancel)
	err := p.Check(ctx)
	var session agent.Session
	if err == nil {
		session, err = p.Open(ctx, agent.Options{Talk: &options})
	}
	if !limit.Stop() && err == nil {
		_ = session.Close()
		err = context.DeadlineExceeded
	}
	if err != nil {
		cancel()
		return nil, fmt.Errorf("open %s: %w", p.ID(), err)
	}
	t := &talk{agent: p.ID(), session: session, opened: time.Now(), gone: make(chan struct{})}
	t.close = sync.OnceFunc(func() {
		if err := session.Close(); err != nil {
			b.log.Warn("a session did not close cleanly", "agent", t.agent, "error", err)
		}
		cancel()
		b.mu.Lock()
		delete(b.open, t)
		b.mu.Unlock()
	})
	b.mu.Lock()
	b.open[t] = true
	b.mu.Unlock()
	go t.read()
	return t, nil
}

// closeAll ends every session and waits for the ones that are closing.
func (b *brains) closeAll() {
	b.mu.Lock()
	open := make([]*talk, 0, len(b.open))
	for t := range b.open {
		open = append(open, t)
	}
	b.mu.Unlock()
	for _, t := range open {
		t.close()
	}
}

// fail puts a model behind the others for a while.
func (b *brains) fail(id proto.AgentID) {
	b.mu.Lock()
	b.failures[id] = failures{b.failures[id].count + 1, time.Now()}
	b.mu.Unlock()
}

// stale reports whether the model has failed since the session was asked for.
func (b *brains) stale(t *talk) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.failures[t.agent].count != t.failures
}

// measured remembers how long the first words took and moves to another model
// when that one is clearly faster.
func (b *brains) measured(ctx context.Context, id proto.AgentID, took time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	times := append(b.speed.Times[id], took.Milliseconds())
	b.speed.Times[id] = times[max(0, len(times)-keepTimes):]
	best := b.speed.Times[b.speed.Best]
	for other, times := range b.speed.Times {
		if len(best) < enoughTimes || len(times) < enoughTimes {
			continue
		}
		if now, then := median(times), median(best); now*4 < then*3 && then-now > 300 {
			b.speed.Best, best = other, times
		}
	}
	if err := b.store.Put(ctx, speedKey, b.speed); err != nil {
		b.log.Warn("save the measured times", "error", err)
	}
}

func median(times []int64) int64 {
	sorted := slices.Sorted(slices.Values(times))
	return sorted[len(sorted)/2]
}
