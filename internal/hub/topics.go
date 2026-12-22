package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/proto"
)

const (
	pushEvery  = 125 * time.Millisecond
	loadWithin = 15 * time.Second
	loadAgain  = 2 * time.Second
)

type loader func(ctx context.Context, name string) (any, error)

// topic is a topic that somebody watches.
type topic struct {
	name string
	load loader

	// Guarded by Hub.mu.
	watchers map[*client]int64 // the revision each of them got last
	stale    bool              // it may have changed since the last load began
	pumping  bool              // a goroutine loads it
	revision int64
	frame    []byte // the push of this revision, nil before the first load

	body []byte // of this revision; only the pumping goroutine uses it
}

func (h *Hub) Topic(name string, load func(ctx context.Context, name string) (any, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.loaders[name] != nil {
		panic("topic " + name + " is registered twice")
	}
	h.loaders[name] = load
}

// find returns how to load a topic, or nil. h.mu must be held.
func (h *Hub) find(name string) loader {
	if load := h.loaders[name]; load != nil {
		return load
	}
	family, _, ok := strings.Cut(name, ":")
	if !ok {
		return nil
	}
	return h.loaders[family+":"]
}

func (h *Hub) Watched(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.topics[name] != nil
}

func (h *Hub) Changed(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.topics[name]; t != nil {
		h.refresh(t)
	}
}

// watch replaces the topics of a client. The new ones are loaded and pushed.
func (h *Hub) watch(c *client, names []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for name := range c.watched {
		if !slices.Contains(names, name) {
			h.unwatch(c, name)
		}
	}
	if !c.online {
		return
	}
	for _, name := range names {
		if c.watched[name] {
			continue
		}
		t := h.topics[name]
		if t == nil {
			load := h.find(name)
			if load == nil {
				// A newer client may know topics that this core does not have.
				h.log.Info("a client watches an unknown topic", "topic", kind(name), "role", c.from.Role)
				continue
			}
			t = &topic{name: name, load: load, watchers: map[*client]int64{}}
			h.topics[name] = t
		}
		c.watched[name] = true
		t.watchers[c] = 0
		t.give(c)
		h.refresh(t)
	}
}

// unwatch must be called with h.mu held.
func (h *Hub) unwatch(c *client, name string) {
	delete(c.watched, name)
	c.withdraw(name)
	if t := h.topics[name]; t != nil {
		delete(t.watchers, c)
		if len(t.watchers) == 0 {
			delete(h.topics, name)
		}
	}
}

// give pushes the current value to a watcher that does not have it. Hub.mu must
// be held.
func (t *topic) give(c *client) {
	if t.watchers[c] != t.revision {
		t.watchers[c] = t.revision
		c.offer(t.name, t.frame)
	}
}

// refresh loads the topic soon. h.mu must be held.
func (h *Hub) refresh(t *topic) {
	t.stale = true
	if !t.pumping {
		t.pumping = h.start(func() { h.pump(t) })
	}
}

// pump loads and pushes a topic until it is up to date. The first change goes
// out at once; the ones that follow within pushEvery go out together.
func (h *Hub) pump(t *topic) {
	for {
		h.mu.Lock()
		if !t.stale || len(t.watchers) == 0 {
			t.pumping = false
			h.mu.Unlock()
			return
		}
		t.stale = false
		h.mu.Unlock()

		pause := time.NewTimer(pushEvery)
		if err := h.push(t); err != nil && h.ctx.Err() == nil {
			var known *proto.Error
			if errors.As(err, &known) && known.Code != proto.Internal {
				h.log.Info("a topic has no value", "topic", kind(t.name), "code", known.Code)
			} else {
				h.log.Error("cannot load a topic", "topic", kind(t.name), "error", err)
				h.mu.Lock()
				t.stale = true
				h.mu.Unlock()
				pause.Reset(loadAgain)
			}
		}
		select {
		case <-pause.C:
		case <-h.ctx.Done():
			pause.Stop()
			return
		}
	}
}

// push loads the topic and gives it to the watchers that do not have it yet.
func (h *Hub) push(t *topic) error {
	body, err := h.load(t)
	if err != nil {
		return err
	}
	changed := !bytes.Equal(body, t.body)
	var revision int64
	var frame []byte
	if changed {
		t.body = body
		revision = h.revision.Add(1)
		frame = encode(proto.TopicPush{Topic: t.name, Rev: revision, Body: body})
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if changed {
		t.revision, t.frame = revision, frame
	}
	for c := range t.watchers {
		t.give(c)
	}
	return nil
}

func (h *Hub) load(t *topic) (body []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	ctx, cancel := context.WithTimeout(h.ctx, loadWithin)
	defer cancel()
	value, err := t.load(ctx, t.name)
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

// kind is the topic without its id or path.
func kind(name string) string {
	kind, _, _ := strings.Cut(name, ":")
	return kind
}
