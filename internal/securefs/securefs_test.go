package securefs

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestNewAndOldPathsAreForTheOwnerOnly(t *testing.T) {
	root := t.TempDir()
	mode := func(path string, want fs.FileMode) {
		t.Helper()
		if info, err := os.Stat(path); err != nil {
			t.Error(err)
		} else if info.Mode().Perm() != want {
			t.Errorf("%s: %v", path, info.Mode())
		}
	}
	old := filepath.Join(root, "old")
	if err := os.Mkdir(old, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{old, filepath.Join(root, "new", "deep")} {
		if err := Dir(dir); err != nil {
			t.Fatal(err)
		}
		mode(dir, 0o700)
	}

	loose := filepath.Join(old, "loose")
	if err := os.WriteFile(loose, []byte("a longer text"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{loose, filepath.Join(old, "missing")} {
		if err := Write(path, []byte("lamp")); err != nil {
			t.Fatal(err)
		}
		mode(path, 0o600)
		if text, err := os.ReadFile(path); err != nil || string(text) != "lamp" {
			t.Errorf("%s: %q, %v", path, text, err)
		}
	}
}
