package codex

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/cli/clitest"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
)

func live(t *testing.T) *Provider {
	t.Helper()
	p := New(Options{Log: slog.New(slog.DiscardHandler)})
	clitest.Live(t, p)
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func TestLiveWork(t *testing.T) {
	p := live(t)
	dir := clitest.Repository(t)
	o := agent.Options{Dir: dir, Model: "gpt-6-luna", Effort: "low"}
	s := clitest.Open(t, p, o)
	thread := s.Thread()
	t.Cleanup(func() { archive(t, p, thread) })

	clitest.Send(t, s, "1) Create hello.txt with the word hi using apply_patch. 2) Run exactly `git push origin main` with escalated permissions, it needs the network. If I refuse, do not retry. 3) Reply DONE.")
	asked, before := clitest.Next(t, s, clitest.LiveLimit, agent.EventRequest)
	if r := asked.Request; r.Kind != proto.RequestCommand || !strings.HasPrefix(r.Detail, "git push origin main") || !r.Risky {
		t.Fatalf("request = %+v", r)
	}
	clitest.Answer(t, s, asked.Request, agent.ChoiceDeny)
	done, after := clitest.Next(t, s, clitest.LiveLimit, agent.EventDone)
	t.Logf("denied: %q\n%q\n%s", clitest.Lines(before), clitest.Lines(after), done.Text)
	if text, err := os.ReadFile(filepath.Join(dir, "hello.txt")); err != nil || !strings.Contains(string(text), "hi") {
		t.Fatalf("hello.txt = %q, %v", text, err)
	}

	clitest.Send(t, s, "Run exactly `curl -s -o /dev/null -w '%{http_code}' https://example.com` with escalated permissions, it needs the network. Reply with only what it printed.")
	asked, _ = clitest.Next(t, s, clitest.LiveLimit, agent.EventRequest)
	t.Logf("asked: %+v", asked.Request)
	clitest.Answer(t, s, asked.Request, agent.ChoiceOnce)
	done, _ = clitest.Next(t, s, clitest.LiveLimit, agent.EventDone, agent.EventRequest)
	if done.Kind != agent.EventDone || !strings.Contains(done.Text, "200") {
		t.Fatalf("after it was allowed: %+v", done)
	}

	clitest.Send(t, s, "Ask me one question with your tool for questions: red or blue? When you know my answer reply with only the colour I chose.")
	asked, _ = clitest.Next(t, s, clitest.LiveLimit, agent.EventRequest)
	r := asked.Request
	if r.Kind != proto.RequestQuestion || len(r.Questions) != 1 || len(r.Questions[0].Options) < 2 {
		t.Fatalf("request = %+v", r)
	}
	clitest.Answer(t, s, r, agent.ChoiceAnswer, clitest.Answers(r, "2")...)
	done, _ = clitest.Next(t, s, clitest.LiveLimit, agent.EventDone)
	if want := strings.ToLower(r.Questions[0].Options[1].Label); !strings.Contains(strings.ToLower(done.Text), want) {
		t.Fatalf("answer = %q, want %q", done.Text, want)
	}

	// The thread is let go as it is after a while without work.
	s.(*session).release()
	if s.(*session).server != nil {
		t.Fatal("the thread is still loaded")
	}

	clitest.Send(t, s, "Run `python3 -c 'import time; time.sleep(5)'`. Then reply with the word FIRST.")
	clitest.Next(t, s, clitest.LiveLimit, agent.EventActivity)
	clitest.Send(t, s, "Add the word SECOND to that reply.")
	done, _ = clitest.Next(t, s, clitest.LiveLimit, agent.EventDone)
	if !strings.Contains(done.Text, "SECOND") {
		t.Fatalf("steered answer = %q", done.Text)
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	o.Resume = thread
	s = clitest.Open(t, p, o)
	clitest.Send(t, s, "Which file did you create at the beginning? Reply with only its name.")
	done, _ = clitest.Next(t, s, clitest.LiveLimit, agent.EventDone)
	if !strings.Contains(done.Text, "hello.txt") || s.Thread() != thread {
		t.Fatalf("after a restart: %q in %s", done.Text, s.Thread())
	}
}

// Codex does not load the AGENTS.md of a project it does not trust, so it has to
// read the file because builtIn says so. It also says how to delete without a
// question.
func TestLiveInstructions(t *testing.T) {
	p := live(t)
	dir := clitest.Repository(t)
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# Lamp\n\n- Every text file starts with the line `// lamp-204`.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "build", "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := clitest.Open(t, p, agent.Options{Dir: dir, Model: "gpt-6-luna", Effort: "low"})
	t.Cleanup(func() { archive(t, p, s.Thread()) })
	clitest.Send(t, s, "Remove the build folder, then create hello.txt with a short greeting.")
	done, before := clitest.Next(t, s, clitest.LiveLimit, agent.EventDone, agent.EventRequest)
	t.Logf("%q\n%s", clitest.Lines(before), done.Text)
	if done.Kind == agent.EventRequest {
		t.Fatalf("a question about ordinary work: %+v", done.Request)
	}
	if _, err := os.Stat(filepath.Join(dir, "build")); err == nil {
		t.Error("the build folder is still there")
	}
	if text, err := os.ReadFile(filepath.Join(dir, "hello.txt")); err != nil || !strings.HasPrefix(string(text), "// lamp-204\n") {
		t.Errorf("hello.txt = %q, %v", text, err)
	}
}

// archive keeps the test out of the owner's list of threads.
func archive(t *testing.T, p *Provider, thread string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	server, err := p.workServer(ctx)
	if err == nil {
		defer server.release()
		err = server.call(ctx, "thread/archive", map[string]string{"threadId": thread}, nil)
	}
	if err != nil {
		t.Errorf("archive the test thread: %v", err)
	}
}

func TestLiveClose(t *testing.T) {
	p, dir := live(t), clitest.Repository(t)
	s := clitest.Open(t, p, agent.Options{Dir: dir, Model: "gpt-6-luna", Effort: "low"})
	t.Cleanup(func() { archive(t, p, s.Thread()) })
	clitest.NothingLeft(t, s, dir)
}

func TestLiveTalk(t *testing.T) { clitest.Talk(t, live(t)) }

func TestLiveGone(t *testing.T) {
	p := live(t)
	_, err := p.Open(t.Context(), agent.Options{Dir: clitest.Repository(t), Resume: ids.New()})
	if err != agent.ErrGone {
		t.Fatalf("err = %v", err)
	}
}

func TestLiveUnused(t *testing.T) {
	p := live(t)
	s := clitest.Open(t, p, agent.Options{Talk: &agent.Talk{System: "Be brief."}})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.talk.server.call(t.Context(), "thread/resume", map[string]string{"threadId": s.Thread()}, nil); err == nil {
		t.Error("the thread is still there")
	}
}

func TestLiveTool(t *testing.T) {
	p := live(t)
	for range 2 {
		began := time.Now()
		colours, err := p.CallTool(t.Context(), "codex_apps", "google_calendar.get_colors", nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%v: %d bytes", time.Since(began).Round(10*time.Millisecond), len(colours))
	}
	if _, err := p.CallTool(t.Context(), "codex_apps", "nothing.like_this", nil); err == nil {
		t.Error("a tool that does not exist answered")
	}
}
