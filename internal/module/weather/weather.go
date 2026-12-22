// Package weather tells the weather where the owner is, from open-meteo.com.
package weather

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	fresh     = 30 * time.Minute // a report is loaded again after this
	usable    = 3 * time.Hour    // an older report is not shown on the home screen
	retry     = 5 * time.Minute  // after a failure
	retryOpen = time.Minute      // the same while somebody looks
	placeAge  = time.Hour        // a position older than this is asked for again
	stateKey  = "weather"
	cityPath  = "weather/city"
	placeStep = 0.05 // degrees, about 5 km: a smaller move does not change the weather
)

// place is where a forecast is for. Name is empty for the owner's position.
type place struct {
	Name string  `json:"name,omitempty"`
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
}

func (p place) near(other place) bool {
	return math.Abs(p.Lat-other.Lat) < placeStep && math.Abs(p.Lon-other.Lon) < placeStep
}

// state is kept in kv, so the weather is there right after a start.
type state struct {
	Here *report `json:"here,omitempty"` // the last known position, or City
	Last *place  `json:"last,omitempty"`
	City *place  `json:"city,omitempty"` // the last city asked for by voice
	Town *report `json:"town,omitempty"` // the forecast for City
}

// Phone is what the weather needs from the phone.
type Phone interface {
	core.Locator
	OnLocation(fn func(proto.Location))
}

type Module struct {
	store    *store.Store
	bus      core.Bus
	settings core.Settings
	locator  core.Locator
	log      *slog.Logger
	service  service

	loading chan struct{} // held by the one refresh that runs
	wake    chan struct{} // a screen wants newer weather

	mu       sync.Mutex
	state    state
	loaded   bool
	tried    time.Time
	failure  error // of the last refresh
	wantTown bool
}

func New(st *store.Store, bus core.Bus, settings core.Settings, phone Phone, log *slog.Logger) *Module {
	m := &Module{
		store: st, bus: bus, settings: settings, locator: phone, log: log, service: openMeteo,
		loading: make(chan struct{}, 1), wake: make(chan struct{}, 1),
	}
	phone.OnLocation(m.found)
	return m
}

// found ends the wait of a refresh that did not know the place.
func (m *Module) found(proto.Location) {
	m.mu.Lock()
	waits := errors.Is(m.failure, errNoPlace)
	if waits {
		m.failure, m.tried = nil, time.Time{}
	}
	m.mu.Unlock()
	if waits {
		m.poke()
	}
}

func (m *Module) text(ru, en string) string { return core.Text(m.settings.Get().Lang, ru, en) }

// get returns the state, read from the store the first time.
func (m *Module) get(ctx context.Context) state {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.loaded {
		if _, err := m.store.Get(ctx, stateKey, &m.state); err != nil {
			m.log.Warn("read the saved weather", "error", err)
			return state{}
		}
		m.loaded = true
	}
	return m.state
}

func (m *Module) update(ctx context.Context, change func(*state)) {
	m.get(ctx)
	m.mu.Lock()
	change(&m.state)
	err := m.store.Put(ctx, stateKey, m.state)
	m.mu.Unlock()
	if err != nil {
		m.log.Warn("save the weather", "error", err)
	}
	for _, topic := range []string{"now", "modules", "view:weather", "view:" + cityPath} {
		m.bus.Changed(topic)
	}
}

// Run keeps the report fresh. It looks at the clock every minute, because a
// long timer stands still while the computer sleeps.
func (m *Module) Run(ctx context.Context) error {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	m.renew(ctx, 0)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-m.wake:
			m.renew(ctx, retryOpen)
		case <-tick.C:
			m.renew(ctx, retry)
		}
	}
}

// renew loads what is too old, unless the last attempt was less than wait ago.
func (m *Module) renew(ctx context.Context, wait time.Duration) {
	now := m.get(ctx)
	m.mu.Lock()
	here := (now.Here == nil || now.Here.age() >= fresh) && time.Since(m.tried) >= wait
	town := m.wantTown && now.City != nil
	m.wantTown = false
	if here {
		m.tried = time.Now()
	}
	m.mu.Unlock()
	if town {
		if _, err := m.town(ctx, *now.City); err != nil && ctx.Err() == nil {
			m.log.Info("the weather is not available", "error", err)
		}
	}
	if !here {
		return
	}
	_, err := m.refresh(ctx)
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	m.failure = err
	m.mu.Unlock()
	if err != nil {
		m.bus.Changed("view:weather")
	}
}

// poke makes Run look at once. The open screen gets the result as a push.
func (m *Module) poke() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

var errNoPlace = errors.New("the owner's place is not known")

// refresh loads the report for the owner's place: where the phone is, where it
// was, or the city named by voice.
func (m *Module) refresh(ctx context.Context) (*report, error) {
	select {
	case m.loading <- struct{}{}:
		defer func() { <-m.loading }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	now := m.get(ctx)
	var where *place
	if at, ok := m.locator.Location(ctx, placeAge); ok {
		where = &place{Lat: round(at.Lat, 2), Lon: round(at.Lon, 2)}
		m.update(ctx, func(s *state) { s.Last = where })
	} else if now.Last != nil {
		where = now.Last
	} else if now.City != nil {
		where = now.City
	} else {
		return nil, errNoPlace
	}
	// Another caller may have loaded it while this one waited.
	if now.Here != nil && now.Here.age() < fresh && now.Here.Place.near(*where) {
		return now.Here, nil
	}
	got, err := m.service.forecast(ctx, *where)
	if err != nil {
		return nil, err
	}
	m.update(ctx, func(s *state) { s.Here = got })
	return got, nil
}

// town loads the forecast for a named place and remembers it as the city. It is
// the owner's place too while no other is known.
func (m *Module) town(ctx context.Context, where place) (*report, error) {
	got, err := m.service.forecast(ctx, where)
	if err != nil {
		return nil, err
	}
	m.update(ctx, func(s *state) {
		s.City, s.Town = &where, got
		if s.Last == nil {
			s.Here = got
		}
	})
	return got, nil
}

func (m *Module) problem(err error) *proto.Error {
	switch {
	case errors.Is(err, errNoPlace):
		return proto.Fail(proto.Unavailable, m.text(
			"Не знаю, где вы. Назовите город", "I do not know where you are. Name a city"))
	case errors.Is(err, errNoCity):
		return proto.Fail(proto.NotFound, m.text("Не нашёл такой город. Скажите ещё раз", "I did not find this city. Say it again"))
	default:
		m.log.Info("the weather is not available", "error", err)
		return proto.Fail(proto.Unavailable, m.text(
			"Сервис погоды не отвечает. Попробуйте позже", "The weather service does not answer. Try later"))
	}
}

func (m *Module) Info(ctx context.Context) proto.ModuleInfo {
	info := proto.ModuleInfo{ID: "weather", Title: m.text("Погода", "Weather"), Screen: proto.ScreenView}
	if here := m.get(ctx).Here; here != nil && here.age() < usable {
		info.Glance = degrees(here.at(time.Now()).Temp) + " " + word(m.settings.Get().Lang, here.at(time.Now()).Code)
	}
	return info
}

func (m *Module) Home(ctx context.Context, now *proto.Now) {
	here := m.get(ctx).Here
	if here == nil || here.age() >= usable {
		return
	}
	lang, at := m.settings.Get().Lang, time.Now()
	current := here.at(at)
	now.Weather = &proto.Weather{
		Temp: round(current.Temp, 0), Text: word(lang, current.Code), Later: here.later(lang, at), At: here.FetchedAt,
	}
}

func (m *Module) View(ctx context.Context, path string) (proto.View, error) {
	view := proto.View{Path: path, Title: m.text("Погода", "Weather"), Talk: m.text("назовите город", "name a city")}
	now := m.get(ctx)
	var got *report
	switch {
	case path == "weather" && now.Here != nil:
		got = now.Here
		if now.City != nil && got.Place.Name == "" {
			view.Rows = []proto.Row{{ID: "city", Title: now.City.Name, Open: cityPath}}
		}
	case path == "weather":
		m.mu.Lock()
		failure := m.failure
		m.mu.Unlock()
		view.Empty = m.text("Узнаю погоду…", "Asking for the weather…")
		if failure != nil {
			view.Empty = m.problem(failure).Message
		}
		m.poke()
		return view, nil
	case path == cityPath && now.Town != nil:
		got = now.Town
	default:
		return proto.View{}, proto.Fail(proto.NotFound, m.text("Такого экрана нет", "There is no such screen"))
	}
	if got.age() >= fresh {
		m.mu.Lock()
		m.wantTown = m.wantTown || path == cityPath
		m.mu.Unlock()
		m.poke()
	}
	if got.Place.Name != "" {
		view.Title = got.Place.Name
	}
	view.Status = m.text("данные от ", "as of ") + got.FetchedAt.In(m.settings.Zone()).Format("15:04")
	view.Body = got.describe(m.settings.Get().Lang, time.Now())
	return view, nil
}

func (m *Module) Act(context.Context, proto.ViewAct) (proto.Outcome, error) {
	return proto.Outcome{}, proto.Fail(proto.BadRequest, m.text("Здесь так нельзя", "This does not work here"))
}

func (m *Module) Talk(ctx context.Context, _ proto.VoiceContext, spoken string) (proto.VoiceResult, error) {
	name := cityName(spoken)
	if name == "" {
		return proto.VoiceResult{Text: spoken, Open: &proto.Link{Screen: proto.ScreenView, ID: "weather"}}, nil
	}
	where, err := m.service.city(ctx, name, m.settings.Get().Lang)
	if err != nil {
		return proto.VoiceResult{}, m.problem(err)
	}
	if _, err := m.town(ctx, where); err != nil {
		return proto.VoiceResult{}, m.problem(err)
	}
	return proto.VoiceResult{Text: spoken, Open: &proto.Link{Screen: proto.ScreenView, ID: cityPath}}, nil
}

// notCity are the words around the name of a city.
var notCity = strings.Fields("какая какой сейчас сегодня завтра будет покажи скажи а погода погоду прогноз в во на для " +
	"what is what's the weather forecast in for at now today tomorrow show like")

// cityName leaves only the name in "какая погода в Казани?". Inside the name
// such a word belongs to it, and maps write that with hyphens: "Ростов-на-Дону".
func cityName(spoken string) string {
	words := strings.FieldsFunc(spoken, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(".,!?«»\"", r) })
	around := func(word string) bool { return slices.Contains(notCity, strings.ToLower(word)) }
	for len(words) > 0 && around(words[0]) {
		words = words[1:]
	}
	for len(words) > 0 && around(words[len(words)-1]) {
		words = words[:len(words)-1]
	}
	return strings.ReplaceAll(strings.Join(words, " "), " на ", "-на-")
}

func (m *Module) Tools() []core.Tool {
	return []core.Tool{{
		Name:        "weather",
		Description: "Weather now, by the hour for a day and by the day for a week. Without a city it is for the place where the owner is.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"city":{"type":"string","description":"name of a city in the nominative case, for example Казань"}},"additionalProperties":false}`),
		Call:        m.tool,
	}}
}

func (m *Module) tool(ctx context.Context, args json.RawMessage) (core.ToolResult, error) {
	var in struct{ City string }
	if err := json.Unmarshal(args, &in); err != nil {
		return core.ToolResult{}, fmt.Errorf("arguments: %w", err)
	}
	lang := m.settings.Get().Lang
	var got *report
	var err error
	if city := strings.TrimSpace(in.City); city != "" {
		var where place
		if where, err = m.service.city(ctx, city, lang); err == nil {
			got, err = m.service.forecast(ctx, where)
		}
	} else if got = m.get(ctx).Here; got == nil || got.age() >= fresh {
		got, err = m.refresh(ctx)
	}
	if err != nil {
		return core.ToolResult{}, m.problem(err)
	}
	name := got.Place.Name
	if name == "" {
		name = "where the owner is"
	}
	return core.ToolResult{Text: name + ", as of " + got.FetchedAt.In(m.settings.Zone()).Format("15:04") + "\n" + got.describe(lang, time.Now())}, nil
}

func round(value float64, digits int) float64 {
	scale := math.Pow10(digits)
	return math.Round(value*scale)/scale + 0 // never a negative zero
}
