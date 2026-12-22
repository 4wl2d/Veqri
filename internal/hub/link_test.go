package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

func TestHelloComesBeforeTopics(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.hub.Topic("now", func(context.Context, string) (any, error) { return map[string]int{"n": 1}, nil })
		var heard []proto.Hello
		r.hub.OnHello(func(from core.Client, hello proto.Hello) {
			if from.Role != proto.RoleGlasses {
				t.Errorf("hello from %+v", from)
			}
			heard = append(heard, hello)
		})
		glasses := r.pair(proto.RoleGlasses)
		for name, dial := range map[string]dialing{
			"browser": {token: glasses.Token},
			"native":  {bearer: glasses.Token},
		} {
			p := r.open(dial)
			p.send("1", "hello", hello(proto.RoleGlasses, "now", "from-the-future"))
			answer := p.next()
			var welcome proto.Welcome
			if err := json.Unmarshal(answer.Body, &welcome); err != nil || answer.Re != "1" || !answer.OK {
				t.Fatalf("%s: first frame %+v, err %v", name, answer, err)
			}
			if welcome.Protocol != 2 || welcome.Instance == "" || !strings.HasPrefix(welcome.Server, "veqri/") || !welcome.Now.Equal(time.Now()) {
				t.Errorf("%s: welcome %+v", name, welcome)
			}
			if push := p.next(); push.Topic != "now" || push.Rev == 0 || string(push.Body) != `{"n":1}` {
				t.Errorf("%s: push %+v", name, push)
			}
		}
		if len(heard) != 2 || heard[0].TZ != "Europe/Paris" {
			t.Errorf("heard %+v", heard)
		}
	})
}

func TestCloseCodes(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		glasses, revoked := r.pair(proto.RoleGlasses), r.pair(proto.RoleGlasses)
		if err := r.registry.Revoke(t.Context(), revoked.DeviceID); err != nil {
			t.Fatal(err)
		}
		for name, test := range map[string]struct {
			dial dialing
			code int
		}{
			"no token":      {dialing{}, 4401},
			"unknown token": {dialing{token: "invented"}, 4401},
			"revoked":       {dialing{token: revoked.Token}, 4403},
			"new version":   {dialing{token: glasses.Token, version: "veqri.v3"}, 4426},
		} {
			if got := r.open(test.dial).goodbye(); got != test.code {
				t.Errorf("%s: closed with %d, want %d", name, got, test.code)
			}
		}

		old := hello(proto.RoleGlasses)
		old.Protocol = 1
		p := r.open(dialing{token: glasses.Token})
		p.send("1", "hello", old)
		if got := p.goodbye(); got != 4426 {
			t.Errorf("hello with version 1: closed with %d", got)
		}
		if got := r.open(dialing{token: glasses.Token}).goodbye(); got != int(websocket.StatusPolicyViolation) {
			t.Errorf("no hello: closed with %d", got)
		}
		p = r.join(glasses)
		if err := p.conn.Write(t.Context(), websocket.MessageText, []byte("{")); err != nil {
			t.Fatal(err)
		}
		if got := p.goodbye(); got != int(websocket.StatusInvalidFramePayloadData) {
			t.Errorf("broken frame: closed with %d", got)
		}
		p = r.join(glasses)
		_ = p.conn.Write(t.Context(), websocket.MessageText, make([]byte, maxFrame+1))
		if got := p.goodbye(); got != int(websocket.StatusMessageTooBig) {
			t.Errorf("large frame: closed with %d", got)
		}
	})
}

func TestNothingWorksBeforeHello(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.hub.Handle("work", func(context.Context, core.Client, json.RawMessage) (any, error) {
			t.Error("the operation ran")
			return nil, nil
		})
		r.hub.OnAudio(func(core.Client, proto.AudioFrame) { t.Error("sound arrived") })
		p := r.open(dialing{token: r.pair(proto.RoleGlasses).Token})
		if err := p.conn.Write(t.Context(), websocket.MessageBinary, sound(1, 0)); err != nil {
			t.Fatal(err)
		}
		if f := p.ask("work", nil); f.code() != proto.BadRequest {
			t.Errorf("operation: %+v", f)
		}
		if f := p.ask("topics.watch", proto.Watch{}); f.code() != proto.BadRequest {
			t.Errorf("topics.watch: %+v", f)
		}
		if f := p.ask("hello", hello(proto.RolePhone)); f.code() != proto.BadRequest {
			t.Errorf("hello with the role of another device: %+v", f)
		}
		if f := p.ask("hello", hello(proto.RoleGlasses)); !f.OK {
			t.Errorf("right hello: %+v", f)
		}
	})
}

func TestNewConnectionReplacesTheOldOne(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		var seen []string
		r.hub.OnPresence(func(from core.Client, online bool) {
			seen = append(seen, fmt.Sprint(from.Role, " ", online))
		})
		glasses := r.pair(proto.RoleGlasses)
		first := r.join(glasses)
		late := r.open(dialing{token: glasses.Token})
		synctest.Wait()
		second := r.join(glasses)
		if got := first.goodbye(); got != proto.CloseReplaced {
			t.Errorf("old link closed with %d", got)
		}
		if got := late.goodbye(); got != proto.CloseReplaced {
			t.Errorf("old link without a hello closed with %d", got)
		}
		r.join(r.pair(proto.RolePhone))
		synctest.Wait()
		if want := []string{"glasses true", "glasses true", "phone true"}; !slices.Equal(seen, want) {
			t.Errorf("presence %q, want %q", seen, want)
		}
		if !r.hub.Online(proto.RoleGlasses) || !r.hub.Connected(glasses.DeviceID) {
			t.Error("the device looks offline")
		}
		_ = second.conn.CloseNow()
		synctest.Wait()
		if r.hub.Online(proto.RoleGlasses) || r.hub.Connected(glasses.DeviceID) || seen[len(seen)-1] != "glasses false" {
			t.Errorf("after the end: presence %q", seen)
		}
	})
}

func TestRevokedDeviceStopsAtOnce(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		ran := 0
		r.hub.Handle("work", func(context.Context, core.Client, json.RawMessage) (any, error) { ran++; return nil, nil })
		glasses, phone := r.pair(proto.RoleGlasses), r.pair(proto.RolePhone)
		// This client does not answer the goodbye, it goes on asking.
		conn, _, err := r.dial(dialing{token: glasses.Token})
		if err != nil {
			t.Fatal(err)
		}
		p := &peer{T: t, conn: conn}
		p.send("1", "hello", hello(proto.RoleGlasses))
		p.send("2", "work", nil)
		synctest.Wait()
		other := r.join(phone)

		r.hub.Disconnect(glasses.DeviceID, proto.CloseRevoked, "revoked")
		p.send("3", "work", nil)
		time.Sleep(20 * time.Second)
		if ran != 1 {
			t.Errorf("ran %d times, want only the request before the end", ran)
		}
		if r.hub.Connected(glasses.DeviceID) {
			t.Error("the link is still open")
		}
		if f := other.ask("work", nil); !f.OK {
			t.Errorf("another device: %+v", f)
		}
	})
}

func TestWrongTokensLockTheirAddress(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		for range wrongTries {
			if got := r.open(dialing{token: "invented", address: "192.0.2.7:9"}).goodbye(); got != 4401 {
				t.Fatalf("closed with %d", got)
			}
		}
		glasses := r.pair(proto.RoleGlasses)
		if _, response, err := r.dial(dialing{token: glasses.Token, address: "192.0.2.7:9"}); err == nil || response.StatusCode != http.StatusTooManyRequests {
			t.Errorf("locked address: %v", err)
		}
		if _, _, err := r.dial(dialing{token: glasses.Token, address: "192.0.2.8:9"}); err != nil {
			t.Errorf("another address: %v", err)
		}
		time.Sleep(time.Minute)
		if _, _, err := r.dial(dialing{token: glasses.Token, address: "192.0.2.7:9"}); err != nil {
			t.Errorf("after a minute: %v", err)
		}
	})
}

func TestConsoleComesFromThisComputer(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		token, err := r.registry.ConsoleToken(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got := r.open(dialing{token: token}).goodbye(); got != 4401 {
			t.Errorf("console token from the network: closed with %d", got)
		}
		p := r.open(dialing{token: token, address: "127.0.0.1:9"})
		if f := p.ask("hello", hello(proto.RoleConsole)); !f.OK {
			t.Errorf("console on this computer: %+v", f)
		}
	})
}

func TestLinkLivesOnPingsAndDiesInSilence(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		alive := r.join(r.pair(proto.RoleGlasses))
		phone := r.pair(proto.RolePhone)
		// Nobody reads this one, so it answers no ping.
		conn, _, err := r.dial(dialing{token: phone.Token})
		if err != nil {
			t.Fatal(err)
		}
		(&peer{T: t, conn: conn}).send("1", "hello", hello(proto.RolePhone))
		time.Sleep(44 * time.Second)
		if !r.hub.Online(proto.RolePhone) {
			t.Error("the silent link died too early")
		}
		time.Sleep(2 * time.Second)
		if r.hub.Online(proto.RolePhone) {
			t.Error("the silent link is still open")
		}
		time.Sleep(time.Hour)
		if !r.hub.Online(proto.RoleGlasses) {
			t.Errorf("the idle link died: %v", alive.closed)
		}
	})
}

func sound(stream uint16, seq uint32) []byte {
	return proto.EncodeAudio(proto.AudioFrame{Speaker: 1, Stream: stream, Seq: seq, PCM: []byte{1, 2}})
}

func TestSoundArrivesBeforeTheRequestThatFollowsIt(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		var heard []uint32
		r.hub.OnAudio(func(from core.Client, frame proto.AudioFrame) {
			if from.Role != proto.RoleGlasses || frame.Stream != 3 {
				t.Errorf("frame %+v from %+v", frame, from)
			}
			heard = append(heard, frame.Seq)
		})
		r.hub.Handle("speech.close", func(context.Context, core.Client, json.RawMessage) (any, error) {
			return len(heard), nil
		})
		p := r.join(r.pair(proto.RoleGlasses))
		// A whole recording after a lost link: more frames than the limit of
		// requests, and something that is not sound.
		const frames = 1800
		for seq := range uint32(frames) {
			if err := p.conn.Write(t.Context(), websocket.MessageBinary, sound(3, seq)); err != nil {
				t.Fatal(err)
			}
			_ = p.conn.Write(t.Context(), websocket.MessageBinary, []byte{9, 9, 9})
		}
		if f := p.ask("speech.close", nil); string(f.Body) != fmt.Sprint(frames) {
			t.Errorf("speech.close saw %s frames of %d", f.Body, frames)
		}
		if !slices.IsSorted(heard) {
			t.Error("frames came out of order")
		}
	})
}

func TestTooManyRequests(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		release := make(chan struct{})
		r.hub.Handle("quick", func(context.Context, core.Client, json.RawMessage) (any, error) { return nil, nil })
		r.hub.Handle("slow", func(context.Context, core.Client, json.RawMessage) (any, error) { <-release; return nil, nil })
		p := r.join(r.pair(proto.RoleGlasses))
		answered := 0
		for p.ask("quick", nil).OK {
			answered++
		}
		if answered != requestBurst-1 { // hello was the first one
			t.Errorf("%d requests at once were answered", answered)
		}
		time.Sleep(time.Second)
		for range int(requestRate) {
			if f := p.ask("quick", nil); !f.OK {
				t.Fatalf("a second later: %+v", f)
			}
		}
		time.Sleep(time.Minute)
		for i := range maxActive + 5 {
			p.send(fmt.Sprint(i), "slow", nil)
		}
		synctest.Wait()
		if got := len(p.frames); got != 5 {
			t.Errorf("%d slow requests were refused", got)
		}
		for range 5 {
			if f := p.next(); f.code() != proto.Busy {
				t.Errorf("answer %+v", f)
			}
		}
		close(release)
		synctest.Wait()
		time.Sleep(time.Minute)
		if f := p.ask("quick", nil); f.Re == "" || !f.OK {
			t.Errorf("after the rush: %+v", f)
		}
	})
}

func TestCall(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		call := func(ctx context.Context) (string, time.Duration, error) {
			start := time.Now()
			var answer proto.ItemID
			err := r.hub.Call(ctx, proto.RolePhone, "phone.event.create", proto.PhoneEvent{}, &answer)
			return answer.ID, time.Since(start), err
		}
		if _, _, err := call(t.Context()); code(err) != proto.PhoneOffline {
			t.Errorf("no phone: %v", err)
		}
		if err := r.hub.Call(t.Context(), proto.RoleGlasses, "x", nil, nil); code(err) != proto.Unavailable {
			t.Errorf("no glasses: %v", err)
		}
		older := r.join(r.pair(proto.RolePhone))
		phone := r.join(r.pair(proto.RolePhone))

		go func() {
			req := phone.next()
			if req.Op != "phone.event.create" || req.ID == "" {
				t.Errorf("request %+v", req)
			}
			phone.write(proto.Response{Re: "something else", OK: true})
			phone.write(proto.Response{Re: req.ID, OK: true, Body: json.RawMessage(`{"id":"7"}`)})
			phone.write(proto.Response{Re: req.ID, OK: true, Body: json.RawMessage(`{"id":"8"}`)})
			phone.write(proto.Response{Re: phone.next().ID, Error: proto.Fail(proto.Denied, "no access")})
		}()
		if id, _, err := call(t.Context()); id != "7" || err != nil {
			t.Errorf("answer %q, %v", id, err)
		}
		if _, _, err := call(t.Context()); code(err) != proto.Denied {
			t.Errorf("refusal: %v", err)
		}

		if _, took, err := call(t.Context()); code(err) != proto.Internal || took != 15*time.Second {
			t.Errorf("silence: %v after %v", err, took)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
		defer cancel()
		if _, took, err := call(ctx); code(err) != proto.Internal || took != 40*time.Second {
			t.Errorf("silence with a deadline: %v after %v", err, took)
		}
		ctx, stop := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, stop)
		if _, _, err := call(ctx); err != context.Canceled {
			t.Errorf("cancelled call: %v", err)
		}

		time.AfterFunc(time.Second, func() { _ = phone.conn.CloseNow() })
		if _, took, err := call(t.Context()); code(err) != proto.Internal || took != time.Second {
			t.Errorf("lost link: %v after %v", err, took)
		}
		older.quiet()
	})
}

func TestPresenceCallbackMayCallTheClient(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		answered := make(chan error, 1)
		r.hub.OnPresence(func(from core.Client, online bool) {
			if online {
				answered <- r.hub.Call(t.Context(), from.Role, "phone.track", proto.PhoneTrack{}, nil)
			}
		})
		p := r.join(r.pair(proto.RolePhone))
		p.write(proto.Response{Re: p.next().ID, OK: true})
		if err := <-answered; err != nil {
			t.Error(err)
		}
	})
}

func TestEvents(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		first, second, phone := r.pair(proto.RoleGlasses), r.pair(proto.RoleGlasses), r.pair(proto.RolePhone)
		a, b, c := r.join(first), r.join(second), r.join(phone)
		r.open(dialing{token: r.pair(proto.RoleGlasses).Token}) // has not said hello
		r.hub.Emit(proto.RoleGlasses, "plan", map[string]int{"n": 1})
		for _, p := range []*peer{a, b} {
			if f := p.next(); f.Event != "plan" || string(f.Body) != `{"n":1}` {
				t.Errorf("event %+v", f)
			}
		}
		r.hub.EmitTo(second.DeviceID, "speech.partial", proto.SpeechPartial{Text: "при"})
		if f := b.next(); f.Event != "speech.partial" {
			t.Errorf("event %+v", f)
		}
		a.quiet()
		c.quiet()
	})
}

func TestCloseSaysGoodbyeAndStopsWork(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		stopped := false
		r.hub.HandleOnce("work", func(ctx context.Context, _ core.Client, _ json.RawMessage) (any, error) {
			<-ctx.Done()
			time.Sleep(time.Second)
			stopped = true
			return nil, ctx.Err()
		})
		glasses := r.pair(proto.RoleGlasses)
		p := r.join(glasses)
		p.send("1", "work", nil)
		synctest.Wait()
		r.hub.Close()
		if !stopped {
			t.Error("Close did not wait for the operation")
		}
		if got := p.goodbye(); got != int(websocket.StatusGoingAway) {
			t.Errorf("closed with %d", got)
		}
		if _, response, err := r.dial(dialing{token: glasses.Token}); err == nil || response.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("link after Close: %v", err)
		}
	})
}
