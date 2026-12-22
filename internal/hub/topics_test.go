package hub

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/proto"
)

func TestBurstsAreMerged(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		var value atomic.Int64
		r.hub.Topic("tasks", func(context.Context, string) (any, error) { return value.Load(), nil })
		p := r.join(r.pair(proto.RoleGlasses), "tasks")
		p.next()
		time.Sleep(time.Second)

		start := time.Now()
		for range 1000 {
			value.Add(1)
			r.hub.Changed("tasks")
			time.Sleep(time.Millisecond)
		}
		first := p.next()
		if wait := first.at.Sub(start); wait != 0 {
			t.Errorf("the first change waited %v", wait)
		}
		last, pushes := first, 1
		for {
			time.Sleep(time.Second)
			if len(p.frames) == 0 {
				break
			}
			for len(p.frames) > 0 {
				f := p.next()
				if f.Rev <= last.Rev {
					t.Errorf("revision %d after %d", f.Rev, last.Rev)
				}
				last = f
				pushes++
			}
		}
		if string(last.Body) != "1000" || pushes > 10 {
			t.Errorf("%d pushes, the last value is %s", pushes, last.Body)
		}
	})
}

func TestUnchangedValueIsNotPushed(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		var loads atomic.Int32
		r.hub.Topic("agenda", func(context.Context, string) (any, error) { loads.Add(1); return "same", nil })
		p := r.join(r.pair(proto.RoleGlasses), "agenda")
		p.next()
		for range 3 {
			time.Sleep(time.Second)
			r.hub.Changed("agenda")
		}
		p.quiet()
		if got := loads.Load(); got != 4 {
			t.Errorf("%d loads", got)
		}
		// A second watcher needs the value although it has not changed.
		if f := r.join(r.pair(proto.RolePhone), "agenda").next(); string(f.Body) != `"same"` {
			t.Errorf("second watcher got %+v", f)
		}
		p.quiet()
	})
}

func TestWatchReplacesTheTopics(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		var loads atomic.Int32
		load := func(_ context.Context, name string) (any, error) {
			loads.Add(1)
			return name, nil
		}
		r.hub.Topic("now", load)
		r.hub.Topic("task:", load)
		p := r.join(r.pair(proto.RoleGlasses), "now", "now", "task")
		if f := p.next(); f.Topic != "now" {
			t.Errorf("push %+v", f)
		}
		p.quiet()

		p.ask("topics.watch", proto.Watch{Topics: []string{"now", "task:1"}})
		if f := p.next(); f.Topic != "task:1" || string(f.Body) != `"task:1"` {
			t.Errorf("push %+v", f)
		}
		p.quiet() // the client has "now" already
		if !r.hub.Watched("task:1") || r.hub.Watched("task:2") || r.hub.Watched("task:") {
			t.Error("wrong idea of what is watched")
		}

		p.ask("topics.watch", proto.Watch{Topics: []string{"task:2"}})
		p.next()
		before := loads.Load()
		r.hub.Changed("now")
		r.hub.Changed("task:1")
		p.quiet()
		if loads.Load() != before || r.hub.Watched("now") {
			t.Error("a topic that nobody watches was loaded")
		}

		// Coming back needs the value again, with a newer revision.
		p.ask("topics.watch", proto.Watch{Topics: []string{"now"}})
		if f := p.next(); f.Topic != "now" || f.Rev < 4 {
			t.Errorf("push %+v", f)
		}
		_ = p.conn.CloseNow()
		synctest.Wait()
		if r.hub.Watched("now") {
			t.Error("a lost client still watches")
		}
		if f := r.join(r.pair(proto.RolePhone)).ask("topics.watch", proto.Watch{Topics: make([]string, maxTopics+1)}); f.code() != proto.BadRequest {
			t.Errorf("too many topics: %+v", f)
		}
	})
}

func TestFailedLoadIsRepeated(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		var mu sync.Mutex
		tries := map[string]int{}
		r.hub.Topic("view:", func(_ context.Context, name string) (any, error) {
			mu.Lock()
			defer mu.Unlock()
			tries[name]++
			switch {
			case name == "view:gone":
				return nil, proto.Fail(proto.NotFound, "no such note")
			case tries[name] == 1:
				return nil, errors.New("database is locked")
			case tries[name] == 2:
				panic("bug")
			}
			return "loaded", nil
		})
		p := r.join(r.pair(proto.RoleGlasses), "view:gone", "view:notes")
		if f := p.next(); f.Topic != "view:notes" || string(f.Body) != `"loaded"` {
			t.Errorf("push %+v", f)
		}
		time.Sleep(time.Minute)
		mu.Lock()
		defer mu.Unlock()
		if tries["view:notes"] != 3 || tries["view:gone"] != 1 {
			t.Errorf("tries %v", tries)
		}
	})
}

func TestChangeDuringALoadIsNotLost(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		var value atomic.Value
		value.Store("old")
		r.hub.Topic("chat", func(context.Context, string) (any, error) {
			loaded := value.Load()
			time.Sleep(time.Second)
			return loaded, nil
		})
		p := r.join(r.pair(proto.RoleGlasses), "chat")
		time.Sleep(500 * time.Millisecond)
		value.Store("new")
		r.hub.Changed("chat")
		if a, b := p.next(), p.next(); string(a.Body) != `"old"` || string(b.Body) != `"new"` {
			t.Errorf("pushes %s, %s", a.Body, b.Body)
		}
	})
}

func TestSlowClientGetsTheNewestValueAndBlocksNobody(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		var value atomic.Int64
		padding := strings.Repeat(".", 10_000)
		r.hub.Topic("chat", func(context.Context, string) (any, error) {
			return fmt.Sprint(value.Load(), padding), nil
		})
		quick := r.join(r.pair(proto.RoleGlasses), "chat")

		narrow := func(c net.Conn) { c.(interface{ SetReadBufferSize(int) }).SetReadBufferSize(2000) }
		conn, _, err := r.dial(dialing{token: r.pair(proto.RolePhone).Token, conn: narrow})
		if err != nil {
			t.Fatal(err)
		}
		slow := &peer{T: t, conn: conn}
		slow.send("1", "hello", hello(proto.RolePhone, "chat"))

		start := time.Now()
		for range 20 {
			time.Sleep(time.Second)
			value.Add(1)
			r.hub.Changed("chat")
		}
		synctest.Wait()
		if got := len(quick.frames); got != 21 {
			t.Errorf("the quick client got %d of 21 values in %v", got, time.Since(start))
		}

		// The slow one starts to read: the answer, the value that was stuck on
		// the way, and then the newest one.
		var got []string
		for range 3 {
			_, data, err := conn.Read(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			text, _, _ := strings.Cut(string(data), ".")
			got = append(got, text)
		}
		if !strings.HasSuffix(got[1], `"0`) || !strings.HasSuffix(got[2], `"20`) {
			t.Errorf("the slow client got %q", got)
		}
	})
}

func TestClientThatNeverReadsIsDropped(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		closed := func(c net.Conn) { c.(interface{ SetReadBufferSize(int) }).SetReadBufferSize(500) }
		conn, _, err := r.dial(dialing{token: r.pair(proto.RolePhone).Token, conn: closed})
		if err != nil {
			t.Fatal(err)
		}
		(&peer{T: t, conn: conn}).send("1", "hello", hello(proto.RolePhone))
		synctest.Wait()
		for range maxWaiting + 10 {
			r.hub.Emit(proto.RolePhone, "note", strings.Repeat(".", 1000))
		}
		synctest.Wait()
		if r.hub.Online(proto.RolePhone) {
			t.Error("events pile up without a limit")
		}
	})
}
