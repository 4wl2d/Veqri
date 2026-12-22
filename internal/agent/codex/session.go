package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/cli"
	"github.com/veqri/veqri/internal/proto"
)

const (
	releaseAfter = 30 * time.Second // the owner may want to open the thread in the Codex app
	closeLimit   = 3 * time.Second
)

// notCoding goes with the instructions of a conversation. Codex always adds the
// owner's AGENTS.md, which is written for work on code.
const notCoding = "This is a conversation, not work on code. Instructions for coding agents, such as AGENTS.md, do not apply here."

// builtIn goes with every task. Codex leaves out the AGENTS.md of a project it
// does not trust, see attach. The owner's MCP servers run outside the sandbox, so
// what they change is asked about one by one, and the owner's AGENTS.md may prefer
// them for work that needs no permission at all. Codex itself asks before `rm -f`,
// and its question does not tell whether the command would leave the sandbox, so
// it cannot be answered without the owner.
const builtIn = "Your first command only reads the AGENTS.md of this project, if there is one. Look at what it says before you do anything else, and follow it. The owner answers permission questions on smart glasses. In this folder you may edit files and run commands without asking, with the shell and apply_patch. Delete with `rm` and `rm -r`: every `rm -f` and `rm -rf` asks the owner. MCP tools that change something ask the owner every time, so use one only when nothing built in can do the job, whatever other instructions recommend."

// session is one thread. It is loaded in an app server while it is used and
// resumed when it is needed again.
type session struct {
	provider *Provider
	options  agent.Options
	events   *cli.Queue

	// sending is taken by everything that changes what the thread does, so an
	// interrupt cannot overtake the message it is meant for.
	sending chan struct{}

	mu       sync.Mutex
	server   *server      // nil while the thread is released
	process  *cli.Process // of the last server
	mark     string       // of the commands of this thread
	thread   string
	running  bool
	turn     string // its id, once it is known
	steps    map[string]step
	plan     string
	last     string // the last message of the turn
	open     map[string]*openRequest
	grants   cli.Grants
	asked    string       // the request with a question that Codex does not wait for
	held     *agent.Event // the end of the turn, kept back until that question is closed
	releases *time.Timer
	closed   bool
}

// openRequest waits for the owner. Several calls that ask for the same thing at
// once are one request.
type openRequest struct {
	*proto.AgentRequest
	calls []json.RawMessage // none for a question that Codex does not wait for
	reply func(choice string, answers []proto.QuestionAnswer) any
}

func (s *session) Thread() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.thread
}

func (s *session) Events() <-chan agent.Event { return s.events.Events() }

func (s *session) settings() (settings, error) {
	if s.options.Talk == nil {
		return settings{dir: s.options.Dir}, nil
	}
	dir, err := cli.EmptyDir()
	return settings{dir: cli.Real(dir), readOnly: true}, err
}

// lock takes the right to change what the thread does.
func (s *session) lock(ctx context.Context) error {
	select {
	case s.sending <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *session) unlock() { <-s.sending }

// attach loads the thread, or starts one.
func (s *session) attach(ctx context.Context) error {
	x, err := s.settings()
	if err != nil {
		return err
	}
	params := map[string]any{}
	if model := s.model(); model != "" {
		params["model"] = model
	}
	var server *server
	if talk := s.options.Talk; talk != nil {
		token := ""
		if talk.MCP != nil {
			token = talk.MCP.Token
		}
		if server, err = s.provider.talkServer(ctx, token); err != nil {
			return err
		}
		defer server.release()
		params["baseInstructions"], params["developerInstructions"] = talk.System, notCoding
		params["config"] = talkConfig(server, talk)
		params["ephemeral"] = true // other people speak in some of them
	} else {
		if err := checkRules(); err != nil {
			return err
		}
		if server, err = s.provider.workServer(ctx); err != nil {
			return err
		}
		defer server.release()
		s.mu.Lock()
		if s.process != server.process {
			s.process, s.mark = server.process, server.process.Mark()
		}
		params["developerInstructions"] = builtIn
		params["config"] = map[string]any{
			"sandbox_workspace_write.network_access":      false,
			"sandbox_workspace_write.writable_roots":      []string{},
			"shell_environment_policy.set." + cli.MarkVar: s.mark,
			"projects": untrusted(s.options.Dir),
		}
		s.mu.Unlock()
	}

	thread := s.Thread()
	if thread == "" {
		thread, err = server.start(ctx, x, params)
	} else {
		err = server.resume(ctx, thread, x, params)
	}
	if err != nil {
		return err
	}
	if err := server.join(thread, s); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.server, s.thread = server, thread
	return nil
}

// untrusted makes Codex leave out the .codex of a project and of the folders
// above it: its rules and tool servers would work outside the sandbox.
func untrusted(dir string) map[string]any {
	projects := map[string]any{}
	for projects[dir] == nil {
		projects[dir] = map[string]string{"trust_level": "untrusted"}
		dir = filepath.Dir(dir)
	}
	return projects
}

func talkConfig(server *server, talk *agent.Talk) map[string]any {
	config := server.withoutServers()
	config["web_search"] = "disabled"
	if talk.Search {
		config["web_search"] = "live"
	}
	for _, part := range []string{
		"apps_instructions", "collaboration_mode_instructions", "environment_context", "permissions_instructions",
	} {
		config["include_"+part] = false
	}
	if talk.MCP != nil {
		config["mcp_servers."+talk.MCP.Name] = map[string]any{
			"url": talk.MCP.URL, "bearer_token_env_var": tokenVar,
			"default_tools_approval_mode": "approve", "required": true,
		}
	}
	return config
}

func (s *session) model() string {
	if s.options.Talk != nil {
		return cmp.Or(s.options.Model, talkModel)
	}
	return s.options.Model
}

func (s *session) Send(ctx context.Context, text string) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	return s.deliver(ctx, text)
}

// deliver adds the text to the running turn or starts one. The caller has the
// lock.
func (s *session) deliver(ctx context.Context, text string) error {
	s.mu.Lock()
	server, turn, running, closed := s.server, s.turn, s.running, s.closed
	if s.releases != nil {
		s.releases.Stop()
	}
	s.mu.Unlock()
	if closed {
		return errEnded
	}
	if server == nil {
		if err := s.attach(ctx); err != nil {
			return err
		}
		s.mu.Lock()
		server = s.server
		s.mu.Unlock()
		if server == nil {
			return errEnded
		}
	}
	x, err := s.settings()
	if err != nil {
		return err
	}
	input := []map[string]string{{"type": "text", "text": text}}
	if running {
		err := server.call(ctx, "turn/steer", map[string]any{
			"threadId": s.Thread(), "expectedTurnId": turn, "input": input,
		}, nil)
		if err == nil {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.withdraw(s.asked) // the owner has written something else
			if s.held != nil {
				s.finish(*s.held) // the turn has ended meanwhile
			}
			return nil
		}
		if _, refused := errors.AsType[*rpcError](err); !refused {
			return err // it may have arrived, so it is not sent again
		}
		s.mu.Lock()
		running = s.running
		s.mu.Unlock()
		if running {
			return agent.ErrBusy
		}
	}

	params := map[string]any{"threadId": s.Thread(), "input": input}
	if model := s.model(); model != "" {
		params["model"] = model
	}
	if effort := s.options.Effort; effort != "" {
		params["effort"] = effort
	} else if s.options.Talk != nil {
		params["effort"] = talkEffort
	}
	s.mu.Lock()
	s.running, s.last, s.plan = true, "", ""
	s.mu.Unlock()
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	err = server.call(ctx, "turn/start", x.forTurn(params), &started)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if _, refused := errors.AsType[*rpcError](err); refused {
			s.running = false
			s.releaseLater()
		}
		return err
	}
	if s.running && s.turn == "" {
		s.turn = started.Turn.ID
	}
	return nil
}

func (s *session) Interrupt(ctx context.Context) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	s.mu.Lock()
	server, turn, running, waits := s.server, s.turn, s.running, s.held != nil
	if waits {
		s.finish(agent.Event{Kind: agent.EventStopped})
	}
	s.mu.Unlock()
	if waits || !running || server == nil {
		return nil
	}
	thread := s.Thread()
	err := server.call(ctx, "turn/interrupt", map[string]string{"threadId": thread, "turnId": turn}, nil)
	if s.options.Talk == nil {
		// The end of a turn leaves its commands running.
		err = errors.Join(err, server.call(ctx, "thread/backgroundTerminals/clean", map[string]string{"threadId": thread}, nil))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return nil // it ended by itself
	}
	return err
}

func (s *session) Answer(ctx context.Context, id, choice string, answers []proto.QuestionAnswer) error {
	s.mu.Lock()
	r := s.open[id]
	if r == nil {
		s.mu.Unlock()
		return agent.ErrNotOpen
	}
	if err := cli.CheckAnswer(r.AgentRequest, choice, answers); err != nil {
		s.mu.Unlock()
		return err
	}
	if id == s.asked {
		s.mu.Unlock()
		return s.answerLater(ctx, r, choice, answers)
	}
	if choice == agent.ChoiceStop {
		delete(s.open, id)
		s.mu.Unlock()
		return s.Interrupt(ctx) // most kinds of requests have no answer that stops the turn
	}
	defer s.mu.Unlock()
	delete(s.open, id)
	s.grants.Add(r.AgentRequest, choice)
	if s.server == nil {
		return errEnded
	}
	var err error
	for _, call := range r.calls {
		err = errors.Join(err, s.server.reply(call, r.reply(choice, answers)))
	}
	return err
}

// answerLater answers a question that Codex does not wait for: the answer is the
// next message of the owner.
func (s *session) answerLater(ctx context.Context, r *openRequest, choice string, answers []proto.QuestionAnswer) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	if choice == agent.ChoiceAnswer {
		var lines []string
		for _, q := range r.Questions {
			title, _, _ := strings.Cut(q.Text, "\n")
			lines = append(lines, title+" "+strings.Join(cli.Picked(q, answers), ", "))
		}
		s.mu.Lock()
		if s.asked != r.ID {
			s.mu.Unlock()
			return agent.ErrNotOpen
		}
		s.mu.Unlock()
		return s.deliver(ctx, strings.Join(lines, "\n"))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asked != r.ID {
		return agent.ErrNotOpen
	}
	delete(s.open, r.ID)
	s.asked = ""
	if s.held != nil {
		s.finish(*s.held)
	}
	return nil
}

// finish ends the turn. s.mu is held.
func (s *session) finish(end agent.Event) {
	for id := range s.open {
		s.withdraw(id)
	}
	clear(s.steps)
	s.grants.EndTurn()
	s.running, s.turn, s.held = false, "", nil
	s.events.Put(end)
	s.releaseLater()
}

// withdraw tells that nobody waits for an answer any more. s.mu is held.
func (s *session) withdraw(id string) {
	if s.open[id] == nil {
		return
	}
	delete(s.open, id)
	if s.asked == id {
		s.asked = ""
	}
	s.events.Put(agent.Event{Kind: agent.EventWithdraw, Text: id})
}

// releaseLater is called when a turn has ended. s.mu is held.
func (s *session) releaseLater() {
	if s.options.Talk != nil || s.closed {
		return
	}
	if s.releases == nil {
		s.releases = time.AfterFunc(releaseAfter, s.release)
	} else {
		s.releases.Reset(releaseAfter)
	}
}

// release lets go of a thread that is not used. Send loads it again.
func (s *session) release() {
	s.sending <- struct{}{}
	defer s.unlock()
	s.mu.Lock()
	server := s.server
	if s.running || s.closed || server == nil {
		s.mu.Unlock()
		return
	}
	s.server = nil
	s.mu.Unlock()
	server.leave(s.thread)
	server.unsubscribe(s.thread)
}

// lost handles the end of the server. A turn is lost with it, or a conversation,
// and the closed channel tells so. Otherwise the next message loads the thread
// again.
func (s *session) lost() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.server = nil
	if s.closed || !s.running && s.options.Talk == nil {
		return
	}
	for id := range s.open {
		s.withdraw(id)
	}
	s.closed = true
	s.events.End()
}

func (s *session) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), closeLimit)
	defer cancel()
	locked := s.lock(ctx) == nil // something may hang; the thread is closed anyway
	if locked {
		defer s.unlock()
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	server, turn, running, thread := s.server, s.turn, s.running, s.thread
	process, mark := s.process, s.mark
	s.server = nil
	if s.releases != nil {
		s.releases.Stop()
	}
	s.mu.Unlock()
	s.events.Close()

	if process != nil {
		defer process.KillMarked(mark)
	}
	if server == nil {
		return nil
	}
	defer server.leave(thread)
	about := map[string]string{"threadId": thread}
	if running {
		_ = server.call(ctx, "turn/interrupt", map[string]string{"threadId": thread, "turnId": turn}, nil)
	}
	if s.options.Talk == nil {
		_ = server.call(ctx, "thread/backgroundTerminals/clean", about, nil)
	}
	err := server.call(ctx, "thread/unsubscribe", about, nil)
	if errors.Is(err, errEnded) {
		return nil
	}
	return err
}
