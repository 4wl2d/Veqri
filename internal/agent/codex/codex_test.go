package codex

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/cli/clitest"
	"github.com/veqri/veqri/internal/proto"
)

const (
	soon     = 5 * time.Second
	recorded = "01a00000-0000-7000-8000-000000000001" // the thread in testdata
	project  = "/work/lamp"
)

func TestMain(m *testing.M) { clitest.Main(m) }

func provider(t *testing.T, script string) *Provider {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	p := New(Options{Bin: clitest.Agent(t, script), Log: slog.New(slog.DiscardHandler)})
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func begin(t *testing.T, p *Provider, o agent.Options) agent.Session {
	t.Helper()
	s, err := p.Open(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if thread, _ := clitest.Next(t, s, soon, agent.EventThread); thread.Text != recorded || s.Thread() != recorded {
		t.Errorf("thread = %q", thread.Text)
	}
	return s
}

func expect(t *testing.T, events []agent.Event, want ...string) {
	t.Helper()
	if got := clitest.Lines(events); !slices.Equal(got, want) {
		t.Errorf("events = %q\nwant %q", got, want)
	}
}

func TestWork(t *testing.T) {
	s := begin(t, provider(t, "work"), agent.Options{Dir: project})
	clitest.Send(t, s, "Paint the lamp")
	next := func(kind proto.RequestKind, detail string, risky bool) *proto.AgentRequest {
		t.Helper()
		asked, _ := clitest.Next(t, s, soon, agent.EventRequest)
		if r := asked.Request; r.Kind != kind || r.Detail != detail || r.Risky != risky {
			t.Errorf("request = %+v", r)
		}
		return asked.Request
	}

	brew, before := clitest.Next(t, s, soon, agent.EventRequest)
	expect(t, before, "log plan Paint\nPush", "activity edit colour.txt, rm old.txt", "log edit colour.txt", "log edit rm old.txt",
		"activity read colour.txt", "log read colour.txt")
	if r := brew.Request; r.Detail != "cd /work/lamp/sub\nbrew list" || r.Reason != "Look for a tool" || r.Risky {
		t.Errorf("request = %+v", r)
	}
	clitest.Until(t, "the second call for the same thing", func() bool {
		x := s.(*session)
		x.mu.Lock()
		defer x.mu.Unlock()
		return len(x.open[brew.Request.ID].calls) == 2
	})
	clitest.Answer(t, s, brew.Request, agent.ChoiceSession)

	clitest.Answer(t, s, next(proto.RequestCommand, "git push origin HEAD", true), agent.ChoiceDeny)
	desk, before := clitest.Next(t, s, soon, agent.EventRequest)
	expect(t, before, "activity", "activity edit /work/desk/colour.txt") // a refused push does not go on
	if r := desk.Request; r.Kind != proto.RequestEdit || r.Detail != "/work/desk/colour.txt" || !r.Risky {
		t.Errorf("request = %+v", r)
	}
	clitest.Answer(t, s, desk.Request, agent.ChoiceOnce)
	clitest.Answer(t, s, next(proto.RequestNetwork, "network", true), agent.ChoiceOnce)
	question := next(proto.RequestQuestion, "Which?", false)
	clitest.Answer(t, s, question, agent.ChoiceAnswer, clitest.Answers(question, "1")...)
	clitest.Answer(t, s, next(proto.RequestOther, "desk\nAllow it?", true), agent.ChoiceDeny)

	done, before := clitest.Next(t, s, soon, agent.EventDone)
	if done.Text != "Teal now." || before[len(before)-1].Kind != agent.EventMessage {
		t.Errorf("done = %q after %q", done.Text, clitest.Lines(before))
	}
	for _, event := range before {
		if event.Kind == agent.EventLog && (strings.Contains(event.Text, "push") || strings.Contains(event.Text, "move")) {
			t.Errorf("what was refused is in the log: %s", event.Text)
		}
	}
}

func TestQuestionWithoutWaiting(t *testing.T) {
	s := begin(t, provider(t, "question"), agent.Options{Dir: project})
	clitest.Send(t, s, "Ask me")
	asked, _ := clitest.Next(t, s, soon, agent.EventRequest)
	ended(t, s) // the turn is over, but the task is not
	if s.Answer(t.Context(), asked.Request.ID, agent.ChoiceAnswer, clitest.Answers(asked.Request, "2")) == nil {
		t.Error("the refused answer was taken")
	}
	clitest.Answer(t, s, asked.Request, agent.ChoiceAnswer, clitest.Answers(asked.Request, "2")...)
	done, before := clitest.Next(t, s, soon, agent.EventDone)
	if done.Text != "Blue." || slices.ContainsFunc(before, func(e agent.Event) bool { return e.Kind == agent.EventRequest }) {
		t.Errorf("done = %q after %q", done.Text, clitest.Lines(before))
	}

	clitest.Send(t, s, "Ask again")
	asked, _ = clitest.Next(t, s, soon, agent.EventRequest)
	ended(t, s)
	clitest.Answer(t, s, asked.Request, agent.ChoiceDeny)
	clitest.Next(t, s, soon, agent.EventDone)

	clitest.Send(t, s, "Once more")
	asked, _ = clitest.Next(t, s, soon, agent.EventRequest)
	ended(t, s)
	clitest.Send(t, s, "Never mind")
	done, before = clitest.Next(t, s, soon, agent.EventDone)
	if done.Text != "Fine." || !slices.Contains(clitest.Lines(before), "withdraw "+asked.Request.ID) {
		t.Errorf("done = %q after %q", done.Text, clitest.Lines(before))
	}
	if err := s.Answer(t.Context(), asked.Request.ID, agent.ChoiceDeny, nil); !errors.Is(err, agent.ErrNotOpen) {
		t.Errorf("a late answer: %v", err)
	}

	// The turn may be over before Codex says that it took a text.
	clitest.Send(t, s, "Ask and go on")
	clitest.Next(t, s, soon, agent.EventRequest)
	clitest.Send(t, s, "Any colour")
	if done, _ = clitest.Next(t, s, soon, agent.EventDone); done.Text != "Green." {
		t.Errorf("done = %q", done.Text)
	}
}

// ended waits until the turn is over for Codex.
func ended(t *testing.T, x agent.Session) {
	t.Helper()
	s := x.(*session)
	clitest.Until(t, "the end of the turn", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.running
	})
}

func TestSteerInterruptFail(t *testing.T) {
	s := begin(t, provider(t, "steer"), agent.Options{Dir: project})
	clitest.Send(t, s, "Paint")
	clitest.Send(t, s, "In teal")
	clitest.Next(t, s, soon, agent.EventMessage)
	if err := s.Send(t.Context(), "And dry it"); !errors.Is(err, agent.ErrBusy) {
		t.Errorf("a turn that takes nothing more: %v", err)
	}
	clitest.Next(t, s, soon, agent.EventMessage)
	clitest.Send(t, s, "One more") // the turn ends at the same moment
	clitest.Next(t, s, soon, agent.EventDone)

	asked, _ := clitest.Next(t, s, soon, agent.EventRequest)
	if err := s.Interrupt(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, before := clitest.Next(t, s, soon, agent.EventStopped)
	expect(t, before, "withdraw "+asked.Request.ID)
	if err := s.Interrupt(t.Context()); err != nil {
		t.Errorf("interrupt without a turn: %v", err)
	}

	clitest.Send(t, s, "Fail")
	if failed, _ := clitest.Next(t, s, soon, agent.EventFailed); failed.Text != "Usage limit" {
		t.Errorf("failed = %q", failed.Text)
	}
}

// One push opens several connections and is one question. The next is another.
func TestPushAsksEveryTime(t *testing.T) {
	s := begin(t, provider(t, "push"), agent.Options{Dir: project})
	clitest.Send(t, s, "Paint")
	for _, choice := range []string{agent.ChoiceOnce, agent.ChoiceDeny} {
		asked, _ := clitest.Next(t, s, soon, agent.EventRequest)
		if r := asked.Request; r.Detail != "code.example" || r.Reason != "git push https://code.example/lamp.git HEAD" || !r.Risky {
			t.Errorf("request = %+v", r)
		}
		clitest.Answer(t, s, asked.Request, choice)
	}
	clitest.Next(t, s, soon, agent.EventDone)
}

// Codex has no answer that stops the turn for most kinds of questions.
func TestStopInsteadOfAnAnswer(t *testing.T) {
	s := begin(t, provider(t, "stop"), agent.Options{Dir: project})
	clitest.Send(t, s, "Paint")
	asked, _ := clitest.Next(t, s, soon, agent.EventRequest)
	clitest.Answer(t, s, asked.Request, agent.ChoiceStop)
	_, before := clitest.Next(t, s, soon, agent.EventStopped)
	expect(t, before)
}

func TestRules(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	if err := checkRules(); err != nil {
		t.Errorf("no rules at all: %v", err)
	}
	path := filepath.Join(home, "rules", "default.rules")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const safe = "# prefix_rule(pattern=[\"ls\"], decision=\"allow\")\nprefix_rule(\n    pattern = [\"adb\"],\n    decision = \"forbidden\", # not \"allow\"\n)\n" +
		"prefix_rule(pattern=[\"git\", \"push\"], decision='prompt', justification=\"allow it later\")\n"
	for text, loose := range map[string]bool{
		"": false, safe: false,
		safe + `prefix_rule(pattern=["git", "push"], decision="allow")`: true,
		`prefix_rule(pattern=["curl"])` + "\n" + safe:                   true,
		safe + `network_rule(host="example.com", decision = "allow")`:   true,
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := New(Options{Bin: "/nowhere/codex"}).Open(t.Context(), agent.Options{Dir: project})
		rules, refused := errors.AsType[*agent.RulesError](err)
		if refused != loose || refused && (rules.File != path || !strings.Contains(err.Error(), path)) {
			t.Errorf("%q: %v", text, err)
		}
		// The owner hears of it before the first task.
		if _, told := errors.AsType[*agent.RulesError](New(Options{Bin: "/usr/bin/true"}).Check(t.Context())); told != loose {
			t.Errorf("%q: Check tells about the rules: %v", text, told)
		}
	}
}

func TestCrashAndRestart(t *testing.T) {
	p := provider(t, "crash")
	s := begin(t, p, agent.Options{Dir: project})
	clitest.Send(t, s, "Paint")
	asked, _ := clitest.Next(t, s, soon, agent.EventRequest)
	expect(t, clitest.Rest(t, s, soon), "withdraw "+asked.Request.ID)
	if s.Send(t.Context(), "Again") == nil || s.Interrupt(t.Context()) != nil || s.Close() != nil {
		t.Error("a lost session does not behave")
	}

	clitest.Agent(t, "resume")
	s = begin(t, p, agent.Options{Dir: project, Resume: recorded})
	clitest.Send(t, s, "Go on")
	if done, _ := clitest.Next(t, s, soon, agent.EventDone); done.Text != "Done." {
		t.Errorf("done = %q", done.Text)
	}
	s.(*session).release()
	clitest.Send(t, s, "And on")
	if done, _ := clitest.Next(t, s, soon, agent.EventDone); done.Text != "Done again." {
		t.Errorf("done = %q", done.Text)
	}
	if err := errors.Join(s.Close(), s.Close()); err != nil {
		t.Error(err)
	}
	if err := s.Send(t.Context(), "Late"); err == nil {
		t.Error("a closed session took a message")
	}
	if _, ok := <-s.Events(); ok {
		t.Error("an event after Close")
	}
}

func TestOpenRefuses(t *testing.T) {
	p := provider(t, "refused")
	open := func(resume string) error {
		_, err := p.Open(t.Context(), agent.Options{Dir: project, Resume: resume})
		return err
	}
	if err := open(recorded); !errors.Is(err, agent.ErrGone) {
		t.Errorf("a lost thread: %v", err)
	}
	if err := open(recorded); !errors.Is(err, agent.ErrInUse) {
		t.Errorf("a thread of another program: %v", err)
	}
	for _, loose := range []string{"never", "dangerFullAccess", "network", "folder", "auto_review"} {
		if err := open(""); err == nil || !strings.Contains(err.Error(), loose) {
			t.Errorf("%s: %v", loose, err)
		}
	}
}

func TestTalk(t *testing.T) {
	s := begin(t, provider(t, "talk"), agent.Options{Talk: &agent.Talk{
		System: "Be brief.", Search: true, MCP: &agent.MCP{Name: "lamp", URL: "http://127.0.0.1:1", Token: "invented-token"},
	}})
	clitest.Send(t, s, "Where is it?")
	done, before := clitest.Next(t, s, soon, agent.EventDone)
	expect(t, before, "tool lamp_status", "log note lamp.lamp_status", "tool web_search", "log search teal", "message Which lamp?")
	if done.Text != "Which lamp?" {
		t.Errorf("done = %q", done.Text)
	}
	if err := s.Close(); err != nil {
		t.Error(err)
	}
}

// Nothing is kept of a conversation, so it cannot go on in another child.
func TestTalkEndsWithItsChild(t *testing.T) {
	s := begin(t, provider(t, "talkcrash"), agent.Options{Talk: &agent.Talk{
		System: "Be brief.", Search: true, MCP: &agent.MCP{Name: "lamp", URL: "http://127.0.0.1:1", Token: "invented-token"},
	}})
	expect(t, clitest.Rest(t, s, soon))
	if s.Send(t.Context(), "Still there?") == nil {
		t.Error("a lost conversation took a message")
	}
}

// The chat and a quick question open at the same time and need different
// children. The first one must not end between its start and its thread.
func TestReplacedChildWaitsForTheThreadThatOpens(t *testing.T) {
	p := provider(t, "talk")
	first, err := p.talkServer(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.talkServer(t.Context(), "token")
	if err != nil || second == first {
		t.Fatalf("the same child for another token, %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if !first.alive() {
		t.Error("the child has ended before its thread was opened")
	}
	first.release()
	for range 100 {
		if !first.alive() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("a child that nobody needs goes on")
}

func TestCallTool(t *testing.T) {
	p := provider(t, "tools")
	for _, test := range []struct{ tool, want, problem string }{
		{"calendar.colours", `{"teal":1}`, ""},
		{"calendar.text", `[1,2]`, ""},
		{"calendar.words", `"two words"`, ""},
		{"calendar.broken", `{"isError":true}`, ""},
		{"calendar.gone", "", "thread not found"},
		{"calendar.back", `{}`, ""},
	} {
		var args any
		if test.tool == "calendar.colours" {
			args = map[string]int{"n": 1}
		}
		got, err := p.CallTool(t.Context(), "codex_apps", test.tool, args)
		if string(got) != test.want || (err == nil) != (test.problem == "") || err != nil && !strings.Contains(err.Error(), test.problem) {
			t.Errorf("%s = %s, %v", test.tool, got, err)
		}
	}
	if err := errors.Join(p.Close(), p.Close()); err != nil {
		t.Error(err)
	}
	if _, err := p.CallTool(t.Context(), "codex_apps", "calendar.late", nil); err == nil {
		t.Error("a closed provider called a tool")
	}
}

// A tool of the owner's own servers works outside the sandbox, so the card has to
// say what it would change.
func TestToolQuestion(t *testing.T) {
	var params requestParams
	if err := json.Unmarshal([]byte(`{"serverName":"desk","mode":"form","message":"Allow the desk MCP server to run tool \"edit\"?",
		"_meta":{"tool_name":"edit","tool_params":{"path":"notes.txt","new":"Lamp: teal","dry_run":false}},
		"requestedSchema":{"type":"object","properties":{}}}`), &params); err != nil {
		t.Fatal(err)
	}
	r := (&session{}).describeRequest("mcpServer/elicitation/request", params)
	if want := "desk: edit\ndry_run: false\nnew: Lamp: teal\npath: notes.txt"; r == nil || r.Detail != want || !r.Risky {
		t.Errorf("the card says %+v", r)
	}
	params.Meta.Tool = ""
	if r := (&session{}).describeRequest("mcpServer/elicitation/request", params); r.Detail != "desk\n"+params.Message {
		t.Errorf("without details the card says %q", r.Detail)
	}
}

func TestDescribeCommand(t *testing.T) {
	for _, test := range []struct {
		actions []action
		want    step
	}{
		{nil, step{kind: proto.LogCommand, texts: []string{"make"}}},
		{[]action{{Type: "listFiles"}}, step{kind: proto.LogCommand, texts: []string{"make"}}},
		{[]action{{Type: "read", Path: "a.go"}, {Type: "read", Path: "/work/lamp/b.go"}}, step{kind: proto.LogRead, texts: []string{"a.go, b.go"}}},
		{[]action{{Type: "search", Query: "teal", Path: "docs"}}, step{kind: proto.LogSearch, texts: []string{"teal"}}},
		{[]action{{Type: "read", Path: "a.go"}, {Type: "unknown"}}, step{kind: proto.LogCommand, texts: []string{"make"}}},
	} {
		got := describe(item{Type: "commandExecution", Command: "/bin/zsh -lc make", Actions: test.actions}, project)
		if got.kind != test.want.kind || !slices.Equal(got.texts, test.want.texts) {
			t.Errorf("%+v = %+v", test.actions, got)
		}
	}
}

func TestCheck(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "codex")
	for script, want := range map[string]error{"exit 0": nil, "echo Not logged in; exit 1": agent.ErrNotSignedIn} {
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := New(Options{Bin: bin}).Check(t.Context()); !errors.Is(err, want) {
			t.Errorf("%s: %v", script, err)
		}
	}
	if err := New(Options{Bin: "/nowhere/codex"}).Check(t.Context()); !errors.Is(err, agent.ErrNotInstalled) {
		t.Errorf("not installed: %v", err)
	}
}
