package voice

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/config"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech/whisper"
)

// TestLiveSpeech speaks with the voices of macOS to the real whisper-server. The
// program and the model are those of the usual configuration.
func TestLiveSpeech(t *testing.T) {
	if os.Getenv("VEQRI_LIVE") == "" {
		t.Skip("set VEQRI_LIVE=1 to recognise real speech")
	}
	usual, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(t.Output(), nil))
	recognizer := whisper.New(whisper.Options{Bin: usual.Whisper, Model: usual.Model, Log: log})
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = recognizer.Run(ctx)
	}()
	defer func() {
		cancel()
		<-ended
	}()

	w := newWorld(t)
	New(Options{
		Bus: w, Settings: fakeSettings{w}, Recognizer: recognizer, Plans: fakePlans{world: w}, Tasks: fakeTasks{w},
		Projects: fakeProjects{w}, Assistant: fakeAssistant{w}, Modules: fakeModules{w}, Conversation: fakeConversation{w}, Log: log,
	})
	w.request = permission(false, "once", "deny")

	stream := uint16(0)
	// say speaks as fast as a person and returns what it led to and how long that
	// took after the last word.
	say := func(voice, text string, where proto.VoiceContext) (string, time.Duration) {
		stream++
		frames := spoken(t, stream, voice, text)
		if _, err := w.call(t.Context(), "open", "speech.open", proto.SpeechOpen{Stream: stream, Purpose: "command", Context: where}); err != nil {
			t.Fatal(err)
		}
		for _, f := range frames {
			w.receive(glasses, f)
			time.Sleep(time.Duration(len(f.PCM)) * time.Second / (2 * rate))
		}
		released := time.Now()
		result, err := w.closeStream(t, fmt.Sprint(stream), stream, uint32(len(frames)))
		return w.happened(result, err), time.Since(released).Round(time.Millisecond)
	}

	started := time.Now()
	say("Milena", "Открой календарь", atHome)
	t.Logf("ready after %v", time.Since(started).Round(time.Millisecond))
	for _, c := range []struct {
		voice, text string
		where       proto.VoiceContext
		want        string // is part of what happens
	}{
		{"Milena", "Открой календарь", atHome, "open calendar"},
		{"Milena", "Клод, почини падение приложения при запуске без сети и добавь на это два новых теста", atHome, "claude → garden [auto] Почини падение"},
		{"Milena", "Клод, посмотри, почему не проходят тесты в проекте погода", atHome, "claude → weather [auto] Посмотри"},
		{"Milena", "Кодекс, сделай рефакторинг модуля авторизации и открой pull request", atHome, "codex → garden [auto] Сделай"},
		{"Milena", "Кодекс, исправь failing tests и проверь WebSocket reconnect", atHome, "codex → garden [auto] Исправь"},
		{"Milena", "Клод, выложи backend на staging, а потом сделай commit", atHome, "claude → garden [auto] Выложи"},
		{"Milena", "Разреши один раз", onRequest, "answer r1 once"},
		{"Milena", "Нет, запрети", onRequest, "answer r1 deny"},
		{"Milena", "Что у меня завтра после обеда?", atHome, "ask"},
		{"Samantha", "Claude, fix the crash on launch without network and add a test for it", atHome, "claude → garden [auto] fix the crash"},
		{"Samantha", "Open my calendar", atHome, "open calendar"},
	} {
		w.partials = nil
		got, took := say(c.voice, c.text, c.where)
		t.Logf("%v: %s\n\tpartial: %s", took, got, strings.Join(w.partials, " | "))
		if !strings.Contains(got, c.want) {
			t.Errorf("%q led to %s", c.text, got)
		}
	}

	for _, setting := range []string{"ru", "auto"} {
		w.settings.Speech = setting
		var all []time.Duration
		for range 7 {
			_, took := say("Milena", "Клод, почини падение приложения при запуске без сети и добавь на это два новых теста", atHome)
			all = append(all, took)
		}
		slices.Sort(all)
		t.Logf("from the last word to the plan with %q: median %v, longest %v", setting, all[3], all[6])
	}
}

// spoken returns the frames of a sentence said by a voice of macOS.
func spoken(t *testing.T, stream uint16, voice, text string) []proto.AudioFrame {
	t.Helper()
	path := filepath.Join(t.TempDir(), "speech.wav")
	if out, err := exec.Command("say", "-v", voice, "-o", path, "--data-format=LEI16@16000", text).CombinedOutput(); err != nil {
		t.Fatalf("say: %v: %s", err, out)
	}
	wav, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	at := strings.Index(string(wav), "data")
	if at < 0 {
		t.Fatal("say wrote no sound")
	}
	pcm := wav[at+8:]
	var frames []proto.AudioFrame
	for len(pcm) >= 2 {
		size := min(2*perFrame, len(pcm)&^1)
		frames = append(frames, proto.AudioFrame{Speaker: 1, Stream: stream, Seq: uint32(len(frames)), PCM: pcm[:size]})
		pcm = pcm[size:]
	}
	return frames
}
