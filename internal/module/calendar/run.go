package calendar

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/module/when"
	"github.com/veqri/veqri/internal/phrase"
	"github.com/veqri/veqri/internal/proto"
)

const (
	syncLimit   = 90 * time.Second
	syncWatched = 3 * time.Minute // while glasses are connected
	syncIdle    = 15 * time.Minute
	alertedKey  = "calendar.alerted"
)

// Run keeps the events fresh and calls before they start.
func (m *Module) Run(ctx context.Context) error {
	var running sync.WaitGroup
	defer running.Wait()
	running.Go(func() { m.follow(ctx) })
	m.watch(ctx)
	return nil
}

// follow syncs with Google. It looks at the wall clock every minute, because a
// timer stands still while the computer sleeps.
func (m *Module) follow(ctx context.Context) {
	var last time.Time
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
		case <-timer.C:
		}
		m.mu.Lock()
		wanted := m.wanted
		m.wanted = false
		m.mu.Unlock()
		if now := time.Now().Round(0); wanted || now.Sub(last) >= m.interval() {
			m.sync(ctx)
			last = now
		}
		timer.Reset(time.Minute)
	}
}

// interval grows after failures and is short while somebody may look.
func (m *Module) interval() time.Duration {
	m.mu.Lock()
	failures := m.failures
	m.mu.Unlock()
	if failures > 0 {
		return min(time.Minute<<min(failures-1, 4), syncIdle)
	}
	if m.Bus.Online(proto.RoleGlasses) {
		return syncWatched
	}
	return syncIdle
}

func (m *Module) sync(ctx context.Context) {
	limited, cancel := context.WithTimeout(ctx, syncLimit)
	defer cancel()
	m.mu.Lock()
	changes := m.changes
	m.mu.Unlock()
	known, err := m.load(ctx, google)
	if err != nil {
		m.Log.Error("calendar sync", "error", err)
		return
	}
	today := when.Midnight(m.now())
	records, err := m.fetch(limited, today, today.AddDate(0, 0, shownDays), "", known)
	if ctx.Err() != nil {
		return // the core stops, nobody failed
	}
	m.mu.Lock()
	overtaken := changes != m.changes
	m.mu.Unlock()
	if err == nil && overtaken {
		return // the owner changed something meanwhile, and another sync is asked for
	}
	if err == nil {
		err = m.replace(ctx, google, records)
	}
	m.mu.Lock()
	m.tried = true
	if err != nil {
		m.failures++
	} else {
		m.failures = 0
	}
	failures := m.failures
	m.mu.Unlock()
	if failures == 1 {
		m.Log.Warn("calendar sync failed", "error", err)
	}
	m.changed()
}

// watch looks at the events at the start of every minute: they start and end
// then, alerts are due, and at midnight the days move.
func (m *Module) watch(ctx context.Context) {
	var seen string
	for {
		now := m.now()
		records := m.around(ctx, now)
		m.alert(ctx, records, now)
		if shows := now.Format(time.DateOnly) + m.glance(records, now); shows != seen {
			seen = shows
			m.changed()
		}
		timer := time.NewTimer(now.Truncate(time.Minute).Add(time.Minute).Sub(now))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// alert calls ten minutes before an event and when it is time to leave for it,
// each once, also across restarts.
func (m *Module) alert(ctx context.Context, records []record, now time.Time) {
	raised := map[string]time.Time{} // which alerts, and when their events start
	if _, err := m.Store.Get(ctx, alertedKey, &raised); err != nil {
		m.Log.Error("read raised alerts", "error", err)
		return
	}
	before := len(raised)
	maps.DeleteFunc(raised, func(_ string, start time.Time) bool { return now.Sub(start) > 24*time.Hour })
	changed := len(raised) != before
	for _, r := range records {
		if !r.Own || !r.short() || !r.Start.After(now) {
			continue
		}
		moment := fmt.Sprint(r.ID, " ", r.Start.Unix())
		soon, leave := "soon "+moment, "leave "+moment
		_, soonRaised := raised[soon]
		_, leaveRaised := raised[leave]
		isSoon := r.Start.Sub(now) <= soonBefore
		leaveAt, travels := m.leaveAt(r)
		mustLeave := travels && !now.Before(leaveAt)
		clock := r.Start.In(now.Location()).Format("15:04")
		place := ""
		if r.Place != "" {
			place = ", " + phrase.Short(r.Place, 60)
		}
		var title, body string
		switch {
		case mustLeave && !leaveRaised:
			title = m.text("Пора выходить", "Time to leave")
			body = phrase.Short(m.title(r), 60) + m.text(" в ", " at ") + clock + place
		case isSoon && !soonRaised:
			title = phrase.Short(m.title(r), 60)
			// Only the time: the pop-up may wait until the glasses app is closed.
			body = m.text("в ", "at ") + clock + place
		default:
			continue
		}
		if err := m.Alerts.Raise(ctx, "calendar:"+r.ID, title, body); err != nil {
			m.Log.Warn("cannot raise an alert", "error", err) // tried again in a minute
			continue
		}
		if mustLeave {
			raised[leave] = r.Start
		}
		if isSoon {
			raised[soon] = r.Start
		}
		changed = true
	}
	if !changed {
		return
	}
	if err := m.Store.Put(ctx, alertedKey, raised); err != nil {
		m.Log.Error("remember raised alerts", "error", err)
	}
}

// fromPhone takes the calendar of the phone, always a whole window of it.
func (m *Module) fromPhone(ctx context.Context, from core.Client, body json.RawMessage) (any, error) {
	if from.Role != proto.RolePhone {
		return nil, proto.Fail(proto.Denied, m.text("Календарь присылает только телефон.", "Only the phone sends its calendar."))
	}
	var window proto.PhoneCalendar
	if json.Unmarshal(body, &window) != nil || len(window.Events) > 5000 {
		return nil, proto.Fail(proto.BadRequest, m.text("Календарь телефона не читается.", "The phone's calendar is not readable."))
	}
	var records []record
	for _, e := range window.Events {
		if e.ID == "" || e.Start.IsZero() || e.End.Before(e.Start) {
			continue
		}
		records = append(records, fromEvent(e, m.Settings.Zone()))
	}
	err := m.replace(ctx, phone, unique(records))
	if err == nil && len(records) == 0 && m.Shared != nil && !m.Shared() {
		// That is no calendar, and not a free one.
		_, err = m.Store.DB().ExecContext(ctx, "DELETE FROM kv WHERE key = ?", "calendar."+phone)
	}
	if err != nil {
		return nil, err
	}
	m.changed()
	return nil, nil
}
