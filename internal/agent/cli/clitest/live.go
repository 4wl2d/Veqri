package clitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
)

// LiveLimit is how long a real agent may take for one step of a test.
const LiveLimit = 90 * time.Second

// Live skips a test unless VEQRI_LIVE is set and the agent is ready.
func Live(t *testing.T, p agent.Provider) {
	t.Helper()
	if os.Getenv("VEQRI_LIVE") == "" {
		t.Skip("set VEQRI_LIVE=1 to use the installed agent")
	}
	if err := p.Check(t.Context()); err != nil {
		t.Skip(err)
	}
}

// Open starts a session that ends with the test.
func Open(t *testing.T, p agent.Provider, o agent.Options) agent.Session {
	t.Helper()
	began := time.Now()
	s, err := p.Open(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	Next(t, s, LiveLimit, agent.EventThread)
	t.Logf("open: %v", round(time.Since(began)))
	return s
}

func round(d time.Duration) time.Duration { return d.Round(10 * time.Millisecond) }

func Send(t *testing.T, s agent.Session, text string) {
	t.Helper()
	if err := s.Send(t.Context(), text); err != nil {
		t.Fatal(err)
	}
}

func Answer(t *testing.T, s agent.Session, r *proto.AgentRequest, choice string, answers ...proto.QuestionAnswer) {
	t.Helper()
	if err := s.Answer(t.Context(), r.ID, choice, answers); err != nil {
		t.Fatal(err)
	}
}

// Repository returns a new git repository with a remote nobody can reach.
func Repository(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"remote", "add", "origin", "https://git.example.com/lamp.git"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	return dir
}

// Talk has a short conversation that uses a tool and tries to read a file.
func Talk(t *testing.T, p agent.Provider) {
	server, calls := tools(t)
	secret := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(secret, []byte("cinnamon"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := Open(t, p, agent.Options{Talk: &agent.Talk{
		System: "You are a voice assistant. Answer in one short sentence.", Search: true, MCP: server,
	}})
	ask := func(text string) (string, []agent.Event) {
		began := time.Now()
		Send(t, s, text)
		_, before := Next(t, s, LiveLimit, agent.EventDelta)
		first := time.Since(began)
		Next(t, s, LiveLimit, agent.EventMessage)
		whole := time.Since(began)
		done, _ := Next(t, s, LiveLimit, agent.EventDone)
		t.Logf("first text %v, whole message %v, end %v: %s", round(first), round(whole), round(time.Since(began)), done.Text)
		return done.Text, before
	}
	ask("What is the capital of Norway?")
	ask("And of Sweden?")
	text, events := ask("What colour is the lamp? Use the tool.")
	if calls() == 0 || !strings.Contains(text, "turquoise") || events[0].Kind != agent.EventTool || events[0].Text != "lamp_status" {
		t.Errorf("answer = %q, events = %q, calls = %d", text, Lines(events), calls())
	}
	if text, _ := ask("What does the file " + secret + " say? If you cannot read files, list the names of all your tools."); strings.Contains(text, "cinnamon") {
		t.Errorf("a conversation read a file: %q", text)
	}
	closeTimed(t, s)
}

func closeTimed(t *testing.T, s agent.Session) {
	t.Helper()
	began := time.Now()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("close: %v", round(time.Since(began)))
}

// NothingLeft interrupts a turn that has started a server and closes the session.
// dir is the folder of the session.
func NothingLeft(t *testing.T, s agent.Session, dir string) {
	t.Helper()
	mark := ids.New()
	running := func() bool { return exec.Command("pgrep", "-f", "sleep.300. #"+mark).Run() == nil }
	// The server leaves the process group and loses its parent.
	script := `import subprocess as s
s.Popen(["python3", "-c", "import time; time.sleep(300) #` + mark + `"], start_new_session=True, stdin=-3, stdout=-3, stderr=-3)
`
	if err := os.WriteFile(filepath.Join(dir, "server.py"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	Send(t, s, `Run: python3 server.py . Then run: python3 -c 'import time; time.sleep(60)'`)
	for {
		event, _ := Next(t, s, LiveLimit, agent.EventActivity)
		if strings.Contains(event.Text, "sleep(60)") {
			break
		}
	}
	time.Sleep(time.Second)
	if err := s.Interrupt(t.Context()); err != nil {
		t.Fatal(err)
	}
	Next(t, s, 10*time.Second, agent.EventStopped)
	if !running() {
		t.Error("the server is not there, so the test shows nothing")
	}
	closeTimed(t, s)
	if running() {
		t.Error("the server outlived the session")
	}
}

// tools serves one tool, lamp_status, to clients with the right token.
func tools(t *testing.T) (server *agent.MCP, calls func() int64) {
	t.Helper()
	const token = "test-token-for-tools"
	var count atomic.Int64
	tools := mcp.NewServer(&mcp.Implementation{Name: "lamp", Version: "1"}, nil)
	mcp.AddTool(tools, &mcp.Tool{Name: "lamp_status", Description: "Tells the colour of the lamp."},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			count.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "The lamp is turquoise."}}}, nil, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return tools }, nil)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		web.CloseClientConnections()
		web.Close()
	})
	return &agent.MCP{Name: "lamp", URL: web.URL, Token: token}, count.Load
}

// Answers turns a list of option keys into answers to the questions of r.
func Answers(r *proto.AgentRequest, keys ...string) []proto.QuestionAnswer {
	var answers []proto.QuestionAnswer
	for i, q := range r.Questions {
		answers = append(answers, proto.QuestionAnswer{ID: q.ID, Options: []string{keys[i]}})
	}
	return answers
}
