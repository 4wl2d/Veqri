package maps

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

type fakeBus struct {
	core.Bus
	mu      sync.Mutex
	changed []string
}

func (b *fakeBus) Changed(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.changed = append(b.changed, name)
}

func (b *fakeBus) taken() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	changed := b.changed
	b.changed = nil
	return changed
}

type fakeSettings struct{ core.Settings }

func (fakeSettings) Get() proto.Settings  { return proto.Settings{Lang: proto.Russian} }
func (fakeSettings) Zone() *time.Location { return time.UTC }

type fakePhone struct {
	at       *point
	tracking bool
	receive  func(proto.Location)
}

func (p *fakePhone) Location(context.Context, time.Duration) (proto.Location, bool) {
	if p.at == nil {
		return proto.Location{}, false
	}
	return proto.Location{Lat: p.at.Lat, Lon: p.at.Lon, At: time.Now()}, true
}
func (p *fakePhone) Track(on bool)                      { p.tracking = on }
func (p *fakePhone) OnLocation(fn func(proto.Location)) { p.receive = fn }

func (p *fakePhone) moveTo(where point) {
	p.receive(proto.Location{Lat: where.Lat, Lon: where.Lon, Accuracy: 5, At: time.Now()})
}

// fakeNet answers for both services: places around the town, and straight routes
// with one turn half way.
type fakeNet struct {
	mu       sync.Mutex
	requests []string
	agents   []string
	at       []time.Time
	status   int
	takes    time.Duration
}

func (n *fakeNet) RoundTrip(r *http.Request) (*http.Response, error) {
	select {
	case <-time.After(n.takes):
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.requests = append(n.requests, r.URL.String())
	n.agents = append(n.agents, r.Header.Get("User-Agent"))
	n.at = append(n.at, time.Now())
	if n.status != 0 {
		return &http.Response{StatusCode: n.status, Status: http.StatusText(n.status), Body: io.NopCloser(strings.NewReader("{}"))}, nil
	}
	body := `{"features":[]}`
	switch {
	case strings.HasPrefix(r.URL.Path, "/routed-"):
		body = straight(r.URL.Path)
	case r.URL.Path == "/reverse" && r.URL.Query().Get("osm_tag") == "amenity:pharmacy":
		body = features(feature{"Дальняя", 900, 0}, feature{"", 300, 0}, feature{"Дальняя", 950, 0})
	case r.URL.Query().Get("q") == "Садовая улица":
		body = features(feature{"Садовая улица", 0, 500})
	case r.URL.Query().Get("q") == "Библиотека":
		body = features(feature{"Библиотека, филиал", 100, 0}, feature{"Библиотека", 0, 2000}, feature{"Библиотека", 0, 1000})
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

type feature struct {
	name        string
	east, north float64
}

func features(list ...feature) string {
	var out []any
	for _, f := range list {
		p := at(f.east, f.north)
		out = append(out, map[string]any{
			"properties": map[string]any{"name": f.name, "street": "Лесная улица", "housenumber": "3", "city": "Примерск"},
			"geometry":   map[string]any{"coordinates": []float64{p.Lon, p.Lat}},
		})
	}
	text, _ := json.Marshal(map[string]any{"features": out})
	return string(text)
}

func straight(path string) string {
	coordinates := path[strings.LastIndex(path, "/")+1:]
	from, to, _ := strings.Cut(coordinates, ";")
	read := func(text string) point {
		lon, lat, _ := strings.Cut(text, ",")
		p, _ := parseExact(lat + "," + lon)
		return p.At
	}
	a, b := read(from), read(to)
	middle := point{(a.Lat + b.Lat) / 2, (a.Lon + b.Lon) / 2}
	steps := []any{
		map[string]any{"geometry": encode(a, middle), "duration": 300, "name": "Лесная улица", "maneuver": map[string]any{"type": "depart"}},
		map[string]any{"geometry": encode(middle, b), "duration": 300, "name": "Садовая улица", "maneuver": map[string]any{"type": "turn", "modifier": "slight left"}},
		map[string]any{"geometry": encode(b), "duration": 0, "name": "", "maneuver": map[string]any{"type": "arrive"}},
	}
	text, _ := json.Marshal(map[string]any{"code": "Ok", "routes": []any{map[string]any{"legs": []any{map[string]any{"steps": steps}}}}})
	return string(text)
}

func encode(points ...point) string {
	var out []byte
	var lat, lon int
	number := func(v int) {
		v <<= 1
		if v < 0 {
			v = ^v
		}
		for ; v >= 32; v >>= 5 {
			out = append(out, byte(v&31|32)+63)
		}
		out = append(out, byte(v)+63)
	}
	for _, p := range points {
		nextLat, nextLon := int(p.Lat*1e6), int(p.Lon*1e6)
		number(nextLat - lat)
		number(nextLon - lon)
		lat, lon = nextLat, nextLon
	}
	return string(out)
}

type fixture struct {
	*Module
	bus   *fakeBus
	phone *fakePhone
	net   *fakeNet
}

func setup(t *testing.T, st *store.Store) *fixture {
	t.Helper()
	if st == nil {
		var err error
		if st, err = store.Open(context.Background(), ":memory:"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
	}
	f := &fixture{bus: &fakeBus{}, phone: &fakePhone{}, net: &fakeNet{}}
	f.Module = New(st, f.bus, fakeSettings{}, f.phone, slog.New(slog.DiscardHandler))
	client := &http.Client{Transport: f.net}
	f.finder, f.router = newService(client), newService(client)
	return f
}

func (f *fixture) run(t *testing.T) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = f.Run(ctx) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	synctest.Wait()
	return stop
}

// view opens a screen and waits until it is ready.
func (f *fixture) view(t *testing.T, path string) proto.View {
	t.Helper()
	for range 60 {
		view, err := f.View(context.Background(), path)
		if err != nil {
			t.Fatalf("view %s: %v", path, err)
		}
		if view.Empty != "Ищу…" && view.Empty != "Строю маршрут…" {
			return view
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("view %s is never ready", path)
	return proto.View{}
}

func code(err error) proto.Code {
	var fail *proto.Error
	if errors.As(err, &fail) {
		return fail.Code
	}
	return ""
}

func TestFromWordsToTheDoor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, nil)
		f.phone.at = &town
		f.run(t)
		said, err := f.Talk(t.Context(), proto.VoiceContext{Path: "maps"}, "Аптека рядом.")
		if err != nil {
			t.Fatal(err)
		}
		found := f.view(t, said.Open.ID)
		if len(found.Rows) != 2 || found.Rows[0].Title != "Аптека · Лесная улица 3" || found.Rows[0].Meta != "300 м" || found.Rows[1].Meta != "900 м" {
			t.Fatalf("rows = %+v", found.Rows)
		}

		path := found.Rows[0].Open
		way := f.view(t, path)
		if way.Status != "пешком" || way.Actions[0].ID != "start" || !strings.Contains(way.Body, "300 м · 10 мин · будете в 00:1") || !strings.Contains(way.Body, "150 м → левее, Садовая улица") {
			t.Fatalf("route = %+v", way)
		}
		if _, err := f.Act(t.Context(), proto.ViewAct{Path: path, Action: "bike"}); err != nil {
			t.Fatal(err)
		}
		if way = f.view(t, path); way.Status != "велосипед" || !strings.Contains(f.net.requests[len(f.net.requests)-1], "/routed-bike/") {
			t.Fatalf("after choosing the bike: %+v", way)
		}

		outcome, err := f.Act(t.Context(), proto.ViewAct{Path: path, Action: "start"})
		if err != nil || outcome.Open != "maps/go" || !f.phone.tracking {
			t.Fatalf("start = %+v, %v, tracking %v", outcome, err, f.phone.tracking)
		}
		time.Sleep(time.Second)
		f.phone.moveTo(at(40, 3))
		going := f.view(t, "maps/go")
		if going.Title != "Левее через 110 м" || !strings.HasPrefix(going.Body, "Садовая улица\nосталось 260 м · ") || going.Image == nil || going.Status != "в 00:08" {
			t.Fatalf("guidance = %+v", going)
		}
		if glance := f.Info(t.Context()).Glance; glance != "→ Аптека" {
			t.Errorf("glance = %q", glance)
		}

		time.Sleep(time.Minute)
		f.phone.moveTo(at(280, 0))
		if there := f.view(t, "maps/go"); there.Title != "Вы на месте" || there.Needs != nil || f.phone.tracking {
			t.Fatalf("at the door: %+v, tracking %v", there, f.phone.tracking)
		}
	})
}

func TestReroute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, nil)
		f.phone.at = &town
		f.run(t)
		if _, err := f.Tools()[1].Call(t.Context(), json.RawMessage(`{"to":"Садовая улица"}`)); err != nil {
			t.Fatal(err)
		}
		routes := func() (n int) {
			f.net.mu.Lock()
			defer f.net.mu.Unlock()
			for _, r := range f.net.requests {
				if strings.Contains(r, "/routed-foot/") {
					n++
				}
			}
			return n
		}
		before := routes()
		walk := func(east, north float64) {
			time.Sleep(2 * time.Second)
			f.phone.moveTo(at(east, north))
			synctest.Wait()
		}
		walk(0, 50)
		walk(60, 60)
		walk(70, 60)
		if n := routes() - before; n != 0 {
			t.Fatalf("%d new routes after two positions", n)
		}
		walk(80, 60)
		time.Sleep(time.Second)
		synctest.Wait()
		if n := routes() - before; n != 1 {
			t.Fatalf("%d new routes, want 1", n)
		}
		if view := f.view(t, "maps/go"); view.Status == "меняю маршрут" || !strings.Contains(view.Body, "осталось 450 м") {
			t.Fatalf("after the new route: %+v", view)
		}

		// The service is down: the guidance stays and asks again, but not at
		// every position.
		f.net.mu.Lock()
		f.net.status = 503
		f.net.mu.Unlock()
		for range 30 {
			walk(300, 60)
		}
		if n := routes() - before; n < 4 || n > 8 {
			t.Errorf("%d requests in a minute without a service", n)
		}
		if view := f.view(t, "maps/go"); view.Status != "меняю маршрут" {
			t.Errorf("status = %q", view.Status)
		}
	})
}

func TestGuidanceSurvivesRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := setup(t, nil)
		first.phone.at = &town
		stop := first.run(t)
		if _, err := first.Tools()[1].Call(t.Context(), json.RawMessage(`{"to":"Садовая улица","mode":"bike"}`)); err != nil {
			t.Fatal(err)
		}
		stop()

		time.Sleep(time.Minute)
		second := setup(t, first.store)
		second.run(t)
		if !second.phone.tracking || second.Info(t.Context()).Glance == "" {
			t.Fatal("the guidance is forgotten")
		}
		second.phone.moveTo(at(0, 100))
		time.Sleep(time.Second)
		synctest.Wait()
		if view := second.view(t, "maps/go"); !strings.Contains(view.Body, "осталось 400 м") {
			t.Fatalf("view = %+v", view)
		}
		if _, err := second.Act(t.Context(), proto.ViewAct{Path: "maps/go", Action: "stop"}); err != nil {
			t.Fatal(err)
		}
		third := setup(t, first.store)
		third.run(t)
		if third.phone.tracking {
			t.Fatal("a route that was ended comes back")
		}
	})
}

func TestForgottenGuidanceEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, nil)
		f.phone.at = &town
		f.run(t)
		if _, err := f.Tools()[1].Call(t.Context(), json.RawMessage(`{"to":"Садовая улица"}`)); err != nil {
			t.Fatal(err)
		}
		f.bus.taken()
		time.Sleep(time.Minute)
		if view := f.view(t, "maps/go"); view.Status != "нет точного места" {
			t.Errorf("without positions: %q", view.Status)
		}
		if changed := f.bus.taken(); !slices.Contains(changed, "view:maps/go") {
			t.Error("the screen is not told that the position is lost")
		}
		for range 40 {
			time.Sleep(time.Minute)
			f.phone.moveTo(at(5, 100))
		}
		synctest.Wait()
		if f.phone.tracking || f.view(t, "maps/go").Empty == "" {
			t.Fatal("the phone is still tracked after standing for 40 minutes")
		}
	})
}

func TestWithoutPosition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, nil)
		view := f.view(t, "maps/find/аптека рядом")
		if !strings.Contains(view.Empty, "Не знаю, где вы") || !slices.Contains(view.Needs, "location") {
			t.Fatalf("view = %+v", view)
		}
		f.bus.taken()
		if err := f.Signal(t.Context(), proto.ViewSignal{Path: view.Path, Location: proto.Location{Lat: town.Lat, Lon: town.Lon}}); err != nil {
			t.Fatal(err)
		}
		if changed := f.bus.taken(); !slices.Equal(changed, []string{"view:" + view.Path}) {
			t.Fatalf("changed = %v", changed)
		}
		if view = f.view(t, view.Path); len(view.Rows) != 2 {
			t.Fatalf("with a position: %+v", view)
		}
		if err := f.Signal(t.Context(), proto.ViewSignal{Path: view.Path, Location: proto.Location{Lat: 100}}); code(err) != proto.BadRequest {
			t.Errorf("impossible position: %v", err)
		}
		// The next steps change nothing on this screen, a longer walk does.
		for _, c := range []struct {
			north float64
			want  int
		}{{20, 0}, {50, 0}, {90, 1}, {110, 0}} {
			time.Sleep(time.Second)
			f.bus.taken()
			p := at(0, c.north)
			_ = f.Signal(t.Context(), proto.ViewSignal{Path: view.Path, Location: proto.Location{Lat: p.Lat, Lon: p.Lon}})
			if changed := f.bus.taken(); len(changed) != c.want {
				t.Errorf("%v m away: %v", c.north, changed)
			}
		}
	})
}

func TestRouteToolWithoutPosition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, nil)
		tools := f.Tools()
		start := tools[slices.IndexFunc(tools, func(tool core.Tool) bool { return tool.Name == "route_start" })]
		result, err := start.Call(t.Context(), json.RawMessage(`{"to":"аптека рядом","mode":"bike"}`))
		if err != nil || result.Open == nil || result.Open.ID != "maps/bike/аптека рядом" || !strings.Contains(result.Text, "not known yet") {
			t.Fatalf("result = %+v, %v", result, err)
		}
		// Opening the screen brings the position, and the way is there.
		f.view(t, result.Open.ID)
		if err := f.Signal(t.Context(), proto.ViewSignal{Path: result.Open.ID, Location: proto.Location{Lat: town.Lat, Lon: town.Lon}}); err != nil {
			t.Fatal(err)
		}
		if view := f.view(t, result.Open.ID); len(view.Actions) == 0 || view.Actions[0].ID != "start" {
			t.Fatalf("with a position: %+v", view)
		}
	})
}

func TestFavourites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, nil)
		home := func() proto.View {
			said, err := f.Talk(t.Context(), proto.VoiceContext{Path: "maps"}, "поехали домой на машине")
			if err != nil || said.Open.ID != "maps/car/home" {
				t.Fatalf("said = %+v, %v", said, err)
			}
			return f.view(t, said.Open.ID)
		}
		if view := home(); !strings.Contains(view.Empty, "запомни это место как дом") {
			t.Fatalf("unknown home: %+v", view)
		}
		if _, err := f.Talk(t.Context(), proto.VoiceContext{Path: "maps"}, "запомни это место как дом"); code(err) != proto.Unavailable {
			t.Fatalf("without a position: %v", err)
		}
		p := at(0, 700)
		f.phone.receive(proto.Location{Lat: p.Lat, Lon: p.Lon, Accuracy: 500, At: time.Now()})
		if _, err := f.Talk(t.Context(), proto.VoiceContext{Path: "maps"}, "запомни это место как дом"); code(err) != proto.Unavailable {
			t.Fatalf("with a rough position: %v", err)
		}
		time.Sleep(time.Second)
		f.phone.moveTo(p)
		said, err := f.Talk(t.Context(), proto.VoiceContext{Path: "maps"}, "Запомни это место как дом.")
		if err != nil || said.Receipt.Detail != "Дом" {
			t.Fatalf("said = %+v, %v", said, err)
		}
		time.Sleep(time.Second)
		f.phone.moveTo(town)
		if view := home(); view.Title != "Дом" || view.Status != "машина" || !strings.Contains(view.Body, "700 м") {
			t.Fatalf("home = %+v", view)
		}
		if rows := f.view(t, "maps").Rows; len(rows) != 1 || rows[0].Meta != "700 м" || rows[0].Open != "maps/to/home" {
			t.Fatalf("rows = %+v", rows)
		}
	})
}

func TestOpenedFromAnotherModule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, nil)
		f.phone.at = &town
		// An event's place with an office after the address.
		if view := f.view(t, "maps/to/Садовая улица, офис 12"); view.Title != "Садовая улица" || !strings.Contains(view.Body, "500 м") {
			t.Fatalf("view = %+v", view)
		}
		view := f.view(t, "maps/to/Библиотека")
		if !strings.Contains(view.Body, "1 км") || len(view.Rows) != 0 || view.Actions[0].ID != "start" || view.Actions[1].ID != "others" {
			t.Fatalf("the nearest place of this name is not first: %+v", view)
		}
		if outcome, err := f.Act(t.Context(), proto.ViewAct{Path: view.Path, Action: "others"}); err != nil || outcome.Open != "maps/find/Библиотека" {
			t.Fatalf("other places: %+v, %v", outcome, err)
		}
		if view = f.view(t, "maps/to/https://meet.example/abc"); !strings.Contains(view.Empty, "Не нашёл") {
			t.Fatalf("a place that is not on the map: %+v", view)
		}
		for _, path := range []string{"maps/to/", "maps/else", "maps/find/"} {
			if _, err := f.View(t.Context(), path); code(err) != proto.NotFound {
				t.Errorf("%s: %v", path, err)
			}
		}
	})
}

func TestServicesAreTreatedWell(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, nil)
		f.phone.at = &town
		var group sync.WaitGroup
		for _, query := range []string{"Садовая улица", "Библиотека", "Садовая улица", "Библиотека"} {
			group.Go(func() { f.view(t, "maps/find/"+query) })
		}
		group.Wait()
		if len(f.net.requests) != 2 {
			t.Errorf("%d requests for two questions: %v", len(f.net.requests), f.net.requests)
		}
		if gap := f.net.at[1].Sub(f.net.at[0]); gap < pause {
			t.Errorf("only %v between requests", gap)
		}
		if f.net.agents[0] != "VEQRI/0.2" {
			t.Errorf("agent = %q", f.net.agents[0])
		}
		f.net.status = http.StatusTooManyRequests
		if view := f.view(t, "maps/find/Озеро"); !strings.Contains(view.Empty, "просит подождать") {
			t.Errorf("view = %+v", view)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		if _, err := f.find(ctx, "Река"); err == nil || time.Since(start) > 200*time.Millisecond {
			t.Errorf("a cancelled search ended after %v with %v", time.Since(start), err)
		}
	})
}

func TestParseRoute(t *testing.T) {
	step := func(kind, side, name string, seconds float64, points ...point) map[string]any {
		return map[string]any{"geometry": encode(points...), "duration": seconds, "name": name, "ref": "A1", "maneuver": map[string]any{"type": kind, "modifier": side}}
	}
	body := func(gap float64, steps ...any) []byte {
		text, _ := json.Marshal(map[string]any{"code": "Ok", "waypoints": []any{map[string]any{"distance": gap}},
			"routes": []any{map[string]any{"legs": []any{map[string]any{"steps": steps}}}}})
		return text
	}
	steps := []any{
		step("depart", "", "Лесная", 10, town, at(0, 100)),
		step("new name", "straight", "Полевая", 20, at(0, 100), at(0, 200)),
		step("turn", "left", "", 5, at(0, 200), at(-50, 200)),
		step("arrive", "", "", 0, at(-50, 200)),
	}
	got, err := parseRoute(body(5, steps...))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.turns) != 3 || got.turns[0].lasts != 30*time.Second || !about(got.turns[1].at, 200, 1) || got.turns[1].street != "A1" ||
		!about(got.line.length(), 250, 1) || got.lasts != 35*time.Second {
		t.Fatalf("route = %+v", got)
	}
	if _, err := parseRoute(body(5000, steps...)); !errors.Is(err, errNoRoute) {
		t.Errorf("a street 5 km away: %v", err)
	}
	if _, err := parseRoute([]byte(`{"code":"NoRoute"}`)); !errors.Is(err, errNoRoute) {
		t.Errorf("NoRoute: %v", err)
	}
	for _, broken := range []string{`{}`, `<html>`, `{"code":"Ok"}`, `{"code":"Ok","routes":[{"legs":[{"steps":[{"geometry":"_"}]}]}]}`} {
		if got, err := parseRoute([]byte(broken)); err == nil {
			t.Errorf("parseRoute(%s) = %+v", broken, got)
		}
	}
}

func TestSlowServiceDoesNotHoldTheScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, nil)
		f.phone.at = &town
		f.net.takes = 5 * time.Second
		open := func() (proto.View, time.Duration) {
			t.Helper()
			start := time.Now()
			view, err := f.View(t.Context(), "maps/find/Садовая улица")
			if err != nil {
				t.Fatal(err)
			}
			return view, time.Since(start)
		}
		if view, took := open(); view.Empty != "Ищу…" || view.Title != "Садовая улица" || view.Talk == "" || took > patience {
			t.Fatalf("after %v: %+v", took, view)
		}
		f.bus.taken()
		time.Sleep(5 * time.Second)
		if changed := f.bus.taken(); !slices.Equal(changed, []string{"view:maps/find/Садовая улица"}) {
			t.Fatalf("changed = %v", changed)
		}
		if view, took := open(); len(view.Rows) != 1 || took != 0 {
			t.Fatalf("when it is ready, after %v: %+v", took, view)
		}

		// A new version is late: the old one stays on the screen.
		time.Sleep(keep)
		if view, took := open(); len(view.Rows) != 1 || took > patience {
			t.Fatalf("while a new version is made, after %v: %+v", took, view)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if n := len(f.net.requests); n != 2 {
			t.Errorf("%d requests, want 2", n)
		}
	})
}

// TestLive asks both public services once about places everybody knows.
func TestLive(t *testing.T) {
	if os.Getenv("VEQRI_LIVE") == "" {
		t.Skip("set VEQRI_LIVE=1 to ask photon.komoot.io and routing.openstreetmap.de")
	}
	st, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	phone := &fakePhone{at: &point{55.7539, 37.6208}} // Red Square
	f := &fixture{Module: New(st, &fakeBus{}, fakeSettings{}, phone, slog.New(slog.NewTextHandler(os.Stderr, nil)))}
	for _, path := range []string{"maps/find/аптека рядом", "maps/find/до вокзала", "maps/to/до Третьяковской галереи", "maps/bike/Большой театр"} {
		view := f.view(t, path)
		if view.Empty != "" {
			t.Fatalf("%s: %+v", path, view)
		}
		t.Logf("%s · %s\n%s", view.Title, view.Status, view.Body)
		for _, row := range view.Rows {
			t.Logf("%s | %s", row.Title, row.Meta)
		}
	}
}
