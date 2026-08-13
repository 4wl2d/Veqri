package routing

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
)

const (
	maxIdentifierLength = 512
	maxNameLength       = 512
	maxPhraseLength     = 2_048
	maxPromptLength     = 100_000
	maxSkillCount       = 32
	maxSkillIDLength    = 128
)

var templatePlaceholders = map[string]bool{
	"prompt":    true,
	"project":   true,
	"skills":    true,
	"workspace": true,
}

func ValidateProject(project Project) error {
	if err := validateIdentifier("project id", project.ID); err != nil {
		return err
	}
	if err := validateName("project name", project.Name); err != nil {
		return err
	}
	root := strings.TrimSpace(project.RootPath)
	if root == "" {
		return errors.New("project root path is required")
	}
	if len(root) > 4_096 {
		return errors.New("project root path is too long")
	}
	if containsControl(root) {
		return errors.New("project root path contains control characters")
	}
	if !filepath.IsAbs(root) {
		return errors.New("project root path must be absolute")
	}
	if filepath.Clean(root) != root {
		return errors.New("project root path must be clean")
	}
	if len(project.PromptPrefix) > maxPromptLength {
		return errors.New("project prompt prefix is too long")
	}
	if project.Version < 0 {
		return errors.New("project version cannot be negative")
	}
	if err := validatePhraseList("project aliases", project.Aliases, false); err != nil {
		return err
	}
	if err := validateIdentifierList("default agent ids", project.DefaultAgentIDs); err != nil {
		return err
	}
	return validateSkillIDs("default skill ids", project.DefaultSkillIDs)
}

func ValidateCommandPreset(preset CommandPreset) error {
	if err := validateIdentifier("command preset id", preset.ID); err != nil {
		return err
	}
	if err := validateName("command preset name", preset.Name); err != nil {
		return err
	}
	if preset.ProjectID != "" {
		if err := validateIdentifier("command preset project id", preset.ProjectID); err != nil {
			return err
		}
	}
	if preset.Version < 0 {
		return errors.New("command preset version cannot be negative")
	}
	if err := validatePhraseList("command preset phrases", preset.Phrases, true); err != nil {
		return err
	}
	if err := validateIdentifierList("command preset agent ids", preset.AgentIDs); err != nil {
		return err
	}
	if err := validateSkillIDs("command preset skill ids", preset.SkillIDs); err != nil {
		return err
	}
	return validatePromptTemplate(preset.PromptTemplate)
}

func validateSkillIDs(label string, values []string) error {
	if len(values) > maxSkillCount {
		return fmt.Errorf("%s may contain at most %d entries", label, maxSkillCount)
	}
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value == "" || len(value) > maxSkillIDLength || value != strings.TrimSpace(value) {
			return fmt.Errorf("%s contains an invalid skill id", label)
		}
		for _, character := range value {
			if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
				(character >= '0' && character <= '9') || strings.ContainsRune("-_.:", character) {
				continue
			}
			return fmt.Errorf("%s contains an invalid skill id %q", label, value)
		}
		if _, duplicate := seen[value]; duplicate {
			return fmt.Errorf("%s contains duplicate %q", label, value)
		}
		seen[value] = struct{}{}
	}
	return nil
}

func validatePromptTemplate(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("command preset prompt template is required")
	}
	if len(value) > maxPromptLength {
		return errors.New("command preset prompt template is too long")
	}
	if !strings.Contains(value, "{{prompt}}") {
		return errors.New("command preset prompt template must contain {{prompt}}")
	}
	remaining := value
	for {
		start := strings.Index(remaining, "{{")
		terminator := strings.Index(remaining, "}}")
		if terminator >= 0 && (start < 0 || terminator < start) {
			return errors.New("command preset prompt template has an unmatched placeholder terminator")
		}
		if start < 0 {
			break
		}
		remaining = remaining[start+2:]
		end := strings.Index(remaining, "}}")
		if end < 0 {
			return errors.New("command preset prompt template has an unclosed placeholder")
		}
		placeholder := strings.TrimSpace(remaining[:end])
		if !templatePlaceholders[placeholder] {
			return fmt.Errorf("command preset prompt template has unsupported placeholder %q", placeholder)
		}
		remaining = remaining[end+2:]
	}
	return nil
}

func validatePhraseList(label string, phrases []string, required bool) error {
	if required && len(phrases) == 0 {
		return fmt.Errorf("%s must contain at least one phrase", label)
	}
	seen := make(map[string]struct{}, len(phrases))
	for _, phrase := range phrases {
		if len(phrase) > maxPhraseLength {
			return fmt.Errorf("%s contains a phrase that is too long", label)
		}
		normalized := NormalizePhrase(phrase)
		if normalized == "" {
			return fmt.Errorf("%s contains an empty phrase", label)
		}
		if _, duplicate := seen[normalized]; duplicate {
			return fmt.Errorf("%s contains duplicate normalized phrase %q", label, normalized)
		}
		seen[normalized] = struct{}{}
	}
	return nil
}

func validateIdentifierList(label string, values []string) error {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if err := validateIdentifier(label, value); err != nil {
			return err
		}
		if _, duplicate := seen[value]; duplicate {
			return fmt.Errorf("%s contains duplicate %q", label, value)
		}
		seen[value] = struct{}{}
	}
	return nil
}

func validateIdentifier(label, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is required", label)
	}
	if value != strings.TrimSpace(value) {
		return fmt.Errorf("%s must not have surrounding whitespace", label)
	}
	if len(value) > maxIdentifierLength {
		return fmt.Errorf("%s is too long", label)
	}
	if containsControl(value) {
		return fmt.Errorf("%s contains control characters", label)
	}
	return nil
}

func validateName(label, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is required", label)
	}
	if value != strings.TrimSpace(value) {
		return fmt.Errorf("%s must not have surrounding whitespace", label)
	}
	if len(value) > maxNameLength {
		return fmt.Errorf("%s is too long", label)
	}
	if containsControl(value) {
		return fmt.Errorf("%s contains control characters", label)
	}
	return nil
}

func containsControl(value string) bool {
	return strings.IndexFunc(value, unicode.IsControl) >= 0
}
