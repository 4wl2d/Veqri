// Package agenttest is a coding agent that a test writes the part of.
//
//	claude := agenttest.New(proto.Claude)
//	claude.Script = func(o agent.Options, text string) []agent.Event {
//		return agenttest.Says("Готово")
//	}
//
// Without a Script the test plays the agent itself with Session.Emit.
package agenttest

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/proto"
)

// Provider is a fake agent.Provider. Set its public fields before the first use.
type Provider struct {
	// Script answers every accepted Send with these events, in order.
	Script func(o agent.Options, text string) []agent.Event
	// Opening runs at the start of Open and may wait or refuse.
	Opening func(ctx context.Context, o agent.Options) error
	// NoSteer makes Send return agent.ErrBusy during a turn.
	NoSteer bool
	// Deaf makes Interrupt do nothing.
	Deaf bool

	id       proto.AgentID
	mu       sync.Mutex
	checkErr error
	openErr  error
	sendErr  error
	checks   int
	sessions []*Session
}

func New(id proto.AgentID) *Provider { return &Provider{id: id} }

func (p *Provider) ID() proto.AgentID { return p.id }

func (p *Provider) Label() string {
	if p.id == proto.Codex {
		return "Codex"
	}
	return "Claude"
}

// FailCheck, FailOpen and FailSend set the error of all later calls; nil ends it.
func (p *Provider) FailCheck(err error) { p.set(&p.checkErr, err) }
func (p *Provider) FailOpen(err error)  { p.set(&p.openErr, err) }
func (p *Provider) FailSend(err error)  { p.set(&p.sendErr, err) }

func (p *Provider) set(field *error, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	*field = err
}

// Checks is how often Check was called.
func (p *Provider) Checks() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.checks
}

func (p *Provider) Check(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checks++
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.checkErr
}

// Open starts a session that announces its thread at once.
func (p *Provider) Open(ctx context.Context, o agent.Options) (agent.Session, error) {
	if p.Opening != nil {
		if err := p.Opening(ctx, o); err != nil {
			return nil, err
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.openErr != nil {
		return nil, p.openErr
	}
	s := &Session{
		Options:  o,
		provider: p,
		thread:   o.Resume,
		events:   make(chan agent.Event, 1024),
		done:     make(chan struct{}),
	}
	if s.thread == "" {
		s.thread = fmt.Sprintf("%s-thread-%d", p.id, len(p.sessions)+1)
	}
	p.sessions = append(p.sessions, s)
	s.events <- agent.Event{Kind: agent.EventThread, Text: s.thread}
	return s, nil
}

// Sessions returns every session opened so far, oldest first.
func (p *Provider) Sessions() []*Session {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sessions)
}

// Last returns the newest session, or nil.
func (p *Provider) Last() *Session {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.sessions) == 0 {
		return nil
	}
	return p.sessions[len(p.sessions)-1]
}

// Answer is one call of Session.Answer.
type Answer struct {
	RequestID string
	Choice    string
	Answers   []proto.QuestionAnswer
}

// Session is a fake agent.Session.
type Session struct {
	Options agent.Options

	provider *Provider
	thread   string
	events   chan agent.Event
	done     chan struct{}
	end      sync.Once
	emitting sync.Mutex // held while the events channel is in use

	mu         sync.Mutex
	turn       bool
	sent       []string
	answers    []Answer
	interrupts int
}

func (s *Session) Thread() string { return s.thread }

func (s *Session) Events() <-chan agent.Event { return s.events }

func (s *Session) Send(_ context.Context, text string) error {
	p := s.provider
	p.mu.Lock()
	err := p.sendErr
	p.mu.Unlock()
	if err != nil {
		return err
	}
	if s.Closed() {
		return fmt.Errorf("send to a closed session")
	}
	s.mu.Lock()
	if s.turn && p.NoSteer {
		s.mu.Unlock()
		return agent.ErrBusy
	}
	s.turn = true
	s.sent = append(s.sent, text)
	s.mu.Unlock()
	if p.Script != nil {
		s.Emit(p.Script(s.Options, text)...)
	}
	return nil
}

func (s *Session) Answer(_ context.Context, requestID, choice string, answers []proto.QuestionAnswer) error {
	if s.Closed() {
		return fmt.Errorf("answer to a closed session")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers = append(s.answers, Answer{requestID, choice, answers})
	return nil
}

// Interrupt ends the turn with EventStopped, as a real agent does.
func (s *Session) Interrupt(context.Context) error {
	s.mu.Lock()
	s.interrupts++
	turn := s.turn
	s.mu.Unlock()
	if turn && !s.provider.Deaf {
		s.Emit(agent.Event{Kind: agent.EventStopped})
	}
	return nil
}

func (s *Session) Close() error {
	s.end.Do(func() {
		close(s.done) // releases an Emit that waits for a reader
		s.emitting.Lock()
		defer s.emitting.Unlock()
		close(s.events)
	})
	return nil
}

// Emit plays events of the agent. After Close it does nothing.
func (s *Session) Emit(events ...agent.Event) {
	s.emitting.Lock()
	defer s.emitting.Unlock()
	for _, event := range events {
		if s.Closed() {
			return
		}
		switch event.Kind {
		case agent.EventDone, agent.EventStopped, agent.EventFailed:
			s.mu.Lock()
			s.turn = false
			s.mu.Unlock()
		}
		select {
		case s.events <- event:
		case <-s.done:
			return
		}
	}
}

// Sent returns the texts the session accepted.
func (s *Session) Sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

func (s *Session) Answers() []Answer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.answers)
}

func (s *Session) Interrupts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.interrupts
}

func (s *Session) Closed() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// Says is a whole turn that answers with text.
func Says(text string) []agent.Event {
	return []agent.Event{
		{Kind: agent.EventDelta, Text: text},
		{Kind: agent.EventMessage, Text: text},
		{Kind: agent.EventDone, Text: text},
	}
}

// Asks is a question the agent waits on.
func Asks(request proto.AgentRequest) agent.Event {
	return agent.Event{Kind: agent.EventRequest, Request: &request}
}
