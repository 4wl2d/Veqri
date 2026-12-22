// Package maps finds places and leads the owner to them. Places come from
// photon.komoot.io, routes from routing.openstreetmap.de; both serve
// OpenStreetMap data and need no key.
package maps

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/phrase"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	hereAge      = 2 * time.Minute  // a position is where the owner is now
	locateTime   = 3 * time.Second  // how long a screen waits for the phone
	stayed       = 60.0             // metres; a smaller move changes no search and no route
	weakAfter    = 20 * time.Second // without a good position
	rerouteEvery = 10 * time.Second
	forgetAfter  = 30 * time.Minute // standing still, or arrived: nobody follows the route
	resumeWithin = 6 * time.Hour

	favouritesKey = "maps.places"
	guideKey      = "maps.guide"
)

// Phone is the companion: where it is, and a steady stream of positions while a
// route is followed. phone.Phone implements it.
type Phone interface {
	core.Locator
	Track(on bool)
	OnLocation(fn func(proto.Location))
}

type Module struct {
	store    *store.Store
	bus      core.Bus
	settings core.Settings
	phone    Phone
	log      *slog.Logger
	finder   *service
	router   *service

	lost chan struct{} // the guide needs a new route

	mu      sync.Mutex
	here    proto.Location
	noHere  time.Time          // when the phone last could not tell
	origin  point              // what the last search or route started from
	screens map[string]*screen // by path, as modes
	modes   map[string]mode    // chosen on a route screen
	blind   map[string]bool    // screens that wait for a position
	guide   *guide
	weak    bool // the guidance screen says that the position is not known
}

func New(st *store.Store, bus core.Bus, settings core.Settings, phone Phone, log *slog.Logger) *Module {
	client := &http.Client{Timeout: 15 * time.Second}
	m := &Module{
		store: st, bus: bus, settings: settings, phone: phone, log: log,
		finder: newService(client), router: newService(client),
		screens: map[string]*screen{}, modes: map[string]mode{}, blind: map[string]bool{}, lost: make(chan struct{}, 1),
	}
	phone.OnLocation(m.receive)
	return m
}

func (m *Module) text(ru, en string) string { return core.Text(m.settings.Get().Lang, ru, en) }

func (m *Module) problem(err error) *proto.Error {
	var known *proto.Error
	switch {
	case errors.As(err, &known):
		return known
	case errors.Is(err, errNoPosition):
		return proto.Fail(proto.Unavailable, m.text(
			"Не знаю, где вы. Включите геолокацию на телефоне", "I do not know where you are. Turn on location on the phone"))
	case errors.Is(err, errNoRoute):
		return proto.Fail(proto.NotFound, m.text("Туда не нашлось дороги", "There is no way to this place"))
	case errors.Is(err, errBusy):
		return proto.Fail(proto.Busy, m.text("Сервис карт просит подождать минуту", "The map service asks to wait a minute"))
	default:
		m.log.Info("the map service failed", "error", err)
		return proto.Fail(proto.Unavailable, m.text(
			"Сервис карт не отвечает. Попробуйте через минуту", "The map service does not answer. Try in a minute"))
	}
}

// position is where the owner is: from the glasses app while a map is open,
// otherwise from the companion.
func (m *Module) position(ctx context.Context) (point, error) {
	here, err := m.locate(ctx)
	if err != nil {
		return point{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if at := (point{here.Lat, here.Lon}); m.origin == (point{}) || distance(m.origin, at) > stayed {
		m.origin = at
	}
	return m.origin, nil
}

func (m *Module) locate(ctx context.Context) (proto.Location, error) {
	m.mu.Lock()
	here, asked := m.here, time.Since(m.noHere) < 2*locateTime
	m.mu.Unlock()
	if time.Since(here.At) <= hereAge {
		return here, nil
	}
	if asked {
		return here, errNoPosition // one screen asks several times
	}
	ctx, cancel := context.WithTimeout(ctx, locateTime)
	defer cancel()
	here, ok := m.phone.Location(ctx, hereAge)
	if !ok {
		m.mu.Lock()
		m.noHere = time.Now()
		m.mu.Unlock()
		return here, errNoPosition
	}
	return here, nil
}

// receive takes a position from the phone. It does not block.
func (m *Module) receive(loc proto.Location) {
	m.mu.Lock()
	rougher := loc.Accuracy > goodAccuracy && m.here.Accuracy <= goodAccuracy && loc.At.Sub(m.here.At) < weakAfter
	if !loc.At.After(m.here.At) || rougher {
		m.mu.Unlock()
		return
	}
	m.here = loc
	g := m.guide
	var what news
	if g != nil {
		what = g.fix(loc)
	}
	if what != ignored {
		m.weak = false
	}
	var again []string
	for path := range m.blind {
		again = append(again, path)
	}
	clear(m.blind)
	m.mu.Unlock()

	for _, path := range again {
		m.bus.Changed("view:" + path)
	}
	if what != ignored {
		m.bus.Changed("view:maps/go")
	}
	switch what {
	case lost:
		select {
		case m.lost <- struct{}{}:
		default:
		}
	case arrived:
		m.ended()
	}
}

func (m *Module) Signal(_ context.Context, signal proto.ViewSignal) error {
	loc := signal.Location
	if math.Abs(loc.Lat) > 90 || math.Abs(loc.Lon) > 180 || loc.Accuracy < 0 {
		return proto.Fail(proto.BadRequest, m.text("Такого места нет", "There is no such place"))
	}
	if now := time.Now(); loc.At.IsZero() || loc.At.After(now) {
		loc.At = now
	}
	at := point{loc.Lat, loc.Lon}
	m.mu.Lock()
	away := m.origin != (point{}) && distance(m.origin, at) > stayed
	if away {
		m.origin = at
	}
	m.mu.Unlock()
	m.receive(loc)
	if away && signal.Path != "maps/go" {
		m.bus.Changed("view:" + signal.Path)
	}
	return nil
}

// Run builds new routes when the owner leaves the old one, and ends a guidance
// that nobody follows any more.
func (m *Module) Run(ctx context.Context) error {
	m.resume(ctx)
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-m.lost:
			m.reroute(ctx)
			select {
			case <-time.After(rerouteEvery):
			case <-ctx.Done():
				return nil
			}
		case <-tick.C:
			m.watch()
		}
	}
}

func (m *Module) reroute(ctx context.Context) {
	m.mu.Lock()
	g := m.guide
	if g == nil || !g.lostNow() {
		m.mu.Unlock()
		return
	}
	by, from, to := g.mode, g.at, g.to.At
	m.mu.Unlock()
	next, err := m.route(ctx, by, from, to)
	if err != nil {
		if ctx.Err() == nil {
			m.log.Info("no new route", "error", err)
		}
		return // the next position away from the route asks again
	}
	m.mu.Lock()
	if m.guide == g && !g.done {
		g.follow(next)
	}
	m.mu.Unlock()
	m.bus.Changed("view:maps/go")
}

func (m *Module) watch() {
	m.mu.Lock()
	g := m.guide
	if g == nil {
		m.mu.Unlock()
		return
	}
	now := time.Now()
	last := g.movedAt
	if last.Before(g.started) {
		last = g.started
	}
	idle := now.Sub(last) > forgetAfter
	weak := !g.done && now.Sub(g.fixAt) > weakAfter
	turned := weak != m.weak
	m.weak = weak
	m.mu.Unlock()
	if idle {
		m.stop()
	} else if turned {
		m.bus.Changed("view:maps/go")
	}
}

// saved is the guidance as it survives a restart: the route itself is built
// again from the next position.
type saved struct {
	To      place     `json:"to"`
	Mode    mode      `json:"mode"`
	Started time.Time `json:"started"`
}

func (m *Module) resume(ctx context.Context) {
	var was *saved
	if _, err := m.store.Get(ctx, guideKey, &was); err != nil {
		m.log.Warn("read the saved route", "error", err)
	}
	if was == nil || time.Since(was.Started) > resumeWithin {
		return
	}
	m.mu.Lock()
	taken := m.guide != nil
	if !taken {
		m.guide = &guide{to: was.To, mode: was.Mode, started: time.Now(), leave: leaveAt}
	}
	m.mu.Unlock()
	if !taken {
		m.phone.Track(true)
		m.bus.Changed("modules")
	}
}

func (m *Module) start(ctx context.Context, to place, by mode, r *route) {
	now := time.Now()
	g := &guide{to: to, mode: by, started: now}
	m.mu.Lock()
	g.at = m.origin
	g.follow(r)
	m.guide, m.weak = g, false
	m.mu.Unlock()
	m.save(ctx, &saved{To: to, Mode: by, Started: now})
	m.phone.Track(true)
	m.changed()
}

func (m *Module) save(ctx context.Context, what *saved) {
	if err := m.store.Put(ctx, guideKey, what); err != nil {
		m.log.Warn("save the route", "error", err)
	}
}

func (m *Module) changed() {
	for _, topic := range []string{"modules", "view:maps", "view:maps/go"} {
		m.bus.Changed(topic)
	}
}

// ended lets the phone rest. The guide stays for its last screen.
func (m *Module) ended() {
	m.phone.Track(false)
	m.save(context.Background(), nil)
	m.changed()
}

func (m *Module) stop() {
	m.mu.Lock()
	m.guide = nil
	m.mu.Unlock()
	m.ended()
}

// find turns the end of a path or a phrase into places, the best one first.
func (m *Module) find(ctx context.Context, wanted string) ([]place, error) {
	if exact, ok := parseExact(wanted); ok {
		return []place{exact}, nil
	}
	w := understand(wanted)
	if name := favourite(w.query); name != "" {
		home, ok, err := m.favourite(ctx, name)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, proto.Fail(proto.NotFound, m.text(
				"Когда будете там, скажите «запомни это место как "+map[string]string{"home": "дом", "work": "работу"}[name]+"»",
				"When you are there, say “remember this place as "+name+"”"))
		}
		return []place{home}, nil
	}
	var near *point
	at, err := m.position(ctx)
	if err == nil {
		near = &at
	}
	found, err := m.search(ctx, w, near)
	// An address in a calendar often ends with an office or an entrance.
	for len(found) == 0 && err == nil {
		i := strings.LastIndex(w.query, ",")
		if i < 0 {
			break
		}
		w = wish{query: strings.TrimSpace(w.query[:i])}
		found, err = m.search(ctx, w, near)
	}
	if err != nil {
		return nil, m.problem(err)
	}
	if len(found) == 0 {
		return nil, proto.Fail(proto.NotFound, m.text("Не нашёл на карте. Назовите место иначе", "Not found on the map. Name the place differently"))
	}
	return found, nil
}

func (m *Module) favourite(ctx context.Context, name string) (place, bool, error) {
	places := map[string]place{}
	if _, err := m.store.Get(ctx, favouritesKey, &places); err != nil {
		return place{}, false, fmt.Errorf("read the favourite places: %w", err)
	}
	p, ok := places[name]
	p.Name = m.favouriteName(name)
	return p, ok, nil
}

func (m *Module) favouriteName(name string) string {
	if name == "home" {
		return m.text("Дом", "Home")
	}
	return m.text("Работа", "Work")
}

// remember stores the current position as home or work.
func (m *Module) remember(ctx context.Context, name string) (*proto.Receipt, error) {
	if name == "" {
		return nil, proto.Fail(proto.BadRequest, m.text("Скажите «запомни это место как дом» или «как работу»", "Say “remember this place as home” or “as work”"))
	}
	here, err := m.locate(ctx)
	if err != nil {
		return nil, m.problem(err)
	}
	if here.Accuracy > 2*goodAccuracy {
		return nil, proto.Fail(proto.Unavailable, m.text(
			"Место пока известно неточно. Повторите через минуту", "The position is still rough. Repeat in a minute"))
	}
	places := map[string]place{}
	if _, err := m.store.Get(ctx, favouritesKey, &places); err != nil {
		return nil, fmt.Errorf("read the favourite places: %w", err)
	}
	places[name] = place{At: point{here.Lat, here.Lon}}
	if err := m.store.Put(ctx, favouritesKey, places); err != nil {
		return nil, fmt.Errorf("save a favourite place: %w", err)
	}
	m.bus.Changed("view:maps")
	return &proto.Receipt{Title: m.text("Запомнил место", "Place remembered"), Detail: m.favouriteName(name)}, nil
}

func (m *Module) Info(context.Context) proto.ModuleInfo {
	info := proto.ModuleInfo{ID: "maps", Title: m.text("Карты", "Maps"), Screen: proto.ScreenView}
	if g := m.current(); g != nil && !g.done {
		info.Glance = "→ " + phrase.Cut(g.to.Name, 22)
	}
	return info
}

// current is a copy of the guide, so a screen is drawn without holding up new
// positions.
func (m *Module) current() *guide {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.guide == nil {
		return nil
	}
	g := *m.guide
	return &g
}

func (m *Module) View(ctx context.Context, path string) (proto.View, error) {
	view := proto.View{Path: path, Title: m.text("Карты", "Maps"), Needs: []string{"location"},
		Talk: m.text("скажите «аптека рядом» или «до вокзала»", "say “pharmacy nearby” or “to the station”")}
	if path == "maps" {
		return m.mainView(ctx, view)
	}
	if path == "maps/go" {
		return m.goView(view), nil
	}
	if wanted, ok := strings.CutPrefix(path, "maps/find/"); ok && wanted != "" {
		view.Title, view.Empty = phrase.Capital(understand(wanted).query), m.text("Ищу…", "Searching…")
		return m.prepare(ctx, view, func(ctx context.Context) proto.View { return m.findView(ctx, view, wanted) }), nil
	}
	if wanted, by, ok := m.wayTo(path); ok {
		view.Empty = m.text("Строю маршрут…", "Building a route…")
		return m.prepare(ctx, view, func(ctx context.Context) proto.View { return m.toView(ctx, view, wanted, by) }), nil
	}
	return proto.View{}, proto.Fail(proto.NotFound, m.text("Такого экрана нет", "There is no such screen"))
}

// ways are the screens of a route. The path gives the mode a route starts with;
// other parts of the program use "maps/to/<place>".
var ways = map[string]mode{"maps/to/": foot, "maps/bike/": bike, "maps/car/": car}

func pathTo(by mode, wanted string) string {
	if by == bike || by == car {
		return "maps/" + string(by) + "/" + wanted
	}
	return "maps/to/" + wanted
}

// wayTo reads the path of a route screen. by is what the owner chose there.
func (m *Module) wayTo(path string) (wanted string, by mode, ok bool) {
	for prefix, by := range ways {
		if wanted, ok := strings.CutPrefix(path, prefix); ok && wanted != "" {
			m.mu.Lock()
			defer m.mu.Unlock()
			return wanted, cmp.Or(m.modes[path], by), true
		}
	}
	return "", "", false
}

func (m *Module) choose(path string, by mode) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.modes) > 100 {
		clear(m.modes)
	}
	m.modes[path] = by
	delete(m.screens, path)
}

func (m *Module) mainView(ctx context.Context, view proto.View) (proto.View, error) {
	lang := m.settings.Get().Lang
	view.Empty = m.text("Куда идём? Дом и работу запомню: скажите там «запомни это место как дом»",
		"Where to? I keep home and work: say “remember this place as home” there")
	if g := m.current(); g != nil && !g.done {
		view.Rows = append(view.Rows, proto.Row{ID: "go", Lead: "→", Title: g.to.Name, Meta: m.text("в пути", "on the way"), Open: "maps/go"})
	}
	m.mu.Lock()
	here := m.here
	known := time.Since(here.At) < hereAge
	if !known {
		m.blind[view.Path] = true
	}
	m.mu.Unlock()
	for _, name := range []string{"home", "work"} {
		p, ok, err := m.favourite(ctx, name)
		if err != nil {
			return proto.View{}, err
		}
		if ok {
			row := proto.Row{ID: name, Title: p.Name, Open: pathTo(foot, name)}
			if known {
				row.Meta = far(lang, distance(point{here.Lat, here.Lon}, p.At))
			}
			view.Rows = append(view.Rows, row)
		}
	}
	return view, nil
}

// blindView shows why a screen is empty. It is loaded again with the first
// position, if that is what was missing.
func (m *Module) blindView(view proto.View, err error) proto.View {
	m.waits(view.Path)
	view.Empty = m.problem(err).Message
	return view
}

func (m *Module) waits(path string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if time.Since(m.here.At) > hereAge {
		m.blind[path] = true
	}
}

func (m *Module) findView(ctx context.Context, view proto.View, wanted string) proto.View {
	found, err := m.find(ctx, wanted)
	if err != nil {
		return m.blindView(view, err)
	}
	view.Empty = ""
	at, err := m.position(ctx)
	if err != nil {
		m.waits(view.Path)
	}
	for _, p := range found {
		row := proto.Row{ID: p.exact(), Title: p.title(), Open: pathTo(understand(wanted).by, p.exact())}
		if err == nil {
			row.Meta = far(m.settings.Get().Lang, distance(at, p.At))
		}
		view.Rows = append(view.Rows, row)
	}
	return view
}

// trip is the place a route screen is about, and the way there.
type trip struct {
	to     place
	others bool
	by     mode
	route  *route
}

func (m *Module) trip(ctx context.Context, wanted string, by mode) (trip, error) {
	found, err := m.find(ctx, wanted)
	if err != nil {
		return trip{}, err
	}
	t := trip{to: found[0], others: len(found) > 1, by: by}
	at, err := m.position(ctx)
	if err == nil {
		t.route, err = m.route(ctx, t.by, at, t.to.At)
	}
	if err != nil {
		return t, m.problem(err)
	}
	return t, nil
}

func (m *Module) toView(ctx context.Context, view proto.View, wanted string, by mode) proto.View {
	lang := m.settings.Get().Lang
	t, err := m.trip(ctx, wanted, by)
	if t.to.Name != "" {
		view.Title, view.Status = t.to.Name, t.by.word(lang)
		for _, by := range []mode{foot, bike, car} {
			if by != t.by {
				view.Actions = append(view.Actions, proto.Action{ID: string(by), Label: phrase.Capital(by.word(lang))})
			}
		}
	}
	if err != nil {
		return m.blindView(view, err)
	}
	// The marker stands on the first of them, and a tap starts the guidance.
	first := []proto.Action{{ID: "start", Label: m.text("Начать", "Start")}}
	if t.others {
		first = append(first, proto.Action{ID: "others", Label: m.text("Другие места", "Other places")})
	}
	view.Actions = append(first, view.Actions...)
	view.Empty, view.Body = "", m.describe(t)
	return view
}

func (m *Module) describe(t trip) string {
	lang := m.settings.Get().Lang
	var b strings.Builder
	arrive := time.Now().Add(t.route.lasts).In(m.settings.Zone()).Format("15:04")
	fmt.Fprintf(&b, "%s · %s · %s %s\n", far(lang, t.route.line.length()), lasting(lang, t.route.lasts), m.text("будете в", "there at"), arrive)
	if t.to.Detail != "" {
		b.WriteString(t.to.Detail + "\n")
	}
	turns := t.route.turns
	for i, turn := range turns[1:min(len(turns), 40)] {
		b.WriteString("\n" + far(lang, turn.at-turns[i].at) + " → " + strings.ToLower(turn.words(lang)))
		if turn.street != "" && turn.kind != "arrive" {
			b.WriteString(", " + turn.street)
		}
	}
	b.WriteString("\n\n© OpenStreetMap")
	return b.String()
}

func (m *Module) goView(view proto.View) proto.View {
	lang := m.settings.Get().Lang
	g := m.current()
	if g == nil {
		view.Empty = m.text("Маршрут закончен. Скажите, куда теперь", "The route has ended. Say where to go now")
		return view
	}
	view.Title = g.to.Name
	if g.done {
		view.Title, view.Body, view.Needs = m.text("Вы на месте", "You have arrived"), g.to.title(), nil
		view.Actions = []proto.Action{{ID: "stop", Label: m.text("Готово", "Done")}}
		return view
	}
	view.Talk = m.text("скажите «стоп» или новое место", "say “stop” or a new place")
	view.Actions = []proto.Action{{ID: "stop", Label: m.text("Закончить маршрут", "End the route"), Confirm: true}}
	weak := time.Since(g.fixAt) > weakAfter && time.Since(g.started) > weakAfter
	if g.route == nil {
		view.Body = m.text("Строю маршрут от вашего места…", "Building a route from where you are…")
		if weak {
			view.Body = m.text("Жду точного места от телефона", "Waiting for a good position from the phone")
		}
		return view
	}
	metres, wait := g.left()
	view.Status = m.text("в ", "at ") + time.Now().Add(wait).In(m.settings.Zone()).Format("15:04")
	switch {
	case weak:
		view.Status = m.text("нет точного места", "position is not known")
	case g.lostNow():
		view.Status = m.text("меняю маршрут", "changing the route")
	}
	var body []string
	turns := g.next()
	if len(turns) > 0 {
		view.Title = turns[0].words(lang) + m.text(" через ", " in ") + far(lang, turns[0].metres)
		if turns[0].metres < 15 {
			view.Title = turns[0].words(lang) + m.text(" сейчас", " now")
		}
		if turns[0].kind == "arrive" {
			body = append(body, g.to.title())
		} else if turns[0].street != "" {
			body = append(body, turns[0].street)
		}
	}
	body = append(body, m.text("осталось ", "left: ")+far(lang, metres)+" · "+lasting(lang, wait))
	if len(turns) > 1 && turns[1].at-turns[0].at < 100 {
		body = append(body, m.text("затем ", "then ")+strings.ToLower(turns[1].words(lang)))
	}
	view.Body = strings.Join(body, "\n")
	view.Image = &proto.Image{Width: pictureWidth, Height: pictureHeight, PNG: g.picture()}
	return view
}

func (m *Module) Act(ctx context.Context, act proto.ViewAct) (proto.Outcome, error) {
	if act.Path == "maps/go" && act.Action == "stop" {
		m.stop()
		return proto.Outcome{Open: "maps"}, nil
	}
	wanted, by, ok := m.wayTo(act.Path)
	next := mode(act.Action)
	switch {
	case ok && act.Action == "start":
		if _, err := m.begin(ctx, wanted, by); err != nil {
			return proto.Outcome{}, err
		}
		return proto.Outcome{Open: "maps/go"}, nil
	case ok && act.Action == "others":
		return proto.Outcome{Open: "maps/find/" + wanted}, nil
	case ok && (next == foot || next == bike || next == car):
		m.choose(act.Path, next)
		m.bus.Changed("view:" + act.Path)
		return proto.Outcome{}, nil
	}
	return proto.Outcome{}, proto.Fail(proto.BadRequest, m.text("Здесь так нельзя", "This does not work here"))
}

func (m *Module) begin(ctx context.Context, wanted string, by mode) (trip, error) {
	t, err := m.trip(ctx, wanted, by)
	if err != nil {
		return trip{}, err
	}
	m.start(ctx, t.to, t.by, t.route)
	return t, nil
}

func (m *Module) Talk(ctx context.Context, where proto.VoiceContext, spoken string) (proto.VoiceResult, error) {
	if name, ok := toRemember(spoken); ok {
		receipt, err := m.remember(ctx, name)
		return proto.VoiceResult{Text: spoken, Receipt: receipt}, err
	}
	open := func(path string) (proto.VoiceResult, error) {
		return proto.VoiceResult{Text: spoken, Open: &proto.Link{Screen: proto.ScreenView, ID: path}}, nil
	}
	if where.Path == "maps/go" && says(spoken, "стоп", "хватит", "закончи", "закончить", "закончи маршрут", "отмена", "stop", "finish", "cancel") {
		m.stop()
		return open("maps")
	}
	wanted, by, onWay := m.wayTo(where.Path)
	if onWay && says(spoken, "начать", "начни", "начинай", "поехали", "пошли", "веди", "start", "go", "let's go") {
		if _, err := m.begin(ctx, wanted, by); err != nil {
			return proto.VoiceResult{}, err
		}
		return open("maps/go")
	}
	w := understand(spoken)
	switch {
	case w.query == "" && w.by != "" && onWay:
		m.choose(where.Path, w.by)
		m.bus.Changed("view:" + where.Path)
		return proto.VoiceResult{Text: spoken, Receipt: &proto.Receipt{Title: phrase.Capital(w.by.word(m.settings.Get().Lang))}}, nil
	case w.query == "":
		return proto.VoiceResult{}, proto.Fail(proto.BadRequest, m.text("Назовите место, например «аптека рядом»", "Name a place, for example “pharmacy nearby”"))
	case favourite(w.query) != "":
		return open(pathTo(w.by, favourite(w.query)))
	}
	return open("maps/find/" + strings.Trim(spoken, " .!?"))
}

func (m *Module) Tools() []core.Tool {
	return []core.Tool{{
		Name:        "places_search",
		Description: "Finds places by name, address or kind (аптека, кафе, банкомат…), the nearest to the owner first.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"name, address or kind of place in the nominative case"}},"required":["query"],"additionalProperties":false}`),
		Call:        m.searchTool,
	}, {
		Name:        "route_start",
		Description: "Builds a route from the owner's position and opens the guidance on the glasses.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"to":{"type":"string","description":"\"to\" from places_search, an address, or \"home\" or \"work\""},"mode":{"type":"string","enum":["foot","bike","car"],"description":"foot unless the owner says otherwise"}},"required":["to"],"additionalProperties":false}`),
		Call:        m.routeTool,
	}}
}

func (m *Module) searchTool(ctx context.Context, args json.RawMessage) (core.ToolResult, error) {
	var in struct{ Query string }
	if err := json.Unmarshal(args, &in); err != nil {
		return core.ToolResult{}, fmt.Errorf("arguments: %w", err)
	}
	if strings.TrimSpace(in.Query) == "" {
		return core.ToolResult{}, errors.New("query is empty")
	}
	found, err := m.find(ctx, in.Query)
	if err != nil {
		return core.ToolResult{}, err
	}
	type result struct {
		Name     string  `json:"name"`
		Address  string  `json:"address,omitempty"`
		Distance float64 `json:"distanceMetres,omitempty"`
		To       string  `json:"to"`
	}
	at, err := m.position(ctx)
	results := []result{}
	for _, p := range found {
		r := result{Name: p.Name, Address: p.Detail, To: p.exact()}
		if err == nil {
			r.Distance = math.Round(distance(at, p.At))
		}
		results = append(results, r)
	}
	body, err := json.Marshal(map[string]any{"places": results})
	return core.ToolResult{Text: string(body)}, err
}

func (m *Module) routeTool(ctx context.Context, args json.RawMessage) (core.ToolResult, error) {
	in := struct {
		To   string
		Mode mode
	}{Mode: foot}
	if err := json.Unmarshal(args, &in); err != nil {
		return core.ToolResult{}, fmt.Errorf("arguments: %w", err)
	}
	if strings.TrimSpace(in.To) == "" || !slices.Contains([]mode{foot, bike, car}, in.Mode) {
		return core.ToolResult{}, errors.New("to is empty or the mode is not known")
	}
	// While a map is open the glasses app tells the position, also without the companion.
	if _, err := m.position(ctx); errors.Is(err, errNoPosition) {
		return core.ToolResult{
			Text: "The position of the owner is not known yet. The way is opened on the glasses, where it shows as soon as the phone tells the position. A tap there starts the guidance.",
			Open: &proto.Link{Screen: proto.ScreenView, ID: pathTo(in.Mode, in.To)},
		}, nil
	}
	t, err := m.begin(ctx, in.To, in.Mode)
	if err != nil {
		return core.ToolResult{}, err
	}
	return core.ToolResult{
		Text: fmt.Sprintf("Guidance to %s has started: %.0f metres, %.0f minutes.", t.to.title(), t.route.line.length(), t.route.lasts.Minutes()),
		Open: &proto.Link{Screen: proto.ScreenView, ID: "maps/go"},
	}, nil
}
