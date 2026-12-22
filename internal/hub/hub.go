// Package hub is the core's side of the link: it lets paired devices in, runs
// their operations and keeps the topics they watch up to date.
package hub

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/pairing"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	callWithin  = 15 * time.Second
	closeWithin = 10 * time.Second
)

// Hub implements core.Bus and serves /v1/link.
type Hub struct {
	store    *store.Store
	registry *pairing.Registry
	log      *slog.Logger
	instance string
	revision atomic.Int64

	// ctx ends when Close begins. Work that outlives a connection uses it.
	ctx    context.Context
	cancel context.CancelFunc
	work   sync.WaitGroup

	gate sync.Mutex // see admit; taken before mu

	mu         sync.Mutex
	closed     bool
	ops        map[string]operation
	loaders    map[string]loader
	topics     map[string]*topic // the watched ones
	clients    map[*client]bool
	opened     int64 // connections so far
	running    map[receiptKey]*onceCall
	guards     map[string]*pairing.Guard // wrong tokens by address
	lang       proto.Lang                // of the client that came last
	onHello    []func(core.Client, proto.Hello)
	onPresence []func(core.Client, bool)
	onAudio    []func(core.Client, proto.AudioFrame)
	arrivals   []arrival
	announcing bool
}

var _ core.Bus = (*Hub)(nil)

type arrival struct {
	from   core.Client
	online bool
}

func New(s *store.Store, registry *pairing.Registry, log *slog.Logger) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	return &Hub{
		store: s, registry: registry, log: log, instance: ids.New(),
		ctx: ctx, cancel: cancel,
		ops:     map[string]operation{},
		loaders: map[string]loader{},
		topics:  map[string]*topic{},
		clients: map[*client]bool{},
		running: map[receiptKey]*onceCall{},
		guards:  map[string]*pairing.Guard{},
	}
}

// Close says goodbye to every client and waits for running operations, whose
// context has ended. The store must stay open until Close returns.
func (h *Hub) Close() {
	h.mu.Lock()
	for c := range h.clients {
		c.end(int(websocket.StatusGoingAway), "restarting")
	}
	h.closed = true
	h.mu.Unlock()
	h.cancel()

	done := make(chan struct{})
	go func() {
		h.work.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(closeWithin):
		h.log.Warn("some operations did not stop in time")
	}
}

// start runs fn in a goroutine that Close waits for. h.mu must be held. After
// Close it returns false and runs nothing.
func (h *Hub) start(fn func()) bool {
	if h.closed {
		return false
	}
	h.work.Go(fn)
	return true
}

// Disconnect closes the links of a device. Call it after the device was revoked.
func (h *Hub) Disconnect(deviceID string, code int, reason string) {
	h.gate.Lock()
	defer h.gate.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if c.from.DeviceID == deviceID {
			c.end(code, reason)
		}
	}
}

// OnHello registers a callback for what a client says about itself. It runs
// before the client gets its topics and must be quick.
func (h *Hub) OnHello(fn func(from core.Client, hello proto.Hello)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onHello = append(h.onHello, fn)
}

// OnPresence calls fn with true for every new link of a device, also when it
// replaces one that was still open, and with false when the last one is gone.
func (h *Hub) OnPresence(fn func(from core.Client, online bool)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onPresence = append(h.onPresence, fn)
}

func (h *Hub) OnAudio(fn func(from core.Client, frame proto.AudioFrame)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onAudio = append(h.onAudio, fn)
}

func (h *Hub) Online(role proto.Role) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.newest(role) != nil
}

// Connected reports whether the device is connected.
func (h *Hub) Connected(deviceID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if c.online && c.from.DeviceID == deviceID {
			return true
		}
	}
	return false
}

// newest returns the client of the role that connected last, or nil. h.mu must
// be held.
func (h *Hub) newest(role proto.Role) *client {
	var found *client
	for c := range h.clients {
		if c.online && c.from.Role == role && (found == nil || c.number > found.number) {
			found = c
		}
	}
	return found
}

func (h *Hub) Emit(role proto.Role, event string, body any) {
	h.emit(event, body, func(c *client) bool { return c.from.Role == role })
}

func (h *Hub) EmitTo(deviceID, event string, body any) {
	h.emit(event, body, func(c *client) bool { return c.from.DeviceID == deviceID })
}

func (h *Hub) emit(event string, body any, to func(*client) bool) {
	raw, err := json.Marshal(body)
	if err != nil {
		h.log.Error("cannot encode an event", "event", event, "error", err)
		return
	}
	frame := encode(proto.EventPush{Event: event, Body: raw})
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if c.online && to(c) {
			c.send(frame)
		}
	}
}

func (h *Hub) Call(ctx context.Context, role proto.Role, op string, body, answer any) error {
	if _, limited := ctx.Deadline(); !limited {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, callWithin)
		defer cancel()
	}
	raw := json.RawMessage("{}")
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return err
		}
	}
	h.mu.Lock()
	c, lang := h.newest(role), h.lang
	h.mu.Unlock()
	if c == nil {
		return offline(role, lang)
	}

	id := ids.New()
	reply := c.expect(id)
	defer c.forget(id)
	c.send(encode(proto.Request{ID: id, Op: op, Body: raw}))
	select {
	case r := <-reply:
		if !r.OK {
			if r.Error == nil {
				return noAnswer(role, lang)
			}
			return r.Error
		}
		if answer == nil {
			return nil
		}
		return json.Unmarshal(r.Body, answer)
	case <-c.ctx.Done():
		return noAnswer(role, lang)
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return noAnswer(role, lang)
		}
		return ctx.Err()
	}
}

func offline(role proto.Role, lang proto.Lang) error {
	if role == proto.RolePhone {
		return proto.Fail(proto.PhoneOffline, core.Text(lang,
			"Телефон не на связи. Откройте на нём VEQRI.", "The phone is offline. Open VEQRI on it."))
	}
	return proto.Fail(proto.Unavailable, core.Text(lang,
		"Устройство не на связи.", "The device is offline."))
}

// noAnswer is for a call that was sent: nobody knows whether it was carried
// out, so its code differs from the one of a call that never left.
func noAnswer(role proto.Role, lang proto.Lang) error {
	if role == proto.RolePhone {
		return proto.Fail(proto.Internal, core.Text(lang,
			"Телефон не ответил. Проверьте на нём, что получилось.", "The phone did not answer. Check on it what was done."))
	}
	return proto.Fail(proto.Internal, core.Text(lang,
		"Устройство не ответило.", "The device did not answer."))
}

// join makes the client the only one of its device. It returns false when the
// device has already opened a newer connection.
func (h *Hub) join(c *client, lang proto.Lang) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.ending.Load() {
		return false
	}
	h.lang = lang
	if c.online {
		return true
	}
	for other := range h.clients {
		if other == c || other.from.DeviceID != c.from.DeviceID {
			continue
		}
		if other.online && other.number > c.number {
			c.end(proto.CloseReplaced, "replaced")
			return false
		}
		if other.number < c.number {
			h.retire(other)
			other.end(proto.CloseReplaced, "replaced")
		}
	}
	c.online = true
	h.announce(c.from, true)
	return true
}

// retire stops the pushes to a client and reports whether it was online. h.mu
// must be held.
func (h *Hub) retire(c *client) bool {
	was := c.online
	c.online = false
	for name := range c.watched {
		h.unwatch(c, name)
	}
	return was
}

func (h *Hub) leave(c *client) {
	h.mu.Lock()
	was := h.retire(c)
	delete(h.clients, c)
	if was {
		h.announce(c.from, false)
	}
	h.mu.Unlock()
	if !was {
		return
	}
	if err := h.registry.Seen(context.WithoutCancel(h.ctx), c.from.DeviceID); err != nil {
		h.log.Warn("cannot store when a device was seen", "error", err)
	}
}

// announce queues a presence change. The callbacks run one at a time in their
// own goroutine, so they may call the client that has just arrived. h.mu must be
// held.
func (h *Hub) announce(from core.Client, online bool) {
	h.arrivals = append(h.arrivals, arrival{from, online})
	if !h.announcing {
		h.announcing = h.start(h.tell)
	}
}

func (h *Hub) tell() {
	for {
		h.mu.Lock()
		if len(h.arrivals) == 0 {
			h.announcing = false
			h.mu.Unlock()
			return
		}
		next, callbacks := h.arrivals[0], h.onPresence
		h.arrivals = h.arrivals[1:]
		h.mu.Unlock()
		for _, fn := range callbacks {
			fn(next.from, next.online)
		}
	}
}

// encode writes a frame of the proto package, which cannot fail.
func encode(frame any) []byte {
	data, err := json.Marshal(frame)
	if err != nil {
		panic(err)
	}
	return data
}
