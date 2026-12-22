package launchd

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
)

// fake stands in for launchd. A stopped job stays visible for lingers polls.
type fake struct {
	loaded  bool
	lingers int
	calls   []string
}

func (f *fake) use(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	real := launchctl
	t.Cleanup(func() { launchctl = real })
	launchctl = func(ctx context.Context, args ...string) error {
		switch args[0] {
		case "print":
			if f.loaded && slices.Contains(f.calls, "bootout") {
				f.lingers--
				f.loaded = f.lingers >= 0
			}
			if !f.loaded {
				return errors.New("no such service")
			}
			return nil
		case "bootstrap":
			if f.loaded {
				return errors.New("already bootstrapped")
			}
			if _, err := os.Stat(args[2]); err != nil {
				return err
			}
			f.loaded = true
		}
		f.calls = append(f.calls, args[0])
		return nil
	}
}

func TestInstallReplacesARunningCoreAndUninstallRemovesIt(t *testing.T) {
	launchd := &fake{loaded: true, lingers: 3}
	launchd.use(t)
	synctest.Test(t, func(t *testing.T) {
		agent := Agent{Program: "/opt/veqri/bin/veqri", Home: "/Users/anna/.veqri", Path: "/usr/bin"}
		if err := agent.Install(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(launchd.calls, []string{"bootout", "bootstrap"}) {
			t.Fatalf("calls: %v", launchd.calls)
		}
		launchd.calls = nil
		launchd.lingers = 1
		if err := Uninstall(t.Context()); err != nil {
			t.Fatal(err)
		}
		file, _ := File()
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatalf("the plist is still there: %v", err)
		}
		if err := Uninstall(t.Context()); err != nil {
			t.Fatalf("a second uninstall: %v", err)
		}
	})
}

func TestInstallGivesUpWhenTheOldCoreStays(t *testing.T) {
	launchd := &fake{loaded: true, lingers: 1 << 20}
	launchd.use(t)
	synctest.Test(t, func(t *testing.T) {
		err := Agent{Program: "/veqri", Home: "/home"}.Install(t.Context())
		if err == nil || slices.Contains(launchd.calls, "bootstrap") {
			t.Fatalf("err %v, calls %v", err, launchd.calls)
		}
	})
}

func TestInstallRefusesRelativePaths(t *testing.T) {
	new(fake).use(t)
	if err := (Agent{Program: "bin/veqri", Home: "/home"}).Install(t.Context()); err == nil {
		t.Fatal("a relative program was accepted")
	}
}

func TestPlistIsWellFormed(t *testing.T) {
	text := string(Agent{Program: "/Apps & Tools/veqri", Home: "/Users/anna/<core>", Path: "/a:/b"}.plist())
	decoder := xml.NewDecoder(strings.NewReader(text))
	var words []string
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if chars, ok := token.(xml.CharData); ok {
			words = append(words, string(chars))
		}
	}
	for _, want := range []string{"/Apps & Tools/veqri", "/Users/anna/<core>", "/a:/b", "/Users/anna/<core>/logs/launchd.log"} {
		if !slices.Contains(words, want) {
			t.Errorf("%q is missing", want)
		}
	}
}

func TestPathFindsPrograms(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin")
	got := strings.Split(Path("codex", "no-such-program"), ":")
	if got[0] != dir || !slices.Contains(got, "/bin") || !slices.Contains(got, "/opt/homebrew/bin") {
		t.Fatalf("PATH: %v", got)
	}
}
