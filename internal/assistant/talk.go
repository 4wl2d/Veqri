package assistant

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/proto"
)

// stopLimit is how long an interrupted model may take to fall silent.
const stopLimit = 3 * time.Second

var (
	// errStopped means the turn ended because its context did. The session is
	// still good; after any other error it is not.
	errStopped = errors.New("the answer was stopped")
	errStuck   = errors.New("the model did not stop")
	errGone    = errors.New("the session ended")
)

// failure is the model's own explanation of why it could not answer.
type failure struct {
	agent proto.AgentID
	text  string
}

func (f *failure) Error() string { return string(f.agent) + " failed: " + f.text }

// talk is one open session of a model. Its events are read all the time, so a
// session that ends by itself is noticed before the next question.
type talk struct {
	agent    proto.AgentID
	session  agent.Session
	opened   time.Time
	setting  string        // Settings.Brain when it was opened
	failures int           // of the model before that
	used     bool          // a question was sent
	chat     string        // the chat of that question
	gone     chan struct{} // closed after the session's last event
	close    func()

	mu   sync.Mutex
	turn *turn
}

type turn struct {
	events chan agent.Event
	over   chan struct{}
}

func (t *talk) read() {
	defer close(t.gone)
	for event := range t.session.Events() {
		t.mu.Lock()
		turn := t.turn
		t.mu.Unlock()
		if turn == nil {
			continue
		}
		select {
		case turn.events <- event:
		case <-turn.over:
		}
	}
}

// ended is closed when the session has ended; it never is for no session.
func (t *talk) ended() <-chan struct{} {
	if t == nil {
		return nil
	}
	return t.gone
}

// ask sends text and passes the events of the answer to on until the turn ends.
// It returns the last message of the turn.
func (t *talk) ask(ctx context.Context, text string, on func(agent.Event)) (string, error) {
	if ctx.Err() != nil {
		return "", errStopped
	}
	turn := &turn{events: make(chan agent.Event), over: make(chan struct{})}
	t.setTurn(turn)
	defer func() {
		t.setTurn(nil)
		close(turn.over)
	}()
	if err := t.session.Send(ctx, text); err != nil {
		return "", err
	}
	t.used = true
	cancelled := ctx.Done()
	var tooLate <-chan time.Time
	for {
		select {
		case <-cancelled:
			cancelled = nil
			tooLate = time.After(stopLimit)
			// The session may wait for its events to be read, so this loop goes on.
			go func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopLimit)
				defer cancel()
				_ = t.session.Interrupt(ctx)
			}()
		case <-tooLate:
			return "", errStuck
		case <-t.gone:
			return "", errGone
		case event := <-turn.events:
			switch event.Kind {
			case agent.EventDone:
				if ctx.Err() != nil {
					return "", errStopped
				}
				return event.Text, nil
			case agent.EventStopped:
				return "", errStopped
			case agent.EventFailed:
				return "", &failure{t.agent, event.Text}
			case agent.EventRequest:
				// Nobody is asked here: a conversation has nothing to permit.
				go func() { _ = t.session.Answer(ctx, event.Request.ID, agent.ChoiceDeny, nil) }()
			default:
				if ctx.Err() == nil {
					on(event)
				}
			}
		}
	}
}

func (t *talk) setTurn(turn *turn) {
	t.mu.Lock()
	t.turn = turn
	t.mu.Unlock()
}
