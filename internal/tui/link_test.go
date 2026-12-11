package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Nibblex/wa/internal/i18n"
	"github.com/Nibblex/wa/internal/link"
	"github.com/Nibblex/wa/internal/wacli"
)

func press(t *testing.T, m Model, k string) (Model, tea.Cmd) {
	t.Helper()
	var msg tea.KeyPressMsg
	switch k {
	case "enter":
		msg = tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		msg = tea.KeyPressMsg{Code: tea.KeyEscape}
	default:
		msg = tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
	}
	if msg.String() != k {
		t.Fatalf("key %q reads as %q", k, msg.String())
	}
	nm, cmd := m.Update(msg)
	return nm.(Model), cmd
}

// unlinked is a TUI that knows WhatsApp is not linked.
func unlinked(t *testing.T, w, h int) Model {
	t.Helper()
	useLang(t, i18n.English)
	m := New(nil)
	m.width, m.height = w, h
	m.layout()
	m.status = &wacli.Status{}
	return m
}

// qrPayload is as long as a real one, so it makes a 61-module code.
var qrPayload = "2@" + strings.Repeat("x", 138) + "," + strings.Repeat("A", 44) + "," + strings.Repeat("B", 44) + "," + strings.Repeat("C", 44) + ",1"

func linkEvent(m Model, ev wacli.AuthEvent) Model {
	closed := make(chan tea.Msg)
	close(closed)
	nm, _ := m.Update(linkEventMsg{gen: m.linkGen, ev: ev, ch: closed})
	return nm.(Model)
}

func TestNotLinkedPointsToC(t *testing.T) {
	m := unlinked(t, 120, 30)
	m.renderMessages()
	if h := m.renderHeader(); !strings.Contains(h, "not linked · c links it") {
		t.Errorf("header %q", h)
	}
	if f := m.renderFooter(); !strings.Contains(f, "c link this device") {
		t.Errorf("footer %q", f)
	}
	if v := m.vp.View(); !strings.Contains(v, "Press c to link this device") {
		t.Errorf("pane %q", v)
	}
	m.status = &wacli.Status{Authenticated: true}
	m, _ = press(t, m, "c")
	if m.link != nil || m.note != "WhatsApp is already linked" {
		t.Fatalf("linked: screen %v note %q", m.link != nil, m.note)
	}
}

func TestLinkNumberIsChecked(t *testing.T) {
	m := unlinked(t, 120, 30)
	m, _ = press(t, m, "c")
	if m.link == nil || m.link.phase != linkMenu || !strings.Contains(m.render(), "Link this device to WhatsApp") {
		t.Fatal("c did not open the linking screen")
	}
	m, _ = press(t, m, "n")
	if m.link.phase != linkNumber {
		t.Fatalf("phase %v", m.link.phase)
	}
	for _, k := range []string{"1", "2", "3"} {
		m, _ = press(t, m, k)
	}
	gen := m.linkGen
	m, _ = press(t, m, "enter")
	if m.link.phase != linkNumber || m.link.err == "" || m.linkGen != gen {
		t.Fatalf("a bad number started linking: %+v", m.link)
	}
	if !strings.Contains(m.render(), "country code, like +44") {
		t.Fatal("no hint about the number")
	}
	m, _ = press(t, m, "esc")
	if m.link.phase != linkMenu {
		t.Fatal("esc did not go back to the menu")
	}
	m, _ = press(t, m, "esc")
	if m.link != nil {
		t.Fatal("esc did not close the screen")
	}
}

// From the key to wacli and back: here wacli reports a link made meanwhile.
func TestLinkRunsThroughPackageLink(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "wacli")
	script := "#!/bin/sh\necho '{\"success\":true,\"data\":{\"authenticated\":true,\"linked_jid\":\"5491112345678@s.whatsapp.net\"}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	m := unlinked(t, 120, 30)
	wa := wacli.New()
	wa.Bin = bin
	m.linker = &link.Runner{WA: wa, Socket: filepath.Join(dir, "sync.sock")}
	m, _ = press(t, m, "c")
	m, cmd := press(t, m, "enter")
	if m.link.phase != linkWaiting || cmd == nil {
		t.Fatalf("phase %v", m.link.phase)
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		nm, _ := m.Update(msg)
		m = nm.(Model)
	case <-time.After(10 * time.Second):
		t.Fatal("no answer from the attempt")
	}
	if m.link != nil || m.note != "WhatsApp is already linked" {
		t.Fatalf("screen %v note %q", m.link != nil, m.note)
	}
}

func TestQRInTheTerminalWhenItFits(t *testing.T) {
	m := unlinked(t, 120, 40)
	m, _ = press(t, m, "c")
	m.linkGen++ // as startLink would
	m.link.phase = linkWaiting
	m = linkEvent(m, wacli.AuthEvent{Kind: wacli.AuthQR, Code: qrPayload})
	if m.link.onViewer || m.link.qr == nil {
		t.Fatalf("onViewer %v", m.link.onViewer)
	}
	out := m.render()
	if n := strings.Count(out, qrInkForTest()); n != 33 {
		t.Fatalf("%d QR lines on screen", n)
	}
	if len(strings.Split(out, "\n")) != 40 {
		t.Fatalf("screen has %d lines", len(strings.Split(out, "\n")))
	}
}

func qrInkForTest() string {
	q, _ := link.NewQR("x")
	l := q.Lines(0)[0]
	return l[:strings.IndexByte(l[1:], 'm')+2]
}

// Too big for the terminal: the QR goes to the picture viewer, as an image
// that only the user can read, and everything goes away once linked.
func TestQROnTheViewerWhenTooBig(t *testing.T) {
	run := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", run)
	t.Setenv("WA_MPV_ARGS", "--vo=null")
	viewer := filepath.Join(run, "viewer")
	if err := os.WriteFile(viewer, []byte("#!/bin/sh\necho \"$@\" >> \""+run+"/viewer-args\"\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WA_VIEWER", viewer)

	m := unlinked(t, 98, 30) // this panel: 65×35 does not fit
	m, _ = press(t, m, "c")
	m.linkGen++
	m = linkEvent(m, wacli.AuthEvent{Kind: wacli.AuthQR, Code: qrPayload})
	if !m.link.onViewer {
		t.Fatalf("not on the viewer: %q", m.link.viewerErr)
	}
	pngs := func() []string { p, _ := filepath.Glob(filepath.Join(run, "wa-qr-*.png")); return p }
	if p := pngs(); len(p) != 1 {
		t.Fatalf("images %v", p)
	} else if st, err := os.Stat(p[0]); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("image mode %v %v", st.Mode(), err)
	}
	if !strings.Contains(m.render(), "full size") {
		t.Fatal("the screen does not say where the QR is")
	}
	m = linkEvent(m, wacli.AuthEvent{Kind: wacli.AuthQR, Code: qrPayload + "x"})
	if p := pngs(); len(p) != 2 {
		t.Fatalf("after a new code: %v", p)
	}
	m = linkEvent(m, wacli.AuthEvent{Kind: wacli.AuthQR, Code: qrPayload + "y"})
	if p := pngs(); len(p) != 2 {
		t.Fatalf("old images kept: %v", p)
	}

	m = linkEvent(m, wacli.AuthEvent{Kind: wacli.AuthLinked})
	if m.link != nil || !m.linking || !strings.Contains(m.busy, "linked") {
		t.Fatalf("after pairing: screen %v linking %v busy %q", m.link != nil, m.linking, m.busy)
	}
	if p := pngs(); len(p) != 0 {
		t.Fatalf("images left: %v", p)
	}
	if !m.viewer.wasClosed() {
		t.Fatal("viewer left open")
	}
	m = linkEvent(m, wacli.AuthEvent{Kind: wacli.AuthProgress, Messages: 40})
	if !strings.Contains(m.busy, "40") || !m.guardBusy() {
		t.Fatalf("busy %q", m.busy)
	}
	nm, _ := m.Update(linkDoneMsg{gen: m.linkGen, res: link.Result{Messages: 40, Supervised: true}})
	m = nm.(Model)
	if m.linking || m.busy != "" || !strings.Contains(m.note, "WhatsApp linked · 40 messages · wa sync keeps it online") {
		t.Fatalf("done: linking %v busy %q note %q", m.linking, m.busy, m.note)
	}
}

func TestQRWithoutViewerExplains(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("WA_MPV_ARGS", "--vo=null")
	t.Setenv("WA_VIEWER", filepath.Join(t.TempDir(), "no-such-viewer"))
	m := unlinked(t, 98, 30)
	m, _ = press(t, m, "c")
	m.linkGen++
	m = linkEvent(m, wacli.AuthEvent{Kind: wacli.AuthQR, Code: qrPayload})
	out := m.render()
	if m.link.onViewer || !strings.Contains(out, "needs 65×35 characters and the terminal has 98×30") || !strings.Contains(out, "cannot go full screen") {
		t.Fatalf("screen:\n%s", out)
	}
	// n switches to the phone number.
	m, _ = press(t, m, "n")
	if m.link.phase != linkNumber || m.link.qr != nil {
		t.Fatalf("phase %v", m.link.phase)
	}
}

func TestStaleLinkStepsAreIgnored(t *testing.T) {
	m := unlinked(t, 120, 40)
	m, _ = press(t, m, "c")
	m.linkGen++
	closed := make(chan tea.Msg)
	close(closed)
	nm, _ := m.Update(linkEventMsg{gen: m.linkGen - 1, ev: wacli.AuthEvent{Kind: wacli.AuthPairCode, Code: "OLD1-CODE"}, ch: closed})
	m = nm.(Model)
	if m.link.code != "" {
		t.Fatal("a cancelled attempt changed the screen")
	}
	nm, _ = m.Update(linkDoneMsg{gen: m.linkGen - 1, err: context.Canceled})
	if nm.(Model).link == nil {
		t.Fatal("a cancelled attempt closed the screen")
	}
	m = linkEvent(m, wacli.AuthEvent{Kind: wacli.AuthPairCode, Code: "ABCD-EFGH"})
	if !strings.Contains(m.render(), "ABCD-EFGH") {
		t.Fatal("pairing code not shown")
	}
	nm, _ = m.Update(linkDoneMsg{gen: m.linkGen, err: wacli.ErrAuthExpired})
	m = nm.(Model)
	if m.link.phase != linkFailed || !strings.Contains(m.render(), "expired") {
		t.Fatalf("phase %v", m.link.phase)
	}
}

// Before the first link there is no mirror: an empty list, not an error.
func TestNoMirrorYetIsNotAnError(t *testing.T) {
	m := unlinked(t, 120, 30)
	m.storeDir = t.TempDir()
	nm, _ := m.Update(chatsMsg{err: os.ErrNotExist})
	if m = nm.(Model); m.note != "" {
		t.Fatalf("note %q", m.note)
	}
	if err := os.WriteFile(filepath.Join(m.storeDir, "wacli.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	nm, _ = m.Update(chatsMsg{err: os.ErrPermission})
	if m = nm.(Model); !m.noteErr {
		t.Fatal("a real read error went unreported")
	}
}
