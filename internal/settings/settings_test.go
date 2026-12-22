package settings

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

type bus struct {
	core.Bus
	set     core.Handler
	load    func(context.Context, string) (any, error)
	changes int
}

func (b *bus) HandleOnce(_ string, h core.Handler)                             { b.set = h }
func (b *bus) Topic(_ string, load func(context.Context, string) (any, error)) { b.load = load }
func (b *bus) Changed(string)                                                  { b.changes++ }

func open(t *testing.T, path string) (*Settings, *bus, *store.Store) {
	t.Helper()
	db, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	b := &bus{}
	s, err := New(t.Context(), db, b)
	if err != nil {
		t.Fatal(err)
	}
	return s, b, db
}

func TestPatchChangesOnlyTheGivenFieldsAndSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "veqri.db")
	s, b, db := open(t, path)
	want := proto.Settings{Lang: proto.Russian, Speech: "auto", Countdown: 3, Brain: "auto", TranslateTo: proto.Russian, Hints: true}
	if s.Get() != want {
		t.Fatalf("defaults %+v", s.Get())
	}
	var heard []proto.Settings
	s.OnChange(func(proto.Settings) { heard = append(heard, s.Get()) })

	want.Countdown, want.Hints = 0, false
	answer, err := b.set(t.Context(), core.Client{}, json.RawMessage(`{"countdown":0,"hints":false}`))
	if err != nil || answer != want || s.Get() != want {
		t.Fatalf("answer %+v, settings %+v, err %v", answer, s.Get(), err)
	}
	if value, err := b.load(t.Context(), "settings"); err != nil || value != want {
		t.Errorf("topic %+v, err %v", value, err)
	}
	if len(heard) != 1 || heard[0] != want || b.changes != 1 {
		t.Errorf("listeners heard %+v, %d pushes", heard, b.changes)
	}
	if _, err := s.Set(t.Context(), json.RawMessage(`{"countdown":0}`)); err != nil || len(heard) != 1 || b.changes != 1 {
		t.Errorf("a patch without a change: err %v, heard %d, pushes %d", err, len(heard), b.changes)
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := open(t, path); again.Get() != want {
		t.Errorf("after a restart %+v", again.Get())
	}
}

func TestBadPatchChangesNothing(t *testing.T) {
	s, b, _ := open(t, ":memory:")
	before := s.Get()
	for _, patch := range []string{
		``, `[]`, `7`, `{"lang":"de"}`, `{"lang":""}`, `{"translateTo":"fr"}`, `{"speech":"en-US"}`, `{"brain":"other"}`,
		`{"countdown":-1}`, `{"countdown":11}`, `{"countdown":1.5}`, `{"countdown":"3"}`, `{"hints":1}`,
		`{"countdown":5,"colour":"green"}`,
	} {
		_, err := s.Set(t.Context(), json.RawMessage(patch))
		var known *proto.Error
		if !errors.As(err, &known) || known.Code != proto.BadRequest {
			t.Errorf("%s: %v", patch, err)
		}
	}
	if s.Get() != before || b.changes != 0 {
		t.Errorf("settings %+v, %d pushes", s.Get(), b.changes)
	}
}

func TestChangeThatIsNotStoredIsNotUsed(t *testing.T) {
	s, _, db := open(t, ":memory:")
	_ = db.Close()
	if _, err := s.Set(t.Context(), json.RawMessage(`{"lang":"en"}`)); err == nil || s.Get().Lang != proto.Russian {
		t.Errorf("settings %+v, err %v", s.Get(), err)
	}
}

func TestZoneComesFromTheLastDevice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "veqri.db")
	s, _, db := open(t, path)
	calls := 0
	s.OnChange(func(proto.Settings) { calls++ })
	hello := func(zone string) string {
		s.Hello(core.Client{}, proto.Hello{TZ: zone})
		return s.Zone().String()
	}
	if got := hello("Asia/Tbilisi"); got != "Asia/Tbilisi" {
		t.Errorf("zone %s", got)
	}
	for _, zone := range []string{"Asia/Tbilisi", "", "Local", "Mars/Base", "../etc/passwd"} {
		if got := hello(zone); got != "Asia/Tbilisi" {
			t.Errorf("after %q the zone is %s", zone, got)
		}
	}
	if calls != 1 {
		t.Errorf("listeners were called %d times", calls)
	}
	_ = db.Close()
	if again, _, _ := open(t, path); again.Zone().String() != "Asia/Tbilisi" {
		t.Errorf("after a restart %s", again.Zone())
	}
}

func TestBrokenStoredSettingsFallBackToDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "veqri.db")
	_, _, db := open(t, path)
	if err := db.Put(t.Context(), "settings", map[string]any{"lang": "xx", "countdown": 5}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if s, _, _ := open(t, path); s.Get() != defaults() {
		t.Errorf("settings %+v", s.Get())
	}
}
