package hub

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

func TestRepeatedRequestRunsOnce(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		ran := 0
		work := func(ctx context.Context, from core.Client, body json.RawMessage) (any, error) {
			ran++
			time.Sleep(10 * time.Second)
			return map[string]any{"origin": core.Origin(ctx), "run": ran}, nil
		}
		r.hub.HandleOnce("tasks.start", work)
		r.hub.HandleOnce("tasks.follow", work)
		glasses := r.pair(proto.RoleGlasses)
		const want = `{"origin":"id-1","run":1}`
		body := map[string]string{"text": "Почини тест"}

		first := r.join(glasses)
		first.send("id-1", "tasks.start", body)
		time.Sleep(time.Second)
		first.send("id-1", "tasks.start", body)
		first.send("id-1", "tasks.start", map[string]string{"text": "Другое"})
		if f := first.next(); f.Re != "id-1" || f.code() != proto.Conflict {
			t.Errorf("another body: %+v", f)
		}
		_ = first.conn.CloseNow() // the work goes on

		second := r.join(glasses)
		second.write(json.RawMessage(`{"id":"id-1","op":"tasks.start","body":{ "text" : "Почини тест" }}`))
		if f := second.next(); string(f.Body) != want {
			t.Errorf("after a reconnect: %+v", f)
		}
		second.send("id-1", "tasks.start", body)
		if f := second.next(); string(f.Body) != want {
			t.Errorf("stored answer: %+v", f)
		}
		second.send("id-1", "tasks.follow", body)
		if f := second.next(); f.code() != proto.Conflict {
			t.Errorf("another operation: %+v", f)
		}

		// Ids of other devices have nothing to do with it.
		phone := r.join(r.pair(proto.RolePhone))
		phone.send("id-1", "tasks.start", body)
		if f := phone.next(); string(f.Body) != `{"origin":"id-1","run":2}` {
			t.Errorf("another device: %+v", f)
		}

		r.hub.Close()
		r.start()
		r.hub.HandleOnce("tasks.start", work)
		restarted := r.join(glasses)
		time.Sleep(6 * 24 * time.Hour)
		restarted.send("id-1", "tasks.start", body)
		if f := restarted.next(); string(f.Body) != want {
			t.Errorf("after a restart: %+v", f)
		}
		time.Sleep(25 * time.Hour)
		restarted.send("id-2", "tasks.start", body)
		restarted.next()
		var kept int
		if err := r.store.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM receipts").Scan(&kept); err != nil || kept != 1 {
			t.Errorf("%d answers are kept after a week, err %v", kept, err)
		}
		restarted.send("id-1", "tasks.start", body)
		if f := restarted.next(); string(f.Body) != `{"origin":"id-1","run":4}` {
			t.Errorf("after a week: %+v", f)
		}
	})
}

func TestOnlyFinalAnswersAreKept(t *testing.T) {
	for name, test := range map[string]struct {
		err  error
		code proto.Code
		kept bool
	}{
		"refused":       {proto.Fail(proto.Denied, "no"), proto.Denied, true},
		"expired":       {proto.Fail(proto.Expired, "late"), proto.Expired, true},
		"busy":          {proto.Fail(proto.Busy, "later"), proto.Busy, false},
		"unavailable":   {proto.Fail(proto.Unavailable, "later"), proto.Unavailable, false},
		"phone offline": {proto.Fail(proto.PhoneOffline, "later"), proto.PhoneOffline, false},
		"unknown":       {errors.New("a private detail"), proto.Internal, false},
		"wrapped":       {errors.Join(errors.New("a private detail"), proto.Fail(proto.NotFound, "gone")), proto.NotFound, true},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T, r *rig) {
				ran := 0
				r.hub.HandleOnce("work", func(context.Context, core.Client, json.RawMessage) (any, error) {
					ran++
					return nil, test.err
				})
				p := r.join(r.pair(proto.RoleGlasses))
				for range 2 {
					p.send("id", "work", nil)
					if f := p.next(); f.OK || f.code() != test.code || f.Error.Message == "" || f.Error.Message == "a private detail" {
						t.Errorf("answer %+v", f.Error)
					}
				}
				if want := map[bool]int{true: 1, false: 2}[test.kept]; ran != want {
					t.Errorf("ran %d times, want %d", ran, want)
				}
			})
		})
	}
}

func TestOperations(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.hub.Handle("empty", func(ctx context.Context, from core.Client, _ json.RawMessage) (any, error) {
			if core.Origin(ctx) == "" || from.DeviceID == "" {
				t.Errorf("origin %q, client %+v", core.Origin(ctx), from)
			}
			return nil, nil
		})
		r.hub.Handle("panic", func(context.Context, core.Client, json.RawMessage) (any, error) { panic("bug") })
		r.hub.HandleOnce("panic.once", func(context.Context, core.Client, json.RawMessage) (any, error) { panic("bug") })
		r.hub.Handle("unencodable", func(context.Context, core.Client, json.RawMessage) (any, error) { return make(chan int), nil })
		p := r.join(r.pair(proto.RoleGlasses))
		if f := p.ask("empty", nil); !f.OK || string(f.Body) != "{}" {
			t.Errorf("no result: %+v", f)
		}
		for op, want := range map[string]proto.Code{
			"panic": proto.Internal, "panic.once": proto.Internal, "unencodable": proto.Internal, "unknown": proto.BadRequest,
		} {
			if f := p.ask(op, nil); f.code() != want {
				t.Errorf("%s: %+v", op, f)
			}
		}
		p.send("", "empty", nil)
		if f := p.next(); f.code() != proto.BadRequest {
			t.Errorf("no id: %+v", f)
		}
	})
}

func TestRequestsDoNotWaitForEachOther(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		ended := make(chan error, 1)
		r.hub.Handle("speech.close", func(ctx context.Context, _ core.Client, _ json.RawMessage) (any, error) {
			<-ctx.Done()
			ended <- ctx.Err()
			return nil, ctx.Err()
		})
		r.hub.Handle("quick", func(context.Context, core.Client, json.RawMessage) (any, error) { return nil, nil })
		p := r.join(r.pair(proto.RoleGlasses))
		p.send("1", "speech.close", nil)
		if f := p.ask("quick", nil); !f.OK {
			t.Errorf("answer %+v", f)
		}
		// A repeatable operation ends with its client, who will ask again.
		_ = p.conn.CloseNow()
		synctest.Wait()
		if len(ended) != 1 {
			t.Error("the operation goes on without its client")
		}
	})
}
