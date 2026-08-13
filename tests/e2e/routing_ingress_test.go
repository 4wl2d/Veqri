package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/coder/websocket"

	"github.com/veqri/veqri/core/conversation"
	"github.com/veqri/veqri/core/routing"
	"github.com/veqri/veqri/core/tasks"
	"github.com/veqri/veqri/tests/integration/testfixture"
)

func TestTrustedVoiceAndAndroidTextIngressUseConfiguredRoute(t *testing.T) {
	fixture := testfixture.New(t, testfixture.Options{NoWorkers: true})
	projectRoot := filepath.Join(fixture.Workspace, "voice-android-route")
	if err := os.Mkdir(projectRoot, 0o755); err != nil {
		t.Fatalf("create routed project root: %v", err)
	}
	projectResponse := fixture.JSON(t, http.MethodPost, "/v1/projects", fixture.AdminToken,
		map[string]any{
			"name": "Ingress project", "root_path": projectRoot,
			"aliases": []string{}, "default_agent_ids": []string{},
			"default_skill_ids": []string{"project-skill"}, "prompt_prefix": "Project context",
			"enabled": true,
		}, nil)
	testfixture.RequireStatus(t, projectResponse, http.StatusCreated)
	project := testfixture.Decode[struct {
		Project routing.Project `json:"project"`
	}](t, projectResponse).Project
	presetResponse := fixture.JSON(t, http.MethodPost, "/v1/command-presets", fixture.AdminToken,
		map[string]any{
			"name": "Android coding", "phrases": []string{"используй кодекс"},
			"project_id": project.ID, "agent_ids": []string{"builtin.coding"},
			"skill_ids": []string{"android-cli"}, "prompt_template": "Skills={{skills}} Task={{prompt}}",
			"enabled": true,
		}, nil)
	testfixture.RequireStatus(t, presetResponse, http.StatusCreated)
	preset := testfixture.Decode[struct {
		Preset routing.CommandPreset `json:"command_preset"`
	}](t, presetResponse).Preset

	device := fixture.PairAndroid(t, "Routed Android")
	ctx, cancel := context.WithTimeout(context.Background(), testfixture.DefaultTimeout)
	defer cancel()
	connection, response, err := websocket.Dial(ctx, fixture.WebSocketURL("/v1/device/events"), &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":            []string{"Bearer " + device.Credential},
			"X-Veqri-Device-Id":        []string{device.ID},
			"X-Veqri-Protocol-Version": []string{"1"},
		},
		Subprotocols: []string{"veqri.v1"},
	})
	if err != nil {
		if response != nil {
			t.Fatalf("dial routed Android stream: %v (HTTP %s)", err, response.Status)
		}
		t.Fatalf("dial routed Android stream: %v", err)
	}
	defer connection.CloseNow()
	readInitialDeviceSnapshot(t, ctx, connection)

	androidCommand := "используй кодекс проверь Android transport"
	writeDeviceCommand(t, ctx, connection, map[string]any{
		"command_id": "android-routing-command-001", "protocol_version": 1,
		"type": "conversation.send_text", "text": androidCommand,
	})
	var androidTaskID string
	for androidTaskID == "" {
		event := readDeviceEvent(t, ctx, connection)
		if event.Type != "task.changed" {
			continue
		}
		var changed struct {
			TaskID        string `json:"task_id"`
			AssignedAgent string `json:"assigned_agent"`
		}
		event.decodePayload(t, &changed)
		if changed.AssignedAgent == "builtin.coding" {
			androidTaskID = changed.TaskID
		}
	}
	androidTask, err := fixture.Store.GetTask(context.Background(), androidTaskID)
	if err != nil {
		t.Fatalf("load Android routed task: %v", err)
	}
	assertIngressRoutingSnapshot(t, androidTask, androidCommand, "проверь Android transport", project, preset)

	startedResponse := fixture.JSON(t, http.MethodPost, "/v1/voice/calls", fixture.AdminToken,
		map[string]any{"device_id": device.ID}, nil)
	testfixture.RequireStatus(t, startedResponse, http.StatusAccepted)
	started := testfixture.Decode[struct {
		VoiceSession conversation.VoiceSession `json:"voice_session"`
	}](t, startedResponse).VoiceSession
	if started.ID == "" {
		t.Fatalf("voice call did not create a session: %s", startedResponse.Body)
	}
	writeDeviceCommand(t, ctx, connection, map[string]any{
		"command_id": "voice-routing-answer-001", "protocol_version": 1,
		"type": "voice.answer", "session_id": started.ID,
	})
	readVoicePhase(t, ctx, connection, started.ID, conversation.StateListening)

	voiceCommand := "используй кодекс проверь голосовой маршрут"
	finalResponse := fixture.JSON(t, http.MethodPost, "/v1/voice/sessions/"+started.ID+"/transcript",
		device.Credential, map[string]any{
			"text": voiceCommand, "final": true, "sequence": 1,
			"idempotency_key": "voice-routing-final-001",
		}, nil)
	testfixture.RequireStatus(t, finalResponse, http.StatusAccepted)
	delegated := testfixture.Decode[struct {
		VoiceSession conversation.VoiceSession `json:"voice_session"`
		Task         tasks.Task                `json:"task"`
		Duplicate    bool                      `json:"duplicate"`
	}](t, finalResponse)
	if delegated.Duplicate || delegated.VoiceSession.State != conversation.StateWaitingForResult ||
		delegated.Task.ConversationID != started.ConversationID {
		t.Fatalf("final voice transcript was not delegated in the same call: %+v", delegated)
	}
	assertIngressRoutingSnapshot(t, delegated.Task, voiceCommand, "проверь голосовой маршрут", project, preset)
}

func assertIngressRoutingSnapshot(t testing.TB, task tasks.Task, raw, userText string,
	project routing.Project, preset routing.CommandPreset) {
	t.Helper()
	var input struct {
		Text     string             `json:"text"`
		UserText string             `json:"user_text"`
		Routing  routing.Resolution `json:"routing"`
	}
	if err := json.Unmarshal(task.Input, &input); err != nil {
		t.Fatalf("decode routed ingress task input: %v", err)
	}
	wantPrompt := "Project context\n\nSkills=project-skill, android-cli Task=" + userText
	if task.Goal != raw || task.AssignedAgentID != "builtin.coding" ||
		input.Text != wantPrompt || input.UserText != userText || !input.Routing.Matched ||
		input.Routing.RawText != raw || input.Routing.ProjectID != project.ID ||
		input.Routing.ProjectVersion != project.Version || input.Routing.PresetID != preset.ID ||
		input.Routing.PresetVersion != preset.Version || input.Routing.WorkingDirectory != project.RootPath {
		t.Fatalf("unexpected routed ingress task: task=%+v input=%+v", task, input)
	}
}
