package listen

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech"
)

func expect(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func test(t *testing.T, name string, fn func(t *testing.T, w *world)) {
	t.Run(name, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			w := newWorld(t)
			w.run()
			fn(t, w)
		})
	})
}

func TestCaptions(t *testing.T) {
	test(t, "grow while somebody speaks", func(t *testing.T, w *world) {
		w.begin(false)
		w.play(w.room.voice(1500, 7000), speakerOther)
		expect(t, "during the phrase", w.lines(), "other: Let us meet on Friday.…")
		w.play(w.room.silence(1000), speakerOther)
		expect(t, "after it", w.lines(), "other: Let us meet on Friday.")
		w.say(3, speakerSelf)
		expect(t, "both sides", w.lines(), "other: Let us meet on Friday.", "you: Я думаю, да.")
		if w.ear.parts < 3 || w.ear.parts > 6 {
			t.Fatalf("%d partial captions of four seconds", w.ear.parts)
		}
	})
	test(t, "disappear when it was only noise", func(t *testing.T, w *world) {
		w.begin(false)
		w.say(9, 0)
		expect(t, "captions", w.lines())
	})
	test(t, "of a whole phrase come before a partial one", func(t *testing.T, w *world) {
		w.ear.takes = 3 * time.Second
		w.begin(false)
		w.say(7, speakerOther) // a partial is being recognised when the phrase ends
		time.Sleep(3 * time.Second)
		expect(t, "captions", w.lines(), "other: Let us meet on Friday.")
		if w.ear.given != 1 {
			t.Fatalf("%d calls were given up, want the partial one", w.ear.given)
		}
	})
	test(t, "explain why there are none", func(t *testing.T, w *world) {
		w.begin(false)
		w.ear.fail(errors.New("no such file: /models"))
		w.say(7, speakerOther)
		if busy := w.shown().Busy; !strings.Contains(busy, "не распознаётся") {
			t.Fatalf("busy: %q", busy)
		}
		w.ear.fail(nil)
		w.say(7, speakerOther)
		if busy := w.shown().Busy; busy != "" || len(w.lines()) != 1 {
			t.Fatalf("busy: %q, captions %q", busy, w.lines())
		}
	})
	test(t, "keep the last thirty", func(t *testing.T, w *world) {
		w.begin(false)
		for range 32 {
			w.say(3, speakerSelf)
		}
		if n := len(w.shown().Captions); n != shownLimit {
			t.Fatalf("%d captions", n)
		}
		w.stop()
		w.run()
		if n := len(w.talk.captions); n != 32 {
			t.Fatalf("%d captions are stored", n)
		}
	})
}

func TestTranslation(t *testing.T) {
	test(t, "of the other side in another language", func(t *testing.T, w *world) {
		w.begin(true)
		w.say(7, speakerOther)
		w.say(7, speakerSelf)
		w.say(3, speakerOther)
		var got []string
		for _, caption := range w.shown().Captions {
			got = append(got, caption.Translation)
		}
		expect(t, "translations", got, "Давайте встретимся в пятницу.", "", "")
	})
	test(t, "is off by default and can be turned on", func(t *testing.T, w *world) {
		id := w.must("listen.start", proto.ListenStart{})
		w.say(7, speakerOther)
		if w.mind.count("translate") != 0 || w.shown().Translate {
			t.Fatal("translated without being asked")
		}
		if again := w.begin(true); again != id.(proto.ItemID).ID {
			t.Fatal("a second start opened another conversation")
		}
		w.say(7, speakerOther)
		if w.mind.count("translate") != 1 {
			t.Fatal("not translated")
		}
	})
}

func TestHints(t *testing.T) {
	test(t, "answer a question of the other side", func(t *testing.T, w *world) {
		w.begin(false)
		w.say(7, speakerOther) // not a question
		w.say(5, speakerSelf)  // the owner asks
		if w.mind.count("hint") != 0 {
			t.Fatal("a hint nobody needs")
		}
		w.say(5, speakerOther)
		if hint := w.shown().Hint; hint == nil || hint.Kind != "fact" || hint.Text != "В пятницу вы свободны." {
			t.Fatalf("%+v", hint)
		}
		data := w.mind.data[0]
		if !strings.Contains(data, "Sat 01-01 15:00-16:00 Созвон") || !strings.Contains(data, "other: Когда будет готов отчёт?") {
			t.Fatalf("the model does not know enough:\n%s", data)
		}
		w.say(5, speakerOther) // three seconds later
		if n := w.mind.count("hint"); n != 1 {
			t.Fatalf("%d hints in eight seconds", n)
		}
		time.Sleep(hintEvery)
		w.say(5, speakerOther)
		if n := w.mind.count("hint"); n != 2 {
			t.Fatalf("%d hints", n)
		}
	})
	test(t, "stay away when there is nothing to say", func(t *testing.T, w *world) {
		w.mind.hint = `{"kind":"reply","text":""}`
		w.begin(false)
		w.say(5, speakerOther)
		if w.mind.count("hint") != 1 || w.shown().Hint != nil {
			t.Fatal("an empty hint is shown")
		}
	})
	test(t, "come when asked for", func(t *testing.T, w *world) {
		if _, err := w.call("listen.ask", struct{}{}); err == nil {
			t.Fatal("a hint without a conversation")
		}
		w.begin(false)
		if _, err := w.call("listen.ask", struct{}{}); err == nil {
			t.Fatal("a hint about nothing")
		}
		w.say(7, speakerOther)
		w.must("listen.ask", struct{}{})
		synctest.Wait()
		if shown := w.shown(); shown.Hint == nil || shown.Busy != "" {
			t.Fatalf("%+v", shown)
		}
		w.mind.set(func(m *mind) { m.err = errors.New("offline") })
		w.must("listen.ask", struct{}{})
		synctest.Wait()
		if shown := w.shown(); shown.Hint == nil || !strings.Contains(shown.Busy, "не получилась") {
			t.Fatalf("%+v", shown)
		}
	})
}

func TestSummary(t *testing.T) {
	stop := func(w *world) *proto.Summary {
		w.t.Helper()
		w.must("listen.stop", struct{}{})
		if shown := w.shown(); shown.Active || shown.Busy != "готовлю итог" {
			w.t.Fatalf("%+v", shown)
		}
		time.Sleep(time.Second)
		if busy := w.shown().Busy; busy != "" {
			w.t.Fatalf("still busy: %s", busy)
		}
		return w.shown().Summary
	}
	test(t, "covers the last words", func(t *testing.T, w *world) {
		w.begin(false)
		w.say(3, speakerSelf)
		w.play(w.room.voice(2000, 7000), speakerOther) // no pause before the stop
		got := stop(w)
		if got.Text != "Обсудили отчёт." || len(got.Agreements) != 1 || len(got.FollowUps) != 4 {
			t.Fatalf("%+v", got)
		}
		if data := w.mind.data[0]; !strings.HasSuffix(data, "you: Я думаю, да.\nother: Let us meet on Friday.") {
			t.Fatalf("the summary was made from\n%s", data)
		}
		w.play(w.room.voice(2000, 7000), speakerOther)
		w.play(w.room.silence(1000), speakerOther)
		expect(t, "captions after the end", w.lines(), "you: Я думаю, да.", "other: Let us meet on Friday.")
		w.stop()
		w.run()
		if again := w.shown().Summary; again == nil || again.Text != got.Text || again.FollowUps[0] != got.FollowUps[0] {
			t.Fatalf("lost in a restart: %+v", again)
		}
	})
	test(t, "of silence needs no model", func(t *testing.T, w *world) {
		w.begin(false)
		if got := stop(w); got.Text != "Ничего не было сказано." || len(w.mind.asked) != 0 {
			t.Fatalf("%+v", got)
		}
	})
	test(t, "is repaired once", func(t *testing.T, w *world) {
		w.mind.summary, w.mind.repair = []string{`{"text":"Отчёт","followUps":[{"text":"x","kind":"todo"}]}`}, "```json\n"+goodSummary+"\n```"
		w.begin(false)
		w.say(7, speakerOther)
		if got := stop(w); got.Text != "Обсудили отчёт." || w.mind.count("repair") != 1 {
			t.Fatalf("%+v", got)
		}
	})
	test(t, "falls back to plain text", func(t *testing.T, w *world) {
		w.mind.summary, w.mind.repair = []string{`{"text": "Обсудили \"маяк\".", "agreements": [`}, "I cannot"
		w.begin(false)
		w.say(7, speakerOther)
		if got := stop(w); got.Text != `Обсудили "маяк".` || len(got.FollowUps) != 0 {
			t.Fatalf("%+v", got)
		}
	})
	test(t, "can be tried again", func(t *testing.T, w *world) {
		w.begin(false)
		w.say(7, speakerOther)
		w.mind.set(func(m *mind) { m.err = proto.Fail(proto.Unavailable, "Модель недоступна.") })
		if got := stop(w); got.Text != "Итог не получился. Модель недоступна." {
			t.Fatalf("%+v", got)
		}
		w.mind.set(func(m *mind) { m.err = nil })
		if got := stop(w); got.Text != "Обсудили отчёт." {
			t.Fatalf("%+v", got)
		}
		w.must("listen.stop", struct{}{})
		synctest.Wait()
		if n := w.mind.count("summary"); n != 2 {
			t.Fatalf("%d summaries, a finished one was made again", n)
		}
	})
	test(t, "is finished after a restart", func(t *testing.T, w *world) {
		w.begin(false)
		w.say(7, speakerOther)
		if _, err := w.store.DB().Exec("UPDATE conversations SET ended_at = 1"); err != nil {
			t.Fatal(err)
		}
		w.stop()
		w.run()
		if got := w.shown(); got.Active || got.Summary == nil || got.Summary.Text != "Обсудили отчёт." {
			t.Fatalf("%+v", got)
		}
	})
}

func TestConversationSurvivesALostConnection(t *testing.T) {
	test(t, "for ten minutes", func(t *testing.T, w *world) {
		id := w.begin(false)
		w.say(3, speakerSelf)
		time.Sleep(keepFor - time.Minute)
		if again := w.begin(false); again != id {
			t.Fatal("another conversation after a short break")
		}
		w.say(7, speakerOther)
		time.Sleep(keepFor - time.Minute)
		if !w.shown().Active {
			t.Fatal("ended although there was sound")
		}
		time.Sleep(2 * time.Minute)
		if shown := w.shown(); shown.Active || shown.Summary == nil {
			t.Fatalf("not ended without sound: %+v", shown)
		}
	})
	test(t, "and a restart", func(t *testing.T, w *world) {
		id := w.begin(true)
		w.say(3, speakerSelf)
		w.stop()
		w.run()
		if shown := w.shown(); !shown.Active || shown.ID != id || !shown.Translate {
			t.Fatalf("%+v", shown)
		}
		w.say(7, speakerOther) // the glasses go on without a new start
		expect(t, "captions", w.lines(), "you: Я думаю, да.", "other: Let us meet on Friday.")
		time.Sleep(keepFor + time.Minute)
		if w.shown().Active {
			t.Fatal("never ends")
		}
	})
}

func TestForget(t *testing.T) {
	test(t, "leaves nothing", func(t *testing.T, w *world) {
		w.begin(false)
		w.say(7, speakerOther)
		w.play(w.room.voice(2000, 3000), speakerSelf)
		w.must("listen.close", struct{}{})
		w.must("listen.close", struct{}{})
		w.play(w.room.silence(2000), 0)
		var n int
		if err := w.store.DB().QueryRow("SELECT COUNT(*) FROM conversations").Scan(&n); err != nil || n != 0 {
			t.Fatalf("%d conversations are stored, %v", n, err)
		}
		if shown := w.shown(); shown.Active || shown.ID != "" || len(shown.Captions) != 0 {
			t.Fatalf("%+v", shown)
		}
	})
	test(t, "happens to the previous conversation", func(t *testing.T, w *world) {
		first := w.begin(false)
		w.say(7, speakerOther)
		w.must("listen.stop", struct{}{})
		if second := w.begin(false); second == first {
			t.Fatal("the ended conversation goes on")
		}
		w.say(3, speakerSelf)
		expect(t, "captions", w.lines(), "you: Я думаю, да.")
		if shown := w.shown(); shown.Busy != "" || shown.Summary != nil {
			t.Fatalf("the old summary is shown: %+v", shown)
		}
	})
}

func TestChatContext(t *testing.T) {
	test(t, "is what was said lately", func(t *testing.T, w *world) {
		if got := w.ChatContext(); got != "" {
			t.Fatalf("%q", got)
		}
		w.begin(false)
		w.say(3, speakerSelf)
		time.Sleep(recent)
		w.say(7, speakerOther)
		if got := w.ChatContext(); got != "other: Let us meet on Friday." {
			t.Fatalf("%q", got)
		}
		w.must("listen.stop", struct{}{})
		if got := w.ChatContext(); got != "" {
			t.Fatalf("after the end: %q", got)
		}
	})
}

func TestFollowUps(t *testing.T) {
	ended := func(w *world) []proto.FollowUp {
		w.begin(false)
		w.say(7, speakerOther)
		w.must("listen.stop", struct{}{})
		time.Sleep(time.Second)
		return w.shown().Summary.FollowUps
	}
	follow := func(w *world, f proto.FollowUp) proto.Outcome {
		w.t.Helper()
		return w.must("listen.follow", proto.ItemID{ID: f.ID}).(proto.Outcome)
	}
	done := func(w *world) (kinds []string) {
		for _, f := range w.shown().Summary.FollowUps {
			if f.Done {
				kinds = append(kinds, f.Kind)
			}
		}
		return kinds
	}
	test(t, "become notes and reminders once", func(t *testing.T, w *world) {
		items := ended(w)
		w.house.err = errors.New("disk is full")
		if _, err := w.call("listen.follow", proto.ItemID{ID: items[0].ID}); err == nil || len(done(w)) != 0 {
			t.Fatal("a note that was not saved is done")
		}
		w.house.err = nil
		if got := follow(w, items[0]); got.Receipt.Title != "Записано" {
			t.Fatalf("%+v", got.Receipt)
		}
		if got := follow(w, items[0]); got.Receipt.Title != "Уже сделано" {
			t.Fatalf("%+v", got.Receipt)
		}
		follow(w, items[1])
		expect(t, "notes", w.house.notes, "Купить кабель")
		expect(t, "reminders", w.house.reminders, "Отправить отчёт 2000-01-07T12:00:00+03:00")
		expect(t, "done", done(w), kindNote, kindReminder)
	})
	test(t, "become plans that are done when they ran", func(t *testing.T, w *world) {
		items := ended(w)
		event, task := follow(w, items[2]).Plan, follow(w, items[3]).Plan
		if event == nil || task == nil || task.Confirm != "tap" || task.Title != "Claude → маяк" || len(task.Choices) != 2 || len(done(w)) != 0 {
			t.Fatalf("%+v, %+v", event, task)
		}
		if len(w.house.events)+len(w.house.started) != 0 {
			t.Fatal("something ran without a tap")
		}
		if _, err := w.house.drafts[event.ID].Run(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if e := w.house.events[0]; !e.Start.Equal(time.Date(2000, 1, 5, 12, 0, 0, 0, time.UTC)) || e.End.Sub(e.Start) != 30*time.Minute {
			t.Fatalf("%+v", e)
		}
		outcome, err := w.house.drafts[task.ID].Run(t.Context(), "p2")
		if err != nil || outcome.Receipt.Open.ID != "task-1" {
			t.Fatalf("%+v, %v", outcome, err)
		}
		if start := w.house.started[0]; start != (proto.TaskStart{Agent: proto.Claude, ProjectID: "p2", Text: "Починить вход в маяке"}) {
			t.Fatalf("%+v", start)
		}
		if _, err := w.house.drafts[task.ID].Run(t.Context(), "p2"); err != nil || len(w.house.started) != 1 {
			t.Fatal("the task started twice")
		}
		expect(t, "done", done(w), kindEvent, kindTask)
	})
	test(t, "are gone with the conversation", func(t *testing.T, w *world) {
		items := ended(w)
		w.must("listen.close", struct{}{})
		var failed *proto.Error
		if _, err := w.call("listen.follow", proto.ItemID{ID: items[0].ID}); !errors.As(err, &failed) || failed.Code != proto.NotFound {
			t.Fatal(err)
		}
	})
}

func TestReadSummary(t *testing.T) {
	for name, answer := range map[string]string{
		"no JSON":        "Всё хорошо.",
		"no text":        `{"agreements":["x"]}`,
		"unknown kind":   `{"text":"x","followUps":[{"text":"y","kind":"call"}]}`,
		"empty item":     `{"text":"x","followUps":[{"text":" ","kind":"note"}]}`,
		"unclear time":   `{"text":"x","followUps":[{"text":"y","kind":"event","when":"Friday"}]}`,
		"wrong nesting":  `{"text":{"ru":"x"}}`,
		"nothing at all": "",
	} {
		if got, err := readSummary(answer, moscow); err == nil {
			t.Errorf("%s was accepted: %+v", name, got)
		}
	}
	got, err := readSummary(`{"text":"x","followUps":[{"text":"Встреча","kind":"event"},{"text":"Созвон","kind":"event","when":"2026-03-01T10:30:00Z","minutes":-5}]}`, moscow)
	if err != nil {
		t.Fatal(err)
	}
	if got.FollowUps[0].Kind != kindReminder || got.FollowUps[1].Minutes != 0 || got.FollowUps[1].When.Hour() != 10 {
		t.Fatalf("%+v", got)
	}
}

func TestAsks(t *testing.T) {
	for text, want := range map[string]bool{
		"Когда ты приедешь?":           true,
		"Сколько?":                     true,
		"Подскажите, где тут вокзал":   true,
		"Could you send the report":    true,
		"You will be there on Friday?": true,
		"Да?":                          false,
		"Правда?":                      false,
		"Я приеду в пятницу.":          false,
		"What a day":                   true, // the model decides
		"Как скажешь.":                 false,
		"":                             false,
		"…":                            false,
	} {
		if got := asks(text); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

func TestSlowRecognitionDoesNotBlock(t *testing.T) {
	test(t, "the sound or the other operations", func(t *testing.T, w *world) {
		w.ear.takes = time.Hour // every phrase runs into its limit
		w.begin(false)
		for range 20 {
			w.say(7, speakerOther)
		}
		w.must("listen.stop", struct{}{})
		time.Sleep(flushLimit + time.Second)
		if shown := w.shown(); shown.Busy != "" || shown.Summary == nil {
			t.Fatalf("%+v", shown)
		}
		w.ear.mu.Lock()
		w.ear.takes, w.ear.said = time.Millisecond, map[int]speech.Text{3: {Text: "Снова слышно.", Lang: "ru"}}
		w.ear.mu.Unlock()
		w.begin(false)
		w.say(3, speakerSelf)
		time.Sleep(recogniseLimit)
		expect(t, "captions", w.lines(), "you: Снова слышно.")
	})
}
