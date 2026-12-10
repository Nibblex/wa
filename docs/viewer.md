# Voice notes, photos and videos

In message mode (`m` in the chat list), select a `[audio]`, `[photo]`,
`[video]`, `[GIF]` or `[sticker]` and press `enter`. A document whose MIME
type is an image or a video opens the same way.

wa downloads the file into its cache (`~/.cache/wa/media`), then hands it to
[mpv](https://mpv.io). A second open is instant. Files older than 30 days, or
beyond 500 MB in total, are pruned when wa starts.

## Voice notes

Audio plays in the background with
`mpv --no-config --no-video --no-terminal`; the footer shows
`▶ Alice 0:03 / 0:07` (the length needs `ffprobe`). `p` stops it from the
chat list or message mode, and quitting wa stops it too. `$WA_PLAYER`
replaces mpv; without mpv wa falls back to `ffplay`.

## Photos and videos

Pictures and videos open full screen. wa keeps the keyboard and drives mpv
over its JSON IPC socket:

| Key | Does |
|---|---|
| `esc`, `q`, `enter` | close and return to wa |
| `space` | pause or resume (videos) |
| `←` `→` | seek 5 s back or forward |
| `↓` `↑` | seek 30 s back or forward |

A video returns to wa by itself when it ends; GIFs loop, muted.

### Where the picture shows

wa picks the first that applies:

1. **`$WA_MPV_ARGS`**, split on spaces, replaces the display flags entirely.
2. **A display server** (`$WAYLAND_DISPLAY` or `$DISPLAY` set): an mpv window
   with `--fs`.
3. **A bare Linux console**: mpv draws straight on the screen through DRM/KMS,
   with no X11 or Wayland:

   ```text
   --vo=gpu --gpu-context=drm --drm-device=/dev/dri/cardN [--video-rotate=D]
   ```

   `cardN` is the first DRM card with a connected output, from
   `/sys/class/drm/cardN-*/status` (render-only GPUs have no outputs). `D`
   follows the console's rotation, `/sys/class/graphics/fbcon/rotate`
   (`fbcon=rotate:1` gives 90°), so a rotated panel shows pictures the right
   way up.

For the DRM path:

- you need access to `/dev/dri/cardN`, usually through the `video` group;
- nothing else may hold the display as DRM master. The kernel console (fbcon)
  is fine. kmscon must run with `no-drm`, so
  it draws on the framebuffer and leaves DRM free. A running X server, Wayland
  compositor or another fullscreen mpv blocks it;
- the picture covers the whole screen; closing it brings the console back.
  Over SSH it still shows on the machine's own screen.

### Overrides

`WA_MPV_ARGS` takes any mpv flags. Some useful ones:

```sh
# Terminals with graphics support, inside the terminal itself
WA_MPV_ARGS="--vo=kitty --vo-kitty-use-shm=yes" wa
WA_MPV_ARGS="--vo=sixel" wa
# A specific DRM card and rotation
WA_MPV_ARGS="--vo=gpu --gpu-context=drm --drm-device=/dev/dri/card0 --video-rotate=270" wa
# A window that is not full screen
WA_MPV_ARGS="--geometry=50%" wa
```

Your `~/.config/mpv/mpv.conf` applies as usual (hardware decoding, profiles…).

### Safety

mpv runs in its own process group with `Pdeathsig`, and wa handles `SIGHUP`
and `SIGTERM`: closing the terminal, killing wa, even `kill -9`, never leaves
a picture covering the screen or audio playing.

## Troubleshooting

wa shows mpv's own error when it fails. The usual ones:

| Message | Cause |
|---|---|
| `Failed to acquire DRM master` / `Device or resource busy` | something else owns the display: an X server, a compositor, kmscon without `no-drm`, another mpv |
| `Permission denied` on `/dev/dri/card…` | add your user to the `video` group |
| `could not find a display to show pictures on` | no display server and no connected DRM output; set `WA_MPV_ARGS` |
| `WhatsApp no longer keeps this photo …` | the media is older than about two weeks; see the README |

mpv also prints `Failed to set up VT switcher` when started from a terminal
emulator or tmux. It is harmless, and wa ignores it.
