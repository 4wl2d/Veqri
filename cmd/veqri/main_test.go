package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/agenttest"
	"github.com/veqri/veqri/internal/config"
	"github.com/veqri/veqri/internal/console"
	"github.com/veqri/veqri/internal/proto"
)

// home makes an empty home folder whose core finds no agents on this computer
// and picks a free port.
func home(t *testing.T) config.Config {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("VEQRI_HOME", dir)
	t.Setenv("LC_ALL", "en_US.UTF-8")
	text := `{"listen":"127.0.0.1:0","codex":"/nowhere/codex","claude":"/nowhere/claude","whisper":"/nowhere/whisper-server"}`
	if err := os.WriteFile(config.File(dir), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func veqri(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(t.Context(), args, &out)
	return out.String(), err
}

func TestFlagsMayStandAnywhere(t *testing.T) {
	for _, args := range [][]string{
		{"-agent", "claude", "fix", "it"}, {"fix", "-agent", "claude", "it"}, {"fix", "it", "--agent=claude"},
	} {
		flags := flag.NewFlagSet("task", flag.ContinueOnError)
		agent := flags.String("agent", "", "")
		found, err := parse(env{out: t.Output()}, flags, args, 2)
		if err != nil || *agent != "claude" || !slices.Equal(found, []string{"fix", "it"}) {
			t.Errorf("%q: %q %q %v", args, *agent, found, err)
		}
	}
}

func TestMistakesShowHelp(t *testing.T) {
	home(t)
	for _, test := range []struct {
		args []string
		err  error
		says string
	}{
		{nil, errUsage, "veqri serve"},
		{[]string{"dance"}, errUsage, "veqri serve"},
		{[]string{"help"}, nil, "veqri serve"},
		{[]string{"--help"}, nil, "veqri serve"},
		{[]string{"status", "now"}, errUsage, "Too much: now"},
		{[]string{"status", "-loud"}, errUsage, "-loud"},
		{[]string{"project"}, errUsage, "add|list|remove"},
		{[]string{"project", "remove"}, errUsage, "NAME"},
		{[]string{"project", "add", "-h"}, flag.ErrHelp, "-alias"},
		{[]string{"tailnet", "sideways"}, errUsage, "up|down|status"},
		{[]string{"task"}, errUsage, "--project"},
	} {
		if out, err := veqri(t, test.args...); !errors.Is(err, test.err) || !strings.Contains(out, test.says) {
			t.Errorf("%q: %v, %q", test.args, err, out)
		}
	}
}

func TestCommandsSayThatTheCoreIsStopped(t *testing.T) {
	c := home(t)
	check := func(when string) {
		t.Helper()
		for _, args := range [][]string{{"status"}, {"pair"}, {"console"}, {"project", "list"}, {"tailnet", "up"}, {"task", "fix it"}} {
			if _, err := veqri(t, args...); !errors.Is(err, errStopped) || !strings.Contains(message(err), "veqri serve") {
				t.Errorf("%s, %q: %v", when, args, err)
			}
		}
	}
	check("before the first start")
	gone := httptest.NewServer(nil)
	gone.Close()
	if err := (control{URL: gone.URL, Token: "old", Lang: proto.English}).write(controlFile(c)); err != nil {
		t.Fatal(err)
	}
	check("after the core has ended")

	out, err := veqri(t, "doctor")
	if err != nil || !strings.Contains(out, "Not running") || strings.Count(out, "◆") != 3 {
		t.Errorf("doctor: %v\n%s", err, out)
	}
}

func TestLanguage(t *testing.T) {
	c := home(t)
	t.Setenv("LC_ALL", "ru_RU.UTF-8")
	if got := language(c); got != proto.Russian {
		t.Errorf("of the terminal: %q", got)
	}
	if err := (control{Lang: proto.English}).write(controlFile(c)); err != nil {
		t.Fatal(err)
	}
	if got := language(c); got != proto.English {
		t.Errorf("of the owner: %q", got)
	}
}

func TestNewLogAtEveryStart(t *testing.T) {
	c := home(t)
	for n := range oldLogs + 3 {
		log, done, err := openLog(c)
		if err != nil {
			t.Fatal(err)
		}
		log.Info("start", "n", n)
		done()
	}
	files, err := os.ReadDir(c.Logs())
	if err != nil || len(files) != oldLogs+1 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	for name, says := range map[string]string{"veqri.log": "n=7", "veqri.log.1": "n=6", "veqri.log.5": "n=2"} {
		text, err := os.ReadFile(filepath.Join(c.Logs(), name))
		if err != nil || !strings.Contains(string(text), says) {
			t.Errorf("%s: %q, %v", name, text, err)
		}
	}
}

func TestOtherUsersCannotReadTheLinkOfTheConsole(t *testing.T) {
	const link = "http://127.0.0.1:7420/#open=LIGHTHOUSE"
	cmd := browser(t.Context(), link)
	if args := strings.Join(cmd.Args, " "); strings.Contains(args, "LIGHTHOUSE") {
		t.Errorf("anybody can see %q", args)
	}
	if script, err := io.ReadAll(cmd.Stdin); err != nil || !strings.Contains(string(script), `"`+link+`"`) {
		t.Errorf("the browser gets %q, %v", script, err)
	}
}

func TestDoctorSaysWhatKeepsAnAgentFromWorking(t *testing.T) {
	codex := agenttest.New(proto.Codex)
	for says, err := range map[string]error{
		"Ready":                        nil,
		"codex login":                  agent.ErrNotSignedIn,
		"/home/anna/.codex/rules/mine": &agent.RulesError{File: "/home/anna/.codex/rules/mine"},
	} {
		codex.FailCheck(err)
		part := agentPart(t.Context(), env{lang: proto.English}, codex, "codex login")
		if !strings.Contains(part.Text, says) || (part.State == console.Works) != (err == nil) {
			t.Errorf("%v: %+v", err, part)
		}
	}
}

// TestTask watches a task that asks something and then fails or ends.
func TestTask(t *testing.T) {
	c := home(t)
	at := time.Now()
	log := []proto.LogEntry{{Seq: 1, At: at, Kind: proto.LogYou, Text: "fix the lamp"}, {Seq: 2, At: at, Kind: proto.LogCommand, Text: "go test\nok"}}
	for name, last := range map[string]proto.TaskDetail{
		"done":    {Task: proto.Task{State: proto.TaskDone}, Log: log, Result: "The lamp works."},
		"failed":  {Task: proto.Task{State: proto.TaskFailed}, Log: log, Error: "Out of quota."},
		"stopped": {Task: proto.Task{State: proto.TaskCancelled}, Log: log},
	} {
		t.Run(name, func(t *testing.T) {
			states := []proto.TaskDetail{
				{Task: proto.Task{State: proto.TaskRunning}, Log: log[:1]},
				{Task: proto.Task{State: proto.TaskWaiting}, Log: log, Request: &proto.AgentRequest{ID: "r1", Title: "Run a command", Detail: "git push"}},
				{Task: proto.Task{State: proto.TaskWaiting}, Log: log, Request: &proto.AgentRequest{ID: "r1", Title: "Run a command", Detail: "git push"}},
				last,
			}
			if name != "done" {
				states = states[3:]
			}
			var started string
			mux := http.NewServeMux()
			mux.HandleFunc("GET /console/api/projects", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"projects":[{"id":"p1","name":"lighthouse","aliases":["маяк"],"dir":"/w/lighthouse"},{"id":"p2","name":"tea","aliases":[],"dir":"/w/tea"}],` +
					`"agents":[{"id":"codex","label":"Codex","ready":false},{"id":"claude","label":"Claude","ready":true}]}`))
			})
			mux.HandleFunc("POST /console/api/tasks", func(w http.ResponseWriter, r *http.Request) {
				var body bytes.Buffer
				_, _ = body.ReadFrom(r.Body)
				started = body.String() + r.Header.Get("Authorization")
				_, _ = w.Write([]byte(`{"taskId":"t1"}`))
			})
			mux.HandleFunc("GET /console/api/tasks/t1", func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, states[0])
				if len(states) > 1 {
					states = states[1:]
				}
			})
			core := httptest.NewServer(mux)
			defer core.Close()
			if err := (control{URL: core.URL, Token: "secret", Lang: proto.English}).write(controlFile(c)); err != nil {
				t.Fatal(err)
			}
			out, err := veqri(t, "task", "fix", "the lamp", "--project", "МАЯК")
			if started != `{"agent":"claude","projectId":"p1","text":"fix the lamp"}Bearer secret` {
				t.Errorf("started %s", started)
			}
			switch name {
			case "done":
				for _, once := range []string{"fix the lamp", "go test", "◆ Run a command", "git push"} {
					if strings.Count(out, once) != 1 {
						t.Errorf("%q is there %d times in\n%s", once, strings.Count(out, once), out)
					}
				}
				if err != nil || !strings.HasSuffix(out, "\nThe lamp works.\n") {
					t.Errorf("%v\n%s", err, out)
				}
			case "failed":
				if err == nil || err.Error() != "Out of quota." {
					t.Error(err)
				}
			case "stopped":
				if err == nil || err.Error() != "the task was stopped" {
					t.Error(err)
				}
			}
		})
	}
}

func writeJSON(w http.ResponseWriter, value any) { _ = json.NewEncoder(w).Encode(value) }
