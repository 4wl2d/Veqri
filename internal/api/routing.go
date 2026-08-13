package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/veqri/veqri/core/events"
	"github.com/veqri/veqri/core/observability"
	"github.com/veqri/veqri/core/persistence"
	"github.com/veqri/veqri/core/routing"
	"github.com/veqri/veqri/internal/ids"
)

func (s *Server) handleProjects(writer http.ResponseWriter, request *http.Request) {
	switch request.Method {
	case http.MethodGet:
		projects, err := s.store.ListProjects(request.Context(), true)
		if err != nil {
			writeError(writer, http.StatusInternalServerError, "list_projects", "could not list projects")
			return
		}
		if projects == nil {
			projects = []routing.Project{}
		}
		writeJSON(writer, http.StatusOK, map[string]any{"projects": projects})
	case http.MethodPost:
		var project routing.Project
		if !decodeJSON(writer, request, &project) {
			return
		}
		if project.ID != "" || project.Version != 0 {
			writeError(writer, http.StatusBadRequest, "create_project", "id and version are assigned by Core")
			return
		}
		principal := principalFromContext(request.Context())
		created, err := s.saveProject(request.Context(), project, principal.ID, ids.New())
		if err != nil {
			writeRoutingError(writer, "create_project", err)
			return
		}
		writeJSON(writer, http.StatusCreated, map[string]any{"project": created})
	}
}

func (s *Server) handleProject(writer http.ResponseWriter, request *http.Request) {
	if request.Method == http.MethodGet {
		project, err := s.store.GetProject(request.Context(), strings.TrimSpace(request.PathValue("id")))
		if err != nil {
			writeRoutingError(writer, "get_project", err)
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"project": project})
		return
	}
	var project routing.Project
	if !decodeJSON(writer, request, &project) {
		return
	}
	id := strings.TrimSpace(request.PathValue("id"))
	if id == "" || (project.ID != "" && project.ID != id) {
		writeError(writer, http.StatusBadRequest, "update_project", "project id does not match the request path")
		return
	}
	if project.Version < 1 {
		writeError(writer, http.StatusBadRequest, "update_project", "a positive project version is required")
		return
	}
	project.ID = id
	principal := principalFromContext(request.Context())
	updated, err := s.saveProject(request.Context(), project, principal.ID, ids.New())
	if err != nil {
		writeRoutingError(writer, "update_project", err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"project": updated})
}

func (s *Server) handleCommandPresets(writer http.ResponseWriter, request *http.Request) {
	switch request.Method {
	case http.MethodGet:
		presets, err := s.store.ListCommandPresets(request.Context(), true)
		if err != nil {
			writeError(writer, http.StatusInternalServerError, "list_command_presets", "could not list command presets")
			return
		}
		if presets == nil {
			presets = []routing.CommandPreset{}
		}
		writeJSON(writer, http.StatusOK, map[string]any{"command_presets": presets})
	case http.MethodPost:
		var preset routing.CommandPreset
		if !decodeJSON(writer, request, &preset) {
			return
		}
		if preset.ID != "" || preset.Version != 0 {
			writeError(writer, http.StatusBadRequest, "create_command_preset", "id and version are assigned by Core")
			return
		}
		principal := principalFromContext(request.Context())
		created, err := s.saveCommandPreset(request.Context(), preset, principal.ID, ids.New())
		if err != nil {
			writeRoutingError(writer, "create_command_preset", err)
			return
		}
		writeJSON(writer, http.StatusCreated, map[string]any{"command_preset": created})
	}
}

func (s *Server) handleCommandPreset(writer http.ResponseWriter, request *http.Request) {
	if request.Method == http.MethodGet {
		preset, err := s.store.GetCommandPreset(request.Context(), strings.TrimSpace(request.PathValue("id")))
		if err != nil {
			writeRoutingError(writer, "get_command_preset", err)
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"command_preset": preset})
		return
	}
	var preset routing.CommandPreset
	if !decodeJSON(writer, request, &preset) {
		return
	}
	id := strings.TrimSpace(request.PathValue("id"))
	if id == "" || (preset.ID != "" && preset.ID != id) {
		writeError(writer, http.StatusBadRequest, "update_command_preset", "command preset id does not match the request path")
		return
	}
	if preset.Version < 1 {
		writeError(writer, http.StatusBadRequest, "update_command_preset", "a positive command preset version is required")
		return
	}
	preset.ID = id
	principal := principalFromContext(request.Context())
	updated, err := s.saveCommandPreset(request.Context(), preset, principal.ID, ids.New())
	if err != nil {
		writeRoutingError(writer, "update_command_preset", err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"command_preset": updated})
}

func (s *Server) handleRoutingPreview(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		Text      string   `json:"text"`
		ProjectID string   `json:"project_id,omitempty"`
		PresetID  string   `json:"preset_id,omitempty"`
		AgentIDs  []string `json:"agent_ids,omitempty"`
	}
	if !decodeJSON(writer, request, &body) {
		return
	}
	resolution, err := s.resolveAskRouting(request.Context(), AskRequest{
		Text: body.Text, ProjectID: body.ProjectID, PresetID: body.PresetID,
		AgentIDs: body.AgentIDs,
	}, events.TrustLocal)
	if err == nil {
		err = s.validateResolvedAgents(resolution.AgentIDs)
	}
	if err != nil {
		writeError(writer, http.StatusBadRequest, "routing_preview", err.Error())
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"resolution": resolution})
}

// saveProject is shared by the HTTP and desktop transports. Project paths are
// resolved to their canonical on-disk directory before persistence, and must
// remain inside a Core workspace.
func (s *Server) saveProject(ctx context.Context, project routing.Project,
	actorID, correlationID string) (routing.Project, error) {
	creating := project.ID == "" && project.Version == 0
	updating := project.ID != "" && project.Version > 0
	if !creating && !updating {
		return routing.Project{}, errors.New("project create requires no id/version; update requires both id and a positive version")
	}
	if creating {
		project.ID = "project." + ids.New()
	}
	canonical, err := s.canonicalProjectRoot(project.RootPath)
	if err != nil {
		return routing.Project{}, err
	}
	project.RootPath = canonical
	project.Aliases = nonNilStrings(project.Aliases)
	project.DefaultAgentIDs = nonNilStrings(project.DefaultAgentIDs)
	project.DefaultSkillIDs = nonNilStrings(project.DefaultSkillIDs)
	if len(project.DefaultAgentIDs) > 8 {
		return routing.Project{}, errors.New("a project may select at most eight agents")
	}
	if project.Enabled {
		effectiveAgents := project.DefaultAgentIDs
		if len(effectiveAgents) == 0 {
			effectiveAgents = []string{routing.DefaultAgentID}
		}
		if err := s.validateRegisteredAgents(effectiveAgents); err != nil {
			return routing.Project{}, err
		}
	}
	if err := routing.ValidateProject(project); err != nil {
		return routing.Project{}, err
	}
	action := "project.created"
	if project.Version > 0 {
		action = "project.updated"
	}
	audit := routingAudit(actorID, action, "project", project.ID, correlationID, map[string]any{
		"name": project.Name, "enabled": project.Enabled,
		"agent_ids": project.DefaultAgentIDs, "skill_ids": project.DefaultSkillIDs,
		"alias_count": len(project.Aliases),
	})
	if project.Version > 0 {
		return s.store.UpdateProjectWithAudit(ctx, project, project.Version, audit)
	}
	return s.store.CreateProjectWithAudit(ctx, project, audit)
}

func (s *Server) saveCommandPreset(ctx context.Context, preset routing.CommandPreset,
	actorID, correlationID string) (routing.CommandPreset, error) {
	creating := preset.ID == "" && preset.Version == 0
	updating := preset.ID != "" && preset.Version > 0
	if !creating && !updating {
		return routing.CommandPreset{}, errors.New("command preset create requires no id/version; update requires both id and a positive version")
	}
	if creating {
		preset.ID = "preset." + ids.New()
	}
	preset.Phrases = nonNilStrings(preset.Phrases)
	preset.AgentIDs = nonNilStrings(preset.AgentIDs)
	preset.SkillIDs = nonNilStrings(preset.SkillIDs)
	if len(preset.AgentIDs) > 8 {
		return routing.CommandPreset{}, errors.New("a command preset may select at most eight agents")
	}
	if preset.Enabled {
		effectiveAgents := preset.AgentIDs
		if preset.ProjectID != "" {
			project, err := s.store.GetProject(ctx, preset.ProjectID)
			if err != nil {
				return routing.CommandPreset{}, fmt.Errorf("load command preset project: %w", err)
			}
			if !project.Enabled {
				return routing.CommandPreset{}, errors.New("an enabled command preset cannot reference a disabled project")
			}
			if len(effectiveAgents) == 0 {
				effectiveAgents = project.DefaultAgentIDs
			}
		}
		if len(effectiveAgents) == 0 {
			effectiveAgents = []string{routing.DefaultAgentID}
		}
		if err := s.validateRegisteredAgents(effectiveAgents); err != nil {
			return routing.CommandPreset{}, err
		}
	}
	if err := routing.ValidateCommandPreset(preset); err != nil {
		return routing.CommandPreset{}, err
	}
	action := "command_preset.created"
	if preset.Version > 0 {
		action = "command_preset.updated"
	}
	audit := routingAudit(actorID, action, "command_preset", preset.ID, correlationID, map[string]any{
		"name": preset.Name, "enabled": preset.Enabled, "project_id": preset.ProjectID,
		"agent_ids": preset.AgentIDs, "skill_ids": preset.SkillIDs,
		"phrase_count": len(preset.Phrases),
	})
	if preset.Version > 0 {
		return s.store.UpdateCommandPresetWithAudit(ctx, preset, preset.Version, audit)
	}
	return s.store.CreateCommandPresetWithAudit(ctx, preset, audit)
}

func (s *Server) resolveAskRouting(ctx context.Context, request AskRequest,
	trust events.TrustLevel) (routing.Resolution, error) {
	trusted := trust == events.TrustLocal || trust == events.TrustTrusted
	if !trusted && (request.ProjectID != "" || request.PresetID != "" || len(request.AgentIDs) > 0) {
		return routing.Resolution{}, errors.New("untrusted ingress cannot select projects, presets, or agents")
	}
	projects, err := s.store.ListProjects(ctx, true)
	if err != nil {
		return routing.Resolution{}, fmt.Errorf("load projects: %w", err)
	}
	presets, err := s.store.ListCommandPresets(ctx, true)
	if err != nil {
		return routing.Resolution{}, fmt.Errorf("load command presets: %w", err)
	}
	return routing.Resolve(routing.ResolveInput{
		Text: request.Text, Projects: projects, Presets: presets,
		PresetID: request.PresetID, ProjectID: request.ProjectID,
		ExplicitAgentIDs: request.AgentIDs, Trusted: trusted,
	})
}

func (s *Server) resolutionForAsk(ctx context.Context, input askContext,
	trimmedText string) (routing.Resolution, error) {
	if input.FrozenRouting == nil {
		if input.Trust != events.TrustLocal && len(input.Request.AgentIDs) > 0 {
			for _, agentID := range input.Request.AgentIDs {
				if s.agentRequiresOwnerRoute(agentID) {
					return routing.Resolution{}, fmt.Errorf(
						"agent %q requires an administrator-defined project or command preset", agentID)
				}
			}
		}
		return s.resolveAskRouting(ctx, input.Request, input.Trust)
	}
	resolution := *input.FrozenRouting
	resolution.AgentIDs = append([]string(nil), input.FrozenRouting.AgentIDs...)
	resolution.SkillIDs = append([]string(nil), input.FrozenRouting.SkillIDs...)
	if strings.TrimSpace(resolution.RawText) != trimmedText ||
		strings.TrimSpace(resolution.UserText) == "" ||
		strings.TrimSpace(resolution.RenderedPrompt) == "" {
		return routing.Resolution{}, errors.New("pending event has an invalid routing snapshot")
	}
	if resolution.TaskType == "" {
		resolution.TaskType = routing.DefaultTaskType
	}
	return resolution, nil
}

func (s *Server) agentRequiresOwnerRoute(agentID string) bool {
	for _, definition := range s.registry.Definitions() {
		if definition.ID != agentID {
			continue
		}
		for _, scope := range definition.ToolScopes {
			if scope == "agent.codex.workspace_write" {
				return true
			}
		}
		return false
	}
	return false
}

func (s *Server) validateResolvedAgents(agentIDs []string) error {
	if len(agentIDs) == 0 {
		return errors.New("routing did not select an agent")
	}
	if len(agentIDs) > 8 {
		return errors.New("at most eight agents may be delegated in one request")
	}
	if err := s.validateRegisteredAgents(agentIDs); err != nil {
		return err
	}
	for _, agentID := range agentIDs {
		if s.policy.AgentDisabled(agentID) {
			return errors.New("requested agent kill switch is active: " + agentID)
		}
	}
	return nil
}

func (s *Server) validateRegisteredAgents(agentIDs []string) error {
	available := make(map[string]bool)
	for _, definition := range s.registry.Definitions() {
		available[definition.ID] = true
	}
	for _, agentID := range agentIDs {
		if !available[agentID] {
			return errors.New("requested agent is not registered: " + agentID)
		}
	}
	return nil
}

func (s *Server) canonicalProjectRoot(value string) (string, error) {
	if s.shell == nil {
		return "", errors.New("project workspaces are unavailable")
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", errors.New("project root path is required")
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("resolve project root: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", fmt.Errorf("resolve project root symlinks: %w", err)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", fmt.Errorf("inspect project root: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("project root must be a directory")
	}
	canonical = filepath.Clean(canonical)
	for _, workspace := range s.shell.Workspaces() {
		if pathWithin(workspace, canonical) {
			return canonical, nil
		}
	}
	return "", errors.New("project root must be inside an allowed workspace")
}

func pathWithin(root, candidate string) bool {
	relative, err := filepath.Rel(root, candidate)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

func routingAudit(actorID, action, resourceKind, resourceID, correlationID string,
	details map[string]any) observability.AuditEntry {
	if actorID == "" {
		actorID = "local-admin"
	}
	if correlationID == "" {
		correlationID = ids.New()
	}
	return observability.AuditEntry{
		ID: ids.New(), OccurredAt: time.Now().UTC(), ActorKind: "admin", ActorID: actorID,
		Action: action, ResourceKind: resourceKind, ResourceID: resourceID, Decision: "ALLOW",
		Details: mustJSON(details), CorrelationID: correlationID,
	}
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func writeRoutingError(writer http.ResponseWriter, code string, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, persistence.ErrNotFound) || errors.Is(err, persistence.ErrConflict) || errors.Is(err, persistence.ErrExpired) {
		status = persistenceStatus(err)
	}
	writeError(writer, status, code, err.Error())
}
