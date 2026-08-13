CREATE TABLE IF NOT EXISTS projects (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL COLLATE NOCASE UNIQUE,
    root_path TEXT NOT NULL,
    default_agent_ids_json TEXT NOT NULL DEFAULT '[]'
        CHECK(json_valid(default_agent_ids_json) AND json_type(default_agent_ids_json) = 'array'),
    default_skill_ids_json TEXT NOT NULL DEFAULT '[]'
        CHECK(json_valid(default_skill_ids_json) AND json_type(default_skill_ids_json) = 'array'),
    prompt_prefix TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1 CHECK(enabled IN (0, 1)),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    version INTEGER NOT NULL DEFAULT 1 CHECK(version >= 1)
);

CREATE INDEX IF NOT EXISTS idx_projects_enabled_name
ON projects(enabled, name COLLATE NOCASE, id);

CREATE TABLE IF NOT EXISTS command_presets (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL COLLATE NOCASE UNIQUE,
    project_id TEXT REFERENCES projects(id),
    agent_ids_json TEXT NOT NULL DEFAULT '[]'
        CHECK(json_valid(agent_ids_json) AND json_type(agent_ids_json) = 'array'),
    skill_ids_json TEXT NOT NULL DEFAULT '[]'
        CHECK(json_valid(skill_ids_json) AND json_type(skill_ids_json) = 'array'),
    prompt_template TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1 CHECK(enabled IN (0, 1)),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    version INTEGER NOT NULL DEFAULT 1 CHECK(version >= 1)
);

CREATE INDEX IF NOT EXISTS idx_command_presets_enabled_name
ON command_presets(enabled, name COLLATE NOCASE, id);
CREATE INDEX IF NOT EXISTS idx_command_presets_project
ON command_presets(project_id, enabled, name COLLATE NOCASE);

-- Project aliases and preset phrases share one claim table. The normalized
-- phrase is globally unique so a trusted command can never have two durable
-- owners, including when one owner is temporarily disabled.
CREATE TABLE IF NOT EXISTS routing_phrases (
    owner_kind TEXT NOT NULL CHECK(owner_kind IN ('project', 'preset')),
    owner_id TEXT NOT NULL,
    phrase TEXT NOT NULL,
    normalized_phrase TEXT NOT NULL UNIQUE,
    position INTEGER NOT NULL CHECK(position >= 0),
    PRIMARY KEY(owner_kind, owner_id, normalized_phrase),
    UNIQUE(owner_kind, owner_id, position)
);

CREATE INDEX IF NOT EXISTS idx_routing_phrases_owner
ON routing_phrases(owner_kind, owner_id, position);

CREATE TRIGGER IF NOT EXISTS trg_routing_phrase_project_owner_insert
BEFORE INSERT ON routing_phrases
WHEN NEW.owner_kind = 'project'
  AND NOT EXISTS (SELECT 1 FROM projects WHERE id = NEW.owner_id)
BEGIN
    SELECT RAISE(ABORT, 'routing phrase project owner does not exist');
END;

CREATE TRIGGER IF NOT EXISTS trg_routing_phrase_preset_owner_insert
BEFORE INSERT ON routing_phrases
WHEN NEW.owner_kind = 'preset'
  AND NOT EXISTS (SELECT 1 FROM command_presets WHERE id = NEW.owner_id)
BEGIN
    SELECT RAISE(ABORT, 'routing phrase preset owner does not exist');
END;

CREATE TRIGGER IF NOT EXISTS trg_routing_phrase_project_owner_update
BEFORE UPDATE OF owner_kind, owner_id ON routing_phrases
WHEN NEW.owner_kind = 'project'
  AND NOT EXISTS (SELECT 1 FROM projects WHERE id = NEW.owner_id)
BEGIN
    SELECT RAISE(ABORT, 'routing phrase project owner does not exist');
END;

CREATE TRIGGER IF NOT EXISTS trg_routing_phrase_preset_owner_update
BEFORE UPDATE OF owner_kind, owner_id ON routing_phrases
WHEN NEW.owner_kind = 'preset'
  AND NOT EXISTS (SELECT 1 FROM command_presets WHERE id = NEW.owner_id)
BEGIN
    SELECT RAISE(ABORT, 'routing phrase preset owner does not exist');
END;
