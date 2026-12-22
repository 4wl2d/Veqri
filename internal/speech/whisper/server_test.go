package whisper

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/speech"
)

// The test program plays whisper-server when this is set, to a folder where it
// leaves what the tests want to know.
const fakeEnv = "VEQRI_FAKE_WHISPER"

func TestMain(m *testing.M) {
	dir := os.Getenv(fakeEnv)
	switch {
	case dir != "" && len(os.Args) > 1 && os.Args[1] == "--model":
		fake(dir, os.Args[1:])
	case dir != "" && len(os.Args) > 1 && os.Args[1] == "core":
		_ = New(Options{Bin: os.Args[0], Model: os.Args[2], Log: slog.New(slog.DiscardHandler)}).Run(context.Background())
	default:
		os.Exit(m.Run())
	}
}

// fake is a whisper-server that does what the prompt says.
func fake(dir string, args []string) {
	flags := flag.NewFlagSet("whisper-server", flag.ExitOnError)
	values := map[string]*string{}
	for _, name := range []string{"model", "host", "port", "request-path", "language", "best-of", "beam-size"} {
		values[name] = flags.String(name, "", "")
	}
	_ = flags.Parse(args)
	first := func(name string) bool { // a mark that outlives the process
		return os.Mkdir(filepath.Join(dir, name), 0o700) == nil
	}
	_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
	if model, _ := os.ReadFile(*values["model"]); string(model) == "broken" {
		fmt.Fprintln(os.Stderr, "error: failed to initialize whisper context")
		os.Exit(3)
	}
	path := *values["request-path"]
	var requests sync.Mutex
	http.HandleFunc(path+"/health", func(http.ResponseWriter, *http.Request) {})
	http.HandleFunc(path+"/inference", func(w http.ResponseWriter, r *http.Request) {
		requests.Lock()
		defer requests.Unlock()
		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = file.Close()
		lang, prompt := r.FormValue("language"), r.FormValue("prompt")
		var sure float64
		switch {
		case prompt == "crash once" && first("crashed"), prompt == "crash":
			os.Exit(1)
		case prompt == "hang once" && first("hung"):
			select {}
		case prompt == "until cancelled":
			first("started")
			<-r.Context().Done()
			return
		case strings.HasPrefix(prompt, "english "):
			sure, _ = strconv.ParseFloat(strings.TrimPrefix(prompt, "english "), 64)
		}
		answer := map[string]any{"segments": []map[string]string{{"text": " Heard as"}, {"text": " " + lang + "\n"}}}
		if r.FormValue("no_language_probabilities") == "false" {
			answer["language_probabilities"] = map[string]float64{"en": sure, "ru": 1 - sure}
		}
		_ = json.NewEncoder(w).Encode(answer)
	})
	_ = http.ListenAndServe(*values["host"]+":"+*values["port"], nil)
}

func start(t *testing.T, model string) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(fakeEnv, dir)
	if model != "" {
		if err := os.WriteFile(filepath.Join(dir, "model"), []byte(model), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := New(Options{Bin: os.Args[0], Model: filepath.Join(dir, "model"), Log: slog.New(slog.DiscardHandler)})
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = s.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-ended
	})
	return s, dir
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 1000 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("this never happened: " + what)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestLanguage(t *testing.T) {
	s, _ := start(t, "model")
	for _, c := range []struct{ setting, prompt, text, lang string }{
		{"ru", "english 1", "Heard as ru", "ru"},
		{"en", "english 0", "Heard as en", "en"},
		{"auto", "english 0.1", "Heard as ru", "ru"},
		{"auto", "english 0.79", "Heard as ru", "ru"},
		{"auto", "english 0.8", "Heard as en", "en"},
		{"auto", "english 0.99", "Heard as en", "en"},
		{"auto", "english 0.4", "Heard as ru", "ru"},
	} {
		got, err := s.Transcribe(t.Context(), make([]int16, rate), speech.Options{Lang: c.setting, Prompt: c.prompt})
		if err != nil || got != (speech.Text{Text: c.text, Lang: c.lang}) {
			t.Errorf("%s with %q: %+v, %v", c.setting, c.prompt, got, err)
		}
	}
}

func TestRecoversFromCrashAndHang(t *testing.T) {
	defer func(old time.Duration) { patience = old }(patience)
	patience = 300 * time.Millisecond
	for _, prompt := range []string{"crash once", "hang once"} {
		t.Run(prompt, func(t *testing.T) {
			s, _ := start(t, "model")
			got, err := s.Transcribe(t.Context(), make([]int16, rate), speech.Options{Lang: "ru", Prompt: prompt})
			if err != nil || got.Text != "Heard as ru" {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestSoundThatAlwaysCrashesIsGivenUp(t *testing.T) {
	s, _ := start(t, "model")
	if _, err := s.Transcribe(t.Context(), nil, speech.Options{Lang: "ru", Prompt: "crash"}); err == nil {
		t.Fatal("no error")
	}
	if got, err := s.Transcribe(t.Context(), nil, speech.Options{Lang: "ru"}); err != nil || got.Text != "Heard as ru" {
		t.Fatalf("the next recording: %+v, %v", got, err)
	}
}

func TestFinalGoesBeforePartials(t *testing.T) {
	s, dir := start(t, "model")
	partial := make(chan error, 1)
	go func() {
		_, err := s.Partial(t.Context(), nil, speech.Options{Lang: "ru", Prompt: "until cancelled"})
		partial <- err
	}()
	eventually(t, "the partial runs", func() bool { return exists(filepath.Join(dir, "started")) })
	if _, err := s.Transcribe(t.Context(), nil, speech.Options{Lang: "ru"}); err != nil {
		t.Fatal(err)
	}
	if err := <-partial; !errors.Is(err, ErrStale) {
		t.Fatalf("the running partial ended with %v", err)
	}
	if got, err := s.Partial(t.Context(), nil, speech.Options{Lang: "ru"}); err != nil || got.Text == "" {
		t.Fatalf("a partial when nothing waits: %+v, %v", got, err)
	}
	s.finals = 1 // a finished recording is behind the partial in the queue
	if _, err := s.Partial(t.Context(), nil, speech.Options{Lang: "ru"}); !errors.Is(err, ErrStale) {
		t.Fatalf("a partial before a finished recording: %v", err)
	}
	s.finals = 0
}

func TestCancelledCallerFreesTheModel(t *testing.T) {
	s, dir := start(t, "model")
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() {
		_, err := s.Transcribe(ctx, nil, speech.Options{Lang: "ru", Prompt: "until cancelled"})
		result <- err
	}()
	eventually(t, "the recording is recognised", func() bool { return exists(filepath.Join(dir, "started")) })
	waiting, stop := context.WithCancel(t.Context())
	stop()
	if _, err := s.Transcribe(waiting, nil, speech.Options{Lang: "ru"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait: %v", err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "pid"))
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled recording: %v", err)
	}
	if _, err := s.Transcribe(t.Context(), nil, speech.Options{Lang: "ru"}); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "pid")); string(after) != string(before) {
		t.Fatal("cancelling restarted the server")
	}
}

func TestSaysWhatIsMissing(t *testing.T) {
	s, dir := start(t, "")
	eventually(t, "the missing model is noticed", func() bool { return s.Check() != nil })
	if _, err := s.Transcribe(t.Context(), nil, speech.Options{}); !errors.Is(err, ErrNoModel) {
		t.Fatalf("without a model: %v", err)
	}
	// Installing the model needs no restart.
	if err := os.WriteFile(filepath.Join(dir, "model"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "speech works", func() bool { return s.Check() == nil })
	if _, err := s.Transcribe(t.Context(), nil, speech.Options{Lang: "ru"}); err != nil {
		t.Fatal(err)
	}

	if _, err := find(filepath.Join(dir, "nothing")); !errors.Is(err, ErrNoServer) {
		t.Fatalf("without the program: %v", err)
	}
	broken, _ := start(t, "broken")
	if _, err := broken.Transcribe(t.Context(), nil, speech.Options{}); !errors.Is(err, ErrBroken) {
		t.Fatalf("with a broken model: %v", err)
	}
}

func alive(t *testing.T, dir string) (pid int, running bool) {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		return 0, false
	}
	pid, err = strconv.Atoi(string(text))
	if err != nil {
		return 0, false
	}
	return pid, syscall.Kill(pid, 0) == nil
}

func TestServerEndsWithTheCore(t *testing.T) {
	t.Run("stopped", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv(fakeEnv, dir)
		ctx, cancel := context.WithCancel(t.Context())
		s := New(Options{Bin: os.Args[0], Model: os.Args[0], Log: slog.New(slog.DiscardHandler)})
		ended := make(chan error, 1)
		go func() { ended <- s.Run(ctx) }()
		if _, err := s.Transcribe(ctx, nil, speech.Options{Lang: "ru"}); err != nil {
			t.Fatal(err)
		}
		cancel()
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
		eventually(t, "the server ends", func() bool { _, running := alive(t, dir); return !running })
	})
	t.Run("killed", func(t *testing.T) {
		dir := t.TempDir()
		core := exec.Command(os.Args[0], "core", os.Args[0])
		core.Env = append(os.Environ(), fakeEnv+"="+dir)
		if err := core.Start(); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the server runs", func() bool { _, running := alive(t, dir); return running })
		_ = core.Process.Kill()
		_ = core.Wait()
		eventually(t, "the server ends", func() bool { _, running := alive(t, dir); return !running })
	})
}
