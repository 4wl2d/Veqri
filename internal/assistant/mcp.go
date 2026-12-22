package assistant

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

const (
	serverName = "veqri"
	toolLimit  = 30 * time.Second
)

// MCP serves the tools to the model of the chat, and to nobody else: it takes
// requests of this computer that carry the token of this run.
func (a *Assistant) MCP() http.Handler {
	server := sync.OnceValue(func() *mcp.Server {
		server := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: "1"}, nil)
		for _, tool := range a.Tools() {
			server.AddTool(&mcp.Tool{
				Name:        tool.Name,
				Description: tool.Description,
				InputSchema: json.RawMessage(cmp.Or(string(tool.Schema), `{"type":"object"}`)),
			}, a.serve(tool))
		}
		return server
	})
	// Every request stands alone, so a model that kept its connection over a
	// pause or a sleep of the computer has no session to lose.
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server() },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil || !peer.Addr().Unmap().IsLoopback() {
			http.Error(w, "only for this computer", http.StatusForbidden)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+a.token)) != 1 {
			http.Error(w, "wrong token", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})
}

func (a *Assistant) serve(tool core.Tool) mcp.ToolHandler {
	return func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		text, err := a.call(ctx, tool, request.Params.Arguments)
		result := &mcp.CallToolResult{IsError: err != nil}
		if err != nil {
			text = err.Error()
		}
		result.Content = []mcp.Content{&mcp.TextContent{Text: text}}
		return result, nil
	}
}

// call runs a tool for the question that is being answered. Its error is written
// for the model.
func (a *Assistant) call(ctx context.Context, tool core.Tool, args json.RawMessage) (string, error) {
	errOver := errors.New("the owner has stopped this answer")
	a.mu.Lock()
	q := a.current
	a.mu.Unlock()
	if q == nil {
		return "", errOver
	}
	ctx, cancel := context.WithTimeout(ctx, toolLimit)
	defer cancel()
	defer context.AfterFunc(q.ctx, cancel)()
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	result, err := tool.Call(ctx, args)
	if q.ctx.Err() != nil {
		return "", errOver
	}
	if err != nil {
		var known *proto.Error
		if errors.As(err, &known) {
			return "", errors.New(known.Message)
		}
		a.Log.Warn("a tool failed", "tool", tool.Name, "error", err)
		return "", errors.New("the tool failed")
	}
	if result.Open != nil {
		a.Bus.Emit(proto.RoleGlasses, "open", *result.Open)
	}
	if result.Draft == nil {
		return result.Text, nil
	}
	a.Plans.Offer(*result.Draft)
	return strings.TrimSpace(result.Text + "\nNothing has happened yet. The owner now sees a card on the glasses and decides there. Ask them to check it; do not say that it is done."), nil
}
