package plan

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

// bus records the registered operations; nothing else of core.Bus is used.
type bus struct {
	core.Bus
	once, repeatable map[string]core.Handler
	presence         func(core.Client, bool)
	events           []string
}

func (b *bus) HandleOnce(op string, h core.Handler) { b.once[op] = h }
func (b *bus) Handle(op string, h core.Handler)     { b.repeatable[op] = h }

func (b *bus) OnPresence(fn func(core.Client, bool)) { b.presence = fn }
func (b *bus) Emit(role proto.Role, event string, body any) {
	b.EmitTo("all "+string(role), event, body)
}
func (b *bus) EmitTo(device, event string, body any) {
	b.events = append(b.events, device+" "+event+" "+body.(proto.PlanOffer).Plan.Title)
}
func (b *bus) took() string {
	defer func() { b.events = nil }()
	return strings.Join(b.events, ", ")
}

type english struct{ core.Settings }

func (english) Get() proto.Settings { return proto.Settings{Lang: proto.English} }

func newBook(t *testing.T) (*Book, *bus) {
	t.Helper()
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	b := &bus{once: map[string]core.Handler{}, repeatable: map[string]core.Handler{}}
	return New(db, b, english{}), b
}

// restarted is the book of the next run of the core.
func restarted(book *Book) *Book { return New(book.store, book.bus, book.settings) }

func code(err error) proto.Code {
	var known *proto.Error
	if errors.As(err, &known) {
		return known.Code
	}
	return ""
}

func receipt(title string) proto.Outcome { return proto.Outcome{Receipt: &proto.Receipt{Title: title}} }

// An event is sent once, and the link may be down at that moment.
func TestOffersComeAgainAfterAReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		book, bus := newBook(t)
		run := func(context.Context, string) (proto.Outcome, error) { return receipt("done"), nil }
		offer := func(title string) string {
			return book.Offer(core.Draft{Plan: proto.Plan{Title: title}, Run: run}).ID
		}
		book.Add(core.Draft{Plan: proto.Plan{Title: "answer"}, Run: run})
		offer("old")
		if got := bus.took(); got != "all glasses plan old" {
			t.Fatalf("offered: %s", got)
		}
		time.Sleep(lifetime - time.Minute)
		done, dropped := offer("done"), offer("dropped")
		time.Sleep(time.Second)
		offer("first")
		time.Sleep(time.Second)
		offer("second")
		if _, err := book.Run(t.Context(), done, ""); err != nil {
			t.Fatal(err)
		}
		book.Drop(dropped)
		time.Sleep(time.Minute)
		bus.took()
		bus.presence(core.Client{DeviceID: "g", Role: proto.RoleGlasses}, false)
		bus.presence(core.Client{DeviceID: "p", Role: proto.RolePhone}, true)
		bus.presence(core.Client{DeviceID: "g", Role: proto.RoleGlasses}, true)
		if got := bus.took(); got != "g plan first, g plan second" {
			t.Errorf("after the reconnect: %s", got)
		}
	})
}

func TestRepeatedRunHasOneOutcome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		book, _ := newBook(t)
		var runs atomic.Int32
		plan := book.Add(core.Draft{
			Plan: proto.Plan{Title: "Claude → Маяк", Choices: []proto.Choice{{ID: "a"}, {ID: "b"}}, Choice: "a"},
			Run: func(ctx context.Context, choice string) (proto.Outcome, error) {
				runs.Add(1)
				time.Sleep(time.Second)
				return receipt(core.Origin(ctx) + choice), nil
			},
		})
		if plan.ID == "" || plan.Confirm != "tap" {
			t.Fatalf("plan %+v", plan)
		}
		for range 3 {
			go func() {
				outcome, err := book.Run(t.Context(), plan.ID, "b")
				if err != nil || outcome.Receipt.Title != plan.ID+"b" {
					t.Errorf("outcome %+v, err %v", outcome, err)
				}
			}()
		}
		time.Sleep(2 * time.Second)
		book.Drop(plan.ID) // too late to change anything
		if outcome, err := book.Run(t.Context(), plan.ID, "a"); err != nil || outcome.Receipt.Title != plan.ID+"b" {
			t.Errorf("later repeat: %+v, %v", outcome, err)
		}
		if runs.Load() != 1 {
			t.Errorf("ran %d times", runs.Load())
		}
	})
}

func TestChoice(t *testing.T) {
	book, _ := newBook(t)
	add := func(p proto.Plan) string {
		return book.Add(core.Draft{Plan: p, Run: func(_ context.Context, choice string) (proto.Outcome, error) {
			return receipt("choice:" + choice), nil
		}}).ID
	}
	options := []proto.Choice{{ID: "a"}, {ID: "b"}}
	for _, test := range []struct {
		plan         proto.Plan
		choice, want string
	}{
		{proto.Plan{}, "", "choice:"},
		{proto.Plan{Choices: options, Choice: "a"}, "", "choice:a"},
		{proto.Plan{Choices: options, Choice: "a"}, "b", "choice:b"},
		{proto.Plan{Choices: options}, "", "choice:"},
		{proto.Plan{Choice: "a"}, "a", "choice:a"},
	} {
		if outcome, err := book.Run(t.Context(), add(test.plan), test.choice); err != nil || outcome.Receipt.Title != test.want {
			t.Errorf("%+v with %q: %+v, %v", test.plan, test.choice, outcome, err)
		}
	}
	id := add(proto.Plan{Choices: options})
	if _, err := book.Run(t.Context(), id, "c"); code(err) != proto.BadRequest {
		t.Errorf("unknown choice: %v", err)
	}
	if _, err := book.Run(t.Context(), id, "a"); err != nil {
		t.Errorf("right choice after a wrong one: %v", err)
	}
	if _, err := book.Run(t.Context(), add(proto.Plan{}), "a"); code(err) != proto.BadRequest {
		t.Errorf("choice of a plan without choices: %v", err)
	}
}

func TestPlanExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		book, _ := newBook(t)
		slow := core.Draft{Run: func(context.Context, string) (proto.Outcome, error) {
			time.Sleep(30 * time.Minute)
			return receipt("done"), nil
		}}
		inTime, late, dropped := book.Add(slow), book.Add(slow), book.Add(slow)
		book.Drop(dropped.ID)
		time.Sleep(10 * time.Minute)
		go func() {
			if _, err := book.Run(t.Context(), inTime.ID, ""); err != nil {
				t.Error(err)
			}
		}()
		time.Sleep(time.Minute)
		book.Add(slow) // sweeps
		for _, id := range []string{late.ID, dropped.ID} {
			if _, err := book.Run(t.Context(), id, ""); code(err) != proto.Expired {
				t.Errorf("plan %s: %v", id, err)
			}
		}
		if outcome, err := book.Run(t.Context(), inTime.ID, ""); err != nil || outcome.Receipt.Title != "done" {
			t.Errorf("repeat of a long run: %+v, %v", outcome, err)
		}
		time.Sleep(24 * time.Hour)
		book.Add(slow)
		if len(book.plans) != 2 {
			t.Errorf("%d plans are kept", len(book.plans))
		}
		// The glasses say the words of an outdated plan again, so one that was
		// carried out must never look like that.
		if outcome, err := book.Run(t.Context(), inTime.ID, ""); err != nil || outcome.Receipt.Title != "done" {
			t.Errorf("repeat on the next day: %+v, %v", outcome, err)
		}
	})
}

// The glasses say the words of an outdated plan again by themselves. After a restart
// that is right for a plan that never ran, and wrong for one that may have: the core
// can be killed before it has stored the answer.
func TestPlanFromBeforeARestart(t *testing.T) {
	book, _ := newBook(t)
	add := func(err error) string {
		return book.Add(core.Draft{Run: func(context.Context, string) (proto.Outcome, error) { return receipt("done"), err }}).ID
	}
	waiting, done, failed, refused := add(nil), add(nil), add(errors.New("disk full")), add(proto.Fail(proto.Busy, "busy"))
	for _, id := range []string{done, failed, refused} {
		_, _ = book.Run(t.Context(), id, "")
	}
	next := restarted(book)
	for id, want := range map[string]proto.Code{
		waiting: proto.Expired, refused: proto.Expired, done: proto.Internal, failed: proto.Internal,
	} {
		if _, err := next.Run(t.Context(), id, ""); code(err) != want {
			t.Errorf("after a restart: %v, want %s", err, want)
		}
	}
}

func TestStartIsKnownBeforeAnythingHappens(t *testing.T) {
	book, _ := newBook(t)
	var seen error
	plan := book.Add(core.Draft{Run: func(ctx context.Context, _ string) (proto.Outcome, error) {
		_, seen = restarted(book).Run(ctx, core.Origin(ctx), "")
		return receipt("done"), nil
	}})
	if _, err := book.Run(t.Context(), plan.ID, ""); err != nil {
		t.Fatal(err)
	}
	if code(seen) != proto.Internal {
		t.Errorf("killed in the middle, the plan looks like one that never ran: %v", seen)
	}
}

func TestNothingRunsWhenTheStartCannotBeStored(t *testing.T) {
	book, _ := newBook(t)
	plan := book.Add(core.Draft{Run: func(context.Context, string) (proto.Outcome, error) {
		t.Error("it ran")
		return receipt("done"), nil
	}})
	_ = book.store.Close()
	if _, err := book.Run(t.Context(), plan.ID, ""); code(err) != proto.Internal {
		t.Errorf("run: %v", err)
	}
}

// The monotonic clock of a Mac stands still while it sleeps. A time that carries its
// reading would compare by it, and a plan would come back to life hours later.
func TestPlanExpiresWhileTheComputerSleeps(t *testing.T) {
	book, _ := newBook(t)
	plan := book.Add(core.Draft{Run: func(context.Context, string) (proto.Outcome, error) { return receipt("done"), nil }})
	e := book.plans[plan.ID]
	if e.expires != e.expires.Round(0) {
		t.Errorf("a new plan expires by the monotonic clock: %v", e.expires)
	}
}

func TestFailedRun(t *testing.T) {
	for name, test := range map[string]struct {
		err   error
		again bool
		code  proto.Code
	}{
		"agent is busy":    {proto.Fail(proto.Busy, "busy"), true, proto.Busy},
		"phone is away":    {proto.Fail(proto.PhoneOffline, "offline"), true, proto.PhoneOffline},
		"phone was silent": {proto.Fail(proto.Unavailable, "no answer"), false, proto.Unavailable},
		"known failure":    {proto.Fail(proto.Internal, "broken"), false, proto.Internal},
		"unknown failure":  {errors.New("disk full"), false, proto.Internal},
		"interrupted":      {context.Canceled, false, proto.Internal},
		"wrapped refusal":  {errors.Join(errors.New("context"), proto.Fail(proto.Denied, "no")), true, proto.Denied},
	} {
		t.Run(name, func(t *testing.T) {
			book, _ := newBook(t)
			runs := 0
			plan := book.Add(core.Draft{Run: func(context.Context, string) (proto.Outcome, error) {
				runs++
				if runs == 1 {
					return proto.Outcome{}, test.err
				}
				return receipt("done"), nil
			}})
			_, first := book.Run(t.Context(), plan.ID, "")
			if code(first) != test.code || !errors.Is(first, test.err) {
				t.Errorf("first run: %v", first)
			}
			_, second := book.Run(t.Context(), plan.ID, "")
			if test.again && (second != nil || runs != 2) {
				t.Errorf("another try: %v after %d runs", second, runs)
			}
			if !test.again && (code(second) != test.code || runs != 1) {
				t.Errorf("repeat of an uncertain run: %v after %d runs", second, runs)
			}
		})
	}
}

func TestPanicSettlesThePlan(t *testing.T) {
	book, _ := newBook(t)
	plan := book.Add(core.Draft{Run: func(context.Context, string) (proto.Outcome, error) { panic("bug") }})
	func() {
		defer func() { _ = recover() }()
		_, _ = book.Run(t.Context(), plan.ID, "")
	}()
	if _, err := book.Run(t.Context(), plan.ID, ""); code(err) != proto.Internal {
		t.Errorf("repeat after a panic: %v", err)
	}
}

func TestOperations(t *testing.T) {
	book, bus := newBook(t)
	call := func(h core.Handler, body string) (any, error) {
		return h(t.Context(), core.Client{}, json.RawMessage(body))
	}
	plan := book.Add(core.Draft{Run: func(context.Context, string) (proto.Outcome, error) { return receipt("done"), nil }})
	result, err := call(bus.once["plan.run"], `{"id":"`+plan.ID+`"}`)
	if outcome, _ := result.(proto.Outcome); err != nil || outcome.Receipt == nil {
		t.Errorf("plan.run: %+v, %v", result, err)
	}
	other := book.Add(core.Draft{})
	if _, err := call(bus.repeatable["plan.drop"], `{"id":"`+other.ID+`"}`); err != nil {
		t.Error(err)
	}
	if _, err := call(bus.once["plan.run"], `{"id":"`+other.ID+`"}`); code(err) != proto.Expired {
		t.Errorf("run after drop: %v", err)
	}
	for _, body := range []string{``, `[]`, `{"id":7}`} {
		if _, err := call(bus.once["plan.run"], body); code(err) != proto.BadRequest {
			t.Errorf("plan.run %q: %v", body, err)
		}
		if _, err := call(bus.repeatable["plan.drop"], body); code(err) != proto.BadRequest {
			t.Errorf("plan.drop %q: %v", body, err)
		}
	}
}
