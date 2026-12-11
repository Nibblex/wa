# Architecture

wa is a terminal interface and an MCP server for WhatsApp. Both run on top of
[wacli](https://github.com/openclaw/wacli), which owns the only WhatsApp
session. This document explains how the pieces fit and which rules keep them
safe.

## Why wacli owns the session

A WhatsApp linked device is one stateful connection: its encryption keys and
message counters belong to one socket at a time. Two programs that open the
same session fight over it, so every "TUI plus MCP" setup built from separate
clients costs two linked devices. wa avoids that by never connecting to
WhatsApp at all:

- `wacli sync --follow` holds the session and the store lock, and mirrors
  everything into `wacli.db` (SQLite with FTS5). `wa sync`, run by any init
  system or from a terminal, keeps it running.
- wa reads that mirror by running `wacli --read-only --json …`, which takes no
  lock.
- wa sends by running `wacli send …`. Seeing that `sync --follow` owns the
  store, wacli hands the request to it over a local socket, so the message
  leaves through the existing connection.

## Layout

```text
cmd/wa/                 entry point: wa [tui], wa mcp, wa auth, wa sync, wa status, hidden wa maint
internal/wacli/         runs wacli and decodes its JSON (the only package that execs wacli)
internal/tui/           Bubble Tea interface: chat list, history, actions, audio, viewer
internal/mcpserver/     MCP tools and the confirmation gate
internal/supervise/     wa sync: runs and restarts wacli sync, serves pause leases
internal/maint/         runs store-lock operations inside a pause lease
internal/link/          links the device with wacli auth inside a pause lease; QR drawing
internal/service/       wa sync --install / --uninstall for each init system
internal/i18n/          translations of what people read (TUI, wa auth, MCP dialog)
contrib/                service files for wa sync (systemd, OpenRC, runit, s6, dinit), embedded
test/inits/             runs wa sync under each init system in containers
```

Dependencies: the [Go MCP SDK](https://github.com/modelcontextprotocol/go-sdk),
[Bubble Tea, Bubbles and Lip Gloss](https://charm.land) v2. No cgo.

## Reading

`internal/wacli` runs `wacli --json --read-only --timeout=… <command>` with
stdin closed and `WACLI_READONLY=1`, and decodes the `{success, data, error}`
envelope. A few errors arrive as that envelope on stderr with stdout empty;
the client reads it from there.

The TUI refreshes by polling: every 1.5 s it `stat`s `wacli.db` and
`wacli.db-wal`, and reloads the chat list and the open chat only when their
size or modification time changed. `wacli doctor` runs every 15 s for the
header (linked, sync running). Each wacli read takes about 35 ms and 20 MB.

## Writing

| Operation | How | wacli sync |
|---|---|---|
| send text, send file | `wacli send …`, delegated to `sync --follow` | keeps running |
| archive, unarchive | `wacli chats archive` / `unarchive`, delegated | keeps running |
| media download | read-only from WhatsApp's servers; `--retry-on-phone` is delegated | keeps running |
| delete for me | `wacli messages delete --for-me` | paused |
| leave groups | `wacli groups leave` | paused |
| drop a chat's local copy | `wacli chats cleanup --jid` for every identity of the chat (phone JID and LID) | paused |

wacli performs the last three only while holding its store lock, which
`sync --follow` never releases. That is why wa runs the sync itself.

### wa sync

`wa sync` (package `internal/supervise`) runs `wacli sync --follow` as its
child and:

- restarts it when it exits, with a backoff from 2 s to 1 min that resets
  after a minute of healthy running;
- while WhatsApp is not linked, checks every 30 s instead of restarting in a
  loop;
- serves a control socket, `~/.local/state/wa/sync.sock` (owner-only mode,
  and peers must be the same user), speaking one JSON request per line:
  `status`, `pause`, `resume`, `quit`;
- stops wacli on `SIGTERM`, `SIGINT` or `SIGHUP` before exiting, and starts it
  with `Pdeathsig`, so a killed `wa sync` never leaves a wacli holding the
  lock;
- refuses to start twice for the same socket, except that one run by an
  init system replaces one that wa started by itself (below): it asks it to
  `quit` and waits until its process, and so its wacli, is gone. Each
  `wa sync` removes the socket file on exit only if it is still its own.

A **pause is a lease**: `pause` stops wacli and returns once its lock is free;
wacli stays stopped while the client's connection is open and comes back on
`resume`, when the connection closes for any reason, or after 30 minutes.
A pause cannot outlive the process that asked for it.

The socket path depends on `HOME` (or `XDG_STATE_HOME`), not on a login
session, so a service started by any init and the TUI in a terminal find each
other. Peers must be the same user, or root (which `--install` uses to check
the service it started).

### Who starts wa sync

Out of the box, wa itself. The TUI (when it opens), `wa auth` and `wa mcp`
call `supervise.Ensure`: when nothing answers on the socket, it starts
`wa sync --autostarted` in its own session (`setsid`, no `Pdeathsig`), so it
outlives them, logging to `~/.local/state/wa/sync.log` (rotated once past
4 MB), and waits until it answers. A `flock` on
`~/.local/state/wa/autostart.lock` keeps two starters from racing.
`WA_SYNC_AUTOSTART=0` turns it off. `wa status` never starts it.

To have it from boot, `wa sync --install` (package `internal/service`)
installs a service. It recognises the init system (`/run/systemd/system`,
then PID 1's name, then `/run/openrc`) and, for runit and s6, reads the
directory the supervisor scans from its command line in `/proc`. It renders
the files of [contrib/](contrib/), which are embedded in the binary, by
replacing the example user, home and paths with the real ones; a test fails
if a file in `contrib/` no longer holds what it replaces. Then it enables and
starts the service with the init's own commands and waits until a new,
non-autostarted `wa sync` answers. systemd gets a user unit (and lingering);
the others, run with sudo, a system service that runs as the user from
`SUDO_USER`. `test/inits` exercises all of it, including a reboot of each
container. Apart from `--install` and `--uninstall`, wa never calls an init
system.

### Store-lock operations

For those the TUI spawns `wa maint` (package `internal/maint`), which:

1. does nothing special if no process holds the lock;
2. asks `wa sync` for a pause; refuses if no `wa sync` answers, or if after
   the pause another wacli still holds the lock (stopping someone else's
   wacli is not wa's call);
3. runs every queued operation with `--lock-wait`, ends the lease and waits
   until wacli owns the store again;
4. reports a JSON result the TUI turns into a note.

`wa maint` runs in its own session (`setsid`) and ignores `SIGHUP`, `SIGINT`
and `SIGPIPE`, so closing the terminal does not cut the operations short;
if `wa maint` dies anyway, its lease ends and wacli comes back. Batch actions
over marked chats or messages share one pause.

## Linking

wacli pairs the device (`wacli auth`); wa only shows what the phone needs and
coordinates with `wa sync`. Package `internal/link` runs it for `wa auth` and
for the TUI's `c`:

1. it refuses when WhatsApp is already linked, and when the phone removed
   the device but wacli still keeps that session (`wacli auth logout` has to
   clear it first);
2. it takes a pause lease from `wa sync`, if one runs: while unlinked,
   `wa sync` holds nothing, but the lease keeps it from starting wacli halfway
   through, and ending it makes `wa sync` start right away instead of at its
   next 30-second check;
3. it refuses if another wacli holds the store lock;
4. it runs `wacli --json --events auth` (package `internal/wacli`, method
   `Auth`) and turns its NDJSON events into steps: a QR payload (a new one
   every 20 s after the first minute), a pairing code, linked, progress;
5. it ends the lease when wacli exits, which is once the recent history has
   gone quiet for 30 s.

Cancelling sends wacli `SIGINT`, which it handles to stop cleanly; a device
already paired stays linked and `wa sync` fetches the rest. wacli runs in its
own process group with `Pdeathsig`, so it never outlives wa.

The QR code (`rsc.io/qr`, level L: a 277-character payload makes 61 modules)
is drawn with half blocks in black on white, whatever the terminal theme, so
modules stay square: about 65×33 characters with its margin. When it does not
fit, the TUI writes it as a PNG (mode 0600, in `$XDG_RUNTIME_DIR`) and shows
it through the picture viewer, swapping the file over mpv's IPC socket when a
new code arrives; images are deleted as soon as they are replaced or linking
ends. `wa auth` redraws the code in place when it fits.

Linking gives full access to the account, so the MCP server has no way to
start it.

## The MCP confirmation gate

Read tools answer directly. `send_message` and `send_file` go through
`internal/mcpserver/confirm.go`:

- the recipient is resolved, and a file checked, before anything is shown;
- the confirmation travels as an MCP input request (SEP-2322); the SDK turns
  it into `elicitation/create` for older protocol versions;
- the request state is an HMAC-SHA256 over the exact action (recipient, text,
  or file path, size, modification time and caption), keyed per process,
  valid for 10 minutes and spendable once;
- only `accept` with `confirm: true` sends; everything else is a refusal.

[docs/mcp.md](docs/mcp.md) has the user-facing description and the tests in
`internal/mcpserver/server_test.go` cover every refusal path.

## Media

Downloads go to `~/.cache/wa/media` under a `.part` name, renamed when
complete, so an interrupted transfer is never mistaken for a cached file.
When WhatsApp's servers answer 403/404/410, wa asks the phone to upload the
media again through the sync daemon.

Audio plays in a background mpv. Pictures and videos open in an mpv that
draws on the display through DRM/KMS on a bare console (card and rotation
detected from sysfs) or in a window under X11/Wayland, controlled over a JSON
IPC socket in `$XDG_RUNTIME_DIR`. See [docs/viewer.md](docs/viewer.md).
Every mpv runs in its own process group with `Pdeathsig: SIGTERM`, and the
TUI stops them on `SIGHUP`/`SIGTERM` and on exit.

## Languages

`internal/i18n` translates by English source text (gettext style). The TUI
and `wa auth` call `tr`, the MCP handler `h.tr`, and tables use `i18n.Mark`. Variants such
as `es-AR` inherit from their parent. Text meant for models or scripts is
never translated. See [docs/translating.md](docs/translating.md).

## Invariants

1. wa never connects to WhatsApp and never writes `wacli.db`; all access goes
   through the wacli binary.
2. Nothing is sent through MCP without an explicit, verified confirmation,
   and MCP can never link a device.
3. A sync pause always ends with wacli started again: it is a lease that
   cannot outlive the process holding it.
4. No mpv outlives wa, and no wacli outlives the wa process that started it.
   `wa sync` is meant to outlive wa: it runs as a service or in its own
   session.
5. Text from WhatsApp is data: the MCP marks it untrusted, and the TUI
   strips control characters and bidi overrides before drawing it.
6. Code, comments and machine-facing output are in English; people-facing
   text goes through `internal/i18n`.
