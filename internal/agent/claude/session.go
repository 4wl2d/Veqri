package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/cli"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
)

var errEnded = errors.New("the claude session has ended")

// refusal is what the agent reads when the owner says no.
const refusal = "The owner refused this. Do not try to reach the same result in another way. Go on without it, or say what is missing. This holds until the owner asks for it again."

type session struct {
	log     *slog.Logger
	dir     string
	talk    bool
	process *cli.Process
	events  *cli.Queue

	mu       sync.Mutex
	thread   string
	turn     bool
	begun    bool                    // the agent works on the turn
	stopping bool                    // an interrupt is on its way
	steers   bool                    // the agent tells when it reads a message
	unread   map[string]bool         // messages the agent has not read
	open     map[string]*openRequest // by the id the owner answers
	refused  map[string]bool         // tool calls the owner refused
	steps    map[string]step         // tool calls that are running
	grants   cli.Grants
	replies  map[string]chan reply // our control requests
	last     string                // the last message of the turn
	problem  string                // an error reported outside a turn
	ended    bool
}

// openRequest waits for the owner. Several calls that ask for the same thing at
// once are one request.
type openRequest struct {
	*proto.AgentRequest
	calls []call
}

// call is a can_use_tool request of the agent.
type call struct {
	id      string
	toolUse string
	input   json.RawMessage
}

type reply struct {
	body json.RawMessage
	err  error
}

func newSession(process *cli.Process, o agent.Options, thread string, log *slog.Logger) *session {
	s := &session{
		log: log, dir: o.Dir, talk: o.Talk != nil, process: process, events: cli.NewQueue(), thread: thread,
		unread: map[string]bool{}, open: map[string]*openRequest{}, refused: map[string]bool{},
		steps: map[string]step{}, replies: map[string]chan reply{},
	}
	go func() {
		process.Read(s.line)
		s.lost()
	}()
	return s
}

func (s *session) Thread() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.thread
}

func (s *session) Events() <-chan agent.Event { return s.events.Events() }

// initialize waits until the process is ready and has confirmed its mode.
func (s *session) initialize(ctx context.Context, l launch) error {
	body, err := s.control(ctx, l.initialize)
	s.mu.Lock()
	problem := s.problem
	s.mu.Unlock()
	if strings.Contains(problem, "No conversation found") {
		return agent.ErrGone
	}
	if err != nil {
		if problem != "" {
			err = errors.New(problem)
		}
		return fmt.Errorf("start claude: %w", err)
	}
	var ready struct {
		Mode string `json:"current_permission_mode"`
	}
	if json.Unmarshal(body, &ready) != nil || ready.Mode != l.mode {
		return fmt.Errorf("claude started with the permission mode %q instead of %q", ready.Mode, l.mode)
	}
	return nil
}

func (s *session) Send(_ context.Context, text string) error {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return errEnded
	}
	if s.turn && (s.stopping || !s.steers) {
		s.mu.Unlock()
		return agent.ErrBusy
	}
	id := ids.New()
	first := !s.turn
	if first {
		s.turn, s.last = true, ""
	}
	s.unread[id] = true
	s.mu.Unlock()

	err := s.process.Write(map[string]any{
		"type": "user", "uuid": id, "message": map[string]any{"role": "user", "content": text},
	})
	if err != nil {
		s.mu.Lock()
		delete(s.unread, id)
		if first {
			s.turn = false
		}
		s.mu.Unlock()
	}
	return err
}

func (s *session) Interrupt(ctx context.Context) error {
	s.mu.Lock()
	if !s.turn || s.ended {
		s.mu.Unlock()
		return nil
	}
	s.stopping = true
	s.mu.Unlock()
	_, err := s.control(ctx, map[string]any{"subtype": "interrupt", "cancel_queued": true})
	return err
}

func (s *session) Answer(_ context.Context, id, choice string, answers []proto.QuestionAnswer) error {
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
	delete(s.open, id)
	s.grants.Add(r.AgentRequest, choice)
	refused := choice == agent.ChoiceDeny || choice == agent.ChoiceStop
	if refused {
		for _, c := range r.calls {
			s.refused[c.toolUse] = true
		}
	}
	s.stopping = s.stopping || choice == agent.ChoiceStop
	s.mu.Unlock()

	var err error
	for _, c := range r.calls {
		switch {
		case refused:
			err = errors.Join(err, s.respond(c.id, map[string]any{"behavior": "deny", "message": refusal, "interrupt": choice == agent.ChoiceStop}))
		case choice == agent.ChoiceAnswer:
			err = errors.Join(err, s.respond(c.id, allow(answered(c.input, r.Questions, answers))))
		default:
			err = errors.Join(err, s.respond(c.id, allow(c.input)))
		}
	}
	return err
}

func allow(input any) map[string]any {
	return map[string]any{"behavior": "allow", "updatedInput": input}
}

// answered adds the answers to the arguments of AskUserQuestion, by the text of
// the question.
func answered(raw json.RawMessage, questions []proto.Question, answers []proto.QuestionAnswer) map[string]any {
	input := map[string]any{}
	_ = json.Unmarshal(raw, &input)
	texts := map[string]string{}
	for i, q := range decode(raw).Questions {
		texts[q.Question] = strings.Join(cli.Picked(questions[i], answers), ", ")
	}
	input["answers"] = texts
	return input
}

func (s *session) Close() error {
	s.mu.Lock()
	s.ended = true
	s.mu.Unlock()
	s.process.Stop()
	s.events.Close()
	return nil
}

// lost ends the session after its process. The closed channel tells a consumer
// that a turn has no result.
func (s *session) lost() {
	status := s.process.Status()
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, waiting := range s.replies {
		delete(s.replies, id)
		waiting <- reply{err: errEnded}
	}
	if s.turn && !s.ended {
		s.log.Warn("claude ended in the middle of a turn", "status", status)
	}
	for id := range s.open {
		s.withdraw(id)
	}
	s.ended = true
	s.events.End()
}

// finish ends the turn. s.mu is held.
func (s *session) finish(end agent.Event) {
	for id := range s.open {
		s.withdraw(id)
	}
	clear(s.unread)
	clear(s.refused)
	clear(s.steps)
	s.grants.EndTurn()
	s.turn, s.begun, s.stopping = false, false, false
	s.events.Put(end)
}

// withdraw tells that the agent does not wait for an answer any more. s.mu is held.
func (s *session) withdraw(id string) {
	delete(s.open, id)
	s.events.Put(agent.Event{Kind: agent.EventWithdraw, Text: id})
}

// control sends a control request and waits for the answer.
func (s *session) control(ctx context.Context, request map[string]any) (json.RawMessage, error) {
	id := ids.New()
	answer := make(chan reply, 1)
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return nil, errEnded
	}
	s.replies[id] = answer
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.replies, id)
		s.mu.Unlock()
	}()
	if err := s.process.Write(map[string]any{"type": "control_request", "request_id": id, "request": request}); err != nil {
		select { // the reason, if there is one, is in the output that is still being read
		case <-s.process.Done():
		case <-ctx.Done():
		}
		return nil, err
	}
	select {
	case r := <-answer:
		return r.body, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *session) respond(id string, body any) error {
	return s.process.Write(map[string]any{"type": "control_response", "response": map[string]any{
		"subtype": "success", "request_id": id, "response": body,
	}})
}
