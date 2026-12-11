# wa

**WhatsApp in the terminal: a keyboard-first TUI and an MCP server that share
one linked device.**

`wa` reads and sends your WhatsApp messages from a Linux terminal, and lets AI
agents (OpenCode, Goose and any other MCP client) read them too, and send only
after you confirm. It sits on top of [wacli](https://github.com/openclaw/wacli),
which owns the single WhatsApp session, so the terminal interface and the MCP
server together use **one** of your four linked-device slots.

```text
wa · WhatsApp                                                           ● sync running · 4 chats
▪ Alice Moreau                2 │Alice Moreau  15550100001@s.whatsapp.net
  Family                        │────────────────────────── yesterday ──────────────────────────
  Book club                     │Alice Moreau 15:01
  Bob                           │  Are we still on for Saturday?
                                │me 15:03
                                │  Yes! 10 am at the market.
                                │
                                │──────────────────────────── today ────────────────────────────
                                │Alice Moreau 14:40
                                │  [photo]
                                │  Look what I found at the bookshop
                                │  [audio]
                                │  │ me: Yes! 10 am at the market.
                                │  Call me when you get this
  enter to write to Alice Moreau
enter write · m messages · / filter · space mark · q quit · ? help
```

> `wa` is an unofficial client. It is not affiliated with WhatsApp or Meta,
> and using unofficial clients can get an account restricted. See
> [Limitations](#limitations).

## Why wa

- **One linked device for everything.** A linked device is one stateful
  connection, so two programs cannot share it. wa never opens a WhatsApp
  session: `wacli sync --follow` owns it, wa reads wacli's local mirror and
  hands every send over to that process.
- **Keyboard first.** Chat list with filter, history grouped by day, a draft
  per chat, archiving, deleting messages for you, leaving groups, batch
  actions over marked chats. `?` lists every key.
- **Link from wa itself.** `c` in the TUI or `wa auth` shows the QR code, in
  the terminal or full screen, or a code to type on the phone, and hands the
  new session straight to `wa sync`.
- **Voice notes, photos and videos** without a desktop: audio plays with mpv
  in the background; pictures and video show full screen through DRM/KMS on
  a bare Linux console, or in a window under X11/Wayland.
- **Agents can read, but only you can send.** Reading tools need no
  confirmation. `send_message` and `send_file` always ask you through an MCP
  confirmation dialog showing the exact recipient and content, and the server
  itself refuses to send without your tick, whatever the model does.
- **Seven interface languages**: English, Spanish (neutral and Rioplatense),
  Portuguese (Brazil), French, German and Italian.
- **Nothing to set up.** wa starts `wa sync`, which keeps wacli's session
  online, by itself. `wa sync --install` makes it start with the computer
  under systemd, OpenRC, runit, s6 or dinit.
- **Light.** One static Go binary (no cgo), plus wacli. No Node, no Docker.

## How it works

```text
          ┌──────────────┐  wacli --read-only --json    ┌─────────────────────────┐
 you ───▶ │ wa tui       │ ───────────────────────────▶ │ wacli.db (local mirror) │
          └──────────────┘                              └────────────▲────────────┘
                 │  sends, archive                                   │ writes
                 ▼                                                   │
          ┌──────────────┐     local socket       ┌──────────────────┴───────┐
 agent ─▶ │ wa mcp       │ ─────────────────────▶ │ wacli sync --follow      │ ◀──▶ WhatsApp
          └──────────────┘  (wacli send …)        │ the single linked device │
                                                  └──────────────────▲───────┘
                                                                     │ runs, restarts, pauses
                                                  ┌──────────────────┴───────┐
                                                  │ wa sync (under any init) │
                                                  └──────────────────────────┘
```

Reads run `wacli --read-only` against the mirror. Sends and archiving are
delegated by wacli to the running sync process, which `wa sync` keeps alive.
The few operations wacli only performs while holding its store lock (delete
for me, leave a group, drop a chat's local copy) make wa ask `wa sync` for a
pause of a second or two; the pause ends when wa is done, or by itself if wa
dies. [ARCHITECTURE.md](ARCHITECTURE.md) has the details.

## Requirements

- Linux. Any init system, or none, can keep `wa sync` running.
- [wacli](https://github.com/openclaw/wacli) **0.28.0 or newer** on `PATH`
  (tested with 0.28.0). Its release binaries are the easiest install; see
  [wacli's install guide](https://github.com/openclaw/wacli/blob/main/docs/install.md).
- Go **1.26 or newer** to build wa (no C toolchain needed).
- Optional: [mpv](https://mpv.io) for voice notes, photos and videos, and
  `ffprobe` (from FFmpeg) to show audio lengths.

## Install

Prebuilt binaries for linux/amd64 and linux/arm64 are attached to every
[release](https://github.com/Nibblex/wa/releases):

```sh
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
curl -fLO "https://github.com/Nibblex/wa/releases/latest/download/wa_linux_${arch}.tar.gz"
curl -fLO "https://github.com/Nibblex/wa/releases/latest/download/checksums.txt"
sha256sum --ignore-missing -c checksums.txt
tar -xzf "wa_linux_${arch}.tar.gz"
install -Dm755 "wa_linux_${arch}/wa" ~/.local/bin/wa
```

The archives also carry the README, the license and the service files for
each init system ([contrib/](contrib/)). Each
one has a build provenance attestation, so you can check that it was built
from this repository by its release workflow:

```sh
gh attestation verify "wa_linux_${arch}.tar.gz" -R Nibblex/wa
```

With Go 1.26 or newer:

```sh
go install github.com/Nibblex/wa/cmd/wa@latest
```

or from a clone:

```sh
git clone https://github.com/Nibblex/wa.git
cd wa
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o ~/.local/bin/wa ./cmd/wa
```

## Getting started

**1. Open wa and link WhatsApp**: press `c`, or from a shell:

```sh
wa auth                            # scan the QR code with your phone
wa auth --phone "+1 555 010 0001"  # or pair with an 8-character code instead
```

On the phone, open WhatsApp → *Linked devices* → *Link a device* and scan
the code, or choose *Link with phone number instead* and type the code wa
shows. The QR code needs a terminal of about 65×35 characters: when the TUI
is smaller, it shows the code full screen through mpv, like pictures; the
phone number works anywhere.

That is all. wa starts `wa sync`, the process that keeps WhatsApp online, in
the background, and it keeps running after you close wa, so the MCP server
can still send. The first sync brings roughly the last three months of
history; options after `--` go to `wacli auth`, for example
`wa auth -- --full-history`.

**2. Optionally, keep it online from boot**, before you open wa:

```sh
wa sync --install                        # systemd: a user service
sudo "$(command -v wa)" sync --install   # OpenRC, runit, s6 or dinit
```

It detects the init system, installs and starts the service, and takes over
from the `wa sync` wa had started. `wa sync --uninstall` undoes it.
[contrib/](contrib/) explains what it writes, and how to do it by hand.

The header shows **● sync running** when `wa sync` owns the session, and
`wa status` prints the state of the link, `wa sync` and the mirror as JSON.

## The terminal interface

Press `?` in the chat list or in message mode for the full list of keys.
The essentials:

| Where | Key | Does |
|---|---|---|
| Chat list | `↑↓` `j` `k`, `g` `G` | move, first / last |
| | `enter` | write in the selected chat (`esc` goes back) |
| | `/` | filter chats by name or number |
| | `space` | mark chats for a batch action |
| | `a` / `A` | archive (unarchive in the archived view) / show archived chats |
| | `D` | delete the local copy of the marked or selected chats |
| | `L` | leave the marked or selected groups |
| | `m` | message mode |
| | `c` | link this device, when WhatsApp is not linked |
| | `p`, `q` | stop the audio, quit |
| Message mode | `↑↓` `j` `k` | choose a message |
| | `enter` | play a voice note, or view a photo, video, GIF or sticker |
| | `space`, `d` | mark messages, delete the marked (or current) one for you |
| Viewing | `space`, `←→` `↑↓`, `esc` | pause, seek 5 s / 30 s, close |
| Anywhere | `PgUp` `PgDn`, `ctrl+c` | scroll the history, quit |

**What reaches your phone.** Archiving and *delete for me* are real WhatsApp
actions and sync to all your devices. Leaving a group is visible to its
members. `D` only drops wa's local copy: the chat stays on your phone and
comes back with its next message, because wacli cannot delete chats from
WhatsApp. Every destructive action asks first (`y`/`N`; in Spanish `s`/`N`),
and leaving groups offers a variant that also drops the local copy.

**Pictures and video** use mpv: full screen through DRM/KMS on a Linux
console without X11 or Wayland, or a full-screen window when a display server
is running. See [docs/viewer.md](docs/viewer.md) for how the display is
chosen and how to override it.

**Older media.** WhatsApp's servers keep media for about two weeks. wa then
asks your phone to upload it again, but since late September 2026 those
re-uploads fail for every client, WhatsApp Web included
([wacli#462](https://github.com/openclaw/wacli/issues/462)); wa tells you to
open it on the phone.

## The MCP server

`wa mcp` speaks MCP over stdio.

| Tool | Does | Confirmation |
|---|---|---|
| `status` | link and sync state, mirror size, whether the client can confirm sends | no |
| `list_chats` | chats, pinned first then most recent | no |
| `list_messages` | latest messages of one chat, oldest first | no |
| `search_messages` | full-text search over every synced message | no |
| `search_contacts` | contacts by name, alias, number or JID | no |
| `download_media` | save one message's media under `~/.local/share/wa/media` | no |
| `send_message` | send a text | **always** |
| `send_file` | send a file from your home directory or `/tmp` | **always** |

Register it with your client, for example in OpenCode 2.x's `opencode.json`:

```json
{
  "mcp": {
    "servers": {
      "whatsapp": {
        "type": "local",
        "command": ["wa", "mcp"],
        "environment": { "WA_LANG": "en" }
      }
    }
  }
}
```

The client must support MCP elicitation, which is how the confirmation dialog
reaches you; without it, wa refuses every send. The MCP server can never
link a device: linking gives full access to the account, so only a person at
`wa auth` or the TUI does it. Everything the model reads
from WhatsApp is marked as untrusted data. [docs/mcp.md](docs/mcp.md) covers
Goose and other clients, permissions, the confirmation protocol and the
security model.

## Languages

The TUI, `wa auth` and the MCP confirmation dialog speak English, Spanish
(`es`, neutral; `es-AR`, Rioplatense with voseo), Portuguese (`pt`, Brazil),
French (`fr`), German (`de`) and Italian (`it`). wa picks the first of:

1. `--lang CODE` (`wa --lang de`, `wa auth --lang it`, `wa mcp --lang fr`),
2. `$WA_LANG`,
3. the locale: `$LC_ALL`, `$LC_MESSAGES`, `$LANG` (`es_AR` and `es_UY` choose
   Rioplatense Spanish),
4. English.

Everything a model or a script reads (tool descriptions, results, errors,
`wa help`) stays in English. To add or improve a language, see
[docs/translating.md](docs/translating.md).

## Configuration

wa has no configuration file; a few environment variables cover the rest.

| Variable | Default | Meaning |
|---|---|---|
| `WA_LANG` | from the locale | interface language (see above) |
| `WA_WACLI_BIN` | `wacli` from `PATH` | the wacli binary |
| `WACLI_STORE_DIR` | `$XDG_STATE_HOME/wacli` or `~/.local/state/wacli` | wacli's store, if you moved it |
| `WA_SYNC_SOCKET` | `$XDG_STATE_HOME/wa/sync.sock` or `~/.local/state/wa/sync.sock` | control socket of `wa sync` |
| `WA_SYNC_AUTOSTART` | on | `0` stops wa from starting `wa sync` by itself |
| `WA_MPV_ARGS` | detected | mpv flags that decide where pictures and video show |
| `WA_PLAYER` | `mpv`, else `ffplay` | command that plays voice notes |

Files wa writes: downloaded media in `~/.cache/wa/media` (shared by audio
and the viewer; files older than 30 days or beyond 500 MB are pruned),
`download_media` output in `~/.local/share/wa/media`, the `wa sync` control
socket and, when wa starts it, its log in `~/.local/state/wa`, and mpv control
sockets and QR images (while linking) in `$XDG_RUNTIME_DIR`.
`wa sync --install` writes only the service files it lists.
wa never writes to wacli's database itself.

## Limitations

- **Unofficial client.** wacli speaks WhatsApp Web's protocol through
  [whatsmeow](https://github.com/tulir/whatsmeow). WhatsApp may restrict
  accounts that use unofficial clients.
- **No deleting whole chats from WhatsApp**: wacli does not support it yet, so
  `D` only drops the local copy.
- **Short sync pauses.** Delete for me, leaving groups and dropping local
  copies stop wacli's sync for a second or two (wacli needs its store lock
  for them), so they need `wa sync`: with a `wacli sync` started any other
  way, wa refuses them.
- **Media older than about two weeks** usually cannot be downloaded (see
  above).
- **One account**: wa uses wacli's default store.
- **Linux only**, and the image viewer needs mpv.
- New messages appear by polling the mirror (every 1.5 s, at the cost of a
  `stat`); there are no typing indicators or read receipts.

## Contributing

Start with [ARCHITECTURE.md](ARCHITECTURE.md) and
[docs/development.md](docs/development.md). Translations:
[docs/translating.md](docs/translating.md). AI coding agents: read
[AGENTS.md](AGENTS.md).

## License

[GPL-3.0-or-later](LICENSE).
