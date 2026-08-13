package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	coreagents "github.com/veqri/veqri/core/agents"
	"github.com/veqri/veqri/core/conversation"
	"github.com/veqri/veqri/core/routing"
	"github.com/veqri/veqri/core/tasks"
	"github.com/veqri/veqri/tests/integration/testfixture"
)

func TestProjectCommandPresetRoutesTrustedAskAndFreezesResolution(t *testing.T) {
	fixture := testfixture.New(t, testfixture.Options{NoWorkers: true})
	projectRoot := filepath.Join(fixture.Workspace, "alpha")
	if err := os.Mkdir(projectRoot, 0o755); err != nil {
		t.Fatalf("create project root: %v", err)
	}
	canonicalRoot, err := filepath.EvalSymlinks(projectRoot)
	if err != nil {
		t.Fatalf("canonicalize fixture project root: %v", err)
	}

	createdProject := createRoutingProject(t, fixture, map[string]any{
		"name":              "Alpha",
		"root_path":         projectRoot,
		"aliases":           []string{"проект альфа"},
		"default_agent_ids": []string{"builtin.planner"},
		"default_skill_ids": []string{"repo-guide"},
		"prompt_prefix":     "Правила проекта: работай аккуратно.",
		"enabled":           true,
	})
	if createdProject.ID == "" || createdProject.Version != 1 || createdProject.RootPath != canonicalRoot {
		t.Fatalf("unexpected created project: %+v", createdProject)
	}

	createdPreset := createRoutingPreset(t, fixture, map[string]any{
		"name":            "Codex review",
		"phrases":         []string{"используй кодекс", "кодекс проверь"},
		"project_id":      createdProject.ID,
		"agent_ids":       []string{"builtin.coding"},
		"skill_ids":       []string{"review"},
		"prompt_template": "Проект {{project}}; навыки {{skills}}; задача: {{prompt}}; каталог {{workspace}}",
		"enabled":         true,
	})
	if createdPreset.ID == "" || createdPreset.Version != 1 {
		t.Fatalf("unexpected created preset: %+v", createdPreset)
	}
	var persistedPhraseCount int
	if err := fixture.Store.DB().QueryRowContext(context.Background(),
		"SELECT COUNT(*) FROM routing_phrases WHERE owner_kind = 'preset' AND owner_id = ?",
		createdPreset.ID).Scan(&persistedPhraseCount); err != nil {
		t.Fatalf("count persisted preset phrases: %v", err)
	}
	if persistedPhraseCount != len(createdPreset.Phrases) {
		t.Fatalf("persisted preset phrase count = %d, want %d", persistedPhraseCount, len(createdPreset.Phrases))
	}
	listedResponse := fixture.JSON(t, http.MethodGet, "/v1/command-presets", fixture.AdminToken, nil, nil)
	testfixture.RequireStatus(t, listedResponse, http.StatusOK)
	listed := testfixture.Decode[struct {
		Presets []routing.CommandPreset `json:"command_presets"`
	}](t, listedResponse).Presets
	if len(listed) != 1 || !listed[0].Enabled || !slices.Equal(listed[0].Phrases, createdPreset.Phrases) {
		t.Fatalf("listed presets lost routing phrases: %+v", listed)
	}
	if len(listed[0].Phrases) != 2 {
		t.Fatalf("listed preset phrase length = %d, want 2: %q", len(listed[0].Phrases), listed[0].Phrases)
	}
	listedProjectsResponse := fixture.JSON(t, http.MethodGet, "/v1/projects", fixture.AdminToken, nil, nil)
	testfixture.RequireStatus(t, listedProjectsResponse, http.StatusOK)
	listedProjects := testfixture.Decode[struct {
		Projects []routing.Project `json:"projects"`
	}](t, listedProjectsResponse).Projects
	if len(listedProjects) != 1 || !listedProjects[0].Enabled {
		t.Fatalf("listed projects lost enabled project: %+v", listedProjects)
	}

	command := "Используй кодекс, проверь API маршрутизации"
	expectedUserText := "проверь API маршрутизации"
	if routing.NormalizePhrase(command) == "" || routing.NormalizePhrase(createdPreset.Phrases[0]) != "используй кодекс" {
		t.Fatalf("unexpected normalized command/preset: command=%q preset=%q",
			routing.NormalizePhrase(command), routing.NormalizePhrase(createdPreset.Phrases[0]))
	}
	expectedPrompt := "Правила проекта: работай аккуратно.\n\n" +
		"Проект Alpha; навыки repo-guide, review; задача: " + expectedUserText + "; каталог " + canonicalRoot
	direct, err := routing.Resolve(routing.ResolveInput{
		Text: command, Projects: listedProjects, Presets: listed, Trusted: true,
	})
	if err != nil || !direct.Matched {
		t.Fatalf("direct resolver did not match persisted routing configuration: resolution=%+v error=%v",
			direct, err)
	}

	previewResponse := fixture.JSON(t, http.MethodPost, "/v1/routing/preview", fixture.AdminToken,
		map[string]any{"text": command}, nil)
	testfixture.RequireStatus(t, previewResponse, http.StatusOK)
	preview := testfixture.Decode[struct {
		Resolution routing.Resolution `json:"resolution"`
	}](t, previewResponse).Resolution
	assertResolvedCodexRoute(t, preview, command, expectedUserText, expectedPrompt, canonicalRoot,
		createdProject, createdPreset, "builtin.coding")

	askBody := map[string]any{
		"text":             command,
		"conversation_key": "integration:routing:alpha",
		"idempotency_key":  "routing-alpha-001",
	}
	firstResponse := fixture.JSON(t, http.MethodPost, "/v1/ask", fixture.AdminToken, askBody, nil)
	testfixture.RequireStatus(t, firstResponse, http.StatusAccepted)
	first := testfixture.Decode[routingAskResponse](t, firstResponse)
	if first.Duplicate {
		t.Fatal("first routed ask was unexpectedly reported as duplicate")
	}
	if first.Task.Goal != command || first.Task.AssignedAgentID != "builtin.coding" {
		t.Fatalf("routed task did not preserve goal/agent: %+v", first.Task)
	}
	input := decodeRoutingTaskInput(t, first.Task)
	if input.Text != expectedPrompt || input.UserText != expectedUserText {
		t.Fatalf("unexpected routed task input: %+v", input)
	}
	assertResolvedCodexRoute(t, input.Routing, command, expectedUserText, expectedPrompt, canonicalRoot,
		createdProject, createdPreset, "builtin.coding")

	turns, err := fixture.Store.ListTurns(context.Background(), first.Task.ConversationID, 10)
	if err != nil {
		t.Fatalf("list routed conversation turns: %v", err)
	}
	if len(turns) != 1 || turns[0].Role != conversation.RoleUser || turns[0].Text != command || !turns[0].Final {
		t.Fatalf("raw user command was not preserved as the conversation turn: %+v", turns)
	}

	updatedPreset := createdPreset
	updatedPreset.Name = "Codex review updated"
	updatedPreset.PromptTemplate = "ОБНОВЛЕНО: {{prompt}}"
	updateResponse := fixture.JSON(t, http.MethodPut, "/v1/command-presets/"+createdPreset.ID,
		fixture.AdminToken, updatedPreset, nil)
	testfixture.RequireStatus(t, updateResponse, http.StatusOK)
	updatedPreset = testfixture.Decode[struct {
		Preset routing.CommandPreset `json:"command_preset"`
	}](t, updateResponse).Preset
	if updatedPreset.Version != 2 {
		t.Fatalf("updated preset version = %d, want 2", updatedPreset.Version)
	}

	duplicateResponse := fixture.JSON(t, http.MethodPost, "/v1/ask", fixture.AdminToken, askBody, nil)
	testfixture.RequireStatus(t, duplicateResponse, http.StatusOK)
	duplicate := testfixture.Decode[routingAskResponse](t, duplicateResponse)
	if !duplicate.Duplicate || duplicate.Task.ID != first.Task.ID {
		t.Fatalf("idempotent ask did not return the original task: first=%s duplicate=%+v",
			first.Task.ID, duplicate)
	}
	duplicateInput := decodeRoutingTaskInput(t, duplicate.Task)
	if duplicateInput.Text != expectedPrompt || duplicateInput.Routing.PresetVersion != 1 ||
		duplicateInput.Routing.PresetName != createdPreset.Name {
		t.Fatalf("preset edit changed the frozen task route: %+v", duplicateInput)
	}

	explicitResponse := fixture.JSON(t, http.MethodPost, "/v1/ask", fixture.AdminToken, map[string]any{
		"text":             command,
		"conversation_key": "integration:routing:explicit-agent",
		"idempotency_key":  "routing-explicit-agent-001",
		"agent_ids":        []string{"builtin.research"},
	}, nil)
	testfixture.RequireStatus(t, explicitResponse, http.StatusAccepted)
	explicit := testfixture.Decode[routingAskResponse](t, explicitResponse)
	explicitInput := decodeRoutingTaskInput(t, explicit.Task)
	if explicit.Task.AssignedAgentID != "builtin.research" ||
		!slices.Equal(explicitInput.Routing.AgentIDs, []string{"builtin.research"}) ||
		explicitInput.Routing.PresetID != createdPreset.ID {
		t.Fatalf("explicit agent ids did not override the matched preset: task=%+v input=%+v",
			explicit.Task, explicitInput)
	}

	unmatchedText := "обычная задача без заранее заданной команды"
	unmatchedResponse := fixture.JSON(t, http.MethodPost, "/v1/ask", fixture.AdminToken, map[string]any{
		"text":             unmatchedText,
		"conversation_key": "integration:routing:unmatched",
		"idempotency_key":  "routing-unmatched-001",
	}, nil)
	testfixture.RequireStatus(t, unmatchedResponse, http.StatusAccepted)
	unmatched := testfixture.Decode[routingAskResponse](t, unmatchedResponse)
	unmatchedInput := decodeRoutingTaskInput(t, unmatched.Task)
	if unmatched.Task.AssignedAgentID != routing.DefaultAgentID || unmatchedInput.Text != unmatchedText ||
		unmatchedInput.UserText != unmatchedText || unmatchedInput.Routing.Matched ||
		unmatchedInput.Routing.ProjectID != "" || unmatchedInput.Routing.PresetID != "" {
		t.Fatalf("unmatched text did not use the default route: task=%+v input=%+v", unmatched.Task, unmatchedInput)
	}

	untrustedResponse := fixture.JSON(t, http.MethodPost, "/v1/connectors/simulate/slack", fixture.AdminToken,
		map[string]any{
			"text": command, "message_id": "routing-untrusted-001",
			"conversation_key": "integration:routing:untrusted",
		}, nil)
	testfixture.RequireStatus(t, untrustedResponse, http.StatusAccepted)
	untrusted := testfixture.Decode[struct {
		Task tasks.Task `json:"task"`
	}](t, untrustedResponse).Task
	untrustedInput := decodeRoutingTaskInput(t, untrusted)
	if untrusted.AssignedAgentID != routing.DefaultAgentID || untrustedInput.Routing.Matched ||
		untrustedInput.Routing.ProjectID != "" || untrustedInput.Routing.PresetID != "" ||
		untrustedInput.Text != command || untrustedInput.UserText != command {
		t.Fatalf("untrusted connector content activated a privileged phrase route: task=%+v input=%+v",
			untrusted, untrustedInput)
	}
}

func TestRoutingConfigurationAPIFailsClosedAtSecurityAndConsistencyBoundaries(t *testing.T) {
	t.Run("admin only", func(t *testing.T) {
		fixture := testfixture.New(t, testfixture.Options{NoWorkers: true})
		response := fixture.JSON(t, http.MethodGet, "/v1/projects", "", nil, nil)
		testfixture.RequireStatus(t, response, http.StatusUnauthorized)
	})

	t.Run("outside workspace and symlink escape", func(t *testing.T) {
		fixture := testfixture.New(t, testfixture.Options{NoWorkers: true})
		outside := t.TempDir()
		outsideResponse := fixture.JSON(t, http.MethodPost, "/v1/projects", fixture.AdminToken,
			projectRequest("Outside", outside, "outside project"), nil)
		testfixture.RequireStatus(t, outsideResponse, http.StatusBadRequest)
		requireRoutingErrorContains(t, outsideResponse, "inside an allowed workspace")

		symlink := filepath.Join(fixture.Workspace, "escape")
		if err := os.Symlink(outside, symlink); err != nil {
			t.Skipf("create symlink escape fixture: %v", err)
		}
		symlinkResponse := fixture.JSON(t, http.MethodPost, "/v1/projects", fixture.AdminToken,
			projectRequest("Symlink escape", symlink, "symlink project"), nil)
		testfixture.RequireStatus(t, symlinkResponse, http.StatusBadRequest)
		requireRoutingErrorContains(t, symlinkResponse, "inside an allowed workspace")
	})

	t.Run("normalized phrase conflict and optimistic version conflict", func(t *testing.T) {
		fixture := testfixture.New(t, testfixture.Options{NoWorkers: true})
		root := filepath.Join(fixture.Workspace, "conflicts")
		if err := os.Mkdir(root, 0o755); err != nil {
			t.Fatalf("create conflict project root: %v", err)
		}
		project := createRoutingProject(t, fixture, projectRequest("Conflicts", root, "проект конфликтов"))
		preset := createRoutingPreset(t, fixture, map[string]any{
			"name": "First", "phrases": []string{"Используй кодекс!"},
			"project_id": project.ID, "agent_ids": []string{"builtin.coding"},
			"skill_ids": []string{}, "prompt_template": "{{prompt}}", "enabled": true,
		})

		duplicatePhrase := fixture.JSON(t, http.MethodPost, "/v1/command-presets", fixture.AdminToken,
			map[string]any{
				"name": "Second", "phrases": []string{"используй, кодекс"},
				"project_id": project.ID, "agent_ids": []string{"builtin.coding"},
				"skill_ids": []string{}, "prompt_template": "{{prompt}}", "enabled": true,
			}, nil)
		testfixture.RequireStatus(t, duplicatePhrase, http.StatusConflict)
		requireRoutingErrorContains(t, duplicatePhrase, "conflict")

		firstUpdate := preset
		firstUpdate.Name = "First updated"
		firstUpdateResponse := fixture.JSON(t, http.MethodPut, "/v1/command-presets/"+preset.ID,
			fixture.AdminToken, firstUpdate, nil)
		testfixture.RequireStatus(t, firstUpdateResponse, http.StatusOK)

		staleUpdate := preset
		staleUpdate.Name = "Stale update"
		staleResponse := fixture.JSON(t, http.MethodPut, "/v1/command-presets/"+preset.ID,
			fixture.AdminToken, staleUpdate, nil)
		testfixture.RequireStatus(t, staleResponse, http.StatusConflict)
	})

	t.Run("missing disabled and unavailable agents", func(t *testing.T) {
		fixture := testfixture.New(t, testfixture.Options{NoWorkers: true})
		root := filepath.Join(fixture.Workspace, "agents")
		if err := os.Mkdir(root, 0o755); err != nil {
			t.Fatalf("create agent project root: %v", err)
		}
		project := createRoutingProject(t, fixture, projectRequest("Agents", root, "проект агентов"))

		missing := fixture.JSON(t, http.MethodPost, "/v1/command-presets", fixture.AdminToken,
			map[string]any{
				"name": "Missing agent", "phrases": []string{"неизвестный агент"},
				"project_id": project.ID, "agent_ids": []string{"app.grok.not-configured"},
				"skill_ids": []string{}, "prompt_template": "{{prompt}}", "enabled": true,
			}, nil)
		testfixture.RequireStatus(t, missing, http.StatusBadRequest)
		requireRoutingErrorContains(t, missing, "not registered")

		preset := createRoutingPreset(t, fixture, map[string]any{
			"name": "Disabled agent", "phrases": []string{"используй отключенный кодекс"},
			"project_id": project.ID, "agent_ids": []string{"builtin.coding"},
			"skill_ids": []string{}, "prompt_template": "{{prompt}}", "enabled": true,
		})
		fixture.Policy.SetAgentDisabled("builtin.coding", true)
		preview := fixture.JSON(t, http.MethodPost, "/v1/routing/preview", fixture.AdminToken,
			map[string]any{"text": "используй отключенный кодекс проверь код"}, nil)
		testfixture.RequireStatus(t, preview, http.StatusBadRequest)
		requireRoutingErrorContains(t, preview, "kill switch")
		ask := fixture.JSON(t, http.MethodPost, "/v1/ask", fixture.AdminToken, map[string]any{
			"text": "используй отключенный кодекс проверь код", "conversation_key": "routing:disabled-agent",
			"idempotency_key": "routing-disabled-agent-001",
		}, nil)
		testfixture.RequireStatus(t, ask, http.StatusBadRequest)
		requireRoutingErrorContains(t, ask, "kill switch")
		fixture.Policy.SetAgentDisabled("builtin.coding", false)

		disabledPreset := preset
		disabledPreset.Enabled = false
		disabledResponse := fixture.JSON(t, http.MethodPut, "/v1/command-presets/"+preset.ID,
			fixture.AdminToken, disabledPreset, nil)
		testfixture.RequireStatus(t, disabledResponse, http.StatusOK)
		explicitDisabled := fixture.JSON(t, http.MethodPost, "/v1/ask", fixture.AdminToken, map[string]any{
			"text": "проверь код", "conversation_key": "routing:disabled-preset",
			"idempotency_key": "routing-disabled-preset-001", "preset_id": preset.ID,
		}, nil)
		testfixture.RequireStatus(t, explicitDisabled, http.StatusBadRequest)
		requireRoutingErrorContains(t, explicitDisabled, "unavailable")
	})
}

func TestPairedDeviceNeedsOwnerDefinedRouteForWorkspaceWriteAgent(t *testing.T) {
	fixture := testfixture.New(t, testfixture.Options{
		NoWorkers: true, Runners: []coreagents.Runner{workspaceWriteTestRunner{}},
	})
	device := fixture.PairAndroid(t, "Scoped routing device")
	direct := fixture.JSON(t, http.MethodPost, "/v1/ask", device.Credential, map[string]any{
		"text": "change the project", "conversation_key": "routing:direct-device",
		"idempotency_key": "routing-direct-device-001", "agent_ids": []string{"app.codex"},
	}, nil)
	testfixture.RequireStatus(t, direct, http.StatusBadRequest)
	requireRoutingErrorContains(t, direct, "administrator-defined")

	preset := createRoutingPreset(t, fixture, map[string]any{
		"name": "Owner-approved Codex", "phrases": []string{"use owner codex"},
		"project_id": "", "agent_ids": []string{"app.codex"}, "skill_ids": []string{},
		"prompt_template": "{{prompt}}", "enabled": true,
	})
	routed := fixture.JSON(t, http.MethodPost, "/v1/ask", device.Credential, map[string]any{
		"text": "use owner codex inspect the project", "conversation_key": "routing:approved-device",
		"idempotency_key": "routing-approved-device-001",
	}, nil)
	testfixture.RequireStatus(t, routed, http.StatusAccepted)
	task := testfixture.Decode[routingAskResponse](t, routed).Task
	input := decodeRoutingTaskInput(t, task)
	if task.AssignedAgentID != "app.codex" || input.Routing.PresetID != preset.ID {
		t.Fatalf("owner-defined route did not authorize the scoped agent: task=%+v input=%+v", task, input)
	}
}

type workspaceWriteTestRunner struct{}

func (workspaceWriteTestRunner) Definition() coreagents.Definition {
	return coreagents.Definition{
		ID: "app.codex", DisplayName: "Scoped Codex test agent", Capabilities: []string{"coding"},
		AcceptedTaskTypes: []string{"dialog", "coding"}, ToolScopes: []string{"agent.codex.workspace_write"},
		TrustLevel: coreagents.TrustKnown, ExecutionMode: coreagents.ModeSubprocess, ConcurrencyLimit: 1,
	}
}

func (workspaceWriteTestRunner) Run(context.Context, tasks.Task,
	func(coreagents.Progress)) (coreagents.Result, error) {
	return coreagents.Result{}, nil
}

type routingAskResponse struct {
	Task      tasks.Task `json:"task"`
	Duplicate bool       `json:"duplicate"`
}

type routingTaskInput struct {
	Text     string             `json:"text"`
	UserText string             `json:"user_text"`
	Routing  routing.Resolution `json:"routing"`
}

func createRoutingProject(t testing.TB, fixture *testfixture.Fixture, body any) routing.Project {
	t.Helper()
	response := fixture.JSON(t, http.MethodPost, "/v1/projects", fixture.AdminToken, body, nil)
	testfixture.RequireStatus(t, response, http.StatusCreated)
	return testfixture.Decode[struct {
		Project routing.Project `json:"project"`
	}](t, response).Project
}

func createRoutingPreset(t testing.TB, fixture *testfixture.Fixture, body any) routing.CommandPreset {
	t.Helper()
	response := fixture.JSON(t, http.MethodPost, "/v1/command-presets", fixture.AdminToken, body, nil)
	testfixture.RequireStatus(t, response, http.StatusCreated)
	return testfixture.Decode[struct {
		Preset routing.CommandPreset `json:"command_preset"`
	}](t, response).Preset
}

func decodeRoutingTaskInput(t testing.TB, task tasks.Task) routingTaskInput {
	t.Helper()
	var input routingTaskInput
	if err := json.Unmarshal(task.Input, &input); err != nil {
		t.Fatalf("decode routing task input %s: %v", task.Input, err)
	}
	return input
}

func assertResolvedCodexRoute(t testing.TB, resolution routing.Resolution, rawText, userText,
	renderedPrompt, root string, project routing.Project, preset routing.CommandPreset, agentID string) {
	t.Helper()
	if !resolution.Matched || resolution.RawText != rawText || resolution.UserText != userText ||
		resolution.RenderedPrompt != renderedPrompt || resolution.ProjectID != project.ID ||
		resolution.ProjectName != project.Name || resolution.ProjectVersion != project.Version ||
		resolution.PresetID != preset.ID || resolution.PresetName != preset.Name ||
		resolution.PresetVersion != preset.Version || resolution.WorkingDirectory != root ||
		resolution.TaskType != routing.DefaultTaskType ||
		!slices.Equal(resolution.AgentIDs, []string{agentID}) ||
		!slices.Equal(resolution.SkillIDs, []string{"repo-guide", "review"}) {
		t.Fatalf("unexpected routing resolution: %+v", resolution)
	}
}

func projectRequest(name, root, alias string) map[string]any {
	return map[string]any{
		"name": name, "root_path": root, "aliases": []string{alias},
		"default_agent_ids": []string{}, "default_skill_ids": []string{},
		"prompt_prefix": "", "enabled": true,
	}
}

func requireRoutingErrorContains(t testing.TB, response testfixture.Response, fragment string) {
	t.Helper()
	var payload struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		t.Fatalf("decode routing error %s: %v", response.Body, err)
	}
	if !strings.Contains(strings.ToLower(payload.Error.Message), strings.ToLower(fragment)) {
		t.Fatalf("routing error %q does not contain %q", payload.Error.Message, fragment)
	}
}
