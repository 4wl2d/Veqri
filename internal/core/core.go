// Package core holds the small interfaces the parts of VEQRI use to talk to
// each other. Implementations live in their own packages and are joined in
// cmd/veqri.
package core

import (
	"context"
	"encoding/json"
	"time"

	"github.com/veqri/veqri/internal/proto"
)

// Version of the core.
const Version = "1.0.0"

// Client is the paired device behind a request.
type Client struct {
	DeviceID string
	Role     proto.Role
}

// Handler answers one operation. A returned *proto.Error reaches the client;
// any other error is logged and reported as internal.
type Handler func(ctx context.Context, from Client, body json.RawMessage) (any, error)

// Bus connects the core with its clients.
type Bus interface {
	// Handle registers an operation that is safe to repeat. Its context ends with
	// the client's connection.
	Handle(op string, h Handler)
	// HandleOnce registers an operation that changes something. Its answer is
	// kept for seven days, so a repeated request id runs nothing again. The
	// request id is available from Origin(ctx). Its context lives until the core
	// closes, also when the client is gone.
	HandleOnce(op string, h Handler)
	// Topic registers how to load a topic. A name that ends with ":" serves
	// every topic that starts with it.
	Topic(name string, load func(ctx context.Context, name string) (any, error))
	// Changed makes the bus load the topic again and push it to its watchers.
	// It returns at once and merges bursts.
	Changed(name string)
	// Watched reports whether any connected client watches the topic.
	Watched(name string) bool
	// Emit sends an event that is not replayed to every client with the role.
	Emit(role proto.Role, event string, body any)
	// EmitTo sends an event to one device.
	EmitTo(deviceID, event string, body any)
	// Call asks a connected client to do something and waits for its answer.
	// phone_offline and unavailable mean that nothing was sent. When the answer
	// did not come, nobody knows the result and the code is internal.
	Call(ctx context.Context, role proto.Role, op string, body, answer any) error
	// Online reports whether a client with the role is connected.
	Online(role proto.Role) bool
	// OnPresence registers a callback for clients that come and go. It gets true
	// for every new link of a device, also when it replaces an open one, and false
	// when the last one ends.
	OnPresence(fn func(from Client, online bool))
	// OnAudio registers the receiver of audio frames. It must not block.
	OnAudio(fn func(from Client, frame proto.AudioFrame))
}

type originKey struct{}

// WithOrigin marks what caused the work: a request id or a plan id.
func WithOrigin(ctx context.Context, origin string) context.Context {
	return context.WithValue(ctx, originKey{}, origin)
}

// Origin returns the id set by WithOrigin, or "".
func Origin(ctx context.Context) string {
	origin, _ := ctx.Value(originKey{}).(string)
	return origin
}

type whereKey struct{}

// WithWhere notes which screen the owner is looking at while asking.
func WithWhere(ctx context.Context, where proto.VoiceContext) context.Context {
	return context.WithValue(ctx, whereKey{}, where)
}

// Where returns the screen set by WithWhere.
func Where(ctx context.Context) proto.VoiceContext {
	where, _ := ctx.Value(whereKey{}).(proto.VoiceContext)
	return where
}

// Settings are the owner's preferences.
type Settings interface {
	Get() proto.Settings
	// Zone is the time zone of the device used last.
	Zone() *time.Location
	// OnChange registers a callback for new settings and for a new time zone. It
	// must not change the settings itself.
	OnChange(fn func(proto.Settings))
}

// Text picks the string for the language. Everything the owner reads exists in
// both languages, side by side in the code.
func Text(lang proto.Lang, ru, en string) string {
	if lang == proto.English {
		return en
	}
	return ru
}

// Draft is a plan together with what it does.
type Draft struct {
	Plan proto.Plan // ID is filled in by Plans
	// Run does it. choice is one of Plan.Choices, or "". The plan id is Origin(ctx).
	// It is called again only after a *proto.Error other than internal and
	// unavailable. Return one of those two when something may already have happened.
	Run func(ctx context.Context, choice string) (proto.Outcome, error)
}

// Plans holds what the core is ready to do and has not done.
type Plans interface {
	// Add keeps a draft for ten minutes. The caller answers a client with the plan.
	Add(d Draft) proto.Plan
	// Offer is Add for a plan that no request waits for: the glasses get it as an
	// event, and once more when they reconnect.
	Offer(d Draft) proto.Plan
}

// Projects are the folders in which agents may work.
type Projects interface {
	List(ctx context.Context) ([]proto.Project, error)
	// Match returns the projects a spoken phrase may mean, best first, and the
	// phrase without the project's name. sure is true when the first one is
	// clearly meant.
	Match(ctx context.Context, spoken string) (found []proto.Project, rest string, sure bool, err error)
}

// Tasks runs agents on the owner's projects.
type Tasks interface {
	Start(ctx context.Context, start proto.TaskStart) (taskID string, err error)
	Follow(ctx context.Context, follow proto.TaskFollow) error
	Answer(ctx context.Context, answer proto.TaskAnswer) error
	Cancel(ctx context.Context, taskID string) error
	List(ctx context.Context) ([]proto.Task, error)
	Detail(ctx context.Context, taskID string) (proto.TaskDetail, error)
	Agents(ctx context.Context) []proto.AgentStatus
}

// Quick asks a model for one short answer, without tools or memory.
type Quick interface {
	Quick(ctx context.Context, system, prompt string) (string, error)
}

// Assistant is the conversation in the chat screen.
type Assistant interface {
	Quick
	// Ask adds the owner's message to the chat and answers in the background. The
	// question may be about the screen in Where(ctx).
	Ask(ctx context.Context, text string) (messageID string, err error)
}

// Calendar is what other parts may do with the owner's calendar.
type Calendar interface {
	Events(ctx context.Context, from, to time.Time) ([]proto.Event, error)
	// PlanCreate prepares a new event for confirmation.
	PlanCreate(ctx context.Context, event proto.Event) (Draft, error)
}

// Alerts shows a pop-up on the glasses even when the app is closed.
type Alerts interface {
	// Raise replaces an earlier alert with the same topic. An empty title and body
	// take back one that still waits, for example after its question was answered.
	// An alert lives for half an hour.
	Raise(ctx context.Context, topic, title, body string) error
}

// Locator returns the last known position of the phone, if it is recent.
type Locator interface {
	Location(ctx context.Context, maxAge time.Duration) (proto.Location, bool)
}

// Keeper stores what the owner wants to remember.
type Keeper interface {
	AddNote(ctx context.Context, text string) (proto.Receipt, error)
	AddReminder(ctx context.Context, text string, due *time.Time) (proto.Receipt, error)
}

// Conversation receives the sound of listening mode.
type Conversation interface {
	Audio(frame proto.AudioFrame)
}
