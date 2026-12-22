package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/cli"
)

var errEnded = errors.New("codex has ended")

// callLimit is long enough for a tool of a connected service.
const callLimit = time.Minute

// server is one app server process.
type server struct {
	process *cli.Process
	token   string
	owners  []string // the owner's own tool servers

	mu       sync.Mutex
	next     int
	calls    map[string]chan message
	sessions map[string]*session // by thread
	holds    int                 // sessions that are about to join
	retired  bool
	ended    bool
}

// message is a request, a notification or a response, in either direction.
type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

// Is recognises the few failures that need a reaction. The protocol has no codes
// for them.
func (e *rpcError) Is(target error) bool {
	switch target {
	case agent.ErrGone:
		return strings.Contains(e.Message, "no rollout found") || strings.Contains(e.Message, "thread not found")
	case agent.ErrInUse:
		return strings.Contains(e.Message, "active writer")
	case errArchived:
		return strings.Contains(e.Message, "is archived")
	case errClosing:
		return strings.Contains(e.Message, "is closing")
	}
	return false
}

var (
	errArchived = errors.New("the thread is archived")
	errClosing  = errors.New("the thread is being let go")
)

func newServer(process *cli.Process, token string) *server {
	return &server{process: process, token: token, calls: map[string]chan message{}, sessions: map[string]*session{}}
}

func (s *server) initialize(ctx context.Context) error {
	err := s.call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "veqri", "title": "VEQRI", "version": "1"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}, nil)
	if err != nil {
		return err
	}
	if err := s.process.Write(map[string]string{"method": "initialized"}); err != nil {
		return err
	}
	var read struct {
		Config struct {
			Servers map[string]any `json:"mcp_servers"`
		} `json:"config"`
	}
	if err := s.call(ctx, "config/read", map[string]bool{"includeLayers": false}, &read); err != nil {
		return err
	}
	for name := range read.Config.Servers {
		s.owners = append(s.owners, name)
	}
	return nil
}

// withoutServers is a thread configuration that starts none of the owner's own
// tool servers.
func (s *server) withoutServers() map[string]any {
	config := map[string]any{}
	for _, name := range s.owners {
		config["mcp_servers."+name+".enabled"] = false
	}
	return config
}

// call sends a request, waits for the answer and decodes it into result.
func (s *server) call(ctx context.Context, method string, params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	answer := make(chan message, 1)
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return errEnded
	}
	s.next++
	id := s.next
	key := strconv.Itoa(id)
	s.calls[key] = answer
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.calls, key)
		s.mu.Unlock()
	}()
	if err := s.process.Write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	select {
	case m, ok := <-answer:
		switch {
		case !ok:
			return errEnded
		case m.Error != nil:
			return m.Error
		case result == nil:
			return nil
		}
		if err := json.Unmarshal(m.Result, result); err != nil {
			return fmt.Errorf("understand the answer to %s: %w", method, err)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *server) reply(id json.RawMessage, result any) error {
	return s.process.Write(map[string]any{"id": id, "result": result})
}

func (s *server) refuse(id json.RawMessage) {
	_ = s.process.Write(map[string]any{"id": id, "error": rpcError{-32601, "not supported"}})
}

// read handles the output of the process until it ends.
func (s *server) read() {
	s.process.Read(s.line)
	s.mu.Lock()
	s.ended = true
	for _, answer := range s.calls {
		close(answer)
	}
	clear(s.calls)
	sessions := maps.Clone(s.sessions)
	clear(s.sessions)
	s.mu.Unlock()
	for _, session := range sessions {
		session.lost()
	}
}

func (s *server) line(data []byte) {
	var m message
	if json.Unmarshal(data, &m) != nil {
		return
	}
	if m.Method == "" {
		s.mu.Lock()
		answer := s.calls[string(m.ID)]
		delete(s.calls, string(m.ID))
		s.mu.Unlock()
		if answer != nil {
			answer <- m
		}
		return
	}
	var about struct {
		Thread string `json:"threadId"`
	}
	_ = json.Unmarshal(m.Params, &about) // some messages are about no thread
	s.mu.Lock()
	session := s.sessions[about.Thread]
	s.mu.Unlock()
	switch {
	case session != nil && m.ID != nil:
		session.request(s, m)
	case session != nil:
		session.notify(m)
	case m.ID != nil:
		s.refuse(m.ID)
	}
}

func (s *server) alive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.ended
}

func (s *server) join(thread string, session *session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return errEnded
	}
	s.sessions[thread] = session
	return nil
}

// hold keeps the process for somebody who is about to open a thread, until
// release.
func (s *server) hold() {
	s.mu.Lock()
	s.holds++
	s.mu.Unlock()
}

func (s *server) release() {
	s.mu.Lock()
	s.holds--
	s.mu.Unlock()
	s.stopUnused()
}

func (s *server) leave(thread string) {
	s.mu.Lock()
	delete(s.sessions, thread)
	s.mu.Unlock()
	s.stopUnused()
}

// retire stops the process as soon as no session uses it.
func (s *server) retire() {
	s.mu.Lock()
	s.retired = true
	s.mu.Unlock()
	s.stopUnused()
}

func (s *server) stopUnused() {
	s.mu.Lock()
	unused := s.retired && s.holds == 0 && len(s.sessions) == 0
	s.mu.Unlock()
	if unused {
		go s.process.Stop()
	}
}

// settings are the limits of a thread. The owner's own configuration may allow
// everything without a question, so every thread and every turn sets them.
type settings struct {
	dir      string
	readOnly bool
}

func (x settings) forThread(params map[string]any) map[string]any {
	params["cwd"], params["runtimeWorkspaceRoots"] = x.dir, []string{x.dir}
	params["approvalPolicy"], params["approvalsReviewer"] = "on-request", "user"
	params["sandbox"] = "workspace-write"
	if x.readOnly {
		params["sandbox"] = "read-only"
	}
	return params
}

func (x settings) forTurn(params map[string]any) map[string]any {
	params["cwd"], params["runtimeWorkspaceRoots"] = x.dir, []string{x.dir}
	params["approvalPolicy"], params["approvalsReviewer"] = "on-request", "user"
	params["sandboxPolicy"] = map[string]any{
		"type": "workspaceWrite", "writableRoots": []string{}, "networkAccess": false,
		"excludeTmpdirEnvVar": false, "excludeSlashTmp": false,
	}
	if x.readOnly {
		params["sandboxPolicy"] = map[string]any{"type": "readOnly", "networkAccess": false}
	}
	return params
}

// reported is what the app server says about a thread it has opened.
type reported struct {
	Thread struct {
		ID string `json:"id"`
	} `json:"thread"`
	Policy   any    `json:"approvalPolicy"`
	Reviewer string `json:"approvalsReviewer"`
	Sandbox  struct {
		Type    string   `json:"type"`
		Network bool     `json:"networkAccess"`
		Roots   []string `json:"writableRoots"`
	} `json:"sandbox"`
	Roots []string `json:"runtimeWorkspaceRoots"`
}

// check refuses a thread with more freedom than was asked for.
func (x settings) check(r reported) error {
	want := "workspaceWrite"
	if x.readOnly {
		want = "readOnly"
	}
	loose := ""
	switch {
	case r.Policy != "on-request":
		loose = fmt.Sprintf("approval policy %v", r.Policy)
	case r.Reviewer != "user":
		loose = "approvals reviewed by " + r.Reviewer
	case r.Sandbox.Type != want:
		loose = "sandbox " + r.Sandbox.Type
	case r.Sandbox.Network:
		loose = "network access"
	}
	for _, root := range append(r.Sandbox.Roots, r.Roots...) {
		if cli.Real(root) != x.dir {
			loose = "another writable folder"
		}
	}
	if loose != "" {
		return fmt.Errorf("codex opened the thread with %s", loose)
	}
	return nil
}

// start opens a new thread and returns its id.
func (s *server) start(ctx context.Context, x settings, params map[string]any) (string, error) {
	var r reported
	if err := s.call(ctx, "thread/start", x.forThread(params), &r); err != nil {
		return "", fmt.Errorf("start a thread: %w", err)
	}
	if err := x.check(r); err != nil {
		s.unsubscribe(r.Thread.ID)
		return "", err
	}
	return r.Thread.ID, nil
}

// resume opens a thread again. One that was put away is taken out first.
func (s *server) resume(ctx context.Context, thread string, x settings, params map[string]any) error {
	params["threadId"], params["excludeTurns"] = thread, true
	x.forThread(params)
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	var r reported
	err := s.call(ctx, "thread/resume", params, &r)
	if errors.Is(err, errArchived) {
		if err = s.call(ctx, "thread/unarchive", map[string]string{"threadId": thread}, nil); err == nil {
			err = s.call(ctx, "thread/resume", params, &r)
		}
	}
	for errors.Is(err, errClosing) {
		time.Sleep(50 * time.Millisecond)
		err = s.call(ctx, "thread/resume", params, &r)
	}
	switch {
	case errors.Is(err, agent.ErrGone):
		return agent.ErrGone
	case errors.Is(err, agent.ErrInUse):
		return agent.ErrInUse
	case err != nil:
		return fmt.Errorf("resume a thread: %w", err)
	}
	if err := x.check(r); err != nil {
		s.unsubscribe(thread)
		return err
	}
	return nil
}

func (s *server) unsubscribe(thread string) {
	ctx, cancel := context.WithTimeout(context.Background(), closeLimit)
	defer cancel()
	_ = s.call(ctx, "thread/unsubscribe", map[string]string{"threadId": thread}, nil)
}
