package tui

// Image and video viewer. Under X11 or Wayland mpv opens a full-screen
// window. On a bare Linux console it draws straight on the display through
// DRM/KMS (--vo=gpu --gpu-context=drm), rotated like the console, which
// needs no display server: DRM must be free, as it is with the kernel's
// fbcon or with kmscon run with no-drm. Either way wa keeps the keyboard and
// drives mpv over its JSON IPC socket.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Nibblex/wa/internal/i18n"
	"github.com/Nibblex/wa/internal/wacli"
)

// sysfs and devfs roots, replaced in tests.
var (
	sysRoot = "/sys"
	devRoot = "/dev"
)

// drmDisplay finds the DRM card driving a connected output (a render-only
// GPU has none) and the console's rotation in degrees, from fbcon.
func drmDisplay() (card string, rotate int, ok bool) {
	statuses, _ := filepath.Glob(filepath.Join(sysRoot, "class/drm/card*-*/status"))
	sort.Strings(statuses)
	for _, st := range statuses {
		b, err := os.ReadFile(st)
		if err != nil || strings.TrimSpace(string(b)) != "connected" {
			continue
		}
		name, _, _ := strings.Cut(filepath.Base(filepath.Dir(st)), "-") // "card1-DSI-1" -> "card1"
		dev := filepath.Join(devRoot, "dri", name)
		if _, err := os.Stat(dev); err == nil {
			card = dev
			break
		}
	}
	if card == "" {
		return "", 0, false
	}
	// fbcon=rotate:N turns the console N quarter turns clockwise.
	if b, err := os.ReadFile(filepath.Join(sysRoot, "class/graphics/fbcon/rotate")); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n >= 0 && n <= 3 {
			rotate = n * 90
		}
	}
	return card, rotate, true
}

type viewKind int

const (
	viewImage viewKind = iota
	viewVideo
	viewLoop // WhatsApp GIFs are short silent MP4s
)

// mediaNoun names a kind of media for the interface, untranslated: alone
// ("photo") and with a demonstrative ("this photo"), which languages with
// grammatical gender need as a whole.
type mediaNoun struct{ name, this string }

var (
	nounPhoto   = mediaNoun{i18n.Mark("photo"), i18n.Mark("this photo")}
	nounSticker = mediaNoun{i18n.Mark("sticker"), i18n.Mark("this sticker")}
	nounVideo   = mediaNoun{i18n.Mark("video"), i18n.Mark("this video")}
	nounGIF     = mediaNoun{i18n.Mark("GIF"), i18n.Mark("this GIF")}
	nounImage   = mediaNoun{i18n.Mark("image"), i18n.Mark("this image")}
)

// viewable reports whether a message can be shown, and how.
func viewable(msg wacli.Message) (viewKind, mediaNoun, bool) {
	if msg.Deleted() {
		return 0, mediaNoun{}, false
	}
	mime := strings.ToLower(msg.MimeType)
	switch msg.MediaType {
	case "image":
		return viewImage, nounPhoto, true
	case "sticker":
		return viewImage, nounSticker, true
	case "video":
		return viewVideo, nounVideo, true
	case "gif":
		return viewLoop, nounGIF, true
	case "document":
		switch {
		case strings.HasPrefix(mime, "image/"):
			return viewImage, nounImage, true
		case strings.HasPrefix(mime, "video/"):
			return viewVideo, nounVideo, true
		}
	}
	return 0, mediaNoun{}, false
}

// displayArgs picks how mpv shows pictures: $WA_MPV_ARGS when set, a
// full-screen window under X11/Wayland, otherwise the console's DRM output.
func displayArgs() ([]string, error) {
	if s := strings.TrimSpace(os.Getenv("WA_MPV_ARGS")); s != "" {
		return strings.Fields(s), nil
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("DISPLAY") != "" {
		return []string{"--fs"}, nil
	}
	if card, rotate, ok := drmDisplay(); ok {
		args := []string{"--vo=gpu", "--gpu-context=drm", "--drm-device=" + card}
		if rotate != 0 {
			args = append(args, "--video-rotate="+strconv.Itoa(rotate))
		}
		return args, nil
	}
	return nil, errors.New(tr("could not find a display to show pictures on (%s); set WA_MPV_ARGS", "/dev/dri"))
}

// viewer owns at most one mpv showing a picture. Model copies share it.
type viewer struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	sock   string
	closed bool // closed by wa, so its exit is not an error
}

// viewState is what the TUI tracks; gen tells stale messages apart.
type viewState struct {
	gen     int
	msgID   string
	kind    viewKind
	noun    mediaNoun
	who     string
	showing bool // false while downloading
	paused  bool
}

type viewReadyMsg struct {
	gen  int
	path string
	err  error
}

type viewDoneMsg struct {
	gen int
	err string // why mpv failed; empty when it ended normally or was closed
}

func runtimeDir() string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return dir
	}
	return os.TempDir()
}

// pruneSockets removes IPC sockets left by wa processes that no longer exist
// (mpv does not remove its socket, and a killed wa cannot).
func pruneSockets() {
	matches, _ := filepath.Glob(filepath.Join(runtimeDir(), "wa-mpv-*.sock"))
	for _, p := range matches {
		var pid, gen int
		if _, err := fmt.Sscanf(filepath.Base(p), "wa-mpv-%d-%d.sock", &pid, &gen); err != nil || pid == os.Getpid() {
			continue
		}
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			_ = os.Remove(p)
		}
	}
}

func (v *viewer) start(gen int, path string, kind viewKind) (*exec.Cmd, *bytes.Buffer, string, error) {
	v.stop()
	display, err := displayArgs()
	if err != nil {
		return nil, nil, "", err
	}
	sock := filepath.Join(runtimeDir(), fmt.Sprintf("wa-mpv-%d-%d.sock", os.Getpid(), gen))
	// Not --no-terminal: it also silences the errors wa reports. mpv reads
	// no keys (wa drives it over IPC) and prints only errors, to a buffer.
	args := append(display,
		"--input-terminal=no", "--msg-level=all=error", "--term-osd=no", "--title=wa",
		"--input-ipc-server="+sock, "--osd-level=1", "--osd-duration=1500")
	switch kind {
	case viewImage:
		args = append(args, "--image-display-duration=inf")
	case viewLoop:
		args = append(args, "--loop-file=inf", "--mute=yes")
	}
	args = append(args, "--", path)

	cmd := exec.Command("mpv", args...)
	if p := strings.TrimSpace(os.Getenv("WA_VIEWER")); p != "" { // tests
		cmd = exec.Command(p, args...)
	}
	// mpv prints its messages on stdout; keep both streams, off the TUI's terminal.
	output := &bytes.Buffer{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, output, output
	cmd.SysProcAttr = childAttrs()
	if err := cmd.Start(); err != nil {
		return nil, nil, "", errors.New(tr("could not start mpv: %v", err))
	}
	v.mu.Lock()
	v.cmd, v.sock, v.closed = cmd, sock, false
	v.mu.Unlock()
	return cmd, output, sock, nil
}

// stop closes the picture, if any.
func (v *viewer) stop() {
	v.mu.Lock()
	cmd, sock := v.cmd, v.sock
	v.cmd, v.closed = nil, true
	v.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	if sock != "" {
		_ = os.Remove(sock)
	}
}

// wasClosed reports whether wa closed the viewer itself.
func (v *viewer) wasClosed() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.closed
}

// send runs one mpv command over IPC; failures are ignored (mpv may still be
// starting, or already gone).
func (v *viewer) send(args ...any) {
	v.mu.Lock()
	sock := v.sock
	v.mu.Unlock()
	if sock == "" {
		return
	}
	conn, err := net.DialTimeout("unix", sock, 300*time.Millisecond)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
	b, _ := json.Marshal(map[string]any{"command": args})
	_, _ = conn.Write(append(b, '\n'))
}

// viewSelected shows the selected image or video.
func (m Model) viewSelected(msg wacli.Message) (tea.Model, tea.Cmd) {
	kind, noun, ok := viewable(msg)
	if !ok {
		return m, nil
	}
	if m.guardBusy() {
		return m, nil
	}
	if kind == viewVideo && m.audio != nil { // one sound at a time
		m.player.stop()
		m.audio = nil
	}
	who := tr("you")
	if !msg.FromMe {
		who = oneLine(msg.SenderName)
		if who == "" {
			who = wacli.ShortJID(msg.SenderJID)
		}
	}
	m.viewGen++
	m.view = &viewState{gen: m.viewGen, msgID: msg.MsgID, kind: kind, noun: noun, who: who}
	m.renderMessages()
	wa, gen := m.wa, m.viewGen
	return m, func() tea.Msg {
		path, err := fetchMedia(wa, msg, noun.this)
		return viewReadyMsg{gen: gen, path: path, err: err}
	}
}

func (m Model) onViewReady(msg viewReadyMsg) (tea.Model, tea.Cmd) {
	if m.view == nil || m.view.gen != msg.gen {
		return m, nil // cancelled meanwhile
	}
	if msg.err != nil {
		m.view = nil
		m.renderMessages()
		m.setNote(tr("could not download: %v", msg.err), true)
		return m, nil
	}
	cmd, output, sock, err := m.viewer.start(msg.gen, msg.path, m.view.kind)
	if err != nil {
		m.view = nil
		m.renderMessages()
		m.setNote(err.Error(), true)
		return m, nil
	}
	m.view.showing = true
	m.renderMessages()
	v, gen := m.viewer, msg.gen
	return m, func() tea.Msg {
		err := cmd.Wait()
		_ = os.Remove(sock)
		if err == nil || v.wasClosed() {
			return viewDoneMsg{gen: gen}
		}
		return viewDoneMsg{gen: gen, err: mpvReason(output.String(), err)}
	}
}

func (m Model) onViewDone(msg viewDoneMsg) (tea.Model, tea.Cmd) {
	if m.view == nil || m.view.gen != msg.gen {
		return m, nil
	}
	m.view = nil
	m.renderMessages()
	if msg.err != "" {
		m.setNote(tr("mpv could not show it: %s", msg.err), true)
	}
	return m, tea.ClearScreen // the panel goes back to the console: repaint it
}

// mpvReason is the last meaningful error line mpv printed. The DRM context
// always complains that it cannot set up VT switching from a pty; that is
// harmless and never the reason.
func mpvReason(output string, err error) string {
	var last string
	lines := strings.Split(strings.TrimSpace(output), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" || strings.Contains(l, "VT") {
			continue
		}
		low := strings.ToLower(l)
		if strings.Contains(low, "error") || strings.Contains(low, "fail") || strings.Contains(low, "not found") {
			return l // the cause, rather than mpv's closing summary
		}
		if last == "" {
			last = l
		}
	}
	if last != "" {
		return last
	}
	return err.Error()
}

// viewKey handles the keyboard while a picture is downloading or on screen.
func (m Model) viewKey(k string) (tea.Model, tea.Cmd) {
	switch k {
	case "esc", "q", "enter", "backspace":
		m.viewer.stop()
		m.view = nil
		m.renderMessages()
		return m, tea.ClearScreen
	}
	if !m.view.showing || m.view.kind == viewImage {
		return m, nil
	}
	switch k {
	case "space", "p":
		m.view.paused = !m.view.paused
		m.viewer.send("set_property", "pause", m.view.paused)
	// Exact seeks: WhatsApp clips can have few keyframes, and a keyframe
	// seek forward past the last one would jump to the end and close.
	case "left", "h":
		m.viewer.send("seek", -5, "relative+exact")
	case "right", "l":
		m.viewer.send("seek", 5, "relative+exact")
	case "down", "j":
		m.viewer.send("seek", -30, "relative+exact")
	case "up", "k":
		m.viewer.send("seek", 30, "relative+exact")
	}
	return m, nil
}

// viewLine is the footer while a picture downloads or is on screen.
func (m Model) viewLine() string {
	v := m.view
	what := tr(v.noun.name)
	if !v.showing {
		return tr("⏳ downloading the %s from %s… · esc cancels", what, v.who)
	}
	if v.kind == viewImage {
		return tr("◉ %s from %s on screen · esc closes", what, v.who)
	}
	state := "▶"
	if v.paused {
		state = "⏸"
	}
	return tr("%s %s from %s · space pauses · ←→ 5 s · ↑↓ 30 s · esc closes", state, what, v.who)
}
