package module

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/module/moduletest"
	"github.com/veqri/veqri/internal/proto"
)

// part is a module whose methods a test can replace.
type part struct {
	id   string
	info func(ctx context.Context) proto.ModuleInfo
	home func(ctx context.Context, now *proto.Now)
	view func(path string) (proto.View, error)
	act  func(ctx context.Context, act proto.ViewAct) (proto.Outcome, error)
	run  func(ctx context.Context) error
	tool func(ctx context.Context, args json.RawMessage) (core.ToolResult, error)
}

func (p *part) Info(ctx context.Context) proto.ModuleInfo {
	if p.info != nil {
		return p.info(ctx)
	}
	return proto.ModuleInfo{ID: p.id, Title: "The " + p.id, Screen: proto.ScreenView}
}

func (p *part) Home(ctx context.Context, now *proto.Now) {
	if p.home != nil {
		p.home(ctx, now)
	}
}

func (p *part) View(_ context.Context, path string) (proto.View, error) {
	if p.view != nil {
		return p.view(path)
	}
	return proto.View{Title: "The " + p.id, Talk: "speak"}, nil
}

func (p *part) Act(ctx context.Context, act proto.ViewAct) (proto.Outcome, error) {
	if p.act != nil {
		return p.act(ctx, act)
	}
	return proto.Outcome{Open: act.Path}, nil
}

func (p *part) Talk(_ context.Context, _ proto.VoiceContext, text string) (proto.VoiceResult, error) {
	return proto.VoiceResult{Text: p.id + " heard " + text}, nil
}

func (p *part) Run(ctx context.Context) error {
	if p.run != nil {
		return p.run(ctx)
	}
	<-ctx.Done()
	return nil
}

func (p *part) Tools() []core.Tool {
	if p.tool == nil {
		return nil
	}
	return []core.Tool{{Name: p.id + "_tool", Call: p.tool}}
}

func newSet(parts ...core.Module) (*Set, *moduletest.Bus, *moduletest.Settings) {
	bus, settings := &moduletest.Bus{}, &moduletest.Settings{Lang: proto.English}
	return NewSet(bus, settings, slog.New(slog.DiscardHandler), parts...), bus, settings
}

// hang ignores its context, as a broken module may.
func hang() { <-time.After(time.Hour) }

func attention(id string) func(context.Context, *proto.Now) {
	return func(_ context.Context, now *proto.Now) {
		now.Attention = append(now.Attention, proto.Attention{ID: id})
	}
}

func TestBrokenModulesLeaveTheOthersWorking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broken := false
		slow := &part{id: "slow", home: func(context.Context, *proto.Now) { hang() }}
		slow.info = func(context.Context) proto.ModuleInfo {
			if broken {
				hang()
			}
			return proto.ModuleInfo{ID: "slow", Title: "Slow", Glance: "3 left", Badge: 3}
		}
		_, bus, _ := newSet(
			&part{id: "first", home: attention("first")},
			slow,
			&part{id: "wild", home: func(context.Context, *proto.Now) { panic("secret") }},
			HomeOnly(&part{home: func(_ context.Context, now *proto.Now) { now.Phone = &proto.PhoneStatus{Online: true} }}),
			&part{id: "last", home: attention("last")},
		)
		var before, after proto.Modules
		if err := bus.Load(t.Context(), "modules", &before); err != nil {
			t.Fatal(err)
		}
		broken = true
		began := time.Now()
		if err := bus.Load(t.Context(), "modules", &after); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(began); waited != loadLimit {
			t.Errorf("waited %s", waited)
		}
		order := func(m proto.Modules) (ids []string) {
			for _, info := range m.Modules {
				ids = append(ids, info.ID)
			}
			return ids
		}
		want := []string{"first", "slow", "wild", "last"}
		if !slices.Equal(order(before), want) || !slices.Equal(order(after), want) {
			t.Errorf("modules %v, then %v", order(before), order(after))
		}
		if got := after.Modules[1]; got.Title != "Slow" || got.Glance != "" || got.Badge != 0 {
			t.Errorf("the slow module shows %+v", got)
		}
		var now proto.Now
		if err := bus.Load(t.Context(), "now", &now); err != nil {
			t.Fatal(err)
		}
		if len(now.Attention) != 2 || now.Attention[0].ID != "first" || now.Attention[1].ID != "last" || now.Phone == nil {
			t.Errorf("now %+v", now)
		}
		time.Sleep(2 * time.Hour) // the hanging calls end
	})
}

func TestEmptyHomeHasAttentionList(t *testing.T) {
	_, bus, _ := newSet()
	var now map[string]any
	if err := bus.Load(t.Context(), "now", &now); err != nil {
		t.Fatal(err)
	}
	if list, ok := now["attention"].([]any); !ok || len(list) != 0 {
		t.Errorf("attention is %v", now["attention"])
	}
}

func TestViewIsAlwaysReadable(t *testing.T) {
	notes := &part{id: "notes"}
	_, bus, _ := newSet(notes, &part{id: "note"})
	for _, c := range []struct {
		path, title, empty string
		view               func(string) (proto.View, error)
	}{
		{"notes/1", "The notes", "", nil},
		{"notes/1", "The notes", "It is gone.", func(string) (proto.View, error) {
			return proto.View{}, proto.Fail(proto.NotFound, "It is gone.")
		}},
		{"notes/1", "The notes", "The screen did not answer. Go back and open it again.", func(string) (proto.View, error) { panic("boom") }},
		{"weather", "VEQRI", "There is no such screen.", nil},
		{"", "VEQRI", "There is no such screen.", nil},
	} {
		notes.view = c.view
		var view proto.View
		if err := bus.Load(t.Context(), "view:"+c.path, &view); err != nil {
			t.Fatal(err)
		}
		if view.Path != c.path || view.Title != c.title || view.Empty != c.empty {
			t.Errorf("%q: %+v", c.path, view)
		}
	}
}

func TestActReachesItsModuleAndSurvivesIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wild := &part{id: "wild"}
		_, bus, _ := newSet(&part{id: "notes"}, wild)
		do := func(path, action string) (proto.Outcome, error) {
			var outcome proto.Outcome
			err := bus.Do(t.Context(), proto.RoleGlasses, "view.act", proto.ViewAct{Path: path, Action: action}, &outcome)
			return outcome, err
		}
		if outcome, err := do("notes/5", "delete"); err != nil || outcome.Open != "notes/5" {
			t.Errorf("%+v %v", outcome, err)
		}
		code := func(err error) proto.Code {
			known, _ := errors.AsType[*proto.Error](err)
			if known == nil {
				return ""
			}
			return known.Code
		}
		for _, path := range []string{"", "nothing"} {
			if _, err := do(path, "delete"); code(err) != proto.BadRequest {
				t.Errorf("%q: %v", path, err)
			}
		}
		if _, err := do("notes", ""); code(err) != proto.BadRequest {
			t.Errorf("no action: %v", err)
		}
		wild.act = func(context.Context, proto.ViewAct) (proto.Outcome, error) { panic("boom") }
		if _, err := do("wild", "x"); err == nil {
			t.Error("a panic is no success")
		}
		wild.act = func(ctx context.Context, _ proto.ViewAct) (proto.Outcome, error) {
			<-ctx.Done()
			return proto.Outcome{}, ctx.Err()
		}
		if _, err := do("wild", "x"); code(err) != proto.Unavailable {
			t.Errorf("slow: %v", err)
		}
	})
}

func TestTalkOnlyWhereTheViewListens(t *testing.T) {
	quiet := &part{id: "weather", view: func(string) (proto.View, error) { return proto.View{Title: "Weather"}, nil }}
	set, _, _ := newSet(&part{id: "notes"}, quiet)
	result, ok, err := set.Talk(t.Context(), proto.VoiceContext{Screen: "view", Path: "notes"}, "milk")
	if !ok || err != nil || result.Text != "notes heard milk" {
		t.Errorf("%+v %v %v", result, ok, err)
	}
	for _, path := range []string{"weather", "", "nothing"} {
		if _, ok, err := set.Talk(t.Context(), proto.VoiceContext{Path: path}, "milk"); ok || err != nil {
			t.Errorf("%q: %v %v", path, ok, err)
		}
	}
}

func TestToolsSurviveAPanic(t *testing.T) {
	set, _, _ := newSet(&part{id: "a"}, &part{id: "b", tool: func(context.Context, json.RawMessage) (core.ToolResult, error) { panic("boom") }})
	tools := set.Tools()
	if len(tools) != 1 || tools[0].Name != "b_tool" {
		t.Fatalf("%+v", tools)
	}
	if _, err := tools[0].Call(t.Context(), nil); err == nil {
		t.Error("a panic is no success")
	}
}

func TestSignalChecksThePlace(t *testing.T) {
	_, bus, _ := newSet(&part{id: "notes"})
	for _, signal := range []proto.ViewSignal{
		{Path: "notes"}, // takes no signals
		{Path: "notes", Location: proto.Location{Lat: 91}},
	} {
		if err := bus.Do(t.Context(), proto.RoleGlasses, "view.signal", signal, nil); err == nil {
			t.Errorf("%+v was accepted", signal)
		}
	}
}

func TestRunRestartsWhatFailsAndRefreshesHome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var starts []time.Duration
		finished := 0
		began := time.Now()
		failing := &part{id: "failing", run: func(context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			starts = append(starts, time.Since(began))
			if len(starts) == 1 {
				panic("boom")
			}
			return errors.New("no network")
		}}
		once := &part{id: "once", run: func(context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			finished++
			return nil
		}}
		set, bus, _ := newSet(failing, once)
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan error)
		go func() { ended <- set.Run(ctx) }()
		time.Sleep(4 * time.Second)
		synctest.Wait()
		mu.Lock()
		if want := []time.Duration{0, time.Second, 3 * time.Second}; !slices.Equal(starts, want) {
			t.Errorf("starts at %v, want %v", starts, want)
		}
		mu.Unlock()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		mu.Lock()
		if n := len(starts); starts[n-1]-starts[n-2] != longestPause {
			t.Errorf("the last pause is %s", starts[n-1]-starts[n-2])
		}
		if finished != 1 {
			t.Errorf("a runner that finished ran %d times", finished)
		}
		mu.Unlock()
		if got := bus.Changes(); !slices.Equal(got, []string{"now"}) {
			t.Errorf("changed %v", got)
		}
		stop()
		if err := <-ended; err != nil {
			t.Error(err)
		}
	})
}

func TestNewLanguageRewritesOpenScreens(t *testing.T) {
	_, bus, settings := newSet(&part{id: "notes"})
	for _, path := range []string{"notes", "notes/1"} {
		if err := bus.Load(t.Context(), "view:"+path, &proto.View{}); err != nil {
			t.Fatal(err)
		}
	}
	bus.Close("view:notes/1")
	settings.Speak(proto.Russian)
	if got, want := bus.Changes(), []string{"modules", "now", "view:notes"}; !slices.Equal(got, want) {
		t.Errorf("changed %v, want %v", got, want)
	}
}
