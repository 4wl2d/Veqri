package routing

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

type textToken struct {
	value string
	end   int
}

type routeMatch struct {
	kind       string
	id         string
	tokenCount int
	byteEnd    int
}

const maxRenderedPromptBytes = 1 << 20

// NormalizePhrase produces the stable form used for uniqueness and exact
// matching. Unicode letter/mark/number runs are tokens; case, punctuation, and
// repeated separators do not create distinct command phrases.
func NormalizePhrase(value string) string {
	tokens := tokenize(value)
	parts := make([]string, len(tokens))
	for index, token := range tokens {
		parts[index] = foldToken(token.value)
	}
	return strings.Join(parts, " ")
}

// Resolve selects explicit IDs first and otherwise matches the longest exact
// prefix in trusted text. A preset wins a same-length tie over a project alias;
// globally unique persisted phrases normally make that tie impossible.
func Resolve(input ResolveInput) (Resolution, error) {
	rawText := input.Text
	trimmedText := strings.TrimSpace(rawText)
	if trimmedText == "" {
		return Resolution{}, errors.New("routing text is required")
	}

	projects, err := indexProjects(input.Projects)
	if err != nil {
		return Resolution{}, err
	}
	presets, err := indexPresets(input.Presets)
	if err != nil {
		return Resolution{}, err
	}

	var project *Project
	var preset *CommandPreset
	matched := false
	consumed := 0
	if input.PresetID != "" {
		selected, exists := presets[input.PresetID]
		if !exists || !selected.Enabled {
			return Resolution{}, fmt.Errorf("command preset %q is unavailable", input.PresetID)
		}
		copy := clonePreset(selected)
		preset = &copy
		matched = true
	}
	if input.ProjectID != "" {
		selected, exists := projects[input.ProjectID]
		if !exists || !selected.Enabled {
			return Resolution{}, fmt.Errorf("project %q is unavailable", input.ProjectID)
		}
		copy := cloneProject(selected)
		project = &copy
		matched = true
	}
	if preset == nil && input.Trusted {
		match, found := longestPrefixMatch(rawText, input.Projects, input.Presets, project == nil)
		if found {
			matched = true
			consumed = match.byteEnd
			switch match.kind {
			case "preset":
				selected := presets[match.id]
				copy := clonePreset(selected)
				preset = &copy
			case "project":
				selected := projects[match.id]
				copy := cloneProject(selected)
				project = &copy
			}
		}
	}
	if preset != nil && project != nil && preset.ProjectID != "" && preset.ProjectID != project.ID {
		return Resolution{}, fmt.Errorf("command preset %q belongs to project %q, not %q",
			preset.ID, preset.ProjectID, project.ID)
	}

	if preset != nil && project == nil && preset.ProjectID != "" {
		selected, exists := projects[preset.ProjectID]
		if !exists || !selected.Enabled {
			return Resolution{}, fmt.Errorf("command preset %q references unavailable project %q",
				preset.ID, preset.ProjectID)
		}
		copy := cloneProject(selected)
		project = &copy
	}

	userText := trimmedText
	if consumed > 0 {
		userText = trimCommandDelimiter(rawText[consumed:])
		if userText == "" {
			return Resolution{}, errors.New("matched routing phrase must be followed by a prompt")
		}
	}

	skillIDs := make([]string, 0)
	if project != nil {
		skillIDs = appendUnique(skillIDs, project.DefaultSkillIDs...)
	}
	if preset != nil {
		skillIDs = appendUnique(skillIDs, preset.SkillIDs...)
	}

	agentIDs := appendUnique(nil, input.ExplicitAgentIDs...)
	if len(agentIDs) == 0 && preset != nil {
		agentIDs = appendUnique(nil, preset.AgentIDs...)
	}
	if len(agentIDs) == 0 && project != nil {
		agentIDs = appendUnique(nil, project.DefaultAgentIDs...)
	}
	if len(agentIDs) == 0 {
		agentIDs = []string{DefaultAgentID}
	}
	if err := validateIdentifierList("resolved agent ids", agentIDs); err != nil {
		return Resolution{}, err
	}

	projectName := ""
	workspace := ""
	if project != nil {
		projectName = project.Name
		workspace = project.RootPath
	}
	rendered := userText
	if preset != nil {
		rendered, err = renderTemplate(preset.PromptTemplate, map[string]string{
			"prompt":    userText,
			"project":   projectName,
			"skills":    strings.Join(skillIDs, ", "),
			"workspace": workspace,
		})
		if err != nil {
			return Resolution{}, err
		}
	}
	if project != nil && strings.TrimSpace(project.PromptPrefix) != "" {
		prefix := strings.TrimSpace(project.PromptPrefix)
		if len(prefix)+2+len(rendered) > maxRenderedPromptBytes {
			return Resolution{}, errors.New("resolved prompt exceeds the maximum size")
		}
		rendered = prefix + "\n\n" + rendered
	} else if len(rendered) > maxRenderedPromptBytes {
		return Resolution{}, errors.New("resolved prompt exceeds the maximum size")
	}

	result := Resolution{
		RawText: rawText, UserText: userText, RenderedPrompt: rendered, Matched: matched,
		AgentIDs: append([]string(nil), agentIDs...), SkillIDs: append([]string(nil), skillIDs...),
		WorkingDirectory: workspace, TaskType: DefaultTaskType,
	}
	if project != nil {
		result.ProjectID = project.ID
		result.ProjectName = project.Name
		result.ProjectVersion = project.Version
	}
	if preset != nil {
		result.PresetID = preset.ID
		result.PresetName = preset.Name
		result.PresetVersion = preset.Version
	}
	return result, nil
}

func indexProjects(items []Project) (map[string]Project, error) {
	result := make(map[string]Project, len(items))
	for _, item := range items {
		if err := ValidateProject(item); err != nil {
			return nil, fmt.Errorf("invalid project %q: %w", item.ID, err)
		}
		if _, duplicate := result[item.ID]; duplicate {
			return nil, fmt.Errorf("duplicate project id %q", item.ID)
		}
		result[item.ID] = cloneProject(item)
	}
	return result, nil
}

func indexPresets(items []CommandPreset) (map[string]CommandPreset, error) {
	result := make(map[string]CommandPreset, len(items))
	for _, item := range items {
		if err := ValidateCommandPreset(item); err != nil {
			return nil, fmt.Errorf("invalid command preset %q: %w", item.ID, err)
		}
		if _, duplicate := result[item.ID]; duplicate {
			return nil, fmt.Errorf("duplicate command preset id %q", item.ID)
		}
		result[item.ID] = clonePreset(item)
	}
	return result, nil
}

func longestPrefixMatch(text string, projects []Project, presets []CommandPreset,
	includeProjects bool) (routeMatch, bool) {
	inputTokens := tokenize(text)
	best := routeMatch{}
	found := false
	consider := func(kind, id, phrase string) {
		phraseTokens := tokenize(phrase)
		if len(phraseTokens) == 0 || len(phraseTokens) > len(inputTokens) {
			return
		}
		for index := range phraseTokens {
			if foldToken(phraseTokens[index].value) != foldToken(inputTokens[index].value) {
				return
			}
		}
		candidate := routeMatch{kind: kind, id: id, tokenCount: len(phraseTokens),
			byteEnd: inputTokens[len(phraseTokens)-1].end}
		if !found || candidate.tokenCount > best.tokenCount ||
			(candidate.tokenCount == best.tokenCount && candidate.byteEnd > best.byteEnd) ||
			(candidate.tokenCount == best.tokenCount && candidate.byteEnd == best.byteEnd &&
				candidate.kind == "preset" && best.kind != "preset") {
			best = candidate
			found = true
		}
	}
	for _, preset := range presets {
		if !preset.Enabled {
			continue
		}
		for _, phrase := range preset.Phrases {
			consider("preset", preset.ID, phrase)
		}
	}
	if includeProjects {
		for _, project := range projects {
			if !project.Enabled {
				continue
			}
			for _, alias := range project.Aliases {
				consider("project", project.ID, alias)
			}
		}
	}
	return best, found
}

func tokenize(value string) []textToken {
	var result []textToken
	start := -1
	for byteIndex, character := range value {
		if isTokenRune(character) {
			if start < 0 {
				start = byteIndex
			}
			continue
		}
		if start >= 0 {
			result = append(result, textToken{value: value[start:byteIndex], end: byteIndex})
			start = -1
		}
	}
	if start >= 0 {
		result = append(result, textToken{value: value[start:], end: len(value)})
	}
	return result
}

func isTokenRune(value rune) bool {
	return unicode.IsLetter(value) || unicode.IsMark(value) || unicode.IsNumber(value)
}

func foldToken(value string) string {
	return strings.ToLower(norm.NFKC.String(value))
}

func trimCommandDelimiter(value string) string {
	value = strings.TrimLeftFunc(value, unicode.IsSpace)
	character, size := utf8.DecodeRuneInString(value)
	if strings.ContainsRune(",:;.!?-–—", character) {
		value = value[size:]
	}
	return strings.TrimSpace(value)
}

func renderTemplate(template string, values map[string]string) (string, error) {
	var result strings.Builder
	appendPart := func(value string) error {
		if result.Len()+len(value) > maxRenderedPromptBytes {
			return errors.New("resolved prompt exceeds the maximum size")
		}
		result.WriteString(value)
		return nil
	}
	for len(template) > 0 {
		start := strings.Index(template, "{{")
		if start < 0 {
			if err := appendPart(template); err != nil {
				return "", err
			}
			break
		}
		if err := appendPart(template[:start]); err != nil {
			return "", err
		}
		remainder := template[start+2:]
		end := strings.Index(remainder, "}}")
		if end < 0 {
			if err := appendPart(template[start:]); err != nil {
				return "", err
			}
			break
		}
		placeholder := strings.TrimSpace(remainder[:end])
		value, known := values[placeholder]
		if known {
			if err := appendPart(value); err != nil {
				return "", err
			}
		} else {
			if err := appendPart(template[start : start+2+end+2]); err != nil {
				return "", err
			}
		}
		template = remainder[end+2:]
	}
	return result.String(), nil
}

func appendUnique(destination []string, values ...string) []string {
	seen := make(map[string]struct{}, len(destination)+len(values))
	for _, value := range destination {
		seen[value] = struct{}{}
	}
	for _, value := range values {
		if _, exists := seen[value]; exists {
			continue
		}
		destination = append(destination, value)
		seen[value] = struct{}{}
	}
	return destination
}

func cloneProject(value Project) Project {
	value.Aliases = append([]string(nil), value.Aliases...)
	value.DefaultAgentIDs = append([]string(nil), value.DefaultAgentIDs...)
	value.DefaultSkillIDs = append([]string(nil), value.DefaultSkillIDs...)
	return value
}

func clonePreset(value CommandPreset) CommandPreset {
	value.Phrases = append([]string(nil), value.Phrases...)
	value.AgentIDs = append([]string(nil), value.AgentIDs...)
	value.SkillIDs = append([]string(nil), value.SkillIDs...)
	return value
}
