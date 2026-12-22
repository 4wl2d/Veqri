// Package store owns the core's SQLite file: opening it privately, applying
// migrations and running transactions. Each package writes the SQL for its own
// tables.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/securefs"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct{ db *sql.DB }

// Open opens the database at path, or a private in-memory one for ":memory:".
func Open(ctx context.Context, path string) (*Store, error) {
	if path != ":memory:" {
		if path == "" || strings.ContainsRune(path, '?') || strings.HasPrefix(strings.ToLower(path), "file:") {
			return nil, errors.New("the database needs a plain file path")
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("create database directory: %w", err)
		}
		if err := securefs.CreateOrSecurePrivateFile(path); err != nil {
			return nil, fmt.Errorf("secure database file: %w", err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// Pragmas belong to a connection, so there is exactly one.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	s := &Store{db: db}
	if err := s.prepare(ctx, path); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) prepare(ctx context.Context, path string) error {
	for _, pragma := range []string{
		"PRAGMA busy_timeout = 5000",
		"PRAGMA foreign_keys = ON",
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = NORMAL",
	} {
		if _, err := s.db.ExecContext(ctx, pragma); err != nil {
			return fmt.Errorf("configure database (%s): %w", pragma, err)
		}
	}
	if err := s.migrate(ctx); err != nil {
		return err
	}
	if path == ":memory:" {
		return nil
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := securefs.EnsurePrivateFileIfExists(path + suffix); err != nil {
			return fmt.Errorf("secure database file: %w", err)
		}
	}
	return nil
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
version INTEGER PRIMARY KEY, checksum TEXT NOT NULL, applied_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("prepare migrations: %w", err)
	}
	entries, err := fs.ReadDir(migrations, "migrations") // sorted by name
	if err != nil {
		return err
	}
	newest := 0
	for _, entry := range entries {
		prefix, _, _ := strings.Cut(entry.Name(), "_")
		version, err := strconv.Atoi(prefix)
		if err != nil {
			return fmt.Errorf("migration %q has no number", entry.Name())
		}
		newest = version
		text, err := migrations.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return err
		}
		sum := sha256.Sum256(text)
		checksum := hex.EncodeToString(sum[:])
		var applied string
		err = s.db.QueryRowContext(ctx, "SELECT checksum FROM schema_migrations WHERE version = ?", version).Scan(&applied)
		if err == nil {
			if applied != checksum {
				return fmt.Errorf("migration %d was changed after it was applied", version)
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := s.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, string(text)); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations(version, checksum, applied_at) VALUES (?, ?, ?)",
				version, checksum, Millis(time.Now()))
			return err
		}); err != nil {
			return fmt.Errorf("apply migration %d: %w", version, err)
		}
	}
	var found int
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&found); err != nil {
		return err
	}
	if found > newest {
		return fmt.Errorf("the database is at version %d, this build knows %d", found, newest)
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

// DB is the single shared connection. Close every Rows before the next query,
// or the next query waits for ever.
func (s *Store) DB() *sql.DB { return s.db }

// Tx runs fn in a transaction. Use only tx inside fn, never the Store.
func (s *Store) Tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Get reads a small JSON value. found is false when the key was never set.
func (s *Store) Get(ctx context.Context, key string, value any) (found bool, err error) {
	var text string
	err = s.db.QueryRowContext(ctx, "SELECT value FROM kv WHERE key = ?", key).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(text), value)
}

// Put stores a small JSON value.
func (s *Store) Put(ctx context.Context, key string, value any) error {
	text, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO kv(key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, key, string(text), Millis(time.Now()))
	return err
}

func Millis(t time.Time) int64 { return t.UnixMilli() }

func Time(millis int64) time.Time { return time.UnixMilli(millis).UTC() }

// NullTime reads a nullable time column.
func NullTime(value sql.NullInt64) *time.Time {
	if !value.Valid {
		return nil
	}
	t := Time(value.Int64)
	return &t
}
