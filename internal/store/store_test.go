package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenTwiceKeepsData(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "veqri.db")
	first, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Put(ctx, "k", map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	var value map[string]int
	if found, err := second.Get(ctx, "k", &value); err != nil || !found || value["a"] != 1 {
		t.Fatalf("found=%v value=%v err=%v", found, value, err)
	}
	if found, err := second.Get(ctx, "missing", &value); err != nil || found {
		t.Fatalf("missing key: found=%v err=%v", found, err)
	}
}

// A loss of power cannot be tried here, so this looks at what SQLite is told.
func TestCommitsReachTheDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "veqri.db")
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for pragma, want := range map[string]int{"synchronous": 2, "fullfsync": 1} {
		var got int
		if err := s.DB().QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %d, %v; want %d", pragma, got, err, want)
		}
	}
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", filepath.Base(name), info, err)
		}
	}
}

func TestRefusesNewerDatabaseAndChangedMigration(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]string{
		"newer":   "INSERT INTO schema_migrations(version, checksum, applied_at) VALUES (999, 'x', 0)",
		"changed": "UPDATE schema_migrations SET checksum = 'x' WHERE version = 1",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "veqri.db")
			s, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.DB().ExecContext(ctx, change); err != nil {
				t.Fatal(err)
			}
			_ = s.Close()
			if s, err := Open(ctx, path); err == nil {
				_ = s.Close()
				t.Fatal("opened")
			}
		})
	}
}

func TestTxRollsBack(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	stop := errors.New("stop")
	err = s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO kv(key, value, updated_at) VALUES ('k', '1', 0)"); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	var n int
	if found, _ := s.Get(ctx, "k", &n); found {
		t.Fatal("write survived a rollback")
	}
}

func TestNotesSearchFollowsEdits(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	count := func(word string) (n int) {
		t.Helper()
		if err := s.DB().QueryRowContext(ctx, "SELECT count(*) FROM notes_text WHERE notes_text MATCH ?", word).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := s.DB().ExecContext(ctx, "INSERT INTO notes(id, text, created_at, updated_at) VALUES ('1', 'Купить молоко', 0, 0)"); err != nil {
		t.Fatal(err)
	}
	if count("молок*") != 1 {
		t.Fatal("new note not found")
	}
	if _, err := s.DB().ExecContext(ctx, "UPDATE notes SET text = 'Купить хлеб' WHERE id = '1'"); err != nil {
		t.Fatal(err)
	}
	if count("молок*") != 0 || count("хлеб") != 1 {
		t.Fatal("search kept the old text")
	}
}
