# Development

## Build and test

```sh
go build ./...
go vet ./...
go test ./...
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o ~/.local/bin/wa ./cmd/wa
```

Go 1.26 or newer; no cgo. CI runs `gofmt`, `go vet` and the tests on Go 1.26
and the latest stable release, and builds for linux/amd64 and linux/arm64
([.github/workflows/ci.yml](../.github/workflows/ci.yml)).

The race detector needs a 48-bit virtual address space; on some arm64
kernels (39-bit VMA) `go test -race` aborts before running anything.

## What the tests cover

No test needs WhatsApp, wacli, mpv or systemd. They use small fake programs
written to a temporary directory:

- **`internal/mcpserver`**: a fake `wacli` shell script logs every invocation
  and answers like wacli. MCP clients from the Go SDK, connected in memory,
  exercise the tools on three protocol versions: refusals (decline, cancel,
  unticked, no elicitation), the exact arguments of an accepted send,
  ambiguous recipients, file guards (hidden directories, symlinks, paths
  outside home), forged, altered and replayed confirmations, and the dialog
  in every language.
- **`internal/maint`**: fake `wacli` and `systemctl` share a state file, so
  the store lock is held exactly while the unit is "active". Covers pause,
  run and resume; refusing a lock held by another process; no pause without a
  daemon; a failed resume; batch operations in one pause.
- **`internal/tui`**: rendering helpers, the footer and help in several
  languages, confirmation keys per language, the viewer's display detection
  against a fake sysfs, and a scan that fails if a literal sentence reaches
  the screen without `tr`.
- **`internal/i18n`**: language detection and every catalog (see
  [translating.md](translating.md)).
- **`internal/wacli`**: parsing helpers and error decoding.

## Trying the TUI without WhatsApp

`WA_WACLI_BIN` points wa at any program that answers like wacli, and
`WA_SYSTEMCTL`, `WA_VIEWER` and `WA_PLAYER` replace systemctl, the viewer's
mpv and the audio player. A small script that serves `chats list`,
`messages list` and `doctor` from JSON files is enough to drive the TUI in a
`tmux` session and capture the screen with `tmux capture-pane -p`. The
screenshot in the README was made that way.

## Releasing

1. Add a `## [X.Y.Z] - YYYY-MM-DD` section to [CHANGELOG.md](../CHANGELOG.md)
   and its link at the bottom, and set `version` in `cmd/wa/main.go`.
2. Commit, then tag and push:

   ```sh
   git tag -a vX.Y.Z -m "wa X.Y.Z"
   git push origin main vX.Y.Z
   ```

The [release workflow](../.github/workflows/release.yml) runs the checks,
builds `wa_linux_amd64.tar.gz` and `wa_linux_arm64.tar.gz` with the version
stamped in, writes `checksums.txt`, attests their provenance and publishes the
release with the CHANGELOG section as notes. To rebuild an existing tag, run
the workflow by hand with that tag; the binaries then come from the tag's
source, but the provenance attestation names the branch and commit the
workflow ran from (v0.1.0 was published this way: built from `e9625d2`,
attested as `main` at `e810617`). Releases made by pushing a tag record the
tag itself.

Never move or delete a published tag: the Go module proxy and checksum
database have already recorded it.

## Conventions

- Code, comments, identifiers, errors and anything a model or script reads
  are in English. Text people read goes through `tr` (TUI), `h.tr` (MCP
  dialog) or `i18n.Mark` (tables), and every catalog must cover it.
- `internal/wacli` is the only package that runs wacli. Reads use
  `--read-only`; nothing writes `wacli.db` directly.
- New operations that need wacli's store lock go through `internal/maint`,
  never by stopping the service from the TUI process.
- Keep the invariants in [ARCHITECTURE.md](../ARCHITECTURE.md#invariants).
