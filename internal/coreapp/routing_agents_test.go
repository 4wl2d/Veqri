package coreapp

import (
	"testing"

	"github.com/veqri/veqri/internal/config"
)

func TestConfiguredAgentIDIncludesLegacyAndProfileAdapters(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.Config
		want bool
	}{
		{name: "none"},
		{name: "legacy remote", want: true, cfg: config.Config{
			RemoteAgentEndpoint: "https://agent.example/run", RemoteAgentID: "app.codex",
		}},
		{name: "legacy stdio", want: true, cfg: config.Config{
			StdioAgentCommand: "/usr/bin/adapter", StdioAgentID: "app.codex",
		}},
		{name: "remote profile", want: true, cfg: config.Config{
			RemoteAgents: []config.RemoteAgentProfile{{ID: "app.codex"}},
		}},
		{name: "stdio profile", want: true, cfg: config.Config{
			StdioAgents: []config.StdioAgentProfile{{ID: "app.codex"}},
		}},
		{name: "different profile", cfg: config.Config{
			RemoteAgents: []config.RemoteAgentProfile{{ID: "app.grok"}},
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := configuredAgentID(test.cfg, "app.codex"); got != test.want {
				t.Fatalf("configuredAgentID() = %v, want %v", got, test.want)
			}
		})
	}
}
