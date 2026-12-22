// Package config reads ~/.veqri/config.json. Every setting has a default, so
// the file is optional. The owner's preferences live in the database.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

type Config struct {
	// Home is the folder with everything the core stores.
	Home string `json:"-"`
	// Listen is the loopback address of the core.
	Listen string `json:"listen"`
	// Hostname names this computer on the private network. The glasses app is
	// built for one address, so it should not change afterwards.
	Hostname string `json:"hostname"`
	// Programs that are not on PATH, as absolute paths.
	Codex   string `json:"codex"`
	Claude  string `json:"claude"`
	Whisper string `json:"whisper"`
	// Model is a whisper.cpp model file. "veqri model install" fetches the default.
	Model string `json:"model"`
}

var hostname = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Load reads the configuration from home. An empty home is $VEQRI_HOME, or
// ~/.veqri without it.
func Load(home string) (Config, error) {
	if home == "" {
		home = os.Getenv("VEQRI_HOME")
	}
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return Config{}, fmt.Errorf("find the home folder: %w", err)
		}
		home = filepath.Join(user, ".veqri")
	}
	home, err := filepath.Abs(home)
	if err != nil {
		return Config{}, err
	}
	c := Config{Home: home, Listen: "127.0.0.1:7420", Hostname: "veqri"}
	c.Model = filepath.Join(c.Models(), "ggml-large-v3-turbo-q5_0.bin")
	path := File(home)
	text, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return Config{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Config{}, fmt.Errorf("%s: only one JSON object is expected", path)
	}
	if err := c.check(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// File is where Load looks for the configuration.
func File(home string) string { return filepath.Join(home, "config.json") }

func (c Config) check() error {
	host, port, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	// Other devices come through the private network, which has HTTPS.
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("listen: %q is not a loopback address such as 127.0.0.1", host)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("listen: %q is not a port", port)
	}
	if !hostname.MatchString(c.Hostname) {
		return fmt.Errorf("hostname: %q may hold only small letters, digits and dashes", c.Hostname)
	}
	for name, path := range map[string]string{"codex": c.Codex, "claude": c.Claude, "whisper": c.Whisper, "model": c.Model} {
		if path != "" && !filepath.IsAbs(path) {
			return fmt.Errorf("%s: %q is not an absolute path", name, path)
		}
	}
	return nil
}

func (c Config) Database() string { return filepath.Join(c.Home, "veqri.db") }
func (c Config) Models() string   { return filepath.Join(c.Home, "models") }
func (c Config) Tailnet() string  { return filepath.Join(c.Home, "tailnet") }
func (c Config) Logs() string     { return filepath.Join(c.Home, "logs") }
