package whisper

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	var last int64
	model, err := install(t.Context(), from, dir, func(done, total int64) {
		if total != from.size || done > total {
			t.Errorf("progress %d of %d", done, total)
		}
		last = done
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(model)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the file is wrong: %d bytes, %v", len(got), err)
	}
	if info, _ := os.Stat(model); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	if exists(filepath.Join(dir, "model.bin.part")) {
		t.Error("the partial file is still there")
	}
	if last != from.size {
		t.Errorf("progress ended at %d", last)
	}
}

func TestInstallOnce(t *testing.T) {
	from, data, count := files(t, 3<<20, nil)
	dir := filepath.Join(t.TempDir(), "models")
	mustInstall(t, from, dir, data)
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", info.Mode())
	}
	if _, err := install(t.Context(), from, dir, nil); err != nil || count.Load() != 1 {
		t.Fatalf("a repeat downloaded again: %d requests, %v", count.Load(), err)
	}
	// A damaged model is replaced.
	if err := os.WriteFile(filepath.Join(dir, "model.bin"), make([]byte, len(data)), 0o600); err != nil {
		t.Fatal(err)
	}
	mustInstall(t, from, dir, data)
}

func TestInstallContinues(t *testing.T) {
	retryPause = 0
	broken := func(ranges *[]string) func(int, []byte, http.ResponseWriter, *http.Request) bool {
		return func(n int, data []byte, w http.ResponseWriter, r *http.Request) bool {
			*ranges = append(*ranges, r.Header.Get("Range"))
			if n > 1 {
				return false
			}
			w.Header().Set("Content-Length", "3145728")
			_, _ = w.Write(data[:1<<20])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
	}
	t.Run("after a lost connection", func(t *testing.T) {
		var ranges []string
		from, data, _ := files(t, 3<<20, broken(&ranges))
		mustInstall(t, from, t.TempDir(), data)
		if len(ranges) != 2 || !strings.HasPrefix(ranges[1], "bytes=") {
			t.Errorf("ranges %q", ranges)
		}
	})
	t.Run("after a restart", func(t *testing.T) {
		var ranges []string
		from, data, _ := files(t, 3<<20, func(_ int, _ []byte, _ http.ResponseWriter, r *http.Request) bool {
			ranges = append(ranges, r.Header.Get("Range"))
			return false
		})
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "model.bin.part"), data[:1000], 0o644); err != nil {
			t.Fatal(err)
		}
		mustInstall(t, from, dir, data)
		if len(ranges) != 1 || ranges[0] != "bytes=1000-" {
			t.Errorf("ranges %q", ranges)
		}
	})
	t.Run("from a server without ranges", func(t *testing.T) {
		from, data, _ := files(t, 3<<20, func(_ int, data []byte, w http.ResponseWriter, _ *http.Request) bool {
			_, _ = w.Write(data)
			return true
		})
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "model.bin.part"), []byte("something else"), 0o600); err != nil {
			t.Fatal(err)
		}
		mustInstall(t, from, dir, data)
	})
}

func TestInstallRefusesWrongFiles(t *testing.T) {
	retryPause = 0
	from, _, _ := files(t, 1<<20, func(_ int, data []byte, w http.ResponseWriter, _ *http.Request) bool {
		_, _ = w.Write(make([]byte, len(data)+10))
		return true
	})
	dir := t.TempDir()
	if _, err := install(t.Context(), from, dir, nil); err == nil {
		t.Fatal("a wrong file was accepted")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}

	from, _, count := files(t, 1<<20, func(_ int, _ []byte, w http.ResponseWriter, _ *http.Request) bool {
		http.Error(w, "gone", http.StatusNotFound)
		return true
	})
	if _, err := install(t.Context(), from, dir, nil); err == nil || count.Load() != attempts {
		t.Fatalf("%d attempts, %v", count.Load(), err)
	}
}

func TestInstallCancelled(t *testing.T) {
	from, data, _ := files(t, 3<<20, func(n int, data []byte, w http.ResponseWriter, r *http.Request) bool {
		if n > 1 {
			return false
		}
		_, _ = w.Write(data[:2<<20])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		return true
	})
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := install(ctx, from, dir, func(done, _ int64) {
		if done > 1<<20 {
			// A second download at the same time would damage the file.
			if _, err := install(t.Context(), from, dir, nil); err == nil {
				t.Error("two downloads at the same time")
			}
			cancel()
		}
	})
	if err == nil {
		t.Fatal("no error")
	}
	mustInstall(t, from, dir, data) // continues
}
