package core

import (
	"context"
	"encoding/json"

	"github.com/veqri/veqri/internal/proto"
)

// Module is one capability of the assistant. A module needs only Info; the
// interfaces below add a screen, voice, tools for the assistant and so on.
// To add a capability, write a module and list it in cmd/veqri/modules.go.
type Module interface {
	Info(ctx context.Context) proto.ModuleInfo
}

// Viewer describes the module's screens. A path starts with the module's id:
// "notes", "notes/<id>".
type Viewer interface {
	View(ctx context.Context, path string) (proto.View, error)
	Act(ctx context.Context, act proto.ViewAct) (proto.Outcome, error)
}

// Talker handles speech on the module's screens. It is used when the view
// declares View.Talk.
type Talker interface {
	Talk(ctx context.Context, where proto.VoiceContext, text string) (proto.VoiceResult, error)
}

// Signaler receives what View.Needs asked for.
type Signaler interface {
	Signal(ctx context.Context, signal proto.ViewSignal) error
}

// HomePart fills in its part of the home screen: a field of its own, or lines
// appended to Attention.
type HomePart interface {
	Home(ctx context.Context, now *proto.Now)
}

// Tooler gives the assistant tools.
type Tooler interface {
	Tools() []Tool
}

// Runner works in the background until ctx ends.
type Runner interface {
	Run(ctx context.Context) error
}

// Tool is a function the assistant may call. A tool never sends anything to
// other people and never changes the calendar: it returns a Draft, and the
// owner confirms it on the glasses.
type Tool struct {
	Name        string // "notes_search"
	Description string
	Schema      json.RawMessage // JSON Schema of the arguments, an object
	Call        func(ctx context.Context, args json.RawMessage) (ToolResult, error)
}

type ToolResult struct {
	Text  string      // what the model reads
	Draft *Draft      // offered to the owner
	Open  *proto.Link // a screen the glasses should open
}
