# VEQRI link protocol, version 2

One WebSocket carries everything between the core and its clients: the glasses
app, the phone companion and the local console. The Go types in `internal/proto`
are the source of truth. `protocol/fixtures/*.json` holds one example of every
message; core tests write them, client tests decode them.

## Connection

`GET /v1/link`, WebSocket, subprotocol `veqri.v2`.

- Browsers cannot set headers, so they also offer `veqri.auth.<device token>`.
  Native clients send `Authorization: Bearer <device token>`. Tokens never
  appear in a URL.
- The core accepts the upgrade and then checks the token, so a browser can tell
  the reasons apart. Close codes: `4401` token unknown, `4403` device revoked,
  `4409` replaced by a newer connection of the same device, `4426` protocol
  version not supported.
- Either side pings every 20 s. No traffic for 45 s means the link is dead. A page
  in a browser cannot see pings: it repeats `topics.watch` with its topics, which
  is answered `{}` and pushes nothing when the set is the same.
- Limits: a frame of 1 MiB, 64 topics, request ids of 64 characters, 64 requests at
  a time and 30 a second with bursts of 120, audio not counted. More is `busy`.
  A client that says no hello within 10 s is closed.

### Text frames

```ts
type Request  = { id: string; op: string; body?: object }          // either direction
type Response = { re: string; ok: true;  body?: object }
              | { re: string; ok: false; error: { code: string; message: string } }
type TopicPush = { topic: string; rev: number; body: object }       // core → client
type EventPush = { event: string; body: object }                    // core → client, not replayed
```

- `id` is a UUID chosen by the caller. For operations that change something the
  core stores the response under that id for 7 days: sending the same id again
  returns the stored response and does nothing else. The same id with another op
  or body is `conflict`.
- `message` is short, in the client's language, and safe to show.
- Error codes: `bad_request`, `not_found`, `conflict`, `unavailable`,
  `phone_offline`, `busy`, `expired`, `denied`, `internal`.

### Topics

A topic push always carries the whole current value. There are no deltas and
nothing to replay: after a reconnect the client says hello, names its topics and
gets their current values. `rev` grows within one core run; a client drops a push
whose `rev` is not newer. The core merges bursts (at most ~8 pushes a second per
topic).

### Binary frames (client → core, audio)

| Offset | Size | Field |
|---|---|---|
| 0 | 1 | frame version, `1` |
| 1 | 1 | speaker: `0` unknown, `1` the wearer, `2` somebody else |
| 2 | 2 | stream number, little endian |
| 4 | 4 | sequence number from 0, little endian |
| 8 | … | PCM, signed 16-bit little endian, mono, 16 kHz |

## Pairing

`POST /v1/pair` with `{ code, name, role }` where role is `glasses` or `phone`.
The code is 8 digits, single use, valid for 10 minutes, created with
`veqri pair` or in the console. The answer is `{ deviceId, token, origin }`. An
address that brings five wrong codes within a minute has to wait for up to a
minute; others can go on pairing. A failure is
`{ error: { code, message } }` with status 400 (not a code), 403 (wrong or used
code), 429 (locked) or 500.

The console shows the code also as a QR with the link
`veqri://pair?code=<8 digits>&origin=<origin of the core>`.

## Hello

`hello { protocol: 2, role, app, lang: "ru"|"en", tz, topics: string[] }` must be
the first request. The answer is `{ server, instance, now, protocol }`; the
watched topics follow. `topics.watch { topics }` replaces the set.

## Topics

```ts
type Lang = 'ru' | 'en'
type AgentId = 'codex' | 'claude'

// "settings"
type Settings = {
  lang: Lang
  speech: 'auto' | 'ru' | 'en'      // dictation language
  countdown: number                 // seconds before an automatic hand-over, 0..10
  brain: 'auto' | 'claude' | 'codex'
  translateTo: Lang
  hints: boolean                    // gesture legend in the last line
}

// "modules": launcher entries in display order
type Modules = { modules: ModuleInfo[] }
type ModuleInfo = {
  id: string; title: string
  screen: 'agents' | 'calendar' | 'chat' | 'listen' | 'view'
  glance?: string                   // a few words shown next to the title
  badge?: number                    // how many things need attention
}

// "now": what the home screen shows above the launcher
type Now = {
  next?: Event                      // current or next event in the coming 24 h
  weather?: { temp: number; text: string; later?: string; at: string }
  phone?: { online: boolean; battery?: number; charging?: boolean }
  attention: Attention[]            // most urgent first
}
type Attention = { id: string; text: string; open: Link }
type Link = { screen: ModuleInfo['screen'] | 'home'; id?: string }   // id: task, event or view path

// "projects"
type Projects = {
  projects: { id: string; name: string; aliases: string[]; lastUsed?: string }[]
  agents: { id: AgentId; label: string; ready: boolean; problem?: string }[]
}

// "tasks": running and waiting first, then the 20 most recent
type Tasks = { tasks: Task[] }
type TaskState = 'queued' | 'running' | 'waiting' | 'done' | 'failed' | 'cancelled' | 'interrupted'
type Task = {
  id: string; agent: AgentId; projectId: string; project: string
  title: string; state: TaskState
  activity?: string                 // what it is doing right now, one line
  createdAt: string; updatedAt: string; endedAt?: string
}

// "task:<id>"
type TaskDetail = Task & {
  log: { seq: number; at: string; kind: LogKind; text: string }[]   // last 60
  request?: AgentRequest            // the oldest unanswered one
  waitingRequests: number
  result?: string                   // first 4000 characters
  resultLength?: number             // read the rest with tasks.result
  error?: string
}
type LogKind = 'you' | 'agent' | 'command' | 'edit' | 'read' | 'search' | 'plan' | 'note'
type AgentRequest = {
  id: string; taskId: string
  kind: 'command' | 'edit' | 'network' | 'question' | 'other'
  title: string                     // "Запустить команду"
  detail: string                    // the exact command, path or question
  reason?: string
  risky: boolean                    // shown with a second confirmation
  choices: { key: string; label: string; allows: boolean }[]
  questions?: { id: string; text: string; options: { key: string; label: string }[]; free: boolean; multi: boolean }[]
  createdAt: string
}

// "agenda": from the start of today, 21 days
type Agenda = { events: Event[]; syncedAt?: string; source: 'google' | 'phone' | 'none'; problem?: string }
type Event = {
  id: string; title: string; start: string; end: string; allDay: boolean   // all day: from midnight to the midnight after the last day
  place?: string; join?: string; notes?: string; calendar?: string; people?: string[]
  leaveAt?: string
  canEdit: boolean
}

// "chat"
type Chat = { id: string; busy: boolean; messages: ChatMessage[]; brain: AgentId }
type ChatMessage = {
  id: string; role: 'you' | 'assistant'; text: string
  state: 'streaming' | 'done' | 'stopped' | 'failed'; at: string
  note?: string                     // what it is doing, "ищу в интернете"; when it failed, why
}

// "listen": the only conversation the core keeps; the next start deletes it
type Listen = {
  active: boolean; id?: string; startedAt?: string; translate: boolean
  captions: { id: string; who: 'you' | 'other' | 'unknown'; text: string; translation?: string; final: boolean }[]  // last 30
  hint?: { id: string; kind: 'reply' | 'fact' | 'question'; text: string }
  summary?: { text: string; agreements: string[]; followUps: { id: string; text: string; kind: 'task' | 'event' | 'reminder' | 'note'; done: boolean }[] }
  busy?: string                     // "готовлю итог", or why there are no captions
}

// "view:<path>": a screen described by the core, see below
```

## Views: screens described by the core

A capability that needs no special screen describes itself as a view. The glasses
shell and the phone page render any view, so a new module needs no client change.

```ts
type View = {
  path: string                      // "notes", "notes/6f1c…", "maps"
  title: string
  status?: string                   // right side of the header
  body?: string                     // paged text
  rows?: Row[]
  actions?: Action[]                // apply to the whole view
  talk?: string                     // what holding to talk does here: "скажите новую заметку"
  image?: { width: number; height: number; png: string }     // base64, at most 288 × 144, 16 greys
  needs?: ('location')[]            // the shell streams these while the view is open or active
  empty?: string
}
type Row = {
  id: string; lead?: string         // short left column, for example a time
  title: string; meta?: string      // short right column
  open?: string                     // path of the view a tap opens
  actions?: Action[]
}
type Action = { id: string; label: string; confirm?: boolean }
```

- `view.act { path, action, row? }` → `Outcome`.
- `view.signal { path, location: { lat, lon, accuracy?, heading?, speed?, at } }`

A client can open the way to a place by itself: `maps/to/<place>` on foot,
`maps/bike/<place>`, `maps/car/<place>`, where the place is a name, an address,
`home` or `work`.

```ts
type Outcome = { receipt?: Receipt; open?: string; plan?: Plan }
type Receipt = { title: string; detail?: string; open?: Link }
```

## Voice

1. `speech.open { stream, purpose, context }`, purpose `command`, `chat` or
   `listen`; context `{ screen, taskId?, requestId?, projectId?, agent?, eventId?, path?, row? }`
   describes where the wearer is, fixed before the microphone opens.
2. Audio frames, sent after the answer to `speech.open`; the client buffers what it
   recorded meanwhile. `speech.partial { stream, text }` events arrive while speaking.
3. `speech.close { stream, frames, cancel? }`. `frames` is how many were sent.
   `cancel` drops the recording, also when it was closed before and is still being
   recognised. The answer is `{ text, plan?, open?, receipt? }` or error `bad_request`
   with a message such as "Ничего не расслышал".

`speech.open` fails with `unavailable` when speech cannot be recognised at all. When
`speech.close` fails with `unavailable`, the recording is still good: the client
opens the same stream again, sends every frame and closes, also with the same
request id. Closing a `listen` stream ends the stream and not the conversation.

If the link drops while recording, the client keeps the audio, reconnects,
repeats `speech.open` with the same stream number, sends every frame again and
closes. The core ignores sequence numbers it already has. At most 180 s per
command; `listen` has no limit and is closed by `listen.stop`.

What a spoken command becomes:

| Heard | Result |
|---|---|
| Begins with an agent name ("Клод, …", "Codex, …") | plan that starts a task; "Клод, стоп" is a plan that stops its running one |
| On a task screen, also with the name of its own agent | plan that continues this task, or answers its question. "Allow" and "deny" answer an approval at once and return a receipt. When the agent asked several questions, only `text` comes back, and the client fills in the answer |
| On the agents screen with a project chosen | plan that starts a task there |
| On a view that declares `talk` | that module handles it, or the assistant does |
| The name of a screen ("Открой календарь", "Домой") | `open` |
| Anything else | the assistant answers in `chat`; its tools may return a plan |

`voice.text { text, purpose, context }` runs the same path for typed text.

### Plans

A plan is something the core is ready to do but has not done.

```ts
type Plan = {
  id: string
  title: string                     // "Claude → lighthouse"
  text: string                      // the full dictated text or message, always shown
  detail?: string                   // date and guests, recipient…
  confirm: 'auto' | 'tap'           // auto: runs after `countdown` seconds unless held
  countdown: number
  choices?: { id: string; label: string }[]     // other targets, a swipe changes them
  choice?: string
  risky?: boolean
}
```

`plan.run { id, choice? }` → `Outcome`. `plan.drop { id }`. The countdown runs on
the client; the core never runs a plan by itself. A plan expires after 10 minutes.
`expired` means that it surely never ran, so a client may offer the same words again.
A plan that may have run before a restart of the core answers `internal` instead.
Only a task that the wearer starts or continues in their own words may use `auto`.
Messages to people, calendar changes and whatever the assistant prepares always use
`tap`.

### Events

An event is sent once to the clients that are connected.

| Event | Body | Meaning |
|---|---|---|
| `speech.partial` | `{ stream, text }` | what is recognised so far, to the device that speaks |
| `plan` | `{ plan }` | the assistant prepared a plan. It comes again after a reconnect while it waits, with the same id |
| `open` | `Link` | the assistant shows a screen |

## Operations

| Op | Body → answer |
|---|---|
| `settings.set` | `Partial<Settings>` → `Settings` |
| `tasks.start` | `{ agent, projectId, text }` → `{ taskId }` |
| `tasks.follow` | `{ taskId, text }` → `{ taskId }` |
| `tasks.answer` | `{ requestId, choice, answers? }` → `{}`; `expired` if it was already answered. The choice `answer` needs an answer to every question: `{ id, options?, text? }[]` |
| `tasks.cancel` | `{ taskId }` → `{}` |
| `tasks.dismiss` | `{ taskId }` → `{}`: takes an ended task off the list and the home screen until it goes on; `busy` while it is active |
| `tasks.result` | `{ taskId, offset }` → `{ text, next? }`, pages of up to 16 KB. `offset`, `next` and `resultLength` count Unicode characters, not UTF-16 units; the next page begins at `next` |
| `chat.send` | `{ text }` → `{ messageId }` |
| `chat.stop`, `chat.new` | `{}` → `{}` |
| `listen.start` | `{ translate? }` → `{ id }`, then `speech.open` with purpose `listen`. During a conversation it returns the same id and can change `translate` |
| `listen.ask` | `{}` → `{}`: give a hint now |
| `listen.stop` | `{}` → `{}`; the summary appears in the topic. Once more after a failed summary tries again |
| `listen.close` | `{}` → `{}`: forget the conversation |
| `listen.follow` | `{ id }` → `Outcome`: turn a follow-up into a task, event, reminder or note |
| `agenda.refresh` | `{}` → `{}` |
| `agenda.act` | `{ eventId, action: 'late' \| 'route' \| 'delete' }` → `Outcome` |

## Phone companion

The companion uses the same link with role `phone`.

Companion → core, as requests: `phone.state { battery, charging, media?, volume?, permissions }`,
`phone.notifications { items }` (whole list), `phone.calendar { from, to, events }`
(whole window, `from` and `to` are dates such as `2026-12-22`; used when the Google
connector is not available), `phone.location { lat, lon, accuracy, at }`.

Core → companion, as requests: `phone.reply { key, text }`, `phone.dismiss { key }`,
`phone.media { action: 'play'|'pause'|'next'|'previous' }`, `phone.volume { delta }`,
`phone.ring { on }`, `phone.track { on, every }` (send `phone.location` every
`every` seconds until told to stop), `phone.event.create { event }` → `{ id }`,
`phone.event.update { event }`, `phone.event.delete { id }`. The `people` of an
event are for reading: the phone invites nobody. `delta` is a number of presses of
the volume key, negative for quieter; `volume` in `phone.state` is a percentage.

An error with the code `internal` means that the phone does not know whether it
worked. Any other code means that nothing happened, and its message is shown.

```ts
type PhoneNotification = {
  key: string; app: string; package: string; title: string; text: string
  at: string; canReply: boolean; person?: string
}
type Media = { app: string; title: string; artist?: string; playing: boolean }
```

## HTTP

| Path | Use |
|---|---|
| `GET /healthz` | `{ ok, version }`, no details |
| `POST /v1/pair` | pairing |
| `POST /v1/widget` | `{ key }` → `{ next, waiting, weather, later, updated }`, texts of up to 512 bytes for the Even dashboard widget; empty when there is nothing to say. The key is read-only, `veqri widget` prints it |
| `POST /v1/notify` | `{ receivedIds }` → `{ notification? }`, the pop-up queue of the Even App. It answers a phone whose `X-EvenHub-Recipient-Id` has come with a right widget key |
| `/`, `/console/*` | local console, loopback only |
| `/mcp` | tools for the assistant, loopback only, per-run token |

CORS: any origin may call `/v1/pair` and open `/v1/link`; both need a secret in the
request, and cookies are never used there. `/v1/widget` and `/v1/notify` are called
by the native Even App. The console and `/mcp` accept only a loopback peer with a
loopback `Host`.
