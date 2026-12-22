package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/veqri/veqri/internal/config"
	"github.com/veqri/veqri/internal/console"
	"github.com/veqri/veqri/internal/linktest"
	"github.com/veqri/veqri/internal/proto"
)

// start runs "veqri serve" and returns how to stop it.
func start(t *testing.T, c config.Config) (core control, stop func()) {
	t.Helper()
	return background(t, c, func(ctx context.Context) error { return run(ctx, []string{"serve"}, t.Output()) })
}

// background runs a core until stop, or until the end of the test.
func background(t *testing.T, c config.Config, serve func(context.Context) error) (core control, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	before, _ := readControl(c)
	go func() { ended <- serve(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-ended:
			if err != nil {
				t.Errorf("the core ended with %v", err)
			}
		case <-time.After(stopWithin):
			t.Error("the core does not stop")
		}
	})
	t.Cleanup(stop)
	for range 200 {
		if now, err := readControl(c); err == nil && now.Token != before.Token {
			return now, stop
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("the core does not start")
	return core, stop
}

func call(t *testing.T, client *http.Client, method, url, body string, headers ...string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var text bytes.Buffer
	_, _ = text.ReadFrom(response.Body)
	return response.StatusCode, text.String()
}

func decode[T any](t *testing.T, text string) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("%q: %v", text, err)
	}
	return value
}

// connectConsole opens the link as a page of the console.
func connectConsole(t *testing.T, core control, topics ...string) *linktest.Client {
	t.Helper()
	_, body := call(t, http.DefaultClient, "POST", core.URL+"/console/api/link", "", "Authorization", "Bearer "+core.Token)
	return linktest.Connect(t, core.URL, decode[console.Link](t, body).Token, proto.RoleConsole, proto.English, topics...)
}

func TestCoreFromStartToRestart(t *testing.T) {
	c := home(t)
	core, stop := start(t, c)
	client := http.DefaultClient
	bearer := []string{"Authorization", "Bearer " + core.Token}

	// The console opens with a link, gets a cookie, and then the link of the core.
	_, body := call(t, client, "POST", core.URL+"/console/api/open", "", bearer...)
	address, err := url.Parse(decode[console.Opened](t, body).URL)
	if err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar}
	secret := strings.TrimPrefix(address.Fragment, "open=")
	if status, body := call(t, browser, "POST", core.URL+"/console/api/session", `{"code":"`+secret+`"}`); status != http.StatusOK {
		t.Fatalf("session: %d %s", status, body)
	}
	if status, _ := call(t, browser, "POST", core.URL+"/console/api/link", "", "Origin", "https://example.com"); status != http.StatusForbidden {
		t.Errorf("another page got %d", status)
	}
	if status, _ := call(t, browser, "GET", core.URL+"/", ""); status != http.StatusOK {
		t.Errorf("the page: %d", status)
	}
	_, body = call(t, browser, "POST", core.URL+"/console/api/link", "")
	page := linktest.Connect(t, core.URL, decode[console.Link](t, body).Token, proto.RoleConsole, proto.English)
	page.Must("settings.set", map[string]string{"lang": "en"}, nil)

	if out, err := veqri(t, "status"); err != nil || !strings.Contains(out, "is running") || !strings.Contains(out, core.URL) {
		t.Errorf("status: %v, %s", err, out)
	}
	if out, err := veqri(t, "doctor"); err != nil || !strings.Contains(out, "whisper-cpp") || !strings.Contains(out, "veqri tailnet up") {
		t.Errorf("doctor: %v\n%s", err, out)
	}
	if out, err := veqri(t, "tailnet", "status"); err != nil || strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, "Off") {
		t.Errorf("tailnet: %v, %s", err, out)
	}
	if _, err := veqri(t, "serve"); err == nil || !strings.Contains(message(err), "already runs") {
		t.Errorf("a second core: %v", err)
	}

	folder := filepath.Join(t.TempDir(), "lighthouse")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := veqri(t, "project", "add", folder, "--alias", "маяк"); err != nil || !strings.Contains(out, "lighthouse") {
		t.Fatalf("project add: %v, %s", err, out)
	}
	if out, err := veqri(t, "project", "list"); err != nil || !strings.Contains(out, "маяк") || !strings.Contains(out, "/lighthouse\n") {
		t.Errorf("project list: %v, %s", err, out)
	}

	// The key that the command prints opens the widget.
	widget := func(command ...string) (open func() int) {
		key, err := veqri(t, command...)
		if err != nil {
			t.Fatal(err)
		}
		return func() int {
			status, _ := call(t, client, "POST", core.URL+"/v1/widget", `{"key":"`+strings.TrimSpace(key)+`"}`)
			return status
		}
	}
	old := widget("widget")
	if status := old(); status != http.StatusOK {
		t.Errorf("widget: %d", status)
	}
	// So a phone that was lost loses the widget.
	if status := widget("widget", "--new")(); status != http.StatusOK || old() != http.StatusUnauthorized {
		t.Errorf("a new key: %d, the old one: %d", status, old())
	}

	if _, err := veqri(t, "task", "fix it", "--project", "castle"); err == nil || !strings.Contains(message(err), "no such project") {
		t.Errorf("a task in an unknown project: %v", err)
	}

	// A device pairs with the code that the command prints.
	out, err := veqri(t, "pair")
	if err != nil || !strings.Contains(out, core.URL) {
		t.Fatalf("pair: %v, %s", err, out)
	}
	device := linktest.Pair(t, core.URL, linktest.Digits(out), proto.RoleGlasses)
	glasses := linktest.Connect(t, core.URL, device.Token, proto.RoleGlasses, proto.English)
	if out, _ := veqri(t, "doctor"); !strings.Contains(out, "Connected") {
		t.Errorf("the glasses are not online:\n%s", out)
	}

	page.Must("settings.set", map[string]string{"lang": "ru"}, nil)
	if out, err := veqri(t, "status"); err != nil || !strings.Contains(out, "работает") {
		t.Errorf("the commands keep their language: %v, %s", err, out)
	}

	_, body = call(t, browser, "GET", core.URL+"/console/api/devices", "")
	if known := decode[[]console.Device](t, body); len(known) != 1 || known[0].ID != device.DeviceID || !known[0].Online {
		t.Errorf("devices: %+v", known)
	}
	if status, body := call(t, browser, "DELETE", core.URL+"/console/api/devices/"+device.DeviceID, ""); status != http.StatusOK {
		t.Fatalf("revoke: %d %s", status, body)
	}
	if got := glasses.Closed(time.Second); got != proto.CloseRevoked {
		t.Errorf("the revoked glasses got %d", got)
	}
	if status, _ := call(t, browser, "DELETE", core.URL+"/console/api/devices/"+device.DeviceID, ""); status != http.StatusNotFound {
		t.Errorf("revoked twice: %d", status)
	}

	stop()
	if got := page.Closed(time.Second); got != websocket.StatusGoingAway {
		t.Errorf("the console got %d", got)
	}
	if _, err := veqri(t, "status"); !errors.Is(err, errStopped) {
		t.Errorf("after the end: %v", err)
	}

	again, _ := start(t, c)
	if out, err := veqri(t, "project", "list"); err != nil || !strings.Contains(out, "маяк") {
		t.Errorf("projects after a restart: %v, %s", err, out)
	}
	if status, _ := call(t, client, "GET", again.URL+"/console/api/status", "", bearer...); status != http.StatusUnauthorized {
		t.Errorf("the old control token still works: %d", status)
	}
	if status, _ := call(t, browser, "GET", again.URL+"/console/api/status", ""); status != http.StatusOK {
		t.Errorf("the console has to sign in again: %d", status)
	}
}

func TestLauncher(t *testing.T) {
	c := home(t)
	core, _ := start(t, c)
	page := connectConsole(t, core, "modules")
	var shown []string
	for _, m := range linktest.Topic(page, "modules", 5*time.Second, func(proto.Modules) bool { return true }).Modules {
		shown = append(shown, m.ID)
	}
	if got := strings.Join(shown, " "); got != "agents calendar chat listen messages reminders notes maps media weather" {
		t.Errorf("the launcher shows %s", got)
	}
}

func TestAddressInUse(t *testing.T) {
	c := home(t)
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	text := `{"listen":"` + other.Addr().String() + `"}`
	if err := os.WriteFile(config.File(c.Home), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := veqri(t, "serve"); err == nil || !strings.Contains(message(err), other.Addr().String()) {
		t.Errorf("serve: %v", err)
	}
}
