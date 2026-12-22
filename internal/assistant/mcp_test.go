package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

func draft() core.Tool {
	return core.Tool{Name: "calendar_create", Description: "Prepares an event.",
		Schema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}}}`),
		Call: func(_ context.Context, args json.RawMessage) (core.ToolResult, error) {
			var in struct{ Title string }
			if err := json.Unmarshal(args, &in); err != nil {
				return core.ToolResult{}, err
			}
			return core.ToolResult{Text: "Prepared.", Draft: &core.Draft{Plan: proto.Plan{Title: in.Title, Confirm: "tap"}},
				Open: &proto.Link{Screen: proto.ScreenCalendar}}, nil
		}}
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// TestToolsOverHTTP uses a real connection, so it runs on the real clock.
func TestToolsOverHTTP(t *testing.T) {
	w := newWorld(t)
	w.tools = []core.Tool{draft(), {Name: "notes_broken", Call: func(context.Context, json.RawMessage) (core.ToolResult, error) {
		return core.ToolResult{}, errors.New("secret path")
	}}}
	w.bus = &fakeBus{ops: map[string]core.Handler{}}
	a := New(Options{Store: w.store, Bus: w.bus, Settings: w.settings, Agents: []agent.Provider{w.codex}, Plans: w.plans,
		Tools: func() []core.Tool { return w.tools }, Log: w.log})
	server := httptest.NewServer(a.MCP())
	defer server.Close()

	for _, test := range []struct {
		peer, header string
		want         int
	}{
		{"127.0.0.1:4000", "", http.StatusUnauthorized},
		{"127.0.0.1:4000", "Bearer wrong", http.StatusUnauthorized},
		{"100.64.0.7:4000", "Bearer " + a.token, http.StatusForbidden},
	} {
		r := httptest.NewRequest("POST", "/mcp", nil)
		r.RemoteAddr = test.peer
		r.Header.Set("Authorization", test.header)
		recorder := httptest.NewRecorder()
		a.MCP().ServeHTTP(recorder, r)
		if recorder.Code != test.want {
			t.Fatalf("%s with %q got %d", test.peer, test.header, recorder.Code)
		}
	}

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: server.URL,
		HTTPClient: &http.Client{Transport: bearer{a.token}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 2 {
		t.Fatalf("%+v, %v", tools, err)
	}
	call := func(name string) (string, bool) {
		t.Helper()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{"title": "Обед"}})
		if err != nil {
			t.Fatal(err)
		}
		return result.Content[0].(*mcp.TextContent).Text, result.IsError
	}
	if text, failed := call("calendar_create"); !failed || len(w.plans.added) != 0 {
		t.Fatalf("a tool ran without a question: %q", text)
	}
	if _, err := a.Ask(t.Context(), "поставь обед"); err != nil {
		t.Fatal(err)
	}
	if text, failed := call("calendar_create"); failed || !strings.HasPrefix(text, "Prepared.\nNothing has happened yet.") {
		t.Fatalf("%q", text)
	}
	if events := w.bus.emitted(); len(events) != 1 || events[0].event != "glasses/open" {
		t.Fatalf("%+v", events)
	}
	if offered := w.plans.added; len(offered) != 1 || offered[0].Plan.Title != "Обед" {
		t.Fatalf("%+v", offered)
	}
	if text, failed := call("notes_broken"); !failed || strings.Contains(text, "secret") {
		t.Fatalf("%q", text)
	}
}

func TestStoppedAnswerOffersNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.codex.reply = waits
		w.run()
		w.ask("поставь обед")
		slow := draft()
		inner := slow.Call
		slow.Call = func(ctx context.Context, args json.RawMessage) (core.ToolResult, error) {
			time.Sleep(time.Second)
			return inner(ctx, args)
		}
		over := make(chan error)
		go func() {
			_, err := w.Assistant.call(t.Context(), slow, nil)
			over <- err
		}()
		synctest.Wait()
		w.ask("не надо")
		if err := <-over; err == nil || len(w.plans.added) != 0 || len(w.bus.emitted()) != 0 {
			t.Fatalf("a card for a question that was taken back, %v", err)
		}
	})
}
