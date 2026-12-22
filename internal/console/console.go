// Package console is the local web page of the core: what works, projects,
// devices, tasks and settings. The command line uses the same requests with the
// control token. Live data comes over the link that the glasses use.
//
// httpd lets only this computer and the console's own page reach the handler.
package console

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

//go:embed page
var page embed.FS

// Device is a paired device.
type Device struct {
	ID     string     `json:"id"`
	Name   string     `json:"name"`
	Role   proto.Role `json:"role"`
	SeenAt *time.Time `json:"seenAt,omitempty"`
	Online bool       `json:"online"`
}

type Devices interface {
	NewCode(ctx context.Context) (code string, expires time.Time, err error)
	Devices(ctx context.Context) ([]Device, error)
	Revoke(ctx context.Context, id string) error
	// LinkToken lets the page open the link as proto.RoleConsole.
	LinkToken(ctx context.Context) (string, error)
}

type Projects interface {
	core.Projects
	// Add adds a folder, or changes the name and aliases of a known one.
	Add(ctx context.Context, dir, name string, aliases []string) (proto.Project, error)
	Remove(ctx context.Context, id string) error
	Dir(ctx context.Context, id string) (string, error)
}

// Network is the connection to the private network.
type Network interface {
	Up() error
	Down() error
}

// Part is one line about something the core needs.
type Part struct {
	ID    string    `json:"id"`
	Title string    `json:"title"`
	State PartState `json:"state"`
	// Text says what is going on and what to do about it.
	Text string `json:"text"`
	Link string `json:"link,omitempty"`
}

type PartState string

const (
	Works    PartState = "works"
	Starting PartState = "starting"
	Wait     PartState = "wait" // the owner has to do something
	Off      PartState = "off"
)

type Options struct {
	Token    string // the control token of this run
	Store    *store.Store
	Settings core.Settings
	Projects Projects
	Tasks    core.Tasks
	Devices  Devices
	Network  Network
	Origin   func() string // the address for paired devices
	Parts    func(ctx context.Context) []Part
	// TaskLog returns every step of a task, Notes all notes as Markdown.
	TaskLog func(ctx context.Context, taskID string) ([]proto.LogEntry, error)
	Notes   func(ctx context.Context) (string, error)
	// WidgetKey opens the dashboard widget and pop-ups, and nothing else. After
	// ForgetWidgetKey it is a new one.
	WidgetKey       func(ctx context.Context) (string, error)
	ForgetWidgetKey func(ctx context.Context) error
	Log             *slog.Logger
}

type console struct {
	Options
	entry entry
}

func New(o Options) http.Handler {
	c := &console{Options: o, entry: entry{store: o.Store}}
	mux := http.NewServeMux()
	files, err := fs.Sub(page, "page")
	if err != nil {
		panic(err) // the folder is part of the program
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		// Safari does not count a WebSocket as 'self'.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; "+
			"connect-src 'self' ws://"+r.Host+"; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		http.ServeFileFS(w, r, files, "index.html")
	})
	mux.Handle("GET /console/page/", http.StripPrefix("/console/page/", http.FileServerFS(files)))
	mux.HandleFunc("POST /console/api/session", c.signIn)
	for pattern, h := range map[string]handler{
		"POST /console/api/open":            c.open,
		"POST /console/api/link":            c.link,
		"GET /console/api/status":           c.status,
		"POST /console/api/network":         c.network,
		"POST /console/api/pair":            c.pair,
		"GET /console/api/devices":          c.devices,
		"DELETE /console/api/devices/{id}":  c.revoke,
		"GET /console/api/widget":           c.widget,
		"POST /console/api/widget":          c.newWidget,
		"GET /console/api/projects":         c.projects,
		"POST /console/api/projects":        c.addProject,
		"DELETE /console/api/projects/{id}": c.removeProject,
		"POST /console/api/tasks":           c.startTask,
		"GET /console/api/tasks/{id}":       c.task,
		"GET /console/api/tasks/{id}/log":   c.taskLog,
	} {
		mux.Handle(pattern, c.answer(h))
	}
	mux.HandleFunc("GET /console/api/notes.md", c.exportNotes)

	return mux
}

func (c *console) text(ru, en string) string { return core.Text(c.Settings.Get().Lang, ru, en) }

// handler answers a request of somebody who has signed in.
type handler func(r *http.Request) (any, error)

func (c *console) answer(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !c.allowed(w, r) {
			return
		}
		body, err := h(r)
		if err != nil {
			c.fail(w, r, err)
			return
		}
		reply(w, http.StatusOK, body)
	})
}

func (c *console) allowed(w http.ResponseWriter, r *http.Request) bool {
	known, err := c.entry.allows(r, c.Token)
	switch {
	case err != nil:
		c.fail(w, r, err)
	case !known:
		reply(w, http.StatusUnauthorized, proto.Fail(proto.Denied, c.text(
			"Откройте консоль командой veqri console", "Open the console with: veqri console")))
	}
	return known && err == nil
}

func (c *console) fail(w http.ResponseWriter, r *http.Request, err error) {
	known, ok := errors.AsType[*proto.Error](err)
	if !ok {
		if r.Context().Err() == nil {
			c.Log.Error("console request", "path", r.Pattern, "error", err)
		}
		known = proto.Fail(proto.Internal, c.text("Не получилось. Подробности в журнале ядра.", "That did not work. The core's log has details."))
	}
	status := map[proto.Code]int{
		proto.BadRequest:  http.StatusBadRequest,
		proto.NotFound:    http.StatusNotFound,
		proto.Conflict:    http.StatusConflict,
		proto.Busy:        http.StatusConflict,
		proto.Expired:     http.StatusGone,
		proto.Denied:      http.StatusForbidden,
		proto.Unavailable: http.StatusServiceUnavailable,
	}[known.Code]
	if status == 0 {
		status = http.StatusInternalServerError
	}
	reply(w, status, known)
}

func reply(w http.ResponseWriter, status int, body any) {
	text, err := json.Marshal(body)
	if err != nil {
		http.Error(w, "", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(text)
}

func read(r *http.Request, body any) error {
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(body); err != nil {
		return proto.Fail(proto.BadRequest, "malformed request")
	}
	return nil
}

func (c *console) exportNotes(w http.ResponseWriter, r *http.Request) {
	if !c.allowed(w, r) {
		return
	}
	text, err := c.Notes(r.Context())
	if err != nil {
		c.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="veqri-notes-`+time.Now().Format(time.DateOnly)+`.md"`)
	_, _ = io.Copy(w, strings.NewReader(text))
}
