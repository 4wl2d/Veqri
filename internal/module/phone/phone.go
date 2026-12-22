// Package phone is the core's side of the companion app: what the phone last
// reported and what the core may ask it to do. Notifications and positions stay
// in memory and are gone after a restart.
package phone

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

const (
	callTime   = 10 * time.Second // an answer from the phone
	locateTime = 8 * time.Second  // a fresh position, when the last one is too old
	trackEvery = 2                // seconds between positions
)

type Phone struct {
	bus      core.Bus
	settings core.Settings
	log      *slog.Logger

	mu         sync.Mutex
	state      *proto.PhoneState
	threads    []thread // newest first
	ringing    bool
	place      proto.Location
	moved      chan struct{} // closed when place changes
	onLocation []func(proto.Location)

	following bool // Track
	asking    int  // calls of Location that wait for the phone
	told      tracking
	telling   sync.Mutex // one phone.track at a time, so the last wish wins
}

// tracking is what the phone was told about its position.
type tracking int

const (
	trackOff tracking = iota
	trackOn
	trackUnsure // the answer was lost, or the phone has reconnected
)

func New(bus core.Bus, settings core.Settings, log *slog.Logger) *Phone {
	p := &Phone{bus: bus, settings: settings, log: log, moved: make(chan struct{})}
	bus.Handle("phone.state", p.setState)
	bus.Handle("phone.notifications", p.setNotifications)
	bus.Handle("phone.location", p.setLocation)
	bus.OnPresence(p.presence)
	return p
}

func (p *Phone) text(ru, en string) string { return core.Text(p.settings.Get().Lang, ru, en) }

// read accepts a report from the companion and from nobody else.
func (p *Phone) read(from core.Client, body json.RawMessage, into any) error {
	if from.Role != proto.RolePhone {
		return proto.Fail(proto.Denied, p.text("Это сообщает только телефон", "Only the phone reports this"))
	}
	if err := json.Unmarshal(body, into); err != nil {
		return proto.Fail(proto.BadRequest, p.text("Непонятные данные с телефона", "The phone sent something unreadable"))
	}
	return nil
}

func (p *Phone) setState(_ context.Context, from core.Client, body json.RawMessage) (any, error) {
	var state proto.PhoneState
	if err := p.read(from, body, &state); err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.state = &state
	p.mu.Unlock()
	p.changed("now", "modules", "view:media", "view:messages")
	return struct{}{}, nil
}

func (p *Phone) setNotifications(_ context.Context, from core.Client, body json.RawMessage) (any, error) {
	var list proto.PhoneNotifications
	if err := p.read(from, body, &list); err != nil {
		return nil, err
	}
	items := group(list.Items)
	p.setThreads(func([]thread) []thread { return items })
	return struct{}{}, nil
}

// setThreads replaces the messages and refreshes every screen that shows one,
// also of a message that has just gone.
func (p *Phone) setThreads(change func([]thread) []thread) {
	p.mu.Lock()
	before := p.threads
	after := change(before)
	p.threads = after
	p.mu.Unlock()
	p.changed("modules", "view:messages")
	for _, list := range [][]thread{before, after} {
		for _, t := range list {
			p.changed("view:"+t.path(), "view:"+t.path()+"/reply")
		}
	}
}

func (p *Phone) setLocation(_ context.Context, from core.Client, body json.RawMessage) (any, error) {
	var place proto.Location
	if err := p.read(from, body, &place); err != nil {
		return nil, err
	}
	if math.Abs(place.Lat) > 90 || math.Abs(place.Lon) > 180 || place.Accuracy < 0 {
		return nil, proto.Fail(proto.BadRequest, p.text("Такого места нет", "There is no such place"))
	}
	if now := time.Now(); place.At.IsZero() || place.At.After(now) {
		place.At = now
	}
	p.mu.Lock()
	if place.At.Before(p.place.At) {
		p.mu.Unlock()
		return struct{}{}, nil
	}
	p.place = place
	close(p.moved)
	p.moved = make(chan struct{})
	listeners := p.onLocation
	p.mu.Unlock()
	for _, fn := range listeners {
		fn(place)
	}
	return struct{}{}, nil
}

func (p *Phone) presence(from core.Client, online bool) {
	if from.Role != proto.RolePhone {
		return
	}
	p.mu.Lock()
	p.ringing = false
	if online && p.told != trackOff {
		p.told = trackUnsure
	}
	p.mu.Unlock()
	if online {
		p.syncTracking()
	}
	p.changed("now", "modules", "view:media", "view:messages")
}

func (p *Phone) changed(topics ...string) {
	for _, topic := range topics {
		p.bus.Changed(topic)
	}
}

func (p *Phone) online() bool { return p.bus.Online(proto.RolePhone) }

// Home shows the phone once one has been connected.
func (p *Phone) Home(_ context.Context, now *proto.Now) {
	online := p.online()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !online && p.state == nil {
		return
	}
	now.Phone = &proto.PhoneStatus{Online: online}
	if p.state != nil {
		now.Phone.Battery, now.Phone.Charging = p.state.Battery, p.state.Charging
	}
}

// Location returns the last position if it is young enough. Otherwise it asks
// the phone for a new one and waits a few seconds, or until ctx ends.
func (p *Phone) Location(ctx context.Context, maxAge time.Duration) (proto.Location, bool) {
	place, moved, ok := p.recent(maxAge)
	if ok || !p.online() || !p.allows("location") {
		return place, ok
	}
	p.ask(+1)
	defer p.ask(-1)
	timer := time.NewTimer(locateTime)
	defer timer.Stop()
	for {
		select {
		case <-moved:
			if place, moved, ok = p.recent(maxAge); ok {
				return place, true
			}
		case <-timer.C:
			return proto.Location{}, false
		case <-ctx.Done():
			return proto.Location{}, false
		}
	}
}

// allows is false only when the companion says that the owner has not allowed it.
func (p *Phone) allows(what string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == nil {
		return true
	}
	allowed, known := p.state.Permissions[what]
	return allowed || !known
}

func (p *Phone) recent(maxAge time.Duration) (proto.Location, <-chan struct{}, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.place.At.IsZero() || time.Since(p.place.At) > maxAge {
		return proto.Location{}, p.moved, false
	}
	return p.place, p.moved, true
}

// OnLocation registers a receiver of every position the phone sends. It must
// not block.
func (p *Phone) OnLocation(fn func(proto.Location)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onLocation = append(p.onLocation, fn)
}

// Track makes the phone send its position every few seconds until it is turned
// off. A phone that was away is told when it comes back.
func (p *Phone) Track(on bool) {
	p.mu.Lock()
	p.following = on
	p.mu.Unlock()
	p.syncTracking()
}

func (p *Phone) ask(n int) {
	p.mu.Lock()
	p.asking += n
	p.mu.Unlock()
	p.syncTracking()
}

func (p *Phone) syncTracking() {
	go func() {
		p.telling.Lock()
		defer p.telling.Unlock()
		p.mu.Lock()
		want := trackOff
		if p.following || p.asking > 0 {
			want = trackOn
		}
		done := p.told == want
		p.mu.Unlock()
		if done {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), callTime)
		defer cancel()
		err := p.bus.Call(ctx, proto.RolePhone, "phone.track", proto.PhoneTrack{On: want == trackOn, Every: trackEvery}, nil)
		if err != nil {
			want = trackUnsure
			p.log.Debug("the phone did not confirm tracking", "error", err)
		}
		p.mu.Lock()
		p.told = want
		p.mu.Unlock()
	}()
}

// errUnsure means the phone may or may not have done what it was asked.
var errUnsure = errors.New("the phone did not answer")

// call asks the phone to do something. The error is a refusal of the phone,
// phone_offline when nothing was sent, or errUnsure.
func (p *Phone) call(ctx context.Context, op string, body any) error {
	ctx, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	err := p.bus.Call(ctx, proto.RolePhone, op, body, nil)
	var refusal *proto.Error
	if errors.As(err, &refusal) && refusal.Code != proto.Internal {
		return refusal
	}
	if err != nil {
		p.log.Warn("the phone did not confirm a request", "op", op, "error", err)
		return errUnsure
	}
	return nil
}

func (p *Phone) unsure() error {
	return proto.Fail(proto.Unavailable, p.text("Телефон не ответил. Попробуйте ещё раз", "The phone did not answer. Try again"))
}
