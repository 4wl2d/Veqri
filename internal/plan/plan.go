// Package plan keeps what the core is ready to do until the owner confirms it.
package plan

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	lifetime = 10 * time.Minute
	remember = 7 * 24 * time.Hour // as long as the hub keeps its answers
)

// Book implements core.Plans. Plans live in memory, and nothing old is ever
// carried out. The glasses say the words of an outdated plan again by themselves,
// so only a plan that was surely never started may be called outdated. The store
// remembers the started ones over a restart.
type Book struct {
	store    *store.Store
	bus      core.Bus
	settings core.Settings

	mu    sync.Mutex
	plans map[string]*entry
}

type entry struct {
	draft   core.Draft
	expires time.Time
	offered bool     // the glasses learn about it from an event
	attempt *attempt // running, or the one that settled the plan
}

// attempt is one try to run a plan. Its results are set before done closes.
type attempt struct {
	done    chan struct{}
	outcome proto.Outcome
	err     error
}

var _ core.Plans = (*Book)(nil)

func New(db *store.Store, bus core.Bus, settings core.Settings) *Book {
	b := &Book{store: db, bus: bus, settings: settings, plans: map[string]*entry{}}
	bus.HandleOnce("plan.run", func(ctx context.Context, _ core.Client, body json.RawMessage) (any, error) {
		var run proto.PlanRun
		if json.Unmarshal(body, &run) != nil {
			return nil, b.fail(proto.BadRequest, "Неверный запрос", "Bad request")
		}
		return b.Run(ctx, run.ID, run.Choice)
	})
	bus.Handle("plan.drop", func(_ context.Context, _ core.Client, body json.RawMessage) (any, error) {
		var plan proto.PlanID
		if json.Unmarshal(body, &plan) != nil {
			return nil, b.fail(proto.BadRequest, "Неверный запрос", "Bad request")
		}
		b.Drop(plan.ID)
		return nil, nil
	})
	bus.OnPresence(b.remind)
	return b
}

// Add keeps the draft for ten minutes and returns its plan with an id.
func (b *Book) Add(d core.Draft) proto.Plan { return b.add(d, false) }

// Offer adds the draft and shows its plan on the glasses.
func (b *Book) Offer(d core.Draft) proto.Plan {
	plan := b.add(d, true)
	b.bus.Emit(proto.RoleGlasses, "plan", proto.PlanOffer{Plan: plan})
	return plan
}

// remind sends the waiting offers to glasses that have just connected: an event
// is not repeated, and the link may have been down when it was sent. The glasses
// know a plan that they have shown by its id.
func (b *Book) remind(from core.Client, online bool) {
	if !online || from.Role != proto.RoleGlasses {
		return
	}
	var waiting []*entry
	b.mu.Lock()
	for _, e := range b.plans {
		if e.offered && e.attempt == nil && time.Now().Before(e.expires) {
			waiting = append(waiting, e)
		}
	}
	b.mu.Unlock()
	slices.SortFunc(waiting, func(a, b *entry) int { return a.expires.Compare(b.expires) })
	for _, e := range waiting {
		b.bus.EmitTo(from.DeviceID, "plan", proto.PlanOffer{Plan: e.draft.Plan})
	}
}

func (b *Book) add(d core.Draft, offered bool) proto.Plan {
	d.Plan.ID = ids.New()
	if d.Plan.Confirm != "auto" {
		d.Plan.Confirm = "tap"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, e := range b.plans {
		if e.attempt == nil && time.Now().After(e.expires) {
			delete(b.plans, id)
		}
	}
	// Without the monotonic reading: a plan gets old while the computer sleeps, too.
	expires := time.Now().Round(0).Add(lifetime)
	b.plans[d.Plan.ID] = &entry{draft: d, expires: expires, offered: offered}
	return d.Plan
}

// Drop forgets a plan that has not been started.
func (b *Book) Drop(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.plans[id]; e != nil && e.attempt == nil {
		delete(b.plans, id)
	}
}

// Run carries the plan out once. Repeats wait for the same outcome. A plan that
// was refused can be tried again. After any other failure it may be half done,
// for example a message that the phone did not confirm, so it is never repeated.
func (b *Book) Run(ctx context.Context, id, choice string) (proto.Outcome, error) {
	b.mu.Lock()
	e := b.plans[id]
	if e == nil || e.attempt == nil && time.Now().After(e.expires) {
		b.mu.Unlock()
		if started, err := b.started(ctx, id); started || err != nil {
			return proto.Outcome{}, b.uncertain(cmp.Or(err, errors.New("the plan was started before a restart")))
		}
		return proto.Outcome{}, b.fail(proto.Expired, "Это уже неактуально. Скажите ещё раз.", "This is out of date. Say it again.")
	}
	if a := e.attempt; a != nil {
		b.mu.Unlock()
		select {
		case <-a.done:
			return a.outcome, a.err
		case <-ctx.Done():
			return proto.Outcome{}, ctx.Err()
		}
	}
	if choice == "" {
		choice = e.draft.Plan.Choice
	} else if choice != e.draft.Plan.Choice && !slices.ContainsFunc(e.draft.Plan.Choices, func(c proto.Choice) bool { return c.ID == choice }) {
		b.mu.Unlock()
		return proto.Outcome{}, b.fail(proto.BadRequest, "Такого варианта нет", "There is no such choice")
	}
	a := &attempt{done: make(chan struct{}), err: b.uncertain(errors.New("the plan panicked"))}
	e.attempt = a
	b.mu.Unlock()

	defer b.settle(ctx, e)
	if err := b.begin(ctx, id); err != nil {
		a.err = err
	} else {
		a.outcome, a.err = e.draft.Run(core.WithOrigin(ctx, id), choice)
	}
	if a.err != nil && !refused(a.err) {
		a.err = b.uncertain(a.err)
	}
	return a.outcome, a.err
}

func (b *Book) settle(ctx context.Context, e *entry) {
	again := refused(e.attempt.err)
	if again {
		// If this fails, the owner is only told to look once more.
		_, _ = b.store.DB().ExecContext(ctx, "DELETE FROM started_plans WHERE id = ?", e.draft.Plan.ID)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	close(e.attempt.done)
	if again {
		e.attempt = nil
	}
}

// begin writes down that the plan is started, before anything happens.
func (b *Book) begin(ctx context.Context, id string) error {
	return b.store.Tx(ctx, func(tx *sql.Tx) error {
		now := time.Now()
		if _, err := tx.ExecContext(ctx, "DELETE FROM started_plans WHERE started_at < ?", store.Millis(now.Add(-remember))); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO started_plans(id, started_at) VALUES (?, ?)", id, store.Millis(now))
		return err
	})
}

func (b *Book) started(ctx context.Context, id string) (yes bool, err error) {
	err = b.store.DB().QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM started_plans WHERE id = ?)", id).Scan(&yes)
	return yes, err
}

// refused reports whether the error says that nothing was started.
func refused(err error) bool {
	var known *proto.Error
	return errors.As(err, &known) && known.Code != proto.Internal && known.Code != proto.Unavailable
}

// uncertain makes sure that the owner is told to look before saying it again.
func (b *Book) uncertain(err error) error {
	var known *proto.Error
	if errors.As(err, &known) {
		return err
	}
	return errors.Join(b.fail(proto.Internal,
		"Не знаю, получилось ли. Проверьте, прежде чем повторять.",
		"It is not clear whether this worked. Check before you repeat it."), err)
}

func (b *Book) fail(code proto.Code, ru, en string) error {
	return proto.Fail(code, core.Text(b.settings.Get().Lang, ru, en))
}
