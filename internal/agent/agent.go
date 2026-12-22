// Package agent describes a coding agent that runs on this computer. The
// packages below it speak to Codex and Claude.
package agent

import (
	"context"
	"errors"

	"github.com/veqri/veqri/internal/proto"
)

var (
	ErrNotInstalled = errors.New("the agent is not installed")
	ErrNotSignedIn  = errors.New("the agent is not signed in")
	// ErrBusy means the session is answering and cannot take the call.
	ErrBusy = errors.New("the agent is busy")
	// ErrGone means the provider no longer knows the thread to resume.
	ErrGone = errors.New("the thread no longer exists")
	// ErrInUse means another program, such as the Codex app, has the thread open.
	ErrInUse = errors.New("the thread is open in another program")
	// ErrNotOpen means the request was answered or withdrawn before.
	ErrNotOpen = errors.New("the request is no longer open")
)

// RulesError means that rules of the owner let the agent run commands outside the
// sandbox without a question.
type RulesError struct{ File string }

func (e *RulesError) Error() string {
	return "The rules in " + e.File + " allow commands without a question. Remove the ones that allow something, then try again."
}

type Provider interface {
	ID() proto.AgentID
	Label() string // "Codex", "Claude"
	// Check reports whether the agent can work: it is installed and signed in, and
	// no rules of the owner are in the way. It starts no paid work.
	Check(ctx context.Context) error
	Open(ctx context.Context, o Options) (Session, error)
}

// Options describes one conversation. Exactly one of Dir and Talk is used.
type Options struct {
	// Dir is the project folder. The agent edits files and runs commands inside
	// it without asking, and asks for everything else.
	Dir string
	// Talk is a conversation without access to files or commands.
	Talk *Talk
	// Resume is Session.Thread of an earlier session with a Dir. Nothing is kept of
	// a Talk.
	Resume string
	// Model and Effort are the provider's own names; "" is its default for the
	// kind of session.
	Model  string
	Effort string
}

type Talk struct {
	System string // replaces the coding instructions
	Search bool   // may search the web
	// MCP is a loopback server with the assistant's tools, or nil. All of its
	// tools may run without asking.
	MCP *MCP
}

type MCP struct {
	Name  string
	URL   string
	Token string // sent as a bearer token; never put it in arguments or logs
}

// Session is one running conversation. Its methods are safe for concurrent use.
type Session interface {
	// Thread identifies the conversation for Options.Resume. It is known after
	// the EventThread event.
	Thread() string
	// Send starts a turn. During a turn it adds the text to it when the provider
	// can do that, otherwise it returns ErrBusy.
	Send(ctx context.Context, text string) error
	// Answer replies to an EventRequest. choice is a key of its Choices.
	Answer(ctx context.Context, requestID, choice string, answers []proto.QuestionAnswer) error
	// Interrupt stops the current turn and its commands; the session stays usable.
	Interrupt(ctx context.Context) error
	// Close ends the process or releases the thread, together with every
	// command the agent started.
	Close() error
	// Events is closed after the last event of the session. When the agent dies
	// during a turn it is closed without EventFailed.
	Events() <-chan Event
}

type EventKind string

const (
	EventThread   EventKind = "thread"   // Text: Session.Thread
	EventActivity EventKind = "activity" // Text: what it does right now, empty while it thinks
	EventLog      EventKind = "log"      // Log, Text: a finished step
	EventDelta    EventKind = "delta"    // Text: more of the current answer
	EventMessage  EventKind = "message"  // Text: one whole message of the answer
	EventTool     EventKind = "tool"     // Text: name of an MCP or web tool that starts
	EventRequest  EventKind = "request"  // Request; TaskID is empty
	EventWithdraw EventKind = "withdraw" // Text: id of a request that is no longer open
	EventDone     EventKind = "done"     // Text: the last message of the turn
	EventStopped  EventKind = "stopped"  // the turn was interrupted
	EventFailed   EventKind = "failed"   // Text: why the turn or the session failed
)

// Event carries raw facts: a command, a file name, a question. Texts around them
// ("Runs", "Allow once") are written by the tasks package in the owner's language.
type Event struct {
	Kind    EventKind
	Text    string
	Log     proto.LogKind // for EventLog and EventActivity
	Request *proto.AgentRequest
}

// Keys of RequestChoice. An agent leaves Label and the request's Title empty and
// lists the keys it can accept.
const (
	ChoiceOnce    = "once"    // allow this one time
	ChoiceSession = "session" // allow the same thing until the session ends
	ChoiceDeny    = "deny"    // refuse, the agent goes on
	ChoiceStop    = "stop"    // refuse and stop the turn
	ChoiceAnswer  = "answer"  // the answers to a question
)
