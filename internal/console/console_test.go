package console

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const token = "control-token"

type fakes struct {
	core.Settings
	core.Projects
	devices []Device
	started proto.TaskStart
	origin  string
	network []string
	moved   bool
}

func (*fakes) Get() proto.Settings { return proto.Settings{Lang: proto.English} }

func (*fakes) NewCode(context.Context) (string, time.Time, error) {
	return "12345678", time.Now().Add(10 * time.Minute), nil
}
func (*fakes) LinkToken(context.Context) (string, error)   { return "link-token", nil }
func (f *fakes) Devices(context.Context) ([]Device, error) { return f.devices, nil }
func (f *fakes) Revoke(_ context.Context, id string) error {
	f.devices = slices.DeleteFunc(f.devices, func(d Device) bool { return d.ID == id })
	return nil
}
func (*fakes) List(context.Context) ([]proto.Project, error) {
	return []proto.Project{{ID: "p1", Name: "lighthouse", Aliases: []string{"beacon"}}}, nil
}
func (f *fakes) Dir(context.Context, string) (string, error) {
	if f.moved {
		return "", proto.Fail(proto.Unavailable, "The folder has moved.")
	}
	return "/work/lighthouse", nil
}
func (*fakes) Add(_ context.Context, dir, name string, aliases []string) (proto.Project, error) {
	if dir == "/broken" {
		return proto.Project{}, errors.New("secret detail")
	}
	return proto.Project{ID: "p2", Name: name, Aliases: aliases}, nil
}
func (*fakes) Remove(_ context.Context, id string) error {
	return proto.Fail(proto.NotFound, "No such project "+id)
}
func (f *fakes) Up() error   { f.network = append(f.network, "up"); return nil }
func (f *fakes) Down() error { f.network = append(f.network, "down"); return nil }

type fakeTasks struct {
	core.Tasks
	f *fakes
}

func (fakeTasks) Agents(context.Context) []proto.AgentStatus { return nil }
func (t fakeTasks) Start(ctx context.Context, start proto.TaskStart) (string, error) {
	t.f.started = start
	return "task-of-" + core.Origin(ctx), nil
}
func open(t *testing.T, path string) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func handlerFor(s *store.Store, f *fakes) http.Handler {
	return New(Options{
		Token: token, Store: s, Log: slog.New(slog.DiscardHandler),
		Settings: f, Projects: f, Tasks: fakeTasks{f: f}, Devices: f, Network: f,
		Origin: func() string { return f.origin },
		Parts: func(context.Context) []Part {
			return []Part{{ID: "codex", Title: "Codex", State: Works, Text: "Ready"}}
		},
		TaskLog: func(context.Context, string) ([]proto.LogEntry, error) { return []proto.LogEntry{{Seq: 1}}, nil },
		Notes:   func(context.Context) (string, error) { return "# Notes\n", nil },

		WidgetKey:       func(context.Context) (string, error) { return "widget-key", nil },
		ForgetWidgetKey: func(context.Context) error { return errors.New("not in this test") },
	})
}

// call sends one request, as the command line does unless headers say otherwise.
func call(t *testing.T, h http.Handler, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1:7420"+path, strings.NewReader(body))
	if len(headers) == 0 {
		headers = []string{"Authorization", "Bearer " + token}
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(w.Body.Bytes(), &value); err != nil {
		t.Fatalf("%d %q: %v", w.Code, w.Body, err)
	}
	return value
}

func codeOf(t *testing.T, h http.Handler) string {
	t.Helper()
	opened := decode[Opened](t, call(t, h, "POST", "/console/api/open", ""))
	code, ok := strings.CutPrefix(opened.URL, "http://127.0.0.1:7420/#open=")
	if !ok {
		t.Fatalf("link: %s", opened.URL)
	}
	return code
}

func TestLinkOpensOneBrowserThatStaysSignedIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "veqri.db")
	s := open(t, path)
	h := handlerFor(s, &fakes{})
	server := httptest.NewServer(h)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar}
	status := func(base string) int {
		response, err := browser.Get(base + "/console/api/status")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		return response.StatusCode
	}
	if got := status(server.URL); got != http.StatusUnauthorized {
		t.Fatalf("before the link: %d", got)
	}

	body := `{"code":"` + codeOf(t, h) + `"}`
	response, err := browser.Post(server.URL+"/console/api/session", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	cookie := response.Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
		t.Fatalf("cookie: %+v", cookie)
	}
	if got := status(server.URL); got != http.StatusOK {
		t.Fatalf("after the link: %d", got)
	}
	if again := call(t, h, "POST", "/console/api/session", body, "Origin", "http://127.0.0.1:7420"); again.Code != http.StatusGone {
		t.Fatalf("the link worked twice: %d", again.Code)
	}

	// The core restarts; the open tab goes on.
	_ = s.Close()
	restarted := handlerFor(open(t, path), &fakes{})
	if got := call(t, restarted, "GET", "/console/api/status", "", "Cookie", cookie.Name+"="+cookie.Value); got.Code != http.StatusOK {
		t.Fatalf("after a restart: %d", got.Code)
	}
	if got := call(t, restarted, "GET", "/console/api/status", "", "Cookie", cookie.Name+"=made-up"); got.Code != http.StatusUnauthorized {
		t.Fatalf("a made-up cookie: %d", got.Code)
	}
}

func TestLinkRunsOutWhileTheComputerSleeps(t *testing.T) {
	var e entry
	e.newCode()
	if e.until != e.until.Round(0) {
		t.Errorf("the link expires by the monotonic clock: %v", e.until)
	}
}

func TestLinkAndSessionRunOut(t *testing.T) {
	s := open(t, ":memory:")
	synctest.Test(t, func(t *testing.T) {
		h := handlerFor(s, &fakes{})
		late := codeOf(t, h)
		time.Sleep(codeLife + time.Second)
		if got := call(t, h, "POST", "/console/api/session", `{"code":"`+late+`"}`, "X", ""); got.Code != http.StatusGone {
			t.Fatalf("a late code: %d", got.Code)
		}
		replaced := codeOf(t, h)
		code := codeOf(t, h)
		if got := call(t, h, "POST", "/console/api/session", `{"code":"`+replaced+`"}`, "X", ""); got.Code != http.StatusGone {
			t.Fatalf("a replaced code: %d", got.Code)
		}
		got := call(t, h, "POST", "/console/api/session", `{"code":"`+code+`"}`, "X", "")
		cookie, _, _ := strings.Cut(got.Header().Get("Set-Cookie"), ";")
		if got := call(t, h, "GET", "/console/api/status", "", "Cookie", cookie); got.Code != http.StatusOK {
			t.Fatalf("a fresh session: %d", got.Code)
		}
		time.Sleep(sessionLife + time.Second)
		if got := call(t, h, "GET", "/console/api/status", "", "Cookie", cookie); got.Code != http.StatusUnauthorized {
			t.Fatalf("an old session: %d", got.Code)
		}
	})
}

func TestEverythingNeedsASignIn(t *testing.T) {
	h := handlerFor(open(t, ":memory:"), &fakes{})
	for _, request := range []string{
		"POST /console/api/open", "POST /console/api/link", "GET /console/api/status", "POST /console/api/network",
		"POST /console/api/pair", "GET /console/api/devices", "DELETE /console/api/devices/d", "GET /console/api/projects",
		"POST /console/api/projects", "DELETE /console/api/projects/p", "POST /console/api/tasks", "GET /console/api/tasks/t",
		"GET /console/api/tasks/t/log", "GET /console/api/notes.md", "GET /console/api/widget", "POST /console/api/widget",
	} {
		method, path, _ := strings.Cut(request, " ")
		for _, header := range []string{"", "Bearer ", "Bearer wrong"} {
			if got := call(t, h, method, path, "{}", "Authorization", header); got.Code != http.StatusUnauthorized {
				t.Errorf("%s with %q: %d", request, header, got.Code)
			}
		}
	}
	for _, path := range []string{"/", "/console/page/app.js", "/console/page/style.css"} {
		if got := call(t, h, "GET", path, "", "X", ""); got.Code != http.StatusOK || got.Body.Len() == 0 {
			t.Errorf("%s: %d", path, got.Code)
		}
	}
	if policy := call(t, h, "GET", "/", "").Header().Get("Content-Security-Policy"); !strings.Contains(policy, "script-src 'self'") {
		t.Errorf("policy: %q", policy)
	}
}

func TestProjects(t *testing.T) {
	f := &fakes{}
	h := handlerFor(open(t, ":memory:"), f)
	found := decode[ProjectList](t, call(t, h, "GET", "/console/api/projects", "")).Projects[0]
	if found.Dir != "/work/lighthouse" || found.Name != "lighthouse" {
		t.Fatalf("project: %+v", found)
	}
	f.moved = true
	if found := decode[ProjectList](t, call(t, h, "GET", "/console/api/projects", "")).Projects[0]; found.Problem == "" {
		t.Fatal("a moved folder is not reported")
	}
	added := decode[proto.Project](t, call(t, h, "POST", "/console/api/projects", `{"dir":" /work/a ","name":"a","aliases":[" one ",""]}`))
	if !slices.Equal(added.Aliases, []string{"one"}) {
		t.Fatalf("aliases: %q", added.Aliases)
	}
	missing := call(t, h, "DELETE", "/console/api/projects/none", "")
	if missing.Code != http.StatusNotFound || decode[proto.Error](t, missing).Message != "No such project none" {
		t.Fatalf("missing: %d %s", missing.Code, missing.Body)
	}
	broken := call(t, h, "POST", "/console/api/projects", `{"dir":"/broken"}`)
	if broken.Code != http.StatusInternalServerError || strings.Contains(broken.Body.String(), "secret") {
		t.Fatalf("broken: %d %s", broken.Code, broken.Body)
	}
	if got := call(t, h, "POST", "/console/api/projects", `{"folder":"/a"}`); got.Code != http.StatusBadRequest {
		t.Fatalf("an unknown field: %d", got.Code)
	}
}

func TestPairingCodeCarriesTheAddress(t *testing.T) {
	f := &fakes{origin: "https://veqri.example-tail.ts.net"}
	h := handlerFor(open(t, ":memory:"), f)
	code := decode[Code](t, call(t, h, "POST", "/console/api/pair", ""))
	if code.Code != "12345678" || code.Origin != f.origin || code.QR == nil || code.QR.Size < 21 {
		t.Fatalf("code: %+v", code)
	}
	f.origin = "https://" + strings.Repeat("a", 200)
	if code := decode[Code](t, call(t, h, "POST", "/console/api/pair", "")); code.Code == "" || code.QR != nil {
		t.Fatalf("a long address: %+v", code)
	}
}

func TestTasksNetworkAndNotes(t *testing.T) {
	f := &fakes{}
	h := handlerFor(open(t, ":memory:"), f)
	first := decode[proto.TaskID](t, call(t, h, "POST", "/console/api/tasks", `{"agent":"claude","projectId":"p1","text":"fix the lamp"}`))
	second := decode[proto.TaskID](t, call(t, h, "POST", "/console/api/tasks", `{"agent":"claude","projectId":"p1","text":"fix the lamp"}`))
	if f.started.Text != "fix the lamp" || first.TaskID == "task-of-" || first == second {
		t.Fatalf("started %+v as %q and %q", f.started, first, second)
	}
	call(t, h, "POST", "/console/api/network", `{"on":true}`)
	call(t, h, "POST", "/console/api/network", `{"on":false}`)
	if !slices.Equal(f.network, []string{"up", "down"}) {
		t.Fatalf("network: %v", f.network)
	}
	if widget := decode[Widget](t, call(t, h, "GET", "/console/api/widget", "")); widget.Key != "widget-key" {
		t.Fatalf("widget: %+v", widget)
	}
	notes := call(t, h, "GET", "/console/api/notes.md", "")
	if text, _ := io.ReadAll(notes.Body); string(text) != "# Notes\n" || !strings.Contains(notes.Header().Get("Content-Disposition"), ".md") {
		t.Fatalf("notes: %q %v", text, notes.Header())
	}
}
