// Package module joins the capabilities of the assistant: their launcher
// entries, home lines, screens, voice and tools. One that hangs or panics
// leaves the others working.
package module

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

const (
	// loadLimit is how long a screen waits for one module.
	loadLimit = 2 * time.Second
	// workLimit is how long a module may work on what the owner asked for.
	workLimit = 40 * time.Second
	// longestPause separates the starts of a Runner that keeps failing.
	longestPause = time.Minute
)

type Set struct {
	bus      core.Bus
	settings core.Settings
	log      *slog.Logger
	members  []*member

	mu   sync.Mutex
	open map[string]bool // paths of loaded views, to write them again in another language
}

type member struct {
	core.Module
	mu   sync.Mutex
	last proto.ModuleInfo
}

// NewSet registers the topics and operations that all modules share. The
// launcher shows the modules in this order; one without an id stays out of it.
func NewSet(bus core.Bus, settings core.Settings, log *slog.Logger, modules ...core.Module) *Set {
	s := &Set{bus: bus, settings: settings, log: log, open: map[string]bool{}}
	for _, m := range modules {
		s.members = append(s.members, &member{Module: m})
	}
	bus.Topic("modules", func(ctx context.Context, _ string) (any, error) { return s.modules(ctx), nil })
	bus.Topic("now", func(ctx context.Context, _ string) (any, error) { return s.Now(ctx), nil })
	bus.Topic("view:", func(ctx context.Context, name string) (any, error) {
		path := strings.TrimPrefix(name, "view:")
		s.mu.Lock()
		s.open[path] = true
		s.mu.Unlock()
		return s.view(ctx, path), nil
	})
	bus.HandleOnce("view.act", s.act)
	bus.Handle("view.signal", s.signal)
	settings.OnChange(func(proto.Settings) {
		bus.Changed("modules")
		bus.Changed("now")
		for _, path := range s.watched() {
			bus.Changed("view:" + path)
		}
	})
	return s
}

// HomeOnly makes a module of a part that has lines on the home screen and no
// launcher entry.
func HomeOnly(part core.HomePart) core.Module { return homeOnly{part} }

type homeOnly struct{ core.HomePart }

func (homeOnly) Info(context.Context) proto.ModuleInfo { return proto.ModuleInfo{} }

// watched returns the open views and forgets the closed ones.
func (s *Set) watched() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var paths []string
	for path := range s.open {
		if s.bus.Watched("view:" + path) {
			paths = append(paths, path)
		} else {
			delete(s.open, path)
		}
	}
	return paths
}

func (s *Set) text(ru, en string) string { return core.Text(s.settings.Get().Lang, ru, en) }

// info asks for the launcher entry. A module that does not answer keeps its
// place and loses its numbers, which may be wrong by now.
func (s *Set) info(ctx context.Context, m *member) proto.ModuleInfo {
	info, err := protect(ctx, loadLimit, func(ctx context.Context) (proto.ModuleInfo, error) { return m.Info(ctx), nil })
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		s.failed(m, "info", err)
		return proto.ModuleInfo{ID: m.last.ID, Title: m.last.Title, Screen: m.last.Screen}
	}
	m.last = info
	return info
}

func (s *Set) failed(m *member, doing string, err error) {
	// The type tells the module apart even when it cannot say its id.
	s.log.Warn("module failed", "module", fmt.Sprintf("%T", m.Module), "doing", doing, "error", err)
}

func (s *Set) modules(ctx context.Context) proto.Modules {
	all := proto.Modules{Modules: []proto.ModuleInfo{}}
	for _, info := range collect(s.members, func(m *member) proto.ModuleInfo { return s.info(ctx, m) }) {
		if info.ID != "" {
			all.Modules = append(all.Modules, info)
		}
	}
	return all
}

// Now is the home screen.
func (s *Set) Now(ctx context.Context) proto.Now {
	// Each module fills in its own value: one that is late cannot write into the
	// answer any more.
	parts := collect(s.members, func(m *member) proto.Now {
		home, ok := m.Module.(core.HomePart)
		if !ok {
			return proto.Now{}
		}
		part, err := protect(ctx, loadLimit, func(ctx context.Context) (proto.Now, error) {
			var now proto.Now
			home.Home(ctx, &now)
			return now, nil
		})
		if err != nil {
			s.failed(m, "home", err)
		}
		return part
	})
	now := proto.Now{Attention: []proto.Attention{}}
	for _, part := range parts {
		if now.Next == nil {
			now.Next = part.Next
		}
		if now.Weather == nil {
			now.Weather = part.Weather
		}
		if now.Phone == nil {
			now.Phone = part.Phone
		}
		now.Attention = append(now.Attention, part.Attention...)
	}
	return now
}

// view always returns something the glasses can show.
func (s *Set) view(ctx context.Context, path string) proto.View {
	m := s.find(ctx, path)
	var viewer core.Viewer
	if m != nil {
		viewer, _ = m.Module.(core.Viewer)
	}
	if viewer == nil {
		return proto.View{Path: path, Title: "VEQRI", Empty: s.text("Такого экрана нет.", "There is no such screen.")}
	}
	view, err := protect(ctx, loadLimit, func(ctx context.Context) (proto.View, error) { return viewer.View(ctx, path) })
	if err != nil {
		view = proto.View{Title: m.title(), Empty: s.text("Экран не ответил. Вернитесь и откройте его ещё раз.",
			"The screen did not answer. Go back and open it again.")}
		if known, ok := errors.AsType[*proto.Error](err); ok {
			view.Empty = known.Message
		} else {
			s.failed(m, "view", err)
		}
	}
	view.Path = path
	return view
}

func (m *member) title() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.last.Title
}

// find returns the module whose id begins the path.
func (s *Set) find(ctx context.Context, path string) *member {
	id, _, _ := strings.Cut(path, "/")
	if id == "" {
		return nil
	}
	for _, m := range s.members {
		m.mu.Lock()
		known := m.last.ID
		m.mu.Unlock()
		if known == "" {
			known = s.info(ctx, m).ID
		}
		if known == id {
			return m
		}
	}
	return nil
}

func (s *Set) act(ctx context.Context, _ core.Client, body json.RawMessage) (any, error) {
	var act proto.ViewAct
	if json.Unmarshal(body, &act) != nil || act.Path == "" || act.Action == "" {
		return nil, s.unclear()
	}
	m := s.find(ctx, act.Path)
	if m == nil {
		return nil, s.unclear()
	}
	viewer, ok := m.Module.(core.Viewer)
	if !ok {
		return nil, s.unclear()
	}
	return ask(ctx, s, m, "act", func(ctx context.Context) (proto.Outcome, error) { return viewer.Act(ctx, act) })
}

func (s *Set) signal(ctx context.Context, _ core.Client, body json.RawMessage) (any, error) {
	var signal proto.ViewSignal
	if json.Unmarshal(body, &signal) != nil {
		return nil, s.unclear()
	}
	at := signal.Location
	if at.Lat < -90 || at.Lat > 90 || at.Lon < -180 || at.Lon > 180 {
		return nil, s.unclear()
	}
	m := s.find(ctx, signal.Path)
	if m == nil {
		return nil, s.unclear()
	}
	signaler, ok := m.Module.(core.Signaler)
	if !ok {
		return nil, s.unclear()
	}
	return ask(ctx, s, m, "signal", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, signaler.Signal(ctx, signal)
	})
}

func (s *Set) unclear() error {
	return proto.Fail(proto.BadRequest, s.text("Этот экран так не умеет.", "This screen cannot do that."))
}

// Talk gives speech to the module of the open view. ok is false when that view
// does not listen, and the assistant should answer instead.
func (s *Set) Talk(ctx context.Context, where proto.VoiceContext, text string) (result proto.VoiceResult, ok bool, err error) {
	m := s.find(ctx, where.Path)
	if m == nil {
		return result, false, nil
	}
	talker, listens := m.Module.(core.Talker)
	if !listens || s.view(ctx, where.Path).Talk == "" {
		return result, false, nil
	}
	result, err = ask(ctx, s, m, "talk", func(ctx context.Context) (proto.VoiceResult, error) {
		return talker.Talk(ctx, where, text)
	})
	return result, true, err
}

// Tools are the tools of all modules, safe to call.
func (s *Set) Tools() []core.Tool {
	var tools []core.Tool
	for _, m := range s.members {
		tooler, ok := m.Module.(core.Tooler)
		if !ok {
			continue
		}
		for _, tool := range tooler.Tools() {
			call := tool.Call
			tool.Call = func(ctx context.Context, args json.RawMessage) (core.ToolResult, error) {
				return ask(ctx, s, m, tool.Name, func(ctx context.Context) (core.ToolResult, error) { return call(ctx, args) })
			}
			tools = append(tools, tool)
		}
	}
	return tools
}

// ask lets a module work on a request of the owner.
func ask[T any](ctx context.Context, s *Set, m *member, doing string, fn func(context.Context) (T, error)) (T, error) {
	value, err := protect(ctx, workLimit, fn)
	if err == nil || ctx.Err() != nil {
		return value, err
	}
	if _, ok := errors.AsType[*proto.Error](err); ok {
		return value, err
	}
	s.failed(m, doing, err)
	if errors.Is(err, context.DeadlineExceeded) {
		return value, proto.Fail(proto.Unavailable, s.text("Не успел ответить. Проверьте результат, прежде чем повторять.",
			"That took too long. Check the result before you repeat it."))
	}
	return value, err
}

// Run keeps every Runner working and the home screen up to date.
func (s *Set) Run(ctx context.Context) error {
	var running sync.WaitGroup
	defer running.Wait()
	for _, m := range s.members {
		if runner, ok := m.Module.(core.Runner); ok {
			running.Go(func() { s.keep(ctx, m, runner) })
		}
	}
	for {
		now := time.Now()
		if !pause(ctx, now.Truncate(time.Minute).Add(time.Minute).Sub(now)) {
			return nil
		}
		s.bus.Changed("now")
		s.watched()
	}
}

func (s *Set) keep(ctx context.Context, m *member, runner core.Runner) {
	wait := time.Second
	for {
		started := time.Now()
		_, err := recovered(ctx, func(ctx context.Context) (struct{}, error) { return struct{}{}, runner.Run(ctx) })
		if err == nil || ctx.Err() != nil {
			return
		}
		s.failed(m, "run", err)
		if time.Since(started) > longestPause {
			wait = time.Second
		}
		if !pause(ctx, wait) {
			return
		}
		wait = min(2*wait, longestPause)
	}
}

// pause reports whether the time passed before ctx ended.
func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// collect asks all members at once and keeps their order.
func collect[T any](members []*member, fn func(*member) T) []T {
	values := make([]T, len(members))
	var asking sync.WaitGroup
	for i, m := range members {
		asking.Go(func() { values[i] = fn(m) })
	}
	asking.Wait()
	return values
}

// protect returns when fn does, when it panics or when the limit is over. A
// late fn finishes on its own; nobody reads its answer.
func protect[T any](ctx context.Context, limit time.Duration, fn func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	type answer struct {
		value T
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		defer cancel()
		value, err := recovered(ctx, fn)
		done <- answer{value, err}
	}()
	select {
	case a := <-done:
		return a.value, a.err
	case <-ctx.Done():
	}
	select {
	case a := <-done: // it ended together with ctx
		return a.value, a.err
	default:
		var none T
		return none, ctx.Err()
	}
}

func recovered[T any](ctx context.Context, fn func(context.Context) (T, error)) (value T, err error) {
	defer func() {
		if p := recover(); p != nil {
			// The value may hold a text of the owner; the stack does not.
			err = fmt.Errorf("panic %T\n%s", p, debug.Stack())
		}
	}()
	return fn(ctx)
}
