package assistant

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	stateStreaming = "streaming"
	stateDone      = "done"
	stateStopped   = "stopped"
	stateFailed    = "failed"
)

// messages is the chat in the store.
type messages struct{ store *store.Store }

// recover closes answers that an earlier run left open and returns the current
// chat, "" when there is none.
func (m messages) recover(ctx context.Context, note string) (chat string, err error) {
	if _, err := m.store.DB().ExecContext(ctx, "UPDATE chat_messages SET state = ?, note = ? WHERE state = ?",
		stateFailed, note, stateStreaming); err != nil {
		return "", err
	}
	err = m.store.DB().QueryRowContext(ctx,
		"SELECT id FROM chats WHERE closed_at IS NULL ORDER BY created_at DESC, rowid DESC LIMIT 1").Scan(&chat)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return chat, err
}

// begin closes the current chat and opens an empty one.
func (m messages) begin(ctx context.Context) (chat string, err error) {
	chat = ids.New()
	err = m.store.Tx(ctx, func(tx *sql.Tx) error {
		now := store.Millis(time.Now())
		if _, err := tx.ExecContext(ctx, "UPDATE chats SET closed_at = ? WHERE closed_at IS NULL", now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO chats(id, created_at) VALUES (?, ?)", chat, now)
		return err
	})
	return chat, err
}

// asked returns the owner's message that the origin already added, or "".
func (m messages) asked(ctx context.Context, origin string) (id string, err error) {
	err = m.store.DB().QueryRowContext(ctx, "SELECT id FROM chat_messages WHERE origin = ?", origin).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// add stores the owner's message together with the answer that will follow.
func (m messages) add(ctx context.Context, chat, origin, text string) (asked, answer string, err error) {
	asked, answer = ids.New(), ids.New()
	err = m.store.Tx(ctx, func(tx *sql.Tx) error {
		var seq int
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) FROM chat_messages WHERE chat_id = ?", chat).Scan(&seq); err != nil {
			return err
		}
		now := store.Millis(time.Now())
		const insert = "INSERT INTO chat_messages(id, chat_id, seq, origin, role, text, state, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)"
		if _, err := tx.ExecContext(ctx, insert, asked, chat, seq+1, sql.NullString{String: origin, Valid: origin != ""},
			"you", text, stateDone, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, insert, answer, chat, seq+2, nil, "assistant", "", stateStreaming, now)
		return err
	})
	return asked, answer, err
}

func (m messages) save(ctx context.Context, id, text, state, note string) error {
	_, err := m.store.DB().ExecContext(ctx, "UPDATE chat_messages SET text = ?, state = ?, note = ? WHERE id = ?", text, state, note, id)
	return err
}

// last returns the newest messages of a chat, oldest first.
func (m messages) last(ctx context.Context, chat string, limit int) ([]proto.ChatMessage, error) {
	rows, err := m.store.DB().QueryContext(ctx,
		"SELECT id, role, text, state, note, at FROM chat_messages WHERE chat_id = ? ORDER BY seq DESC LIMIT ?", chat, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := []proto.ChatMessage{}
	for rows.Next() {
		var message proto.ChatMessage
		var at int64
		if err := rows.Scan(&message.ID, &message.Role, &message.Text, &message.State, &message.Note, &at); err != nil {
			return nil, err
		}
		message.At = store.Time(at)
		found = append(found, message)
	}
	slices.Reverse(found)
	return found, rows.Err()
}
