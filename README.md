<p align="center">
  <img src="./docs/assets/veqri-cover.svg" width="100%" alt="Veqri: Voice Event Queue Relay Intelligence, a local-first AI orchestrator">
</p>

<h1 align="center">VEQRI</h1>

<p align="center">
  An assistant for Even G2 smart glasses that lives on your own computer.
</p>

<p align="center">
  <a href="https://github.com/4wl2d/Veqri/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/4wl2d/Veqri/actions/workflows/ci.yml/badge.svg"></a>
  <a href="./LICENSE"><img alt="License: AGPL-3.0" src="https://img.shields.io/badge/license-AGPL--3.0-A42E2B?style=flat-square"></a>
</p>

VEQRI is one Go program for one person. It runs on your Mac and turns what you say
to the glasses into work:

- **Agents.** Hold, say what to do, release. Codex or Claude does it in your
  project folder, and the glasses show what is going on. When the agent wants to do
  something outside the folder, you see the command and decide.
- **Chat.** Questions with answers short enough for the glasses.
- **Conversation.** Captions of what is said around you, a translation, and a
  summary with the tasks and dates that came up.
- **Your day.** Calendar, reminders, notes, phone notifications, maps, music and
  weather.

Speech is recognised on the computer by
[whisper.cpp](https://github.com/ggml-org/whisper.cpp). Codex and Claude work with
the subscriptions you are already signed in to. There is no VEQRI account or cloud.

The interface is in Russian and English.

> [!NOTE]
> This repository holds the core. The glasses app and the Android companion are
> separate programs that speak its [protocol](docs/PROTOCOL.md). They are not
> published yet, so today the core is mostly useful together with a client of your
> own.

## What you need

- A Mac that stays on. The core also builds and runs on Linux, but there you have to
  start it yourself.
- Go, in the version that [go.mod](go.mod) names.
- [Codex](https://developers.openai.com/codex/cli) or
  [Claude Code](https://code.claude.com/docs/en/setup), signed in. Either one is
  enough.
- `brew install whisper-cpp` for speech.
- A free [Tailscale](https://tailscale.com) account, so that the phone and the
  glasses reach the computer from anywhere. The phone needs the Tailscale app.

## First run

```sh
git clone https://github.com/4wl2d/Veqri.git
cd Veqri
make build                      # bin/veqri
./bin/veqri install             # start now and at every login
./bin/veqri model install       # the speech model, 574 MB
./bin/veqri doctor              # what is ready and what is missing
```

`install` keeps the path of the program, so leave it where it is or install again
after moving it. `veqri serve` runs the core in a terminal instead.

### Private network

```sh
./bin/veqri tailnet up
```

This prints a link. Open it and add the computer to your Tailscale network, then
turn on MagicDNS and HTTPS certificates if the command asks for it. The core joins as
a device of its own called `veqri` and gets the address
`https://veqri.<your network>.ts.net`, which only your devices can open. Turn off key
expiry for it in the Tailscale console, or it will need a new sign-in after some
months.

With HTTPS certificates on, that name appears in the public certificate logs. The
address cannot be opened from outside.

### Devices

```sh
./bin/veqri pair
```

Type the code and the address into the glasses app or the phone companion. A code
works once, for ten minutes.

The Even App shows a small widget and pop-ups while the glasses app is closed. They
need a key when the glasses app is packed; `veqri widget` prints it, and
`veqri widget --new` makes another one.

### Projects

```sh
./bin/veqri project add ~/work/lighthouse --alias "the lamp"
./bin/veqri task "explain how the lamp is switched" --project lighthouse
```

Agents work only in folders that you add. Add only projects that you trust: Claude
runs the hooks that a project brings in `.claude/settings.json`. Aliases are what you
call the project aloud.

### Console

`veqri console` opens a page on this computer with everything in one place: what
works, tasks with their full log, projects, devices, settings, and an export of your
notes.

## Security

Read this before you add a project.

- **Agents run as you.** Inside a project folder an agent changes files and runs
  commands without asking. It asks before it uses the network or touches other folders.
  Codex also asks before a commit, and Claude before a command with shell variables. A
  host that you allow stays open for a Claude task until the task ends, but every push,
  deploy and upload is a question of its own. These questions protect you from an
  agent's mistakes. They are not a wall against malicious code: a build script in the
  project has the rights that you have.
- **Two addresses.** The core listens on `127.0.0.1` and, when you turn it on, on your
  Tailscale network. It never uses Tailscale Funnel. The console and the assistant's
  tools answer only on this computer.
- **Devices** get access with a single-use code, and you can disconnect any of them in
  the console. Only a hash of a device's token is stored. The widget has a key of its
  own: when a phone is lost, also run `veqri widget --new`, pack the glasses app again
  and take the phone out of your Tailscale network.
- **Messages, calendar changes** and tasks that the assistant prepares need your tap. A
  model can prepare them and cannot start them.
- **What leaves the computer.** What you ask an agent or the assistant goes to the
  provider of that agent, and so does the text of a conversation when you ask for a
  translation or a summary. Weather comes from
  [Open-Meteo](https://open-meteo.com), places from
  [Photon](https://photon.komoot.io), and routes from
  [OpenStreetMap's servers](https://routing.openstreetmap.de), so these see the places
  you ask about. Recordings stay on the computer and are not kept.
- **Files** are in `~/.veqri`, readable only by you and not encrypted by VEQRI. Use
  FileVault. The log holds no tokens and none of your texts.

To report a vulnerability, open an issue without the details and ask for a private
way to send them.

## Limits

- One owner and one computer. There are no accounts and no roles.
- The computer has to be awake. The installed core keeps a Mac from sleeping while it
  is plugged in. On battery a laptop sleeps as usual, and after a restart FileVault
  waits for your password before anything starts.
- Agents can only do what your subscriptions allow, with their limits.
- Speech is recognised in Russian and English.
- Windows is not supported.

## Files and commands

`veqri` without arguments lists the commands. Everything the core stores is in
`~/.veqri`; copy that folder while the core is stopped to back it up.
`~/.veqri/config.json` is optional:

```json
{
  "listen": "127.0.0.1:7420",
  "hostname": "veqri",
  "codex": "/absolute/path/to/codex",
  "claude": "/absolute/path/to/claude",
  "whisper": "/absolute/path/to/whisper-server",
  "model": "/absolute/path/to/a/whisper.cpp/model.bin"
}
```

To remove VEQRI, run `veqri uninstall`, delete `~/.veqri`, and remove the device
`veqri` in the Tailscale console.

## Development

`make check` checks the formatting, vets and tests; `make race` looks for data races. Start with the
[architecture](docs/ARCHITECTURE.md) and the [protocol](docs/PROTOCOL.md), and with
[CONTRIBUTING.md](CONTRIBUTING.md) if you want to send a change.

## License

VEQRI is licensed under the [GNU Affero General Public License v3.0](LICENSE). The
project name and marks are covered by [TRADEMARKS.md](TRADEMARKS.md).
