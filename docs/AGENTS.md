# Agent runtime

## Registry

Each registered agent declares identity, description, capabilities, accepted task types, input/output schema, tool scopes, trust, cost/latency metadata, concurrency, health, execution mode, cancellation, and streaming support.

Checked-in built-ins are deterministic local implementations for general dialog, planning, coding, research, automation, testing, and synthesis. They validate orchestration offline and label their result `simulated`. Select a registered ID through the API, `veqri ask --agents`, a project default, or a command preset.

The singular `VEQRI_REMOTE_AGENT_*` and `VEQRI_STDIO_AGENT_*` settings retain the one-remote/one-subprocess setup. For several adapters, use strict JSON profile arrays:

```sh
VEQRI_REMOTE_AGENTS_JSON='[{"id":"app.grok","endpoint":"https://adapter.example/v1/run","token_ref":"keychain:veqri/agents/grok"}]'
VEQRI_STDIO_AGENTS_JSON='[{"id":"app.cursor","command":"/absolute/path/to/veqri-cursor-adapter","args":["--jsonl"]}]'
```

Remote profiles require an authenticated HTTPS endpoint that implements the Veqri agent request/result protocol; plain HTTP is accepted only for an explicit loopback endpoint. Stdio profiles require one executable that implements the bounded Veqri JSON-lines protocol; they do not accept shell command strings. IDs must be unique across singular and array settings. A vendor desktop application being installed does not make it an agent: Grok, Cursor, or another app needs a Veqri-compatible remote or stdio bridge.

## Native Codex adapter

When the Core process finds a `codex` executable in its `PATH`, it registers `app.codex` automatically unless an explicit configured adapter already owns that ID. The adapter uses the Codex CLI's existing local authentication and invokes non-interactive `codex exec` with an ephemeral session, the `workspace-write` sandbox, and the selected project's canonical directory. It never enables the dangerous sandbox/approval bypass.

Project and preset skill IDs are appended to the Codex request as explicit `$skill-id` mentions. A configured preset can therefore bind a phrase such as `используй Codex для Veqri` to `app.codex`, a project, and one or more installed Codex skills. Skill availability is still determined by the Codex installation; Veqri does not install or emulate a missing skill.

The Core service account must be able to find and authenticate the CLI. `app.codex` is absent when the binary is unavailable, and a preset that targets an unregistered or kill-switched agent fails closed.

`app.codex` carries the explicit `agent.codex.workspace_write` scope. Its registration only advertises availability: a paired device cannot select that write-capable agent ad hoc. The owner may run it directly with the administrator credential, or authorize device/voice use by saving a project or command preset that selects it. Codex operations remain one audited agent boundary; Veqri cannot audit each internal Codex tool call separately.

## Projects and command presets

Create projects and reusable commands on the primary device in the desktop **Projects & commands** screen (`#/routing`). A project stores:

- one canonical local `root_path` inside `VEQRI_WORKSPACES`;
- optional spoken/text aliases;
- default agent and skill IDs;
- an optional prompt prefix.

A command preset stores one or more phrases, an optional project, agent and skill overrides, and a prompt template. `{{prompt}}` is required; `{{project}}`, `{{workspace}}`, and `{{skills}}` are also supported. A preset may omit the project for an app- or skill-only command.

Phrase routing is deliberately deterministic. Core normalizes case, Unicode compatibility forms, punctuation, and repeated separators, then matches only a configured phrase at the start of trusted local text. It chooses the longest matching prefix, removes that prefix and one delimiter, and requires a remaining user prompt. It does not use fuzzy or model-based intent detection. Messages from untrusted connectors cannot select a project, preset, or agent through embedded text.

Resolution precedence is explicit agent IDs, then preset agents, then project defaults, then `builtin.general`. Skills from the project and preset are combined without duplicates. The preset template is rendered before the project prompt prefix is applied. Core saves the resolved project/preset versions, agent and skill IDs, rendered prompt, and working directory with the task so later configuration edits do not change queued work.

The CLI can bypass phrase matching with durable IDs:

```sh
veqri ask --project PROJECT_ID --preset PRESET_ID --wait "Fix the Android pairing flow"
```

`--agents` remains the highest-priority agent override. An explicitly selected preset and project must be compatible.

Android typed messages and final voice transcripts both enter this same Core resolver. The checked-in acoustic STT/WebRTC path is still simulated, so a final transcript can exercise routing while live microphone-to-text transport requires a production media/STT adapter.

## Task graphs

A request to several agents creates one synthesizer root and independent child nodes. Dependency-aware workers claim children in parallel. Terminal failed/cancelled/timed-out children unblock synthesis so the root can report partial completion. The synthesizer preserves successes, failures, artifacts, and uncertainty in detailed text, then produces a concise spoken summary.

Tasks use optimistic versions and explicit transitions. Cancellation propagates through contexts. Timeouts become `TIMED_OUT`. Transient retry is bounded for safe agents; shell tasks have zero automatic retries. A remote/untrusted agent can request a scope but cannot grant it.

## Adapter rules

- Built-in/local model: no network context transfer.
- Stdio/subprocess: one structured executable and JSON framing; no shell string.
- HTTP/gRPC: authenticate endpoints, bound messages/time, minimize context, retain correlation.
- MCP: optional bridge; tool calls still pass Veqri policy rather than inheriting server authority.
- Human step: represented as an expiring approval task state.

Remote output is potentially prompt-injected data. It cannot be reclassified as trusted merely because transport authentication succeeded.
