package claude

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/cli/clitest"
	"github.com/veqri/veqri/internal/proto"
)

const (
	soon     = 5 * time.Second
	recorded = "0b0e7c52-6f0e-4a1e-9a53-1f1f6f1c0001" // the session id in testdata
)

func TestMain(m *testing.M) { clitest.Main(m) }

// replay opens a session with the recorded agent.
func replay(t *testing.T, script string, o agent.Options) (agent.Session, error) {
	t.Helper()
	p := New(Options{Bin: clitest.Agent(t, script), Log: slog.New(slog.DiscardHandler)})
	s, err := p.Open(t.Context(), o)
	if err == nil {
		t.Cleanup(func() { _ = s.Close() })
		if thread, _ := clitest.Next(t, s, soon, agent.EventThread); thread.Text != s.Thread() {
			t.Errorf("thread = %q, want %q", thread.Text, s.Thread())
		}
	}
	return s, err
}

func project(t *testing.T, script string) agent.Session {
	t.Helper()
	dir := t.TempDir()
	s, err := replay(t, script, agent.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestWork(t *testing.T) {
	s, err := replay(t, "work", agent.Options{Dir: "/"})
	if err != nil {
		t.Fatal(err)
	}
	s.(*session).dir = "/work/lamp" // the folder of the recording
	clitest.Send(t, s, "Paint the lamp")

	network, before := clitest.Next(t, s, soon, agent.EventRequest)
	want := []string{"thread " + recorded, "activity edit colour.txt", "log edit colour.txt", "activity command curl -s https://example.com -o /dev/null"}
	if got := clitest.Lines(before); !slices.Equal(got, want) {
		t.Errorf("events = %q\nwant %q", got, want)
	}
	if r := network.Request; r.Kind != proto.RequestNetwork || r.Detail != "example.com" || r.Reason != "curl -s https://example.com -o /dev/null" || r.Risky {
		t.Errorf("request = %+v", r)
	}
	joined(t, s, network.Request)
	clitest.Answer(t, s, network.Request, agent.ChoiceSession)

	push, before := clitest.Next(t, s, soon, agent.EventRequest)
	want = []string{"log command curl -s https://example.com -o /dev/null", "activity command git push origin HEAD"}
	if got := clitest.Lines(before); !slices.Equal(got, want) {
		t.Errorf("events = %q\nwant %q", got, want)
	}
	r := push.Request
	if r.Kind != proto.RequestCommand || r.Detail != "git push origin HEAD" || r.Reason != "Push the branch" || !r.Risky {
		t.Errorf("request = %+v", r)
	}
	if err := s.Answer(t.Context(), r.ID, agent.ChoiceSession, nil); err == nil {
		t.Error("a risky command was allowed for the whole session")
	}
	clitest.Answer(t, s, r, agent.ChoiceDeny)

	done, before := clitest.Next(t, s, soon, agent.EventDone)
	if got, want := clitest.Lines(before), []string{"activity", "delta The lamp is teal.", "message The lamp is teal."}; !slices.Equal(got, want) {
		t.Errorf("events = %q\nwant %q", got, want)
	}
	if done.Text != "The lamp is teal." {
		t.Errorf("done = %q", done.Text)
	}
}

// Claude remembers a host that was allowed and runs the next push to it without a
// question. So every push is a question of its own, and the card for a host does
// not promise "once".
func TestPushAsksEveryTime(t *testing.T) {
	const push = "git push https://code.example/lamp.git HEAD"
	s := project(t, "push")
	clitest.Send(t, s, "Push it")
	host, _ := clitest.Next(t, s, soon, agent.EventRequest)
	var keys []string
	for _, choice := range host.Request.Choices {
		keys = append(keys, choice.Key)
	}
	if want := []string{agent.ChoiceSession, agent.ChoiceDeny, agent.ChoiceStop}; host.Request.Detail != "code.example" || !slices.Equal(keys, want) {
		t.Errorf("%s offers %q, want %q", host.Request.Detail, keys, want)
	}
	clitest.Answer(t, s, host.Request, agent.ChoiceSession)
	for _, choice := range []string{agent.ChoiceOnce, agent.ChoiceDeny} {
		asked, _ := clitest.Next(t, s, soon, agent.EventRequest)
		if r := asked.Request; r.Kind != proto.RequestCommand || r.Detail != push || !r.Risky {
			t.Errorf("request = %+v", r)
		}
		clitest.Answer(t, s, asked.Request, choice)
	}
	clitest.Next(t, s, soon, agent.EventDone)
}

// What was allowed once is over when the command is.
func TestOnceIsOnce(t *testing.T) {
	s := project(t, "once")
	clitest.Send(t, s, "Push it")
	command, _ := clitest.Next(t, s, soon, agent.EventRequest)
	clitest.Answer(t, s, command.Request, agent.ChoiceOnce)
	host, _ := clitest.Next(t, s, soon, agent.EventRequest)
	if host.Request.Kind != proto.RequestNetwork || host.Request.Detail != "code.example" {
		t.Errorf("request = %+v", host.Request)
	}
	clitest.Answer(t, s, host.Request, agent.ChoiceDeny)
	clitest.Next(t, s, soon, agent.EventDone)
}

func TestGuard(t *testing.T) {
	const dir = "/work/lamp"
	for _, test := range []struct {
		tool, input string
		asks        bool
	}{
		{"Bash", `{"command":"python3 - <<'EOF'\nprint(\"it's done\")\nEOF"}`, false},
		{"Bash", `{"command":"rm -rf build && npm test"}`, false},
		{"Bash", `{"command":"ls","dangerouslyDisableSandbox":true}`, true},
		{"Bash", `{"command":"npx vercel --prod"}`, true},
		{"Write", `{"file_path":"/work/lamp/a.txt"}`, false},
		{"Write", `{"file_path":"/work/desk/a.txt"}`, true},
		{"WebFetch", `{"url":"https://example.com"}`, true},
		{"mcp__desk__list_lamps", `{}`, false},
		{"mcp__desk__deploy_lamp", `{}`, true},
	} {
		if guard(test.tool, []byte(test.input), dir) != test.asks {
			t.Errorf("%s %s: asks = %v", test.tool, test.input, !test.asks)
		}
	}
}

// joined waits until a second call has asked for the same thing.
func joined(t *testing.T, x agent.Session, r *proto.AgentRequest) {
	t.Helper()
	s := x.(*session)
	clitest.Until(t, "the second call", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.open[r.ID].calls) == 2
	})
}

func TestQuestionAndSecondMessage(t *testing.T) {
	s := project(t, "question")
	clitest.Send(t, s, "Ask me")
	asked, _ := clitest.Next(t, s, soon, agent.EventRequest)
	r := asked.Request
	if r.Kind != proto.RequestQuestion || len(r.Questions) != 2 || r.Questions[0].Text != "Which colour?\nRed: Warm" ||
		r.Questions[0].Options[1].Label != "Blue" || r.Questions[0].Multi || !r.Questions[1].Multi || !r.Questions[0].Free {
		t.Fatalf("request = %+v", r)
	}
	colour := proto.QuestionAnswer{ID: r.Questions[0].ID, Text: " Green "}
	if err := s.Answer(t.Context(), r.ID, agent.ChoiceAnswer, []proto.QuestionAnswer{colour}); err == nil {
		t.Error("half of the answers were enough")
	}
	rooms := proto.QuestionAnswer{ID: r.Questions[1].ID, Options: []string{"2", "1"}}
	if err := s.Answer(t.Context(), r.ID, agent.ChoiceAnswer, []proto.QuestionAnswer{colour, rooms}); err != nil {
		t.Fatal(err)
	}
	clitest.Next(t, s, soon, agent.EventMessage)
	clitest.Send(t, s, "And the desk")
	// The agent finished before it read the second message, so the work goes on.
	done, before := clitest.Next(t, s, soon, agent.EventDone)
	if done.Text != "The desk too." || len(before) != 1 {
		t.Errorf("done = %q after %q", done.Text, clitest.Lines(before))
	}
}

func TestInterrupt(t *testing.T) {
	s := project(t, "interrupt")
	if err := s.Interrupt(t.Context()); err != nil {
		t.Errorf("interrupt without a turn: %v", err)
	}
	clitest.Send(t, s, "Push it")
	asked, _ := clitest.Next(t, s, soon, agent.EventRequest)
	if err := s.Interrupt(t.Context()); err != nil {
		t.Fatal(err)
	}
	if gone, _ := clitest.Next(t, s, soon, agent.EventWithdraw); gone.Text != asked.Request.ID {
		t.Errorf("withdrawn = %q", gone.Text)
	}
	clitest.Next(t, s, soon, agent.EventStopped)
	if err := s.Answer(t.Context(), asked.Request.ID, agent.ChoiceOnce, nil); !errors.Is(err, agent.ErrNotOpen) {
		t.Errorf("a late answer: %v", err)
	}

	clitest.Send(t, s, "Do not push")
	if err := s.Interrupt(t.Context()); err != nil {
		t.Fatal(err)
	}
	clitest.Next(t, s, soon, agent.EventStopped) // the agent never saw the message

	clitest.Send(t, s, "Still there?")
	if done, _ := clitest.Next(t, s, soon, agent.EventDone); done.Text != "Yes." {
		t.Errorf("done = %q", done.Text)
	}
}

func TestCrash(t *testing.T) {
	s := project(t, "crash")
	clitest.Send(t, s, "Push it")
	asked, _ := clitest.Next(t, s, soon, agent.EventRequest)
	if rest := clitest.Lines(clitest.Rest(t, s, soon)); !slices.Equal(rest, []string{"withdraw " + asked.Request.ID}) {
		t.Errorf("events = %q", rest)
	}
	if s.Send(t.Context(), "Again") == nil || s.Interrupt(t.Context()) != nil || s.Close() != nil {
		t.Error("an ended session does not behave")
	}
}

func TestOpenRefuses(t *testing.T) {
	if _, err := replay(t, "gone", agent.Options{Dir: t.TempDir(), Resume: recorded}); !errors.Is(err, agent.ErrGone) {
		t.Errorf("a lost conversation: %v", err)
	}
	if _, err := replay(t, "loose", agent.Options{Dir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "bypassPermissions") {
		t.Errorf("a mode without questions: %v", err)
	}
}

func TestSignedOut(t *testing.T) {
	s := project(t, "signedout")
	clitest.Send(t, s, "Hello")
	failed, before := clitest.Next(t, s, soon, agent.EventFailed)
	if failed.Text != "Please run /login" || slices.ContainsFunc(before, func(e agent.Event) bool { return e.Kind == agent.EventMessage }) {
		t.Errorf("failed = %q after %q", failed.Text, clitest.Lines(before))
	}
}

func TestTalk(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	t.Setenv("HOME", t.TempDir())
	s, err := replay(t, "talk", agent.Options{Talk: &agent.Talk{
		System: "Be brief.", MCP: &agent.MCP{Name: "lamp", URL: "http://127.0.0.1:1", Token: "invented-token"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(temp, "veqri-*")); len(left) > 0 {
		t.Errorf("the token is still on disk: %v", left)
	}
	clitest.Send(t, s, "What is on my desk?")
	done, before := clitest.Next(t, s, soon, agent.EventDone)
	want := []string{"thread " + recorded, "tool lamp_status", "log note lamp.lamp_status", "delta A teal lamp.", "message A teal lamp."}
	if got := clitest.Lines(before); !slices.Equal(got, want) || done.Text != "A teal lamp." {
		t.Errorf("events = %q\nwant %q", got, want)
	}
}

func TestLaunch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	server := &agent.MCP{Name: "lamp", URL: "http://127.0.0.1:1", Token: "invented-token"}
	l, err := talk(agent.Options{Talk: &agent.Talk{System: "Be brief.", MCP: server}})
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(l.command.Args, "|")
	for _, want := range []string{"|--model|haiku|", "|--tools||", "|--allowedTools|mcp__lamp|", "|--setting-sources||", "|--strict-mcp-config|", "|--permission-mode|dontAsk|", "|--no-session-persistence|"} {
		if !strings.Contains(args+"|", want) {
			t.Errorf("no %q in %q", want, args)
		}
	}
	if strings.Contains(args, "Be brief") || strings.Contains(args, server.Token) {
		t.Errorf("private text in the arguments: %q", args)
	}

	// A task is done when its last command is.
	if l, err = work(agent.Options{Dir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	var settings struct{ Env map[string]string }
	at := slices.Index(l.command.Args, "--settings")
	if err := json.Unmarshal([]byte(l.command.Args[at+1]), &settings); err != nil || settings.Env["CLAUDE_CODE_DISABLE_BACKGROUND_TASKS"] != "1" {
		t.Errorf("commands may stay in the background: %v, %v", settings, err)
	}
	for _, limit := range []string{"BASH_DEFAULT_TIMEOUT_MS", "BASH_MAX_TIMEOUT_MS"} {
		if ms, _ := strconv.Atoi(settings.Env[limit]); time.Duration(ms)*time.Millisecond < 30*time.Minute {
			t.Errorf("%s = %q is too short for a long build", limit, settings.Env[limit])
		}
	}
	// Claude has other tools that reach the owner's sessions and devices unasked.
	at = slices.Index(l.command.Args, "--tools")
	if at < 0 || !slices.Contains(strings.Split(l.command.Args[at+1], ","), "Bash") {
		t.Errorf("a task may use any tool of Claude: %q", l.command.Args)
	}

	file, err := mcpFile(server)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(file)
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v", info.Mode(), err)
	}
}

func TestCheck(t *testing.T) {
	for name, test := range map[string]struct {
		script string
		want   error
	}{
		"signed in":  {`echo '{"loggedIn": true}'`, nil},
		"signed out": {`echo '{"loggedIn": false}'; exit 1`, agent.ErrNotSignedIn},
	} {
		bin := filepath.Join(t.TempDir(), "claude")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+test.script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := New(Options{Bin: bin}).Check(t.Context()); !errors.Is(err, test.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := New(Options{Bin: "/nowhere/claude"}).Check(t.Context()); !errors.Is(err, agent.ErrNotInstalled) {
		t.Errorf("not installed: %v", err)
	}
}
