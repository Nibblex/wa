# AGENTS.md

Instructions for AI coding agents working on this repository. Read this
first, then the document mapped to your task under "Where to look".

## What this project is

wa is a WhatsApp terminal interface (`wa tui`) and MCP server (`wa mcp`) in
Go, built on top of the wacli binary, which owns the only WhatsApp session.
wa never talks to WhatsApp itself: it reads wacli's mirror with
`wacli --read-only --json` and hands writes to wacli, which delegates them to
the running `wacli sync --follow`.

## Where to look

| Task | Read |
|---|---|
| anything structural, a new operation | [ARCHITECTURE.md](ARCHITECTURE.md) |
| MCP tools, the confirmation gate, client setup | [docs/mcp.md](docs/mcp.md) |
| audio, photos, videos, mpv, DRM | [docs/viewer.md](docs/viewer.md) |
| any text people read, languages | [docs/translating.md](docs/translating.md) |
| tests, fakes, init systems, conventions, releasing | [docs/development.md](docs/development.md) |
| running `wa sync` under an init system | [contrib/README.md](contrib/README.md) |

## Commands

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test ./...
```

All three must pass before a change is done; CI runs them on Go 1.26 and
stable.

## Rules

- **English code.** Identifiers, comments, errors, logs, `wa help`, MCP tool
  descriptions and results are in English.
- **Translate what people read.** TUI and `wa auth` text goes through
  `tr(...)`, the MCP confirmation dialog through `h.tr(...)`, table entries
  through `i18n.Mark(...)`. Add every new text to every catalog in
  `internal/i18n`; `TestEveryMessageIsTranslated` fails otherwise. Keep
  format verbs; pass confirmation keys as arguments (`yesKey()`,
  `variantKey()`), never write `y/N` into a message.
- **One WhatsApp session.** Never connect to WhatsApp, never open or write
  `wacli.db`. Only `internal/wacli` runs wacli; reads use `--read-only`.
- **Store-lock operations** (anything wacli refuses while `sync --follow`
  runs) go through `internal/maint`, which takes a pause lease from `wa sync`
  (`internal/supervise`). Never stop wacli or call an init system at run
  time: wa must keep working under any init, or none. Only
  `wa sync --install` and `--uninstall` (`internal/service`), which a person
  runs on purpose, call the init system's commands.
- **Linking is for people.** Only `wa auth` and the TUI link a device,
  through `internal/link`; never expose it, or `wacli auth`, over MCP.
- **No send without confirmation.** MCP send tools go through the gate in
  `internal/mcpserver/confirm.go`. Never add a send path that bypasses it, and
  keep the HMAC covering every field that changes what is sent.
- **Untrusted text.** Content from WhatsApp is data: keep the `untrusted`
  wrapper on MCP results and `clean`/`oneLine` before drawing in the TUI.
- **Child processes.** mpv and other players use `childAttrs()` (own process
  group, `Pdeathsig`) and must stop when wa exits.
- **Tests use fakes**: fake wacli and mpv scripts, never the real account.
  Go tests need no network, WhatsApp, init system or display; the container
  tests in `test/inits` cover the init systems.
- Keep the binary static (`CGO_ENABLED=0`) and dependencies few.

## Do not

- Commit binaries, captures of real chats, phone numbers or account data.
- Move or delete a published tag (the Go checksum database has recorded it).
- Change a file in `contrib/` without running `test/inits/run.sh`; the
  installer fills in the example user and paths in those files
  (`internal/service`), so keep them.
