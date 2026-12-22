package maps

import (
	"context"
	"time"

	"github.com/veqri/veqri/internal/proto"
)

const (
	patience   = time.Second      // a screen that takes longer shows what it has
	screenTime = 40 * time.Second // for all requests of one screen
	maxScreens = 30
)

// screen is a view that needs the network. It is made in the background: the
// glasses get the last version, or a word about what is going on, and the new
// one as soon as it is there.
type screen struct {
	view   proto.View
	done   chan struct{} // closed when the version in the making is ready; nil when none is
	late   bool          // somebody was sent away without it
	ready  bool          // it came late and nobody has it yet
	madeAt time.Time
}

func (m *Module) prepare(ctx context.Context, first proto.View, work func(context.Context) proto.View) proto.View {
	m.mu.Lock()
	s := m.screens[first.Path]
	if s == nil {
		if len(m.screens) >= maxScreens {
			clear(m.screens)
		}
		s = &screen{view: first}
		m.screens[first.Path] = s
	}
	if s.ready {
		s.ready = false
		if time.Since(s.madeAt) < 10*time.Second {
			defer m.mu.Unlock()
			return s.view
		}
	}
	if s.done == nil {
		s.done = make(chan struct{})
		go m.finish(context.WithoutCancel(ctx), first.Path, s, work)
	}
	done := s.done
	m.mu.Unlock()

	timer := time.NewTimer(patience)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-ctx.Done():
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s.late = s.done != nil
	return s.view
}

func (m *Module) finish(ctx context.Context, path string, s *screen, work func(context.Context) proto.View) {
	ctx, cancel := context.WithTimeout(ctx, screenTime)
	defer cancel()
	view := work(ctx)
	m.mu.Lock()
	close(s.done)
	late := s.late
	s.view, s.done, s.late, s.ready, s.madeAt = view, nil, false, late, time.Now()
	m.mu.Unlock()
	if late {
		m.bus.Changed("view:" + path)
	}
}
