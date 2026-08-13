package stdio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreagents "github.com/veqri/veqri/core/agents"
	"github.com/veqri/veqri/core/tasks"
)

func TestHelperProcess(t *testing.T) {
	mode := os.Getenv("VEQRI_STDIO_HELPER")
	if mode == "" {
		return
	}
	var request Request
	if err := json.NewDecoder(os.Stdin).Decode(&request); err != nil {
		os.Exit(11)
	}
	if request.Type != "run" || request.Version != 1 || request.Task.ID == "" {
		os.Exit(12)
	}
	switch mode {
	case "success":
		_, _ = fmt.Fprintln(os.Stdout, `{"type":"progress","progress":{"percent":25,"message":"started"}}`)
		_, _ = fmt.Fprintf(os.Stdout, `{"type":"result","result":{"structured":{"task_id":%q},"written_summary":"complete","spoken_summary":"complete","artifacts":null,"partial":false}}`+"\n", request.Task.ID)
	case "cwd":
		workingDirectory, err := os.Getwd()
		if err != nil {
			os.Exit(15)
		}
		structured, err := json.Marshal(map[string]string{"working_directory": workingDirectory})
		if err != nil {
			os.Exit(16)
		}
		if err := json.NewEncoder(os.Stdout).Encode(Frame{Type: "result", Result: &coreagents.Result{
			Structured: structured, WrittenSummary: workingDirectory, SpokenSummary: "complete",
		}}); err != nil {
			os.Exit(17)
		}
	case "sleep":
		_, _ = fmt.Fprintln(os.Stdout, `{"type":"progress","progress":{"percent":1,"message":"sleeping"}}`)
		time.Sleep(10 * time.Second)
	case "large":
		_, _ = fmt.Fprint(os.Stdout, strings.Repeat("x", 4096))
	case "fail":
		_, _ = fmt.Fprint(os.Stderr, strings.Repeat("stdio-error-secret-must-not-persist", 1000))
		os.Exit(14)
	default:
		os.Exit(13)
	}
	os.Exit(0)
}

func newHelperRunner(t *testing.T, mode string, configure func(*Config)) *Runner {
	t.Helper()
	config := Config{
		Command: os.Args[0], Args: []string{"-test.run=TestHelperProcess"},
		Environment: map[string]string{"VEQRI_STDIO_HELPER": mode},
		Definition:  coreagents.Definition{ID: "helper"},
	}
	if configure != nil {
		configure(&config)
	}
	runner, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	return runner
}

func TestRunnerUsesStructuredJSONProtocol(t *testing.T) {
	runner := newHelperRunner(t, "success", nil)
	var progress []coreagents.Progress
	result, err := runner.Run(context.Background(), tasks.Task{ID: "task-stdio"}, func(value coreagents.Progress) {
		progress = append(progress, value)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(progress) != 1 || progress[0].Percent != 25 {
		t.Fatalf("progress = %#v", progress)
	}
	if result.WrittenSummary != "complete" || string(result.Structured) != `{"task_id":"task-stdio"}` {
		t.Fatalf("result = %#v", result)
	}
	definition := runner.Definition()
	if definition.ExecutionMode != coreagents.ModeStdio || !definition.SupportsCancellation || !definition.SupportsStreaming {
		t.Fatalf("definition = %#v", definition)
	}
	if runner.CancellationScope() == "" {
		t.Fatal("cancellation scope was not reported")
	}
}

func TestRunnerCancellationKillsProcess(t *testing.T) {
	runner := newHelperRunner(t, "sleep", nil)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := runner.Run(ctx, tasks.Task{ID: "cancel-stdio"}, func(coreagents.Progress) {
			select {
			case <-started:
			default:
				close(started)
			}
		})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("helper did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stdio agent was not cancelled")
	}
}

func TestRunnerEnforcesOutputLimit(t *testing.T) {
	runner := newHelperRunner(t, "large", func(config *Config) {
		config.MaxOutputBytes = 128
	})
	_, err := runner.Run(context.Background(), tasks.Task{ID: "large-stdio"}, nil)
	if !errors.Is(err, ErrOutputLimit) || !errors.Is(err, ErrProtocol) {
		t.Fatalf("Run error = %v", err)
	}
}

func TestRunnerDoesNotExposeStderrOnProcessFailure(t *testing.T) {
	runner := newHelperRunner(t, "fail", nil)
	_, err := runner.Run(context.Background(), tasks.Task{ID: "failed-stdio"}, nil)
	if err == nil || !strings.Contains(err.Error(), "code 14") || strings.Contains(err.Error(), "stdio-error-secret") {
		t.Fatalf("Run error exposed stdio stderr: %v", err)
	}
}

func TestNewRejectsShellInterpreter(t *testing.T) {
	if _, err := New(Config{Command: "sh", Args: []string{"-c", "echo unsafe"}}); !errors.Is(err, ErrShellUnsupported) {
		t.Fatalf("New error = %v", err)
	}
}

func TestRunnerUsesPerTaskWorkingDirectoryInsideAllowedRoot(t *testing.T) {
	allowedRoot := t.TempDir()
	project := filepath.Join(allowedRoot, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	runner := newHelperRunner(t, "cwd", func(config *Config) {
		config.WorkingDirectory = allowedRoot
		config.AllowedWorkingDirectories = []string{allowedRoot}
	})
	canonicalProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	for name, input := range map[string]string{
		"routing":   `{"routing":{"working_directory":` + quotedJSON(project) + `}}`,
		"top-level": `{"working_directory":` + quotedJSON(project) + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			result, runErr := runner.Run(context.Background(), tasks.Task{ID: "cwd-" + name, Input: json.RawMessage(input)}, nil)
			if runErr != nil {
				t.Fatal(runErr)
			}
			if result.WrittenSummary != canonicalProject {
				t.Fatalf("helper working directory = %q, want %q", result.WrittenSummary, canonicalProject)
			}
		})
	}
}

func TestRunnerKeepsFixedWorkingDirectoryAsDefault(t *testing.T) {
	fixed := t.TempDir()
	runner := newHelperRunner(t, "cwd", func(config *Config) {
		config.WorkingDirectory = fixed
	})
	result, err := runner.Run(context.Background(), tasks.Task{ID: "fixed-cwd", Input: json.RawMessage(`{"prompt":"status"}`)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(fixed)
	if err != nil {
		t.Fatal(err)
	}
	if result.WrittenSummary != want {
		t.Fatalf("helper working directory = %q, want %q", result.WrittenSummary, want)
	}
}

func TestRunnerRevalidatesDefaultWorkingDirectory(t *testing.T) {
	parent := t.TempDir()
	inside := filepath.Join(parent, "inside")
	outside := t.TempDir()
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	selected := filepath.Join(parent, "selected")
	if err := os.Symlink(inside, selected); err != nil {
		t.Skipf("create directory symlink: %v", err)
	}
	runner := newHelperRunner(t, "cwd", func(config *Config) {
		config.WorkingDirectory = selected
		config.AllowedWorkingDirectories = []string{parent}
	})
	if err := os.Remove(inside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, inside); err != nil {
		t.Skipf("replace default directory with symlink: %v", err)
	}
	_, err := runner.Run(context.Background(), tasks.Task{ID: "default-symlink-swap"}, nil)
	if !errors.Is(err, ErrWorkingDirectory) {
		t.Fatalf("Run error = %v, want ErrWorkingDirectory", err)
	}
}

func TestRunnerRejectsSiblingPrefixWorkingDirectoryEscape(t *testing.T) {
	parent := t.TempDir()
	allowedRoot := filepath.Join(parent, "project")
	sibling := filepath.Join(parent, "project-escape")
	for _, directory := range []string{allowedRoot, sibling} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runner := newHelperRunner(t, "success", func(config *Config) {
		config.AllowedWorkingDirectories = []string{allowedRoot}
	})
	_, err := runner.Run(context.Background(), tasks.Task{
		ID: "sibling-escape", Input: json.RawMessage(`{"working_directory":` + quotedJSON(sibling) + `}`),
	}, nil)
	if !errors.Is(err, ErrWorkingDirectory) {
		t.Fatalf("Run error = %v, want ErrWorkingDirectory", err)
	}
}

func TestRunnerRejectsMissingAndSymlinkEscapedWorkingDirectories(t *testing.T) {
	allowedRoot := t.TempDir()
	outside := t.TempDir()
	runner := newHelperRunner(t, "success", func(config *Config) {
		config.AllowedWorkingDirectories = []string{allowedRoot}
	})

	t.Run("missing", func(t *testing.T) {
		missing := filepath.Join(allowedRoot, "missing")
		_, err := runner.Run(context.Background(), tasks.Task{
			ID: "missing-cwd", Input: json.RawMessage(`{"working_directory":` + quotedJSON(missing) + `}`),
		}, nil)
		if !errors.Is(err, ErrWorkingDirectory) {
			t.Fatalf("Run error = %v, want ErrWorkingDirectory", err)
		}
	})

	t.Run("symlink escape is revalidated", func(t *testing.T) {
		inside := filepath.Join(allowedRoot, "inside")
		if err := os.Mkdir(inside, 0o700); err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(allowedRoot, "selected")
		if err := os.Symlink(inside, alias); err != nil {
			t.Skipf("create directory symlink: %v", err)
		}
		input := json.RawMessage(`{"routing":{"working_directory":` + quotedJSON(alias) + `}}`)
		if _, err := runner.Run(context.Background(), tasks.Task{ID: "inside-symlink", Input: input}, nil); err != nil {
			t.Fatalf("Run through inside symlink: %v", err)
		}
		if err := os.Remove(alias); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, alias); err != nil {
			t.Skipf("replace directory symlink: %v", err)
		}
		if _, err := runner.Run(context.Background(), tasks.Task{ID: "escaped-symlink", Input: input}, nil); !errors.Is(err, ErrWorkingDirectory) {
			t.Fatalf("Run error = %v, want ErrWorkingDirectory", err)
		}
	})
}

func quotedJSON(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
