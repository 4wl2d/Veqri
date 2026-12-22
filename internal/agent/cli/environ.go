package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Find returns the path of an agent's program. bin is the owner's choice or "".
// A service started at login has a short PATH, so the usual places are tried too.
func Find(bin, name string) (string, bool) {
	if bin == "" {
		bin = name
	}
	if path, err := exec.LookPath(bin); err == nil {
		return path, true
	}
	if filepath.Base(bin) != bin {
		return "", false
	}
	for _, dir := range usualDirs() {
		if path, err := exec.LookPath(filepath.Join(dir, bin)); err == nil {
			return path, true
		}
	}
	return "", false
}

func usualDirs() []string {
	dirs := []string{"/opt/homebrew/bin", "/usr/local/bin"}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	return append(dirs, "/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin")
}

// Environ is the core's environment without what belongs to an agent session
// around it, such as a base address or a session id, and without the core's own
// variables.
func Environ() []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		switch {
		case name == "CODEX_HOME":
			return false
		case name == "AI_AGENT", name == "PATH":
			return true
		}
		for _, prefix := range []string{"CLAUDE", "ANTHROPIC_", "CODEX_", "VEQRI_"} {
			if strings.HasPrefix(name, prefix) {
				return true
			}
		}
		return false
	})
	path := filepath.SplitList(os.Getenv("PATH"))
	for _, dir := range usualDirs() {
		if !slices.Contains(path, dir) {
			path = append(path, dir)
		}
	}
	return append(env, "PATH="+strings.Join(path, string(os.PathListSeparator)),
		"npm_config_update_notifier=false") // a look for a new npm would ask for the network in every task
}

// EmptyDir returns a private folder without files for conversations that have no
// project. It is the same every time, because agents keep state per folder.
func EmptyDir() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "veqri", "talk")
	return dir, os.MkdirAll(dir, 0o700)
}
