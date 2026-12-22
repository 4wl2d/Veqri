package calendar

import (
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/proto"
)

func TestAgendaFromGoogle(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.calendars = []object{
			{"id": "me@example.com", "primary": true, "selected": true, "access_role": "owner", "summary": "me@example.com"},
			{"id": "family", "selected": true, "access_role": "writer", "summary": "Семья"},
			{"id": "gone", "selected": true, "access_role": "reader", "summary": "Старый"},
			{"id": "hidden", "selected": false, "access_role": "owner"},
			{"id": "busy", "selected": true, "access_role": "freeBusyReader"},
		}
		r.google.events["primary"] = []object{
			mine("call", "Созвон", "2000-01-04T15:00:00+03:00", "2000-01-04T16:00:00+03:00", object{
				"my_response_status": "accepted", "i_cal_uid": "u1",
				"description": `Повестка&nbsp;дня<br>1. План<br><a href="https://us02web.zoom.us/j/123?pwd=x&amp;y=1">войти</a>`}),
			mine("trip", "Поездка", "", "", object{"start_date": "2000-01-05", "end_date": "2000-01-07"}),
			mine("standup_1", "Планёрка", "2000-01-05T07:00:00Z", "2000-01-05T07:15:00Z", object{"recurring_event_id": "standup", "location": "Невский 1,\nэтаж 2"}),
			mine("no1", "Отменено", "2000-01-05T10:00:00+03:00", "2000-01-05T11:00:00+03:00", object{"status": "cancelled"}),
			mine("no2", "Отказ", "2000-01-05T10:00:00+03:00", "2000-01-05T11:00:00+03:00", object{"my_response_status": "declined"}),
			mine("no3", "Офис", "2000-01-05", "2000-01-06", object{"event_type": "workingLocation"}),
			mine("guest", "Обзор", "2000-01-06T10:00:00+03:00", "2000-01-06T11:00:00+03:00", object{
				"my_response_status": "needsAction", "organizer": object{"is_self": false}, "location": "https://meet.google.com/abc-defg"}),
		}
		r.google.events["family"] = []object{
			mine("call2", "Созвон (копия)", "2000-01-04T15:00:00+03:00", "2000-01-04T16:00:00+03:00", object{"i_cal_uid": "u1"}),
			mine("dinner", "Ужин", "2000-01-04T19:00:00+03:00", "2000-01-04T21:00:00+03:00", nil),
		}
		r.google.guests = map[string][]object{"call": {
			{"email": "me@example.com", "response_status": "accepted", "is_self": true},
			{"email": "lena@example.com", "display_name": "Лена", "response_status": "accepted"},
			{"email": "igor@example.com", "response_status": "needsAction"},
			{"email": "anna@example.com", "display_name": "Анна", "response_status": "declined"},
			{"email": "room@example.com", "display_name": "Комната", "response_status": "accepted", "resource": true},
		}}
		if early := r.read(); early.Source != "none" || early.Problem != "" || early.Events == nil {
			t.Errorf("before the first sync: %+v", early)
		}
		stop := r.start()
		defer stop()

		agenda := r.read()
		if agenda.Source != "google" || agenda.Problem != "" || agenda.SyncedAt == nil || !agenda.SyncedAt.Equal(time.Now()) {
			t.Errorf("agenda %+v", agenda)
		}
		var events []string
		for _, e := range agenda.Events {
			events = append(events, e.Start.Format("02 15:04")+" "+e.End.Format("02 15:04")+" "+e.Title)
		}
		want(t, "events", events, []string{
			"04 15:00 04 16:00 Созвон",
			"04 19:00 04 21:00 Ужин",
			"05 00:00 07 00:00 Поездка",
			"05 10:00 05 10:15 Планёрка",
			"06 10:00 06 11:00 Обзор",
		})
		meeting, dinner, standup, review := agenda.Events[0], agenda.Events[1], agenda.Events[3], agenda.Events[4]
		want(t, "people", meeting.People, []string{"Лена", "igor@example.com"})
		want(t, "link", meeting.Join, "https://us02web.zoom.us/j/123?pwd=x&y=1")
		want(t, "notes", meeting.Notes, "Повестка дня\n1. План\nвойти")
		want(t, "calendar", []string{meeting.Calendar, dinner.Calendar}, []string{"", "Семья"})
		want(t, "place", standup.Place, "Невский 1, этаж 2")
		want(t, "may edit", []bool{meeting.CanEdit, dinner.CanEdit, review.CanEdit}, []bool{true, true, false})
		want(t, "a link is no place", []string{review.Place, review.Join}, []string{"", "https://meet.google.com/abc-defg"})
		if standup.LeaveAt == nil || standup.LeaveAt.Format("15:04") != "09:40" || meeting.LeaveAt != nil {
			t.Errorf("leave at %v and %v", standup.LeaveAt, meeting.LeaveAt)
		}

		search := r.google.took("search_events")
		want(t, "window", []any{search[0]["time_min"], search[0]["time_max"], search[0]["timezone_str"]},
			[]any{"2000-01-03T21:00:00Z", "2000-01-24T21:00:00Z", "Europe/Moscow"})
		if reads := r.google.took("batch_read_event"); len(reads) != 1 {
			t.Errorf("guests were read %d times", len(reads))
		}

		// Nothing changed: the guests are not read again. Then one event did.
		r.sync(t.Context())
		if reads := r.google.took("batch_read_event"); len(reads) != 0 || len(r.read().Events[0].People) != 2 {
			t.Errorf("read again: %v", reads)
		}
		r.google.set(func() {
			r.google.events["primary"][0]["etag"] = "2"
			r.google.guests["call"] = r.google.guests["call"][:2]
		})
		r.sync(t.Context())
		want(t, "new people", r.read().Events[0].People, []string{"Лена"})
	})
}

func TestStoredAgendaSurvivesRestartAndSilence(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.events["primary"] = []object{mine("call", "Созвон", "2000-01-04T15:00:00+03:00", "2000-01-04T16:00:00+03:00", nil)}
		stop := r.start()
		synced := *r.read().SyncedAt
		stop()

		time.Sleep(20 * time.Minute)
		r.google.down = errors.New("no network")
		r.restart()
		if agenda := r.read(); len(agenda.Events) != 1 || agenda.Problem != "" || !agenda.SyncedAt.Equal(synced) {
			t.Errorf("right after the start: %+v", agenda)
		}
		stop = r.start()
		defer stop()
		agenda := r.read()
		if len(agenda.Events) != 1 || !agenda.SyncedAt.Equal(synced) || agenda.Source != "google" {
			t.Errorf("without Google: %+v", agenda)
		}
		want(t, "problem", agenda.Problem, "Google Календарь не отвечает. Показываю сохранённое и скоро попробую ещё раз.")

		r.google.set(func() { r.google.down = nil })
		time.Sleep(time.Minute)
		synctest.Wait()
		if agenda := r.read(); agenda.Problem != "" || !agenda.SyncedAt.After(synced) {
			t.Errorf("after it came back: %+v", agenda)
		}
	})
}

func TestNoCalendarAtAll(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.Connector = nil
		stop := r.start()
		defer stop()
		agenda := r.read()
		if agenda.Source != "none" || agenda.Problem == "" {
			t.Errorf("%+v", agenda)
		}
		if _, err := r.PlanCreate(t.Context(), proto.Event{Title: "Обед", Start: time.Now().Add(time.Hour)}); code(err) != proto.Unavailable {
			t.Errorf("planned %v", err)
		}
	})
}

func TestPhoneStepsInOnlyWithoutGoogle(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		send := func(role proto.Role, events ...proto.Event) error {
			return r.bus.Do(t.Context(), role, "phone.calendar", proto.PhoneCalendar{Events: events}, nil)
		}
		at := func(text string) time.Time {
			at, err := time.Parse(time.RFC3339, text)
			if err != nil {
				t.Fatal(err)
			}
			return at
		}
		dentist := proto.Event{ID: "7", Title: "Стоматолог", Start: at("2000-01-04T15:00:00Z"), End: at("2000-01-04T16:00:00Z"), CanEdit: true}
		twin := dentist
		twin.ID = "8" // the same event in another account of the phone
		holiday := proto.Event{ID: "9", Title: "Праздник", AllDay: true, Start: at("2000-01-07T00:00:00Z"), End: at("2000-01-08T00:00:00Z")}
		broken := proto.Event{ID: "10", Title: "Без времени"}
		if err := send(proto.RoleGlasses, dentist); code(err) != proto.Denied {
			t.Errorf("glasses sent a calendar: %v", err)
		}
		r.google.down = errors.New("not signed in")
		stop := r.start()
		if err := send(proto.RolePhone, dentist, twin, holiday, broken); err != nil {
			t.Fatal(err)
		}
		agenda := r.read()
		if agenda.Source != "phone" || agenda.Problem != "" || !slices.Equal(r.titles(), []string{"Стоматолог", "Праздник"}) {
			t.Fatalf("from the phone: %+v", agenda)
		}
		if day := agenda.Events[1]; day.Start.Format(time.RFC3339) != "2000-01-07T00:00:00+03:00" || day.End.Format(time.RFC3339) != "2000-01-08T00:00:00+03:00" {
			t.Errorf("the holiday is %s to %s", day.Start, day.End)
		}

		// Google comes: only its events are shown.
		r.google.set(func() {
			r.google.down = nil
			r.google.events["primary"] = []object{mine("d", "Стоматолог", "2000-01-04T18:00:00+03:00", "2000-01-04T19:00:00+03:00", nil)}
		})
		if err := r.bus.Do(t.Context(), proto.RoleGlasses, "agenda.refresh", struct{}{}, nil); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if agenda := r.read(); agenda.Source != "google" || len(agenda.Events) != 1 || agenda.Events[0].ID != "d" {
			t.Errorf("from Google: %+v", agenda)
		}

		// A short failure changes nothing, a long one lets the phone in.
		r.google.set(func() { r.google.down = errors.New("no network") })
		time.Sleep(20 * time.Minute)
		if err := send(proto.RolePhone, dentist); err != nil {
			t.Fatal(err)
		}
		if source := r.read().Source; source != "google" {
			t.Errorf("after 20 minutes: %s", source)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if source := r.read().Source; source != "phone" {
			t.Errorf("after an hour: %s", source)
		}
		time.Sleep(12 * time.Hour)
		if problem := r.read().Problem; problem != "Телефон давно не присылал календарь. Откройте на нём VEQRI." {
			t.Errorf("a silent phone: %q", problem)
		}
		stop()
	})
}

// A phone that keeps its calendar to itself sends an empty window.
func TestNoSharedCalendarIsNotAFreeDay(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		send := func(events ...proto.Event) {
			t.Helper()
			if err := r.bus.Do(t.Context(), proto.RolePhone, "phone.calendar", proto.PhoneCalendar{Events: events}, nil); err != nil {
				t.Fatal(err)
			}
		}
		connector := r.Connector
		r.Connector, r.shared = nil, false
		stop := r.start()
		send()
		if agenda := r.read(); agenda.Source != "none" || agenda.Problem == "" {
			t.Errorf("nothing is connected: %+v", agenda)
		}
		if _, err := r.Events(t.Context(), time.Now(), time.Now().AddDate(0, 0, 1)); code(err) != proto.Unavailable {
			t.Errorf("no calendar counts as a free day: %v", err)
		}
		r.shared = true
		send()
		if agenda := r.read(); agenda.Source != "phone" || agenda.Problem != "" {
			t.Errorf("an empty calendar that is shared: %+v", agenda)
		}
		stop()

		// Google knows a meeting and fails for longer than an hour.
		r.Connector, r.shared = connector, false
		r.google.events["primary"] = []object{mine("call", "Созвон", "2000-01-04T15:00:00+03:00", "2000-01-04T16:00:00+03:00", nil)}
		stop = r.start()
		defer stop()
		r.google.set(func() { r.google.down = errors.New("signed out") })
		time.Sleep(80 * time.Minute)
		send()
		if agenda := r.read(); agenda.Source != "google" || agenda.Problem == "" || len(agenda.Events) != 1 {
			t.Errorf("the saved meeting is gone: %+v", agenda)
		}
		time.Sleep(2 * time.Hour)
		synctest.Wait()
		if raised := r.alerts.Raised(); len(raised) != 1 || raised[0].Title != "Созвон" {
			t.Errorf("alerts %+v", raised)
		}
	})
}

func TestAllDayEventsFollowTheZone(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.events["primary"] = []object{
			mine("today", "Сегодня", "2000-01-04", "2000-01-05", nil),
			mine("last", "Последний день", "2000-01-24", "2000-01-25", nil),
			mine("over", "После", "2000-01-25", "2000-01-26", nil),
			mine("yesterday", "Вчера", "2000-01-03", "2000-01-04", nil),
		}
		r.sync(t.Context())
		want(t, "in Moscow", r.titles(), []string{"Сегодня", "Последний день"})
		r.settings.Location, _ = time.LoadLocation("America/New_York")
		if day := r.read().Events[0]; day.Start.Format(time.RFC3339) != "2000-01-04T00:00:00-05:00" {
			t.Errorf("in New York it starts at %s", day.Start)
		}
	})
}

func TestNextEventAndTimeToLeave(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.calendars = []object{{"id": "team", "selected": true, "access_role": "reader", "summary": "Команда"}}
		r.google.events["primary"] = []object{
			mine("day", "Отпуск коллеги", "2000-01-04", "2000-01-05", nil),
			mine("long", "Работа над отчётом", "2000-01-04T11:00:00+03:00", "2000-01-04T16:00:00+03:00", nil),
			mine("lunch", "Обед с Леной", "2000-01-04T14:00:00+03:00", "2000-01-04T15:00:00+03:00", object{"location": "Кафе «Ромашка», Невский 1"}),
			mine("online", "Созвон", "2000-01-04T18:00:00+03:00", "2000-01-04T19:00:00+03:00", object{"location": "Zoom"}),
		}
		r.google.events["team"] = []object{mine("theirs", "Чужая встреча", "2000-01-04T13:00:00+03:00", "2000-01-04T13:30:00+03:00", nil)}
		stop := r.start()
		defer stop()
		at := func(clock, glance, next string, attention ...string) {
			t.Helper()
			moment, _ := time.ParseInLocation("2006-01-02 15:04", "2000-01-04 "+clock, r.settings.Location)
			time.Sleep(time.Until(moment))
			synctest.Wait()
			if got := r.Info(t.Context()).Glance; got != glance {
				t.Errorf("%s: glance %q, want %q", clock, got, glance)
			}
			home := r.home()
			if home.Next == nil && next != "" || home.Next != nil && home.Next.ID != next {
				t.Errorf("%s: next %+v, want %q", clock, home.Next, next)
			}
			var lines []string
			for _, a := range home.Attention {
				lines = append(lines, a.Text)
			}
			want(t, clock+" attention", lines, attention)
		}
		at("12:30", "до 16:00 Работа над отчётом", "long")
		if leave := r.read().Events; leave[3].LeaveAt == nil || leave[3].LeaveAt.Format("15:04") != "13:40" {
			t.Errorf("leave %+v", leave[3])
		}
		at("13:39", "до 16:00 Работа над отчётом", "long")
		at("13:40", "до 16:00 Работа над отчётом", "long", "Пора выходить: Обед с Леной в 14:00")
		at("13:50", "14:00 Обед с Леной", "lunch", "Пора выходить: Обед с Леной в 14:00")
		at("14:00", "до 15:00 Обед с Леной", "lunch")
		at("16:00", "18:00 Созвон", "online")
		at("19:00", "", "")
	})
}

func TestAlertsOncePerEvent(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.events["primary"] = []object{
			mine("call", "Созвон", "2000-01-04T12:30:00+03:00", "2000-01-04T13:00:00+03:00", nil),
			mine("lunch", "Обед", "2000-01-04T14:00:00+03:00", "2000-01-04T15:00:00+03:00", object{"location": "Невский 1"}),
			mine("day", "Праздник", "2000-01-05", "2000-01-06", nil),
		}
		stop := r.start()
		var raised []string
		watch := func(d time.Duration) {
			for range d / time.Minute {
				time.Sleep(time.Minute)
				synctest.Wait()
				for _, a := range r.alerts.Raised() {
					raised = append(raised, r.now().Format("15:04 ")+a.Topic+": "+a.Title+" / "+a.Body)
				}
			}
		}
		watch(25 * time.Minute) // until 12:25
		stop()
		r.restart()
		stop = r.start()
		watch(80 * time.Minute) // until 13:45
		want(t, "alerts", raised, []string{
			"12:20 calendar:call: Созвон / в 12:30",
			"13:40 calendar:lunch: Пора выходить / Обед в 14:00, Невский 1",
		})

		// Moved to another time it calls again. A failed alert is tried again.
		raised = nil
		r.google.set(func() {
			r.google.events["primary"][1]["start"] = "2000-01-04T14:30:00+03:00"
			r.google.events["primary"][1]["location"] = nil
		})
		r.syncSoon()
		watch(30 * time.Minute) // until 14:15
		r.alerts.Fail(errors.New("no network"))
		watch(7 * time.Minute)
		r.alerts.Fail(nil)
		watch(20 * time.Minute)
		want(t, "after the move", raised, []string{"14:23 calendar:lunch: Обед / в 14:30"})
		stop()
	})
}

func TestSyncRhythm(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		syncs := func(d time.Duration) int {
			time.Sleep(d)
			synctest.Wait()
			return len(r.google.took("search_events"))
		}
		stop := r.start()
		defer stop()
		want(t, "at the start", syncs(0), 1)
		want(t, "an hour alone", syncs(time.Hour), 4)
		time.Sleep(5 * time.Minute)
		r.bus.Come(proto.RoleGlasses, true)
		want(t, "glasses arrive", syncs(0), 1)
		r.bus.Come(proto.RoleGlasses, true)
		want(t, "glasses reconnect", syncs(0), 0)
		want(t, "an hour with glasses", syncs(time.Hour), 20)
		r.google.set(func() { r.google.down = errors.New("no network") })
		want(t, "an hour of failures", syncs(time.Hour) < 12, true)
		r.google.set(func() { r.google.down = nil })
		r.bus.Come(proto.RoleGlasses, true)
		want(t, "glasses arrive after failures", syncs(0), 1)
		if err := r.bus.Do(t.Context(), proto.RoleGlasses, "agenda.refresh", struct{}{}, nil); err != nil {
			t.Fatal(err)
		}
		want(t, "asked to refresh", syncs(0), 1)
		want(t, "ten minutes later", syncs(10*time.Minute), 3)
	})
}

func TestChangeDuringSyncWins(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.events["primary"] = []object{mine("call", "Созвон", "2000-01-04T15:00:00+03:00", "2000-01-04T16:00:00+03:00", nil)}
		r.sync(t.Context())
		outcome, err := r.act("call", "delete")
		if err != nil {
			t.Fatal(err)
		}
		r.google.during = func(tool string) {
			if tool == "search_events" { // the owner taps while the old list is on its way
				r.google.during = nil
				if _, err := r.plans.Run(t.Context(), outcome.Plan.ID, ""); err != nil {
					t.Error(err)
				}
			}
		}
		r.sync(t.Context())
		if titles := r.titles(); len(titles) != 0 {
			t.Errorf("the deleted event is back: %v", titles)
		}
	})
}

func TestSharedCalendarThatFailsKeepsItsEvents(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.calendars = []object{{"id": "family", "selected": true, "access_role": "writer", "summary": "Семья"}}
		r.google.events["primary"] = []object{mine("call", "Созвон", "2000-01-04T15:00:00+03:00", "2000-01-04T16:00:00+03:00", nil)}
		r.google.events["family"] = []object{mine("dinner", "Ужин", "2000-01-04T19:00:00+03:00", "2000-01-04T21:00:00+03:00", nil)}
		r.sync(t.Context())
		delete(r.google.events, "family")
		r.google.events["primary"] = nil
		r.sync(t.Context())
		want(t, "events", r.titles(), []string{"Ужин"})
		want(t, "problem", r.read().Problem, "")
	})
}

func TestJoinLink(t *testing.T) {
	for _, c := range []struct{ entry, place, notes, want string }{
		{"https://meet.google.com/a", "", "https://zoom.us/j/1", "https://meet.google.com/a"},
		{"", "https://company.zoom.us/j/1", "", "https://company.zoom.us/j/1"},
		{"", "", "Ссылка: https://telemost.yandex.ru/j/123.", "https://telemost.yandex.ru/j/123"},
		{"", "", "Документ https://docs.example.com/x и https://teams.microsoft.com/l/meetup-join/1", "https://teams.microsoft.com/l/meetup-join/1"},
		{"", "", "https://zoom.us/ https://notzoom.us/j/1 https://zoom.us.example.com/j/1", ""},
		{"", "Невский 1", "", ""},
	} {
		if got := joinLink(c.entry, c.place, c.notes); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

// Phones write an all-day event as midnight in UTC or in their own zone.
func TestAllDayDateFromThePhone(t *testing.T) {
	for zone, midnight := range map[string]string{
		"America/New_York": "2000-01-07T05:00:00Z",
		"Europe/Moscow":    "2000-01-06T21:00:00Z",
	} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Skip("no time zone data")
		}
		for _, text := range []string{"2000-01-07T00:00:00Z", midnight} {
			at, _ := time.Parse(time.RFC3339, text)
			if day := date(at, loc).Format(time.DateOnly); day != "2000-01-07" {
				t.Errorf("%s in %s is %s", text, zone, day)
			}
		}
	}
}
