package maps

import (
	"math"
	"testing"
)

// The tests walk around an invented town at 60° north, where a degree of
// longitude is half as long as one of latitude.
var town = point{60, 100}

// east and north are metres from the middle of the town.
func at(east, north float64) point {
	return point{
		Lat: town.Lat + north/earth/degree,
		Lon: town.Lon + east/earth/degree/math.Cos(town.Lat*degree),
	}
}

func way(points ...point) line { return newLine(points) }

func about(a, b, within float64) bool { return math.Abs(a-b) <= within }

func TestDistanceAndBearing(t *testing.T) {
	for _, c := range []struct {
		east, north, metres, bearing float64
	}{
		{0, 100, 100, 0}, {100, 0, 100, 90}, {0, -100, 100, 180}, {-100, 0, 100, 270}, {300, 400, 500, 36.87}, {-1, 1, 1.41, 315},
	} {
		p := at(c.east, c.north)
		if d := distance(town, p); !about(d, c.metres, 0.5) {
			t.Errorf("distance to %v,%v = %.2f, want %.2f", c.east, c.north, d, c.metres)
		}
		if b := bearing(town, p); !about(b, c.bearing, 0.1) {
			t.Errorf("bearing to %v,%v = %.2f, want %.2f", c.east, c.north, b, c.bearing)
		}
	}
	if d := distance(point{0, 0}, point{0, 180}); !about(d, math.Pi*earth, 1) {
		t.Errorf("half round the earth = %.0f", d)
	}
	if x, _ := (point{0, -179.999}).from(point{0, 179.999}); !about(x, 222, 1) {
		t.Errorf("across the date line = %.0f m, want 222 to the east", x)
	}
}

func TestLine(t *testing.T) {
	l := way(town, town, at(0, 100), at(0, 100), at(50, 100))
	if len(l.points) != 3 || !about(l.length(), 150, 0.1) {
		t.Fatalf("repeated points stay: %d points, %.1f m", len(l.points), l.length())
	}
	for _, c := range []struct{ metres, east, north float64 }{
		{-5, 0, 0}, {0, 0, 0}, {60, 0, 60}, {100, 0, 100}, {120, 20, 100}, {150, 50, 100}, {999, 50, 100},
	} {
		if d := distance(l.at(c.metres), at(c.east, c.north)); d > 0.2 {
			t.Errorf("at(%v) is %.1f m away from %v,%v", c.metres, d, c.east, c.north)
		}
	}
	for _, c := range []struct {
		from, to float64
		points   int
	}{{10, 20, 2}, {90, 110, 3}, {-50, 500, 3}, {100, 150, 2}, {150, 200, 0}, {30, 30, 0}} {
		if got := l.part(c.from, c.to); len(got) != c.points {
			t.Errorf("part(%v, %v) = %d points, want %d", c.from, c.to, len(got), c.points)
		}
	}
	for _, c := range []struct{ metres, want float64 }{{0, 0}, {50, 0}, {110, 90}, {150, 90}, {90, 45}} {
		if got := l.direction(c.metres, 20); !about(got, c.want, 0.5) {
			t.Errorf("direction at %v = %.1f, want %v", c.metres, got, c.want)
		}
	}
	single := way(town)
	if single.length() != 0 || single.at(10) != town || single.direction(0, 20) != 0 {
		t.Error("a line of one point has no length and no direction")
	}
	if _, off := single.snap(at(0, 7), 0, 100); !about(off, 7, 0.1) {
		t.Errorf("snap to one point: %.1f m off", off)
	}
}

func TestSnap(t *testing.T) {
	// North 200 m, east 30 m and back south: two streets close to each other.
	l := way(town, at(0, 200), at(30, 200), at(30, 0))
	for _, c := range []struct {
		name                  string
		east, north, from, to float64
		along, off            float64
	}{
		{"beside the first street", 5, 80, 0, 430, 80, 5},
		{"beside the second one", 26, 80, 0, 430, 350, 4},
		{"nearer to the second, but looking at the first", 26, 80, 0, 190, 80, 26},
		{"before the start", 0, -10, 0, 430, 0, 10},
		{"behind the corner", -3, 204, 0, 430, 200, 5},
		{"after the end", 30, -40, 300, 430, 430, 40},
	} {
		along, off := l.snap(at(c.east, c.north), c.from, c.to)
		if !about(along, c.along, 0.5) || !about(off, c.off, 0.2) {
			t.Errorf("%s: %.1f m along, %.1f m off, want %v and %v", c.name, along, off, c.along, c.off)
		}
	}
}

func TestDecode(t *testing.T) {
	// The example of the format's description, scaled to six decimals.
	points, err := decode("_izlhA~rlgdF_{geC~ywl@_kwzCn`{nI")
	want := []point{{38.5, -120.2}, {40.7, -120.95}, {43.252, -126.453}}
	if err != nil || len(points) != len(want) {
		t.Fatalf("points = %v, %v", points, err)
	}
	for i := range want {
		if points[i] != want[i] {
			t.Errorf("point %d = %v, want %v", i, points[i], want[i])
		}
	}
	for _, broken := range []string{"_", "_izlhA", "_izlhA~rlgdF_", "\x01\x02", "~~~~~~~~~~~~~~~~", "_izlhA ~rlgdF"} {
		if points, err := decode(broken); err == nil {
			t.Errorf("decode(%q) = %v, want an error", broken, points)
		}
	}
}
