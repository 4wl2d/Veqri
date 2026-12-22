package assistant

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/proto"
)

// Run keeps a session open and answers the questions one after another. Only Run
// uses the session of the chat.
func (a *Assistant) Run(ctx context.Context) error {
	var stock sync.WaitGroup
	stock.Go(func() { a.stock(ctx) })
	defer func() {
		stock.Wait()
		a.mu.Lock()
		a.finish(a.current, stateFailed, interrupted(a.Settings.Get().Lang))
		a.mu.Unlock()
		a.brains.closeAll()
	}()

	var t *talk
	var notBefore time.Time
	for ctx.Err() == nil {
		if q := a.take(); q != nil {
			t = a.answer(ctx, t, q)
			continue
		}
		if t != nil && !a.fits(t) {
			discard(t)
			t = nil
		}
		var retry <-chan time.Time
		if wait := time.Until(notBefore); t == nil && wait > 0 {
			retry = time.After(wait)
		} else if t == nil {
			var err error
			if t, err = a.open(ctx); err != nil {
				notBefore = time.Now().Add(reopenEvery)
				continue
			}
		}
		select {
		case <-ctx.Done():
		case <-a.wake:
		case <-retry:
		case <-t.ended():
			// A session that dies soon after its start would die again.
			notBefore = t.opened.Add(reopenEvery)
			discard(t)
			t = nil
		}
	}
	return nil
}

func (a *Assistant) take() *question {
	a.mu.Lock()
	defer a.mu.Unlock()
	q := a.next
	a.next = nil
	return q
}

// open starts a session for the chat before anybody asks.
func (a *Assistant) open(ctx context.Context) (*talk, error) {
	options := agent.Talk{System: chatSystem, Search: true}
	if a.MCPURL != "" {
		options.MCP = &agent.MCP{Name: serverName, URL: a.MCPURL, Token: a.token}
	}
	t, err := a.brains.start(ctx, a.Settings.Get().Brain, true, options)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.brain = t.agent
	a.mu.Unlock()
	a.Bus.Changed(topic)
	return t, nil
}

// discard closes a session without waiting for it; closeAll does that at the end.
func discard(t *talk) {
	if t != nil {
		go t.close()
	}
}

// fits reports whether the next question may go to this session.
func (a *Assistant) fits(t *talk) bool {
	select {
	case <-t.gone:
		return false
	default:
	}
	if setting := a.Settings.Get().Brain; setting != t.setting {
		if a.brains.first(setting) != t.agent {
			return false
		}
		t.setting = setting
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return (!t.used || t.chat == a.chat) && !a.brains.stale(t)
}

// answer asks the model and returns the session for the next question, or nil.
// When a model fails before it said or did anything, the next one is asked.
func (a *Assistant) answer(run context.Context, t *talk, q *question) *talk {
	ctx, cancel := context.WithTimeout(run, answerLimit)
	defer cancel()
	defer context.AfterFunc(q.ctx, cancel)()
	for try := 1; ; try++ {
		if t != nil && !a.fits(t) {
			discard(t)
			t = nil
		}
		var err error
		if t == nil {
			t, err = a.open(run)
		}
		begun := false
		if err == nil {
			begun, err = a.turn(ctx, t, q)
		}
		switch {
		case err == nil:
			return t
		case run.Err() != nil: // Run closes the answer
			discard(t)
			return nil
		case errors.Is(err, errStopped):
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				a.fail(q, ctx.Err())
			}
			a.mu.Lock()
			a.finish(q, stateStopped, "")
			a.mu.Unlock()
			return t
		}
		if t != nil {
			a.Log.Warn("a model did not answer", "agent", t.agent, "error", err)
			if q.ctx.Err() == nil {
				a.brains.fail(t.agent)
			}
			discard(t)
			t = nil
		}
		if q.ctx.Err() != nil {
			return nil
		}
		if begun || try == 2 || errors.Is(err, errNoBrain) {
			a.fail(q, err)
			return nil
		}
	}
}

// turn sends the question and streams the answer into the chat. begun is true
// once the model said something or used a tool.
func (a *Assistant) turn(ctx context.Context, t *talk, q *question) (begun bool, err error) {
	prompt, err := a.prompt(context.WithoutCancel(ctx), q, !t.used)
	if err != nil {
		return false, err
	}
	t.chat = q.chat
	started := time.Now()
	var first time.Duration
	whole := false // the text so far is a complete message, more text is a new one
	last, err := t.ask(ctx, prompt, func(event agent.Event) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.current != q {
			return
		}
		switch event.Kind {
		case agent.EventDelta, agent.EventMessage:
			if !begun {
				first = time.Since(started)
			}
			if event.Kind == agent.EventMessage || whole {
				q.answer = ""
			}
			q.answer += event.Text
			q.note = ""
			whole = event.Kind == agent.EventMessage
		case agent.EventTool:
			q.note = toolNote(a.Settings.Get().Lang, event.Text)
			whole = true
		default:
			return
		}
		begun = true
		if time.Since(q.saved) >= saveEvery {
			q.saved = time.Now()
			if err := a.messages.save(ctx, q.id, q.answer, stateStreaming, q.note); err != nil {
				a.Log.Warn("save a part of an answer", "error", err)
			}
		}
		a.Bus.Changed(topic)
	})
	if first > 0 {
		a.brains.measured(context.WithoutCancel(ctx), t.agent, first)
	}
	if err != nil {
		return begun, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.TrimSpace(last) != "" {
		q.answer = last
	}
	if strings.TrimSpace(q.answer) == "" {
		return begun, errors.New("the answer is empty")
	}
	a.finish(q, stateDone, "")
	return begun, nil
}

func (a *Assistant) fail(q *question, err error) {
	note := a.excuse(err)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.finish(q, stateFailed, note)
}

// excuse explains a failure in one sentence for the owner.
func (a *Assistant) excuse(err error) string {
	var known *proto.Error
	var failed *failure
	switch {
	case errors.As(err, &known):
		return known.Message
	case errors.As(err, &failed) && failed.text != "":
		return a.text("Модель не ответила: ", "The model did not answer: ") + cut(failed.text, 160)
	case errors.Is(err, errNoBrain):
		return a.text("Codex и Claude недоступны. Проверьте вход на компьютере.", "Codex and Claude are not available. Check that they are signed in on the computer.")
	case errors.Is(err, context.DeadlineExceeded):
		return a.text("Ответ занял слишком много времени. Спросите ещё раз.", "The answer took too long. Ask again.")
	default:
		return a.text("Не получилось ответить. Спросите ещё раз.", "There is no answer. Ask again.")
	}
}
