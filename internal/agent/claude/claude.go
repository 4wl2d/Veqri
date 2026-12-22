// Package claude runs Claude Code. Every session is one `claude` process that
// speaks JSON lines: messages in both directions, and control requests for
// approvals, questions and interrupts.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/cli"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
)

// openLimit leaves time for the owner's plugins and tool servers to load.
const openLimit = 45 * time.Second

type Options struct {
	Bin string // "" looks for claude in the usual places
	Log *slog.Logger
}

type Provider struct {
	bin string
	log *slog.Logger
}

func New(o Options) *Provider { return &Provider{bin: o.Bin, log: o.Log} }

func (p *Provider) ID() proto.AgentID { return proto.Claude }

func (p *Provider) Label() string { return "Claude" }

func (p *Provider) Check(ctx context.Context) error {
	bin, ok := cli.Find(p.bin, "claude")
	if !ok {
		return agent.ErrNotInstalled
	}
	cmd := exec.CommandContext(ctx, bin, "auth", "status")
	cmd.Env = cli.Environ()
	out, err := cmd.Output() // fails as well when nobody is signed in
	var status struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	switch {
	case json.Unmarshal(out, &status) == nil && status.LoggedIn != nil:
		if !*status.LoggedIn {
			return agent.ErrNotSignedIn
		}
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return fmt.Errorf("ask claude who is signed in: %w", err)
	}
	return errors.New("claude did not say who is signed in")
}

// Open starts a session. ctx limits only the start.
func (p *Provider) Open(ctx context.Context, o agent.Options) (agent.Session, error) {
	bin, ok := cli.Find(p.bin, "claude")
	if !ok {
		return nil, agent.ErrNotInstalled
	}
	ctx, cancel := context.WithTimeout(ctx, openLimit)
	defer cancel()

	o.Dir = cli.Real(o.Dir)
	prepare := work
	if o.Talk != nil {
		prepare = talk
	}
	l, err := prepare(o)
	if err != nil {
		return nil, err
	}
	if o.Talk != nil && o.Talk.MCP != nil {
		file, err := mcpFile(o.Talk.MCP)
		if err != nil {
			return nil, err
		}
		defer os.Remove(file) // it is read before the session answers
		l.command.Args = append(l.command.Args, "--mcp-config", file)
	}
	thread := o.Resume
	if thread != "" {
		l.command.Args = append(l.command.Args, "--resume", thread)
	} else {
		thread = ids.New()
		l.command.Args = append(l.command.Args, "--session-id", thread)
	}

	l.command.Bin = bin
	process, err := cli.Start(l.command)
	if err != nil {
		return nil, err
	}
	s := newSession(process, o, thread, p.log)
	if err := s.initialize(ctx, l); err != nil {
		_ = s.Close()
		return nil, err
	}
	s.events.Put(agent.Event{Kind: agent.EventThread, Text: s.Thread()})
	return s, nil
}

// launch is how a session starts.
type launch struct {
	command    cli.Command
	mode       string         // the permission mode it has to confirm
	initialize map[string]any // the first control request
}

func newLaunch(o agent.Options, dir, mode string) launch {
	args := []string{
		"-p", "--input-format", "stream-json", "--output-format", "stream-json",
		"--verbose", "--include-partial-messages",
		"--permission-prompt-tool", "stdio", "--permission-mode", mode,
	}
	if o.Model != "" {
		args = append(args, "--model", o.Model)
	}
	if o.Effort != "" {
		args = append(args, "--effort", o.Effort)
	}
	return launch{
		command:    cli.Command{Dir: dir, Args: args},
		mode:       mode,
		initialize: map[string]any{"subtype": "initialize"},
	}
}

// workTools are the built-in tools of a task. Claude has more of them in every
// version, and some work in the background or reach the owner's other sessions and
// devices without a question.
const workTools = "AskUserQuestion,Bash,Edit,EnterPlanMode,ExitPlanMode,LSP,NotebookEdit,Read,Skill,Task,ToolSearch,WebFetch,WebSearch,Write"

// workSettings keeps the writes of commands inside the project and gives them no
// network. Nothing runs in the background: the task would be done before its
// build is, and the end of the session would kill the build. So a command may
// take an hour. These variables are here because the owner's own settings win
// over the environment.
const workSettings = `{
	"sandbox": {"enabled": true, "failIfUnavailable": true, "autoAllowBashIfSandboxed": true, "allowUnsandboxedCommands": true},
	"env": {
		"CLAUDE_CODE_DISABLE_CRON": "1", "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS": "1",
		"BASH_DEFAULT_TIMEOUT_MS": "3600000", "BASH_MAX_TIMEOUT_MS": "3600000"
	}
}`

// workHint keeps Claude from asking for nothing: it stops at a harmless command in
// the sandbox when the command has a variable in it.
const workHint = "A command with a shell variable or $? stops and waits until the owner allows it. The exit code of a command is reported to you anyway, so leave $? out."

// work edits files in the project and runs commands in a sandbox. Everything
// else asks.
func work(o agent.Options) (launch, error) {
	l := newLaunch(o, o.Dir, "acceptEdits")
	l.command.Args = append(l.command.Args, "--settings", workSettings, "--tools", workTools, "--append-system-prompt", workHint)
	// Claude remembers the hosts that were allowed, and a rule in the owner's or
	// the project's settings could let a command out of the sandbox, all without a
	// question. The guard is asked first, see guard.
	l.initialize["hooks"] = map[string]any{"PreToolUse": []any{map[string]any{
		"matcher":         "Bash|Edit|Write|NotebookEdit|WebFetch|mcp__.*",
		"hookCallbackIds": []string{"guard"},
		"onFailure":       "block",
	}}}
	return l, nil
}

// talk has no tools of its own and sees nothing of the owner's settings.
func talk(o agent.Options) (launch, error) {
	dir, err := cli.EmptyDir()
	if err != nil {
		return launch{}, fmt.Errorf("prepare a folder for conversations: %w", err)
	}
	var env []string
	if o.Model == "" {
		o.Model = "haiku"
	}
	if o.Effort == "" {
		o.Effort = "low"
		env = append(env, "MAX_THINKING_TOKENS=0")
	}
	l := newLaunch(o, dir, "dontAsk")
	l.command.Env = append(env, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	var allowed []string
	tools := ""
	if o.Talk.Search {
		tools = "WebSearch"
		allowed = append(allowed, tools)
	}
	if o.Talk.MCP != nil {
		allowed = append(allowed, "mcp__"+o.Talk.MCP.Name)
	}
	l.command.Args = append(l.command.Args,
		"--tools", tools, "--allowedTools", strings.Join(allowed, ","),
		"--setting-sources", "", "--strict-mcp-config", "--disable-slash-commands",
		"--no-session-persistence") // other people speak in some of them
	l.initialize["systemPrompt"] = o.Talk.System
	return l, nil
}

// mcpFile writes the address and the token of the tools for the start of the
// process: its arguments are visible to every program on this computer.
func mcpFile(server *agent.MCP) (string, error) {
	file, err := os.CreateTemp("", "veqri-*.json") // mode 0600
	if err != nil {
		return "", err
	}
	err = json.NewEncoder(file).Encode(map[string]any{"mcpServers": map[string]any{
		server.Name: map[string]any{
			"type": "http", "url": server.URL,
			"headers": map[string]string{"Authorization": "Bearer " + server.Token},
		},
	}})
	if err := errors.Join(err, file.Close()); err != nil {
		os.Remove(file.Name())
		return "", fmt.Errorf("write the tool configuration: %w", err)
	}
	return file.Name(), nil
}
