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

- `wacli sync --follow`, a systemd user service, holds the session and the
  store lock, and mirrors everything into `wacli.db` (SQLite with FTS5).
- wa reads that mirror by running `wacli --read-only --json …`, which takes no
  lock.
- wa sends by running `wacli send …`. Seeing that `sync --follow` owns the
  store, wacli hands the request to it over a local socket, so the message
  leaves through the existing connection.

## Layout

```text
cmd/wa/                 entry point: wa [tui], wa mcp, wa status, hidden wa maint
internal/wacli/         runs wacli and decodes its JSON (the only package that execs wacli)
internal/tui/           Bubble Tea interface: chat list, history, actions, audio, viewer
internal/mcpserver/     MCP tools and the confirmation gate
internal/maint/         pauses the sync service around store-lock operations
internal/i18n/          translations of what people read (TUI and MCP dialog)
contrib/                systemd user unit for wacli sync --follow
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

| Operation | How | Sync service |
|---|---|---|
| send text, send file | `wacli send …`, delegated to `sync --follow` | keeps running |
| archive, unarchive | `wacli chats archive` / `unarchive`, delegated | keeps running |
| media download | read-only from WhatsApp's servers; `--retry-on-phone` is delegated | keeps running |
| delete for me | `wacli messages delete --for-me` | paused |
| leave groups | `wacli groups leave` | paused |
| drop a chat's local copy | `wacli chats cleanup --jid` for every identity of the chat (phone JID and LID) | paused |

wacli performs the last three only while holding its store lock, which
`sync --follow` never releases. For those the TUI spawns `wa maint`, which:

1. refuses if the lock belongs to a process that is not
   `wacli-sync.service` (stopping someone else's wacli is not wa's call);
2. stops the unit, runs every queued operation with `--lock-wait`, then
   starts the unit and waits until the daemon owns the store again;
3. reports a JSON result the TUI turns into a note.

`wa maint` runs in its own session (`setsid`) and ignores `SIGHUP`, `SIGINT`
and `SIGPIPE`, so closing the terminal or the TUI in the middle never leaves
sync stopped. Batch actions over marked chats or messages share one pause.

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
calls `tr`, the MCP handler `h.tr`, and tables use `i18n.Mark`. Variants such
as `es-AR` inherit from their parent. Text meant for models or scripts is
never translated. See [docs/translating.md](docs/translating.md).

## Invariants

1. wa never connects to WhatsApp and never writes `wacli.db`; all access goes
   through the wacli binary.
2. Nothing is sent through MCP without an explicit, verified confirmation.
3. A sync pause always ends with the service started again, whatever happens
   to the TUI.
4. No mpv outlives wa.
5. Text from WhatsApp is data: the MCP marks it untrusted, and the TUI
   strips control characters and bidi overrides before drawing it.
6. Code, comments and machine-facing output are in English; people-facing
   text goes through `internal/i18n`.
