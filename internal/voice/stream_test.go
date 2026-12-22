package voice

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech"
)

const perFrame = rate / 10

// frameOf is a tenth of a second; take makes recordings differ.
func frameOf(stream uint16, seq uint32, take int16) proto.AudioFrame {
	pcm := make([]byte, 0, 2*perFrame)
	for i := range perFrame {
		pcm = binary.LittleEndian.AppendUint16(pcm, uint16(1000*take+int16(seq%100)+int16(i%7)))
	}
	return proto.AudioFrame{Speaker: 1, Stream: stream, Seq: seq, PCM: pcm}
}

func (w *world) send(stream uint16, take int16, from, to uint32) {
	for seq := from; seq < to; seq++ {
		w.receive(glasses, frameOf(stream, seq, take))
	}
}

func (w *world) open(t *testing.T, stream uint16, purpose string) {
	t.Helper()
	if _, err := w.call(t.Context(), "open", "speech.open", proto.SpeechOpen{Stream: stream, Purpose: purpose, Context: atHome}); err != nil {
		t.Fatal(err)
	}
}

func (w *world) closeStream(t *testing.T, origin string, stream uint16, frames uint32) (proto.VoiceResult, error) {
	return w.call(t.Context(), origin, "speech.close", proto.SpeechClose{Stream: stream, Frames: frames})
}

// heard makes the recogniser answer with the length and the take of the sound.
func (w *world) heard() {
	w.hear = func(_ context.Context, pcm []int16, _ speech.Options) (speech.Text, error) {
		return speech.Text{Text: fmt.Sprintf("Клод, %d тестов номер %d", len(pcm)/perFrame, pcm[0]/1000), Lang: "ru"}, nil
	}
}

func TestRecordingBecomesPlanOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.heard()
		w.open(t, 7, "command")
		w.send(7, 1, 0, 20)
		first, err := w.closeStream(t, "one", 7, 20)
		if err != nil || first.Plan == nil || first.Plan.Text != "20 тестов номер 1" {
			t.Fatalf("%+v, %v", first, err)
		}
		// The answer got lost, so the client does everything again.
		w.open(t, 7, "command")
		w.send(7, 1, 0, 20)
		again, err := w.closeStream(t, "two", 7, 20)
		if err != nil || again.Plan.ID != first.Plan.ID || len(w.drafts) != 1 {
			t.Fatalf("a repeat made another plan: %+v, %v", again.Plan, err)
		}
	})
}

func TestRepeatWaitsForTheRunningClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		calls := 0
		w.hear = func(ctx context.Context, _ []int16, _ speech.Options) (speech.Text, error) {
			calls++
			time.Sleep(2 * time.Second)
			return speech.Text{Text: "Что завтра?"}, ctx.Err()
		}
		w.open(t, 1, "command")
		w.send(1, 1, 0, 4)
		lost, disconnect := context.WithCancel(t.Context())
		go func() {
			_, _ = w.call(lost, "one", "speech.close", proto.SpeechClose{Stream: 1, Frames: 4})
		}()
		synctest.Wait()
		disconnect()
		result, err := w.closeStream(t, "two", 1, 4)
		if got := w.happened(result, err); got != `ask "Что завтра?" from one; open chat` || calls != 1 {
			t.Fatalf("%s after %d calls", got, calls)
		}
	})
}

func TestLateFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.heard()
		w.open(t, 1, "command")
		w.send(1, 1, 0, 5)
		go func() {
			time.Sleep(3 * time.Second)
			w.open(t, 1, "command")
			w.send(1, 1, 7, 10) // in any order, and some for the second time
			w.send(1, 1, 0, 7)
		}()
		result, err := w.closeStream(t, "one", 1, 10)
		if err != nil || result.Plan.Text != "10 тестов номер 1" {
			t.Fatalf("%+v, %v", result, err)
		}
	})
}

func TestMissingFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.heard()
		w.open(t, 1, "command")
		w.send(1, 1, 0, 5)
		w.send(1, 1, 6, 10)
		started := time.Now()
		_, err := w.closeStream(t, "one", 1, 10)
		if code(err) != proto.Unavailable || time.Since(started) != waitFrames || len(w.drafts) != 0 {
			t.Fatalf("%v after %v", err, time.Since(started))
		}
		// The client may still deliver what is missing.
		w.send(1, 1, 5, 6)
		if result, err := w.closeStream(t, "one", 1, 10); err != nil || result.Plan.Text != "10 тестов номер 1" {
			t.Fatalf("%+v, %v", result, err)
		}
	})
}

func TestNumberUsedAgainAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.heard()
		w.open(t, 1, "command")
		w.send(1, 1, 0, 8)
		if _, err := w.closeStream(t, "one", 1, 8); err != nil {
			t.Fatal(err)
		}
		// The app starts again and records something else on the same screen.
		w.open(t, 1, "command")
		w.send(1, 2, 0, 5)
		result, err := w.closeStream(t, "two", 1, 5)
		if err != nil || result.Plan.Text != "5 тестов номер 2" {
			t.Fatalf("%+v, %v", result, err)
		}
		// Now the microphone gives nothing.
		w.open(t, 1, "command")
		if _, err := w.closeStream(t, "three", 1, 0); code(err) != proto.BadRequest {
			t.Fatalf("an empty recording: %v", err)
		}
		if len(w.drafts) != 2 {
			t.Fatalf("%d plans", len(w.drafts))
		}
	})
}

func TestStreamIsForgotten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.open(t, 1, "command")
		w.send(1, 1, 0, 5)
		time.Sleep(9 * time.Minute)
		w.send(1, 1, 5, 10)
		time.Sleep(9 * time.Minute)
		if _, err := w.closeStream(t, "one", 1, 10); err != nil {
			t.Fatalf("too early: %v", err)
		}
		time.Sleep(time.Minute + time.Second)
		if _, err := w.closeStream(t, "two", 1, 10); code(err) != proto.Unavailable {
			t.Fatalf("too late: %v", err)
		}
		w.send(1, 1, 10, 12) // nobody listens to it any more
	})
}

func TestCancelledRecording(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.hear = func(ctx context.Context, _ []int16, _ speech.Options) (speech.Text, error) {
			<-ctx.Done()
			return speech.Text{}, ctx.Err()
		}
		w.open(t, 1, "command")
		w.send(1, 1, 0, 10)
		synctest.Wait()
		for range 2 {
			result, err := w.call(t.Context(), "one", "speech.close", proto.SpeechClose{Stream: 1, Frames: 40, Cancel: true})
			if got := w.happened(result, err); got != "" {
				t.Fatalf("cancelling led to %s", got)
			}
		}
		synctest.Wait() // the partial one has ended too, or this test hangs
	})
}

// The wearer cancels while the words are recognised.
func TestCancelledAfterItsEnd(t *testing.T) {
	for _, c := range []struct {
		said  string
		where proto.VoiceContext
	}{
		{"Разреши один раз", onRequest},
		{"Купить лампочки", inNotes},
		{"Claude, fix the tests", atHome},
		{"Что завтра?", atHome},
	} {
		synctest.Test(t, func(t *testing.T) {
			w := newWorld(t)
			w.request = permission(false, agent.ChoiceOnce, agent.ChoiceDeny)
			w.hear = func(context.Context, []int16, speech.Options) (speech.Text, error) {
				time.Sleep(2 * time.Second)
				return speech.Text{Text: c.said, Lang: "ru"}, nil
			}
			if _, err := w.call(t.Context(), "open", "speech.open", proto.SpeechOpen{Stream: 1, Purpose: "command", Context: c.where}); err != nil {
				t.Fatal(err)
			}
			w.send(1, 1, 0, 10)
			done := make(chan string)
			go func() {
				result, err := w.closeStream(t, "one", 1, 10)
				done <- w.happened(result, err)
			}()
			time.Sleep(time.Second)
			if _, err := w.call(t.Context(), "two", "speech.close", proto.SpeechClose{Stream: 1, Frames: 10, Cancel: true}); err != nil {
				t.Fatal(err)
			}
			if got := <-done; got != "" || len(w.drafts) != 0 {
				t.Errorf("%q: the core did %s, %d plans", c.said, got, len(w.drafts))
			}
		})
	}
}

func TestTooLongAndTooShort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.heard()
		w.open(t, 1, "command")
		w.send(1, 1, 0, 2000)
		result, err := w.closeStream(t, "one", 1, 2000)
		if err != nil || result.Plan.Text != "1800 тестов номер 1" {
			t.Fatalf("%+v, %v", result.Plan, err)
		}
		w.open(t, 2, "command")
		w.send(2, 1, 0, 2)
		if _, err := w.closeStream(t, "two", 2, 2); code(err) != proto.BadRequest {
			t.Fatalf("a touch of the button: %v", err)
		}
	})
}

func TestHeardNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		for _, c := range []struct {
			text string
			err  error
			want proto.Code
		}{
			{"", nil, proto.BadRequest},
			{" .", nil, proto.BadRequest},
			{"", errors.New("no connection"), proto.Unavailable},
			{"", context.DeadlineExceeded, proto.Unavailable},
			{"", missing{}, proto.Unavailable},
		} {
			w.hear = func(context.Context, []int16, speech.Options) (speech.Text, error) {
				return speech.Text{Text: c.text}, c.err
			}
			w.open(t, 1, "chat")
			w.send(1, 1, 0, 4)
			_, err := w.closeStream(t, "one", 1, 4)
			if code(err) != c.want || c.err == (missing{}) && !strings.Contains(err.Error(), "Нет модели") {
				t.Errorf("%q, %v: %v", c.text, c.err, err)
			}
		}
		// The same recording again, now that the recogniser works.
		w.heard()
		result, err := w.closeStream(t, "two", 1, 4)
		if got := w.happened(result, err); got != `ask "Клод, 4 тестов номер 1" from two; open chat` {
			t.Errorf("after a failure: %s", got)
		}
	})
}

// missing is how a recogniser says what the owner has to do.
type missing struct{}

func (missing) Error() string               { return "no model" }
func (missing) Text(lang proto.Lang) string { return "Нет модели" }

type brokenRecognizer struct{ fakeRecognizer }

func (brokenRecognizer) Check() error { return missing{} }

func TestSaysAtOnceThatSpeechDoesNotWork(t *testing.T) {
	w := newWorld(t)
	New(Options{Bus: w, Settings: fakeSettings{w}, Recognizer: brokenRecognizer{}, Projects: fakeProjects{w}})
	_, err := w.call(t.Context(), "open", "speech.open", proto.SpeechOpen{Stream: 1, Purpose: "command"})
	if code(err) != proto.Unavailable || !strings.Contains(err.Error(), "Нет модели") {
		t.Fatal(err)
	}
}

func TestStrangerNeedsATap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, c := range []struct {
			speakers []byte
			text     string
			where    proto.VoiceContext
			want     string
		}{
			{[]byte{2, 2, 0, 2}, "Клод, почини тесты", atHome, "claude → garden [tap] Почини тесты"},
			{[]byte{2, 2, 1, 2}, "Клод, почини тесты", atHome, "claude → garden [auto] Почини тесты"},
			{[]byte{0, 0, 0, 0}, "Клод, почини тесты", atHome, "claude → garden [auto] Почини тесты"},
			{[]byte{2, 2, 0, 2}, "Разреши один раз", onRequest, "error denied"},
			{[]byte{2, 2, 0, 2}, "Запрети", onRequest, "answer r1 deny []; Запрещено"},
		} {
			w := newWorld(t)
			w.request = permission(false, "once", "deny")
			w.hear = func(context.Context, []int16, speech.Options) (speech.Text, error) {
				return speech.Text{Text: c.text}, nil
			}
			if _, err := w.call(t.Context(), "open", "speech.open", proto.SpeechOpen{Stream: 1, Purpose: "command", Context: c.where}); err != nil {
				t.Fatal(err)
			}
			for i, speaker := range c.speakers {
				f := frameOf(1, uint32(i), 1)
				f.Speaker = speaker
				w.receive(glasses, f)
			}
			if got := w.happened(w.closeStream(t, "one", 1, 4)); got != c.want {
				t.Errorf("%v %q: %s", c.speakers, c.text, got)
			}
		}
	})
}

func TestPartials(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		var asked []string
		text := map[int]string{10: "Что", 15: "Что", 20: "Что завтра"}
		w.hear = func(_ context.Context, pcm []int16, o speech.Options) (speech.Text, error) {
			asked = append(asked, fmt.Sprintf("%d %s", len(pcm)/perFrame, o.Lang))
			time.Sleep(150 * time.Millisecond)
			return speech.Text{Text: text[len(pcm)/perFrame], Lang: "ru"}, nil
		}
		w.open(t, 1, "command")
		for seq := range uint32(22) {
			w.send(1, 1, seq, seq+1)
			time.Sleep(100 * time.Millisecond)
		}
		w.send(1, 1, 0, 22) // nothing new
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if got := fmt.Sprint(asked); got != "[10 auto 15 auto 20 auto]" {
			t.Errorf("asked %s", got)
		}
		if got := strings.Join(w.partials, "; "); got != "glasses-1 speech.partial 1: Что; glasses-1 speech.partial 1: Что завтра" {
			t.Errorf("sent %s", got)
		}
	})
}

func TestPartialNeverDelaysTheFinal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		calls := 0
		w.hear = func(ctx context.Context, _ []int16, _ speech.Options) (speech.Text, error) {
			if calls++; calls > 1 {
				return speech.Text{Text: "Домой"}, nil
			}
			<-ctx.Done() // the partial one hangs
			return speech.Text{Text: "Дом"}, nil
		}
		w.open(t, 1, "command")
		w.send(1, 1, 0, 10)
		synctest.Wait()
		started := time.Now()
		result, err := w.closeStream(t, "one", 1, 10)
		if got := w.happened(result, err); got != "open home" || time.Since(started) != 0 {
			t.Errorf("%s after %v", got, time.Since(started))
		}
		synctest.Wait()
		if len(w.partials) != 0 {
			t.Errorf("a partial text after the end: %v", w.partials)
		}
	})
}

func TestLongRecordingIsShownInPieces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		longestPiece := 0
		w.hear = func(_ context.Context, pcm []int16, _ speech.Options) (speech.Text, error) {
			longestPiece = max(longestPiece, len(pcm))
			return speech.Text{Text: fmt.Sprintf("с%d", pcm[0]%100), Lang: "ru"}, nil
		}
		w.open(t, 1, "command")
		for seq := range uint32(600) {
			w.send(1, 1, seq, seq+1)
			time.Sleep(100 * time.Millisecond)
		}
		synctest.Wait()
		if longestPiece > pieceTo {
			t.Errorf("a partial took %d seconds of sound", longestPiece/rate)
		}
		last := w.partials[len(w.partials)-1]
		if words := strings.Fields(last); len(words) < 5 || words[3] != "с0" {
			t.Errorf("the beginning is lost: %s", last)
		}
	})
}

func TestQuietest(t *testing.T) {
	pcm := make([]int16, 10*rate)
	for i := range pcm {
		pcm[i] = int16(8000 * math.Sin(float64(i)/20))
	}
	clear(pcm[6*rate : 6*rate+rate/2])
	if at := quietest(pcm, 2*rate, 9*rate); at < 6*rate || at > 6*rate+rate/2 {
		t.Errorf("cut at %.1f s", float64(at)/rate)
	}
}

func TestListening(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.open(t, 1, "listen")
		w.send(1, 1, 0, 5)
		w.open(t, 1, "listen") // after a lost link
		w.send(1, 1, 3, 8)
		if got := fmt.Sprint(w.listened); got != "[0 1 2 3 4 5 6 7]" {
			t.Fatalf("forwarded %s", got)
		}
		w.listened = nil
		w.open(t, 1, "listen") // the app was started again
		w.send(1, 2, 0, 3)
		if got := fmt.Sprint(w.listened); got != "[0 1 2]" {
			t.Fatalf("forwarded %s", got)
		}
		if result, err := w.closeStream(t, "one", 1, 3); err != nil || result != (proto.VoiceResult{}) {
			t.Fatalf("%+v, %v", result, err)
		}
		w.send(1, 2, 3, 5)
		if len(w.listened) != 3 {
			t.Fatal("still listening")
		}
	})
}

func TestPromptNamesProjects(t *testing.T) {
	w := newWorld(t)
	w.hear = func(_ context.Context, _ []int16, o speech.Options) (speech.Text, error) {
		return speech.Text{Text: o.Prompt}, nil
	}
	w.open(t, 1, "chat")
	w.send(1, 1, 0, 4)
	result, err := w.closeStream(t, "one", 1, 4)
	if err != nil || !strings.HasSuffix(result.Text, "Лавка, Погода, garden-site. Клод, сделай commit. Кодекс, открой pull request.") {
		t.Fatalf("%+v, %v", result, err)
	}
}
