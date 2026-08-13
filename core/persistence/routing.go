package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/veqri/veqri/core/observability"
	"github.com/veqri/veqri/core/routing"
)

const (
	routingOwnerProject = "project"
	routingOwnerPreset  = "preset"
)

type routingQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Store) GetProject(ctx context.Context, id string) (routing.Project, error) {
	project, err := scanProject(s.db.QueryRowContext(ctx, `SELECT id, name, root_path,
default_agent_ids_json, default_skill_ids_json, prompt_prefix, enabled, created_at,
updated_at, version FROM projects WHERE id = ?`, id))
	if err != nil {
		return routing.Project{}, err
	}
	project.Aliases, err = loadRoutingPhrases(ctx, s.db, routingOwnerProject, project.ID)
	if err != nil {
		return routing.Project{}, err
	}
	return project, nil
}

func (s *Store) ListProjects(ctx context.Context, includeDisabled bool) ([]routing.Project, error) {
	query := `SELECT id, name, root_path, default_agent_ids_json,
default_skill_ids_json, prompt_prefix, enabled, created_at, updated_at, version
FROM projects`
	if !includeDisabled {
		query += " WHERE enabled = 1"
	}
	query += " ORDER BY name COLLATE NOCASE, id"
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	var result []routing.Project
	for rows.Next() {
		project, scanErr := scanProject(rows)
		if scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		result = append(result, project)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate projects: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close projects: %w", err)
	}
	for index := range result {
		result[index].Aliases, err = loadRoutingPhrases(ctx, s.db, routingOwnerProject, result[index].ID)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

// CreateProjectWithAudit makes the routing configuration and its observable
// audit fact visible in one transaction.
func (s *Store) CreateProjectWithAudit(ctx context.Context, project routing.Project,
	audit observability.AuditEntry) (routing.Project, error) {
	if err := routing.ValidateProject(project); err != nil {
		return routing.Project{}, err
	}
	now := time.Now().UTC()
	project = cloneStoredProject(project)
	project.CreatedAt = now
	project.UpdatedAt = now
	project.Version = 1
	agentsJSON, skillsJSON, err := marshalRoutingLists(project.DefaultAgentIDs, project.DefaultSkillIDs)
	if err != nil {
		return routing.Project{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return routing.Project{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO projects(id, name, root_path,
default_agent_ids_json, default_skill_ids_json, prompt_prefix, enabled, created_at,
updated_at, version) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, project.ID, project.Name,
		project.RootPath, agentsJSON, skillsJSON, project.PromptPrefix, project.Enabled,
		formatTime(project.CreatedAt), formatTime(project.UpdatedAt), project.Version); err != nil {
		return routing.Project{}, routingWriteError("create project", err)
	}
	if err := insertRoutingPhrases(ctx, tx, routingOwnerProject, project.ID, project.Aliases); err != nil {
		return routing.Project{}, err
	}
	if err := insertAuditEntry(ctx, tx, audit); err != nil {
		return routing.Project{}, fmt.Errorf("audit project creation: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return routing.Project{}, fmt.Errorf("commit project creation: %w", err)
	}
	return project, nil
}

// UpdateProjectWithAudit uses expectedVersion as an optimistic lock and never
// deletes the project. Callers retire projects by persisting Enabled=false.
func (s *Store) UpdateProjectWithAudit(ctx context.Context, project routing.Project,
	expectedVersion int64, audit observability.AuditEntry) (routing.Project, error) {
	if expectedVersion < 1 {
		return routing.Project{}, errors.New("expected project version must be positive")
	}
	if err := routing.ValidateProject(project); err != nil {
		return routing.Project{}, err
	}
	project = cloneStoredProject(project)
	agentsJSON, skillsJSON, err := marshalRoutingLists(project.DefaultAgentIDs, project.DefaultSkillIDs)
	if err != nil {
		return routing.Project{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return routing.Project{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var createdAt string
	if err := tx.QueryRowContext(ctx, "SELECT created_at FROM projects WHERE id = ?", project.ID).Scan(&createdAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return routing.Project{}, ErrNotFound
		}
		return routing.Project{}, fmt.Errorf("load project before update: %w", err)
	}
	project.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return routing.Project{}, err
	}
	project.UpdatedAt = time.Now().UTC()
	project.Version = expectedVersion + 1
	result, err := tx.ExecContext(ctx, `UPDATE projects SET name = ?, root_path = ?,
default_agent_ids_json = ?, default_skill_ids_json = ?, prompt_prefix = ?, enabled = ?,
updated_at = ?, version = version + 1 WHERE id = ? AND version = ?`, project.Name,
		project.RootPath, agentsJSON, skillsJSON, project.PromptPrefix, project.Enabled,
		formatTime(project.UpdatedAt), project.ID, expectedVersion)
	if err != nil {
		return routing.Project{}, routingWriteError("update project", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return routing.Project{}, fmt.Errorf("inspect project update: %w", err)
	}
	if changed != 1 {
		return routing.Project{}, ErrConflict
	}
	if err := replaceRoutingPhrases(ctx, tx, routingOwnerProject, project.ID, project.Aliases); err != nil {
		return routing.Project{}, err
	}
	if err := insertAuditEntry(ctx, tx, audit); err != nil {
		return routing.Project{}, fmt.Errorf("audit project update: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return routing.Project{}, fmt.Errorf("commit project update: %w", err)
	}
	return project, nil
}

func (s *Store) GetCommandPreset(ctx context.Context, id string) (routing.CommandPreset, error) {
	preset, err := scanCommandPreset(s.db.QueryRowContext(ctx, `SELECT id, name, project_id,
agent_ids_json, skill_ids_json, prompt_template, enabled, created_at, updated_at, version
FROM command_presets WHERE id = ?`, id))
	if err != nil {
		return routing.CommandPreset{}, err
	}
	preset.Phrases, err = loadRoutingPhrases(ctx, s.db, routingOwnerPreset, preset.ID)
	if err != nil {
		return routing.CommandPreset{}, err
	}
	return preset, nil
}

func (s *Store) ListCommandPresets(ctx context.Context, includeDisabled bool) ([]routing.CommandPreset, error) {
	query := `SELECT id, name, project_id, agent_ids_json, skill_ids_json,
prompt_template, enabled, created_at, updated_at, version FROM command_presets`
	if !includeDisabled {
		query += " WHERE enabled = 1"
	}
	query += " ORDER BY name COLLATE NOCASE, id"
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list command presets: %w", err)
	}
	var result []routing.CommandPreset
	for rows.Next() {
		preset, scanErr := scanCommandPreset(rows)
		if scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		result = append(result, preset)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate command presets: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close command presets: %w", err)
	}
	for index := range result {
		result[index].Phrases, err = loadRoutingPhrases(ctx, s.db, routingOwnerPreset, result[index].ID)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

// CreateCommandPresetWithAudit makes the preset, all normalized phrase claims,
// and its audit fact visible atomically.
func (s *Store) CreateCommandPresetWithAudit(ctx context.Context, preset routing.CommandPreset,
	audit observability.AuditEntry) (routing.CommandPreset, error) {
	if err := routing.ValidateCommandPreset(preset); err != nil {
		return routing.CommandPreset{}, err
	}
	now := time.Now().UTC()
	preset = cloneStoredPreset(preset)
	preset.CreatedAt = now
	preset.UpdatedAt = now
	preset.Version = 1
	agentsJSON, skillsJSON, err := marshalRoutingLists(preset.AgentIDs, preset.SkillIDs)
	if err != nil {
		return routing.CommandPreset{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return routing.CommandPreset{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureRoutingProjectExists(ctx, tx, preset.ProjectID); err != nil {
		return routing.CommandPreset{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO command_presets(id, name, project_id,
agent_ids_json, skill_ids_json, prompt_template, enabled, created_at, updated_at, version)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, preset.ID, preset.Name,
		nullableString(preset.ProjectID), agentsJSON, skillsJSON, preset.PromptTemplate,
		preset.Enabled, formatTime(preset.CreatedAt), formatTime(preset.UpdatedAt), preset.Version); err != nil {
		return routing.CommandPreset{}, routingWriteError("create command preset", err)
	}
	if err := insertRoutingPhrases(ctx, tx, routingOwnerPreset, preset.ID, preset.Phrases); err != nil {
		return routing.CommandPreset{}, err
	}
	if err := insertAuditEntry(ctx, tx, audit); err != nil {
		return routing.CommandPreset{}, fmt.Errorf("audit command preset creation: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return routing.CommandPreset{}, fmt.Errorf("commit command preset creation: %w", err)
	}
	return preset, nil
}

// UpdateCommandPresetWithAudit uses expectedVersion as an optimistic lock and
// retires presets through Enabled=false rather than deletion.
func (s *Store) UpdateCommandPresetWithAudit(ctx context.Context, preset routing.CommandPreset,
	expectedVersion int64, audit observability.AuditEntry) (routing.CommandPreset, error) {
	if expectedVersion < 1 {
		return routing.CommandPreset{}, errors.New("expected command preset version must be positive")
	}
	if err := routing.ValidateCommandPreset(preset); err != nil {
		return routing.CommandPreset{}, err
	}
	preset = cloneStoredPreset(preset)
	agentsJSON, skillsJSON, err := marshalRoutingLists(preset.AgentIDs, preset.SkillIDs)
	if err != nil {
		return routing.CommandPreset{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return routing.CommandPreset{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureRoutingProjectExists(ctx, tx, preset.ProjectID); err != nil {
		return routing.CommandPreset{}, err
	}
	var createdAt string
	if err := tx.QueryRowContext(ctx, "SELECT created_at FROM command_presets WHERE id = ?", preset.ID).Scan(&createdAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return routing.CommandPreset{}, ErrNotFound
		}
		return routing.CommandPreset{}, fmt.Errorf("load command preset before update: %w", err)
	}
	preset.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return routing.CommandPreset{}, err
	}
	preset.UpdatedAt = time.Now().UTC()
	preset.Version = expectedVersion + 1
	result, err := tx.ExecContext(ctx, `UPDATE command_presets SET name = ?, project_id = ?,
agent_ids_json = ?, skill_ids_json = ?, prompt_template = ?, enabled = ?, updated_at = ?,
version = version + 1 WHERE id = ? AND version = ?`, preset.Name,
		nullableString(preset.ProjectID), agentsJSON, skillsJSON, preset.PromptTemplate,
		preset.Enabled, formatTime(preset.UpdatedAt), preset.ID, expectedVersion)
	if err != nil {
		return routing.CommandPreset{}, routingWriteError("update command preset", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return routing.CommandPreset{}, fmt.Errorf("inspect command preset update: %w", err)
	}
	if changed != 1 {
		return routing.CommandPreset{}, ErrConflict
	}
	if err := replaceRoutingPhrases(ctx, tx, routingOwnerPreset, preset.ID, preset.Phrases); err != nil {
		return routing.CommandPreset{}, err
	}
	if err := insertAuditEntry(ctx, tx, audit); err != nil {
		return routing.CommandPreset{}, fmt.Errorf("audit command preset update: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return routing.CommandPreset{}, fmt.Errorf("commit command preset update: %w", err)
	}
	return preset, nil
}

func scanProject(row rowScanner) (routing.Project, error) {
	var project routing.Project
	var agentsJSON, skillsJSON, createdAt, updatedAt string
	if err := row.Scan(&project.ID, &project.Name, &project.RootPath, &agentsJSON,
		&skillsJSON, &project.PromptPrefix, &project.Enabled, &createdAt, &updatedAt,
		&project.Version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return routing.Project{}, ErrNotFound
		}
		return routing.Project{}, fmt.Errorf("scan project: %w", err)
	}
	if err := unmarshalRoutingLists(agentsJSON, skillsJSON,
		&project.DefaultAgentIDs, &project.DefaultSkillIDs); err != nil {
		return routing.Project{}, fmt.Errorf("decode project routing lists: %w", err)
	}
	var err error
	project.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return routing.Project{}, err
	}
	project.UpdatedAt, err = parseTime(updatedAt)
	if err != nil {
		return routing.Project{}, err
	}
	return project, nil
}

func scanCommandPreset(row rowScanner) (routing.CommandPreset, error) {
	var preset routing.CommandPreset
	var projectID sql.NullString
	var agentsJSON, skillsJSON, createdAt, updatedAt string
	if err := row.Scan(&preset.ID, &preset.Name, &projectID, &agentsJSON, &skillsJSON,
		&preset.PromptTemplate, &preset.Enabled, &createdAt, &updatedAt, &preset.Version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return routing.CommandPreset{}, ErrNotFound
		}
		return routing.CommandPreset{}, fmt.Errorf("scan command preset: %w", err)
	}
	preset.ProjectID = projectID.String
	if err := unmarshalRoutingLists(agentsJSON, skillsJSON, &preset.AgentIDs, &preset.SkillIDs); err != nil {
		return routing.CommandPreset{}, fmt.Errorf("decode command preset routing lists: %w", err)
	}
	var err error
	preset.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return routing.CommandPreset{}, err
	}
	preset.UpdatedAt, err = parseTime(updatedAt)
	if err != nil {
		return routing.CommandPreset{}, err
	}
	return preset, nil
}

func loadRoutingPhrases(ctx context.Context, queryer routingQueryer, ownerKind, ownerID string) ([]string, error) {
	rows, err := queryer.QueryContext(ctx, `SELECT phrase FROM routing_phrases
WHERE owner_kind = ? AND owner_id = ? ORDER BY position`, ownerKind, ownerID)
	if err != nil {
		return nil, fmt.Errorf("load %s routing phrases: %w", ownerKind, err)
	}
	defer rows.Close()
	result := make([]string, 0)
	for rows.Next() {
		var phrase string
		if err := rows.Scan(&phrase); err != nil {
			return nil, fmt.Errorf("scan %s routing phrase: %w", ownerKind, err)
		}
		result = append(result, phrase)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s routing phrases: %w", ownerKind, err)
	}
	return result, nil
}

func insertRoutingPhrases(ctx context.Context, tx *sql.Tx, ownerKind, ownerID string,
	phrases []string) error {
	for index, phrase := range phrases {
		normalized := routing.NormalizePhrase(phrase)
		if _, err := tx.ExecContext(ctx, `INSERT INTO routing_phrases(
owner_kind, owner_id, phrase, normalized_phrase, position) VALUES(?, ?, ?, ?, ?)`,
			ownerKind, ownerID, phrase, normalized, index); err != nil {
			return routingWriteError("claim normalized routing phrase "+normalized, err)
		}
	}
	return nil
}

func replaceRoutingPhrases(ctx context.Context, tx *sql.Tx, ownerKind, ownerID string,
	phrases []string) error {
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM routing_phrases WHERE owner_kind = ? AND owner_id = ?", ownerKind, ownerID); err != nil {
		return fmt.Errorf("replace %s routing phrases: %w", ownerKind, err)
	}
	return insertRoutingPhrases(ctx, tx, ownerKind, ownerID, phrases)
}

func ensureRoutingProjectExists(ctx context.Context, tx *sql.Tx, projectID string) error {
	if projectID == "" {
		return nil
	}
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM projects WHERE id = ?", projectID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("command preset project %q: %w", projectID, ErrNotFound)
		}
		return fmt.Errorf("verify command preset project: %w", err)
	}
	return nil
}

func marshalRoutingLists(first, second []string) (string, string, error) {
	if first == nil {
		first = []string{}
	}
	if second == nil {
		second = []string{}
	}
	firstJSON, err := json.Marshal(first)
	if err != nil {
		return "", "", err
	}
	secondJSON, err := json.Marshal(second)
	if err != nil {
		return "", "", err
	}
	return string(firstJSON), string(secondJSON), nil
}

func unmarshalRoutingLists(firstJSON, secondJSON string, first, second *[]string) error {
	if err := json.Unmarshal([]byte(firstJSON), first); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(secondJSON), second); err != nil {
		return err
	}
	if *first == nil {
		*first = []string{}
	}
	if *second == nil {
		*second = []string{}
	}
	return nil
}

func routingWriteError(operation string, err error) error {
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "unique constraint") || strings.Contains(message, "constraint failed") {
		return fmt.Errorf("%s: %w: %v", operation, ErrConflict, err)
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func cloneStoredProject(project routing.Project) routing.Project {
	project.Aliases = append([]string(nil), project.Aliases...)
	project.DefaultAgentIDs = append([]string(nil), project.DefaultAgentIDs...)
	project.DefaultSkillIDs = append([]string(nil), project.DefaultSkillIDs...)
	return project
}

func cloneStoredPreset(preset routing.CommandPreset) routing.CommandPreset {
	preset.Phrases = append([]string(nil), preset.Phrases...)
	preset.AgentIDs = append([]string(nil), preset.AgentIDs...)
	preset.SkillIDs = append([]string(nil), preset.SkillIDs...)
	return preset
}
