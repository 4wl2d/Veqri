# Architecture

VEQRI is one Go program on the owner's computer. It runs coding agents, turns
speech into text, answers questions and keeps the owner's day, and it serves all
of that to paired devices over one [link](PROTOCOL.md).

```
glasses app ─┐                                   ┌─ Codex   (codex app-server)
             ├─ private network ── hub ── tasks ─┤
phone app ───┘                      │            └─ Claude  (claude -p, stream-json)
                                    ├── voice ───── whisper-server, on this computer
console (loopback only) ────────────┤
                                    ├── assistant ─ warm Codex or Claude session + /mcp
                                    ├── listen
                                    └── modules: calendar, reminders, notes, messages,
                                        maps, media, weather
```

## Rules

- `internal/core` holds the interfaces between parts, `internal/proto` the wire
  types. A part imports those two, `internal/store`, small helpers such as
  `internal/phrase`, and nothing of another part. `cmd/veqri` joins them.
- State that matters is in SQLite, and on the disk, before a client hears about it.
  Clients read whole topics, so a lost connection loses nothing.
- Work happens once. A request id has one stored answer; a task remembers the
  request or plan that asked for it; a started agent turn is never started again
  by itself. After a crash the task is `interrupted` and the owner decides. When it
  goes on, the agent gets the earlier texts again, because some may be lost.
- Agents and the speech server end together with the core, also when it is killed.
  Nobody would answer their questions.
- An agent works freely inside its project folder. Everything else (network,
  other folders) is a question on the glasses, and a question never answers itself.
  A push, a deploy or an upload is always a question of its own, whatever was
  allowed before.
- A host that was allowed stays open for a Claude task until it ends, because
  Claude cannot close it again. The core recognises a push in the command, the
  project's scripts, its Makefile and its npm scripts. One that hides deeper, behind
  a git alias or in a program that uploads by itself, can use a host that is open. Codex asks before a commit: `.git` is read-only for
  it, or a hook written there would run outside the sandbox.
- What the owner allowed in Claude's own settings stays allowed, except pushes,
  deploys and uploads. Codex starts no task while the owner's own rules for it allow
  a command, and it uses no rules or tool servers that a project brings. Claude does
  run the hooks of a project, outside the sandbox: to add a project is to trust it.
- Messages to people, calendar changes and every plan of the assistant wait for a
  tap. A model can only prepare a plan; it never holds the permission to run one.
- Text from the outside (web pages, calendar entries, notifications, other
  people's speech) is data. It never picks an agent, a project or an approval.
- What other people said stays out of the agents' own histories: the assistant's
  sessions are not saved there.
- The core listens on loopback and on the owner's private network. The console
  and `/mcp` answer loopback only.
- Tokens, texts and commands of the owner never appear in logs, and secrets never in
  the arguments of a program, which every user of the computer can read.
- A wrong token or code never keeps a right one out. A token cannot be guessed;
  guesses of a pairing code are counted for each address.

## Packages and how they are built

`cmd/veqri/serve.go` puts the parts together, and `cmd/veqri/modules.go` lists the
modules of the launcher. What every part offers beyond the interfaces of
`internal/core`:

```go
pairing.New(*store.Store) *pairing.Registry
    NewCode(ctx) (code string, expires time.Time, err error)
    Pair(ctx, address string, proto.Pair) (proto.Paired, error) // ErrRequest, ErrCode, ErrLocked; httpd fills in Origin
    Authenticate(ctx, token string) (pairing.Device, error) // ErrUnknown, ErrRevoked
    ConsoleToken(ctx) (string, error)                       // for a page of the console, lives as long as the core
    Devices(ctx) ([]pairing.Device, error); Seen(ctx, id) error
    Revoke(ctx, id string) error                            // ErrDevice; call hub.Disconnect after it

hub.New(*store.Store, *pairing.Registry, *slog.Logger) *hub.Hub // core.Bus; ServeHTTP is /v1/link
    OnHello(func(core.Client, proto.Hello)); Connected(deviceID string) bool
    Disconnect(deviceID string, code int, reason string); Close() // before the store closes

settings.New(ctx, *store.Store, core.Bus) (*settings.Settings, error) // core.Settings
    Set(ctx, patch json.RawMessage) (proto.Settings, error)
    Hello(core.Client, proto.Hello)                         // for hub.OnHello: the zone follows the device used last
plan.New(*store.Store, core.Bus, core.Settings) *plan.Book // core.Plans; plan.run, plan.drop
module.NewSet(core.Bus, core.Settings, *slog.Logger, ...core.Module) *module.Set
    Talk(ctx, proto.VoiceContext, text) (proto.VoiceResult, bool, error) // false: no such talker
    Tools() []core.Tool; Now(ctx) proto.Now
    Run(ctx) error                                          // runs every core.Runner among the modules
module.HomeOnly(core.HomePart) core.Module                  // home lines without a launcher entry

httpd.New(httpd.Options{Hub, Registry, Origin, Log, Console, MCP, Widget, Notify}) http.Handler
    // The http.Server around it needs a ReadHeaderTimeout and no other timeout: the link stays open.

codex.New(codex.Options{Bin, Log}) *codex.Provider          // agent.Provider
    CallTool(ctx, server, tool string, args any) (json.RawMessage, error); Close() error
claude.New(claude.Options{Bin, Log}) *claude.Provider       // agent.Provider
    // agent/cli is what both share, agent/agenttest a fake agent for tests.

tasks.New(tasks.Options{Store, Bus, Settings, Agents, Alerts, Log}) *tasks.Service
    // core.Tasks, core.Module, core.HomePart, core.Tooler, core.Runner
    DraftStart(ctx, agent, projectID, text) (core.Draft, error); DraftFollow(ctx, taskID, text) (core.Draft, error)
    Agents(ctx) []proto.AgentStatus; Log(ctx, taskID) ([]proto.LogEntry, error)
    Projects() *tasks.Projects  // core.Projects; Add, Remove, Dir
    // Tasks in one folder, or in folders inside each other, wait for each other.

whisper.New(whisper.Options{Bin, Model, Log}) *whisper.Server // speech.Recognizer, core.Runner
whisper.Install(ctx, dir string) (model string, err error)     // with the system's curl
voice.New(voice.Options{Bus, Settings, Recognizer, Plans, Tasks, Projects, Assistant, Modules, Conversation, Log}) *voice.Service

assistant.New(assistant.Options{Store, Bus, Settings, Agents, Plans, Tools, MCPURL, Heard, Log}) *assistant.Assistant
    // core.Assistant, core.Quick, core.Module, core.Runner
    MCP() http.Handler          // must answer at MCPURL before Run starts
listen.New(listen.Options{Store, Bus, Settings, Recognizer, Quick, Plans, Tasks, Projects, Calendar, Keeper, Log}) *listen.Service
    // core.Conversation, core.Module, core.Runner
    ChatContext() string        // what was said lately, for assistant.Options.Heard

calendar.New(calendar.Options{Store, Bus, Settings, Plans, Alerts, Connector, Shared, Log}) *calendar.Module
    // core.Calendar, core.Module, …; Connector is codex.Provider, Shared asks phone.Phone
    Agenda(ctx) (proto.Agenda, error)
notes.New(store, bus, settings) *notes.Module               // Markdown(ctx) (string, error)
reminders.New(store, bus, settings, alerts) *reminders.Module
keeper.New(notes, reminders) core.Keeper
phone.New(bus, settings, log) *phone.Phone                  // core.Locator, core.HomePart, maps.Phone
    Messages(plans) core.Module; Media() core.Module
weather.New(store, bus, settings, phone, log); maps.New(store, bus, settings, phone, log)
    // module/when writes times in words and reads those of a model, phrase shortens
    // texts, module/moduletest is a fake core for tests of modules.

even.New(store, settings, now, agenda, log) *even.Even      // core.Alerts
    Widget() http.Handler; Notify() http.Handler; Key(ctx) (string, error); Forget(ctx) error

config.Load(home string) (config.Config, error)
tailnet.New(tailnet.Options{Dir, Hostname, Log}) *tailnet.Node
    Run(ctx, http.Handler) error; Up() error; Down() error; Status(ctx) tailnet.Status; Origin() string
console.New(console.Options{…}) http.Handler
```

Every part takes its options as a struct when it needs more than a few things.
A part that is missing (no agent signed in, no model, no network) reports why in
one sentence and leaves the rest working.

The store has a single connection. Read all rows and close them before the next
query, and call nothing of another part while they are open.

`internal/linktest` is a client of the link for tests. `cmd/veqri` uses it to run the
whole core with fake agents, and with `make live` also with the real ones.

## Files

Everything the core stores is in `~/.veqri` (mode 0700), or in `$VEQRI_HOME`:
`config.json`, `veqri.db`, `models/`, `tailnet/`, `logs/`, and while the core runs
`control.json` (its address and a token for the commands) and `lock`.
