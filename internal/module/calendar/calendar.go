// Package calendar shows the owner's days and prepares changes to them. The
// events come from Google through a connector, or from the phone when Google
// is not available.
package calendar

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/module/when"
	"github.com/veqri/veqri/internal/phrase"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	google = "google"
	phone  = "phone"
	none   = "none"

	shownDays = 21 // today and 20 more
	// travel is time for the way to a place. Asking a map service for it would
	// tell a stranger where the owner is going.
	travel     = 20 * time.Minute
	soonBefore = 10 * time.Minute
)

// Connector calls a tool of an MCP server that the owner has connected.
type Connector interface {
	CallTool(ctx context.Context, server, tool string, args any) (json.RawMessage, error)
}

type Options struct {
	Store     *store.Store
	Bus       core.Bus
	Settings  core.Settings
	Plans     core.Plans
	Alerts    core.Alerts
	Connector Connector   // nil when there is none
	Shared    func() bool // whether the phone may read its calendar; nil when nobody knows
	Log       *slog.Logger
}

type Module struct {
	Options
	wake chan struct{}

	mu        sync.Mutex
	wanted    bool // somebody asked for a sync
	tried     bool // a sync has ended since the start
	failures  int  // syncs that failed since the last good one
	changes   int  // counts the owner's changes, to notice one during a sync
	calendars []googleCalendar
	far       map[string]record // found by searches, may lie outside the stored days
}

var _ core.Calendar = (*Module)(nil)

func New(o Options) *Module {
	m := &Module{Options: o, wake: make(chan struct{}, 1), far: map[string]record{}}
	o.Bus.Topic("agenda", func(ctx context.Context, _ string) (any, error) { return m.Agenda(ctx) })
	o.Bus.Handle("agenda.refresh", func(context.Context, core.Client, json.RawMessage) (any, error) {
		m.syncSoon()
		return nil, nil
	})
	o.Bus.HandleOnce("agenda.act", m.act)
	o.Bus.Handle("phone.calendar", m.fromPhone)
	o.Bus.OnPresence(func(from core.Client, online bool) {
		if online && from.Role == proto.RoleGlasses {
			m.mu.Lock()
			m.wanted = m.wanted || m.failures > 0
			m.mu.Unlock()
			m.nudge() // a sync is due sooner now
		}
	})
	o.Settings.OnChange(func(proto.Settings) { o.Bus.Changed("agenda") })
	return m
}

func (m *Module) syncSoon() {
	m.mu.Lock()
	m.wanted = true
	m.mu.Unlock()
	m.nudge()
}

func (m *Module) nudge() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Module) lang() proto.Lang { return m.Settings.Get().Lang }

func (m *Module) text(ru, en string) string { return core.Text(m.lang(), ru, en) }

func (m *Module) now() time.Time { return time.Now().In(m.Settings.Zone()) }

func (m *Module) changed() {
	m.Bus.Changed("agenda")
	m.Bus.Changed("modules")
	m.Bus.Changed("now")
}

// Agenda is what the calendar screen shows, without the marks of a day.
func (m *Module) Agenda(ctx context.Context) (proto.Agenda, error) {
	source, synced, err := m.source(ctx)
	if err != nil {
		return proto.Agenda{}, err
	}
	agenda := proto.Agenda{Events: []proto.Event{}, Source: source, Problem: m.problem(source, synced)}
	if source == none {
		return agenda, nil
	}
	agenda.SyncedAt = &synced
	now := m.now()
	today := when.Midnight(now)
	records, err := m.between(ctx, source, today, today.AddDate(0, 0, shownDays))
	if err != nil {
		return proto.Agenda{}, err
	}
	for _, r := range records {
		agenda.Events = append(agenda.Events, m.event(r, now))
	}
	return agenda, nil
}

// source picks where the events come from. Google wins as long as it works; the
// phone steps in when Google has failed for an hour and the phone knows more.
func (m *Module) source(ctx context.Context) (string, time.Time, error) {
	fromGoogle, hasGoogle, err := m.syncedAt(ctx, google)
	if err != nil {
		return none, time.Time{}, err
	}
	fromPhone, hasPhone, err := m.syncedAt(ctx, phone)
	if err != nil {
		return none, time.Time{}, err
	}
	m.mu.Lock()
	broken := m.failures > 0 && time.Since(fromGoogle) > time.Hour
	m.mu.Unlock()
	switch {
	case hasGoogle && !(broken && hasPhone && fromPhone.After(fromGoogle)):
		return google, fromGoogle, nil
	case hasPhone:
		return phone, fromPhone, nil
	}
	return none, time.Time{}, nil
}

func (m *Module) problem(source string, synced time.Time) string {
	m.mu.Lock()
	tried, failed := m.tried, m.failures > 0
	m.mu.Unlock()
	switch {
	case source == none && tried:
		return m.text("Календарь не подключён. Подключите Google Календарь в ChatGPT или откройте VEQRI на телефоне.",
			"No calendar is connected. Connect Google Calendar in ChatGPT or open VEQRI on the phone.")
	case source == google && failed:
		return m.text("Google Календарь не отвечает. Показываю сохранённое и скоро попробую ещё раз.",
			"Google Calendar does not answer. This is the saved copy; I will try again soon.")
	case source == phone && time.Since(synced) > 12*time.Hour && !m.Bus.Online(proto.RolePhone):
		return m.text("Телефон давно не присылал календарь. Откройте на нём VEQRI.",
			"The phone has not sent its calendar for a while. Open VEQRI on it.")
	}
	return ""
}

// Events returns the owner's events between two moments, first by start.
func (m *Module) Events(ctx context.Context, from, to time.Time) ([]proto.Event, error) {
	records, err := m.look(ctx, from, to, "")
	if err != nil {
		return nil, err
	}
	now := m.now()
	events := make([]proto.Event, len(records))
	for i, r := range records {
		events[i] = m.event(r, now)
	}
	return events, nil
}

// look reads the stored days, and asks Google for others or for a query. No
// calendar is an error, or somebody takes it for a free day.
func (m *Module) look(ctx context.Context, from, to time.Time, query string) ([]record, error) {
	source, _, err := m.source(ctx)
	if err != nil {
		return nil, err
	}
	if source == none {
		return nil, m.noCalendar()
	}
	today := when.Midnight(m.now())
	if source == google && (query != "" || from.Before(today) || to.After(today.AddDate(0, 0, shownDays))) {
		found, err := m.fetch(ctx, from, to, query, nil)
		if err != nil {
			m.Log.Warn("calendar search failed", "error", err)
			return nil, proto.Fail(proto.Unavailable, m.text("Google Календарь не отвечает. Попробуйте позже.",
				"Google Calendar does not answer. Try again later."))
		}
		m.mu.Lock()
		if len(m.far) > 1000 {
			clear(m.far)
		}
		for _, r := range found {
			m.far[r.ID] = r
		}
		m.mu.Unlock()
		return found, nil
	}
	records, err := m.between(ctx, source, from, to)
	if err != nil || query == "" {
		return records, err
	}
	return slices.DeleteFunc(records, func(r record) bool { return !r.mentions(query) }), nil
}

// between returns stored events that touch the time from from to to.
func (m *Module) between(ctx context.Context, source string, from, to time.Time) ([]record, error) {
	records, err := m.load(ctx, source)
	if err != nil {
		return nil, err
	}
	zone := m.Settings.Zone()
	records = slices.DeleteFunc(records, func(r record) bool {
		start, end := r.times(zone)
		return !start.Before(to) || end.Before(from) || end.Equal(from) && start.Before(from)
	})
	slices.SortStableFunc(records, func(a, b record) int {
		first, _ := a.times(zone)
		second, _ := b.times(zone)
		return cmp.Or(first.Compare(second), cmp.Compare(b.Day, a.Day))
	})
	return records, nil
}

// find returns an event that the owner or the assistant points at.
func (m *Module) find(ctx context.Context, id string) (r record, source string, err error) {
	source, _, err = m.source(ctx)
	if err != nil {
		return r, source, err
	}
	records, err := m.load(ctx, source)
	if err != nil {
		return r, source, err
	}
	for _, r := range records {
		if r.ID == id {
			return r, source, nil
		}
	}
	m.mu.Lock()
	r, ok := m.far[id]
	m.mu.Unlock()
	if ok && source == google {
		return r, source, nil
	}
	return record{}, source, proto.Fail(proto.NotFound, m.text("Этого события больше нет в календаре.",
		"This event is no longer in the calendar."))
}

// event writes a record the way clients read it.
func (m *Module) event(r record, now time.Time) proto.Event {
	start, end := r.times(now.Location())
	e := proto.Event{
		ID: r.ID, Title: m.title(r), Start: start, End: end, AllDay: r.Day != "",
		Place: r.Place, Join: r.Join, Notes: r.Notes, Calendar: r.Calendar, CanEdit: r.CanEdit,
	}
	for _, g := range r.Guests {
		if !g.Declined {
			e.People = append(e.People, g.name())
		}
	}
	if leave, ok := m.leaveAt(r); ok && start.After(now) {
		e.LeaveAt = &leave
	}
	return e
}

func (m *Module) title(r record) string {
	if r.Title == "" {
		return m.text("Без названия", "No title")
	}
	return r.Title
}

// next is the event that matters now: the current one, unless another one is
// about to start, or the next one within a day.
func next(records []record, now time.Time) (record, bool) {
	var current, coming *record
	for i, r := range records {
		if !r.Own || !r.short() {
			continue
		}
		switch {
		case !r.Start.After(now):
			if r.End.After(now) {
				current = &records[i]
			}
		case coming == nil && r.Start.Sub(now) < 24*time.Hour:
			coming = &records[i]
		}
	}
	if coming != nil && (current == nil || coming.Start.Sub(now) <= 15*time.Minute) {
		return *coming, true
	}
	if current != nil {
		return *current, true
	}
	return record{}, false
}

// around loads the events that go on now or start soon.
func (m *Module) around(ctx context.Context, now time.Time) []record {
	source, _, err := m.source(ctx)
	if err != nil || source == none {
		return nil
	}
	records, err := m.between(ctx, source, now, now.AddDate(0, 0, 2))
	if err != nil {
		return nil
	}
	return records
}

func (m *Module) Info(ctx context.Context) proto.ModuleInfo {
	now := m.now()
	return proto.ModuleInfo{ID: "calendar", Title: m.text("Календарь", "Calendar"), Screen: proto.ScreenCalendar,
		Glance: m.glance(m.around(ctx, now), now)}
}

func (m *Module) glance(records []record, now time.Time) string {
	r, ok := next(records, now)
	if !ok {
		return ""
	}
	start := r.Start.In(now.Location())
	if !start.After(now) {
		return m.text("до ", "until ") + r.End.In(now.Location()).Format("15:04") + " " + phrase.Short(m.title(r), 20)
	}
	return start.Format("15:04") + " " + phrase.Short(m.title(r), 20)
}

// Home adds the next event, and says when it is time to go.
func (m *Module) Home(ctx context.Context, home *proto.Now) {
	now := m.now()
	records := m.around(ctx, now)
	if r, ok := next(records, now); ok {
		event := m.event(r, now)
		home.Next = &event
	}
	for _, r := range records {
		leave, ok := m.leaveAt(r)
		if !ok || !r.Own || now.Before(leave) || !r.Start.After(now) {
			continue
		}
		home.Attention = append(home.Attention, proto.Attention{
			ID: "leave:" + r.ID,
			Text: m.text("Пора выходить: ", "Time to leave: ") + phrase.Short(m.title(r), 40) +
				m.text(" в ", " at ") + r.Start.In(now.Location()).Format("15:04"),
			Open: proto.Link{Screen: proto.ScreenCalendar, ID: r.ID},
		})
	}
}

func (m *Module) act(ctx context.Context, _ core.Client, body json.RawMessage) (any, error) {
	var act proto.AgendaAct
	if json.Unmarshal(body, &act) != nil {
		return nil, proto.Fail(proto.BadRequest, m.text("Не понял, что сделать с событием.", "It is not clear what to do with the event."))
	}
	r, source, err := m.find(ctx, act.EventID)
	if err != nil {
		return nil, err
	}
	var draft core.Draft
	switch act.Action {
	case "route":
		if r.Place == "" {
			return nil, proto.Fail(proto.BadRequest, m.text("У события не указано место.", "The event has no place."))
		}
		return proto.Outcome{Open: "maps/to/" + r.Place}, nil
	case "late":
		draft, err = m.planLate(ctx, r, source)
	case "delete":
		draft, err = m.planDelete(ctx, r, source)
	default:
		err = proto.Fail(proto.BadRequest, m.text("С событием так нельзя.", "An event cannot do that."))
	}
	if err != nil {
		return nil, err
	}
	plan := m.Plans.Add(draft)
	return proto.Outcome{Plan: &plan}, nil
}

// refusal returns the owner's words when err has some.
func refusal(err error) (string, bool) {
	known, ok := errors.AsType[*proto.Error](err)
	if !ok {
		return "", false
	}
	return known.Message, true
}
