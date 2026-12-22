package calendar

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/module/moduletest"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

var _ interface {
	core.Module
	core.HomePart
	core.Tooler
	core.Runner
	core.Calendar
} = (*Module)(nil)

type object = map[string]any

// fakeGoogle answers like the calendar connector.
type fakeGoogle struct {
	mu        sync.Mutex
	calendars []object
	events    map[string][]object // by calendar id
	guests    map[string][]object // by event id
	down      error               // no answer at all
	refuses   bool                // an answer that says no
	bare      bool                // answers without the MCP result around them
	during    func(tool string)   // runs while a call is under way
	calls     []call
}

type call struct {
	tool string
	args object
}

func (g *fakeGoogle) CallTool(ctx context.Context, server, tool string, args any) (json.RawMessage, error) {
	name, ok := strings.CutPrefix(tool, "google_calendar.")
	if server != "codex_apps" || !ok {
		return nil, errors.New("no tool " + server + "/" + tool)
	}
	if g.during != nil {
		g.during(name)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	// The arguments travel as JSON, so they are read back from it.
	var in object
	text, _ := json.Marshal(args)
	_ = json.Unmarshal(text, &in)
	g.calls = append(g.calls, call{name, in})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if g.down != nil {
		return nil, g.down
	}
	if g.refuses && name != "search_events" && name != "list_calendars" {
		return json.RawMessage(`{"isError":true,"content":[{"type":"text","text":"no"}]}`), nil
	}
	answer := object{}
	if g.bare && (name == "delete_event" || name == "update_event" || name == "respond_event") {
		return json.RawMessage(`"Done."`), nil
	}
	switch name {
	case "list_calendars":
		if g.calendars == nil {
			return nil, errors.New("no list")
		}
		answer["calendars"] = g.calendars
	case "search_events":
		id := in["calendar_id"].(string)
		events, ok := g.events[id]
		if !ok {
			return nil, errors.New("no calendar " + id)
		}
		// Two events a page.
		skip := 0
		if in["next_page_token"] == "more" {
			skip = 2
		}
		page := events[min(skip, len(events)):]
		if len(page) > 2 && skip == 0 {
			page, answer["next_page_token"] = page[:2], "more"
		}
		answer["events"] = page
	case "batch_read_event":
		var responses []object
		for _, id := range in["event_ids"].([]any) {
			responses = append(responses, object{"id": id, "attendees": g.guests[id.(string)]})
		}
		answer["responses"] = responses
	case "create_event":
		answer = object{"id": "created", "hangout_link": "https://meet.google.com/new"}
	}
	if g.bare {
		return json.Marshal(answer)
	}
	return json.Marshal(object{"content": []object{{"type": "text", "text": "ok"}}, "structuredContent": answer, "isError": false})
}

func (g *fakeGoogle) set(fn func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fn()
}

// took returns the calls of a tool since the last time.
func (g *fakeGoogle) took(tool string) (args []object) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = slices.DeleteFunc(g.calls, func(c call) bool {
		if c.tool == tool {
			args = append(args, c.args)
		}
		return c.tool == tool
	})
	return args
}

// mine is an event the owner organises.
func mine(id, title, start, end string, more object) object {
	e := object{"id": id, "summary": title, "start": start, "end": end, "status": "confirmed", "etag": "1",
		"event_type": "default", "organizer": object{"is_self": true}, "my_response_status": nil, "location": nil}
	for key, value := range more {
		e[key] = value
	}
	return e
}

type rig struct {
	*Module
	t        *testing.T
	db       *store.Store
	google   *fakeGoogle
	bus      *moduletest.Bus
	settings *moduletest.Settings
	plans    *moduletest.Plans
	alerts   *moduletest.Alerts
	shared   bool // the phone's calendar
}

// bubble runs fn on Tuesday 4 January 2000 at 12:00 in Moscow.
func bubble(t *testing.T, fn func(t *testing.T, r *rig)) {
	moscow, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		t.Skip("no time zone data")
	}
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(3*24*time.Hour + 9*time.Hour)
		r := &rig{
			t: t, db: moduletest.Store(t), google: &fakeGoogle{events: map[string][]object{"primary": {}}},
			settings: &moduletest.Settings{Lang: proto.Russian, Location: moscow},
			plans:    &moduletest.Plans{}, alerts: &moduletest.Alerts{},
		}
		r.restart()
		fn(t, r)
	})
}

func (r *rig) restart() {
	r.bus = &moduletest.Bus{}
	r.Module = New(Options{Store: r.db, Bus: r.bus, Settings: r.settings, Plans: r.plans, Alerts: r.alerts,
		Connector: r.google, Shared: func() bool { return r.shared }, Log: slog.New(slog.DiscardHandler)})
}

// start runs the module until the returned function is called.
func (r *rig) start() (stop func()) {
	ctx, cancel := context.WithCancel(r.t.Context())
	ended := make(chan error, 1)
	go func() { ended <- r.Run(ctx) }()
	synctest.Wait()
	return func() {
		cancel()
		if err := <-ended; err != nil {
			r.t.Error(err)
		}
	}
}

func (r *rig) read() proto.Agenda {
	r.t.Helper()
	var agenda proto.Agenda
	if err := r.bus.Load(r.t.Context(), "agenda", &agenda); err != nil {
		r.t.Fatal(err)
	}
	return agenda
}

func (r *rig) titles() (titles []string) {
	r.t.Helper()
	for _, e := range r.read().Events {
		titles = append(titles, e.Title)
	}
	return titles
}

func (r *rig) home() proto.Now {
	var now proto.Now
	r.Home(r.t.Context(), &now)
	return now
}

func (r *rig) act(id, action string) (proto.Outcome, error) {
	var outcome proto.Outcome
	err := r.bus.Do(r.t.Context(), proto.RoleGlasses, "agenda.act", proto.AgendaAct{EventID: id, Action: action}, &outcome)
	return outcome, err
}

func (r *rig) tool(name, args string) core.ToolResult {
	r.t.Helper()
	for _, tool := range r.Tools() {
		if tool.Name == name {
			result, err := tool.Call(r.t.Context(), json.RawMessage(args))
			if err != nil {
				r.t.Fatal(err)
			}
			return result
		}
	}
	r.t.Fatalf("no tool %s", name)
	return core.ToolResult{}
}

func code(err error) proto.Code {
	if known, ok := errors.AsType[*proto.Error](err); ok {
		return known.Code
	}
	return ""
}

func want(t *testing.T, what string, got, want any) {
	t.Helper()
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)
	if string(a) != string(b) {
		t.Errorf("%s:\n got %s\nwant %s", what, a, b)
	}
}
