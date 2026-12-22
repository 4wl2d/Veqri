// Package codex runs Codex through its app server, a child process that speaks
// JSON-RPC in lines. One child serves all projects and the tools of connected
// services. Another one serves conversations and has everything switched off that
// a conversation does not need, which is why it answers quickly.
package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/cli"
	"github.com/veqri/veqri/internal/proto"
)

const (
	talkModel  = "gpt-6-luna"
	talkEffort = "low"
	tokenVar   = "VEQRI_MCP_TOKEN"
)

type Options struct {
	Bin string // "" looks for codex in the usual places
	Log *slog.Logger
}

type Provider struct {
	bin string
	log *slog.Logger

	work, talk slot

	mu     sync.Mutex
	all    map[*server]bool // every child that may be running
	closed bool

	tools toolThread
}

// slot holds a child that is started when it is needed and again after it died.
type slot struct {
	lock   chan struct{} // taken while a child starts
	server *server
}

// toolThread is the thread that connected services need to run a tool in.
type toolThread struct {
	lock   chan struct{}
	server *server
	id     string
}

func New(o Options) *Provider {
	return &Provider{
		bin: o.Bin, log: o.Log, all: map[*server]bool{},
		work: slot{lock: make(chan struct{}, 1)}, talk: slot{lock: make(chan struct{}, 1)},
		tools: toolThread{lock: make(chan struct{}, 1)},
	}
}

func (p *Provider) ID() proto.AgentID { return proto.Codex }

func (p *Provider) Label() string { return "Codex" }

func (p *Provider) Check(ctx context.Context) error {
	bin, ok := cli.Find(p.bin, "codex")
	if !ok {
		return agent.ErrNotInstalled
	}
	cmd := exec.CommandContext(ctx, bin, "login", "status")
	cmd.Env = cli.Environ()
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, exited := errors.AsType[*exec.ExitError](err); exited {
		return agent.ErrNotSignedIn
	}
	if err != nil {
		return fmt.Errorf("ask codex who is signed in: %w", err)
	}
	return checkRules()
}

// Open starts or resumes a thread. ctx limits only the start.
func (p *Provider) Open(ctx context.Context, o agent.Options) (agent.Session, error) {
	o.Dir = cli.Real(o.Dir)
	s := &session{
		provider: p, options: o, thread: o.Resume, events: cli.NewQueue(),
		sending: make(chan struct{}, 1), steps: map[string]step{}, open: map[string]*openRequest{},
	}
	if err := s.attach(ctx); err != nil {
		s.events.Close()
		return nil, err
	}
	s.events.Put(agent.Event{Kind: agent.EventThread, Text: s.thread})
	return s, nil
}

// Close ends both children with everything they started.
func (p *Provider) Close() error {
	p.mu.Lock()
	p.closed = true
	var running []*server
	for s := range p.all {
		running = append(running, s)
	}
	p.mu.Unlock()
	var stopping sync.WaitGroup
	for _, s := range running {
		stopping.Go(s.process.Stop)
	}
	stopping.Wait()
	return nil
}

// CallTool runs a tool of a connected service, such as the calendar, without a
// model. It never repeats a call, because a call may have changed something.
func (p *Provider) CallTool(ctx context.Context, server, tool string, args any) (json.RawMessage, error) {
	s, thread, err := p.toolsReady(ctx)
	if err != nil {
		return nil, err
	}
	if args == nil {
		args = struct{}{}
	}
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	err = s.call(ctx, "mcpServer/tool/call", map[string]any{
		"threadId": thread, "server": server, "tool": tool, "arguments": args,
	}, &result)
	if errors.Is(err, agent.ErrGone) {
		p.tools.lock <- struct{}{}
		if p.tools.id == thread {
			p.tools.server = nil // the next call gets a new thread
		}
		<-p.tools.lock
	}
	if err != nil {
		return nil, fmt.Errorf("call %s: %w", tool, err)
	}
	var texts []string
	for _, content := range result.Content {
		texts = append(texts, content.Text)
	}
	text := strings.Join(texts, "\n")
	switch {
	case result.IsError:
		// The service has refused, which is not the same as a lost call.
		return json.RawMessage(`{"isError":true}`), nil
	case len(result.Structured) > 0 && string(result.Structured) != "null":
		return result.Structured, nil
	case json.Valid([]byte(text)):
		return json.RawMessage(text), nil
	}
	return json.Marshal(text)
}

func (p *Provider) toolsReady(ctx context.Context) (*server, string, error) {
	select {
	case p.tools.lock <- struct{}{}:
		defer func() { <-p.tools.lock }()
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	s, err := p.workServer(ctx)
	if err != nil {
		return nil, "", err
	}
	defer s.release()
	if p.tools.server == s {
		return s, p.tools.id, nil
	}
	dir, err := cli.EmptyDir()
	if err != nil {
		return nil, "", err
	}
	config := s.withoutServers()
	config["features.plugins"], config["features.hooks"], config["features.memories"] = false, false, false
	settings := settings{dir: cli.Real(dir), readOnly: true}
	id, err := s.start(ctx, settings, map[string]any{"ephemeral": true, "config": config})
	if err != nil {
		return nil, "", err
	}
	p.tools.server, p.tools.id = s, id
	return s, id, nil
}

// workServer returns the child for projects and tools.
func (p *Provider) workServer(ctx context.Context) (*server, error) {
	return p.get(ctx, &p.work, func(*server) bool { return true }, nil, "")
}

// talkServer returns the child for conversations. The token of the assistant's
// tools is in its environment, so another token needs another child.
func (p *Provider) talkServer(ctx context.Context, token string) (*server, error) {
	config := []string{"skills.include_instructions=false", "project_doc_max_bytes=0"}
	for _, feature := range []string{
		"apps", "browser_use", "computer_use", "context_management", "goals", "hooks", "image_generation", "in_app_browser",
		"memories", "plugins", "shell_snapshot", "shell_tool", "sleep_tool", "tool_suggest", "unified_exec", "view_image",
	} {
		config = append(config, "features."+feature+"=false")
	}
	return p.get(ctx, &p.talk, func(s *server) bool { return token == "" || s.token == token }, config, token)
}

// get returns the child of a slot, held for the caller.
func (p *Provider) get(ctx context.Context, at *slot, fits func(*server) bool, config []string, token string) (*server, error) {
	select {
	case at.lock <- struct{}{}:
		defer func() { <-at.lock }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if at.server != nil && at.server.alive() {
		if fits(at.server) {
			at.server.hold()
			return at.server, nil
		}
		at.server.retire()
	}
	bin, ok := cli.Find(p.bin, "codex")
	if !ok {
		return nil, agent.ErrNotInstalled
	}
	dir, err := cli.EmptyDir()
	if err != nil {
		return nil, fmt.Errorf("prepare a folder for codex: %w", err)
	}
	command := cli.Command{Bin: bin, Dir: dir, Args: []string{"app-server"}}
	config = append(config,
		"thread_unload_delay_secs=0", // a released thread is free for the Codex app at once
		"agents.enabled=false")       // helpers would run in threads with the owner's own permissions
	for _, entry := range config {
		command.Args = append(command.Args, "-c", entry)
	}
	if token != "" {
		command.Env = []string{tokenVar + "=" + token}
	}
	s, err := p.launch(command, token)
	if err != nil {
		return nil, err
	}
	if err := s.initialize(ctx); err != nil {
		s.process.Stop()
		return nil, fmt.Errorf("start codex: %w", err)
	}
	at.server = s
	s.hold()
	return s, nil
}

func (p *Provider) launch(command cli.Command, token string) (*server, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errEnded
	}
	process, err := cli.Start(command)
	if err != nil {
		return nil, err
	}
	s := newServer(process, token)
	p.all[s] = true
	started := time.Now()
	go func() {
		s.read()
		p.log.Info("codex has ended", "status", process.Status(), "after", time.Since(started).Round(time.Second))
		process.Stop() // what it started may still run
		p.mu.Lock()
		delete(p.all, s)
		p.mu.Unlock()
	}()
	return s, nil
}
