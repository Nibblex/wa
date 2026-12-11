# Running wa sync

`wa sync` keeps WhatsApp online for wa. It runs `wacli sync --follow`,
restarts it when it exits, waits quietly while WhatsApp is not linked, and
pauses it for a second or two when wa needs wacli's store lock.

**Usually there is nothing to set up.** When the TUI, `wa auth` or the MCP
server find no `wa sync` running, they start one in the background, in its
own session, so it keeps running after they exit. It logs to
`~/.local/state/wa/sync.log`. `WA_SYNC_AUTOSTART=0` turns this off.

What that does not give you is WhatsApp online from boot, before you open
wa. For that, install it as a service of your init system with one command.

## wa sync --install

With **systemd**, as your user (it is a user service):

```sh
wa sync --install
```

With **OpenRC, runit, s6 or dinit**, with sudo from your user (they are
system services that run as you):

```sh
sudo "$(command -v wa)" sync --install
```

It detects the init system, writes the files in this directory filled with
your user, your home and the real paths of `wa` and `wacli`, enables the
service, starts it, and waits until it answers. A `wa sync` that wa had
started by itself hands over to the service. Running it again updates the
files and restarts the service; `--uninstall` stops it and removes them. As
root, `--user NAME` picks another user than the one running sudo.

| Init | What it does | Log |
|---|---|---|
| systemd | `~/.config/systemd/user/wa-sync.service`, `systemctl --user enable` and `restart`, and turns lingering on so it runs without a login session (or tells you the `sudo loginctl enable-linger` to run) | `journalctl --user -u wa-sync` |
| OpenRC | `/etc/init.d/wa-sync` and `/etc/conf.d/wa-sync`, `rc-update add … default`, `rc-service … restart` | `/var/log/wa-sync.log` |
| runit | `/etc/sv/wa-sync` (or `/etc/runit/sv`), linked into the directory `runsvdir` watches, `sv restart` | `/var/log/wa-sync/current` |
| s6 | the service directory in the directory `s6-svscan` watches, `s6-svscanctl -a`, `s6-svc -u -r` | s6-svscan's output |
| dinit | `/etc/dinit.d/wa-sync` and `wa-sync.env`, `dinitctl enable` | `/var/log/wa-sync.log` |

With **s6-rc**, services are compiled from a source directory, so wa only
tells you to add `s6/wa-sync` there; see [s6](#s6).

wacli must be called `wacli`; wa finds it on `PATH`, in
`~/.local/bin`, `~/go/bin` or `/usr/local/bin`, or through `WA_WACLI_BIN`
(`sudo --preserve-env=WA_WACLI_BIN` keeps it under sudo).

| Init | Tested |
|---|---|
| systemd | on a real system with a live session |
| OpenRC 0.64, runit 2.3, s6 2.15, dinit 0.22 | in containers (Alpine 3.25) |

The container tests ([test/inits](../test/inits/)) start each init as PID 1
with a fake wacli and go through what a person does: wa starting `wa sync`
by itself, `wa sync --install` taking over, the service starting it again
after the container restarts, a store-lock operation pausing and resuming
it, a crashed wacli and a killed `wa sync` coming back without leftovers,
stopping and starting the service, installing again, and `--uninstall`
leaving nothing behind.

## By hand

The files here are what `--install` writes, with an example user `alice`.
Run `wa sync` **as your user with your `HOME`**: wacli keeps its store in
`~/.local/state/wacli`, and wa finds `wa sync` through
`~/.local/state/wa/sync.sock`. Arguments after `--` go to wacli, for example
`wa sync -- --download-media`.

Only one `wa sync` runs per user. A second one exits with an error, except
that one started by an init system replaces one that wa started by itself.
Its output (wacli's included) goes to stderr, where the init system's logger
picks it up.

### systemd

A user unit, so no root is needed except for lingering:

```sh
install -Dm644 systemd/wa-sync.service ~/.config/systemd/user/wa-sync.service
systemctl --user daemon-reload
systemctl --user enable --now wa-sync
sudo loginctl enable-linger "$USER"   # keep it running without a login session
journalctl --user -u wa-sync -f       # its log
```

The unit expects wa in `~/.local/bin`; edit `ExecStart` otherwise.

### OpenRC

A system service that runs as your user:

```sh
sudo install -Dm755 openrc/wa-sync /etc/init.d/wa-sync
echo "WA_SYNC_USER=$USER" | sudo tee /etc/conf.d/wa-sync
sudo rc-update add wa-sync default
sudo rc-service wa-sync start
```

`supervise-daemon` restarts it if it dies. The log is
`/var/log/wa-sync.log`. Set `WA_SYNC_PATH` in `/etc/conf.d/wa-sync` if wacli
is not in `/usr/local/bin`, `/usr/bin` or `/bin`.

### runit

Set `WA_SYNC_USER` in `runit/wa-sync/run`, then:

```sh
sudo cp -r runit/wa-sync /etc/sv/
sudo ln -s /etc/sv/wa-sync /var/service/   # /etc/service or /service on some systems
sudo sv status wa-sync
```

The `log/` service keeps the output in `/var/log/wa-sync/current`.

### s6

Set `WA_SYNC_USER` in `s6/wa-sync/run` and copy the directory into your scan
directory (for plain `s6-svscan`), or add it to your s6-rc source directory;
the `type` file marks it as a longrun.

```sh
sudo cp -r s6/wa-sync /run/service/      # or your scan directory
sudo s6-svc -u /run/service/wa-sync
```

### dinit

Set `run-as` in `dinit/wa-sync` and `HOME` in `dinit/wa-sync.env`, then:

```sh
sudo install -Dm644 dinit/wa-sync dinit/wa-sync.env -t /etc/dinit.d/
sudo dinitctl enable wa-sync
```

With a per-user dinit (`dinit --user`), put `wa-sync` in `~/.config/dinit.d`
and drop the `run-as` and `env-file` lines.

### Without an init system

wa starts it by itself (see above). To run it yourself instead, set
`WA_SYNC_AUTOSTART=0` and keep it in a terminal multiplexer or in the
background:

```sh
tmux new-session -d -s wa-sync wa sync
# or
nohup wa sync >> ~/.local/state/wa/sync.log 2>&1 &
```

It stops on `SIGTERM`, `SIGINT` or `SIGHUP`, stopping wacli first. wacli
never outlives it.

## Checking

```sh
wa status   # "wa_sync": running, paused, linked, restarts, autostarted
```

If wa reports that the store is held by a wacli that `wa sync` does not run,
another `wacli sync` is running on its own (an old service, a terminal):
stop it and keep only `wa sync`.
