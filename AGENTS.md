# Working on VEQRI

Read [architecture](docs/ARCHITECTURE.md) and [protocol](docs/PROTOCOL.md) first.

- The code is plain Go, one module, no generated code. Prefer the standard
  library, then what `go.mod` already has.
- Keep it small. Write the direct version; no options, layers or interfaces that
  nothing uses yet. Shared interfaces go in `internal/core` only.
- Comments say why, not what. Names carry the rest.
- Text for the owner is short, calm and says what to do next. Write Russian and
  English side by side with `core.Text`.
- Errors that a client may see are `*proto.Error`. Wrap others with context and
  log them without the owner's texts, tokens or commands.
- Every goroutine ends with its context. Every child process gets its own process
  group and is killed with it.
- Tests check behaviour that can break: repeats, cancellation, lost connections,
  restarts, bad input. Use a fake clock (`testing/synctest`), not sleeps.
- `make check` before a commit; `make race` when goroutines changed; `make live`
  when an agent adapter changed.
- This repository is public. Use invented names, paths and events in tests,
  examples and commit messages.
