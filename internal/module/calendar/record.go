package calendar

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

// record is a stored event together with what it takes to change it.
type record struct {
	ID    string    `json:"id"`
	Title string    `json:"title"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	// An all-day event lasts from Day until before Until. It is a date and not a
	// moment, so it moves with the owner's zone; Start and End are empty.
	Day   string `json:"day,omitempty"`
	Until string `json:"until,omitempty"`

	Place    string  `json:"place,omitempty"`
	Join     string  `json:"join,omitempty"`
	Notes    string  `json:"notes,omitempty"`
	Calendar string  `json:"calendar,omitempty"`
	Guests   []guest `json:"guests,omitempty"` // without the owner and rooms

	Own     bool `json:"own,omitempty"`     // the owner's event, not one of a shared calendar
	CanEdit bool `json:"canEdit,omitempty"` // time and title may change
	Foreign bool `json:"foreign,omitempty"` // somebody else organises it, also when its guests may edit it
	Invited bool `json:"invited,omitempty"` // and the owner may answer the invitation
	Series  bool `json:"series,omitempty"`  // one of a repeating event

	CalendarID string `json:"calendarId,omitempty"`
	UID        string `json:"uid,omitempty"`
	Etag       string `json:"etag,omitempty"` // of the version whose guests are known
}

type guest struct {
	Name     string `json:"name,omitempty"`
	Email    string `json:"email,omitempty"`
	Declined bool   `json:"declined,omitempty"`
}

func (g guest) name() string { return cmp.Or(g.Name, g.Email) }

func (r record) times(zone *time.Location) (start, end time.Time) {
	if r.Day == "" {
		return r.Start.In(zone), r.End.In(zone)
	}
	start, _ = time.ParseInLocation(time.DateOnly, r.Day, zone)
	end, _ = time.ParseInLocation(time.DateOnly, r.Until, zone)
	return start, end
}

// short is false for what fills whole days: that is no next thing to do.
func (r record) short() bool { return r.Day == "" && r.End.Sub(r.Start) < 24*time.Hour }

func (r record) mentions(query string) bool {
	text := strings.ToLower(r.Title + " " + r.Place + " " + r.Notes)
	for _, g := range r.Guests {
		text += " " + strings.ToLower(g.Name+" "+g.Email)
	}
	return strings.Contains(text, strings.ToLower(query))
}

// unique drops copies: the same event in two calendars, an invitation in both.
// The first one stays.
func unique(records []record) []record {
	seen := map[string]bool{}
	var kept []record
	for _, r := range records {
		moment := fmt.Sprint(r.Day, r.Until, r.Start.Unix(), r.End.Unix())
		keys := []string{"id " + r.ID, "title " + r.Title + moment}
		if r.UID != "" {
			keys = append(keys, "uid "+r.UID+moment)
		}
		repeated := false
		for _, key := range keys {
			repeated = repeated || seen[key]
			seen[key] = true
		}
		if !repeated {
			kept = append(kept, r)
		}
	}
	return kept
}

func (m *Module) syncedAt(ctx context.Context, source string) (at time.Time, ok bool, err error) {
	ok, err = m.Store.Get(ctx, "calendar."+source, &at)
	return at, ok, err
}

func (m *Module) load(ctx context.Context, source string) ([]record, error) {
	rows, err := m.Store.DB().QueryContext(ctx, "SELECT body FROM calendar_events WHERE source = ? ORDER BY start_at, id", source)
	if err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	defer rows.Close()
	var records []record
	for rows.Next() {
		var body []byte
		var r record
		if err := rows.Scan(&body); err != nil {
			return nil, fmt.Errorf("read events: %w", err)
		}
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, fmt.Errorf("read event: %w", err)
		}
		records = append(records, r)
	}
	return records, rows.Err()
}

// replace stores the whole current list of a source.
func (m *Module) replace(ctx context.Context, source string, records []record) error {
	err := m.Store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM calendar_events WHERE source = ?", source); err != nil {
			return err
		}
		for _, r := range records {
			if err := m.write(ctx, tx, source, r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("store events: %w", err)
	}
	return m.Store.Put(ctx, "calendar."+source, time.Now())
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (m *Module) write(ctx context.Context, db execer, source string, r record) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	start, end := r.times(time.UTC)
	_, err = db.ExecContext(ctx, `INSERT INTO calendar_events(source, id, body, start_at, end_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(source, id) DO UPDATE SET body = excluded.body, start_at = excluded.start_at, end_at = excluded.end_at`,
		source, r.ID, body, store.Millis(start), store.Millis(end))
	return err
}

// apply shows a change at once; the sync that follows brings the source's view.
func (m *Module) apply(ctx context.Context, source string, r record, deleted bool) {
	m.mu.Lock()
	m.changes++
	if deleted {
		delete(m.far, r.ID)
	} else if _, ok := m.far[r.ID]; ok {
		m.far[r.ID] = r
	}
	m.mu.Unlock()
	var err error
	if deleted {
		_, err = m.Store.DB().ExecContext(ctx, "DELETE FROM calendar_events WHERE source = ? AND id = ?", source, r.ID)
	} else {
		err = m.write(ctx, m.Store.DB(), source, r)
	}
	if err != nil {
		m.Log.Warn("cannot store a changed event", "error", err)
	}
	m.changed()
	m.syncSoon()
}

var (
	address = regexp.MustCompile(`https?://[^\s<>"'\\]+`)
	breaks  = regexp.MustCompile(`(?i)<br\s*/?>|</(?:p|div|li|tr|h\d)>`)
	tags    = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)
	blank   = regexp.MustCompile(`\n\s*\n\s*\n+`)
)

// meetings are the hosts whose links open a call.
var meetings = strings.Fields("meet.google.com zoom.us zoom.com teams.microsoft.com teams.live.com telemost.yandex.ru " +
	"telemost.yandex.com webex.com whereby.com meet.jit.si jazz.sber.ru salutejazz.ru ktalk.ru discord.gg meet.goto.com facetime.apple.com")

// joinLink finds the link to the call, first in the entry, then in the texts.
func joinLink(entry, place, notes string) string {
	if entry != "" {
		return entry
	}
	for _, link := range address.FindAllString(html.UnescapeString(place+"\n"+notes), -1) {
		link = strings.TrimRight(link, ".,;:!?)]*")
		parsed, err := url.Parse(link)
		if err != nil || len(parsed.Path) < 2 {
			continue
		}
		for _, host := range meetings {
			if parsed.Host == host || strings.HasSuffix(parsed.Host, "."+host) {
				return link
			}
		}
	}
	return ""
}

// plainNotes turns the description, which may be HTML, into lines to read.
func plainNotes(description string) string {
	text := html.UnescapeString(tags.ReplaceAllString(breaks.ReplaceAllString(description, "\n"), ""))
	text = strings.TrimSpace(blank.ReplaceAllString(strings.ReplaceAll(text, "\u00a0", " "), "\n\n"))
	if letters := []rune(text); len(letters) > 3000 {
		return string(letters[:3000]) + "…"
	}
	return text
}

// plainPlace is empty when the location is only a link.
func plainPlace(location string) string {
	return strings.Trim(oneLine(address.ReplaceAllString(location, "")), " ,;")
}

func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

// online are places nobody travels to.
var online = []string{"online", "онлайн", "zoom", "google meet", "meet", "teams", "microsoft teams", "microsoft teams meeting",
	"телемост", "яндекс телемост", "skype", "discord", "telegram", "телеграм", "webex", "phone", "телефон", "дома", "home", "remote", "удалённо", "удаленно"}

// leaveAt is when to go to an event that has a place.
func (m *Module) leaveAt(r record) (time.Time, bool) {
	if r.Place == "" || !r.short() || slices.Contains(online, strings.ToLower(r.Place)) {
		return time.Time{}, false
	}
	return r.Start.Add(-travel).In(m.Settings.Zone()), true
}

func fromEvent(e proto.Event, zone *time.Location) record {
	r := record{
		ID: e.ID, Title: oneLine(e.Title), Start: e.Start, End: e.End,
		Place: plainPlace(e.Place), Notes: plainNotes(e.Notes), Join: joinLink(e.Join, e.Place, e.Notes),
		Calendar: e.Calendar, CanEdit: e.CanEdit, Own: true,
	}
	if e.AllDay {
		r.Day, r.Until = date(e.Start, zone).Format(time.DateOnly), date(e.End, zone).Format(time.DateOnly)
		if r.Until <= r.Day {
			r.Until = date(e.Start, zone).AddDate(0, 0, 1).Format(time.DateOnly)
		}
		r.Start, r.End = time.Time{}, time.Time{}
	}
	for _, name := range e.People {
		r.Guests = append(r.Guests, guest{Name: name})
	}
	return r
}

// date reads the day of an all-day event. Calendars write its midnight in UTC
// or in some zone, so a midnight counts as written.
func date(at time.Time, zone *time.Location) time.Time {
	if h, min, _ := at.Clock(); h != 0 || min != 0 {
		at = at.In(zone)
	}
	return time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, zone)
}
