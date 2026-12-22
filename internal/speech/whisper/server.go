// Package whisper recognises speech with whisper-server from whisper.cpp, which
// runs as a child process and keeps the model in memory.
package whisper

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech"
)

// Problem says why speech cannot be recognised and what the owner can do.
type Problem struct{ ru, en string }

func (p *Problem) Error() string { return p.en }

// Text is the sentence for the owner.
func (p *Problem) Text(lang proto.Lang) string { return core.Text(lang, p.ru, p.en) }

var (
	ErrNoServer = &Problem{
		"На компьютере нет whisper-server. Установите его: brew install whisper-cpp.",
		"whisper-server is not on the computer. Install it: brew install whisper-cpp.",
	}
	ErrNoModel = &Problem{
		"Модель речи не загружена. Загрузите её на компьютере: veqri model install",
		"The speech model is missing. Get it on the computer: veqri model install",
	}
	ErrBroken = &Problem{
		"Распознавание речи не запускается. Причина в журнале на компьютере.",
		"Speech recognition does not start. The log on the computer says why.",
	}
)

// ErrStale means that a finished recording took the place of a partial one.
var ErrStale = errors.New("a finished recording goes first")

const (
	startLimit = 3 * time.Minute // Metal may compile its shaders for 20 seconds first
	shortPause = 500 * time.Millisecond
	longPause  = 30 * time.Second
)

type Options struct {
	Bin   string // whisper-server; found by itself when empty
	Model string // the file from Install
	Log   *slog.Logger
}

// Server is a speech.Recognizer. It works while Run does.
type Server struct {
	options Options
	client  *http.Client
	turn    chan struct{} // holds one token while the model is in use

	mu          sync.Mutex
	url         string        // the server that is ready, or ""
	kill        func()        // ends that server
	problem     error         // why there is none, when waiting would not help
	changed     chan struct{} // closed when url or problem changes
	finals      int           // finished recordings that wait for their turn
	stopPartial context.CancelCauseFunc
	heard       string // the language found last
}

func New(o Options) *Server {
	return &Server{
		options: o,
		// The server drops an idle connection after a few seconds, and closing the
		// connection is also how it learns that nobody needs the answer.
		client:  &http.Client{Transport: &http.Transport{DisableKeepAlives: true}},
		turn:    make(chan struct{}, 1),
		changed: make(chan struct{}),
		heard:   russian,
	}
}

// Check returns the *Problem that keeps speech from being recognised, or nil,
// also while the server is still starting.
func (s *Server) Check() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.problem
}

// Run keeps the server alive until ctx ends. A missing program or model is
// looked for again, so an installation needs no restart.
func (s *Server) Run(ctx context.Context) error {
	defer s.set("", nil, ErrBroken)
	pause := shortPause
	for {
		worked, err := s.serve(ctx)
		if ctx.Err() != nil {
			return nil
		}
		var problem *Problem
		switch {
		case worked:
			pause = shortPause
			s.options.Log.Warn("the speech server ended, starting it again", "error", err)
			s.set("", nil, nil)
		case errors.As(err, &problem):
			if s.Check() != problem {
				s.options.Log.Warn("speech recognition is not available", "reason", err)
			}
			s.set("", nil, problem)
		default:
			s.options.Log.Warn("the speech server does not start", "error", err)
			s.set("", nil, ErrBroken)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(pause):
		}
		pause = min(2*pause, longPause)
	}
}

func (s *Server) set(url string, kill func(), problem error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.url, s.kill, s.problem = url, kill, problem
	close(s.changed)
	s.changed = make(chan struct{})
}

// ready waits for a running server and returns its address.
func (s *Server) ready(ctx context.Context) (string, error) {
	for {
		s.mu.Lock()
		url, problem, changed := s.url, s.problem, s.changed
		s.mu.Unlock()
		if url != "" || problem != nil {
			return url, problem
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// discard ends the server at url if it is still the current one.
func (s *Server) discard(url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.url == url {
		s.url = ""
		s.kill()
	}
}

// guard is a shell that ends the server when this program dies without
// cleaning up: the pipe on its standard input closes then. Otherwise every
// crash would leave a gigabyte of model in memory.
const guard = `exec 3<&0
"$@" 3<&- </dev/null & server=$!
(read -r _ <&3; kill -9 $server) >/dev/null 2>&1 &
exec 3<&-
wait $server`

// serve runs one server process until it ends or ctx does. worked reports
// whether it got as far as recognising speech.
func (s *Server) serve(ctx context.Context) (worked bool, err error) {
	bin, err := find(s.options.Bin)
	if err != nil {
		return false, err
	}
	if info, err := os.Stat(s.options.Model); err != nil || !info.Mode().IsRegular() {
		return false, ErrNoModel
	}
	port, err := freePort()
	if err != nil {
		return false, err
	}
	// The server answers any web page that finds its port, so the address holds
	// a secret.
	secret := "/" + rand.Text()
	url := "http://127.0.0.1:" + port + secret

	ctx, kill := context.WithCancel(ctx)
	defer kill()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", guard, "veqri-speech", bin,
		"--model", s.options.Model, "--host", "127.0.0.1", "--port", port, "--request-path", secret,
		"--language", russian, "--best-of", "1", "--beam-size", "1")
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	said := &tail{}
	cmd.Stderr = said
	if _, err := cmd.StdinPipe(); err != nil {
		return false, err
	}
	if err := cmd.Start(); err != nil {
		return false, err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	started := time.Now()
	warm := make(chan error, 1)
	go func() { warm <- s.warmUp(ctx, url) }()

	select {
	case err = <-warm:
		if err != nil {
			kill()
			<-ended
			return false, fmt.Errorf("it does not answer: %w", err)
		}
		s.options.Log.Info("speech recognition is ready", "after", time.Since(started).Round(time.Millisecond))
		s.set(url, kill, nil)
		worked = true
		err = <-ended
	case err = <-ended:
		kill()
		<-warm
	}
	return worked, fmt.Errorf("it ended (%v): %s", err, said.last())
}

// warmUp waits until the model is loaded and runs it once: the first request
// takes seconds, the next ones a tenth of that.
func (s *Server) warmUp(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, startLimit)
	defer cancel()
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/health", nil)
		if err != nil {
			return err
		}
		if response, err := s.client.Do(request); err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	_, err := s.infer(ctx, url, make([]int16, rate), speech.Options{Lang: russian}, false)
	return err
}

func find(bin string) (string, error) {
	places := []string{"whisper-server", "/opt/homebrew/bin/whisper-server", "/usr/local/bin/whisper-server"}
	if bin != "" {
		places = []string{bin}
	}
	for _, place := range places {
		if path, err := exec.LookPath(place); err == nil {
			return path, nil
		}
	}
	return "", ErrNoServer
}

func freePort() (string, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer listener.Close()
	return strconv.Itoa(listener.Addr().(*net.TCPAddr).Port), nil
}

// tail keeps the end of what the server printed. The server prints no
// recognised text.
type tail struct {
	mu   sync.Mutex
	text []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.text = append(t.text, p...)
	if extra := len(t.text) - 2000; extra > 0 {
		t.text = t.text[extra:]
	}
	return len(p), nil
}

// last returns the last line that says something.
func (t *tail) last() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := bytes.Split(bytes.TrimSpace(t.text), []byte("\n"))
	return string(lines[len(lines)-1])
}
