package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"runtime/debug"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const keepAnswers = 7 * 24 * time.Hour

type operation struct {
	handler core.Handler
	once    bool
}

type receiptKey struct{ deviceID, requestID string }

// onceCall is a running HandleOnce operation. answer is set before done closes.
type onceCall struct {
	digest string
	done   chan struct{}
	answer proto.Response
}

func (h *Hub) Handle(op string, handler core.Handler) {
	h.register(op, operation{handler: handler})
}

func (h *Hub) HandleOnce(op string, handler core.Handler) {
	h.register(op, operation{handler: handler, once: true})
}

func (h *Hub) register(name string, op operation) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, taken := h.ops[name]; taken {
		panic("operation " + name + " is registered twice")
	}
	h.ops[name] = op
}

// run answers a request in the background.
func (c *client) run(req proto.Request) {
	h, lang := c.hub, c.lang
	h.mu.Lock()
	op, known := h.ops[req.Op]
	h.mu.Unlock()
	if !known {
		c.refuse(req, proto.BadRequest, "Эта версия VEQRI так не умеет. Обновите её на компьютере.",
			"This VEQRI cannot do that. Update it on the computer.")
		return
	}
	if c.active.Load() >= maxActive {
		c.refuse(req, proto.Busy, "Слишком много запросов. Подождите немного.", "Too many requests. Wait a little.")
		return
	}
	c.active.Add(1)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.start(func() {
		defer c.active.Add(-1)
		var answer proto.Response
		if op.once {
			answer = h.once(c, req, op.handler, lang)
		} else {
			answer = h.perform(c.ctx, c.from, req, op.handler, lang)
		}
		c.send(encode(answer))
	})
}

// perform runs a handler and turns whatever happens into an answer.
func (h *Hub) perform(ctx context.Context, from core.Client, req proto.Request, handler core.Handler, lang proto.Lang) (answer proto.Response) {
	broken := refusal(req, proto.Internal, core.Text(lang,
		"Что-то сломалось. Попробуйте ещё раз.", "Something went wrong. Try again."))
	defer func() {
		if p := recover(); p != nil {
			h.log.Error("an operation panicked", "op", req.Op, "panic", p, "stack", string(debug.Stack()))
			answer = broken
		}
	}()
	result, err := handler(core.WithOrigin(ctx, req.ID), from, req.Body)
	body := json.RawMessage("{}")
	if err == nil && result != nil {
		body, err = json.Marshal(result)
	}
	if err == nil {
		return proto.Response{Re: req.ID, OK: true, Body: body}
	}
	answer = broken
	var known *proto.Error
	if errors.As(err, &known) {
		answer.Error = known
	}
	if answer.Error.Code == proto.Internal && ctx.Err() == nil {
		h.log.Error("an operation failed", "op", req.Op, "error", err)
	}
	return answer
}

// once runs the handler at most once for a request id. It goes on when the
// client is gone: the client asks again with the same id and gets the answer.
func (h *Hub) once(c *client, req proto.Request, handler core.Handler, lang proto.Lang) proto.Response {
	key := receiptKey{c.from.DeviceID, req.ID}
	digest := digest(req)
	h.mu.Lock()
	call := h.running[key]
	if call == nil {
		call = &onceCall{digest: digest, done: make(chan struct{})}
		started := h.start(func() {
			call.answer = h.answerOnce(key, digest, c.from, req, handler, lang)
			h.mu.Lock()
			delete(h.running, key)
			h.mu.Unlock()
			close(call.done)
		})
		if started {
			h.running[key] = call
		}
	}
	h.mu.Unlock()
	if call.digest != digest {
		return reused(req, lang)
	}
	select {
	case <-call.done:
		return call.answer
	case <-c.ctx.Done():
		return proto.Response{} // nobody is there to read it
	}
}

func (h *Hub) answerOnce(key receiptKey, digest string, from core.Client, req proto.Request, handler core.Handler, lang proto.Lang) proto.Response {
	kept, answer, err := h.kept(key)
	if err != nil {
		h.log.Error("cannot look an answer up", "op", req.Op, "error", err)
		return refusal(req, proto.Internal, core.Text(lang, "Что-то сломалось. Попробуйте ещё раз.", "Something went wrong. Try again."))
	}
	if kept == digest {
		return answer
	}
	if kept != "" {
		return reused(req, lang)
	}
	answer = h.perform(h.ctx, from, req, handler, lang)
	if final(answer) {
		if err := h.keep(key, digest, answer); err != nil {
			h.log.Error("cannot store an answer", "op", req.Op, "error", err)
		}
	}
	return answer
}

func reused(req proto.Request, lang proto.Lang) proto.Response {
	return refusal(req, proto.Conflict, core.Text(lang,
		"Этот номер уже занят другим запросом", "This id belongs to another request"))
}

// final reports whether asking again would give the same answer.
func final(answer proto.Response) bool {
	if answer.OK {
		return true
	}
	switch answer.Error.Code {
	case proto.Busy, proto.Unavailable, proto.PhoneOffline, proto.Internal:
		return false
	}
	return true
}

func digest(req proto.Request) string {
	var body bytes.Buffer
	_ = json.Compact(&body, req.Body) // it was decoded, so it is valid
	sum := sha256.Sum256(append([]byte(req.Op+"\x00"), body.Bytes()...))
	return hex.EncodeToString(sum[:])
}

// kept returns the stored answer and its digest, or "" when there is none.
func (h *Hub) kept(key receiptKey) (digest string, answer proto.Response, err error) {
	var text string
	err = h.store.DB().QueryRowContext(h.ctx, "SELECT digest, answer FROM receipts WHERE device_id = ? AND request_id = ? AND created_at > ?",
		key.deviceID, key.requestID, store.Millis(time.Now().Add(-keepAnswers))).Scan(&digest, &text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", answer, nil
	}
	if err != nil {
		return "", answer, err
	}
	return digest, answer, json.Unmarshal([]byte(text), &answer)
}

// keep stores the answer even when the core is closing: the work is done, and
// the client will ask again. Old answers go at the same time.
func (h *Hub) keep(key receiptKey, digest string, answer proto.Response) error {
	ctx, now := context.WithoutCancel(h.ctx), time.Now()
	return h.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM receipts WHERE created_at <= ?", store.Millis(now.Add(-keepAnswers))); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO receipts(device_id, request_id, digest, answer, created_at) VALUES (?, ?, ?, ?, ?)",
			key.deviceID, key.requestID, digest, string(encode(answer)), store.Millis(now))
		return err
	})
}
