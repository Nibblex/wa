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

No Go test needs WhatsApp, wacli, mpv, a display or an init system. They use
small fake programs written to a temporary directory:

- **`internal/mcpserver`**: a fake `wacli` shell script logs every invocation
  and answers like wacli. MCP clients from the Go SDK, connected in memory,
  exercise the tools on three protocol versions: refusals (decline, cancel,
  unticked, no elicitation), the exact arguments of an accepted send,
  ambiguous recipients, file guards (hidden directories, symlinks, paths
  outside home), forged, altered and replayed confirmations, and the dialog
  in every language.
- **`internal/supervise`**: a fake `wacli` whose `sync --follow` holds a
  pid-file lock. Covers starting and restarting wacli, waiting while
  unlinked, pauses as leases (released, abandoned by a dying client,
  expired), a second pause, a second supervisor, and a clean shutdown. For
  autostart, the test binary runs itself as the background `wa sync`: one
  start for several callers, `WA_SYNC_AUTOSTART=0`, and a supervisor run by
  an init taking over (the old one and its wacli gone, the socket kept).
- **`internal/service`**: a fake machine under a temporary root (`/proc`,
  the init's traces, wacli) with init commands that only log and FIFOs that
  play `runsv` and `s6-supervise`. Covers telling the init systems apart, the
  refusals (systemd as root, other inits without root, no user, odd paths,
  no wacli, s6-rc), the files and commands for each init, lingering, a
  `wa sync` that is not the service's, and that every file in `contrib/`
  still holds what the installer fills in.
- **`internal/maint`**: the same kind of fake under a real supervisor. Covers
  pause, run and resume; refusing a wacli that `wa sync` does not run, alone
  or next to a supervisor; no pause without a daemon; a failed resume that
  recovers once the cause is gone; batch operations in one pause.
- **`internal/link`**: a fake `wacli` whose `auth` holds the lock, shows a
  QR code and links once the test "scans" it, under a real supervisor that
  checks for a link only once an hour. Covers the pause during pairing and
  the immediate hand-over to `wa sync`, linking without `wa sync`, refusing
  when already linked, revoked or locked by another wacli, cancelling, phone
  numbers, `wacli auth` flags, and that the QR drawing matches the code
  module by module.
- **`internal/tui`**: rendering helpers, the footer and help in several
  languages, confirmation keys per language, the viewer's display detection
  against a fake sysfs, the linking screen (number checks, the QR in the
  terminal or on a fake viewer and its cleanup, stale attempts), and a scan
  that fails if a literal sentence reaches the screen without `tr`.
- **`internal/i18n`**: language detection and every catalog (see
  [translating.md](translating.md)).
- **`internal/wacli`**: parsing helpers, error decoding, and `wacli auth`'s
  event stream: every step, expired codes, failures and `SIGINT` on cancel.

## Trying the TUI without WhatsApp

`WA_WACLI_BIN` points wa at any program that answers like wacli, and
`WA_SYNC_SOCKET`, `WA_VIEWER` and `WA_PLAYER` replace the `wa sync` socket,
the viewer's mpv and the audio player. A small script that serves `chats list`,
`messages list` and `doctor` from JSON files is enough to drive the TUI in a
`tmux` session and capture the screen with `tmux capture-pane -p`. The
screenshot in the README was made that way.

## Init systems

[test/inits/run.sh](../test/inits/run.sh) runs wa under OpenRC, runit, s6
and dinit, each as PID 1 of an Alpine container, with a fake wacli
([test/inits/fake-wacli](../test/inits/fake-wacli)). Inside each container
[check.sh](../test/inits/check.sh) goes through what a person does: `wa auth`
starts `wa sync` by itself, `wa sync --install` (with `SUDO_USER=alice`)
takes over, and after the container restarts the init starts it at boot.
Then it verifies that `wa maint` pauses, runs and resumes, that a crashed
wacli and a killed `wa sync` come back with no leftover process, that
stopping and starting the service works, that installing again restarts it,
and that `--uninstall` leaves no process and no file.

```sh
test/inits/run.sh            # all four
test/inits/run.sh dinit s6   # some
```

It needs podman or docker (`ENGINE=docker` to choose) and Go. CI runs it on
every push. systemd is not in the matrix: the user unit is exercised on a
real system instead.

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
  are in English. Text people read goes through `tr` (TUI and `wa auth`),
  `h.tr` (MCP dialog) or `i18n.Mark` (tables), and every catalog must cover
  it.
- `internal/wacli` is the only package that runs wacli. Reads use
  `--read-only`; nothing writes `wacli.db` directly.
- New operations that need wacli's store lock go through `internal/maint`,
  never by stopping the service from the TUI process.
- Keep the invariants in [ARCHITECTURE.md](../ARCHITECTURE.md#invariants).
