package cli

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const roleVar = "CLI_TEST_ROLE"

// TestMain lets this binary play the programs that the tests start.
func TestMain(m *testing.M) {
	switch os.Getenv(roleVar) {
	case "":
		os.Exit(m.Run())
	case "agent": // leaves a server behind and ends when it is asked to
		child("launcher").Run()
		wait()
	case "launcher":
		child("server").Start()
	case "server":
		fmt.Println(os.Getpid())
		time.Sleep(time.Minute)
	case "deaf":
		signal.Ignore(syscall.SIGTERM)
		fmt.Println(os.Getpid())
		time.Sleep(time.Minute)
	case "echo":
		wait()
	case "core": // dies while its agent works
		p, err := Start(Command{Bin: os.Args[0], Env: []string{roleVar + "=server"}})
		if err != nil {
			fmt.Println(err)
			return
		}
		p.Read(func(line []byte) {
			fmt.Printf("%s\n", line)
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		})
	}
}

func child(role string) *exec.Cmd {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), roleVar+"="+role)
	cmd.Stdout = os.Stdout
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}

func wait() {
	buffer := make([]byte, 1024)
	for {
		n, err := os.Stdin.Read(buffer)
		if err != nil {
			return
		}
		os.Stdout.Write(buffer[:n])
	}
}

func start(t *testing.T, role string, env ...string) (*Process, <-chan string) {
	t.Helper()
	p, err := Start(Command{Bin: os.Args[0], Env: append(env, roleVar+"="+role)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Stop)
	lines := make(chan string, 10)
	go p.Read(func(line []byte) { lines <- string(line) })
	return p, lines
}

func number(t *testing.T, lines <-chan string) int {
	t.Helper()
	select {
	case line := <-lines:
		pid, err := strconv.Atoi(line)
		if err != nil {
			t.Fatal(err)
		}
		return pid
	case <-time.After(5 * time.Second):
		t.Fatal("the program has not started")
		return 0
	}
}

func alive(pid int) bool {
	for range 50 {
		if syscall.Kill(pid, 0) != nil {
			return false
		}
		time.Sleep(20 * time.Millisecond) // a killed process stays until it is collected
	}
	return true
}

func TestStopEndsOrphans(t *testing.T) {
	p, lines := start(t, "agent")
	server := number(t, lines)
	p.Stop()
	p.Stop()
	if alive(server) {
		t.Error("a server without a parent is still running")
	}
	if err := p.Write("late"); err == nil {
		t.Error("a write after the end")
	}
}

func TestAgentEndsWithTheCore(t *testing.T) {
	core := child("core")
	core.Stdout = nil
	out, err := core.Output()
	pid, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	if err == nil || pid == 0 {
		t.Fatalf("the core did not get as far as its death: %q, %v", out, err)
	}
	if alive(pid) {
		t.Error("the agent goes on without the core")
	}
}

func TestKillMarked(t *testing.T) {
	p, _ := start(t, "echo")
	one, first := start(t, "server")
	_, second := start(t, "server")
	ends, stays := number(t, first), number(t, second)
	p.KillMarked(one.mark)
	if alive(ends) || !alive(stays) {
		t.Error("only the marked program had to end")
	}
}

func TestStopEndsDeaf(t *testing.T) {
	t.Parallel()
	p, lines := start(t, "deaf")
	pid := number(t, lines)
	p.Stop()
	if alive(pid) {
		t.Error("a program that ignores signals is still running")
	}
}

func TestWrite(t *testing.T) {
	p, lines := start(t, "echo")
	if err := p.Write(map[string]string{"text": "two\nlines"}); err != nil {
		t.Fatal(err)
	}
	if line := <-lines; line != `{"text":"two\nlines"}` {
		t.Errorf("line = %s", line)
	}
}

func TestEnviron(t *testing.T) {
	for name, value := range map[string]string{
		"CLAUDE_CODE_SESSION_ID": "1", "CLAUDECODE": "1", "ANTHROPIC_BASE_URL": "http://127.0.0.1:1",
		"CODEX_SANDBOX": "1", "VEQRI_TOKEN": "1", "CODEX_HOME": "/work/codex", "LAMP": "teal", "PATH": "/usr/bin",
	} {
		t.Setenv(name, value)
	}
	env := Environ()
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "CLAUDE") || strings.HasPrefix(name, "ANTHROPIC") || name == "CODEX_SANDBOX" || name == "VEQRI_TOKEN" {
			t.Errorf("%s is passed on", name)
		}
	}
	if !slices.Contains(env, "CODEX_HOME=/work/codex") || !slices.Contains(env, "LAMP=teal") {
		t.Error("the owner's variables are lost")
	}
	if !slices.Contains(env, "npm_config_update_notifier=false") {
		t.Error("npm asks for the network to look for a new version of itself")
	}
	if !slices.ContainsFunc(env, func(entry string) bool {
		return strings.HasPrefix(entry, "PATH=/usr/bin:") && strings.Contains(entry, "/opt/homebrew/bin")
	}) {
		t.Error("the usual places are not in PATH")
	}
}
