# Changelog

All notable changes to wa. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and versions follow
[Semantic Versioning](https://semver.org/).

## [0.4.1] - 2026-12-11

### Fixed

- `wa mcp` exits cleanly (status 0, nothing on stderr) when its client stops
  it with `SIGTERM` or `SIGINT` or hangs up. It used to exit with status 1
  and "wa: context canceled", which clients such as OpenCode log as a
  transport error.

## [0.4.0] - 2026-12-11

Out of the box: install wa and wacli, open wa, link. Nothing else to set up.

### Added

- The TUI, `wa auth` and `wa mcp` start `wa sync` in the background when
  none is running, in its own session so it outlives them, logging to
  `~/.local/state/wa/sync.log`. `WA_SYNC_AUTOSTART=0` turns this off.
- `wa sync --install` makes `wa sync` start with the computer: a systemd user
  unit (with lingering), or, with sudo, an OpenRC, runit, s6 or dinit service
  that runs as you (`--user NAME` for someone else). It detects the init
  system, writes the files of `contrib/` with the real user and paths,
  enables and starts the service, and waits until it answers. Running it
  again updates it; `wa sync --uninstall` removes it. With s6-rc it explains
  the manual step instead.
- A `wa sync` run by an init system replaces one that wa started by itself.
- `wa status` shows whether `wa sync` was autostarted, and its pid.
- The container tests go through autostart, `--install`, a reboot of each
  container and `--uninstall`.

### Changed

- Getting started is two steps: link from wa; optionally,
  `wa sync --install`.
- The `wa sync` control socket also answers root, which `--install` uses to
  check the service it started.

## [0.3.0] - 2026-12-11

Link WhatsApp from wa itself, without running wacli by hand.

### Added

- `wa auth` links this device: it shows the QR code in the terminal,
  redrawing it when WhatsApp renews it, or with `--phone NUMBER` a code to
  type on the phone. Options after `--` go to `wacli auth` (for example
  `-- --full-history`). Its messages follow `--lang` and `$WA_LANG`.
- In the TUI, `c` links the device when WhatsApp is not linked: QR code or
  phone number. The QR code shows in the terminal when it fits (about 65×35
  characters) and otherwise full screen through the picture viewer; it closes
  by itself once the phone pairs, and the chats fill in while the recent
  history arrives.
- Linking pauses `wa sync` and hands it the session as soon as the phone is
  linked, instead of up to 30 seconds later (or a minute, when its check
  collided with the pairing).

### Changed

- The TUI, `wa help`, `wa sync`'s log and the docs point to `wa auth` or `c`
  instead of `wacli auth`. When the phone removed the device, wa explains how
  to clear the old session (`wacli auth logout`).
- Before the first link, the TUI no longer reports that it could not read
  the chats: there is no mirror yet.

## [0.2.0] - 2026-12-11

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

[0.4.1]: https://github.com/Nibblex/wa/releases/tag/v0.4.1
[0.4.0]: https://github.com/Nibblex/wa/releases/tag/v0.4.0
[0.3.0]: https://github.com/Nibblex/wa/releases/tag/v0.3.0
[0.2.0]: https://github.com/Nibblex/wa/releases/tag/v0.2.0
[0.1.0]: https://github.com/Nibblex/wa/releases/tag/v0.1.0
