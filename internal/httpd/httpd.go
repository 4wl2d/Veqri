// Package httpd joins the core's HTTP routes and decides who may reach them.
// The same handler serves loopback and the private network.
package httpd

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/pairing"
	"github.com/veqri/veqri/internal/proto"
)

const (
	shortRequest = 15 * time.Second
	smallBody    = 64 << 10
	largeBody    = 4 << 20
)

type Options struct {
	Hub      http.Handler // /v1/link
	Registry *pairing.Registry
	Origin   func() string // address for paired devices, "" while there is none
	Log      *slog.Logger

	// A nil handler turns its routes off.
	Console http.Handler // loopback only
	MCP     http.Handler // loopback only
	Widget  http.Handler
	Notify  http.Handler
}

func New(o Options) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /v1/link", o.Hub)
	mux.Handle("GET /healthz", short(http.HandlerFunc(o.health)))
	mux.Handle("POST /v1/pair", short(http.HandlerFunc(o.pair)))
	mux.HandleFunc("OPTIONS /v1/pair", preflight)
	mux.HandleFunc("/v1/", http.NotFound)
	if o.Widget != nil {
		mux.Handle("POST /v1/widget", short(o.Widget))
	}
	if o.Notify != nil {
		mux.Handle("POST /v1/notify", short(o.Notify))
	}
	if o.MCP != nil {
		mux.Handle("/mcp", loopback(o.MCP))
	}
	if o.Console != nil {
		mux.Handle("/", loopback(o.Console))
	}
	return headers(mux)
}

// headers sets what suits an API. The console replaces the policy for its pages.
func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
		next.ServeHTTP(w, r)
	})
}

// short is for requests that answer at once. The link, the console and /mcp may
// stay open for long, so the server itself cannot have such a limit.
func short(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), shortRequest)
		defer cancel()
		// It fails only for a recorder in a test. The server clears it before
		// the next request.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(shortRequest))
		r.Body = http.MaxBytesReader(w, r.Body, smallBody)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// loopback lets only programs and pages of this computer in. The address stops
// the private network, the Host header stops a web page that points its own name
// at 127.0.0.1, and the origin check stops other pages from posting forms.
func loopback(next http.Handler) http.Handler {
	next = http.NewCrossOriginProtection().Handler(http.MaxBytesHandler(next, largeBody))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		local, known := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
		if !isLoopback(r.RemoteAddr) || known && !isLoopback(local.String()) || !isLoopbackName(r.Host) {
			http.Error(w, "only on this computer", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopback(address string) bool {
	parsed, err := netip.ParseAddrPort(address)
	return err == nil && parsed.Addr().Unmap().IsLoopback()
}

func isLoopbackName(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func (o Options) health(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, map[string]any{"ok": true, "version": core.Version})
}

// Any page may try to pair: it needs the code, and the answer sets no cookie.
func allowAnyOrigin(w http.ResponseWriter) { w.Header().Set("Access-Control-Allow-Origin", "*") }

func preflight(w http.ResponseWriter, _ *http.Request) {
	allowAnyOrigin(w)
	w.Header().Set("Access-Control-Allow-Methods", "POST")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.Header().Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

func (o Options) pair(w http.ResponseWriter, r *http.Request) {
	allowAnyOrigin(w)
	lang := language(r)
	var pair proto.Pair
	err := json.NewDecoder(r.Body).Decode(&pair)
	if err != nil {
		err = pairing.ErrRequest
	}
	var paired proto.Paired
	if err == nil {
		address, _, _ := net.SplitHostPort(r.RemoteAddr)
		paired, err = o.Registry.Pair(r.Context(), address, pair)
	}
	switch {
	case err == nil:
		o.Log.Info("device paired", "device", paired.DeviceID, "role", pair.Role)
		paired.Origin = o.Origin()
		answer(w, http.StatusOK, paired)
	case errors.Is(err, pairing.ErrRequest):
		fail(w, http.StatusBadRequest, proto.BadRequest, core.Text(lang,
			"Нужен код из 8 цифр", "An 8-digit code is needed"))
	case errors.Is(err, pairing.ErrCode):
		fail(w, http.StatusForbidden, proto.Denied, core.Text(lang,
			"Код не подошёл. Создайте новый: veqri pair", "The code is wrong. Make a new one: veqri pair"))
	case errors.Is(err, pairing.ErrLocked):
		w.Header().Set("Retry-After", "60")
		fail(w, http.StatusTooManyRequests, proto.Busy, core.Text(lang,
			"Слишком много попыток. Подождите минуту.", "Too many attempts. Wait a minute."))
	default:
		o.Log.Error("cannot pair a device", "error", err)
		fail(w, http.StatusInternalServerError, proto.Internal, core.Text(lang,
			"Что-то сломалось. Попробуйте ещё раз.", "Something went wrong. Try again."))
	}
}

// language is English when the client prefers it, otherwise Russian. Pairing
// comes before the settings are known to the client.
func language(r *http.Request) proto.Lang {
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Accept-Language")), "en") {
		return proto.English
	}
	return proto.Russian
}

func fail(w http.ResponseWriter, status int, code proto.Code, message string) {
	answer(w, status, map[string]any{"error": proto.Fail(code, message)})
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // the client may be gone
}
