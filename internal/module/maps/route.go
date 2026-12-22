package maps

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

type mode string

const (
	foot mode = "foot"
	bike mode = "bike"
	car  mode = "car"
)

type route struct {
	line  line
	turns []turn // the start, every manoeuvre, the end
	lasts time.Duration
}

// turn is one manoeuvre and the way that follows it.
type turn struct {
	kind   string // OSRM's names: "turn", "fork", "roundabout", "arrive"…
	side   string // "left", "slight right", "straight"…
	exit   int    // of a roundabout
	street string // the street after it, often unknown on foot
	at     float64
	lasts  time.Duration
}

// maxGap is how far a street may be from the start or the end. The router always
// answers with the nearest one it knows, even on another continent.
const maxGap = 2000

// route asks routing.openstreetmap.de, which has real profiles for walking and
// cycling.
func (m *Module) route(ctx context.Context, by mode, from, to point) (*route, error) {
	body, err := m.router.get(ctx, fmt.Sprintf(
		"https://routing.openstreetmap.de/routed-%s/route/v1/driving/%.5f,%.5f;%.5f,%.5f?overview=false&geometries=polyline6&steps=true",
		by, from.Lon, from.Lat, to.Lon, to.Lat))
	if err != nil {
		return nil, err
	}
	return parseRoute(body)
}

func parseRoute(body []byte) (*route, error) {
	var got struct {
		Code   string
		Routes []struct {
			Legs []struct {
				Steps []struct {
					Geometry string
					Duration float64
					Name     string
					Ref      string
					Maneuver struct {
						Type     string
						Modifier string
						Exit     int
					}
				}
			}
		}
		Waypoints []struct{ Distance float64 }
	}
	if err := json.Unmarshal(body, &got); err != nil {
		return nil, fmt.Errorf("route: %w", err)
	}
	if got.Code == "NoRoute" || got.Code == "NoSegment" {
		return nil, errNoRoute
	}
	if got.Code != "Ok" || len(got.Routes) == 0 || len(got.Routes[0].Legs) == 0 {
		return nil, fmt.Errorf("route: the router answered %q", got.Code)
	}
	for _, w := range got.Waypoints {
		if w.Distance > maxGap {
			return nil, errNoRoute
		}
	}
	r := &route{}
	var points []point
	for _, s := range got.Routes[0].Legs[0].Steps {
		shape, err := decode(s.Geometry)
		if err != nil {
			return nil, fmt.Errorf("route: %w", err)
		}
		t := turn{
			kind: s.Maneuver.Type, side: s.Maneuver.Modifier, exit: s.Maneuver.Exit,
			street: s.Name, lasts: time.Duration(s.Duration * float64(time.Second)),
		}
		if t.street == "" {
			t.street = s.Ref
		}
		r.lasts += t.lasts
		if len(r.turns) > 0 && t.silent() {
			r.turns[len(r.turns)-1].lasts += t.lasts
		} else {
			t.at = newLine(points).length()
			r.turns = append(r.turns, t)
		}
		points = append(points, shape...)
	}
	r.line = newLine(points)
	if len(r.turns) < 2 || len(r.line.points) == 0 {
		return nil, errNoRoute
	}
	return r, nil
}

// silent is a step where the owner just goes on.
func (t turn) silent() bool {
	switch t.kind {
	case "exit roundabout", "exit rotary":
		return true
	case "new name", "continue", "notification", "use lane":
		return slices.Contains([]string{"", "straight", "slight left", "slight right"}, t.side)
	}
	return false
}
