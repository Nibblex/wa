package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nibblex/wa/internal/i18n"
	"github.com/Nibblex/wa/internal/wacli"
)

func TestViewable(t *testing.T) {
	cases := []struct {
		msg  wacli.Message
		kind viewKind
		ok   bool
	}{
		{wacli.Message{MediaType: "image", MimeType: "image/jpeg"}, viewImage, true},
		{wacli.Message{MediaType: "sticker", MimeType: "image/webp"}, viewImage, true},
		{wacli.Message{MediaType: "video", MimeType: "video/mp4"}, viewVideo, true},
		{wacli.Message{MediaType: "gif", MimeType: "video/mp4"}, viewLoop, true},
		{wacli.Message{MediaType: "document", MimeType: "image/png"}, viewImage, true},
		{wacli.Message{MediaType: "document", MimeType: "video/quicktime"}, viewVideo, true},
		{wacli.Message{MediaType: "document", MimeType: "application/pdf"}, 0, false},
		{wacli.Message{MediaType: "audio", MimeType: "audio/ogg"}, 0, false},
		{wacli.Message{MediaType: "image", Revoked: true}, 0, false},
		{wacli.Message{Text: "hola"}, 0, false},
	}
	for _, c := range cases {
		kind, _, ok := viewable(c.msg)
		if ok != c.ok || (ok && kind != c.kind) {
			t.Errorf("%s %s: got %v,%v want %v,%v", c.msg.MediaType, c.msg.MimeType, kind, ok, c.kind, c.ok)
		}
	}
}

func TestDisplayArgs(t *testing.T) {
	// A fake machine: card0 renders only, card1 drives a panel, the console
	// is turned a quarter clockwise.
	root := t.TempDir()
	write := func(path, body string) {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("sys/class/drm/card1-HDMI-A-1/status", "disconnected\n")
	write("sys/class/drm/card1-DSI-1/status", "connected\n")
	write("sys/class/graphics/fbcon/rotate", "1\n")
	write("dev/dri/card0", "")
	write("dev/dri/card1", "")
	prevSys, prevDev := sysRoot, devRoot
	sysRoot, devRoot = filepath.Join(root, "sys"), filepath.Join(root, "dev")
	t.Cleanup(func() { sysRoot, devRoot = prevSys, prevDev })

	t.Setenv("WA_MPV_ARGS", "")
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	want := "--vo=gpu --gpu-context=drm --drm-device=" + filepath.Join(root, "dev/dri/card1") + " --video-rotate=90"
	if a, err := displayArgs(); err != nil || strings.Join(a, " ") != want {
		t.Fatalf("drm: %v %v", a, err)
	}
	write("sys/class/graphics/fbcon/rotate", "0\n")
	if a, _ := displayArgs(); strings.Contains(strings.Join(a, " "), "rotate") {
		t.Fatalf("unrotated console must not rotate: %v", a)
	}

	t.Setenv("WAYLAND_DISPLAY", ":1")
	if a, err := displayArgs(); err != nil || strings.Join(a, " ") != "--fs" {
		t.Fatalf("wayland: %v %v", a, err)
	}
	t.Setenv("WA_MPV_ARGS", "--vo=kitty  --vo-kitty-use-shm=yes")
	if a, _ := displayArgs(); len(a) != 2 || a[0] != "--vo=kitty" {
		t.Fatalf("override: %v", a)
	}

	t.Setenv("WA_MPV_ARGS", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	write("sys/class/drm/card1-DSI-1/status", "disconnected\n")
	if _, err := displayArgs(); err == nil || !strings.Contains(err.Error(), "WA_MPV_ARGS") {
		t.Fatalf("no display: %v", err)
	}
}

func TestViewLine(t *testing.T) {
	useLang(t, i18n.English)
	m := Model{view: &viewState{noun: nounPhoto, who: "Ana"}}
	if got := m.viewLine(); got != "⏳ downloading the photo from Ana… · esc cancels" {
		t.Fatalf("%q", got)
	}
	m.view.showing = true
	if got := m.viewLine(); !strings.HasPrefix(got, "◉ photo from Ana on screen") {
		t.Fatalf("%q", got)
	}
	m.view.kind, m.view.noun, m.view.paused = viewVideo, nounVideo, true
	if got := m.viewLine(); !strings.HasPrefix(got, "⏸ video from Ana · space pauses") {
		t.Fatalf("%q", got)
	}

	useLang(t, i18n.Spanish)
	m.view = &viewState{noun: nounPhoto, who: "Ana"}
	if got := m.viewLine(); got != "⏳ descargando foto de Ana… · esc cancela" {
		t.Fatalf("es: %q", got)
	}
	useLang(t, i18n.SpanishAR)
	if got := m.viewLine(); got != "⏳ bajando foto de Ana… · esc cancela" {
		t.Fatalf("es-AR: %q", got)
	}
	m.view.showing = true
	if got := m.viewLine(); !strings.HasPrefix(got, "◉ foto de Ana en pantalla") {
		t.Fatalf("es: %q", got)
	}
}

func TestMpvReason(t *testing.T) {
	stderr := "[vo/gpu/drm] Can't open TTY for VT control: No such device or address\n[vo/gpu/drm] Failed to acquire DRM master: Device or resource busy\n[vo/gpu/drm] Failed to set up VT switcher. Terminal switching will be unavailable.\n"
	if got := mpvReason(stderr, errors.New("exit status 1")); got != "[vo/gpu/drm] Failed to acquire DRM master: Device or resource busy" {
		t.Fatalf("%q", got)
	}
	vo := "[vo] Video output noexiste not found!\nError opening/initializing the selected video_out (--vo) device.\nNo video or audio streams selected.\n"
	if got := mpvReason(vo, errors.New("exit status 2")); got != "Error opening/initializing the selected video_out (--vo) device." {
		t.Fatalf("%q", got)
	}
	if got := mpvReason("Exiting... (Quit)\n", errors.New("x")); got != "Exiting... (Quit)" {
		t.Fatalf("%q", got)
	}
	if got := mpvReason("", errors.New("exit status 2")); got != "exit status 2" {
		t.Fatalf("%q", got)
	}
}
