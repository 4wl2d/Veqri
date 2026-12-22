package maps

import (
	"time"

	"github.com/veqri/veqri/internal/proto"
)

const (
	goodAccuracy = 50.0 // metres; a worse position moves nothing
	leaveAt      = 40.0 // this far from the route is off it
	leaveAfter   = 3    // positions in a row
	arriveAt     = 25.0
	jitter       = 15.0 // a step back shorter than this is noise
	lookBack     = 60.0 // the owner turned round
	lookAhead    = 300.0
)

// guide leads the owner along a route. It has no clock and no network of its
// own: positions come in, and it says what they mean.
type guide struct {
	to      place
	mode    mode
	started time.Time

	route *route // nil until the first one is built
	along float64
	at    point // the last good position
	fixAt time.Time
	// heading is where the owner really goes; nil while standing.
	heading *float64
	off     int     // good positions in a row away from the route
	leave   float64 // how far from the route is off it now
	done    bool

	movedAt   time.Time
	movedFrom point
}

// news is what a position means for the guide.
type news int

const (
	ignored news = iota // the position is old or too rough
	moved
	lost // a new route is needed
	arrived
)

func (g *guide) fix(loc proto.Location) news {
	if g.done || loc.Accuracy > goodAccuracy || !loc.At.After(g.fixAt) {
		return ignored
	}
	g.at, g.fixAt = point{loc.Lat, loc.Lon}, loc.At
	g.heading = nil
	if loc.Heading != nil && (loc.Speed == nil || *loc.Speed > 0.7) {
		g.heading = loc.Heading
	}
	if g.movedAt.Before(g.started) || distance(g.at, g.movedFrom) > 50 {
		g.movedAt, g.movedFrom = loc.At, g.at
	}
	if distance(g.at, g.to.At) <= arriveAt {
		g.done = true
		return arrived
	}
	if g.route == nil {
		return lost
	}
	along, off := g.snap()
	if off > g.leave {
		g.off++
		if g.off >= leaveAfter {
			return lost
		}
		return moved
	}
	g.off = 0
	if off <= leaveAt {
		g.leave = leaveAt
	}
	if along > g.along || g.along-along > jitter {
		g.along = along
	}
	if g.route.line.length()-g.along <= arriveAt {
		g.done = true
		return arrived
	}
	return moved
}

// snap prefers the part of the route around the last position, so a route that
// comes back along the same street does not jump. A shortcut is found by looking
// at the whole route.
func (g *guide) snap() (along, off float64) {
	along, off = g.route.line.snap(g.at, g.along-lookBack, g.along+lookAhead)
	if off > leaveAt {
		if far, farOff := g.route.line.snap(g.at, 0, g.route.line.length()); farOff <= leaveAt {
			return far, farOff
		}
	}
	return along, off
}

// follow takes a new route. The streets may begin some way from the owner; that
// alone does not count as leaving it.
func (g *guide) follow(r *route) {
	g.route, g.along, g.off = r, 0, 0
	_, off := r.line.snap(g.at, 0, lookAhead)
	g.leave = leaveAt
	if off > leaveAt {
		g.leave = off + leaveAt
	}
}

// lostNow reports whether the guide still waits for a new route.
func (g *guide) lostNow() bool { return !g.done && (g.route == nil || g.off >= leaveAfter) }

type ahead struct {
	turn
	metres float64
}

// next is the manoeuvre ahead and the one after it, with the distance to each.
func (g *guide) next() (turns []ahead) {
	for _, t := range g.route.turns[1:] {
		// The turn stays on the screen until it is really behind.
		if t.at < g.along-5 {
			continue
		}
		turns = append(turns, ahead{t, max(0, t.at-g.along)})
		if len(turns) == 2 {
			break
		}
	}
	return turns
}

// left is the way and the time to the end.
func (g *guide) left() (metres float64, wait time.Duration) {
	for i, t := range g.route.turns {
		end := g.route.line.length()
		if i+1 < len(g.route.turns) {
			end = g.route.turns[i+1].at
		}
		switch {
		case end <= g.along || end <= t.at:
		case t.at >= g.along:
			wait += t.lasts
		default:
			wait += time.Duration(float64(t.lasts) * (end - g.along) / (end - t.at))
		}
	}
	return g.route.line.length() - g.along, wait
}
