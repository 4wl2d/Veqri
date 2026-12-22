package pairing

import (
	"slices"
	"time"
)

const guardWindow = time.Minute

// Guard counts wrong guesses: Max of them within a minute lock it for a minute.
// It is not safe for concurrent use.
type Guard struct {
	Max   int
	wrong []time.Time
	until time.Time
}

func (g *Guard) Locked() bool { return time.Now().Before(g.until) }

func (g *Guard) Fail() {
	now := time.Now()
	g.wrong = append(slices.DeleteFunc(g.wrong, func(t time.Time) bool { return now.Sub(t) >= guardWindow }), now)
	if len(g.wrong) >= g.Max {
		g.wrong = nil
		g.until = now.Add(guardWindow)
	}
}

// Idle reports whether the guard has nothing to remember.
func (g *Guard) Idle() bool {
	return !g.Locked() && (len(g.wrong) == 0 || time.Since(g.wrong[len(g.wrong)-1]) >= guardWindow)
}
