// Package linktest is a client of the link for tests: glasses that record speech
// and follow topics, or a phone that answers the core.
package linktest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
)

// answerWithin is long enough for a core that transcribes a recording.
const answerWithin = time.Minute

// Client is one connection. A test makes a new one to reconnect.
type Client struct {
	Welcome proto.Welcome

	t    testing.TB
	conn *websocket.Conn

	mu       sync.Mutex
	changed  chan struct{} // closed when something arrives
	answers  map[string]proto.Response
	topics   map[string]proto.TopicPush
	events   []proto.EventPush
	handlers map[string]func(body json.RawMessage) (any, error)
	ended    error
}

// Pair redeems a code from "veqri pair".
func Pair(t testing.TB, origin, code string, role proto.Role) proto.Paired {
	t.Helper()
	body, _ := json.Marshal(proto.Pair{Code: code, Name: "Test", Role: role})
	response, err := http.Post(origin+"/v1/pair", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var paired proto.Paired
	if err := json.NewDecoder(response.Body).Decode(&paired); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("pairing: %s, %v", response.Status, err)
	}
	return paired
}

// Connect opens the link and says hello.
func Connect(t testing.TB, origin, token string, role proto.Role, lang proto.Lang, topics ...string) *Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), answerWithin)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, origin+"/v1/link", &websocket.DialOptions{Subprotocols: []string{proto.Subprotocol, proto.AuthPrefix + token}})
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(1 << 24)
	c := &Client{t: t, conn: conn, changed: make(chan struct{}), answers: map[string]proto.Response{},
		topics: map[string]proto.TopicPush{}, handlers: map[string]func(json.RawMessage) (any, error){}}
	t.Cleanup(c.Cut)
	go c.read()
	hello := proto.Hello{Protocol: proto.Version, Role: role, App: "linktest", Lang: lang, TZ: "Europe/Moscow", Topics: topics}
	if err := c.Do("hello", hello, &c.Welcome); err != nil {
		t.Fatalf("hello: %v", err)
	}
	return c
}

// Cut ends the connection without a goodbye, as a lost network does.
func (c *Client) Cut() { _ = c.conn.CloseNow() }

func (c *Client) read() {
	for {
		_, data, err := c.conn.Read(context.Background())
		if err != nil {
			c.mu.Lock()
			c.ended = err
			c.wake()
			c.mu.Unlock()
			return
		}
		var frame struct {
			ID    string          `json:"id"`
			Op    string          `json:"op"`
			Re    string          `json:"re"`
			OK    bool            `json:"ok"`
			Error *proto.Error    `json:"error"`
			Topic string          `json:"topic"`
			Rev   int64           `json:"rev"`
			Event string          `json:"event"`
			Body  json.RawMessage `json:"body"`
		}
		if err := json.Unmarshal(data, &frame); err != nil {
			c.t.Errorf("the core sent %q: %v", data, err)
			continue
		}
		c.mu.Lock()
		switch {
		case frame.Op != "":
			go c.serve(proto.Request{ID: frame.ID, Op: frame.Op, Body: frame.Body}, c.handlers[frame.Op])
		case frame.Re != "":
			c.answers[frame.Re] = proto.Response{Re: frame.Re, OK: frame.OK, Body: frame.Body, Error: frame.Error}
		case frame.Topic != "":
			if frame.Rev <= c.topics[frame.Topic].Rev {
				c.t.Errorf("%s: revision %d after %d", frame.Topic, frame.Rev, c.topics[frame.Topic].Rev)
			}
			c.topics[frame.Topic] = proto.TopicPush{Topic: frame.Topic, Rev: frame.Rev, Body: frame.Body}
		default:
			c.events = append(c.events, proto.EventPush{Event: frame.Event, Body: frame.Body})
		}
		c.wake()
		c.mu.Unlock()
	}
}

// wake tells everybody who waits to look again; c.mu is held.
func (c *Client) wake() {
	close(c.changed)
	c.changed = make(chan struct{})
}

// until waits for ready, which runs with c.mu held.
func (c *Client) until(limit time.Duration, ready func() bool) error {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for {
		c.mu.Lock()
		done, ended, changed := ready(), c.ended, c.changed
		c.mu.Unlock()
		switch {
		case done:
			return nil
		case ended != nil:
			return fmt.Errorf("the link ended: %w", ended)
		}
		select {
		case <-changed:
		case <-timer.C:
			return errors.New("nothing came in time")
		}
	}
}

func (c *Client) send(frame any) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	return c.write(websocket.MessageText, data)
}

func (c *Client) write(kind websocket.MessageType, data []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return c.conn.Write(ctx, kind, data)
}

// Do sends a request and reads its answer. A refusal is a *proto.Error.
func (c *Client) Do(op string, body, answer any) error { return c.Repeat(ids.New(), op, body, answer) }

// Repeat is Do with the id of an earlier request, to ask again for its answer.
func (c *Client) Repeat(id, op string, body, answer any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	c.mu.Lock()
	delete(c.answers, id)
	c.mu.Unlock()
	if err := c.send(proto.Request{ID: id, Op: op, Body: raw}); err != nil {
		return err
	}
	var response proto.Response
	err = c.until(answerWithin, func() (come bool) {
		response, come = c.answers[id]
		return come
	})
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", op, err)
	case !response.OK:
		return response.Error
	case answer == nil:
		return nil
	}
	return json.Unmarshal(response.Body, answer)
}

// Must is Do for a request that has to work.
func (c *Client) Must(op string, body, answer any) {
	c.t.Helper()
	if err := c.Do(op, body, answer); err != nil {
		c.t.Fatalf("%s: %v", op, err)
	}
}

// Handle answers a request of the core.
func (c *Client) Handle(op string, fn func(body json.RawMessage) (any, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handlers[op] = fn
}

func (c *Client) serve(request proto.Request, fn func(json.RawMessage) (any, error)) {
	response := proto.Response{Re: request.ID, OK: true}
	if fn == nil {
		response.OK, response.Error = false, proto.Fail(proto.BadRequest, "linktest does not know "+request.Op)
	} else if answer, err := fn(request.Body); err != nil {
		response.OK, response.Error = false, proto.Fail(proto.Unavailable, err.Error())
	} else {
		response.Body, _ = json.Marshal(answer)
	}
	_ = c.send(response) // the link may be gone
}

// Watch replaces the watched topics.
func (c *Client) Watch(topics ...string) {
	c.t.Helper()
	c.Must("topics.watch", proto.Watch{Topics: topics}, nil)
}

// Topic waits until the value of a topic is good and returns it.
func Topic[T any](c *Client, name string, limit time.Duration, good func(T) bool) T {
	c.t.Helper()
	var value T
	var seen int64
	err := c.until(limit, func() bool {
		push, come := c.topics[name]
		if !come || push.Rev == seen {
			return false
		}
		seen = push.Rev
		var next T // a field that is left out must not keep its old value
		if err := json.Unmarshal(push.Body, &next); err != nil {
			c.t.Errorf("topic %s: %v", name, err)
			return false
		}
		value = next
		return good(value)
	})
	if err != nil {
		c.t.Fatalf("topic %s: %v; it is %+v", name, err, value)
	}
	return value
}

// Event waits for an event and takes it.
func Event[T any](c *Client, name string, limit time.Duration) T {
	c.t.Helper()
	var value T
	err := c.until(limit, func() bool {
		for i, push := range c.events {
			if push.Event == name {
				c.events = append(c.events[:i:i], c.events[i+1:]...)
				if err := json.Unmarshal(push.Body, &value); err != nil {
					c.t.Errorf("event %s: %v", name, err)
				}
				return true
			}
		}
		return false
	})
	if err != nil {
		c.t.Fatalf("event %s: %v", name, err)
	}
	return value
}

// Closed waits for the core to end the link and returns its close code.
func (c *Client) Closed(limit time.Duration) websocket.StatusCode {
	c.t.Helper()
	var ended error
	_ = c.until(limit, func() bool {
		ended = c.ended
		return ended != nil
	})
	if ended == nil {
		c.t.Fatal("the link is still open")
	}
	return websocket.CloseStatus(ended)
}

// Code is the code of a refusal, or "".
func Code(err error) proto.Code {
	if known, ok := errors.AsType[*proto.Error](err); ok {
		return known.Code
	}
	return ""
}

// Digits takes the code out of what "veqri pair" prints.
func Digits(printed string) string {
	line, _, _ := strings.Cut(printed, "\n")
	return strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, line)
}
