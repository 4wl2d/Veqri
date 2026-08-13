package persistence

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestProjectCommandRoutingMigrationInstallsDurableInvariants(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	var applied int
	if err := store.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM schema_migrations WHERE version = 5").Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied != 1 {
		t.Fatalf("migration 5 rows = %d", applied)
	}
	for _, table := range []string{"projects", "command_presets", "routing_phrases"} {
		var count int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
WHERE type = 'table' AND name = ?`, table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("table %s count = %d", table, count)
		}
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO routing_phrases(
owner_kind, owner_id, phrase, normalized_phrase, position)
VALUES('project', 'missing', 'missing', 'missing', 0)`); err == nil {
		t.Fatal("routing phrase accepted a nonexistent project owner")
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO projects(id, name, root_path,
created_at, updated_at, enabled) VALUES('invalid', 'Invalid', '/invalid', 'now', 'now', 2)`); err == nil {
		t.Fatal("projects accepted non-boolean enabled state")
	}
}

func TestProjectCommandRoutingMigrationUpgradesSchemaV4AndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema-v4.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"0001_initial.sql",
		"0002_voice_session_controls.sql",
		"0003_task_priority_dismissal.sql",
		"0004_device_credential_rotation.sql",
	} {
		contents, readErr := migrationFiles.ReadFile("migrations/" + name)
		if readErr != nil {
			_ = db.Close()
			t.Fatal(readErr)
		}
		if _, execErr := db.ExecContext(ctx, string(contents)); execErr != nil {
			_ = db.Close()
			t.Fatalf("apply %s: %v", name, execErr)
		}
		version := int(name[3] - '0')
		if _, execErr := db.ExecContext(ctx,
			"INSERT INTO schema_migrations(version, applied_at) VALUES(?, ?)",
			version, "2026-01-01T00:00:00Z"); execErr != nil {
			_ = db.Close()
			t.Fatalf("record %s: %v", name, execErr)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO conversations(
id, external_key, title, transcript_retention, created_at, updated_at)
VALUES('legacy-conversation', 'legacy:routing', 'Legacy', 1,
'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade schema v4: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("repeat migration: %v", err)
	}
	var newestVersion, legacyRows int
	if err := store.db.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&newestVersion); err != nil {
		t.Fatal(err)
	}
	if newestVersion != 5 {
		t.Fatalf("newest migration = %d", newestVersion)
	}
	if err := store.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM conversations WHERE id = 'legacy-conversation'").Scan(&legacyRows); err != nil {
		t.Fatal(err)
	}
	if legacyRows != 1 {
		t.Fatal("schema v4 data was not preserved")
	}
	if _, err := store.GetProject(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("new routing tables unavailable after upgrade: %v", err)
	}
}
