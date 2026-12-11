# Changelog

All notable changes to wa. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and versions follow
[Semantic Versioning](https://semver.org/).

## [0.2.0] - 2026-12-10

wa no longer depends on systemd: any init system, or none, can keep
WhatsApp online.

### Added

- `wa sync` keeps `wacli sync --follow` running: it restarts it with a
  backoff, waits without looping while WhatsApp is not linked, stops it
  cleanly on `SIGTERM`/`SIGINT`/`SIGHUP`, and never leaves it running if
  killed. Arguments after `--` go to wacli.
- Service files and instructions for systemd, OpenRC, runit, s6 and dinit in
  [contrib/](contrib/), and how to run it without an init system.
- `test/inits/run.sh` runs `wa sync` under OpenRC, runit, s6 and dinit in
  containers; CI runs it on every push.
- `WA_SYNC_SOCKET` sets the control socket of `wa sync`.

### Changed

- Delete for me, leaving groups and dropping local copies pause wacli
  through `wa sync` instead of `systemctl --user stop/start`. The pause is a
  lease: it ends when wa is done, or by itself if wa dies. wa no longer runs
  `systemctl`.
- **Breaking:** the systemd user unit is now `wa-sync.service` and runs
  `wa sync`. To migrate from 0.1.0:

  ```sh
  systemctl --user disable --now wacli-sync
  rm ~/.config/systemd/user/wacli-sync.service
  install -Dm644 contrib/systemd/wa-sync.service ~/.config/systemd/user/wa-sync.service
  systemctl --user daemon-reload
  systemctl --user enable --now wa-sync
  ```

  With the old unit still running, wa refuses store-lock operations and says
  why.
- **Breaking:** `wa status` prints `{"wacli": …, "wa_sync": …}`: wacli's state
  as before, plus the state of `wa sync` (`null` when it is not running).
- The TUI points to `wa sync` instead of `systemctl` when sync is stopped or
  WhatsApp is not linked, in every language.

### Removed

- `WA_SYSTEMCTL`.

## [0.1.0] - 2026-12-10

First release: a WhatsApp terminal interface and MCP server that share one
linked device, on top of [wacli](https://github.com/openclaw/wacli) 0.28.0 or
newer.

### Terminal interface

- Chat list with filter, pinned and unread markers, archived view; history
  grouped by day with replies, reactions, forwarded and edited marks; a draft
  per chat.
- Archive and unarchive, delete messages for you, leave groups (optionally
  dropping the local copy), drop a chat's local copy; batch actions over
  marked chats or messages, each confirmed and run in one short sync pause.
- Voice notes play in the background with mpv; photos, videos, GIFs and
  stickers show full screen through DRM/KMS on a bare Linux console (card and
  rotation detected) or in a window under X11/Wayland.
- Help screen (`?`) and a footer that always fits the terminal.

### MCP server

- Read tools: `status`, `list_chats`, `list_messages`, `search_messages`,
  `search_contacts`, `download_media`; results marked as untrusted data.
- `send_message` and `send_file` always ask the user through MCP elicitation;
  the confirmation is bound to the exact recipient and content by an HMAC,
  expires after 10 minutes and works once. Files are limited to the home
  directory and `/tmp`, outside hidden directories.

### Languages

- English, Spanish (neutral and Rioplatense), Portuguese (Brazil), French,
  German and Italian for the TUI and the MCP confirmation dialog, chosen with
  `--lang`, `$WA_LANG` or the locale.

### Install

Download `wa_linux_amd64.tar.gz` or `wa_linux_arm64.tar.gz` below, check it
against `checksums.txt` (and optionally with
`gh attestation verify <file> -R Nibblex/wa`), and put `wa` on your `PATH`.
Or: `go install github.com/Nibblex/wa/cmd/wa@v0.1.0`. See the README for
linking WhatsApp and running the sync service.

[0.2.0]: https://github.com/Nibblex/wa/releases/tag/v0.2.0
[0.1.0]: https://github.com/Nibblex/wa/releases/tag/v0.1.0
