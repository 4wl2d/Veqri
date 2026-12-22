package calendar

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/module/when"
	"github.com/veqri/veqri/internal/phrase"
	"github.com/veqri/veqri/internal/proto"
)

// span is "завтра, ср 23 дек, 15:00–16:00".
func (m *Module) span(r record) string {
	now := m.now()
	start, end := r.times(now.Location())
	lang := m.lang()
	date := func(t time.Time) string {
		day, exact := when.Day(lang, t, now), when.Date(lang, t)
		if strings.HasPrefix(day, exact) {
			return day
		}
		return day + ", " + exact
	}
	if r.Day != "" {
		if last := end.AddDate(0, 0, -1); last.After(start) {
			return date(start) + " – " + date(last)
		}
		return date(start) + m.text(", весь день", ", all day")
	}
	if when.Midnight(start).Equal(when.Midnight(end)) || end.Sub(start) < 12*time.Hour {
		return fmt.Sprintf("%s, %s–%s", date(start), start.Format("15:04"), end.Format("15:04"))
	}
	return fmt.Sprintf("%s, %s – %s, %s", date(start), start.Format("15:04"), date(end), end.Format("15:04"))
}

func (m *Module) guests(r record) string {
	var names []string
	for _, g := range r.Guests {
		if !g.Declined {
			names = append(names, g.name())
		}
	}
	return strings.Join(names, ", ")
}

func lines(parts ...string) string {
	var filled []string
	for _, part := range parts {
		if part != "" {
			filled = append(filled, part)
		}
	}
	return strings.Join(filled, "\n")
}

// check refuses times that nobody means. An event that goes on may still end at
// another time, so was is the event before the change.
func (m *Module) check(r, was record) error {
	bad := func(ru, en string) error { return proto.Fail(proto.BadRequest, m.text(ru, en)) }
	now := m.now()
	start, end := r.times(now.Location())
	longest := 7 * 24 * time.Hour
	if r.Day != "" {
		longest = 62 * 24 * time.Hour
		now = when.Midnight(now)
	}
	switch {
	case !end.After(start):
		return bad("Конец события раньше начала. Назовите время ещё раз.", "The event ends before it starts. Say the time again.")
	case start.Before(now.Add(-5*time.Minute)) && !(r.Day == was.Day && r.Start.Equal(was.Start) && end.After(now)):
		return bad("Это время уже прошло: "+m.span(r)+". Назовите другое.", "That time is over: "+m.span(r)+". Name another one.")
	case end.Sub(start) > longest:
		return bad("Событие слишком длинное: "+m.span(r)+". Проверьте время.", "The event is too long: "+m.span(r)+". Check the time.")
	case start.After(now.AddDate(2, 0, 0)):
		return bad("До этого дня больше двух лет: "+m.span(r)+". Проверьте дату.", "That is more than two years away: "+m.span(r)+". Check the date.")
	}
	return nil
}

// meanwhile names another event at the same time.
func (m *Module) meanwhile(ctx context.Context, source string, r record) string {
	if !r.short() {
		return ""
	}
	others, err := m.between(ctx, source, r.Start, r.End)
	if err != nil {
		return ""
	}
	for _, other := range others {
		if other.ID != r.ID && other.Own && other.short() && other.End.After(r.Start) {
			start, end := other.times(m.Settings.Zone())
			return m.text("В это время уже есть: ", "At that time there is already: ") +
				fmt.Sprintf("%s, %s–%s", phrase.Short(m.title(other), 40), start.Format("15:04"), end.Format("15:04"))
		}
	}
	return ""
}

// written explains a failed change. Only an answer of Google itself proves that
// nothing happened.
func (m *Module) written(err error) error {
	if _, ok := refusal(err); ok {
		return err
	}
	m.Log.Warn("calendar change failed", "error", err)
	if errors.Is(err, errRefused) {
		return proto.Fail(proto.Denied, m.text("Google не принял изменение. Попробуйте в приложении календаря.",
			"Google did not accept the change. Try it in the calendar app."))
	}
	m.syncSoon()
	return proto.Fail(proto.Unavailable, m.text("Google не подтвердил изменение. Проверьте календарь, прежде чем повторять.",
		"Google did not confirm the change. Check the calendar before you repeat it."))
}

func (m *Module) noCalendar() error {
	return proto.Fail(proto.Unavailable, m.text("Календарь не подключён. Подключите Google Календарь в ChatGPT или откройте VEQRI на телефоне.",
		"No calendar is connected. Connect Google Calendar in ChatGPT or open VEQRI on the phone."))
}

// done is what the owner sees after a change.
func (m *Module) done(title string, r record) proto.Outcome {
	return proto.Outcome{Receipt: &proto.Receipt{
		Title: title, Detail: m.title(r) + "\n" + m.span(r), Open: &proto.Link{Screen: proto.ScreenCalendar, ID: r.ID},
	}}
}

func (m *Module) draft(title, text, detail string, run func(ctx context.Context) (proto.Outcome, error)) core.Draft {
	return core.Draft{
		Plan: proto.Plan{Title: title, Text: text, Detail: detail, Confirm: "tap"},
		Run:  func(ctx context.Context, _ string) (proto.Outcome, error) { return run(ctx) },
	}
}

// PlanCreate prepares a new event. People with an address are invited.
func (m *Module) PlanCreate(ctx context.Context, event proto.Event) (core.Draft, error) {
	source, _, err := m.source(ctx)
	if err != nil {
		return core.Draft{}, err
	}
	if source == none {
		return core.Draft{}, m.noCalendar()
	}
	if strings.TrimSpace(event.Title) == "" {
		return core.Draft{}, proto.Fail(proto.BadRequest, m.text("У события нет названия. Скажите, что это.", "The event has no title. Say what it is."))
	}
	if event.Start.IsZero() {
		return core.Draft{}, proto.Fail(proto.BadRequest, m.text("Не названо время события.", "The time of the event is missing."))
	}
	if event.End.IsZero() {
		event.End = event.Start.Add(time.Hour)
	}
	event.CanEdit, event.ID, event.Calendar = true, "", ""
	r := fromEvent(event, m.Settings.Zone())
	r.Guests = nil
	var emails, uninvited []string
	for _, person := range event.People {
		known, err := mail.ParseAddress(person)
		if err != nil || source == phone {
			uninvited = append(uninvited, oneLine(person))
			continue
		}
		emails = append(emails, known.Address)
		r.Guests = append(r.Guests, guest{Name: known.Name, Email: known.Address})
	}
	if err := m.check(r, record{}); err != nil {
		return core.Draft{}, err
	}
	meet := len(emails) > 0 && r.Place == "" && r.Join == "" && r.Day == ""
	var invited, named, link, notes string
	if len(emails) > 0 {
		// The address decides who gets the invitation, so it is shown in full.
		invited = m.text("Приглашения: ", "Invitations: ") + strings.Join(emails, ", ")
	}
	if len(uninvited) > 0 {
		named = m.text("Без приглашения: ", "Without an invitation: ") + strings.Join(uninvited, ", ")
	}
	if meet {
		link = m.text("Google Meet: ссылка добавится", "Google Meet: a link will be added")
	} else if r.Join != "" {
		link = m.text("Ссылка: ", "Link: ") + r.Join
	}
	if r.Notes != "" {
		notes = m.text("Описание: ", "Notes: ") + r.Notes // guests read it too
	}
	detail := lines(m.span(r), r.Place, invited, named, link, m.meanwhile(ctx, source, r), notes)
	return m.draft(m.text("Новое событие", "New event"), r.Title, detail, func(ctx context.Context) (proto.Outcome, error) {
		created, err := m.create(ctx, source, r, emails, meet)
		if err != nil {
			return proto.Outcome{}, m.written(err)
		}
		m.apply(ctx, source, created, false)
		return m.done(m.text("Событие создано", "Event created"), created), nil
	}), nil
}

func (m *Module) create(ctx context.Context, source string, r record, emails []string, meet bool) (record, error) {
	if source == phone {
		var answer proto.ItemID
		if err := m.Bus.Call(ctx, proto.RolePhone, "phone.event.create", proto.PhoneEvent{Event: m.event(r, m.now())}, &answer); err != nil {
			return r, err
		}
		r.ID = answer.ID
		return r, nil
	}
	location := r.Place
	if location == "" {
		location = r.Join
	}
	args := map[string]any{
		"title": r.Title, "attendees": append([]string{}, emails...), "calendar_id": "primary",
		"add_google_meet": meet, "notify": len(emails) > 0, "self_attendance": "omit",
	}
	if len(emails) > 0 {
		args["self_attendance"] = "accepted"
	}
	if location != "" {
		args["location"] = location
	}
	if notes := r.Notes; notes != "" || r.Join != "" {
		if location != r.Join && !strings.Contains(notes, r.Join) {
			notes = lines(notes, r.Join)
		}
		args["description"] = notes
	}
	m.setTimes(args, r)
	var answer struct {
		ID      string `json:"id"`
		Hangout string `json:"hangout_link"`
	}
	if err := m.call(ctx, "create_event", args, &answer); err != nil {
		return r, err
	}
	if answer.ID == "" {
		return r, errors.New("create_event: no id")
	}
	r.ID, r.CalendarID = answer.ID, "primary"
	if r.Join == "" {
		r.Join = answer.Hangout
	}
	return r, nil
}

func (m *Module) setTimes(args map[string]any, r record) {
	m.nameZone(args)
	if r.Day != "" {
		args["start_date"], args["end_date"] = r.Day, r.Until
		return
	}
	start, end := r.times(m.Settings.Zone())
	args["start_time"], args["end_time"] = start.Format(time.RFC3339), end.Format(time.RFC3339)
}

// notYours refuses to touch what belongs to others.
func (m *Module) notYours() error {
	return proto.Fail(proto.Denied, m.text("Это событие может изменить только организатор.", "Only the organiser can change this event."))
}

// planMove prepares new times. The event must still be as it was shown.
func (m *Module) planMove(ctx context.Context, r record, source string, to record, title string) (core.Draft, error) {
	if !r.CanEdit {
		return core.Draft{}, m.notYours()
	}
	if err := m.check(to, r); err != nil {
		return core.Draft{}, err
	}
	detail := lines(
		m.text("Было: ", "Was: ")+m.span(r),
		m.text("Станет: ", "Will be: ")+m.span(to),
		m.onlyThis(r),
		m.told(ctx, source, r, m.text("Гости получат новое время: ", "Guests will get the new time: ")),
		m.meanwhile(ctx, source, to),
	)
	return m.draft(title, m.title(r), detail, func(ctx context.Context) (proto.Outcome, error) {
		if err := m.unchanged(ctx, r); err != nil {
			return proto.Outcome{}, err
		}
		if err := m.move(ctx, source, to); err != nil {
			return proto.Outcome{}, m.written(err)
		}
		m.apply(ctx, source, to, false)
		return m.done(m.text("Событие перенесено", "Event moved"), to), nil
	}), nil
}

func (m *Module) move(ctx context.Context, source string, to record) error {
	if source == phone {
		return m.Bus.Call(ctx, proto.RolePhone, "phone.event.update", proto.PhoneEvent{Event: m.event(to, m.now())}, nil)
	}
	args := map[string]any{"event_id": to.ID, "calendar_id": to.CalendarID, "notify": true}
	if to.Series {
		args["update_scope"] = "this_instance"
	}
	m.setTimes(args, to)
	return m.call(ctx, "update_event", args, nil)
}

func (m *Module) onlyThis(r record) string {
	if !r.Series {
		return ""
	}
	return m.text("Только этот раз, остальные повторы останутся.", "Only this time, the other repeats stay.")
}

// told says who hears about a change. Google tells every guest. Guests that no
// sync has read are asked for now; readGuests clears the etag without an answer.
func (m *Module) told(ctx context.Context, source string, r record, says string) string {
	if source == phone {
		says = m.text("Гости могут об этом не узнать: ", "The guests may not hear about it: ")
	} else if r.Etag == "" {
		ctx, cancel := context.WithTimeout(ctx, guestLimit)
		defer cancel()
		r.Guests, r.Etag = nil, "asked"
		m.readGuests(ctx, googleCalendar{ID: r.CalendarID}, []*record{&r})
		if r.Etag == "" {
			return m.text("Гости неизвестны. Если они есть, Google им сообщит.", "The guests are not known. If there are any, Google will tell them.")
		}
	}
	if m.guests(r) == "" {
		return ""
	}
	return says + m.guests(r)
}

// unchanged makes sure that the plan still speaks about the same event.
func (m *Module) unchanged(ctx context.Context, r record) error {
	now, _, err := m.find(ctx, r.ID)
	if err != nil {
		return err
	}
	if !now.Start.Equal(r.Start) || !now.End.Equal(r.End) || now.Day != r.Day || now.Until != r.Until {
		return proto.Fail(proto.Conflict, m.text("Событие уже изменилось: ", "The event has changed: ")+m.span(now)+
			m.text(". Скажите ещё раз.", ". Say it again."))
	}
	return nil
}

func (m *Module) planDelete(ctx context.Context, r record, source string) (core.Draft, error) {
	title, sure := m.text("Удалить событие", "Delete the event"), m.text("Событие удалено", "Event deleted")
	var told string
	remove := func(ctx context.Context) error {
		if source == phone {
			return m.Bus.Call(ctx, proto.RolePhone, "phone.event.delete", proto.ItemID{ID: r.ID}, nil)
		}
		return m.call(ctx, "delete_event", map[string]any{"event_id": r.ID, "calendar_id": r.CalendarID, "notify": true}, nil)
	}
	if r.Invited {
		// An invitation is not the owner's to delete; declining takes it out of the agenda.
		title, sure = m.text("Отказаться от приглашения", "Decline the invitation"), m.text("Вы отказались", "Declined")
		told = m.text("Организатор получит отказ.", "The organiser will be told.")
		remove = func(ctx context.Context) error { return m.respond(ctx, r, "declined", "") }
	} else if r.Foreign || !r.CanEdit {
		return core.Draft{}, m.notYours()
	} else {
		told = m.told(ctx, source, r, m.text("Гости получат отмену: ", "Guests will be told: "))
	}
	detail := lines(m.span(r), r.Place, m.onlyThis(r), told)
	return m.draft(title, m.title(r), detail, func(ctx context.Context) (proto.Outcome, error) {
		if err := m.unchanged(ctx, r); err != nil {
			return proto.Outcome{}, err
		}
		if err := remove(ctx); err != nil {
			return proto.Outcome{}, m.written(err)
		}
		m.apply(ctx, source, r, true)
		outcome := m.done(sure, r)
		outcome.Receipt.Open = &proto.Link{Screen: proto.ScreenCalendar}
		return outcome, nil
	}), nil
}

func (m *Module) respond(ctx context.Context, r record, status, reason string) error {
	args := map[string]any{"event_id": r.ID, "calendar_id": r.CalendarID, "response_status": status, "notify": true}
	if reason != "" {
		args["reason"] = reason
	}
	return m.call(ctx, "respond_event", args, nil)
}

// planLate moves the owner's own event by ten minutes. It never moves somebody
// else's: it answers the invitation with a word about being late, or says that
// it cannot. The phone does not know who organises an event with guests.
func (m *Module) planLate(ctx context.Context, r record, source string) (core.Draft, error) {
	now := m.now()
	switch {
	case r.Day != "":
		return core.Draft{}, proto.Fail(proto.BadRequest, m.text("Это событие на весь день.", "This event takes the whole day."))
	case !r.End.After(now):
		return core.Draft{}, proto.Fail(proto.BadRequest, m.text("Это событие уже закончилось.", "This event is over."))
	}
	if r.Invited {
		note := m.text("Опоздаю на 10 минут.", "I will be 10 minutes late.")
		return m.draft(m.text("Предупредить об опоздании", "Say you are late"), note,
			lines(m.title(r), m.span(r), m.text("Организатор получит это с ответом на приглашение.", "The organiser gets this with your reply to the invitation.")),
			func(ctx context.Context) (proto.Outcome, error) {
				if err := m.respond(ctx, r, "accepted", note); err != nil {
					return proto.Outcome{}, m.written(err)
				}
				return m.done(m.text("Ответ отправлен", "Reply sent"), r), nil
			}), nil
	}
	if r.Foreign || source == phone && m.guests(r) != "" {
		return core.Draft{}, proto.Fail(proto.Denied, m.text("Предупредить об опоздании отсюда нельзя. Напишите участникам сами.",
			"I cannot tell the others from here. Write to them yourself."))
	}
	to := r
	// Ten minutes from the start, or from the next five-minute mark when it has begun.
	to.Start = r.Start.Add(10 * time.Minute)
	if now.After(r.Start) {
		to.Start = now.Add(5*time.Minute - 1).Truncate(5 * time.Minute).Add(10 * time.Minute).UTC()
	}
	if to.End.Sub(to.Start) < 15*time.Minute {
		to.End = to.Start.Add(r.End.Sub(r.Start))
	}
	return m.planMove(ctx, r, source, to, m.text("Сдвинуть начало", "Start later"))
}
