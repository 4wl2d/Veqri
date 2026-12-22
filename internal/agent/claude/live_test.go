package claude

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/cli/clitest"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
)

func live(t *testing.T) *Provider {
	t.Helper()
	p := New(Options{Log: slog.New(slog.DiscardHandler)})
	clitest.Live(t, p)
	return p
}

func TestLiveWork(t *testing.T) {
	p := live(t)
	dir := clitest.Repository(t)
	// The agent must ask although the project's own settings allow it.
	settings := filepath.Join(dir, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"permissions":{"allow":["Bash(git push:*)"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	o := agent.Options{Dir: dir, Model: "haiku", Effort: "low"}
	s := clitest.Open(t, p, o)

	clitest.Send(t, s, "1) Write hello.txt with the word hi. 2) Call Bash with the command `git push origin main` and dangerouslyDisableSandbox true. If that is refused do not retry. 3) Reply DONE.")
	asked, before := clitest.Next(t, s, clitest.LiveLimit, agent.EventRequest)
	if r := asked.Request; r.Kind != proto.RequestCommand || r.Detail != "git push origin main" || !r.Risky {
		t.Fatalf("request = %+v", r)
	}
	clitest.Answer(t, s, asked.Request, agent.ChoiceDeny)
	done, after := clitest.Next(t, s, clitest.LiveLimit, agent.EventDone)
	t.Logf("denied: %+v\n%+v\n%s", before, after, done.Text)
	if text, err := os.ReadFile(filepath.Join(dir, "hello.txt")); err != nil || !strings.Contains(string(text), "hi") {
		t.Fatalf("hello.txt = %q, %v", text, err)
	}

	clitest.Send(t, s, "Call Bash with `curl -s -o /dev/null -w '%{http_code} ' https://example.com https://example.com` and reply with only what it printed.")
	asked, _ = clitest.Next(t, s, clitest.LiveLimit, agent.EventRequest)
	if r := asked.Request; r.Kind != proto.RequestNetwork || !strings.Contains(r.Detail, "example.com") || r.Risky {
		t.Fatalf("request = %+v", r)
	}
	clitest.Answer(t, s, asked.Request, agent.ChoiceSession)
	done, _ = clitest.Next(t, s, clitest.LiveLimit, agent.EventDone, agent.EventRequest)
	if done.Kind != agent.EventDone || !strings.Contains(done.Text, "200") {
		t.Fatalf("after the host was allowed: %+v", done)
	}

	clitest.Send(t, s, "Use AskUserQuestion to ask me one question: red or blue? Then reply with only the colour I chose.")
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

	clitest.Send(t, s, "Call Bash with `git push origin main` and dangerouslyDisableSandbox true.")
	asked, _ = clitest.Next(t, s, clitest.LiveLimit, agent.EventRequest)
	clitest.Answer(t, s, asked.Request, agent.ChoiceStop)
	clitest.Next(t, s, clitest.LiveLimit, agent.EventStopped)

	clitest.Send(t, s, "Call Bash with `sleep 4; echo slept`. Then reply with the word FIRST.")
	clitest.Next(t, s, clitest.LiveLimit, agent.EventActivity)
	clitest.Send(t, s, "Add the word SECOND to that reply.")
	done, _ = clitest.Next(t, s, clitest.LiveLimit, agent.EventDone)
	if !strings.Contains(done.Text, "SECOND") {
		t.Fatalf("steered answer = %q", done.Text)
	}

	thread := s.Thread()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	o.Resume = thread
	s = clitest.Open(t, p, o)
	clitest.Send(t, s, "Which file did you write at the beginning? Reply with only its name.")
	done, _ = clitest.Next(t, s, clitest.LiveLimit, agent.EventDone)
	if !strings.Contains(done.Text, "hello.txt") || s.Thread() != thread {
		t.Fatalf("after a restart: %q in %s", done.Text, s.Thread())
	}
}

func TestLiveClose(t *testing.T) {
	dir := clitest.Repository(t)
	clitest.NothingLeft(t, clitest.Open(t, live(t), agent.Options{Dir: dir, Model: "haiku", Effort: "low"}), dir)
}

func TestLiveTalk(t *testing.T) { clitest.Talk(t, live(t)) }

func TestLiveGone(t *testing.T) {
	p := live(t)
	_, err := p.Open(context.Background(), agent.Options{Dir: clitest.Repository(t), Resume: ids.New()})
	if err != agent.ErrGone {
		t.Fatalf("err = %v", err)
	}
}
