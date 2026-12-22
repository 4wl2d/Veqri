package maps

import (
	"bytes"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/proto"
)

// blocks is a route north 300 m, right 200 m, left 100 m.
func blocks() *route {
	return &route{
		line:  way(town, at(0, 300), at(200, 300), at(200, 400)),
		lasts: 600 * time.Second,
		turns: []turn{
			{kind: "depart", at: 0, lasts: 300 * time.Second},
			{kind: "turn", side: "right", street: "Садовая улица", at: 300, lasts: 200 * time.Second},
			{kind: "turn", side: "left", at: 500, lasts: 100 * time.Second},
			{kind: "arrive", at: 600},
		},
	}
}

type walker struct {
	*guide
	now time.Time
}

func newWalker(r *route) *walker {
	start := time.Date(2030, 5, 1, 12, 0, 0, 0, time.UTC)
	g := &guide{to: place{Name: "Библиотека", At: at(200, 400)}, mode: foot, started: start, at: town}
	g.follow(r)
	return &walker{guide: g, now: start}
}

func (w *walker) step(east, north, accuracy float64) news {
	w.now = w.now.Add(2 * time.Second)
	p := at(east, north)
	return w.fix(proto.Location{Lat: p.Lat, Lon: p.Lon, Accuracy: accuracy, At: w.now})
}

func TestGuideFollowsTheRoute(t *testing.T) {
	w := newWalker(blocks())
	for _, c := range []struct {
		east, north float64
		kind        string
		metres      float64
		left        time.Duration
	}{
		{4, 100, "right", 200, 500 * time.Second},
		{-6, 290, "right", 10, 310 * time.Second},
		{3, 302, "right", 0, 297 * time.Second},
		{50, 295, "left", 150, 250 * time.Second},
		{202, 350, "", 50, 50 * time.Second},
	} {
		if got := w.step(c.east, c.north, 8); got != moved {
			t.Fatalf("at %v,%v: %v, want moved", c.east, c.north, got)
		}
		next := w.next()
		if next[0].side != c.kind || !about(next[0].metres, c.metres, 4) {
			t.Errorf("at %v,%v: %q in %.0f m, want %q in %.0f", c.east, c.north, next[0].side, next[0].metres, c.kind, c.metres)
		}
		if _, left := w.left(); !about(left.Seconds(), c.left.Seconds(), 5) {
			t.Errorf("at %v,%v: %v left, want %v", c.east, c.north, left, c.left)
		}
	}
	if got := w.step(200, 380, 8); got != arrived || !w.done {
		t.Fatalf("20 m before the end: %v", got)
	}
	if got := w.step(200, 390, 8); got != ignored {
		t.Errorf("after the end: %v", got)
	}
}

func TestGuideIgnoresBadPositions(t *testing.T) {
	w := newWalker(blocks())
	w.step(0, 100, 10)
	for range 5 {
		if got := w.step(300, 100, 120); got != ignored {
			t.Fatalf("a rough position: %v", got)
		}
	}
	old := at(0, 200)
	if got := w.fix(proto.Location{Lat: old.Lat, Lon: old.Lon, At: w.fixAt.Add(-time.Second)}); got != ignored {
		t.Fatalf("an old position: %v", got)
	}
	if !about(w.along, 100, 1) {
		t.Errorf("moved to %.0f m by positions that do not count", w.along)
	}
	// A small step back is noise, a long one is not.
	w.step(0, 92, 10)
	if !about(w.along, 100, 1) {
		t.Errorf("noise moved the guide back to %.0f m", w.along)
	}
	w.step(0, 70, 10)
	if !about(w.along, 70, 1) {
		t.Errorf("walking back is not seen: %.0f m", w.along)
	}
}

func TestGuideNoticesLeaving(t *testing.T) {
	w := newWalker(blocks())
	w.step(0, 100, 10)
	for i, c := range []struct {
		east float64
		want news
	}{{-45, moved}, {-50, moved}, {-10, moved}, {-45, moved}, {-60, moved}, {-75, lost}, {-90, lost}} {
		if got := w.step(c.east, 100, 10); got != c.want {
			t.Fatalf("step %d, %v m off: %v, want %v", i, -c.east, got, c.want)
		}
	}
	if !w.lostNow() {
		t.Fatal("the guide does not wait for a route")
	}
	w.follow(&route{line: way(at(-90, 100), at(-90, 400), at(200, 400)), turns: blocks().turns})
	if w.lostNow() || w.step(-90, 130, 10) != moved || !about(w.along, 30, 1) {
		t.Fatalf("the new route is not followed: %.0f m along", w.along)
	}
}

func TestGuideWaitsUntilTheRouteIsReached(t *testing.T) {
	w := newWalker(blocks())
	w.at = at(-100, 0) // in a yard, 100 m from the first street
	w.follow(blocks())
	for _, east := range []float64{-100, -95, -90, -80, -60, -30} {
		if got := w.step(east, 0, 10); got != moved {
			t.Fatalf("%v m from the route: %v, want moved", -east, got)
		}
	}
	for range 2 {
		w.step(-60, 0, 10)
	}
	if got := w.step(-60, 0, 10); got != lost {
		t.Fatalf("left the route after reaching it: %v, want lost", got)
	}
}

func TestGuideTakesAShortcut(t *testing.T) {
	r := &route{line: way(town, at(0, 500), at(100, 500), at(100, 0), at(100, -300)), turns: blocks().turns}
	w := newWalker(r)
	w.to.At = at(100, -300)
	w.step(0, 20, 10)
	// Both streets are in reach: stay on the one that is being walked.
	w.step(55, 25, 10)
	if w.along > 100 {
		t.Fatalf("jumped to the way back: %.0f m", w.along)
	}
	w.step(100, 20, 10)
	if !about(w.along, 1080, 2) {
		t.Fatalf("the shortcut is not seen: %.0f m", w.along)
	}
}

func TestGuideWithoutRoute(t *testing.T) {
	w := newWalker(blocks())
	w.route = nil
	if got := w.step(0, 10, 10); got != lost {
		t.Fatalf("without a route: %v, want lost", got)
	}
	if got := w.step(195, 390, 10); got != arrived {
		t.Fatalf("at the place: %v, want arrived", got)
	}
}

func TestPicture(t *testing.T) {
	w := newWalker(blocks())
	w.step(2, 240, 5)
	heading := 20.0
	w.heading = &heading
	picture := decodePicture(t, "walk", w.picture())

	// The route goes up from the owner and turns right after 60 m: 120 pixels
	// at half a metre each would leave the picture, so a pixel is a metre.
	bright := func(x, y int) bool { r, _, _, _ := picture.At(x, y).RGBA(); return r > 0x7000 }
	if !bright(ownerX, ownerY-28) || !bright(ownerX+15, ownerY-60) {
		t.Error("the way ahead is not drawn")
	}
	if bright(ownerX-30, ownerY-60) || bright(ownerX, ownerY-90) || bright(ownerX+60, ownerY) {
		t.Error("something is drawn where there is no way")
	}

	// After the turn the street that led north to south lies across.
	w.step(60, 300, 5)
	picture = decodePicture(t, "turned", w.picture())
	if !bright(ownerX, ownerY-30) || bright(ownerX+40, ownerY) {
		t.Error("the picture is not turned to the direction of travel")
	}

	w.step(200, 330, 5)
	decodePicture(t, "end", w.picture())
	w.step(200-30, 340, 5)
	decodePicture(t, "beside", w.picture())
	single := newWalker(&route{line: way(town), turns: []turn{{kind: "depart"}, {kind: "arrive"}}})
	decodePicture(t, "point", single.picture())
}

func decodePicture(t *testing.T, name string, data []byte) image.Image {
	t.Helper()
	picture, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if size := picture.Bounds().Size(); size.X != pictureWidth || size.Y != pictureHeight {
		t.Fatalf("size = %v", size)
	}
	if len(data) > 6000 {
		t.Errorf("%s: %d bytes take too long over Bluetooth", name, len(data))
	}
	if dir := os.Getenv("VEQRI_PICTURES"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, name+".png"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return picture
}

func TestScaleKeepsTheTurnInView(t *testing.T) {
	for _, c := range []struct {
		ahead float64
		by    mode
		want  float64
	}{{10, foot, 0.5}, {60, foot, 1}, {150, foot, 2}, {5000, foot, 4}, {1000, car, 16}, {math.Inf(1), foot, 4}} {
		if got := scaleFor(c.ahead, c.by); got != c.want {
			t.Errorf("scaleFor(%v, %s) = %v, want %v", c.ahead, c.by, got, c.want)
		}
	}
}
