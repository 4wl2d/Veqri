package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/veqri/veqri/internal/buildinfo"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/pairing"
	"github.com/veqri/veqri/internal/proto"
)

const (
	helloWithin = 10 * time.Second
	pingEvery   = 20 * time.Second
	deadAfter   = 45 * time.Second
	writeWithin = 30 * time.Second

	maxFrame   = 1 << 20 // the phone sends whole lists
	maxID      = 64
	maxTopics  = 64
	maxActive  = 64  // requests of one client at a time
	maxWaiting = 256 // answers and events for a client that does not read
	wrongTries = 20  // tokens a minute from one address

	requestRate  = 30.0 // a second
	requestBurst = 120.0
)

// client is one connection.
type client struct {
	hub    *Hub
	conn   *websocket.Conn
	from   core.Client
	number int64
	// ctx ends with the connection, and cancel ends the connection at once.
	ctx    context.Context
	cancel context.CancelFunc
	silent *time.Timer // cancels after deadAfter without traffic
	ending atomic.Bool // a goodbye was sent; what still arrives is ignored
	active atomic.Int32

	// Only the reading goroutine uses these.
	lang   proto.Lang
	tokens float64
	filled time.Time

	// Guarded by hub.mu.
	online  bool // said hello and was not replaced
	watched map[string]bool

	mu     sync.Mutex
	queue  [][]byte          // answers, events and calls, in order
	values map[string][]byte // the newest unsent push of each topic
	order  []string          // keys of values, oldest first
	calls  map[string]chan proto.Response
	wake   chan struct{}
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	address, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		address = r.RemoteAddr
	}
	h.mu.Lock()
	if guard := h.guards[address]; guard != nil && guard.Locked() {
		h.mu.Unlock()
		http.Error(w, "too many unknown tokens", http.StatusTooManyRequests)
		return
	}
	if h.closed {
		h.mu.Unlock()
		http.Error(w, "restarting", http.StatusServiceUnavailable)
		return
	}
	h.work.Add(1)
	defer h.work.Done()
	h.opened++
	number := h.opened
	h.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &client{
		hub: h, number: number, ctx: ctx, cancel: cancel,
		tokens: requestBurst, filled: time.Now(),
		watched: map[string]bool{}, values: map[string][]byte{}, calls: map[string]chan proto.Response{},
		wake: make(chan struct{}, 1),
	}
	c.silent = time.AfterFunc(deadAfter, cancel)
	defer c.silent.Stop()

	token, version := credentials(r)
	c.conn, err = websocket.Accept(w, r, &websocket.AcceptOptions{
		// A browser drops the connection without a close code unless one of its
		// subprotocols is accepted, so an unknown version is accepted first.
		Subprotocols: []string{version},
		// Any page may connect: the token decides, and it is never in a cookie.
		InsecureSkipVerify: true,
		OnPingReceived:     func(context.Context, []byte) bool { c.heard(); return true },
		OnPongReceived:     func(context.Context, []byte) { c.heard() },
	})
	if err != nil {
		return // Accept has answered
	}
	defer c.conn.CloseNow()
	c.conn.SetReadLimit(maxFrame)
	if version != proto.Subprotocol {
		_ = c.conn.Close(proto.CloseVersion, "this core speaks "+proto.Subprotocol)
		return
	}

	if err := h.admit(c, token, address); err != nil {
		code, reason := websocket.StatusInternalError, "try again"
		switch {
		case errors.Is(err, pairing.ErrUnknown):
			h.wrongToken(address)
			code, reason = proto.CloseUnauthorized, "unknown token"
		case errors.Is(err, pairing.ErrRevoked):
			code, reason = proto.CloseRevoked, "revoked"
		case errors.Is(err, errClosed):
			code, reason = websocket.StatusGoingAway, "restarting"
		default:
			h.log.Error("cannot check a token", "error", err)
		}
		_ = c.conn.Close(code, reason)
		return
	}
	defer h.leave(c)
	log := h.log.With("device", c.from.DeviceID, "role", c.from.Role)
	log.Info("device connected", "origin", r.Header.Get("Origin"))
	err = c.read()
	log.Info("device left", "code", int(websocket.CloseStatus(err)))
}

var errClosed = errors.New("the hub is closed")

// admit finds the device and lists its connection. No Disconnect can come in
// between, so a revoked device never stays.
func (h *Hub) admit(c *client, token, address string) error {
	h.gate.Lock()
	defer h.gate.Unlock()
	device, err := h.registry.Authenticate(h.ctx, token)
	if err != nil {
		return err
	}
	if device.Role == proto.RoleConsole && !loopback(address) {
		return pairing.ErrUnknown
	}
	c.from = core.Client{DeviceID: device.ID, Role: device.Role}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return errClosed
	}
	h.clients[c] = true
	h.start(c.write)
	h.start(c.ping)
	return nil
}

// credentials finds the device token and the protocol version the client offers.
// Browsers cannot set headers, so they send the token as a subprotocol.
func credentials(r *http.Request) (token, version string) {
	for _, line := range r.Header.Values("Sec-WebSocket-Protocol") {
		for offer := range strings.SplitSeq(line, ",") {
			offer = strings.TrimSpace(offer)
			if secret, ok := strings.CutPrefix(offer, proto.AuthPrefix); ok {
				token = secret
			} else if version != proto.Subprotocol && strings.HasPrefix(offer, "veqri.v") {
				version = offer
			}
		}
	}
	if scheme, secret, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		token = strings.TrimSpace(secret)
	}
	return token, version
}

func loopback(address string) bool {
	ip := net.ParseIP(address)
	return ip != nil && ip.IsLoopback()
}

func (h *Hub) wrongToken(address string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for known, guard := range h.guards {
		if guard.Idle() {
			delete(h.guards, known)
		}
	}
	if h.guards[address] == nil {
		h.guards[address] = &pairing.Guard{Max: wrongTries}
	}
	h.guards[address].Fail()
}

// end says goodbye in the background. hub.mu must be held.
func (c *client) end(code int, reason string) {
	if c.ending.Swap(true) {
		return
	}
	if !c.hub.start(func() {
		_ = c.conn.Close(websocket.StatusCode(code), reason)
		c.cancel()
	}) {
		c.cancel()
	}
}

func (c *client) heard() { c.silent.Reset(deadAfter) }

func (c *client) read() error {
	hello := time.AfterFunc(helloWithin, func() {
		c.hub.mu.Lock()
		defer c.hub.mu.Unlock()
		if !c.online {
			c.end(int(websocket.StatusPolicyViolation), "say hello first")
		}
	})
	defer hello.Stop()
	for {
		kind, data, err := c.conn.Read(c.ctx)
		if err != nil {
			return err
		}
		c.heard()
		if c.ending.Load() {
			continue // until the goodbye is complete
		}
		if kind == websocket.MessageBinary {
			c.audio(data)
		} else {
			c.text(data)
		}
	}
}

// audio delivers sound before the next frame is read, so everything sent before
// speech.close is there when speech.close is handled.
func (c *client) audio(data []byte) {
	frame, err := proto.DecodeAudio(data)
	if err != nil {
		return
	}
	c.hub.mu.Lock()
	online, receivers := c.online, c.hub.onAudio
	c.hub.mu.Unlock()
	if !online {
		return
	}
	for _, fn := range receivers {
		fn(c.from, frame)
	}
}

func (c *client) text(data []byte) {
	var frame struct {
		proto.Request
		Re    string       `json:"re"`
		OK    bool         `json:"ok"`
		Error *proto.Error `json:"error"`
	}
	if err := json.Unmarshal(data, &frame); err != nil {
		c.hub.mu.Lock()
		c.end(int(websocket.StatusInvalidFramePayloadData), "not a frame of the protocol")
		c.hub.mu.Unlock()
		return
	}
	if frame.Re != "" {
		c.answered(proto.Response{Re: frame.Re, OK: frame.OK, Body: frame.Body, Error: frame.Error})
		return
	}
	req := frame.Request
	switch {
	case req.ID == "" || len(req.ID) > maxID:
		c.refuse(req, proto.BadRequest, "Запрос без номера", "The request has no id")
	case !c.allowed():
		c.refuse(req, proto.Busy, "Слишком много запросов. Подождите немного.", "Too many requests. Wait a little.")
	case req.Op == "hello":
		c.hello(req)
	case !c.joined():
		c.refuse(req, proto.BadRequest, "Сначала нужно представиться", "Say hello first")
	case req.Op == "topics.watch":
		var watch proto.Watch
		if json.Unmarshal(req.Body, &watch) != nil || len(watch.Topics) > maxTopics {
			c.refuse(req, proto.BadRequest, "Неверный список тем", "Bad list of topics")
			return
		}
		c.reply(req, struct{}{})
		c.hub.watch(c, watch.Topics)
	default:
		c.run(req)
	}
}

func (c *client) joined() bool {
	c.hub.mu.Lock()
	defer c.hub.mu.Unlock()
	return c.online
}

func (c *client) hello(req proto.Request) {
	var hello proto.Hello
	err := json.Unmarshal(req.Body, &hello)
	if err == nil && hello.Protocol != proto.Version {
		c.hub.mu.Lock()
		c.end(proto.CloseVersion, "this core speaks "+proto.Subprotocol)
		c.hub.mu.Unlock()
		return
	}
	if err != nil || hello.Role != c.from.Role || len(hello.Topics) > maxTopics {
		c.refuse(req, proto.BadRequest, "Неверное приветствие", "Bad hello")
		return
	}
	c.lang = hello.Lang
	c.hub.mu.Lock()
	callbacks := c.hub.onHello
	c.hub.mu.Unlock()
	for _, fn := range callbacks {
		fn(c.from, hello)
	}
	build, _ := buildinfo.Current()
	// The answer is queued before the client counts as online, so nothing can
	// overtake it.
	c.reply(req, proto.Welcome{
		Server: "veqri/" + build.Version, Instance: c.hub.instance,
		Now: time.Now().UTC().Truncate(time.Millisecond), Protocol: proto.Version,
	})
	if c.hub.join(c, hello.Lang) {
		c.hub.watch(c, nil) // a second hello gets every value again
		c.hub.watch(c, hello.Topics)
	}
}

// allowed limits requests, not audio: after a lost link the client sends a whole
// recording at once.
func (c *client) allowed() bool {
	now := time.Now()
	c.tokens = min(requestBurst, c.tokens+now.Sub(c.filled).Seconds()*requestRate)
	c.filled = now
	if c.tokens < 1 {
		return false
	}
	c.tokens--
	return true
}

func (c *client) reply(req proto.Request, body any) {
	c.send(encode(proto.Response{Re: req.ID, OK: true, Body: encode(body)}))
}

func (c *client) refuse(req proto.Request, code proto.Code, ru, en string) {
	c.send(encode(refusal(req, code, core.Text(c.lang, ru, en))))
}

func refusal(req proto.Request, code proto.Code, message string) proto.Response {
	return proto.Response{Re: req.ID, Error: proto.Fail(code, message)}
}

// expect registers a call to the client.
func (c *client) expect(id string) <-chan proto.Response {
	reply := make(chan proto.Response, 1)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls[id] = reply
	return reply
}

func (c *client) forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.calls, id)
}

func (c *client) answered(r proto.Response) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if reply := c.calls[r.Re]; reply != nil {
		delete(c.calls, r.Re)
		reply <- r
	}
}

// send queues a frame that must arrive. A client that does not read for so long
// loses the connection instead; after it returns it gets every topic anew.
func (c *client) send(frame []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.queue) >= maxWaiting {
		c.cancel()
		return
	}
	c.queue = append(c.queue, frame)
	c.poke()
}

// offer queues the value of a topic in place of an older one that is not sent
// yet.
func (c *client) offer(topic string, frame []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.values[topic] == nil {
		c.order = append(c.order, topic)
	}
	c.values[topic] = frame
	c.poke()
}

// withdraw drops the unsent value of a topic that is no longer watched.
func (c *client) withdraw(topic string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.values, topic)
}

func (c *client) poke() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// next takes the next frame to send, or nil. Answers go before topics.
func (c *client) next() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.queue) > 0 {
		frame := c.queue[0]
		c.queue = c.queue[1:]
		return frame
	}
	for len(c.order) > 0 {
		topic := c.order[0]
		c.order = c.order[1:]
		if frame := c.values[topic]; frame != nil {
			delete(c.values, topic)
			return frame
		}
	}
	return nil
}

func (c *client) write() {
	for {
		frame := c.next()
		if frame == nil {
			select {
			case <-c.wake:
				continue
			case <-c.ctx.Done():
				return
			}
		}
		ctx, cancel := context.WithTimeout(c.ctx, writeWithin)
		err := c.conn.Write(ctx, websocket.MessageText, frame)
		cancel()
		if err != nil {
			if !c.ending.Load() {
				c.cancel()
			}
			return
		}
	}
}

func (c *client) ping() {
	ticker := time.NewTicker(pingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
		case <-c.ctx.Done():
			return
		}
		ctx, cancel := context.WithTimeout(c.ctx, pingEvery)
		_ = c.conn.Ping(ctx) // c.silent decides whether the link is dead
		cancel()
	}
}
