package httpd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/pairing"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

func open(t *testing.T) (Options, *pairing.Registry) {
	t.Helper()
	s, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	says := func(text string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := io.ReadAll(r.Body); err != nil {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
			}
			_, _ = io.WriteString(w, text)
		})
	}
	registry := pairing.New(s)
	return Options{
		Hub: says("hub"), Registry: registry, Origin: func() string { return "https://core.example.ts.net" },
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Console: says("console"), MCP: says("mcp"), Widget: says("widget"), Notify: says("notify"),
	}, registry
}

type from struct{ remote, local, host string }

var (
	browserHere = from{"127.0.0.1:50000", "127.0.0.1:7420", "localhost:7420"}
	network     = from{"100.64.0.7:50000", "100.64.0.1:443", "core.example.ts.net"}
)

func ask(h http.Handler, f from, method, path, body string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr, r.Host = f.remote, f.host
	if f.local != "" {
		address, err := net.ResolveTCPAddr("tcp", f.local)
		if err != nil {
			panic(err)
		}
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, net.Addr(address)))
	}
	for i := 0; i < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestConsoleAndToolsAreForThisComputerOnly(t *testing.T) {
	options, _ := open(t)
	h := New(options)
	for name, test := range map[string]struct {
		from from
		want int
	}{
		"localhost":           {browserHere, 200},
		"IPv4":                {from{"127.0.0.1:1", "127.0.0.1:7420", "127.0.0.1:7420"}, 200},
		"IPv6":                {from{"[::1]:1", "[::1]:7420", "[::1]:7420"}, 200},
		"no port":             {from{"127.0.0.1:1", "127.0.0.1:80", "LOCALHOST"}, 200},
		"private network":     {network, 403},
		"forged Host":         {from{network.remote, network.local, "localhost:7420"}, 403},
		"rebound name":        {from{browserHere.remote, browserHere.local, "attacker.example:7420"}, 403},
		"name like localhost": {from{browserHere.remote, browserHere.local, "localhost.attacker.example"}, 403},
		"network listener":    {from{browserHere.remote, network.local, "localhost:7420"}, 403},
		"no Host":             {from{browserHere.remote, browserHere.local, ""}, 403},
		"no address":          {from{"", browserHere.local, "localhost:7420"}, 403},
	} {
		for path, body := range map[string]string{"/": "console", "/console/api/state": "console", "/mcp": "mcp"} {
			w := ask(h, test.from, "GET", path, "")
			if w.Code != test.want || (w.Body.String() == body) != (test.want == 200) {
				t.Errorf("%s: %s answered %d %q", name, path, w.Code, w.Body)
			}
		}
	}
}

func TestOtherPagesCannotPostToTheConsole(t *testing.T) {
	options, _ := open(t)
	h := New(options)
	for _, path := range []string{"/console/api/projects", "/mcp"} {
		if w := ask(h, browserHere, "POST", path, "{}", "Origin", "https://attacker.example", "Sec-Fetch-Site", "cross-site"); w.Code != 403 {
			t.Errorf("%s from another page: %d", path, w.Code)
		}
		if w := ask(h, browserHere, "POST", path, "{}", "Origin", "http://localhost:7420", "Sec-Fetch-Site", "same-origin"); w.Code != 200 {
			t.Errorf("%s from the console: %d", path, w.Code)
		}
		if w := ask(h, browserHere, "POST", path, "{}"); w.Code != 200 {
			t.Errorf("%s from a program: %d", path, w.Code)
		}
	}
}

func TestRoutesOnTheNetwork(t *testing.T) {
	options, _ := open(t)
	h := New(options)
	for _, test := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/healthz", `{"ok":true,"version":"` + core.Version + `"}`, 200},
		{"GET", "/v1/link", "hub", 200},
		{"POST", "/v1/widget", "widget", 200},
		{"POST", "/v1/notify", "notify", 200},
		{"GET", "/v1/widget", "", 404},
		{"GET", "/v1/pair", "", 404},
		{"GET", "/v1/other", "", 404},
		{"POST", "/healthz", "", 403},
	} {
		w := ask(h, network, test.method, test.path, "")
		if w.Code != test.status || test.body != "" && strings.TrimSpace(w.Body.String()) != test.body {
			t.Errorf("%s %s: %d %q", test.method, test.path, w.Code, w.Body)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("%s: headers %v", test.path, w.Header())
		}
	}
	if w := ask(h, network, "POST", "/v1/notify", strings.Repeat("x", smallBody+1)); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("large body: %d", w.Code)
	}

	options.Widget, options.Notify, options.MCP, options.Console = nil, nil, nil, nil
	h = New(options)
	for _, path := range []string{"/v1/widget", "/v1/notify", "/mcp", "/"} {
		if w := ask(h, browserHere, "POST", path, ""); w.Code != 404 {
			t.Errorf("%s without a handler: %d", path, w.Code)
		}
	}
}

func TestPairing(t *testing.T) {
	options, registry := open(t)
	h := New(options)
	code, _, err := registry.NewCode(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	body := func(code string) string { return fmt.Sprintf(`{"code":%q,"name":"Очки","role":"glasses"}`, code) }

	w := ask(h, network, "OPTIONS", "/v1/pair", "", "Origin", "https://app.example.com",
		"Access-Control-Request-Method", "POST", "Access-Control-Request-Headers", "content-type")
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Header().Get("Access-Control-Allow-Headers") != "Content-Type" {
		t.Errorf("preflight: %d %v", w.Code, w.Header())
	}

	refused := func(w *httptest.ResponseRecorder, status int, code proto.Code, message string) {
		t.Helper()
		var answer struct{ Error proto.Error }
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != status || answer.Error.Code != code || !strings.Contains(answer.Error.Message, message) {
			t.Errorf("answer %d %s", w.Code, w.Body)
		}
		if w.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Error("the page cannot read why it was refused")
		}
	}
	refused(ask(h, network, "POST", "/v1/pair", "{"), 400, proto.BadRequest, "Нужен код")
	refused(ask(h, network, "POST", "/v1/pair", body("123")), 400, proto.BadRequest, "Нужен код")
	refused(ask(h, network, "POST", "/v1/pair", body("12345678"), "Accept-Language", "en-GB,en;q=0.9"), 403, proto.Denied, "wrong")

	w = ask(h, network, "POST", "/v1/pair", body(code), "Origin", "https://app.example.com")
	var paired proto.Paired
	if err := json.Unmarshal(w.Body.Bytes(), &paired); err != nil || w.Code != 200 || paired.Origin != "https://core.example.ts.net" {
		t.Fatalf("answer %d %s", w.Code, w.Body)
	}
	if w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("headers %v", w.Header())
	}
	if device, err := registry.Authenticate(t.Context(), paired.Token); err != nil || device.ID != paired.DeviceID {
		t.Errorf("device %+v, err %v", device, err)
	}

	for range 4 { // together with the wrong code above
		ask(h, network, "POST", "/v1/pair", body("12345678"))
	}
	refused(ask(h, from{"100.64.0.7:1", "", network.host}, "POST", "/v1/pair", body(code)), 429, proto.Busy, "Подождите")
	refused(ask(h, from{"100.64.0.9:1", "", network.host}, "POST", "/v1/pair", body(code)), 403, proto.Denied, "не подошёл")
}

// The time limits of short requests must not reach what stays open for long.
func TestTimeLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		options, _ := open(t)
		long := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(time.Hour):
				_, _ = io.WriteString(w, "still here")
			}
		})
		options.Hub, options.MCP, options.Widget = long, long, long
		h := New(options)
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.RemoteAddr = browserHere.remote
			h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, net.Addr(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}))))
		}))
		ask := func(method, path string, body io.Reader) (string, time.Duration) {
			start := time.Now()
			r, err := http.NewRequestWithContext(t.Context(), method, "http://localhost"+path, body)
			if err != nil {
				t.Fatal(err)
			}
			response, err := server.Client().Do(r)
			if err != nil {
				return err.Error(), time.Since(start)
			}
			defer response.Body.Close()
			text, _ := io.ReadAll(response.Body)
			return string(text), time.Since(start)
		}
		// The same connection serves a short request first.
		if text, _ := ask("GET", "/healthz", nil); !strings.Contains(text, "ok") {
			t.Fatal(text)
		}
		for _, path := range []string{"/v1/link", "/mcp"} {
			if text, took := ask("GET", path, nil); text != "still here" || took != time.Hour {
				t.Errorf("%s: %q after %v", path, text, took)
			}
		}
		if text, took := ask("POST", "/v1/widget", nil); text == "still here" || took != shortRequest {
			t.Errorf("widget: %q after %v", text, took)
		}
		stalled, writer := io.Pipe()
		defer writer.Close()
		if _, took := ask("POST", "/v1/pair", stalled); took != shortRequest {
			t.Errorf("a body that never ends was cut after %v", took)
		}
	})
}
