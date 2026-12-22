package listen

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/veqri/veqri/internal/store"
)

// restore loads the conversation of an earlier run. One that had not ended goes
// on and waits for its sound.
func (s *Service) restore(ctx context.Context) error {
	c := &conversation{}
	var started int64
	var ended sql.NullInt64
	var captions string
	var end sql.NullString
	err := s.Store.DB().QueryRowContext(ctx,
		"SELECT id, started_at, ended_at, translate, captions, summary FROM conversations ORDER BY started_at DESC LIMIT 1").
		Scan(&c.id, &started, &ended, &c.translate, &captions, &end)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	c.started, c.ended = store.Time(started), store.NullTime(ended)
	if err := json.Unmarshal([]byte(captions), &c.captions); err != nil {
		return err
	}
	if end.Valid {
		if err := json.Unmarshal([]byte(end.String), &c.summary); err != nil {
			return err
		}
	}
	s.adopt(c)
	return nil
}

// replace leaves c as the only stored conversation, or none. Other people did
// not agree to an archive of what they said.
func (s *Service) replace(ctx context.Context, c *conversation) error {
	return s.Store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM conversations"); err != nil || c == nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO conversations(id, started_at, translate) VALUES (?, ?, ?)",
			c.id, store.Millis(c.started), c.translate)
		return err
	})
}

// save stores what may have changed; s.mu is held.
func (s *Service) save(ctx context.Context, c *conversation) error {
	said := []caption{}
	for _, caption := range c.captions {
		if caption.Final {
			said = append(said, caption)
		}
	}
	captions, err := json.Marshal(said)
	if err != nil {
		return err
	}
	var end sql.NullString
	if c.summary.stored() {
		text, err := json.Marshal(c.summary)
		if err != nil {
			return err
		}
		end = sql.NullString{String: string(text), Valid: true}
	}
	var ended sql.NullInt64
	if c.ended != nil {
		ended = sql.NullInt64{Int64: store.Millis(*c.ended), Valid: true}
	}
	_, err = s.Store.DB().ExecContext(ctx, "UPDATE conversations SET ended_at = ?, translate = ?, captions = ?, summary = ? WHERE id = ?",
		ended, c.translate, string(captions), end, c.id)
	return err
}
