package codex

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/veqri/veqri/internal/agent"
)

var (
	comment = regexp.MustCompile(`(?m)(^|[\s,(\[])#.*$`)
	rule    = regexp.MustCompile(`\b[a-z]+_rule\s*\(`)
	limits  = regexp.MustCompile(`\bdecision\s*=\s*["'](forbidden|prompt|deny)["']`)
)

// checkRules refuses to work with rules of the owner that allow a command. Codex
// runs it outside the sandbox without a question then, and the app server cannot
// be told to ignore them. A rule without a decision allows too.
func checkRules() error {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		home = filepath.Join(user, ".codex")
	}
	dir := filepath.Join(home, "rules")
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the rules of codex: %w", err)
	}
	for _, file := range files {
		if filepath.Ext(file.Name()) != ".rules" {
			continue
		}
		path := filepath.Join(dir, file.Name())
		text, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read the rules of codex: %w", err)
		}
		rules := rule.Split(comment.ReplaceAllString(string(text), "$1"), -1)[1:]
		if slices.ContainsFunc(rules, func(r string) bool { return !limits.MatchString(r) }) {
			return &agent.RulesError{File: path}
		}
	}
	return nil
}
