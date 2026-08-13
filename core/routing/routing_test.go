package routing

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizePhraseUsesUnicodeTokens(t *testing.T) {
	got := NormalizePhrase("  ИСПОЛЬЗУЙ,  Codex—Skill 42! ")
	if got != "используй codex skill 42" {
		t.Fatalf("NormalizePhrase() = %q", got)
	}
	if NormalizePhrase("CAFE\u0301") != NormalizePhrase("café") {
		t.Fatal("NormalizePhrase() did not canonicalize equivalent Unicode text")
	}
}

func TestResolveLongestTrustedPrefixRendersImmutableSnapshot(t *testing.T) {
	projects := []Project{{
		ID: "project-veqri", Name: "Veqri", RootPath: "/work/veqri",
		Aliases: []string{"проект Veqri"}, DefaultAgentIDs: []string{"project.agent"},
		DefaultSkillIDs: []string{"repo-context", "shared"},
		PromptPrefix:    "Follow repository instructions.", Enabled: true, Version: 7,
	}}
	presets := []CommandPreset{{
		ID: "preset-codex", Name: "Codex with skill",
		Phrases:   []string{"используй кодекс", "используй кодекс такой-то скилл"},
		ProjectID: "project-veqri", AgentIDs: []string{"codex.local"},
		SkillIDs:       []string{"shared", "android-cli"},
		PromptTemplate: "Project={{project}}\nWorkspace={{workspace}}\nSkills={{skills}}\nTask={{prompt}}",
		Enabled:        true, Version: 11,
	}}

	resolution, err := Resolve(ResolveInput{
		Text:     "  ИСПОЛЬЗУЙ КОДЕКС ТАКОЙ-ТО СКИЛЛ: исправь сборку  ",
		Projects: projects, Presets: presets, Trusted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !resolution.Matched || resolution.ProjectID != "project-veqri" ||
		resolution.ProjectVersion != 7 || resolution.PresetID != "preset-codex" ||
		resolution.PresetVersion != 11 || resolution.WorkingDirectory != "/work/veqri" {
		t.Fatalf("unexpected routing snapshot: %+v", resolution)
	}
	if resolution.UserText != "исправь сборку" {
		t.Fatalf("UserText = %q", resolution.UserText)
	}
	if !reflect.DeepEqual(resolution.AgentIDs, []string{"codex.local"}) {
		t.Fatalf("AgentIDs = %v", resolution.AgentIDs)
	}
	if !reflect.DeepEqual(resolution.SkillIDs, []string{"repo-context", "shared", "android-cli"}) {
		t.Fatalf("SkillIDs = %v", resolution.SkillIDs)
	}
	wantPrompt := "Follow repository instructions.\n\n" +
		"Project=Veqri\nWorkspace=/work/veqri\nSkills=repo-context, shared, android-cli\nTask=исправь сборку"
	if resolution.RenderedPrompt != wantPrompt {
		t.Fatalf("RenderedPrompt = %q, want %q", resolution.RenderedPrompt, wantPrompt)
	}
	if resolution.TaskType != "dialog" {
		t.Fatalf("TaskType = %q", resolution.TaskType)
	}

	projects[0].DefaultSkillIDs[0] = "mutated"
	presets[0].AgentIDs[0] = "mutated"
	if resolution.AgentIDs[0] != "codex.local" || resolution.SkillIDs[0] != "repo-context" {
		t.Fatalf("resolution aliases mutable configuration: %+v", resolution)
	}
}

func TestResolveExplicitAgentsTakePrecedence(t *testing.T) {
	project := Project{
		ID: "project", Name: "Project", RootPath: "/work/project",
		DefaultAgentIDs: []string{"project.agent"}, Enabled: true,
	}
	preset := CommandPreset{
		ID: "preset", Name: "Preset", Phrases: []string{"run preset"},
		ProjectID: "project", AgentIDs: []string{"preset.agent"},
		PromptTemplate: "{{prompt}}", Enabled: true,
	}
	resolution, err := Resolve(ResolveInput{
		Text: "perform the task", Projects: []Project{project}, Presets: []CommandPreset{preset},
		PresetID: "preset", ExplicitAgentIDs: []string{"explicit.agent", "explicit.agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !resolution.Matched || resolution.UserText != "perform the task" ||
		!reflect.DeepEqual(resolution.AgentIDs, []string{"explicit.agent"}) {
		t.Fatalf("resolution = %+v", resolution)
	}
}

func TestResolvePresetPhraseWithinExplicitProject(t *testing.T) {
	project := Project{ID: "project", Name: "Project", RootPath: "/work/project", Enabled: true}
	preset := CommandPreset{
		ID: "preset", Name: "Grok", Phrases: []string{"use grok"}, ProjectID: project.ID,
		AgentIDs: []string{"grok"}, PromptTemplate: "{{prompt}}", Enabled: true,
	}
	resolution, err := Resolve(ResolveInput{
		Text: "use grok inspect this", Projects: []Project{project}, Presets: []CommandPreset{preset},
		ProjectID: project.ID, Trusted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolution.PresetID != preset.ID || resolution.ProjectID != project.ID ||
		resolution.UserText != "inspect this" || !reflect.DeepEqual(resolution.AgentIDs, []string{"grok"}) {
		t.Fatalf("resolution = %+v", resolution)
	}
}

func TestResolveDoesNotRecursivelyExpandPlaceholdersFromUserText(t *testing.T) {
	preset := CommandPreset{
		ID: "preset", Name: "Preset", Phrases: []string{"run"},
		PromptTemplate: "project={{project}} prompt={{prompt}}", Enabled: true,
	}
	resolution, err := Resolve(ResolveInput{
		Text: "run preserve {{project}} literally", Presets: []CommandPreset{preset}, Trusted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolution.RenderedPrompt != "project= prompt=preserve {{project}} literally" {
		t.Fatalf("RenderedPrompt = %q", resolution.RenderedPrompt)
	}
}

func TestResolveBoundsExpandedPrompt(t *testing.T) {
	preset := CommandPreset{
		ID: "preset", Name: "Preset", Phrases: []string{"run"},
		PromptTemplate: strings.Repeat("{{prompt}}", 11), Enabled: true,
	}
	_, err := Resolve(ResolveInput{
		Text: "run " + strings.Repeat("x", 100_000), Presets: []CommandPreset{preset}, Trusted: true,
	})
	if err == nil || !strings.Contains(err.Error(), "maximum size") {
		t.Fatalf("Resolve() expansion error = %v", err)
	}
}

func TestResolveDoesNotInterpretUntrustedOrFuzzyText(t *testing.T) {
	preset := CommandPreset{
		ID: "preset", Name: "Preset", Phrases: []string{"кодекс"},
		AgentIDs: []string{"codex"}, PromptTemplate: "{{prompt}}", Enabled: true,
	}
	for _, test := range []struct {
		name    string
		text    string
		trusted bool
	}{
		{name: "untrusted exact phrase", text: "кодекс исправь", trusted: false},
		{name: "trusted inflection is not fuzzy", text: "кодексу исправить", trusted: true},
		{name: "trusted phrase not anchored", text: "пожалуйста кодекс исправь", trusted: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolution, err := Resolve(ResolveInput{
				Text: test.text, Presets: []CommandPreset{preset}, Trusted: test.trusted,
			})
			if err != nil {
				t.Fatal(err)
			}
			if resolution.Matched || resolution.RenderedPrompt != test.text ||
				!reflect.DeepEqual(resolution.AgentIDs, []string{DefaultAgentID}) {
				t.Fatalf("resolution = %+v", resolution)
			}
		})
	}
}

func TestResolveRejectsPhraseWithoutPromptAndConflictingStructuredProject(t *testing.T) {
	projectA := Project{ID: "a", Name: "A", RootPath: "/a", Enabled: true}
	projectB := Project{ID: "b", Name: "B", RootPath: "/b", Enabled: true}
	preset := CommandPreset{ID: "preset", Name: "Preset", Phrases: []string{"use codex"},
		ProjectID: "a", PromptTemplate: "{{prompt}}", Enabled: true}

	if _, err := Resolve(ResolveInput{Text: "use codex", Projects: []Project{projectA},
		Presets: []CommandPreset{preset}, Trusted: true}); err == nil ||
		!strings.Contains(err.Error(), "followed by a prompt") {
		t.Fatalf("phrase-only Resolve() error = %v", err)
	}
	if _, err := Resolve(ResolveInput{Text: "task", Projects: []Project{projectA, projectB},
		Presets: []CommandPreset{preset}, PresetID: "preset", ProjectID: "b"}); err == nil ||
		!strings.Contains(err.Error(), "belongs to project") {
		t.Fatalf("conflicting structured routing error = %v", err)
	}
}

func TestValidationRequiresAbsoluteWorkspaceAndPromptPlaceholder(t *testing.T) {
	project := Project{ID: "project", Name: "Project", RootPath: "relative/path"}
	if err := ValidateProject(project); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("ValidateProject() error = %v", err)
	}
	preset := CommandPreset{ID: "preset", Name: "Preset", Phrases: []string{"run"},
		PromptTemplate: "project={{project}}"}
	if err := ValidateCommandPreset(preset); err == nil || !strings.Contains(err.Error(), "{{prompt}}") {
		t.Fatalf("ValidateCommandPreset() error = %v", err)
	}
	preset.PromptTemplate = "{{prompt}} {{unknown}}"
	if err := ValidateCommandPreset(preset); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("unknown placeholder error = %v", err)
	}
}

func TestValidationUsesCodexCompatibleSkillIdentifiersAndBounds(t *testing.T) {
	project := Project{ID: "project", Name: "Project", RootPath: "/project", Enabled: true}
	for _, invalid := range []string{"skill with spaces", "$skill", strings.Repeat("x", maxSkillIDLength+1)} {
		project.DefaultSkillIDs = []string{invalid}
		if err := ValidateProject(project); err == nil || !strings.Contains(err.Error(), "invalid skill id") {
			t.Fatalf("ValidateProject(%q) error = %v", invalid, err)
		}
	}
	project.DefaultSkillIDs = make([]string, maxSkillCount+1)
	for index := range project.DefaultSkillIDs {
		project.DefaultSkillIDs[index] = fmt.Sprintf("skill-%d", index)
	}
	if err := ValidateProject(project); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("skill-count validation error = %v", err)
	}
}
