// Package launchd keeps the core running on a Mac: launchd starts it at login
// and starts it again when it ends.
package launchd

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const Label = "ai.veqri.core"

// Agent is a LaunchAgent of the current user.
type Agent struct {
	Program string // absolute path of veqri
	Home    string // the core's own folder
	Path    string // PATH for the core and the agents it starts
}

// plist runs the core below caffeinate -s, so a Mac on power does not fall
// asleep and stays reachable; on battery it sleeps as usual. caffeinate replaces
// itself with the core, which therefore gets launchd's signals directly.
//
// It sets no Umask: the agents would inherit it, and other users and programs
// could not read what they write in a project. The core closes its own files.
func (a Agent) plist() []byte {
	var b bytes.Buffer
	text := func(s string) string {
		var escaped bytes.Buffer
		_ = xml.EscapeText(&escaped, []byte(s))
		return escaped.String()
	}
	fmt.Fprintf(&b, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>/usr/bin/caffeinate</string>
    <string>-s</string>
    <string>%s</string>
    <string>serve</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key><string>%s</string>
    <key>VEQRI_HOME</key><string>%s</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ProcessType</key><string>Interactive</string>
  <key>ExitTimeOut</key><integer>15</integer>
  <key>StandardOutPath</key><string>/dev/null</string>
  <key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, Label, text(a.Program), text(a.Path), text(a.Home), text(filepath.Join(a.Home, "logs", "launchd.log")))
	return b.Bytes()
}

// Install writes the LaunchAgent and starts it, replacing an earlier one.
func (a Agent) Install(ctx context.Context) error {
	for _, path := range []string{a.Program, a.Home} {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("%q is not an absolute path", path)
		}
	}
	file, err := File()
	if err != nil {
		return err
	}
	if err := stop(ctx); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(file, a.plist(), 0o644); err != nil {
		return err
	}
	return launchctl(ctx, "bootstrap", domain(), file)
}

// Uninstall stops the core and removes the LaunchAgent. The core's folder stays.
func Uninstall(ctx context.Context) error {
	file, err := File()
	if err != nil {
		return err
	}
	if err := stop(ctx); err != nil {
		return err
	}
	if err := os.Remove(file); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Loaded reports whether launchd looks after the core.
func Loaded(ctx context.Context) bool {
	return launchctl(ctx, "print", domain()+"/"+Label) == nil
}

func File() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", Label+".plist"), nil
}

// stop returns when the job is gone: bootout only asks for it, and a bootstrap
// before that fails.
func stop(ctx context.Context) error {
	if !Loaded(ctx) {
		return nil
	}
	if err := launchctl(ctx, "bootout", domain()+"/"+Label); err != nil && Loaded(ctx) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for Loaded(ctx) {
		select {
		case <-ctx.Done():
			return errors.New("the running core does not stop")
		case <-time.After(200 * time.Millisecond):
		}
	}
	return ctx.Err()
}

func domain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

var launchctl = func(ctx context.Context, args ...string) error {
	out, err := exec.CommandContext(ctx, "/bin/launchctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Path returns the PATH a LaunchAgent needs: the folders of the named programs
// that can be found now, then the system's own.
func Path(programs ...string) string {
	var dirs []string
	add := func(dir string) {
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	for _, program := range programs {
		if found, err := exec.LookPath(program); err == nil {
			if found, err = filepath.Abs(found); err == nil {
				add(filepath.Dir(found))
			}
		}
	}
	for _, dir := range []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		add(dir)
	}
	return strings.Join(dirs, ":")
}
