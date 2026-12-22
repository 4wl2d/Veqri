package calendar

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

// tuesday is a moment of the day on which the tests happen.
func (r *rig) tuesday(clock string) time.Time {
	at, err := time.ParseInLocation("2006-01-02 15:04", "2000-01-04 "+clock, r.settings.Location)
	if err != nil {
		r.t.Fatal(err)
	}
	return at
}

// confirm taps on the plan.
func (r *rig) confirm(d core.Draft) (proto.Outcome, error) {
	return r.plans.Run(r.t.Context(), r.plans.Add(d).ID, "")
}

func TestCreateShowsEverythingAndInvites(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.events["primary"] = []object{mine("call", "Созвон", "2000-01-05T15:00:00+03:00", "2000-01-05T16:00:00+03:00", nil)}
		r.sync(t.Context())
		draft, err := r.PlanCreate(t.Context(), proto.Event{
			Title: " Встреча с Леной ", Start: r.tuesday("15:30").AddDate(0, 0, 1), End: r.tuesday("16:30").AddDate(0, 0, 1),
			People: []string{"Лена <lena@example.com>", "Игорь"}, Notes: "Взять макет",
		})
		if err != nil {
			t.Fatal(err)
		}
		want(t, "plan", draft.Plan, proto.Plan{
			Title: "Новое событие", Text: "Встреча с Леной", Confirm: "tap",
			Detail: "завтра, ср 5 янв, 15:30–16:30\nПриглашения: lena@example.com\nБез приглашения: Игорь\n" +
				"Google Meet: ссылка добавится\nВ это время уже есть: Созвон, 15:00–16:00\nОписание: Взять макет",
		})
		if created := r.google.took("create_event"); len(created) != 0 {
			t.Fatal("created before the tap")
		}
		outcome, err := r.confirm(draft)
		if err != nil {
			t.Fatal(err)
		}
		want(t, "receipt", outcome.Receipt, proto.Receipt{Title: "Событие создано", Detail: "Встреча с Леной\nзавтра, ср 5 янв, 15:30–16:30",
			Open: &proto.Link{Screen: proto.ScreenCalendar, ID: "created"}})
		want(t, "request", r.google.took("create_event"), []object{{
			"title": "Встреча с Леной", "attendees": []string{"lena@example.com"}, "calendar_id": "primary", "description": "Взять макет",
			"start_time": "2000-01-05T15:30:00+03:00", "end_time": "2000-01-05T16:30:00+03:00", "timezone_str": "Europe/Moscow",
			"add_google_meet": true, "notify": true, "self_attendance": "accepted",
		}})
		want(t, "agenda at once", r.titles(), []string{"Созвон", "Встреча с Леной"})
	})
}

func TestCreateAlone(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.sync(t.Context())
		day := r.tuesday("00:00").AddDate(0, 0, 3)
		draft, err := r.PlanCreate(t.Context(), proto.Event{Title: "Дача", AllDay: true, Start: day, End: day.AddDate(0, 0, 2), Place: "Лесная 5"})
		if err != nil {
			t.Fatal(err)
		}
		want(t, "detail", draft.Plan.Detail, "пт 7 янв – сб 8 янв\nЛесная 5")
		if _, err := r.confirm(draft); err != nil {
			t.Fatal(err)
		}
		want(t, "request", r.google.took("create_event"), []object{{
			"title": "Дача", "attendees": []string{}, "calendar_id": "primary", "location": "Лесная 5",
			"start_date": "2000-01-07", "end_date": "2000-01-09", "timezone_str": "Europe/Moscow",
			"add_google_meet": false, "notify": false, "self_attendance": "omit",
		}})
	})
}

func TestCreateRefusesNonsense(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.sync(t.Context())
		noon := r.tuesday("12:00")
		for name, event := range map[string]proto.Event{
			"no title":    {Start: noon.Add(time.Hour)},
			"no time":     {Title: "Обед"},
			"in the past": {Title: "Обед", Start: noon.Add(-time.Hour)},
			"yesterday":   {Title: "Обед", AllDay: true, Start: noon.AddDate(0, 0, -1), End: noon},
			"backwards":   {Title: "Обед", Start: noon.Add(2 * time.Hour), End: noon.Add(time.Hour)},
			"two weeks":   {Title: "Обед", Start: noon.Add(time.Hour), End: noon.AddDate(0, 0, 14)},
			"far away":    {Title: "Обед", Start: noon.AddDate(10, 0, 0)},
		} {
			if _, err := r.PlanCreate(t.Context(), event); code(err) != proto.BadRequest {
				t.Errorf("%s: %v", name, err)
			}
		}
		if _, err := r.PlanCreate(t.Context(), proto.Event{Title: "Сейчас", Start: noon}); err != nil {
			t.Errorf("right now: %v", err)
		}
	})
}

func TestFailedChangesAreToldApart(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.sync(t.Context())
		plan := func() core.Draft {
			draft, err := r.PlanCreate(t.Context(), proto.Event{Title: "Обед", Start: r.tuesday("13:00")})
			if err != nil {
				t.Fatal(err)
			}
			return draft
		}
		draft := plan()
		r.google.refuses = true
		if _, err := r.confirm(draft); code(err) != proto.Denied {
			t.Errorf("refused: %v", err)
		}
		draft = plan()
		r.google.down = errors.New("the connection broke")
		if _, err := r.confirm(draft); code(err) != proto.Unavailable || !strings.Contains(err.Error(), "Проверьте календарь") {
			t.Errorf("unknown end: %v", err)
		}
		want(t, "agenda", r.titles(), []string(nil))
	})
}

func TestDeleteAndDecline(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.events["primary"] = []object{
			mine("standup_1", "Планёрка", "2000-01-04T15:00:00+03:00", "2000-01-04T15:15:00+03:00", object{"recurring_event_id": "standup", "my_response_status": "accepted"}),
			mine("review", "Обзор", "2000-01-04T16:00:00+03:00", "2000-01-04T17:00:00+03:00", object{"my_response_status": "accepted", "organizer": object{"is_self": false}}),
			mine("locked", "Чужое", "2000-01-04T18:00:00+03:00", "2000-01-04T19:00:00+03:00", object{"organizer": object{"is_self": false}}),
		}
		r.google.guests = map[string][]object{"standup_1": {{"email": "lena@example.com", "display_name": "Лена", "response_status": "accepted"}}}
		r.sync(t.Context())

		outcome, err := r.act("standup_1", "delete")
		if err != nil || outcome.Plan == nil {
			t.Fatalf("%+v %v", outcome, err)
		}
		want(t, "plan", []string{outcome.Plan.Title, outcome.Plan.Text, outcome.Plan.Detail, outcome.Plan.Confirm}, []string{"Удалить событие", "Планёрка",
			"сегодня, вт 4 янв, 15:00–15:15\nТолько этот раз, остальные повторы останутся.\nГости получат отмену: Лена", "tap"})
		if _, err := r.plans.Run(t.Context(), outcome.Plan.ID, ""); err != nil {
			t.Fatal(err)
		}
		want(t, "request", r.google.took("delete_event"), []object{{"event_id": "standup_1", "calendar_id": "primary", "notify": true}})

		outcome, err = r.act("review", "delete")
		if err != nil || outcome.Plan.Title != "Отказаться от приглашения" {
			t.Fatalf("%+v %v", outcome, err)
		}
		if _, err := r.plans.Run(t.Context(), outcome.Plan.ID, ""); err != nil {
			t.Fatal(err)
		}
		want(t, "answer", r.google.took("respond_event"), []object{{"event_id": "review", "calendar_id": "primary", "response_status": "declined", "notify": true}})
		want(t, "agenda", r.titles(), []string{"Чужое"})

		if _, err := r.act("locked", "delete"); code(err) != proto.Denied {
			t.Errorf("deleted somebody else's: %v", err)
		}
		if _, err := r.act("review", "delete"); code(err) != proto.NotFound {
			t.Errorf("deleted twice: %v", err)
		}
		if _, err := r.act("locked", "explode"); code(err) != proto.BadRequest {
			t.Errorf("unknown action: %v", err)
		}
	})
}

func TestBareAnswers(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.bare = true
		r.google.events["primary"] = []object{mine("call", "Созвон", "2000-01-04T15:00:00+03:00", "2000-01-04T16:00:00+03:00", nil)}
		r.sync(t.Context())
		r.tapTool("event_create", `{"title":"Обед","start":"2000-01-04T13:00"}`)
		r.tapTool("event_move", `{"id":"call","start":"2000-01-04T17:00"}`)
		want(t, "agenda", r.titles(), []string{"Обед", "Созвон"})
		r.tapTool("event_delete", `{"id":"call"}`)
		want(t, "agenda", r.titles(), []string{"Обед"})
	})
}

func TestLate(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.events["primary"] = []object{
			mine("call", "Созвон", "2000-01-04T12:30:00+03:00", "2000-01-04T13:30:00+03:00", object{"my_response_status": "accepted"}),
			mine("short", "Планёрка", "2000-01-04T12:40:00+03:00", "2000-01-04T12:55:00+03:00", nil),
			mine("review", "Обзор", "2000-01-04T12:30:00+03:00", "2000-01-04T13:15:00+03:00", object{"my_response_status": "accepted", "organizer": object{"is_self": false}}),
			mine("over", "Завтрак", "2000-01-04T09:00:00+03:00", "2000-01-04T10:00:00+03:00", nil),
			mine("day", "Праздник", "2000-01-04", "2000-01-05", nil),
		}
		r.google.guests = map[string][]object{"call": {{"email": "lena@example.com", "display_name": "Лена", "response_status": "accepted"}}}
		r.sync(t.Context())
		detail := func(id string) (proto.Outcome, string) {
			t.Helper()
			outcome, err := r.act(id, "late")
			if err != nil {
				t.Fatal(err)
			}
			return outcome, outcome.Plan.Title + "\n" + outcome.Plan.Detail
		}
		outcome, text := detail("call")
		want(t, "mine", text, "Сдвинуть начало\nБыло: сегодня, вт 4 янв, 12:30–13:30\nСтанет: сегодня, вт 4 янв, 12:40–13:30\n"+
			"Гости получат новое время: Лена\nВ это время уже есть: Обзор, 12:30–13:15")
		if _, err := r.plans.Run(t.Context(), outcome.Plan.ID, ""); err != nil {
			t.Fatal(err)
		}
		want(t, "request", r.google.took("update_event"), []object{{"event_id": "call", "calendar_id": "primary", "notify": true,
			"start_time": "2000-01-04T12:40:00+03:00", "end_time": "2000-01-04T13:30:00+03:00", "timezone_str": "Europe/Moscow"}})
		_, text = detail("short")
		if !strings.Contains(text, "Станет: сегодня, вт 4 янв, 12:50–13:05") {
			t.Errorf("a short one keeps its length: %s", text)
		}
		outcome, text = detail("review")
		want(t, "somebody else's", outcome.Plan.Text+"\n"+text, "Опоздаю на 10 минут.\nПредупредить об опоздании\nОбзор\nсегодня, вт 4 янв, 12:30–13:15\n"+
			"Организатор получит это с ответом на приглашение.")
		if _, err := r.plans.Run(t.Context(), outcome.Plan.ID, ""); err != nil {
			t.Fatal(err)
		}
		want(t, "answer", r.google.took("respond_event"), []object{{"event_id": "review", "calendar_id": "primary", "response_status": "accepted",
			"reason": "Опоздаю на 10 минут.", "notify": true}})
		time.Sleep(47 * time.Minute) // the call has begun without the owner
		if _, text = detail("call"); !strings.Contains(text, "Станет: сегодня, вт 4 янв, 13:00–13:30") {
			t.Errorf("after the start: %s", text)
		}
		for _, id := range []string{"over", "day"} {
			if _, err := r.act(id, "late"); code(err) != proto.BadRequest {
				t.Errorf("%s: %v", id, err)
			}
		}
	})
}

// The organiser may let the guests edit an event; it still is not the owner's.
func TestSomebodyElsesMeetingStaysWhereItIs(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		theirs := object{"organizer": object{"is_self": false}, "guests_can_modify": true, "my_response_status": "accepted"}
		r.google.calendars = []object{{"id": "team", "selected": true, "access_role": "writer", "summary": "Команда"}}
		r.google.events["primary"] = []object{mine("review", "Обзор", "2000-01-04T15:00:00+03:00", "2000-01-04T16:00:00+03:00", theirs)}
		r.google.events["team"] = []object{mine("sync", "Сверка", "2000-01-04T17:00:00+03:00", "2000-01-04T18:00:00+03:00", theirs)}
		r.google.guests = map[string][]object{"review": {{"email": "ivan@example.com", "response_status": "accepted"}}}
		r.sync(t.Context())
		for action, title := range map[string]string{"late": "Предупредить об опоздании", "delete": "Отказаться от приглашения"} {
			outcome, err := r.act("review", action)
			if err != nil || outcome.Plan.Title != title {
				t.Errorf("%s: %+v %v", action, outcome.Plan, err)
			}
			// Nobody has invited the owner to an event of a shared calendar.
			if _, err := r.act("sync", action); code(err) != proto.Denied {
				t.Errorf("%s in a shared calendar: %v", action, err)
			}
		}
		// Asked for in words, a new time is fine: the guests may do that.
		if result := r.tool("event_move", `{"id":"review","start":"2000-01-04T16:00"}`); result.Draft == nil || !strings.Contains(result.Text, "Гости получат новое время: ivan@example.com") {
			t.Errorf("%+v", result)
		}

		// The phone does not say who organises a meeting.
		r.Connector = nil
		if _, err := r.db.DB().Exec("DELETE FROM kv"); err != nil {
			t.Fatal(err)
		}
		meeting := proto.Event{ID: "7", Title: "Обзор", Start: r.tuesday("15:00"), End: r.tuesday("16:00"), CanEdit: true, People: []string{"Лена"}}
		alone := meeting
		alone.ID, alone.Title, alone.People = "8", "Спорт", nil
		if err := r.bus.Do(t.Context(), proto.RolePhone, "phone.calendar", proto.PhoneCalendar{Events: []proto.Event{meeting, alone}}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := r.act("7", "late"); code(err) != proto.Denied {
			t.Errorf("late through the phone: %v", err)
		}
		if outcome, err := r.act("8", "late"); err != nil || outcome.Plan.Title != "Сдвинуть начало" {
			t.Errorf("alone: %+v %v", outcome, err)
		}
		if outcome, err := r.act("7", "delete"); err != nil || !strings.HasSuffix(outcome.Plan.Detail, "Гости могут об этом не узнать: Лена") {
			t.Errorf("delete through the phone: %+v %v", outcome, err)
		}
	})
}

func TestPlanSaysWhetherGuestsAreTold(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.events["primary"] = []object{
			mine("silent", "Встреча", "2000-01-04T15:00:00+03:00", "2000-01-04T16:00:00+03:00", nil), // Google names no answer of the owner
			mine("alone", "Спорт", "2000-01-04T17:00:00+03:00", "2000-01-04T18:00:00+03:00", nil),
		}
		r.google.guests = map[string][]object{"silent": {{"email": "ivan@example.com", "response_status": "accepted"}}}
		r.sync(t.Context())
		last := func(id string) string {
			t.Helper()
			outcome, err := r.act(id, "delete")
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(outcome.Plan.Detail, "\n")
			return lines[len(lines)-1]
		}
		want(t, "with guests", last("silent"), "Гости получат отмену: ivan@example.com")
		want(t, "without", last("alone"), "сегодня, вт 4 янв, 17:00–18:00")
		r.google.down = errors.New("no network")
		want(t, "unknown", last("silent"), "Гости неизвестны. Если они есть, Google им сообщит.")
		r.google.down = nil
		r.tapTool("event_delete", `{"id":"silent"}`)
		want(t, "request", r.google.took("delete_event"), []object{{"event_id": "silent", "calendar_id": "primary", "notify": true}})
	})
}

func TestMeetingThatGoesOnMayEndLater(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.events["primary"] = []object{mine("call", "Созвон", "2000-01-04T11:30:00+03:00", "2000-01-04T12:30:00+03:00", nil)}
		r.sync(t.Context())
		if result := r.tool("event_move", `{"id":"call","start":"2000-01-04T11:30","end":"2000-01-04T13:00"}`); result.Draft == nil || !strings.Contains(result.Text, "Станет: сегодня, вт 4 янв, 11:30–13:00") {
			t.Errorf("%+v", result)
		}
		for _, args := range []string{`{"id":"call","start":"2000-01-04T11:30","end":"2000-01-04T11:50"}`, `{"id":"call","start":"2000-01-04T11:00","end":"2000-01-04T13:00"}`} {
			if result := r.tool("event_move", args); result.Draft != nil || !strings.Contains(result.Text, "уже прошло") {
				t.Errorf("%s: %+v", args, result)
			}
		}
	})
}

func TestRoute(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.events["primary"] = []object{
			mine("lunch", "Обед", "2000-01-04T14:00:00+03:00", "2000-01-04T15:00:00+03:00", object{"location": "Невский 1/2"}),
			mine("call", "Созвон", "2000-01-04T16:00:00+03:00", "2000-01-04T17:00:00+03:00", nil),
		}
		r.sync(t.Context())
		if outcome, err := r.act("lunch", "route"); err != nil || outcome.Open != "maps/to/Невский 1/2" {
			t.Errorf("%+v %v", outcome, err)
		}
		if _, err := r.act("call", "route"); code(err) != proto.BadRequest {
			t.Errorf("a route to nowhere: %v", err)
		}
	})
}

func TestChangesThroughThePhone(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.Connector = nil
		event := proto.Event{ID: "7", Title: "Стоматолог", Start: r.tuesday("15:00"), End: r.tuesday("16:00"), CanEdit: true, People: []string{"Лена"}}
		if err := r.bus.Do(t.Context(), proto.RolePhone, "phone.calendar", proto.PhoneCalendar{Events: []proto.Event{event}}, nil); err != nil {
			t.Fatal(err)
		}
		draft, err := r.PlanCreate(t.Context(), proto.Event{Title: "Обед", Start: r.tuesday("13:00"), People: []string{"lena@example.com"}})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(draft.Plan.Detail, "Без приглашения: lena@example.com") {
			t.Errorf("the phone invites nobody: %s", draft.Plan.Detail)
		}
		if _, err := r.confirm(draft); code(err) != proto.PhoneOffline {
			t.Errorf("without the phone: %v", err)
		}

		var ops []string
		r.bus.Answer = func(role proto.Role, op string, body any) (any, error) {
			text, _ := json.Marshal(body)
			var sent struct {
				ID    string
				Event proto.Event
			}
			_ = json.Unmarshal(text, &sent)
			ops = append(ops, op+" "+sent.ID+sent.Event.ID+" "+sent.Event.Title+" "+sent.Event.Start.Format("15:04"))
			return proto.ItemID{ID: "11"}, nil
		}
		if _, err := r.confirm(draft); err != nil {
			t.Fatal(err)
		}
		r.tapTool("event_move", `{"id":"7","start":"2000-01-04T17:00"}`)
		r.tapTool("event_delete", `{"id":"11"}`)
		want(t, "asked", ops, []string{"phone.event.create  Обед 13:00", "phone.event.update 7 Стоматолог 17:00", "phone.event.delete 11  00:00"})
		want(t, "agenda", r.titles(), []string{"Стоматолог"})
	})
}

// tapTool lets the assistant prepare something and confirms it.
func (r *rig) tapTool(name, args string) {
	r.t.Helper()
	result := r.tool(name, args)
	if result.Draft == nil {
		r.t.Fatalf("%s %s: %s", name, args, result.Text)
	}
	if _, err := r.confirm(*result.Draft); err != nil {
		r.t.Fatal(err)
	}
}

func TestListTool(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		if text := r.tool("agenda_list", "").Text; !strings.HasPrefix(text, "Календарь не подключён") {
			t.Error(text)
		}
		r.google.events["primary"] = []object{
			mine("call", "Созвон\nпо релизу", "2000-01-04T15:00:00+03:00", "2000-01-04T16:00:00+03:00", object{"my_response_status": "accepted"}),
			mine("next", "Обзор", "2000-01-04T16:00:00+03:00", "2000-01-04T17:00:00+03:00", nil),
			mine("trip", "Поездка", "2000-01-06", "2000-01-09", object{"location": "Казань"}),
		}
		r.google.guests = map[string][]object{"call": {{"email": "lena@example.com", "display_name": "Лена", "response_status": "accepted"}}}
		r.sync(t.Context())
		want(t, "week", r.tool("agenda_list", "{}").Text, `It is Tuesday 2000-01-04 12:00 +03:00. The owner is free until 15:00.
Events from Tue 2000-01-04 to Mon 2000-01-10:
Tue 2000-01-04 15:00-16:00 | Созвон по релизу | id call | with Лена <lena@example.com>
Tue 2000-01-04 16:00-17:00 | Обзор | id next
Thu 2000-01-06 all day until Sat 2000-01-08 | Поездка | id trip | at Казань
`)
		if text := r.tool("agenda_list", `{"from":"2000-01-05"}`).Text; !strings.HasSuffix(text, "Events from Wed 2000-01-05 to Wed 2000-01-05:\nnone\n") {
			t.Error(text)
		}
		time.Sleep(3*time.Hour + 30*time.Minute)
		if text := r.tool("agenda_list", "").Text; !strings.Contains(text, "The owner is busy until 17:00, then free.") {
			t.Error(text)
		}
		for args, words := range map[string]string{
			`{"from":"tomorrow"}`:                     "is not an ISO 8601 time",
			`{"from":"2000-01-05","to":"2000-01-04"}`: "must be in order",
			`{"from":"2000-01-05","to":"2003-01-04"}`: "at most a year",
			`{"from":5}`: "not valid",
		} {
			if text := r.tool("agenda_list", args).Text; !strings.Contains(text, words) {
				t.Errorf("%s: %s", args, text)
			}
		}

		// Other days and words are looked up in Google, and may be changed then.
		r.google.took("search_events")
		r.google.set(func() {
			r.google.events["primary"] = []object{mine("far", "Концерт", "2000-05-01T19:00:00+04:00", "2000-05-01T22:00:00+04:00", nil)}
		})
		if text := r.tool("agenda_list", `{"from":"2000-01-04","to":"2000-06-30","query":"концерт"}`).Text; !strings.Contains(text, "Mon 2000-05-01 19:00-22:00 | Концерт | id far") {
			t.Error(text)
		}
		want(t, "asked", r.google.took("search_events")[0]["query"], "концерт")
		if result := r.tool("event_move", `{"id":"far","start":"2000-05-02T19:00"}`); result.Draft == nil || !strings.Contains(result.Text, "вт 2 мая, 19:00–22:00") {
			t.Errorf("%+v", result)
		}
		r.tool("agenda_list", `{"from":"2000-03-01"}`) // does not forget the first search
		r.tapTool("event_delete", `{"id":"far"}`)
		if result := r.tool("event_delete", `{"id":"far"}`); result.Draft != nil || !strings.Contains(result.Text, "больше нет") {
			t.Errorf("deleted twice: %+v", result)
		}
		r.google.down = errors.New("no network")
		if text := r.tool("agenda_list", `{"from":"2000-05-01"}`).Text; !strings.Contains(text, "не отвечает") {
			t.Error(text)
		}
	})
}

func TestChangeTools(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.google.events["primary"] = []object{
			mine("standup_1", "Планёрка", "2000-01-05T10:00:00+03:00", "2000-01-05T10:15:00+03:00", object{"recurring_event_id": "standup"}),
			mine("trip", "Поездка", "2000-01-06", "2000-01-08", nil),
			mine("review", "Обзор", "2000-01-05T16:00:00+03:00", "2000-01-05T17:00:00+03:00", object{"my_response_status": "accepted", "organizer": object{"is_self": false}}),
		}
		r.sync(t.Context())
		result := r.tool("event_create", `{"title":"Обед","start":"2000-01-05T13:00","people":["lena@example.com"],"place":"Кафе"}`)
		if result.Draft == nil || !strings.HasPrefix(result.Text, "Prepared, not done yet") || !strings.Contains(result.Text, "завтра, ср 5 янв, 13:00–14:00\nКафе\nПриглашения: lena@example.com") {
			t.Errorf("%+v", result)
		}
		if result := r.tool("event_create", `{"title":"Дача","start":"2000-01-07","end":"2000-01-09"}`); !strings.Contains(result.Text, "пт 7 янв – вс 9 янв") {
			t.Error(result.Text)
		}
		for _, c := range []struct{ tool, args, words string }{
			{"event_create", `{"title":"Обед","start":"завтра в час"}`, "is not an ISO 8601 time"},
			{"event_create", `{"title":"Обед","start":"2000-01-05T13:00:00Z"}`, "not in the owner's zone, which is +03:00"},
			{"event_create", `{"title":"Обед","start":"2000-01-05T13:00","end":"2000-01-05"}`, "both be times"},
			{"event_create", `{"title":"Обед","start":"1999-01-05T13:00"}`, "Это время уже прошло"},
			{"event_create", `[]`, "not valid"},
			{"event_move", `{"id":"nothing","start":"2000-01-05T13:00"}`, "больше нет"},
			{"event_move", `{"id":"review","start":"2000-01-05T13:00"}`, "только организатор"},
			{"event_move", `{"id":"trip","start":"2000-01-05T13:00"}`, "an all-day event moves to a day"},
			{"event_delete", `{}`, "больше нет"},
		} {
			result := r.tool(c.tool, c.args)
			if result.Draft != nil || !strings.Contains(result.Text, c.words) || !strings.Contains(result.Text, "It is Tuesday 2000-01-04 12:00") {
				t.Errorf("%s %s: %s", c.tool, c.args, result.Text)
			}
		}
		r.tapTool("event_move", `{"id":"standup_1","start":"2000-01-05T11:00"}`)
		r.tapTool("event_move", `{"id":"trip","start":"2000-01-10"}`)
		want(t, "requests", r.google.took("update_event"), []object{
			{"event_id": "standup_1", "calendar_id": "primary", "notify": true, "update_scope": "this_instance", "timezone_str": "Europe/Moscow",
				"start_time": "2000-01-05T11:00:00+03:00", "end_time": "2000-01-05T11:15:00+03:00"},
			{"event_id": "trip", "calendar_id": "primary", "notify": true, "timezone_str": "Europe/Moscow", "start_date": "2000-01-10", "end_date": "2000-01-12"},
		})

		// Between the plan and the tap somebody moves the event.
		stale := []core.ToolResult{
			r.tool("event_delete", `{"id":"standup_1"}`),
			r.tool("event_move", `{"id":"standup_1","start":"2000-01-05T18:00"}`),
		}
		r.google.events["primary"][0]["start"] = "2000-01-05T12:00:00+03:00"
		r.google.events["primary"][0]["end"] = "2000-01-05T12:15:00+03:00"
		r.sync(t.Context())
		for _, result := range stale {
			if _, err := r.confirm(*result.Draft); code(err) != proto.Conflict {
				t.Errorf("an old plan ran: %v", err)
			}
		}
		if changed := append(r.google.took("delete_event"), r.google.took("update_event")...); len(changed) != 0 {
			t.Errorf("changed %v", changed)
		}
		var names []string
		for _, tool := range r.Tools() {
			names = append(names, tool.Name)
			if !json.Valid(tool.Schema) {
				t.Errorf("%s: bad schema", tool.Name)
			}
		}
		if !slices.Equal(names, []string{"agenda_list", "event_create", "event_move", "event_delete"}) {
			t.Errorf("tools %v", names)
		}
	})
}

func TestCancelledSyncEndsAtOnce(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		waiting := make(chan struct{})
		r.Connector = connector(func(ctx context.Context) (json.RawMessage, error) {
			close(waiting)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		stop := r.start()
		<-waiting
		began := time.Now()
		stop()
		if took := time.Since(began); took != 0 {
			t.Errorf("stopping took %s", took)
		}
	})
}

type connector func(ctx context.Context) (json.RawMessage, error)

func (c connector) CallTool(ctx context.Context, _, _ string, _ any) (json.RawMessage, error) {
	return c(ctx)
}
