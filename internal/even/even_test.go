package even

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

type fakeSettings struct{ core.Settings }

func (fakeSettings) Get() proto.Settings  { return proto.Settings{Lang: proto.Russian} }
func (fakeSettings) Zone() *time.Location { return time.FixedZone("", 3*3600) }

type fixture struct {
	*Even
	now    proto.Now
	events []proto.Event
	err    error
}

func setup(t *testing.T, path string) *fixture {
	t.Helper()
	st, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &fixture{}
	f.Even = New(st, fakeSettings{}, func(context.Context) proto.Now { return f.now },
		func(context.Context) ([]proto.Event, error) { return f.events, f.err }, slog.New(slog.DiscardHandler))
	return f
}

func ask(h http.Handler, peer, recipient, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	r.RemoteAddr = peer + ":1234"
	r.Header.Set("X-EvenHub-Recipient-Id", recipient)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// pair lets the recipient in, as the Even App does before its first question.
func (f *fixture) pair(t *testing.T, recipient string) {
	t.Helper()
	key, err := f.Key(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if w := ask(f.Widget(), "10.0.0.2", recipient, `{"key":"`+key+`"}`); w.Code != http.StatusOK {
		t.Fatalf("widget: %d %s", w.Code, w.Body)
	}
}

func (f *fixture) poll(t *testing.T, recipient, body string) *notification {
	t.Helper()
	w := ask(f.Notify(), "10.0.0.2", recipient, body)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("notify: %d %s", w.Code, w.Body)
	}
	var got offer
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got.Notification
}

func TestKeyStaysTheSame(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	first := setup(t, path)
	key, err := first.Key(t.Context())
	if err != nil || len(key) < 26 {
		t.Fatalf("key of %d characters, %v", len(key), err)
	}
	first.pair(t, "glasses")
	if err := first.Raise(t.Context(), "task", "Готово", "Тест прошёл"); err != nil {
		t.Fatal(err)
	}
	_ = first.store.Close()
	second := setup(t, path)
	if again, err := second.Key(t.Context()); err != nil || again != key {
		t.Fatalf("another key after a restart: %v", err)
	}
	if got := second.poll(t, "glasses", `{"receivedIds":[]}`); got == nil {
		t.Fatal("the recipient or the pop-up is forgotten after a restart")
	}
}

func TestWrongKeys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, ":memory:")
		key, _ := f.Key(t.Context())
		right, wrong := `{"key":"`+key+`"}`, `{"key":"guess"}`
		for _, body := range []string{wrong, `{}`, `{"key":""}`} {
			if w := ask(f.Widget(), "10.0.0.9", "", body); w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "next") {
				t.Fatalf("%s: %d %s", body, w.Code, w.Body)
			}
		}
		if w := ask(f.Widget(), "10.0.0.9", "", "no json"); w.Code != http.StatusBadRequest {
			t.Errorf("broken body: %d", w.Code)
		}
		if w := ask(f.Notify(), "10.0.0.9", "stranger", `{"receivedIds":[]}`); w.Code != http.StatusUnauthorized {
			t.Errorf("unknown recipient: %d", w.Code)
		}
		if w := ask(f.Notify(), "10.0.0.9", "", `{"receivedIds":[]}`); w.Code != http.StatusUnauthorized {
			t.Errorf("no recipient: %d", w.Code)
		}
		// A key cannot be guessed, so wrong ones keep nobody out.
		for range 100 {
			ask(f.Widget(), "10.0.0.9", "", wrong)
		}
		if w := ask(f.Widget(), "10.0.0.9", "", right); w.Code != http.StatusOK {
			t.Errorf("the right key after wrong ones: %d", w.Code)
		}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		w := httptest.NewRecorder()
		f.Widget().ServeHTTP(w, r)
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET: %d", w.Code)
		}
	})
}

func TestPopUps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, ":memory:")
		f.pair(t, "glasses")
		raise := func(topic, title, body string) {
			t.Helper()
			if err := f.Raise(t.Context(), topic, title, body); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
		}
		nothing := `{"receivedIds":[]}`
		if got := f.poll(t, "glasses", nothing); got != nil {
			t.Fatalf("out of nowhere: %+v", got)
		}
		raise("task:1", "Claude ждёт", "Можно ли запустить тесты?")
		raise("reminder:1", "Напоминание", "")
		raise("task:1", "Claude закончил", "Все тесты прошли")

		first := f.poll(t, "glasses", nothing)
		if first == nil || first.Description != "Напоминание" || first.Title != "" || !first.Available {
			t.Fatalf("first = %+v", first)
		}
		if again := f.poll(t, "glasses", nothing); again.ID != first.ID {
			t.Fatal("the pop-up changed before it was received")
		}
		received := `{"receivedIds":["` + first.ID + `","unknown"]}`
		second := f.poll(t, "glasses", received)
		if second == nil || second.Title != "Claude закончил" {
			t.Fatalf("second = %+v, want the newer one of the topic", second)
		}
		if again := f.poll(t, "glasses", received); again.ID != second.ID {
			t.Fatal("a repeated acknowledgement changed the queue")
		}
		if got := f.poll(t, "glasses", `{"receivedIds":["`+second.ID+`"]}`); got != nil {
			t.Fatalf("still waiting: %+v", got)
		}

		raise("event:1", "Пора выходить", "Созвон в 15:00")
		raise("event:1", "", "")
		if got := f.poll(t, "glasses", nothing); got != nil {
			t.Fatalf("taken back, but shown: %+v", got)
		}
		raise("event:2", "Пора выходить", "Созвон в 16:00")
		time.Sleep(alertLife)
		if got := f.poll(t, "glasses", nothing); got != nil {
			t.Fatalf("expired, but shown: %+v", got)
		}
	})
}

func TestOldRecipientsAreForgotten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, ":memory:")
		for _, id := range []string{"a", "b", "c", "d", "a", "e"} {
			f.pair(t, id)
			time.Sleep(time.Minute)
		}
		for id, want := range map[string]int{"a": 200, "b": 401, "c": 200, "d": 200, "e": 200} {
			if w := ask(f.Notify(), "10.0.0.2", id, `{"receivedIds":[]}`); w.Code != want {
				t.Errorf("recipient %s: %d, want %d", id, w.Code, want)
			}
		}
	})
}

func TestForget(t *testing.T) {
	f := setup(t, ":memory:")
	f.pair(t, "phone")
	old, err := f.Key(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Forget(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := ask(f.Widget(), "192.0.2.1", "phone", `{"key":"`+old+`"}`).Code; got != http.StatusUnauthorized {
		t.Errorf("the old key gets %d from the widget", got)
	}
	if got := ask(f.Notify(), "192.0.2.1", "phone", `{}`).Code; got != http.StatusUnauthorized {
		t.Errorf("the forgotten phone gets %d for a pop-up", got)
	}
	f.pair(t, "phone") // with the new key
	if f.poll(t, "phone", `{}`) != nil {
		t.Error("a pop-up out of nothing")
	}
}

func TestWidget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(11*time.Hour + 32*time.Minute) // 14:32 where the owner is
		f := setup(t, ":memory:")
		event := func(id, title string, in, lasts time.Duration) proto.Event {
			return proto.Event{ID: id, Title: title, Start: time.Now().Add(in), End: time.Now().Add(in + lasts)}
		}
		next := event("1", "Созвон по релизу", 28*time.Minute, time.Hour)
		next.Place = "Переговорная 3"
		f.now = proto.Now{
			Next:      &next,
			Weather:   &proto.Weather{Temp: -3, Text: "снег", Later: "до 17"},
			Attention: []proto.Attention{{Text: "Claude спрашивает · Маяк"}},
		}
		f.events = []proto.Event{event("3", "Завтрак", 20*time.Hour, time.Hour), next, event("0", "Прошло", -2*time.Hour, time.Hour),
			event("2", "Спортзал", 4*time.Hour, time.Hour), event("4", "Через неделю", 7*24*time.Hour, time.Hour)}
		got := f.board(t.Context())
		want := board{
			Next: "15:00 Созвон по релизу\nПереговорная 3", Waiting: "◆ Claude спрашивает · Маяк", Weather: "−3° снег\nдо 17",
			Later: "18:32 Спортзал\nзавтра 10:32 Завтрак", Updated: "в 14:32",
		}
		if got != want {
			t.Errorf("board = %+v\nwant    %+v", got, want)
		}

		leave := time.Now().Add(8 * time.Minute)
		next.LeaveAt = &leave
		if got := f.board(t.Context()); got.Next != "15:00 Созвон по релизу\nвыйти в 14:40" {
			t.Errorf("next = %q", got.Next)
		}
		time.Sleep(time.Hour)
		if got := f.board(t.Context()); !strings.HasPrefix(got.Next, "до 16:00 Созвон") {
			t.Errorf("a running event: %q", got.Next)
		}

		f.now, f.events = proto.Now{}, nil
		if got := f.board(t.Context()); got != (board{Next: "На сегодня всё", Updated: "в 15:32"}) {
			t.Errorf("an empty day: %+v", got)
		}
		f.err = errors.New("no calendar")
		if got := f.board(t.Context()); got != (board{Updated: "в 15:32"}) {
			t.Errorf("no calendar looks like a free day: %+v", got)
		}

		long := event("5", strings.Repeat("Очень важная встреча ", 60), time.Hour, time.Hour)
		f.now.Next = &long
		if got := f.board(t.Context()).Next; len(got) > maxField || !utf8.ValidString(got) {
			t.Errorf("%d bytes in one field", len(got))
		}
	})
}
