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
	core.Talker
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

func (f *fixture) talk(said, row string) proto.Receipt {
	f.t.Helper()
	result, err := f.Talk(f.t.Context(), proto.VoiceContext{Path: "reminders", Row: row}, said)
	if err != nil {
		f.t.Fatalf("%q: %v", said, err)
	}
	if result.Receipt == nil || result.Text != said || result.Receipt.Open.ID != "reminders" {
		f.t.Fatalf("%q: %+v", said, result)
	}
	return *result.Receipt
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

func TestTalkUnderstandsTheTime(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := open(t)
		for _, c := range []struct{ said, title, text string }{
			{"напомни завтра в девять позвонить маме", "Напомню завтра в 09:00", "Позвонить маме"},
			{"Напомни мне через час, что нужно выключить духовку.", "Напомню сегодня в 13:00", "Нужно выключить духовку"},
			{"поставь напоминание на пять вечера: полить цветы", "Напомню сегодня в 17:00", "Полить цветы"},
			{"remind me to call mum tomorrow at nine", "Напомню завтра в 09:00", "Call mum"},
			{"remind me on monday to call mum", "Напомню пн 3 янв в 09:00", "Call mum"},
			{"купить лампочки", "Добавлено в дела", "Купить лампочки"},
			{"напомни завтра в девять", "Напомню завтра в 09:00", "Напоминание"},
			{"каждый день в девять вечера пить витамины", "Напомню сегодня в 21:00", "Каждый день пить витамины\nОдин раз: повторять я не умею."},
		} {
			if got := f.talk(c.said, ""); got.Title != c.title || got.Detail != c.text {
				t.Errorf("%q: %q %q, want %q %q", c.said, got.Title, got.Detail, c.title, c.text)
			}
		}
		if got := f.bus.Changes(); !slices.Equal(got, []string{"modules", "now", "view:reminders"}) {
			t.Errorf("changed %v", got)
		}
		for _, said := range []string{"", "напомни", "напомни сегодня в девять утра позвонить", strings.Repeat("я", maxText+1)} {
			if _, err := f.Talk(t.Context(), proto.VoiceContext{}, said); code(err) != proto.BadRequest {
				t.Errorf("%.40q: %v", said, err)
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
		f.talk("купить лампочки", "")
		f.talk("в понедельник в 10 собрание", "")
		f.talk("завтра в девять позвонить", "")
		f.talk("через 10 минут выйти", "")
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
		f.talk("завтра в девять позвонить маме", "")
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

		f.talk("купить лампочки", "")
		if err := f.act("undo", ""); err != nil {
			t.Fatal(err)
		}
		if rows := f.view().Rows; len(rows) != 1 || rows[0].ID != id {
			t.Errorf("the added one stays: %+v", rows)
		}

		f.talk("купить лампочки", "")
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

func TestPostponeByVoice(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := open(t)
		f.talk("в 13:00 выйти", "")
		id := f.view().Rows[0].ID
		for _, c := range []struct{ said, title string }{
			{"отложи на полчаса", "Напомню сегодня в 13:30"},
			{"перенеси на завтра в девять", "Напомню завтра в 09:00"},
			{"отложи на два дня.", "Напомню вт 4 янв в 09:00"},
			{"move it to friday at 5 pm", "Напомню пт 7 янв в 17:00"},
		} {
			if got := f.talk(c.said, id); got.Title != c.title || got.Detail != "Выйти" {
				t.Errorf("%q: %+v, want %q", c.said, got, c.title)
			}
		}
		if err := f.act("undo", ""); err != nil {
			t.Fatal(err)
		}
		if row := f.view().Rows[0]; row.Meta != "вт 4 янв" {
			t.Errorf("undo gives %+v", row)
		}
		if got := f.talk("отложи деньги на отпуск", id); got.Title != "Добавлено в дела" {
			t.Errorf("%+v", got)
		}
		if _, err := f.Talk(t.Context(), proto.VoiceContext{Row: id}, "перенеси на сегодня в 9 утра"); code(err) != proto.BadRequest {
			t.Errorf("into the past: %v", err)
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
		f.talk("через 90 минут выйти", "")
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
		f.talk("через час полить цветы", "")
		f.talk("через час покормить кота", "")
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
		f.talk("через минуту проверить пирог", "")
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
		call := func(name, args string) string {
			t.Helper()
			for _, tool := range f.Tools() {
				if tool.Name != name {
					continue
				}
				if !json.Valid(tool.Schema) {
					t.Errorf("%s: bad schema", name)
				}
				result, err := tool.Call(t.Context(), json.RawMessage(args))
				if err != nil {
					t.Fatal(err)
				}
				return result.Text
			}
			t.Fatalf("no tool %s", name)
			return ""
		}
		for args, want := range map[string]string{
			`{"text":"позвонить","due":"2000-01-02T09:00"}`:       "Saved. The owner sees: Напомню завтра в 09:00.",
			`{"text":"купить подарок на завтра"}`:                 "Saved. The owner sees: Добавлено в дела.",
			`{"text":"позвонить","due":"1999-12-31T09:00"}`:       "Not saved: 1999-12-31T09:00 is in the past. It is Saturday 2000-01-01 12:00 +00:00.",
			`{"text":"позвонить","due":"tomorrow"}`:               `Not saved: "tomorrow" is not an ISO 8601 time like 2026-12-25T15:00. It is Saturday 2000-01-01 12:00 +00:00.`,
			`{"text":"позвонить","due":"2000-01-02T09:00+03:00"}`: `Not saved: "2000-01-02T09:00+03:00" is not in the owner's zone, which is +00:00 then. It is Saturday 2000-01-01 12:00 +00:00.`,
			`{"text":""}`: "Nothing changed: Скажите, о чём напомнить.",
			`5`:           "Not saved: the arguments are not valid.",
		} {
			if got := call("reminder_add", args); got != want {
				t.Errorf("%s: %q, want %q", args, got, want)
			}
		}
		list := call("reminders_list", "")
		if !strings.Contains(list, "Sun 2000-01-02 09:00 | Позвонить") || !strings.Contains(list, "no time | Купить подарок на завтра") {
			t.Errorf("list %q", list)
		}
		id, _, _ := strings.Cut(strings.Split(list, "\n")[1], " |")
		if got := call("reminder_done", `{"id":"`+id+`"}`); got != "Marked as done." {
			t.Error(got)
		}
		if got := call("reminder_done", `{"id":"nothing"}`); !strings.HasPrefix(got, "Nothing changed") {
			t.Error(got)
		}
	})
}
