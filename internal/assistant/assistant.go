// Package assistant is the conversation in the chat screen. It keeps one session
// of a model open, so an answer starts as soon as the question is asked, and it
// gives the model the owner's tools.
package assistant

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	topic       = "chat"
	shownLimit  = 40
	textLimit   = 8000
	saveEvery   = time.Second
	answerLimit = 3 * time.Minute
	reopenEvery = time.Minute
)

type Options struct {
	Store    *store.Store
	Bus      core.Bus
	Settings core.Settings
	Agents   []agent.Provider
	Plans    core.Plans
	// Tools is asked when a model connects to MCP.
	Tools func() []core.Tool
	// MCPURL is where MCP() is served. It must already accept connections when
	// Run starts, or the first session has no tools.
	MCPURL string
	// Heard returns what was said around the owner in the last minutes, or "".
	Heard func() string
	Log   *slog.Logger
}

type Assistant struct {
	Options
	messages messages
	brains   *brains
	token    string // of the MCP server, new in every run

	wake  chan struct{}
	spare chan spare
	slots chan struct{} // one for every running Quick

	mu      sync.Mutex
	chat    string // the current chat, "" before the first message
	brain   proto.AgentID
	next    *question // asked and not yet taken by Run
	current *question // being answered, next included
}

// question is one message of the owner and the answer that grows under it.
type question struct {
	ctx  context.Context // ends when the answer is finished or stopped
	stop context.CancelFunc

	chat  string
	asked string // id of the owner's message
	id    string // id of the answer
	text  string
	where proto.VoiceContext // the screen in front of the owner

	// Guarded by Assistant.mu.
	answer string
	note   string
	saved  time.Time
}

var (
	_ core.Assistant = (*Assistant)(nil)
	_ core.Module    = (*Assistant)(nil)
	_ core.Runner    = (*Assistant)(nil)
)

func New(o Options) *Assistant {
	a := &Assistant{
		Options:  o,
		messages: messages{o.Store},
		brains:   newBrains(o.Agents, o.Store, o.Log),
		token:    rand.Text(),
		wake:     make(chan struct{}, 1),
		spare:    make(chan spare),
		slots:    make(chan struct{}, 2),
	}
	settings := o.Settings.Get()
	a.brain = a.brains.first(settings.Brain)
	var err error
	if a.chat, err = a.messages.recover(context.Background(), interrupted(settings.Lang)); err != nil {
		o.Log.Error("load the chat", "error", err)
	}
	o.Settings.OnChange(func(proto.Settings) { a.poke() })
	o.Bus.Topic(topic, a.load)
	// A late repeat of a stop must not stop the next answer, so it runs once too.
	o.Bus.HandleOnce("chat.send", func(ctx context.Context, _ core.Client, body json.RawMessage) (any, error) {
		var in proto.ChatSend
		if err := json.Unmarshal(body, &in); err != nil {
			return nil, proto.Fail(proto.BadRequest, a.text("Не понял сообщение.", "The message is not readable."))
		}
		id, err := a.Ask(ctx, in.Text)
		if err != nil {
			return nil, err
		}
		return proto.MessageID{MessageID: id}, nil
	})
	o.Bus.HandleOnce("chat.stop", func(context.Context, core.Client, json.RawMessage) (any, error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.finish(a.current, stateStopped, "")
		return struct{}{}, nil
	})
	o.Bus.HandleOnce("chat.new", func(ctx context.Context, _ core.Client, _ json.RawMessage) (any, error) {
		return struct{}{}, a.renew(ctx)
	})
	return a
}

func (a *Assistant) Info(context.Context) proto.ModuleInfo {
	return proto.ModuleInfo{ID: "chat", Title: a.text("Чат", "Chat"), Screen: proto.ScreenChat}
}

func (a *Assistant) text(ru, en string) string {
	return core.Text(a.Settings.Get().Lang, ru, en)
}

func (a *Assistant) load(ctx context.Context, _ string) (any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	messages, err := a.messages.last(ctx, a.chat, shownLimit)
	if err != nil {
		return nil, err
	}
	if q := a.current; q != nil {
		for i := range messages {
			if messages[i].ID == q.id {
				messages[i].Text, messages[i].Note = strings.TrimSpace(q.answer), q.note
			}
		}
	}
	return proto.Chat{ID: a.chat, Busy: a.current != nil, Messages: messages, Brain: a.brain}, nil
}

// Ask adds the owner's message to the chat and answers in the background. An
// answer that is still being written stops where it is.
func (a *Assistant) Ask(ctx context.Context, text string) (string, error) {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return "", proto.Fail(proto.BadRequest, a.text("Пустое сообщение.", "The message is empty."))
	case utf8.RuneCountInString(text) > textLimit:
		return "", proto.Fail(proto.BadRequest, a.text("Слишком длинное сообщение.", "The message is too long."))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	origin := core.Origin(ctx)
	if origin != "" {
		if id, err := a.messages.asked(ctx, origin); id != "" || err != nil {
			return id, err
		}
	}
	if a.chat == "" {
		chat, err := a.messages.begin(ctx)
		if err != nil {
			return "", err
		}
		a.chat = chat
	}
	asked, answer, err := a.messages.add(ctx, a.chat, origin, text)
	if err != nil {
		return "", err
	}
	a.finish(a.current, stateStopped, "")
	q := &question{chat: a.chat, asked: asked, id: answer, text: text, where: core.Where(ctx), saved: time.Now()}
	q.ctx, q.stop = context.WithCancel(context.Background())
	a.next, a.current = q, q
	a.poke()
	a.Bus.Changed(topic)
	return asked, nil
}

// renew starts an empty chat, unless the current one is still empty.
func (a *Assistant) renew(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	messages, err := a.messages.last(ctx, a.chat, 1)
	if err != nil || len(messages) == 0 {
		return err
	}
	chat, err := a.messages.begin(ctx)
	if err != nil {
		return err
	}
	a.finish(a.current, stateStopped, "")
	a.chat = chat
	a.poke()
	a.Bus.Changed(topic)
	return nil
}

// finish closes the answer once; a.mu is held. What arrives after it is dropped.
func (a *Assistant) finish(q *question, state, note string) {
	if q == nil || a.current != q {
		return
	}
	a.current, a.next = nil, nil
	q.stop()
	if err := a.messages.save(context.Background(), q.id, strings.TrimSpace(q.answer), state, note); err != nil {
		a.Log.Error("save an answer", "error", err)
	}
	a.Bus.Changed(topic)
}

func (a *Assistant) poke() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func interrupted(lang proto.Lang) string {
	return core.Text(lang, "Прервано перезапуском. Спросите ещё раз.", "Interrupted by a restart. Ask again.")
}
