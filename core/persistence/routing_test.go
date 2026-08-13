package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/veqri/veqri/core/observability"
	"github.com/veqri/veqri/core/routing"
)

func TestProjectAndCommandPresetCRUDWithOptimisticVersions(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	project := routing.Project{
		ID: "project-veqri", Name: "Veqri", RootPath: "/work/veqri",
		Aliases:         []string{"проект Veqri", "репозиторий Veqri"},
		DefaultAgentIDs: []string{"builtin.coding"}, DefaultSkillIDs: []string{"dev-knowledge"},
		PromptPrefix: "Read AGENTS.md.", Enabled: true,
	}
	created, err := store.CreateProjectWithAudit(ctx, project,
		routingAudit("audit-project-create", "routing.project.created", "project", project.ID))
	if err != nil {
		t.Fatal(err)
	}
	if created.Version != 1 || created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("created project = %+v", created)
	}
	loaded, err := store.GetProject(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, created) {
		t.Fatalf("loaded project = %+v, want %+v", loaded, created)
	}

	preset := routing.CommandPreset{
		ID: "preset-codex", Name: "Codex", Phrases: []string{"используй Codex"},
		ProjectID: project.ID, AgentIDs: []string{"codex.local"},
		SkillIDs:       []string{"android-cli"},
		PromptTemplate: "Workspace={{workspace}} skills={{skills}}: {{prompt}}", Enabled: true,
	}
	createdPreset, err := store.CreateCommandPresetWithAudit(ctx, preset,
		routingAudit("audit-preset-create", "routing.command_preset.created", "command_preset", preset.ID))
	if err != nil {
		t.Fatal(err)
	}
	loadedPreset, err := store.GetCommandPreset(ctx, preset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loadedPreset, createdPreset) {
		t.Fatalf("loaded preset = %+v, want %+v", loadedPreset, createdPreset)
	}

	created.Enabled = false
	created.Aliases = []string{"архив Veqri"}
	updated, err := store.UpdateProjectWithAudit(ctx, created, created.Version,
		routingAudit("audit-project-update", "routing.project.updated", "project", created.ID))
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version != 2 || updated.Enabled || updated.CreatedAt != created.CreatedAt ||
		!reflect.DeepEqual(updated.Aliases, []string{"архив Veqri"}) {
		t.Fatalf("updated project = %+v", updated)
	}
	if _, err := store.UpdateProjectWithAudit(ctx, created, created.Version,
		routingAudit("audit-project-stale", "routing.project.updated", "project", created.ID)); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale UpdateProjectWithAudit() error = %v", err)
	}

	enabledProjects, err := store.ListProjects(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(enabledProjects) != 0 {
		t.Fatalf("enabled projects = %v", enabledProjects)
	}
	allProjects, err := store.ListProjects(ctx, true)
	if err != nil || len(allProjects) != 1 || allProjects[0].Version != 2 {
		t.Fatalf("all projects = %v, error = %v", allProjects, err)
	}
	presets, err := store.ListCommandPresets(ctx, false)
	if err != nil || len(presets) != 1 || presets[0].ID != preset.ID {
		t.Fatalf("enabled presets = %v, error = %v", presets, err)
	}

	audits, err := store.ListAuditEntries(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(audits) != 3 {
		t.Fatalf("audit entries = %d, want 3", len(audits))
	}
}

func TestNormalizedRoutingPhraseIsGloballyUniqueAndAtomic(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	project := routing.Project{
		ID: "project", Name: "Project", RootPath: "/work/project",
		Aliases: []string{"  ИСПОЛЬЗУЙ, Codex! "}, Enabled: true,
	}
	if _, err := store.CreateProjectWithAudit(ctx, project,
		routingAudit("audit-project", "routing.project.created", "project", project.ID)); err != nil {
		t.Fatal(err)
	}
	preset := routing.CommandPreset{
		ID: "preset", Name: "Preset", Phrases: []string{"используй codex"},
		ProjectID: project.ID, PromptTemplate: "{{prompt}}", Enabled: true,
	}
	if _, err := store.CreateCommandPresetWithAudit(ctx, preset,
		routingAudit("audit-conflicting-preset", "routing.command_preset.created", "command_preset", preset.ID)); !errors.Is(err, ErrConflict) {
		t.Fatalf("normalized phrase conflict error = %v", err)
	}
	if _, err := store.GetCommandPreset(ctx, preset.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("conflicting preset persisted: %v", err)
	}
	entries, err := store.ListAuditEntries(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].ID != "audit-project" {
		t.Fatalf("audit entries after rolled-back conflict = %+v", entries)
	}
}

func TestRoutingMutationsRollBackWhenAuditFails(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER reject_routing_audit
BEFORE INSERT ON audit_entries WHEN NEW.action = 'routing.reject'
BEGIN SELECT RAISE(FAIL, 'injected routing audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	project := routing.Project{ID: "project", Name: "Project", RootPath: "/work/project",
		Aliases: []string{"project"}, Enabled: true}
	if _, err := store.CreateProjectWithAudit(ctx, project,
		routingAudit("audit-rejected-create", "routing.reject", "project", project.ID)); err == nil {
		t.Fatal("project committed without mandatory audit")
	}
	if _, err := store.GetProject(ctx, project.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("project survived failed audit: %v", err)
	}

	created, err := store.CreateProjectWithAudit(ctx, project,
		routingAudit("audit-create", "routing.project.created", "project", project.ID))
	if err != nil {
		t.Fatal(err)
	}
	created.Name = "Changed"
	created.Aliases = []string{"changed"}
	if _, err := store.UpdateProjectWithAudit(ctx, created, created.Version,
		routingAudit("audit-rejected-update", "routing.reject", "project", project.ID)); err == nil {
		t.Fatal("project update committed without mandatory audit")
	}
	durable, err := store.GetProject(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if durable.Name != "Project" || durable.Version != 1 ||
		!reflect.DeepEqual(durable.Aliases, []string{"project"}) {
		t.Fatalf("failed audit mutated project: %+v", durable)
	}
}

func TestCommandPresetUpdateReplacesPhrasesAndCanBeDisabled(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	preset := routing.CommandPreset{ID: "preset", Name: "Preset", Phrases: []string{"run codex"},
		AgentIDs: []string{"codex"}, PromptTemplate: "{{prompt}}", Enabled: true}
	created, err := store.CreateCommandPresetWithAudit(ctx, preset,
		routingAudit("audit-preset-create", "routing.command_preset.created", "command_preset", preset.ID))
	if err != nil {
		t.Fatal(err)
	}
	created.Phrases = []string{"run grok"}
	created.AgentIDs = []string{"grok"}
	created.Enabled = false
	updated, err := store.UpdateCommandPresetWithAudit(ctx, created, created.Version,
		routingAudit("audit-preset-update", "routing.command_preset.updated", "command_preset", preset.ID))
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version != 2 || updated.Enabled ||
		!reflect.DeepEqual(updated.Phrases, []string{"run grok"}) {
		t.Fatalf("updated preset = %+v", updated)
	}
	if enabled, err := store.ListCommandPresets(ctx, false); err != nil || len(enabled) != 0 {
		t.Fatalf("enabled presets = %v, error = %v", enabled, err)
	}

	other := routing.CommandPreset{ID: "other", Name: "Other", Phrases: []string{"run codex"},
		PromptTemplate: "{{prompt}}", Enabled: true}
	if _, err := store.CreateCommandPresetWithAudit(ctx, other,
		routingAudit("audit-other", "routing.command_preset.created", "command_preset", other.ID)); err != nil {
		t.Fatalf("released old phrase could not be claimed: %v", err)
	}
}

func routingAudit(id, action, resourceKind, resourceID string) observability.AuditEntry {
	return observability.AuditEntry{
		ID: id, OccurredAt: time.Now().UTC(), ActorKind: "admin", ActorID: "test-admin",
		Action: action, ResourceKind: resourceKind, ResourceID: resourceID, Decision: "ALLOW",
		Details: json.RawMessage(`{"source":"test"}`), CorrelationID: "correlation-" + id,
	}
}
