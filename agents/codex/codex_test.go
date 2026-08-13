package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreagents "github.com/veqri/veqri/core/agents"
	"github.com/veqri/veqri/core/tasks"
)

const helperEnvironment = "VEQRI_CODEX_TEST_HELPER"

type helperCapture struct {
	Args             []string `json:"args"`
	Prompt           string   `json:"prompt"`
	WorkingDirectory string   `json:"working_directory"`
	LeakedSecret     string   `json:"leaked_secret,omitempty"`
	Home             string   `json:"home,omitempty"`
	CodexHome        string   `json:"codex_home,omitempty"`
}

func TestCodexHelperProcess(t *testing.T) {
	mode := os.Getenv(helperEnvironment)
	if mode == "" {
		return
	}
	arguments := os.Args[1:]
	if len(arguments) != 11 || arguments[0] != "exec" || arguments[1] != "--ephemeral" ||
		arguments[2] != "--color" || arguments[3] != "never" || arguments[4] != "--sandbox" ||
		arguments[5] != "workspace-write" || arguments[6] != "-C" || arguments[8] != "-o" ||
		arguments[10] != "-" {
		_, _ = fmt.Fprint(os.Stderr, "invalid helper arguments")
		os.Exit(91)
	}
	prompt, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(92)
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		os.Exit(93)
	}
	writeFinal := func(value []byte) {
		file, openErr := os.OpenFile(arguments[9], os.O_WRONLY|os.O_TRUNC, 0o600)
		if openErr != nil {
			os.Exit(94)
		}
		if _, writeErr := file.Write(value); writeErr != nil {
			_ = file.Close()
			os.Exit(95)
		}
		if closeErr := file.Close(); closeErr != nil {
			os.Exit(96)
		}
	}

	switch mode {
	case "success":
		encoded, encodeErr := json.Marshal(helperCapture{
			Args: append([]string(nil), arguments...), Prompt: string(prompt), WorkingDirectory: workingDirectory,
			LeakedSecret: os.Getenv("VEQRI_SECRET_SHOULD_NOT_LEAK"),
			Home:         os.Getenv("HOME"), CodexHome: os.Getenv("CODEX_HOME"),
		})
		if encodeErr != nil {
			os.Exit(97)
		}
		writeFinal(encoded)
	case "sleep":
		time.Sleep(30 * time.Second)
	case "fail":
		_, _ = fmt.Fprint(os.Stdout, "codex-failure-secret")
		_, _ = fmt.Fprint(os.Stderr, "codex-failure-secret")
		os.Exit(14)
	case "stdout-large":
		_, _ = fmt.Fprint(os.Stdout, strings.Repeat("x", 4096))
		writeFinal([]byte("done"))
	case "stderr-large":
		_, _ = fmt.Fprint(os.Stderr, strings.Repeat("x", 4096))
		writeFinal([]byte("done"))
	case "final-large":
		writeFinal([]byte(strings.Repeat("x", 4096)))
	case "empty":
	default:
		os.Exit(98)
	}
	os.Exit(0)
}

func newHelperRunner(t *testing.T, mode, allowedRoot string, configure func(*Config)) *Runner {
	t.Helper()
	config := Config{
		Command: os.Args[0], AllowedWorkingDirectories: []string{allowedRoot},
		Environment: map[string]string{helperEnvironment: mode},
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

func taskInputJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func decodeCapture(t *testing.T, result coreagents.Result) helperCapture {
	t.Helper()
	var capture helperCapture
	if err := json.Unmarshal([]byte(result.WrittenSummary), &capture); err != nil {
		t.Fatalf("decode helper capture %q: %v", result.WrittenSummary, err)
	}
	return capture
}

func TestRunnerInvokesCodexExecWithPromptSkillsAndProject(t *testing.T) {
	allowedRoot := t.TempDir()
	fakeHome := t.TempDir()
	fakeCodexHome := filepath.Join(fakeHome, ".codex-test")
	t.Setenv("HOME", fakeHome)
	t.Setenv("CODEX_HOME", fakeCodexHome)
	t.Setenv("VEQRI_SECRET_SHOULD_NOT_LEAK", "must-not-reach-codex")
	project := filepath.Join(allowedRoot, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	runner := newHelperRunner(t, "success", allowedRoot, nil)
	result, err := runner.Run(context.Background(), tasks.Task{
		ID: "codex-task", Input: taskInputJSON(t, map[string]any{
			"text": "Implement the feature.",
			"routing": map[string]any{
				"working_directory": project,
				"skill_ids":         []string{"dev-knowledge", "android-cli", "dev-knowledge"},
			},
		}),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	capture := decodeCapture(t, result)
	canonicalProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	if capture.WorkingDirectory != canonicalProject {
		t.Fatalf("helper cwd = %q, want %q", capture.WorkingDirectory, canonicalProject)
	}
	wantPrompt := "Implement the feature.\n\nUse the following requested skills:\n- $dev-knowledge\n- $android-cli\n"
	if capture.Prompt != wantPrompt {
		t.Fatalf("prompt = %q, want %q", capture.Prompt, wantPrompt)
	}
	if capture.LeakedSecret != "" {
		t.Fatalf("Codex inherited a Veqri secret: %q", capture.LeakedSecret)
	}
	if capture.Home != fakeHome || capture.CodexHome != fakeCodexHome {
		t.Fatalf("Codex auth homes = (%q, %q), want (%q, %q)", capture.Home, capture.CodexHome, fakeHome, fakeCodexHome)
	}
	if len(capture.Args) != 11 || capture.Args[7] != canonicalProject || capture.Args[10] != "-" {
		t.Fatalf("Codex args = %#v", capture.Args)
	}
	for _, argument := range capture.Args {
		if strings.Contains(argument, "dangerously-bypass") || argument == "danger-full-access" {
			t.Fatalf("unsafe Codex argument = %q", argument)
		}
	}
	if _, err := os.Stat(capture.Args[9]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary final output still exists: %v", err)
	}
	definition := runner.Definition()
	if definition.ID != "app.codex" || definition.ExecutionMode != coreagents.ModeSubprocess ||
		!definition.SupportsCancellation || definition.SupportsStreaming || definition.ConcurrencyLimit != 1 {
		t.Fatalf("definition = %#v", definition)
	}
	if runner.Retryable(errors.New("temporary")) {
		t.Fatal("Codex runner classified an error as retryable")
	}
	var metadata struct {
		AgentID          string   `json:"agent_id"`
		WorkingDirectory string   `json:"working_directory"`
		SkillIDs         []string `json:"skill_ids"`
	}
	if err := json.Unmarshal(result.Structured, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.AgentID != "app.codex" || metadata.WorkingDirectory != canonicalProject ||
		len(metadata.SkillIDs) != 2 {
		t.Fatalf("result metadata = %#v", metadata)
	}
}

func TestRunnerUsesConfiguredAndFirstAllowedDefaults(t *testing.T) {
	allowedRoot := t.TempDir()
	configuredDefault := filepath.Join(allowedRoot, "configured")
	if err := os.Mkdir(configuredDefault, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, configure := range map[string]func(*Config){
		"first allowed": nil,
		"configured": func(config *Config) {
			config.WorkingDirectory = configuredDefault
		},
	} {
		t.Run(name, func(t *testing.T) {
			runner := newHelperRunner(t, "success", allowedRoot, configure)
			result, err := runner.Run(context.Background(), tasks.Task{
				ID: "default-codex", Input: taskInputJSON(t, map[string]any{"text": "Check status."}),
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			capture := decodeCapture(t, result)
			want := allowedRoot
			if configure != nil {
				want = configuredDefault
			}
			want, err = filepath.EvalSymlinks(want)
			if err != nil {
				t.Fatal(err)
			}
			if capture.WorkingDirectory != want || capture.Args[7] != want {
				t.Fatalf("default working directory = (%q, %q), want %q", capture.WorkingDirectory, capture.Args[7], want)
			}
		})
	}
}

func TestRunnerRejectsUnconfinedMissingAndSymlinkEscapedProjects(t *testing.T) {
	parent := t.TempDir()
	allowedRoot := filepath.Join(parent, "project")
	sibling := filepath.Join(parent, "project-escape")
	outside := t.TempDir()
	for _, directory := range []string{allowedRoot, sibling} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runner := newHelperRunner(t, "success", allowedRoot, nil)
	runWithDirectory := func(directory string) error {
		_, err := runner.Run(context.Background(), tasks.Task{
			ID: "confined-codex", Input: taskInputJSON(t, map[string]any{
				"text": "Inspect.", "routing": map[string]any{"working_directory": directory},
			}),
		}, nil)
		return err
	}

	t.Run("sibling prefix", func(t *testing.T) {
		if err := runWithDirectory(sibling); !errors.Is(err, ErrWorkingDirectory) {
			t.Fatalf("Run error = %v, want ErrWorkingDirectory", err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		if err := runWithDirectory(filepath.Join(allowedRoot, "missing")); !errors.Is(err, ErrWorkingDirectory) {
			t.Fatalf("Run error = %v, want ErrWorkingDirectory", err)
		}
	})
	t.Run("symlink escape revalidated", func(t *testing.T) {
		inside := filepath.Join(allowedRoot, "inside")
		if err := os.Mkdir(inside, 0o700); err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(allowedRoot, "selected")
		if err := os.Symlink(inside, alias); err != nil {
			t.Skipf("create directory symlink: %v", err)
		}
		if err := runWithDirectory(alias); err != nil {
			t.Fatalf("Run through inside symlink: %v", err)
		}
		if err := os.Remove(alias); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, alias); err != nil {
			t.Skipf("replace directory symlink: %v", err)
		}
		if err := runWithDirectory(alias); !errors.Is(err, ErrWorkingDirectory) {
			t.Fatalf("Run error = %v, want ErrWorkingDirectory", err)
		}
	})
}

func TestRunnerCancellationStopsCodexProcess(t *testing.T) {
	allowedRoot := t.TempDir()
	runner := newHelperRunner(t, "sleep", allowedRoot, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := runner.Run(ctx, tasks.Task{
			ID: "cancel-codex", Input: taskInputJSON(t, map[string]any{"text": "Wait."}),
		}, nil)
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Codex process did not stop after cancellation")
	}
}

func TestRunnerRedactsProcessFailureOutput(t *testing.T) {
	allowedRoot := t.TempDir()
	runner := newHelperRunner(t, "fail", allowedRoot, nil)
	_, err := runner.Run(context.Background(), tasks.Task{
		ID: "failed-codex", Input: taskInputJSON(t, map[string]any{"text": "private-prompt-secret"}),
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "code 14") ||
		strings.Contains(err.Error(), "codex-failure-secret") || strings.Contains(err.Error(), "private-prompt-secret") {
		t.Fatalf("Run exposed process output or prompt: %v", err)
	}
}

func TestRunnerBoundsStdoutStderrAndFinalOutput(t *testing.T) {
	for _, mode := range []string{"stdout-large", "stderr-large", "final-large"} {
		t.Run(mode, func(t *testing.T) {
			allowedRoot := t.TempDir()
			runner := newHelperRunner(t, mode, allowedRoot, func(config *Config) {
				config.MaxOutputBytes = 128
				config.MaxFinalBytes = 128
			})
			_, err := runner.Run(context.Background(), tasks.Task{
				ID: "bounded-codex", Input: taskInputJSON(t, map[string]any{"text": "Bound output."}),
			}, nil)
			if !errors.Is(err, ErrOutputLimit) {
				t.Fatalf("Run error = %v, want ErrOutputLimit", err)
			}
		})
	}
}

func TestRunnerRejectsEmptyFinalOutput(t *testing.T) {
	allowedRoot := t.TempDir()
	runner := newHelperRunner(t, "empty", allowedRoot, nil)
	_, err := runner.Run(context.Background(), tasks.Task{
		ID: "empty-codex", Input: taskInputJSON(t, map[string]any{"text": "Return a result."}),
	}, nil)
	if !errors.Is(err, ErrEmptyResult) {
		t.Fatalf("Run error = %v, want ErrEmptyResult", err)
	}
}
