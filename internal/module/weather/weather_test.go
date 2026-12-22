package weather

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
	"sync/atomic"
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

type fakeSettings struct{ core.Settings }

func (fakeSettings) Get() proto.Settings  { return proto.Settings{Lang: proto.Russian} }
func (fakeSettings) Zone() *time.Location { return time.UTC }

// fakeLocator knows the place while it is set.
type fakeLocator struct {
	at      atomic.Pointer[proto.Location]
	receive func(proto.Location)
}

func (l *fakeLocator) OnLocation(fn func(proto.Location)) { l.receive = fn }

// move is a new position from the phone.
func (l *fakeLocator) move(at proto.Location) {
	l.at.Store(&at)
	l.receive(at)
}

func (l *fakeLocator) Location(context.Context, time.Duration) (proto.Location, bool) {
	at := l.at.Load()
	if at == nil {
		return proto.Location{}, false
	}
	return *at, true
}

// fakeSky answers like open-meteo.com: every hour has the code that codes gives
// for the hours since midnight UTC.
type fakeSky struct {
	mu       sync.Mutex
	requests []string
	down     bool
	code     func(hour int) int
}

func (s *fakeSky) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r.URL.String())
	if s.down {
		return nil, errors.New("no network")
	}
	var body any
	if r.URL.Host == "geocoding-api.open-meteo.com" {
		body = map[string]any{}
		if r.URL.Query().Get("name") == "Казань" {
			body = map[string]any{"results": []map[string]any{
				{"name": "Казань", "latitude": 59.16, "longitude": 49.93},
				{"name": "Казань", "latitude": 55.79, "longitude": 49.12, "population": 1243500},
				{"name": "Казанье", "latitude": 1, "longitude": 1, "population": 9000000},
			}}
		}
	} else {
		body = s.forecast()
	}
	text, _ := json.Marshal(body)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(text)))}, nil
}

func (s *fakeSky) forecast() any {
	start := time.Now().UTC().Truncate(24 * time.Hour)
	var times, dates []string
	var temps, zeros []float64
	var codes, chances, dayCodes []int
	for i := range 72 {
		times = append(times, start.Add(time.Duration(i)*time.Hour).Format("2006-01-02T15:04"))
		temps = append(temps, float64(-i%10))
		codes = append(codes, s.code(i))
		chances = append(chances, 80)
	}
	for i := range 3 {
		dates = append(dates, start.AddDate(0, 0, i).Format(time.DateOnly))
		zeros = append(zeros, -0.2)
		dayCodes = append(dayCodes, 73)
	}
	return map[string]any{
		"utc_offset_seconds": 0,
		"current":            map[string]any{"temperature_2m": -2.6, "apparent_temperature": -8.0, "weather_code": s.code(time.Now().UTC().Hour()), "wind_speed_10m": 5.2},
		"hourly":             map[string]any{"time": times, "temperature_2m": temps, "weather_code": codes, "precipitation_probability": chances},
		"daily": map[string]any{"time": dates, "weather_code": dayCodes, "temperature_2m_max": zeros, "temperature_2m_min": zeros,
			"precipitation_probability_max": []int{90, 10, 0}},
	}
}

func (s *fakeSky) set(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

func (s *fakeSky) forecasts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.requests {
		if strings.Contains(r, "/v1/forecast") {
			n++
		}
	}
	return n
}

func setup(t *testing.T) (*Module, *fakeSky, *fakeLocator) {
	t.Helper()
	st, err := store.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sky := &fakeSky{code: func(hour int) int {
		if hour >= 17 && hour < 20 {
			return 63
		}
		return 3
	}}
	locator := &fakeLocator{}
	m := New(st, &fakeBus{}, fakeSettings{}, locator, slog.New(slog.DiscardHandler))
	m.service = service{client: &http.Client{Transport: sky}}
	return m, sky, locator
}

func code(err error) proto.Code {
	var fail *proto.Error
	if errors.As(err, &fail) {
		return fail.Code
	}
	return ""
}

// run starts the module until the test ends. synctest's clock starts at
// midnight UTC.
func run(t *testing.T, m *Module) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = m.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	synctest.Wait()
}

func TestHomeFollowsTheOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, sky, locator := setup(t)
		home := func() *proto.Weather {
			var now proto.Now
			m.Home(t.Context(), &now)
			return now.Weather
		}
		time.Sleep(10 * time.Hour)
		run(t, m)
		if home() != nil || sky.forecasts() != 0 {
			t.Fatal("weather for an unknown place")
		}
		locator.at.Store(&proto.Location{Lat: 10.123456, Lon: 20.98765})
		time.Sleep(6 * time.Minute)
		synctest.Wait()
		got := home()
		if got == nil || got.Temp != -3 || got.Text != "пасмурно" || got.Later != "дождь с 17" {
			t.Fatalf("weather = %+v", got)
		}
		if last := sky.requests[len(sky.requests)-1]; !strings.Contains(last, "latitude=10.12&") || !strings.Contains(last, "longitude=20.99&") {
			t.Errorf("the exact position left the house: %s", last)
		}

		// The phone goes away: the last place still counts, twice an hour.
		locator.at.Store(nil)
		before := sky.forecasts()
		time.Sleep(3 * time.Hour)
		synctest.Wait()
		if n := sky.forecasts() - before; n < 5 || n > 6 {
			t.Errorf("%d refreshes in three hours", n)
		}

		// Old weather is worse than none.
		sky.set(true)
		time.Sleep(2 * time.Hour)
		if home() == nil {
			t.Error("weather disappeared after two hours without a network")
		}
		time.Sleep(2 * time.Hour)
		if home() != nil {
			t.Error("weather is still shown after four hours")
		}
	})
}

func TestFirstPositionBringsTheWeather(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, sky, locator := setup(t)
		run(t, m)
		sky.set(true)
		for range 20 { // the phone sends more while it moves
			locator.move(proto.Location{Lat: 10, Lon: 20})
			synctest.Wait()
		}
		if n := sky.forecasts(); n != 1 {
			t.Errorf("%d requests, want one at once and no more for a while", n)
		}
	})
}

func TestReportSurvivesRestart(t *testing.T) {
	m, sky, locator := setup(t)
	locator.at.Store(&proto.Location{Lat: 10, Lon: 20})
	if _, err := m.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	next := New(m.store, &fakeBus{}, fakeSettings{}, &fakeLocator{}, m.log)
	next.service = m.service
	var now proto.Now
	next.Home(t.Context(), &now)
	if now.Weather == nil || sky.forecasts() != 1 {
		t.Fatalf("after a restart: %+v, %d requests", now.Weather, sky.forecasts())
	}
}

func TestCityByVoice(t *testing.T) {
	m, _, _ := setup(t)
	if _, err := m.Talk(t.Context(), proto.VoiceContext{}, "погода в Вымышленске"); code(err) != proto.NotFound {
		t.Fatalf("unknown city: %v", err)
	}
	said, err := m.Talk(t.Context(), proto.VoiceContext{}, "Какая погода в Казани?")
	if err != nil || said.Open.ID != "weather/city" {
		t.Fatalf("said = %+v, %v", said, err)
	}
	view, err := m.View(t.Context(), "weather/city")
	if err != nil || view.Title != "Казань" || !strings.Contains(view.Body, "−3°") {
		t.Fatalf("view = %+v, %v", view, err)
	}
	if got := m.get(t.Context()).City; got.Lat != 55.79 {
		t.Errorf("the smaller town of the same name was chosen: %+v", got)
	}
	if view, _ = m.View(t.Context(), "weather"); view.Title != "Казань" {
		t.Errorf("without a phone the city is the place: %+v", view)
	}
}

func TestScreenWithoutWeather(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, sky, locator := setup(t)
		open := func() proto.View {
			t.Helper()
			view, err := m.View(t.Context(), "weather")
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			return view
		}
		if view := open(); view.Empty != "Узнаю погоду…" {
			t.Fatalf("before the first answer: %+v", view)
		}
		run(t, m)
		if view := open(); !strings.Contains(view.Empty, "Не знаю, где вы") {
			t.Fatalf("without a place: %+v", view)
		}
		locator.at.Store(&proto.Location{Lat: 10, Lon: 20})
		sky.set(true)
		for range 20 {
			open() // looking again and again asks once a minute
		}
		if n := sky.forecasts(); n != 0 {
			t.Fatalf("%d requests at once", n)
		}
		time.Sleep(retryOpen)
		open()
		if view := open(); !strings.Contains(view.Empty, "не отвечает") {
			t.Fatalf("without the service: %+v", view)
		}
		if _, err := m.Tools()[0].Call(t.Context(), json.RawMessage(`{"city":"Казань"}`)); code(err) != proto.Unavailable {
			t.Fatalf("tool: %v", err)
		}
		sky.set(false)
		time.Sleep(retryOpen)
		open()
		if view := open(); !strings.Contains(view.Body, "−3°") {
			t.Fatalf("after all: %+v", view)
		}
	})
}

func TestOldCityIsLoadedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _, locator := setup(t)
		locator.at.Store(&proto.Location{Lat: 10, Lon: 20})
		run(t, m)
		if _, err := m.Talk(t.Context(), proto.VoiceContext{}, "погода в Казани"); err != nil {
			t.Fatal(err)
		}
		if view, _ := m.View(t.Context(), "weather"); view.Title != "Погода" || len(view.Rows) != 1 || view.Rows[0].Open != "weather/city" {
			t.Fatalf("the city took the place of the owner: %+v", view)
		}
		time.Sleep(2 * time.Hour)
		if view, err := m.View(t.Context(), "weather/city"); err != nil || view.Status != "данные от 00:00" {
			t.Fatalf("at once: %+v, %v", view, err)
		}
		synctest.Wait()
		if view, _ := m.View(t.Context(), "weather/city"); view.Status != "данные от 02:00" {
			t.Fatalf("a moment later: %+v", view)
		}
	})
}

func TestLater(t *testing.T) {
	start := time.Date(2030, 1, 10, 0, 0, 0, 0, time.UTC)
	r := func(codes map[int]int) *report {
		got := &report{FetchedAt: start, Current: hour{At: start, Code: codes[0]}}
		for i := range 48 {
			got.Hours = append(got.Hours, hour{At: start.Add(time.Duration(i) * time.Hour), Code: codes[i], Chance: 60})
		}
		return got
	}
	for _, c := range []struct {
		name  string
		codes map[int]int
		want  string
	}{
		{"nothing changes", nil, ""},
		{"rain later", map[int]int{5: 61}, "дождь с 05"},
		{"too far away", map[int]int{13: 61}, ""},
		{"rain ends", map[int]int{0: 61, 1: 61, 2: 63}, "до 03"},
		{"a break is not the end", map[int]int{0: 61, 1: 61, 3: 63}, "до 04"},
		{"rain turns into snow", map[int]int{0: 61, 1: 61, 2: 73, 3: 73}, "снег с 02"},
		{"thunder", map[int]int{4: 95}, "гроза с 04"},
	} {
		if got := r(c.codes).later(proto.Russian, start); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	unlikely := r(map[int]int{5: 61})
	unlikely.Hours[5].Chance = 10
	if got := unlikely.later(proto.Russian, start); got != "" {
		t.Errorf("unlikely rain: %q", got)
	}
}

func TestDescribe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _, _ := setup(t)
		time.Sleep(10*time.Hour + 5*time.Minute)
		got, err := m.service.forecast(t.Context(), place{})
		if err != nil {
			t.Fatal(err)
		}
		text := got.describe(proto.Russian, time.Now())
		for _, want := range []string{"−3° пасмурно, ощущается −8°\n", "ветер 5 м/с · дождь с 17", "\n12:00  ", "\n18:00  −8° дождь 80%", "\nсб 1  0°…0° снег 90%", "\nвс 2  0°…0° снег\n"} {
			if !strings.Contains(text+"\n", want) {
				t.Errorf("%q is missing in:\n%s", want, text)
			}
		}
	})
}

func TestCityNames(t *testing.T) {
	for spoken, want := range map[string]string{
		"Какая погода в Казани?":           "Казань",
		"погода в Нижнем Новгороде":        "Нижний Новгород",
		"в Санкт-Петербурге завтра":        "Санкт-Петербург",
		"а в Питере":                       "Санкт-Петербург",
		"Ростове-на-Дону":                  "Ростов-на-Дону",
		"погода в Ростове на Дону сегодня": "Ростов-на-Дону",
		"покажи погоду в Москве":           "Москва",
		"в Сочи":                       "Сочи",
		"в Набережных Челнах":          "Набережные Челны",
		"в Новом Уренгое":              "Новый Уренгой",
		"в Старом Осколе":              "Старый Оскол",
		"в Туле":                       "Тула",
		"в Ярославле":                  "Ярославль",
		"в Иванове":                    "Иваново",
		"в Химках":                     "Химки",
		"Уфа":                          "Уфа",
		"what is the weather in Oslo?": "Oslo",
	} {
		if got := nominatives(cityName(spoken)); !slices.Contains(got, want) {
			t.Errorf("%q: %q, want %q among them", spoken, got, want)
		}
	}
	if got := cityName("какая сейчас погода"); got != "" {
		t.Errorf("no city, got %q", got)
	}
}

// TestLive asks the real service once for a well-known city.
func TestLive(t *testing.T) {
	if os.Getenv("VEQRI_LIVE") == "" {
		t.Skip("set VEQRI_LIVE=1 to ask open-meteo.com")
	}
	where, err := openMeteo.city(t.Context(), cityName("погода в Нижнем Новгороде"), proto.Russian)
	if err != nil || where.Name != "Нижний Новгород" {
		t.Fatalf("city = %+v, %v", where, err)
	}
	got, err := openMeteo.forecast(t.Context(), where)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + got.describe(proto.Russian, time.Now()))
}
