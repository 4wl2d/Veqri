// Package settings keeps the owner's preferences. The glasses and the console
// change the same ones.
package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	topic   = "settings"
	key     = "settings"
	zoneKey = "zone"

	longestCountdown = 10
)

func defaults() proto.Settings {
	return proto.Settings{
		Lang: proto.Russian, Speech: "auto", Countdown: 3, Brain: "auto", TranslateTo: proto.Russian, Hints: true,
	}
}

// Settings implements core.Settings. The values are read without a lock, so an
// OnChange callback may read them.
type Settings struct {
	store   *store.Store
	bus     core.Bus
	current atomic.Pointer[proto.Settings]
	zone    atomic.Pointer[time.Location]

	mu        sync.Mutex // held while a change is stored and announced
	listeners []func(proto.Settings)
}

var _ core.Settings = (*Settings)(nil)

func New(ctx context.Context, s *store.Store, bus core.Bus) (*Settings, error) {
	settings := &Settings{store: s, bus: bus}
	current := defaults() // a field that is not stored yet keeps its default
	if _, err := s.Get(ctx, key, &current); err != nil {
		return nil, fmt.Errorf("read the settings: %w", err)
	}
	if !valid(current) {
		current = defaults()
	}
	settings.current.Store(&current)

	var name string
	if _, err := s.Get(ctx, zoneKey, &name); err != nil {
		return nil, fmt.Errorf("read the time zone: %w", err)
	}
	zone := load(name)
	if zone == nil {
		zone = time.Local
	}
	settings.zone.Store(zone)

	bus.Topic(topic, func(context.Context, string) (any, error) { return settings.Get(), nil })
	bus.HandleOnce("settings.set", func(ctx context.Context, _ core.Client, body json.RawMessage) (any, error) {
		return settings.Set(ctx, body)
	})
	return settings, nil
}

func (s *Settings) Get() proto.Settings { return *s.current.Load() }

func (s *Settings) Zone() *time.Location { return s.zone.Load() }

// OnChange registers a callback for new settings and for a new time zone. It
// must not change the settings itself.
func (s *Settings) OnChange(fn func(proto.Settings)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, fn)
}

// Set changes the fields that are present in patch, a JSON object, and returns
// all settings.
func (s *Settings) Set(ctx context.Context, patch json.RawMessage) (proto.Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.Get()
	decoder := json.NewDecoder(bytes.NewReader(patch))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&next) != nil || !valid(next) {
		return proto.Settings{}, proto.Fail(proto.BadRequest, core.Text(s.Get().Lang,
			"Такой настройки или значения нет", "There is no such setting or value"))
	}
	if next == s.Get() {
		return next, nil
	}
	if err := s.store.Put(ctx, key, next); err != nil {
		return proto.Settings{}, fmt.Errorf("store the settings: %w", err)
	}
	s.current.Store(&next)
	s.announce()
	s.bus.Changed(topic)
	return next, nil
}

// Hello takes the time zone from the device that was used last. It is meant for
// hub.OnHello.
func (s *Settings) Hello(_ core.Client, hello proto.Hello) {
	zone := load(hello.TZ)
	s.mu.Lock()
	defer s.mu.Unlock()
	if zone == nil || zone.String() == s.Zone().String() {
		return
	}
	s.zone.Store(zone)
	// Without the stored name only the next start uses an old zone, and only
	// until a device says hello.
	_ = s.store.Put(context.Background(), zoneKey, zone.String())
	s.announce()
}

func (s *Settings) announce() {
	for _, fn := range s.listeners {
		fn(s.Get())
	}
}

// load finds a zone such as "Europe/Paris", or returns nil. Go has its own
// meaning for "" and "Local".
func load(name string) *time.Location {
	if name == "" || name == "Local" {
		return nil
	}
	zone, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	return zone
}

func valid(s proto.Settings) bool {
	languages := []proto.Lang{proto.Russian, proto.English}
	return slices.Contains(languages, s.Lang) &&
		slices.Contains(languages, s.TranslateTo) &&
		slices.Contains([]string{"auto", "ru", "en"}, s.Speech) &&
		slices.Contains([]string{"auto", string(proto.Claude), string(proto.Codex)}, s.Brain) &&
		s.Countdown >= 0 && s.Countdown <= longestCountdown
}
