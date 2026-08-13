// Package routing resolves trusted, predefined command phrases into durable
// task-routing snapshots. It intentionally performs exact token matching only;
// callers can therefore explain every selected project, preset, agent, and
// skill without depending on probabilistic intent detection.
package routing

import "time"

const (
	DefaultAgentID  = "builtin.general"
	DefaultTaskType = "dialog"
)

// Project describes a workspace registered on the Core host. Aliases are
// trusted command prefixes, not arbitrary fuzzy-search terms.
type Project struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	RootPath        string    `json:"root_path"`
	Aliases         []string  `json:"aliases"`
	DefaultAgentIDs []string  `json:"default_agent_ids"`
	DefaultSkillIDs []string  `json:"default_skill_ids"`
	PromptPrefix    string    `json:"prompt_prefix,omitempty"`
	Enabled         bool      `json:"enabled"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	Version         int64     `json:"version"`
}

// CommandPreset binds one or more exact spoken/text prefixes to a prompt
// template and optional project, agents, and skills.
type CommandPreset struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Phrases        []string  `json:"phrases"`
	ProjectID      string    `json:"project_id"`
	AgentIDs       []string  `json:"agent_ids"`
	SkillIDs       []string  `json:"skill_ids"`
	PromptTemplate string    `json:"prompt_template"`
	Enabled        bool      `json:"enabled"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	Version        int64     `json:"version"`
}

// ResolveInput contains the trusted routing configuration and the unmodified
// user text. Structured IDs and ExplicitAgentIDs are trusted caller choices;
// Trusted controls only whether phrases embedded in Text may select routing.
type ResolveInput struct {
	Text             string
	Projects         []Project
	Presets          []CommandPreset
	PresetID         string
	ProjectID        string
	ExplicitAgentIDs []string
	Trusted          bool
}

// Resolution is a self-contained immutable-by-convention snapshot. Its slices
// are freshly allocated and never alias the resolver's configuration input, so
// persisting it with a task preserves the exact routing decision even after a
// project or preset is edited.
type Resolution struct {
	RawText          string   `json:"raw_text"`
	UserText         string   `json:"user_text"`
	RenderedPrompt   string   `json:"rendered_prompt"`
	Matched          bool     `json:"matched"`
	ProjectID        string   `json:"project_id,omitempty"`
	ProjectName      string   `json:"project_name,omitempty"`
	ProjectVersion   int64    `json:"project_version,omitempty"`
	PresetID         string   `json:"preset_id,omitempty"`
	PresetName       string   `json:"preset_name,omitempty"`
	PresetVersion    int64    `json:"preset_version,omitempty"`
	AgentIDs         []string `json:"agent_ids"`
	SkillIDs         []string `json:"skill_ids"`
	WorkingDirectory string   `json:"working_directory,omitempty"`
	TaskType         string   `json:"task_type"`
}
