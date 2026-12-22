package whisper

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// files serves data; handle may answer a request itself.
func files(t *testing.T, size int, handle func(n int, data []byte, w http.ResponseWriter, r *http.Request) bool) (source, []byte, *atomic.Int32) {
	t.Helper()
	random := rand.New(rand.NewPCG(3, 4))
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(random.Uint32())
	}
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := int(count.Add(1)); handle != nil && handle(n, data, w, r) {
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(server.Close)
	sum := sha256.Sum256(data)
	return source{url: server.URL + "/model.bin", name: "model.bin", sha256: hex.EncodeToString(sum[:]), size: int64(size)}, data, &count
}

func mustInstall(t *testing.T, from source, dir string, want []byte) {
	t.Helper()
	model, err := install(t.Context(), from, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(model); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the file is wrong: %d bytes, %v", len(got), err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestInstallOnce(t *testing.T) {
	from, data, count := files(t, 3<<20, nil)
	dir := filepath.Join(t.TempDir(), "models")
	mustInstall(t, from, dir, data)
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", info.Mode())
	}
	if mustInstall(t, from, dir, data); count.Load() != 1 {
		t.Fatalf("a repeat downloaded again: %d requests", count.Load())
	}
	// A damaged model is replaced.
	if err := os.WriteFile(filepath.Join(dir, "model.bin"), make([]byte, len(data)), 0o600); err != nil {
		t.Fatal(err)
	}
	mustInstall(t, from, dir, data)
}

func TestInstallContinues(t *testing.T) {
	for name, c := range map[string]struct {
		have   int // of 3 MB, from an earlier try
		breaks bool
		want   string
	}{
		"after a lost connection":  {0, true, "[ bytes=1048576-]"},
		"after a restart":          {1000, false, "[bytes=1000-]"},
		"after the last byte came": {3 << 20, false, "[bytes=3145728-]"},
	} {
		t.Run(name, func(t *testing.T) {
			var ranges []string
			from, data, _ := files(t, 3<<20, func(n int, data []byte, w http.ResponseWriter, r *http.Request) bool {
				ranges = append(ranges, r.Header.Get("Range"))
				if !c.breaks || n > 1 {
					return false
				}
				w.Header().Set("Content-Length", "3145728")
				_, _ = w.Write(data[:1<<20])
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			})
			dir := t.TempDir()
			if c.have > 0 {
				if err := os.WriteFile(filepath.Join(dir, "model.bin.part"), data[:c.have], 0o600); err != nil {
					t.Fatal(err)
				}
			}
			mustInstall(t, from, dir, data)
			if got := fmt.Sprint(ranges); got != c.want {
				t.Errorf("ranges %s, want %s", got, c.want)
			}
		})
	}
}

func TestInstallRefusesWrongFiles(t *testing.T) {
	from, _, _ := files(t, 1<<20, func(_ int, data []byte, w http.ResponseWriter, _ *http.Request) bool {
		_, _ = w.Write(make([]byte, len(data)))
		return true
	})
	dir := t.TempDir()
	if _, err := install(t.Context(), from, dir); err == nil {
		t.Fatal("a wrong file was accepted")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
	from, _, _ = files(t, 1<<20, func(_ int, _ []byte, w http.ResponseWriter, _ *http.Request) bool {
		http.Error(w, "gone", http.StatusNotFound)
		return true
	})
	if _, err := install(t.Context(), from, dir); err == nil {
		t.Fatal("no error")
	}
}

func TestInstallCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	from, data, _ := files(t, 3<<20, func(n int, data []byte, w http.ResponseWriter, r *http.Request) bool {
		if n > 1 {
			return false
		}
		_, _ = w.Write(data[:2<<20])
		w.(http.Flusher).Flush()
		cancel()
		<-r.Context().Done() // curl has ended
		return true
	})
	dir := t.TempDir()
	if _, err := install(ctx, from, dir); err == nil {
		t.Fatal("no error")
	}
	mustInstall(t, from, dir, data)
}
