package phone

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

// fakeBus plays the hub with one phone. Unused methods panic through the nil
// interface.
type fakeBus struct {
	core.Bus

	mu       sync.Mutex
	handlers map[string]core.Handler
	presence func(core.Client, bool)
	online   bool
	calls    []string // op and body
	changed  []string
	answer   func(ctx context.Context, op string) error
}

func (b *fakeBus) Handle(op string, h core.Handler) {
	if b.handlers == nil {
		b.handlers = map[string]core.Handler{}
	}
	b.handlers[op] = h
}
func (b *fakeBus) OnPresence(fn func(core.Client, bool)) { b.presence = fn }

func (b *fakeBus) Changed(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.changed = append(b.changed, name)
}

func (b *fakeBus) Online(role proto.Role) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return role == proto.RolePhone && b.online
}

func (b *fakeBus) Call(ctx context.Context, role proto.Role, op string, body, _ any) error {
	if !b.Online(role) {
		return proto.Fail(proto.PhoneOffline, "offline")
	}
	text, _ := json.Marshal(body)
	b.mu.Lock()
	b.calls = append(b.calls, op+" "+string(text))
	answer := b.answer
	b.mu.Unlock()
	if answer != nil {
		return answer(ctx, op)
	}
	return nil
}

func (b *fakeBus) connect(online bool) {
	b.mu.Lock()
	b.online = online
	b.mu.Unlock()
	b.presence(core.Client{DeviceID: "phone", Role: proto.RolePhone}, online)
}

func (b *fakeBus) taken() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	calls := b.calls
	b.calls = nil
	return calls
}

type fakeSettings struct{ core.Settings }

func (fakeSettings) Get() proto.Settings  { return proto.Settings{Lang: proto.Russian} }
func (fakeSettings) Zone() *time.Location { return time.UTC }

type fakePlans struct {
	core.Plans
	draft core.Draft
}

func (p *fakePlans) Add(d core.Draft) proto.Plan {
	d.Plan.ID = "plan"
	p.draft = d
	return d.Plan
}

func setup(t *testing.T) (*Phone, *fakeBus, *fakePlans) {
	t.Helper()
	bus := &fakeBus{}
	p := New(bus, fakeSettings{}, slog.New(slog.DiscardHandler))
	bus.connect(true)
	return p, bus, &fakePlans{}
}

func (b *fakeBus) report(t *testing.T, op string, body any) {
	t.Helper()
	if err := b.send(proto.RolePhone, op, body); err != nil {
		t.Fatalf("%s: %v", op, err)
	}
}

func (b *fakeBus) send(role proto.Role, op string, body any) error {
	text, _ := json.Marshal(body)
	_, err := b.handlers[op](context.Background(), core.Client{Role: role}, text)
	return err
}

func note(key, app, title, text string, at time.Time, canReply bool) proto.PhoneNotification {
	return proto.PhoneNotification{Key: key, App: app, Package: "chat." + strings.ToLower(app), Title: title, Text: text, At: at, CanReply: canReply}
}

func code(err error) proto.Code {
	var fail *proto.Error
	if errors.As(err, &fail) {
		return fail.Code
	}
	return ""
}

func TestOnlyThePhoneReports(t *testing.T) {
	_, bus, _ := setup(t)
	for _, op := range []string{"phone.state", "phone.notifications", "phone.location"} {
		if got := code(bus.send(proto.RoleGlasses, op, struct{}{})); got != proto.Denied {
			t.Errorf("%s from the glasses: %q, want denied", op, got)
		}
		if got := code(bus.send(proto.RolePhone, op, "text")); got != proto.BadRequest {
			t.Errorf("%s with a wrong body: %q, want bad_request", op, got)
		}
	}
	if got := code(bus.send(proto.RolePhone, "phone.location", proto.Location{Lat: 91})); got != proto.BadRequest {
		t.Errorf("impossible position: %q", got)
	}
}

func TestHome(t *testing.T) {
	bus := &fakeBus{}
	p := New(bus, fakeSettings{}, slog.New(slog.DiscardHandler))
	var now proto.Now
	p.Home(t.Context(), &now)
	if now.Phone != nil {
		t.Fatalf("a phone nobody connected is shown: %+v", now.Phone)
	}
	bus.connect(true)
	battery := 82
	bus.report(t, "phone.state", proto.PhoneState{Battery: &battery, Charging: true})
	bus.connect(false)
	p.Home(t.Context(), &now)
	if now.Phone == nil || now.Phone.Online || *now.Phone.Battery != 82 || !now.Phone.Charging {
		t.Fatalf("phone = %+v, want offline with the last battery", now.Phone)
	}
}

func TestMessagesAreGrouped(t *testing.T) {
	p, bus, plans := setup(t)
	now := time.Now()
	group := note("4", "Chat", "Дача", "кто везёт дрова?", now.Add(-time.Minute), true)
	group.Person = "Лена"
	bus.report(t, "phone.notifications", proto.PhoneNotifications{Items: []proto.PhoneNotification{
		note("1", "Chat", "Лена", "привет", now.Add(-3*time.Minute), false),
		note("2", "Chat", "Лена", "ты где?", now, false),
		note("3", "Mail", "Лена", "отчёт", now.Add(-2*time.Minute), false),
		group,
		{Key: "5", App: "Система", Package: "com.android.systemui", Title: "Зарядка", Text: "Идёт зарядка", At: now},
		{Key: "6", App: "Chat", Package: "chat.chat", Title: "Пусто", At: now},
		{App: "Chat", Package: "chat.chat", Title: "Без ключа", Text: "текст", At: now},
	}})
	m := p.Messages(plans)
	view, err := m.View(t.Context(), "messages")
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, row := range view.Rows {
		rows = append(rows, row.Title+" | "+row.Meta)
	}
	want := []string{"Лена: ты где? | Chat · 2", "Дача (Лена): кто везёт дрова? | Chat", "Лена: отчёт | Mail"}
	if !slices.Equal(rows, want) {
		t.Fatalf("rows = %q, want %q", rows, want)
	}
	if badge := m.Info(t.Context()).Badge; badge != 3 {
		t.Errorf("badge = %d, want 3", badge)
	}
	one, err := m.View(t.Context(), view.Rows[0].Open)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(one.Body, "ты где?") || !strings.Contains(one.Body, "привет") || one.Talk != "" {
		t.Errorf("thread = %+v", one)
	}
	group.Person, group.Text = "Олег", "я везу"
	bus.report(t, "phone.notifications", proto.PhoneNotifications{Items: []proto.PhoneNotification{group}})
	if chat, err := m.View(t.Context(), view.Rows[1].Open); err != nil || chat.Title != "Дача (Олег)" {
		t.Errorf("an open group after another person wrote: %+v, %v", chat, err)
	}
}

func TestMessageWithoutReply(t *testing.T) {
	p, bus, plans := setup(t)
	bus.report(t, "phone.notifications", proto.PhoneNotifications{Items: []proto.PhoneNotification{
		note("3", "Mail", "Лена", "отчёт", time.Now(), false)}})
	m := p.Messages(plans)
	mail, _ := m.View(t.Context(), m.threads()[0].path())
	if len(mail.Actions) != 1 || mail.Actions[0].ID != "dismiss" || mail.Talk != "" {
		t.Errorf("a message without reply offers one: %+v", mail)
	}
}

func TestReplyIsSentOnceAfterTheTap(t *testing.T) {
	p, bus, plans := setup(t)
	bus.report(t, "phone.notifications", proto.PhoneNotifications{Items: []proto.PhoneNotification{
		note("k1", "Chat", "Лена", "ты где?", time.Now(), true)}})
	m := p.Messages(plans)
	id := m.threads()[0].id
	said, err := m.Talk(t.Context(), proto.VoiceContext{Path: "messages", Row: id}, "Ответь ей, что буду через десять минут")
	if err != nil {
		t.Fatal(err)
	}
	plan := said.Plan
	if plan.Confirm != "tap" || plan.Title != "Ответ → Лена" || plan.Detail != "Chat" || plan.Text != "Буду через десять минут" {
		t.Fatalf("plan = %+v", plan)
	}
	if calls := bus.taken(); len(calls) != 0 {
		t.Fatalf("sent before the tap: %v", calls)
	}
	if _, err := plans.draft.Run(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	want := []string{`phone.reply {"key":"k1","text":"Буду через десять минут"}`}
	if calls := bus.taken(); !slices.Equal(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	if _, err := plans.draft.Run(t.Context(), ""); code(err) != proto.NotFound {
		t.Fatalf("second run: %v, want not_found", err)
	}
}

func TestTwoPeopleOfOneName(t *testing.T) {
	p, bus, plans := setup(t)
	now := time.Now()
	bus.report(t, "phone.notifications", proto.PhoneNotifications{Items: []proto.PhoneNotification{
		note("work", "Chat", "Саша", "отчёт готов?", now.Add(-time.Minute), true), note("home", "Chat", "Саша", "купи хлеб", now, true)}})
	m := p.Messages(plans)
	threads := m.threads()
	if len(threads) != 2 {
		t.Fatalf("threads = %+v", threads)
	}
	if _, err := m.Talk(t.Context(), proto.VoiceContext{Path: "messages", Row: threads[1].id}, "почти готов"); err != nil {
		t.Fatal(err)
	}
	if _, err := plans.draft.Run(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if calls := bus.taken(); !slices.Equal(calls, []string{`phone.reply {"key":"work","text":"Почти готов"}`}) {
		t.Errorf("calls = %v", calls)
	}
	if left := m.threads(); len(left) != 1 || left[0].items[0].Key != "home" {
		t.Errorf("left = %+v", left)
	}
}

func TestReplyFailuresAreHonest(t *testing.T) {
	for _, c := range []struct {
		name  string
		spoil func(*testing.T, *fakeBus)
		code  proto.Code
		text  string
	}{
		{"phone away", func(_ *testing.T, b *fakeBus) { b.connect(false) }, proto.PhoneOffline, "не отправлен"},
		{"notification gone", func(t *testing.T, b *fakeBus) {
			b.report(t, "phone.notifications", proto.PhoneNotifications{})
		}, proto.NotFound, "не отправлен"},
		{"key reused for another chat", func(t *testing.T, b *fakeBus) {
			b.report(t, "phone.notifications", proto.PhoneNotifications{Items: []proto.PhoneNotification{
				note("k1", "Chat", "Олег", "привет", time.Now(), true)}})
		}, proto.NotFound, "не отправлен"},
		{"gone on the phone", func(_ *testing.T, b *fakeBus) {
			b.answer = func(context.Context, string) error { return proto.Fail(proto.NotFound, "no") }
		}, proto.NotFound, "не отправлен"},
		{"refused by the phone", func(_ *testing.T, b *fakeBus) {
			b.answer = func(context.Context, string) error {
				return proto.Fail(proto.Unavailable, "Здесь нельзя ответить")
			}
		}, proto.Unavailable, "Здесь нельзя ответить"},
		{"link lost while sending", func(_ *testing.T, b *fakeBus) {
			b.answer = func(context.Context, string) error { return proto.Fail(proto.Internal, "lost") }
		}, proto.Unavailable, "не подтвердил"},
		{"no answer", func(_ *testing.T, b *fakeBus) {
			b.answer = func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }
		}, proto.Unavailable, "не подтвердил"},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, bus, plans := setup(t)
				bus.report(t, "phone.notifications", proto.PhoneNotifications{Items: []proto.PhoneNotification{
					note("k1", "Chat", "Лена", "ты где?", time.Now(), true)}})
				m := p.Messages(plans)
				if _, err := m.Act(t.Context(), proto.ViewAct{Path: m.threads()[0].path() + "/reply", Action: "send", Row: "0"}); err != nil {
					t.Fatal(err)
				}
				c.spoil(t, bus)
				_, err := plans.draft.Run(t.Context(), "")
				if code(err) != c.code || !strings.Contains(err.Error(), c.text) {
					t.Fatalf("error = %v, want %s with %q", err, c.code, c.text)
				}
			})
		})
	}
}

func TestDismiss(t *testing.T) {
	p, bus, plans := setup(t)
	now := time.Now()
	bus.report(t, "phone.notifications", proto.PhoneNotifications{Items: []proto.PhoneNotification{
		note("1", "Chat", "Лена", "раз", now, false), note("2", "Chat", "Лена", "два", now, false), note("3", "Chat", "Олег", "три", now, true)}})
	m := p.Messages(plans)
	bus.answer = func(context.Context, string) error { return proto.Fail(proto.NotFound, "already read") }
	i := slices.IndexFunc(m.threads(), func(t thread) bool { return t.from == "Лена" })
	path := m.threads()[i].path()
	outcome, err := m.Act(t.Context(), proto.ViewAct{Path: "messages", Action: "dismiss", Row: m.threads()[i].id})
	if err != nil || outcome.Open != "messages" {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	if left := m.threads(); len(left) != 1 || left[0].from != "Олег" {
		t.Fatalf("left = %+v", left)
	}
	if _, err := m.View(t.Context(), path); code(err) != proto.NotFound {
		t.Fatalf("view of a read message: %v", err)
	}
	if !slices.Contains(bus.changed, "view:"+path) {
		t.Error("an open screen of the message was not refreshed")
	}
	bus.connect(false)
	if _, err := m.Act(t.Context(), proto.ViewAct{Path: m.threads()[0].path(), Action: "dismiss"}); code(err) != proto.PhoneOffline {
		t.Fatalf("dismiss without a phone: %v", err)
	}
}

func TestMessageTools(t *testing.T) {
	p, bus, plans := setup(t)
	bus.report(t, "phone.notifications", proto.PhoneNotifications{Items: []proto.PhoneNotification{
		note("1", "Chat", "Лена", "ты где?", time.Now(), true)}})
	tools := p.Messages(plans).Tools()
	list, err := tools[0].Call(t.Context(), json.RawMessage(`{}`))
	if err != nil || !strings.Contains(list.Text, "ты где?") {
		t.Fatalf("list = %+v, %v", list, err)
	}
	args, _ := json.Marshal(map[string]string{"id": p.threads[0].id, "text": "Скоро буду"})
	reply, err := tools[1].Call(t.Context(), args)
	if err != nil || reply.Draft == nil || reply.Draft.Plan.Confirm != "tap" || reply.Draft.Plan.Text != "Скоро буду" {
		t.Fatalf("reply = %+v, %v", reply, err)
	}
	if calls := bus.taken(); len(calls) != 0 {
		t.Fatalf("a tool sent a message: %v", calls)
	}
}

func TestDictated(t *testing.T) {
	for spoken, want := range map[string]string{
		"Ответь ему, что я скоро":  "Я скоро",
		"ответь: да":               "Да",
		"напиши мне завтра":        "Напиши мне завтра",
		" буду в пять ":            "Буду в пять",
		"Reply that I am late":     "I am late",
		"напиши ей привет, как ты": "Привет, как ты",
		"": "",
	} {
		if got := dictated(spoken); got != want {
			t.Errorf("dictated(%q) = %q, want %q", spoken, got, want)
		}
	}
}

func TestMedia(t *testing.T) {
	p, bus, _ := setup(t)
	volume := 40
	bus.report(t, "phone.state", proto.PhoneState{Media: &proto.Media{App: "Плеер", Title: "Тихий марш", Artist: "Оркестр", Playing: true}, Volume: &volume})
	m := p.Media()
	for spoken, want := range map[string]string{
		"Сделай погромче":   `phone.volume {"delta":2}`,
		"потише":            `phone.volume {"delta":-2}`,
		"Следующая песня":   `phone.media {"action":"next"}`,
		"включи дальше":     `phone.media {"action":"next"}`,
		"Пауза.":            `phone.media {"action":"pause"}`,
		"выключи":           `phone.media {"action":"pause"}`,
		"продолжай":         `phone.media {"action":"play"}`,
		"найди телефон":     `phone.ring {"on":true}`,
		"Где мой телефон?":  `phone.ring {"on":true}`,
		"find my phone":     `phone.ring {"on":true}`,
		"find the next one": `phone.media {"action":"next"}`,
		"хватит звонить":    `phone.ring {"on":false}`,
		"play the next one": `phone.media {"action":"next"}`,
	} {
		if _, err := m.Talk(t.Context(), proto.VoiceContext{}, spoken); err != nil {
			t.Errorf("%q: %v", spoken, err)
		}
		if calls := bus.taken(); !slices.Equal(calls, []string{want}) {
			t.Errorf("%q: calls = %v, want %s", spoken, calls, want)
		}
	}
	for _, spoken := range []string{"какая погода", "найди песню про лето", "позвони маме"} {
		if _, err := m.Talk(t.Context(), proto.VoiceContext{}, spoken); code(err) != proto.BadRequest {
			t.Errorf("%q: %v", spoken, err)
		}
	}
	if _, err := m.Act(t.Context(), proto.ViewAct{Path: "media", Action: "pause"}); err != nil {
		t.Fatal(err)
	}
	view, _ := m.View(t.Context(), "media")
	if view.Status != "пауза · 40%" || view.Actions[0].ID != "play" {
		t.Errorf("after pause: %+v", view)
	}
	bus.report(t, "phone.state", proto.PhoneState{Permissions: map[string]bool{"media": false}})
	if view, _ := m.View(t.Context(), "media"); !strings.Contains(view.Body, "Разрешите") || len(view.Actions) != 1 {
		t.Errorf("music turned off on the phone: %+v", view)
	}
	bus.answer = func(context.Context, string) error {
		return proto.Fail(proto.Unavailable, "Ничего не играет")
	}
	if _, err := m.Act(t.Context(), proto.ViewAct{Path: "media", Action: "play"}); err == nil || !strings.Contains(err.Error(), "Ничего не играет") {
		t.Errorf("the reason of the phone is lost: %v", err)
	}
	bus.connect(false)
	if _, err := m.Act(t.Context(), proto.ViewAct{Path: "media", Action: "ring"}); code(err) != proto.PhoneOffline {
		t.Errorf("ring without a phone: %v", err)
	}
}

func TestLocationAsksThePhone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, bus, _ := setup(t)
		at := func() proto.Location { return proto.Location{Lat: 10, Lon: 20, At: time.Now()} }
		bus.report(t, "phone.location", at())
		if place, ok := p.Location(t.Context(), time.Minute); !ok || place.Lat != 10 {
			t.Fatalf("recent position: %+v, %v", place, ok)
		}
		if calls := bus.taken(); len(calls) != 0 {
			t.Fatalf("asked although the position is recent: %v", calls)
		}

		time.Sleep(time.Hour)
		go func() {
			time.Sleep(3 * time.Second)
			bus.report(t, "phone.location", at())
		}()
		if _, ok := p.Location(t.Context(), time.Minute); !ok {
			t.Fatal("the fresh position was not used")
		}
		synctest.Wait()
		want := []string{`phone.track {"on":true,"every":2}`, `phone.track {"on":false,"every":2}`}
		if calls := bus.taken(); !slices.Equal(calls, want) {
			t.Fatalf("calls = %v, want %v", calls, want)
		}

		time.Sleep(time.Hour)
		start := time.Now()
		if _, ok := p.Location(t.Context(), time.Minute); ok || time.Since(start) != locateTime {
			t.Fatalf("a silent phone: ok=%v after %v", ok, time.Since(start))
		}
		bus.connect(false)
		start = time.Now()
		if _, ok := p.Location(t.Context(), time.Minute); ok || time.Since(start) != 0 {
			t.Fatal("waited for a phone that is not there")
		}
		synctest.Wait()
	})
}

func TestLocationIsNotAskedWhenForbidden(t *testing.T) {
	p, bus, _ := setup(t)
	bus.report(t, "phone.state", proto.PhoneState{Permissions: map[string]bool{"location": false}})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, ok := p.Location(ctx, time.Hour); ok || ctx.Err() != nil {
		t.Errorf("position = %v, %v; want an answer at once", ok, ctx.Err())
	}
}

func TestTrackSurvivesReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, bus, _ := setup(t)
		on, off := `phone.track {"on":true,"every":2}`, `phone.track {"on":false,"every":2}`
		expect := func(when string, want ...string) {
			t.Helper()
			synctest.Wait()
			if calls := bus.taken(); !slices.Equal(calls, want) {
				t.Fatalf("%s: calls = %v, want %v", when, calls, want)
			}
		}
		expect("connected")
		p.Track(true)
		expect("on", on)
		p.Track(true)
		expect("on again")
		bus.connect(false)
		bus.connect(true)
		expect("back", on)

		// The phone misses the end, so it hears it when it returns.
		bus.answer = func(context.Context, string) error { return proto.Fail(proto.PhoneOffline, "gone") }
		p.Track(false)
		expect("off, lost", off)
		bus.answer = nil
		bus.connect(true)
		expect("back again", off)
		bus.connect(true)
		expect("nothing left to say")
	})
}

func TestOldPositionsAreIgnored(t *testing.T) {
	p, bus, _ := setup(t)
	var got []float64
	p.OnLocation(func(place proto.Location) { got = append(got, place.Lat) })
	now := time.Now()
	bus.report(t, "phone.location", proto.Location{Lat: 1, At: now})
	bus.report(t, "phone.location", proto.Location{Lat: 2, At: now.Add(-time.Minute)})
	bus.report(t, "phone.location", proto.Location{Lat: 3})
	if !reflect.DeepEqual(got, []float64{1, 3}) {
		t.Fatalf("positions = %v, want [1 3]", got)
	}
}
