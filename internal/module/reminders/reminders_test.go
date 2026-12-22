package reminders

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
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
	core.Viewer
	core.Tooler
	core.HomePart
	core.Runner
} = (*Module)(nil)

type fixture struct {
	*Module
	t      *testing.T
	db     *store.Store
	bus    *moduletest.Bus
	alerts *moduletest.Alerts
}

func open(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, db: moduletest.Store(t), alerts: &moduletest.Alerts{}}
	f.restart()
	return f
}

func (f *fixture) restart() {
	f.bus = &moduletest.Bus{}
	f.Module = New(f.db, f.bus, &moduletest.Settings{Lang: proto.Russian}, f.alerts)
}

// add saves a reminder for a time from now, or for no time at all.
func (f *fixture) add(text string, in time.Duration) {
	f.t.Helper()
	var due *time.Time
	if in > 0 {
		due = new(time.Now().Add(in))
	}
	if _, err := f.AddReminder(f.t.Context(), text, due); err != nil {
		f.t.Fatal(err)
	}
}

// tool calls a tool the way the assistant does and returns what it is told.
func (f *fixture) tool(name, args string) string {
	f.t.Helper()
	for _, tool := range f.Tools() {
		if tool.Name != name {
			continue
		}
		if !json.Valid(tool.Schema) {
			f.t.Errorf("%s: bad schema", name)
		}
		result, err := tool.Call(f.t.Context(), json.RawMessage(args))
		if err != nil {
			f.t.Fatal(err)
		}
		return result.Text
	}
	f.t.Fatalf("no tool %s", name)
	return ""
}

func (f *fixture) view() proto.View {
	f.t.Helper()
	view, err := f.View(f.t.Context(), "reminders")
	if err != nil {
		f.t.Fatal(err)
	}
	return view
}

func (f *fixture) act(action, row string) error {
	_, err := f.Act(f.t.Context(), proto.ViewAct{Path: "reminders", Action: action, Row: row})
	return err
}

func code(err error) proto.Code {
	if known, ok := errors.AsType[*proto.Error](err); ok {
		return known.Code
	}
	return ""
}

// bubble runs fn at noon: synctest starts its clock at midnight on Saturday 1 January 2000.
func bubble(t *testing.T, fn func(t *testing.T)) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(12 * time.Hour)
		fn(t)
	})
}

func TestAddReminder(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := open(t)
		evening := time.Now().Add(9 * time.Hour)
		for _, c := range []struct {
			text          string
			due           *time.Time
			title, detail string
		}{
			{" полить цветы", &evening, "Напомню сегодня в 21:00", "Полить цветы"},
			{"купить лампочки", nil, "Добавлено в дела", "Купить лампочки"},
			{"Каждый день пить витамины", &evening, "Напомню сегодня в 21:00", "Каждый день пить витамины\nОдин раз: повторять я не умею."},
		} {
			got, err := f.AddReminder(t.Context(), c.text, c.due)
			if err != nil || got.Title != c.title || got.Detail != c.detail || got.Open.ID != "reminders" {
				t.Errorf("%q: %+v %v", c.text, got, err)
			}
		}
		if got := f.bus.Changes(); !slices.Equal(got, []string{"modules", "now", "view:reminders"}) {
			t.Errorf("changed %v", got)
		}
		for _, text := range []string{" ", strings.Repeat("я", maxText+1)} {
			if _, err := f.AddReminder(t.Context(), text, nil); code(err) != proto.BadRequest {
				t.Errorf("%.40q: %v", text, err)
			}
		}
	})
}

func TestViewOrderAndLabels(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := open(t)
		if empty := f.view(); empty.Empty == "" || empty.Talk == "" || len(empty.Rows)+len(empty.Actions) != 0 {
			t.Errorf("empty: %+v", empty)
		}
		f.add("купить лампочки", 0)
		f.add("собрание", 46*time.Hour)
		f.add("позвонить", 21*time.Hour)
		f.add("выйти", 10*time.Minute)
		time.Sleep(15 * time.Minute)
		var got []string
		for _, row := range f.view().Rows {
			got = append(got, strings.Join([]string{row.Lead, row.Title, row.Meta}, "|"))
			if len(row.Actions) != 1 || row.Actions[0].ID != "done" {
				t.Errorf("a tap on %q does %+v", row.Title, row.Actions)
			}
		}
		want := []string{"12:10|Выйти|пора", "09:00|Позвонить|завтра", "10:00|Собрание|пн 3 янв", "|Купить лампочки|"}
		if !slices.Equal(got, want) {
			t.Errorf("rows %q, want %q", got, want)
		}
		var now proto.Now
		f.Home(t.Context(), &now)
		if len(now.Attention) != 1 || now.Attention[0].Text != "Выйти" || now.Attention[0].Open.ID != "reminders" {
			t.Errorf("home %+v", now.Attention)
		}
		if info := f.Info(t.Context()); info.Badge != 1 || info.Glance != "" {
			t.Errorf("info %+v", info)
		}
		if err := f.act("done", f.view().Rows[0].ID); err != nil {
			t.Fatal(err)
		}
		if info := f.Info(t.Context()); info.Badge != 0 || info.Glance != "09:00 Позвонить" {
			t.Errorf("info %+v", info)
		}
	})
}

func TestUndoTakesBackTheLastChange(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := open(t)
		f.add("позвонить маме", 21*time.Hour)
		id := f.view().Rows[0].ID
		label := func() string {
			actions := f.view().Actions
			if len(actions) == 0 {
				return ""
			}
			return actions[0].Label
		}
		if got := label(); got != "Убрать: Позвонить маме" {
			t.Errorf("after adding: %q", got)
		}
		for range 2 { // a second tap that was on its way changes nothing
			if err := f.act("done", id); err != nil {
				t.Fatal(err)
			}
		}
		if got := label(); got != "Вернуть: Позвонить маме" || len(f.view().Rows) != 0 {
			t.Errorf("after done: %q", got)
		}
		f.restart()
		if err := f.act("undo", ""); err != nil {
			t.Fatal(err)
		}
		if len(f.view().Rows) != 1 || label() != "" {
			t.Errorf("after undo: %+v", f.view())
		}
		if err := f.act("undo", ""); code(err) != proto.Expired {
			t.Errorf("undone twice: %v", err)
		}

		f.add("купить лампочки", 0)
		if err := f.act("undo", ""); err != nil {
			t.Fatal(err)
		}
		if rows := f.view().Rows; len(rows) != 1 || rows[0].ID != id {
			t.Errorf("the added one stays: %+v", rows)
		}

		f.add("купить лампочки", 0)
		time.Sleep(11 * time.Minute)
		if err := f.act("undo", ""); code(err) != proto.Expired || label() != "" {
			t.Errorf("undone too late: %v", err)
		}
		if err := f.act("done", "unknown"); code(err) != proto.NotFound {
			t.Errorf("unknown: %v", err)
		}
		if err := f.act("explode", id); code(err) != proto.BadRequest {
			t.Errorf("unknown action: %v", err)
		}
	})
}

func TestChangeByID(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := open(t)
		f.add("выйти", time.Hour)
		id := f.view().Rows[0].ID
		row := func() string {
			row := f.view().Rows[0]
			return strings.Join([]string{row.Lead, row.Title, row.Meta}, "|")
		}
		for _, c := range []struct{ args, told, row string }{
			{`"due":"2000-01-01T13:30+00:00"`, "Saved for Saturday 2000-01-01 13:30 +00:00.", "13:30|Выйти|сегодня"},
			{`"text":"выйти из дома"`, "Saved for Saturday 2000-01-01 13:30 +00:00.", "13:30|Выйти из дома|сегодня"},
			{`"due":"2000-01-04","text":"выйти"`, "Saved for Tuesday 2000-01-04 09:00 +00:00.", "09:00|Выйти|вт 4 янв"},
			{`"due":"2000-01-01T09:00"`, "Not saved: 2000-01-01T09:00 is in the past. It is Saturday 2000-01-01 12:00 +00:00.", "09:00|Выйти|вт 4 янв"},
		} {
			if got := f.tool("reminder_add", `{"id":"`+id+`",`+c.args+`}`); got != c.told || row() != c.row {
				t.Errorf("%s: %q, %q", c.args, got, row())
			}
		}
		if len(f.view().Rows) != 1 {
			t.Errorf("a change added a reminder: %+v", f.view().Rows)
		}
		if label := f.view().Actions[0].Label; label != "Вернуть как было: Выйти из дома" {
			t.Errorf("undo is called %q", label)
		}
		if err := f.act("undo", ""); err != nil || row() != "13:30|Выйти из дома|сегодня" {
			t.Errorf("undo gives %q %v", row(), err)
		}
		if err := f.act("done", id); err != nil {
			t.Fatal(err)
		}
		f.tool("reminder_add", `{"id":"`+id+`","due":"2000-01-01T14:00"}`)
		if row() != "14:00|Выйти из дома|сегодня" {
			t.Errorf("a finished one with a new time: %q", row())
		}
		if got := f.tool("reminder_add", `{"id":"nothing","due":"2000-01-01T14:00"}`); got != "Nothing changed: Этого напоминания уже нет." {
			t.Error(got)
		}
	})
}

// A new text for a reminder that has called does not make it call again.
func TestChangeOfTheTextIsQuiet(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := open(t)
		go f.Run(t.Context())
		f.add("выйти", time.Minute)
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		f.alerts.Raised()
		id := f.view().Rows[0].ID
		f.tool("reminder_add", `{"id":"`+id+`","text":"выйти из дома"}`)
		synctest.Wait()
		if raised := f.alerts.Raised(); len(raised) != 1 || raised[0].Title != "" {
			t.Errorf("raised %+v", raised)
		}
		f.tool("reminder_add", `{"id":"`+id+`","due":"2000-01-01T12:10"}`)
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if raised := f.alerts.Raised(); len(raised) != 2 || raised[0].Title != "" || raised[1].Title != "Выйти из дома" {
			t.Errorf("raised at the new time %+v", raised)
		}
	})
}

func TestAlertsOnceAtTheDueTime(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := open(t)
		var stop context.CancelFunc
		ended := make(chan error, 1)
		run := func() {
			var ctx context.Context
			ctx, stop = context.WithCancel(t.Context())
			go func() { ended <- f.Run(ctx) }()
			synctest.Wait()
		}
		run()
		f.add("выйти", 90*time.Minute)
		time.Sleep(90*time.Minute - time.Second)
		synctest.Wait()
		if early := f.alerts.Raised(); len(early) != 0 {
			t.Fatalf("too early: %+v", early)
		}
		f.bus.Changes()
		time.Sleep(time.Second)
		synctest.Wait()
		raised := f.alerts.Raised()
		if len(raised) != 1 || raised[0].Title != "Выйти" || raised[0].Body != "Напоминание, сегодня в 13:30" {
			t.Fatalf("raised %+v", raised)
		}
		if got := f.bus.Changes(); !slices.Equal(got, []string{"modules", "now", "view:reminders"}) {
			t.Errorf("changed %v", got)
		}
		time.Sleep(time.Hour)
		if again := f.alerts.Raised(); len(again) != 0 {
			t.Errorf("raised again: %+v", again)
		}
		row := f.view().Rows[0].ID
		if _, err := f.Act(t.Context(), proto.ViewAct{Path: "reminders", Row: row, Action: "done"}); err != nil {
			t.Fatal(err)
		}
		if back := f.alerts.Raised(); len(back) != 1 || back[0] != (moduletest.Alert{Topic: "reminder:" + row}) {
			t.Errorf("the pop-up of a reminder that is done stays: %+v", back)
		}

		// One falls due while the core is off, another one is done by then.
		f.add("полить цветы", time.Hour)
		f.add("покормить кота", time.Hour)
		for _, row := range f.view().Rows {
			if row.Title == "Покормить кота" {
				if err := f.act("done", row.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
		stop()
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Hour)
		f.restart()
		run()
		if raised := f.alerts.Raised(); len(raised) != 1 || raised[0].Title != "Полить цветы" {
			t.Errorf("after a restart: %+v", raised)
		}

		// A failure ends Run, which starts again later: nothing is lost.
		f.alerts.Fail(errors.New("no network"))
		f.add("проверить пирог", time.Minute)
		time.Sleep(time.Minute)
		if err := <-ended; err == nil {
			t.Error("the failure was hidden")
		}
		stop()
		f.alerts.Fail(nil)
		run()
		if raised := f.alerts.Raised(); len(raised) != 1 || raised[0].Title != "Проверить пирог" {
			t.Errorf("after a failure: %+v", raised)
		}
		stop()
		<-ended
	})
}

func TestTools(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := open(t)
		for args, want := range map[string]string{
			`{"text":"позвонить","due":"2000-01-02T09:00"}`:       "Saved for Sunday 2000-01-02 09:00 +00:00.",
			`{"text":"купить подарок на завтра"}`:                 "Saved as a thing to do.",
			`{"text":"позвонить","due":"1999-12-31T09:00"}`:       "Not saved: 1999-12-31T09:00 is in the past. It is Saturday 2000-01-01 12:00 +00:00.",
			`{"text":"позвонить","due":"tomorrow"}`:               `Not saved: "tomorrow" is not an ISO 8601 time like 2026-12-25T15:00+03:00. It is Saturday 2000-01-01 12:00 +00:00.`,
			`{"text":"позвонить","due":"2000-01-02T09:00+03:00"}`: `Not saved: "2000-01-02T09:00+03:00" is not in the owner's zone, which is +00:00 then. It is Saturday 2000-01-01 12:00 +00:00.`,
			`{"text":""}`: "Nothing changed: Скажите, о чём напомнить.",
			`5`:           "Not saved: the arguments are not valid.",
		} {
			if got := f.tool("reminder_add", args); got != want {
				t.Errorf("%s: %q, want %q", args, got, want)
			}
		}
		list := f.tool("reminders_list", "")
		if !strings.Contains(list, "Sun 2000-01-02 09:00 | Позвонить") || !strings.Contains(list, "no time | Купить подарок на завтра") {
			t.Errorf("list %q", list)
		}
		id, _, _ := strings.Cut(strings.Split(list, "\n")[1], " |")
		if got := f.tool("reminder_done", `{"id":"`+id+`"}`); got != "Taken off the list." {
			t.Error(got)
		}
		if got := f.tool("reminder_done", `{"id":"nothing"}`); !strings.HasPrefix(got, "Nothing changed") {
			t.Error(got)
		}
	})
}
