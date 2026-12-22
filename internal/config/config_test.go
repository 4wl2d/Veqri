package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultsWorkWithoutAFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("VEQRI_HOME", home)
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.Home != home || c.Listen != "127.0.0.1:7420" || c.Hostname != "veqri" {
		t.Fatalf("defaults: %+v", c)
	}
	if c.Database() != filepath.Join(home, "veqri.db") {
		t.Fatalf("database: %s", c.Database())
	}
}

func TestFileChangesOnlyWhatItNames(t *testing.T) {
	home := write(t, `{"hostname": "attic"}`)
	c, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if c.Hostname != "attic" || c.Listen != "127.0.0.1:7420" {
		t.Fatalf("config: %+v", c)
	}
}

func TestMistakesAreNamed(t *testing.T) {
	for text, want := range map[string]string{
		`{"listn": "127.0.0.1:1"}`:    "listn",
		`{"listen": "0.0.0.0:7420"}`:  "loopback",
		`{"listen": "localhost:80"}`:  "loopback",
		`{"listen": "127.0.0.1:web"}`: "port",
		`{"listen": "127.0.0.1"}`:     "listen",
		`{"hostname": "My Mac"}`:      "hostname",
		`{"claude": "bin/claude"}`:    "claude",
		`{} {}`:                       "one JSON object",
		`{`:                           "config.json",
	} {
		if _, err := Load(write(t, text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want a mention of %q", text, err, want)
		}
	}
}

func write(t *testing.T, text string) string {
	t.Helper()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}
