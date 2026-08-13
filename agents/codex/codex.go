// Package codex runs the locally installed Codex CLI as a bounded,
// non-interactive coding agent.
package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	coreagents "github.com/veqri/veqri/core/agents"
	"github.com/veqri/veqri/core/tasks"
)

const (
	defaultMaxOutputBytes = 4 << 20
	defaultMaxFinalBytes  = 1 << 20
	maxPromptBytes        = 1 << 20
	maxSkillCount         = 32
	maxSkillIDBytes       = 128
)

var (
	ErrInvalidInput     = errors.New("codex agent task input is invalid")
	ErrOutputLimit      = errors.New("codex agent output exceeds the configured limit")
	ErrWorkingDirectory = errors.New("codex agent working directory is invalid or outside allowed directories")
	ErrEmptyResult      = errors.New("codex agent completed without a final response")
)

type Config struct {
	Command                   string
	WorkingDirectory          string
	AllowedWorkingDirectories []string
	Environment               map[string]string
	MaxOutputBytes            int
	MaxFinalBytes             int
}

type Runner struct {
	command                   string
	workingDirectory          string
	allowedWorkingDirectories []string
	environment               []string
	maxOutput                 int
	maxFinal                  int
	definition                coreagents.Definition
}

var _ coreagents.Runner = (*Runner)(nil)

type taskInput struct {
	Text             string `json:"text"`
	WorkingDirectory string `json:"working_directory"`
	Routing          struct {
		WorkingDirectory string   `json:"working_directory"`
		SkillIDs         []string `json:"skill_ids"`
	} `json:"routing"`
}

func New(config Config) (*Runner, error) {
	command := strings.TrimSpace(config.Command)
	if command == "" {
		command = "codex"
	}
	if strings.ContainsRune(command, 0) {
		return nil, errors.New("codex agent command cannot contain NUL")
	}
	resolvedCommand, err := exec.LookPath(command)
	if err != nil {
		return nil, fmt.Errorf("locate Codex executable: %w", err)
	}
	resolvedCommand, err = filepath.Abs(resolvedCommand)
	if err != nil {
		return nil, fmt.Errorf("resolve Codex executable: %w", err)
	}
	resolvedCommand, err = filepath.EvalSymlinks(resolvedCommand)
	if err != nil {
		return nil, fmt.Errorf("resolve Codex executable symlinks: %w", err)
	}
	commandInfo, err := os.Stat(resolvedCommand)
	if err != nil || !commandInfo.Mode().IsRegular() {
		return nil, errors.New("Codex executable is not a regular file")
	}

	if len(config.AllowedWorkingDirectories) == 0 {
		return nil, errors.New("at least one Codex allowed working directory is required")
	}
	allowedWorkingDirectories := make([]string, 0, len(config.AllowedWorkingDirectories))
	seenWorkingDirectories := make(map[string]struct{}, len(config.AllowedWorkingDirectories))
	for _, directory := range config.AllowedWorkingDirectories {
		if directory == "" {
			return nil, errors.New("Codex allowed working directories cannot contain an empty path")
		}
		resolvedDirectory, resolveErr := canonicalDirectory(directory)
		if resolveErr != nil {
			return nil, fmt.Errorf("resolve Codex allowed working directory: %w", resolveErr)
		}
		if _, exists := seenWorkingDirectories[resolvedDirectory]; exists {
			continue
		}
		seenWorkingDirectories[resolvedDirectory] = struct{}{}
		allowedWorkingDirectories = append(allowedWorkingDirectories, resolvedDirectory)
	}
	workingDirectory := config.WorkingDirectory
	if workingDirectory == "" {
		workingDirectory = allowedWorkingDirectories[0]
	}
	workingDirectory, err = validateWorkingDirectory(workingDirectory, allowedWorkingDirectories)
	if err != nil {
		return nil, fmt.Errorf("configure Codex default working directory: %w", err)
	}

	if config.MaxOutputBytes == 0 {
		config.MaxOutputBytes = defaultMaxOutputBytes
	}
	if config.MaxOutputBytes < 1 || config.MaxOutputBytes > 1<<30 {
		return nil, errors.New("Codex output limit must be between 1 byte and 1 GiB")
	}
	if config.MaxFinalBytes == 0 {
		config.MaxFinalBytes = defaultMaxFinalBytes
	}
	if config.MaxFinalBytes < 1 || config.MaxFinalBytes > 1<<30 {
		return nil, errors.New("Codex final output limit must be between 1 byte and 1 GiB")
	}
	environment, err := buildEnvironment(config.Environment)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	definition := coreagents.Definition{
		ID: "app.codex", DisplayName: "Codex", Description: "Local Codex CLI coding agent",
		Capabilities: []string{"coding"}, AcceptedTaskTypes: []string{"dialog", "coding"},
		InputSchema:          json.RawMessage(`{"type":"object","required":["text"],"properties":{"text":{"type":"string"},"working_directory":{"type":"string"},"routing":{"type":"object","properties":{"working_directory":{"type":"string"},"skill_ids":{"type":"array","items":{"type":"string"}}}}}}`),
		OutputSchema:         json.RawMessage(`{"type":"object"}`),
		ToolScopes:           []string{"agent.codex.workspace_write"},
		TrustLevel:           coreagents.TrustKnown,
		ConcurrencyLimit:     1,
		Health:               coreagents.HealthUnknown,
		ExecutionMode:        coreagents.ModeSubprocess,
		SupportsCancellation: true,
		SupportsStreaming:    false,
		UpdatedAt:            now,
	}
	return &Runner{
		command: resolvedCommand, workingDirectory: workingDirectory,
		allowedWorkingDirectories: allowedWorkingDirectories,
		environment:               environment,
		maxOutput:                 config.MaxOutputBytes, maxFinal: config.MaxFinalBytes,
		definition: definition,
	}, nil
}

func (r *Runner) Definition() coreagents.Definition { return r.definition }

func (r *Runner) Retryable(error) bool { return false }

// CancellationScope is "process_tree" on Unix and "direct_process_only" on
// Windows, where job-object integration is not yet available.
func (r *Runner) CancellationScope() string { return processCancellationScope }

func (r *Runner) Run(ctx context.Context, task tasks.Task, _ func(coreagents.Progress)) (coreagents.Result, error) {
	if err := ctx.Err(); err != nil {
		return coreagents.Result{}, err
	}
	input, err := decodeTaskInput(task.Input)
	if err != nil {
		return coreagents.Result{}, err
	}
	workingDirectory := input.Routing.WorkingDirectory
	if workingDirectory == "" {
		workingDirectory = input.WorkingDirectory
	}
	if workingDirectory == "" {
		workingDirectory = r.workingDirectory
	}
	workingDirectory, err = validateWorkingDirectory(workingDirectory, r.allowedWorkingDirectories)
	if err != nil {
		return coreagents.Result{}, err
	}
	prompt, skillIDs, err := buildPrompt(input.Text, input.Routing.SkillIDs)
	if err != nil {
		return coreagents.Result{}, err
	}

	finalOutput, err := os.CreateTemp("", "veqri-codex-final-*")
	if err != nil {
		return coreagents.Result{}, fmt.Errorf("create Codex final output: %w", err)
	}
	finalOutputPath := finalOutput.Name()
	defer func() {
		_ = finalOutput.Close()
		_ = os.Remove(finalOutputPath)
	}()

	arguments := []string{
		"exec", "--ephemeral", "--color", "never", "--sandbox", "workspace-write",
		"-C", workingDirectory, "-o", finalOutputPath, "-",
	}
	command := exec.CommandContext(ctx, r.command, arguments...)
	configureProcess(command)
	command.Dir = workingDirectory
	command.Env = append([]string(nil), r.environment...)
	command.Stdin = strings.NewReader(prompt)
	stdout := &boundedBuffer{limit: r.maxOutput}
	stderr := &boundedBuffer{limit: r.maxOutput}
	command.Stdout = stdout
	command.Stderr = stderr
	runErr := command.Run()
	if ctx.Err() != nil {
		return coreagents.Result{}, ctx.Err()
	}
	if stdout.Truncated() || stderr.Truncated() {
		return coreagents.Result{}, ErrOutputLimit
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			return coreagents.Result{}, fmt.Errorf("Codex exited with code %d", exitErr.ExitCode())
		}
		return coreagents.Result{}, fmt.Errorf("run Codex: %w", runErr)
	}
	final, err := readBoundedFinal(finalOutput, r.maxFinal)
	if err != nil {
		return coreagents.Result{}, err
	}
	if strings.TrimSpace(final) == "" {
		return coreagents.Result{}, ErrEmptyResult
	}
	structured, err := json.Marshal(map[string]any{
		"agent_id": "app.codex", "working_directory": workingDirectory, "skill_ids": skillIDs,
	})
	if err != nil {
		return coreagents.Result{}, fmt.Errorf("encode Codex result metadata: %w", err)
	}
	return coreagents.Result{
		Structured: structured, WrittenSummary: final, SpokenSummary: final,
		Artifacts: []tasks.Artifact{},
	}, nil
}

func decodeTaskInput(raw json.RawMessage) (taskInput, error) {
	var input taskInput
	if len(bytes.TrimSpace(raw)) == 0 {
		return taskInput{}, fmt.Errorf("%w: input must be a JSON object", ErrInvalidInput)
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return taskInput{}, fmt.Errorf("%w: decode input: %v", ErrInvalidInput, err)
	}
	return input, nil
}

func buildPrompt(text string, requestedSkillIDs []string) (string, []string, error) {
	if strings.TrimSpace(text) == "" || strings.ContainsRune(text, 0) {
		return "", nil, fmt.Errorf("%w: text is required and cannot contain NUL", ErrInvalidInput)
	}
	if len(requestedSkillIDs) > maxSkillCount {
		return "", nil, fmt.Errorf("%w: too many requested skills", ErrInvalidInput)
	}
	skillIDs := make([]string, 0, len(requestedSkillIDs))
	seen := make(map[string]struct{}, len(requestedSkillIDs))
	for _, skillID := range requestedSkillIDs {
		if !validSkillID(skillID) {
			return "", nil, fmt.Errorf("%w: a skill id is invalid", ErrInvalidInput)
		}
		if _, exists := seen[skillID]; exists {
			continue
		}
		seen[skillID] = struct{}{}
		skillIDs = append(skillIDs, skillID)
	}
	var prompt strings.Builder
	prompt.Grow(len(text) + len(skillIDs)*32)
	prompt.WriteString(text)
	if len(skillIDs) > 0 {
		prompt.WriteString("\n\nUse the following requested skills:\n")
		for _, skillID := range skillIDs {
			prompt.WriteString("- $")
			prompt.WriteString(skillID)
			prompt.WriteByte('\n')
		}
	}
	if prompt.Len() > maxPromptBytes {
		return "", nil, fmt.Errorf("%w: prompt exceeds %d bytes", ErrInvalidInput, maxPromptBytes)
	}
	return prompt.String(), skillIDs, nil
}

func validSkillID(skillID string) bool {
	if skillID == "" || len(skillID) > maxSkillIDBytes || skillID != strings.TrimSpace(skillID) {
		return false
	}
	for _, character := range skillID {
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') || strings.ContainsRune("-_.:", character) {
			continue
		}
		return false
	}
	return true
}

func canonicalDirectory(directory string) (string, error) {
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return "", fmt.Errorf("resolve absolute path: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", fmt.Errorf("resolve directory symlinks: %w", err)
	}
	resolved = filepath.Clean(resolved)
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat directory: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("path is not a directory")
	}
	return resolved, nil
}

func validateWorkingDirectory(directory string, allowedDirectories []string) (string, error) {
	resolved, err := canonicalDirectory(directory)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrWorkingDirectory, err)
	}
	for _, allowed := range allowedDirectories {
		relative, relativeErr := filepath.Rel(allowed, resolved)
		if relativeErr == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("%w: selected path is outside configured roots", ErrWorkingDirectory)
}

func readBoundedFinal(file *os.File, limit int) (string, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("seek Codex final output: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return "", fmt.Errorf("read Codex final output: %w", err)
	}
	if len(data) > limit {
		return "", ErrOutputLimit
	}
	return string(data), nil
}

func buildEnvironment(overrides map[string]string) ([]string, error) {
	allowedNames := []string{
		"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "TERM", "NO_COLOR", "CODEX_HOME",
		"OPENAI_API_KEY", "OPENAI_BASE_URL",
	}
	values := make(map[string]string, len(allowedNames)+len(overrides))
	for _, name := range allowedNames {
		if value, exists := os.LookupEnv(name); exists {
			values[name] = value
		}
	}
	for name, value := range overrides {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("invalid Codex environment variable %q", name)
		}
		values[name] = value
	}
	keys := make([]string, 0, len(values))
	for name := range values {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, name := range keys {
		result = append(result, name+"="+values[name])
	}
	return result, nil
}

type boundedBuffer struct {
	mu        sync.Mutex
	buffer    bytes.Buffer
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	original := len(data)
	remaining := b.limit - b.buffer.Len()
	if remaining < len(data) {
		b.truncated = true
		if remaining < 0 {
			remaining = 0
		}
		data = data[:remaining]
	}
	_, _ = b.buffer.Write(data)
	return original, nil
}

func (b *boundedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}
