package calendar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

const (
	callLimit  = 30 * time.Second
	guestLimit = 5 * time.Second // while the owner waits for a plan
	pages      = 10
	batch      = 10 // how many events batch_read_event reads
)

// errRefused means that Google answered and did not do it.
var errRefused = errors.New("the calendar refused")

type googleCalendar struct {
	ID       string `json:"id"`
	Summary  string `json:"summary"`
	Primary  bool   `json:"primary"`
	Selected bool   `json:"selected"`
	Hidden   bool   `json:"hidden"`
	Role     string `json:"access_role"`
}

func (c googleCalendar) writable() bool { return c.Primary || c.Role == "owner" || c.Role == "writer" }

type googleEvent struct {
	ID          string `json:"id"`
	UID         string `json:"i_cal_uid"`
	Etag        string `json:"etag"`
	Summary     string `json:"summary"`
	Status      string `json:"status"`
	Type        string `json:"event_type"`
	Response    string `json:"my_response_status"` // "" when nobody is invited
	Start       string `json:"start"`
	End         string `json:"end"`
	StartDate   string `json:"start_date"`
	EndDate     string `json:"end_date"`
	Location    string `json:"location"`
	Description string `json:"description"`
	Hangout     string `json:"hangout_link"`
	SeriesID    string `json:"recurring_event_id"`
	Locked      bool   `json:"locked"`
	GuestsEdit  bool   `json:"guests_can_modify"`
	Organizer   *struct {
		Self bool `json:"is_self"`
	} `json:"organizer"`
	Attendees []struct {
		Email    string `json:"email"`
		Name     string `json:"display_name"`
		Response string `json:"response_status"`
		Self     bool   `json:"is_self"`
		Resource bool   `json:"resource"`
	} `json:"attendees"`
}

// call runs a calendar tool. The answer may come bare or inside an MCP result.
func (m *Module) call(ctx context.Context, tool string, args map[string]any, answer any) error {
	if m.Connector == nil {
		return errors.New("no connector")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	raw, err := m.Connector.CallTool(ctx, "codex_apps", "google_calendar."+tool, args)
	if err != nil {
		return fmt.Errorf("%s: %w", tool, err)
	}
	var result struct {
		IsError    bool                    `json:"isError"`
		Structured json.RawMessage         `json:"structuredContent"`
		Content    []struct{ Text string } `json:"content"`
	}
	_ = json.Unmarshal(raw, &result) // a bare answer may be anything, even a plain "done"
	switch {
	case result.IsError:
		return fmt.Errorf("%s: %w", tool, errRefused)
	case answer == nil:
		return nil
	case len(result.Structured) > 0 && string(result.Structured) != "null":
		raw = result.Structured
	case len(result.Content) > 0:
		raw = json.RawMessage(result.Content[0].Text)
	}
	if err := json.Unmarshal(raw, answer); err != nil {
		return fmt.Errorf("%s: unreadable answer", tool)
	}
	return nil
}

// shown lists the calendars that the owner sees in Google, the main one first.
// When the list is not available the last one is good enough.
func (m *Module) shown(ctx context.Context) []googleCalendar {
	var list struct {
		Calendars []googleCalendar `json:"calendars"`
	}
	err := m.call(ctx, "list_calendars", map[string]any{"max_results": 250}, &list)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.Log.Info("no list of calendars", "error", err)
		if len(m.calendars) == 0 {
			return []googleCalendar{{ID: "primary", Primary: true}}
		}
		return m.calendars
	}
	shown := []googleCalendar{{ID: "primary", Primary: true}}
	for _, c := range list.Calendars {
		if c.Selected && !c.Primary && !c.Hidden && c.Role != "freeBusyReader" {
			shown = append(shown, c)
		}
	}
	m.calendars = shown
	return shown
}

// fetch reads the events between two moments from every shown calendar. known
// holds the stored events: it spares reading guests again, and stands in for a
// secondary calendar that does not answer.
func (m *Module) fetch(ctx context.Context, from, to time.Time, query string, known []record) ([]record, error) {
	stored := map[string]record{}
	for _, r := range known {
		stored[r.CalendarID+" "+r.ID] = r
	}
	var all []record
	for _, c := range m.shown(ctx) {
		found, err := m.search(ctx, c, from, to, query)
		if err != nil {
			if c.Primary || ctx.Err() != nil {
				return nil, err
			}
			m.Log.Info("a shared calendar does not answer", "error", err)
			for _, r := range known {
				if r.CalendarID == c.ID {
					all = append(all, r)
				}
			}
			continue
		}
		var unread []*record
		for i := range found {
			r := &found[i]
			if old, ok := stored[c.ID+" "+r.ID]; ok && old.Etag != "" && old.Etag == r.Etag {
				r.Guests = old.Guests
			} else if r.Etag != "" {
				unread = append(unread, r)
			}
		}
		for group := range slices.Chunk(unread, batch) {
			m.readGuests(ctx, c, group)
		}
		all = append(all, found...)
	}
	return unique(all), nil
}

func (m *Module) search(ctx context.Context, c googleCalendar, from, to time.Time, query string) ([]record, error) {
	args := map[string]any{
		"calendar_id": c.ID,
		"time_min":    from.UTC().Format(time.RFC3339),
		"time_max":    to.UTC().Format(time.RFC3339),
		"max_results": 250,
	}
	if query != "" {
		args["query"] = query
	}
	m.nameZone(args)
	var found []record
	for range pages {
		var page struct {
			Events []googleEvent `json:"events"`
			Next   string        `json:"next_page_token"`
		}
		if err := m.call(ctx, "search_events", args, &page); err != nil {
			return nil, err
		}
		for _, e := range page.Events {
			if r, ok := e.record(c, m.Settings.Zone()); ok {
				found = append(found, r)
			}
		}
		if page.Next == "" {
			break
		}
		args["next_page_token"] = page.Next
	}
	return found, nil
}

// nameZone tells Google the owner's zone, unless only its rules are known.
func (m *Module) nameZone(args map[string]any) {
	if name := m.Settings.Zone().String(); name != "Local" {
		args["timezone_str"] = name
	}
}

// record reads an event; ok is false for what does not belong into the agenda.
func (e googleEvent) record(c googleCalendar, zone *time.Location) (r record, ok bool) {
	if e.ID == "" || e.Status == "cancelled" || e.Response == "declined" || e.Type == "workingLocation" {
		return r, false
	}
	r = record{
		ID: e.ID, Title: e.Summary, Place: plainPlace(e.Location), Notes: plainNotes(e.Description),
		Join:       joinLink(e.Hangout, e.Location, e.Description),
		Own:        c.Primary || c.Role == "owner",
		Series:     e.SeriesID != "",
		CalendarID: c.ID, UID: e.UID,
	}
	if !c.Primary {
		r.Calendar = c.Summary
	}
	r.Foreign = e.Organizer != nil && !e.Organizer.Self
	r.CanEdit = c.writable() && !e.Locked && e.Type != "birthday" && (!r.Foreign || e.GuestsEdit)
	if e.Response != "" { // there are guests, who are read separately
		r.Etag = e.Etag
		r.Invited = c.Primary && r.Foreign
	}
	r.Day, r.Until = e.StartDate, e.EndDate
	if _, err := time.Parse(time.DateOnly, e.Start); r.Day == "" && err == nil {
		r.Day, r.Until = e.Start, e.End
	}
	if r.Day != "" {
		first, err := time.Parse(time.DateOnly, r.Day)
		if err != nil {
			return r, false
		}
		if last, err := time.Parse(time.DateOnly, r.Until); err != nil || !last.After(first) {
			r.Until = first.AddDate(0, 0, 1).Format(time.DateOnly)
		}
		return r, true
	}
	var err error
	if r.Start, err = moment(e.Start, zone); err != nil {
		return r, false
	}
	if r.End, err = moment(e.End, zone); err != nil || r.End.Before(r.Start) {
		r.End = r.Start
	}
	return r, true
}

func moment(text string, zone *time.Location) (time.Time, error) {
	if at, err := time.Parse(time.RFC3339, text); err == nil {
		return at.UTC(), nil
	}
	at, err := time.ParseInLocation("2006-01-02T15:04:05", text, zone)
	return at.UTC(), err
}

// readGuests completes events of one calendar. Without an answer they are shown
// without guests and read again next time.
func (m *Module) readGuests(ctx context.Context, c googleCalendar, records []*record) {
	ids := make([]string, len(records))
	for i, r := range records {
		ids[i] = r.ID
	}
	var details struct {
		Responses []googleEvent `json:"responses"`
	}
	err := m.call(ctx, "batch_read_event", map[string]any{"event_ids": ids, "calendar_id": c.ID}, &details)
	if err != nil {
		m.Log.Info("no guests", "error", err)
	}
	for _, r := range records {
		i := slices.IndexFunc(details.Responses, func(e googleEvent) bool { return e.ID == r.ID })
		if i < 0 {
			r.Etag = ""
			continue
		}
		for _, a := range details.Responses[i].Attendees {
			if !a.Self && !a.Resource {
				r.Guests = append(r.Guests, guest{Name: a.Name, Email: a.Email, Declined: a.Response == "declined"})
			}
		}
	}
}
