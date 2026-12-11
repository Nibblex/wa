# Running wa sync

`wa sync` keeps WhatsApp online for wa. It runs `wacli sync --follow`,
restarts it when it exits, waits quietly while WhatsApp is not linked, and
pauses it for a second or two when wa needs wacli's store lock. Any init
system can run it, and so can a terminal. Start it before linking with
`wa auth` (or `c` in the TUI): it takes over the session as soon as the phone
is linked.

It needs to know whose WhatsApp it serves, so run it **as your user with your
`HOME`**: wacli keeps its store in `~/.local/state/wacli`, and wa finds
`wa sync` through `~/.local/state/wa/sync.sock`. Make sure `wacli` is on its
`PATH` (or set `WA_WACLI_BIN`). Arguments after `--` go to wacli, for example
`wa sync -- --download-media`.

Only one `wa sync` runs per user; a second one exits with an error. Its
output (wacli's included) goes to stderr, where the init system's logger
picks it up.

| Init | File | Tested |
|---|---|---|
| systemd (user unit) | [systemd/wa-sync.service](systemd/wa-sync.service) | on a real system with a live session |
| OpenRC | [openrc/wa-sync](openrc/wa-sync) | in a container (Alpine 3.25, OpenRC 0.64) |
| runit | [runit/wa-sync/](runit/wa-sync/) | in a container (Alpine 3.25, runit 2.3) |
| s6 | [s6/wa-sync/](s6/wa-sync/) | in a container (Alpine 3.25, s6 2.15) |
| dinit | [dinit/wa-sync](dinit/wa-sync) | in a container (Alpine 3.25, dinit 0.22) |
| none | see below | on a real system |

The container tests ([test/inits](../test/inits/)) start each init as PID 1
with these very files and a fake wacli, then check that the init starts
`wa sync`, that a store-lock operation pauses and resumes it, that a crashed
wacli and a killed `wa sync` both come back without leftovers, and that
stopping and starting the service works.

## systemd

A user unit, so no root is needed except for lingering:

```sh
install -Dm644 systemd/wa-sync.service ~/.config/systemd/user/wa-sync.service
systemctl --user daemon-reload
systemctl --user enable --now wa-sync
sudo loginctl enable-linger "$USER"   # keep it running without a login session
journalctl --user -u wa-sync -f       # its log
```

The unit expects wa in `~/.local/bin`; edit `ExecStart` otherwise.

## OpenRC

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

## runit

Set `WA_SYNC_USER` in `runit/wa-sync/run`, then:

```sh
sudo cp -r runit/wa-sync /etc/sv/
sudo ln -s /etc/sv/wa-sync /var/service/   # /etc/service or /service on some systems
sudo sv status wa-sync
```

The `log/` service keeps the output in `/var/log/wa-sync/current`.

## s6

Set `WA_SYNC_USER` in `s6/wa-sync/run` and copy the directory into your scan
directory (for plain `s6-svscan`), or add it to your s6-rc source directory;
the `type` file marks it as a longrun.

```sh
sudo cp -r s6/wa-sync /run/service/      # or your scan directory
sudo s6-svc -u /run/service/wa-sync
```

## dinit

Set `run-as` in `dinit/wa-sync` and `HOME` in `dinit/wa-sync.env`, then:

```sh
sudo install -Dm644 dinit/wa-sync dinit/wa-sync.env -t /etc/dinit.d/
sudo dinitctl enable wa-sync
```

With a per-user dinit (`dinit --user`), put `wa-sync` in `~/.config/dinit.d`
and drop the `run-as` and `env-file` lines.

## Without an init system

Run it in a terminal multiplexer, or in the background:

```sh
tmux new-session -d -s wa-sync wa sync
# or
nohup wa sync >> ~/.local/state/wa/sync.log 2>&1 &
```

It stops on `SIGTERM`, `SIGINT` or `SIGHUP`, stopping wacli first. Nothing
restarts it if it dies, but wacli never outlives it.

## Checking

```sh
wa status   # "wa_sync": running, paused, linked, restarts
```

If wa reports that the store is held by a wacli that `wa sync` does not run,
another `wacli sync` is running on its own (an old service, a terminal):
stop it and keep only `wa sync`.
