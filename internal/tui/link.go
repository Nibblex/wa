package tui

// Linking this device. c opens a screen that runs `wacli auth` through
// package link (which pauses wa sync meanwhile) and shows what the phone
// needs: a QR code, drawn in the terminal when it fits and otherwise full
// screen through the picture viewer, or an 8-character pairing code. Once the
// phone pairs, the screen closes and the chats fill in while wacli brings
// the recent history.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Nibblex/wa/internal/i18n"
	"github.com/Nibblex/wa/internal/link"
	"github.com/Nibblex/wa/internal/wacli"
)

type linkPhase int

const (
	linkMenu    linkPhase = iota // QR code or phone number?
	linkNumber                   // typing the phone number
	linkWaiting                  // wacli is asking WhatsApp for a code
	linkShowing                  // a QR or pairing code is on screen
	linkFailed                   // it ended without linking; enter tries again
)

// qrQuiet is the light margin around a QR drawn in the terminal, in modules.
const qrQuiet = 2

type linkState struct {
	phase   linkPhase
	number  textinput.Model
	byPhone bool   // the current attempt pairs by phone number
	phone   string // its number, digits only
	qr      *link.QR
	code    string // pairing code
	err     string

	onViewer  bool   // the QR is on the picture viewer
	viewerGen int    // its viewer generation
	viewerOff bool   // the viewer was closed or failed: do not reopen it by itself
	viewerErr string // why it could not show the QR
	qrFiles   []string
	qrFileSeq int
}

// linkJob runs one `wacli auth` at a time (it needs the store lock); model
// copies share it.
type linkJob struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// start cancels the running attempt, if any, and runs the next one after it.
func (j *linkJob) start(run func(context.Context)) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	j.mu.Lock()
	prevCancel, prevDone := j.cancel, j.done
	j.cancel, j.done = cancel, done
	j.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}
	go func() {
		defer close(done)
		if prevDone != nil {
			<-prevDone
		}
		run(ctx)
	}()
}

// abort cancels the running attempt without waiting for it.
func (j *linkJob) abort() {
	j.mu.Lock()
	cancel := j.cancel
	j.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// stop cancels the running attempt and waits a while for wacli to stop, so
// it never outlives wa.
func (j *linkJob) stop() {
	j.mu.Lock()
	cancel, done := j.cancel, j.done
	j.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}

type linkEventMsg struct {
	gen int
	ev  wacli.AuthEvent
	ch  <-chan tea.Msg
}

type linkDoneMsg struct {
	gen int
	res link.Result
	err error
}

type linkViewerDoneMsg struct {
	gen int
	err string
}

// nextLink reads the attempt's next step; the channel closes after the last.
func nextLink(ch <-chan tea.Msg) tea.Cmd {
	return func() tea.Msg {
		if msg, ok := <-ch; ok {
			return msg
		}
		return nil
	}
}

// openLink opens the linking screen.
func (m Model) openLink() (tea.Model, tea.Cmd) {
	if m.linking || m.guardBusy() {
		return m, nil
	}
	if st := m.status; st != nil && st.Authenticated && !st.SessionRevoked {
		m.setNote(tr("WhatsApp is already linked"), false)
		return m, nil
	}
	in := textinput.New()
	in.Prompt = "+ "
	in.Placeholder = "44 7700 900123"
	in.CharLimit = 24
	in.SetWidth(24)
	m.link = &linkState{phase: linkMenu, number: in}
	if m.status != nil {
		if p := link.PhoneOf(m.status.LinkedJID); p != "" {
			m.link.number.SetValue(p)
			m.link.number.CursorEnd()
		}
		if m.status.SessionRevoked {
			m.link.phase, m.link.err = linkFailed, tr(revokedText)
		}
	}
	return m, nil
}

var revokedText = i18n.Mark("This device was unlinked from the phone, and wacli still keeps that session. Clear it in a terminal with:\n\n  wacli auth logout\n\nthen try again.")

// startLink starts an attempt: by QR code, or by phone number when phone is
// set.
func (m Model) startLink(phone string) (tea.Model, tea.Cmd) {
	l := m.link
	m.closeQRViewer()
	l.phase, l.byPhone, l.phone = linkWaiting, phone != "", phone
	l.qr, l.code, l.err, l.viewerOff, l.viewerErr = nil, "", "", false, ""
	l.number.Blur()

	m.linkGen++
	gen, runner := m.linkGen, m.linker
	ch := make(chan tea.Msg, 8)
	m.linkJob.start(func(ctx context.Context) {
		defer close(ch)
		send := func(msg tea.Msg) {
			select {
			case ch <- msg:
			case <-ctx.Done(): // nobody may be reading any more
			}
		}
		res, err := runner.Link(ctx, wacli.AuthOptions{Phone: phone}, func(ev wacli.AuthEvent) {
			send(linkEventMsg{gen: gen, ev: ev, ch: ch})
		})
		select { // the result matters even after a cancel (the phone may have paired)
		case ch <- linkDoneMsg{gen: gen, res: res, err: err}:
		case <-time.After(5 * time.Second):
		}
	})
	return m, nextLink(ch)
}

// cancelLink stops the attempt and closes the screen.
func (m *Model) cancelLink() tea.Cmd {
	m.linkJob.abort()
	m.linkGen++ // what the cancelled attempt still says is stale
	viewer := m.link != nil && m.link.onViewer
	m.closeQRViewer()
	m.link = nil
	if viewer {
		return tea.ClearScreen // the panel goes back to the console: repaint it
	}
	return nil
}

func (m Model) onLinkEvent(msg linkEventMsg) (tea.Model, tea.Cmd) {
	next := nextLink(msg.ch)
	if msg.gen != m.linkGen {
		return m, next
	}
	ev := msg.ev
	switch ev.Kind {
	case wacli.AuthQR:
		if m.link == nil {
			return m, next
		}
		q, err := link.NewQR(ev.Code)
		if err != nil {
			m.link.err = err.Error()
			return m, next
		}
		m.link.qr, m.link.phase = q, linkShowing
		show := m.showQR()
		return m, tea.Batch(next, show)
	case wacli.AuthPairCode:
		if m.link != nil {
			m.link.code, m.link.phase = ev.Code, linkShowing
		}
	case wacli.AuthLinked:
		// Paired: back to the chats while the recent history arrives.
		var clear tea.Cmd
		if m.link != nil && m.link.onViewer {
			clear = tea.ClearScreen
		}
		m.closeQRViewer()
		m.link, m.linking = nil, true
		m.busy = tr("✓ linked · bringing the recent messages…")
		return m, tea.Batch(next, clear, m.loadStatus())
	case wacli.AuthProgress:
		if m.linking {
			m.busy = tr("✓ linked · bringing the recent messages: %d", ev.Messages)
		}
	}
	return m, next
}

func (m Model) onLinkDone(msg linkDoneMsg) (tea.Model, tea.Cmd) {
	if msg.gen != m.linkGen {
		return m, nil
	}
	paired := m.linking
	if paired {
		m.linking, m.busy = false, ""
	}
	reload := tea.Batch(m.loadStatus(), m.refresh())
	var already *link.AlreadyLinkedError
	err := msg.err
	switch {
	case err == nil:
		m.cancelLinkScreen()
		if msg.res.Supervised {
			m.setNote(tr("✓ WhatsApp linked · %d messages · wa sync keeps it online", msg.res.Messages), false)
		} else {
			m.setNote(tr("✓ WhatsApp linked · %d messages · run wa sync to keep it online", msg.res.Messages), false)
		}
		return m, reload
	case errors.As(err, &already):
		m.cancelLinkScreen()
		m.setNote(tr("WhatsApp is already linked"), false)
		return m, reload
	case paired:
		// Linked, but wacli stopped before the history went quiet; wa sync
		// brings the rest.
		m.setNote(tr("✓ WhatsApp linked, but the first sync stopped early: %v", err), true)
		return m, reload
	case errors.Is(err, context.Canceled):
		return m, reload
	}
	if m.link == nil {
		m.setNote(tr("could not link: %v", err), true)
		return m, reload
	}
	viewer := m.link.onViewer
	m.closeQRViewer()
	m.link.phase = linkFailed
	switch {
	case errors.Is(err, link.ErrRevoked):
		m.link.err = tr(revokedText)
	case errors.Is(err, wacli.ErrAuthExpired):
		m.link.err = tr("The code expired before the phone used it.")
	default:
		m.link.err = err.Error()
	}
	if viewer {
		return m, tea.Batch(reload, tea.ClearScreen)
	}
	return m, reload
}

// cancelLinkScreen closes the screen after the attempt ended by itself.
func (m *Model) cancelLinkScreen() {
	m.closeQRViewer()
	m.link = nil
}

// ---- the QR code ----------------------------------------------------------------

// qrFits reports whether the QR fits in the terminal, with the title above
// and the hints below.
func (m Model) qrFits() bool {
	if m.link == nil || m.link.qr == nil {
		return false
	}
	cols, rows := m.link.qr.Cells(qrQuiet)
	return cols <= m.width && rows <= m.height-2
}

// showQR shows a new QR code: in the terminal when it fits, otherwise on the
// picture viewer, which takes the whole screen.
func (m *Model) showQR() tea.Cmd {
	l := m.link
	if l.onViewer {
		if path, err := m.writeQR(); err == nil {
			m.viewer.send("loadfile", path, "replace")
			m.pruneQRFiles(2) // mpv may still be reading the previous one
		}
		return nil
	}
	if m.qrFits() || l.viewerOff {
		return nil
	}
	path, err := m.writeQR()
	if err != nil {
		l.viewerErr, l.viewerOff = err.Error(), true
		return nil
	}
	m.viewGen++
	cmd, output, sock, err := m.viewer.start(m.viewGen, path, viewImage)
	if err != nil {
		l.viewerErr, l.viewerOff = err.Error(), true
		return nil
	}
	l.onViewer, l.viewerGen = true, m.viewGen
	v, gen := m.viewer, m.viewGen
	return func() tea.Msg {
		err := cmd.Wait()
		_ = os.Remove(sock)
		if err == nil || v.wasClosed() {
			return linkViewerDoneMsg{gen: gen}
		}
		return linkViewerDoneMsg{gen: gen, err: mpvReason(output.String(), err)}
	}
}

// onLinkViewerDone notes that the viewer went away by itself (its window was
// closed, or mpv failed): the screen then says how to get the QR back.
func (m Model) onLinkViewerDone(msg linkViewerDoneMsg) (tea.Model, tea.Cmd) {
	if m.link == nil || !m.link.onViewer || m.link.viewerGen != msg.gen {
		return m, nil
	}
	m.link.onViewer, m.link.viewerOff, m.link.viewerErr = false, true, msg.err
	return m, tea.ClearScreen
}

func (m *Model) closeQRViewer() {
	if m.link == nil {
		return
	}
	if m.link.onViewer {
		m.viewer.stop()
		m.link.onViewer = false
	}
	m.pruneQRFiles(0)
}

// writeQR saves the current QR as an image for the viewer. The files live
// in the runtime directory, readable only by the user, and go away as soon
// as they are no longer needed: a QR code links a device while it is valid.
func (m *Model) writeQR() (string, error) {
	l := m.link
	l.qrFileSeq++
	path := filepath.Join(runtimeDir(), fmt.Sprintf("wa-qr-%d-%d.png", os.Getpid(), l.qrFileSeq))
	if err := os.WriteFile(path, l.qr.PNG(12), 0o600); err != nil {
		return "", err
	}
	l.qrFiles = append(l.qrFiles, path)
	return path, nil
}

// pruneQRFiles removes all but the newest keep QR images.
func (m *Model) pruneQRFiles(keep int) {
	l := m.link
	for len(l.qrFiles) > keep {
		_ = os.Remove(l.qrFiles[0])
		l.qrFiles = l.qrFiles[1:]
	}
}

// removeQRFiles removes QR images left by this process or by dead ones.
func removeQRFiles(all bool) {
	matches, _ := filepath.Glob(filepath.Join(runtimeDir(), "wa-qr-*.png"))
	for _, p := range matches {
		var pid, n int
		if _, err := fmt.Sscanf(filepath.Base(p), "wa-qr-%d-%d.png", &pid, &n); err != nil {
			continue
		}
		if (all && pid == os.Getpid()) || (pid != os.Getpid() && syscall.Kill(pid, 0) == syscall.ESRCH) {
			_ = os.Remove(p)
		}
	}
}

// ---- keys -----------------------------------------------------------------------

func (m Model) linkKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	l := m.link
	k := msg.String()
	switch l.phase {
	case linkMenu:
		switch k {
		case "enter":
			return m.startLink("")
		case "n":
			return m.askNumber()
		case "esc", "q":
			cmd := m.cancelLink()
			return m, cmd
		}
	case linkNumber:
		switch k {
		case "enter":
			phone, err := link.Phone(l.number.Value())
			if err != nil {
				l.err = tr("Write the number with its country code, like +44 7700 900123.")
				return m, nil
			}
			return m.startLink(phone)
		case "esc":
			l.phase, l.err = linkMenu, ""
			l.number.Blur()
			return m, nil
		}
		var cmd tea.Cmd
		l.number, cmd = l.number.Update(msg)
		l.err = ""
		return m, cmd
	case linkWaiting, linkShowing:
		switch k {
		case "esc":
			cmd := m.cancelLink()
			return m, cmd
		case "n":
			if !l.byPhone {
				clear := m.leaveQR()
				mm, cmd := m.askNumber()
				return mm, tea.Batch(clear, cmd)
			}
		case "v":
			if l.qr != nil && !l.byPhone && !l.onViewer && !m.qrFits() {
				l.viewerOff, l.viewerErr = false, ""
				cmd := m.showQR()
				return m, cmd
			}
		}
	case linkFailed:
		switch k {
		case "enter":
			if l.byPhone {
				return m.startLink(l.phone)
			}
			return m.startLink("")
		case "n":
			return m.askNumber()
		case "esc", "q":
			cmd := m.cancelLink()
			return m, cmd
		}
	}
	return m, nil
}

// leaveQR stops a QR attempt to pair by phone number instead.
func (m *Model) leaveQR() tea.Cmd {
	m.linkJob.abort()
	m.linkGen++
	viewer := m.link.onViewer
	m.closeQRViewer()
	m.link.qr = nil
	if viewer {
		return tea.ClearScreen
	}
	return nil
}

func (m Model) askNumber() (tea.Model, tea.Cmd) {
	m.link.phase, m.link.err = linkNumber, ""
	return m, m.link.number.Focus()
}

// ---- drawing --------------------------------------------------------------------

func (m Model) renderLink() string {
	l := m.link
	h := max(m.height-2, 1) // between the header and the hints
	var body []string
	var foot []string
	title := func(s string) { body = append(body, " "+stAccent.Render(s), "") }
	text := func(s string, st lipgloss.Style) {
		for _, line := range strings.Split(lipgloss.Wrap(s, max(m.width-2, 10), ""), "\n") {
			body = append(body, " "+st.Render(line))
		}
	}
	plain := lipgloss.NewStyle()

	switch l.phase {
	case linkMenu:
		title(tr("Link this device to WhatsApp"))
		text(tr("wa becomes one more linked device of your account, like WhatsApp Web. On your phone, open WhatsApp → Linked devices → Link a device."), plain)
		body = append(body, "")
		text(tr("enter  scan a QR code"), stBold)
		text(tr("n      use your phone number and get a code instead"), stBold)
		foot = []string{tr("enter QR code"), tr("n phone number"), tr("esc back")}
	case linkNumber:
		title(tr("Link with your phone number"))
		text(tr("Your WhatsApp number, with the country code:"), plain)
		body = append(body, "", "   "+l.number.View(), "")
		if l.err != "" {
			text(l.err, stErr)
		}
		foot = []string{tr("enter get the code"), tr("esc back")}
	case linkWaiting:
		title(tr("Link this device to WhatsApp"))
		text(tr("Asking WhatsApp for a code…"), stMuted)
		foot = []string{tr("esc cancel")}
	case linkShowing:
		switch {
		case l.code != "":
			title(tr("Link with your phone number"))
			text(tr("On your phone, open WhatsApp → Linked devices → Link a device → Link with phone number instead, and type this code:"), plain)
			body = append(body, "", "     "+stMine.Render(l.code), "")
			text(tr("wa closes this screen once the phone is linked."), stMuted)
			foot = []string{tr("esc cancel")}
		case l.qr == nil:
			title(tr("Link this device to WhatsApp"))
			text(tr("Asking WhatsApp for a code…"), stMuted)
			foot = []string{tr("esc cancel")}
		case m.qrFits():
			return m.renderQR()
		case l.onViewer:
			title(tr("Link this device to WhatsApp"))
			text(tr("The QR code is on the screen, full size. Scan it from WhatsApp on your phone: Linked devices → Link a device. wa closes it once the phone is linked."), plain)
			foot = []string{tr("n phone number"), tr("esc cancel")}
		default:
			title(tr("Link this device to WhatsApp"))
			cols, rows := l.qr.Cells(qrQuiet)
			text(tr("The QR code needs %d×%d characters and the terminal has %d×%d. Make the window bigger or the font smaller, or press n to link with your phone number.", cols, rows+2, m.width, m.height), plain)
			if l.viewerErr != "" {
				body = append(body, "")
				text(tr("It cannot go full screen: %s", l.viewerErr), stMuted)
			} else {
				foot = append(foot, tr("v full screen"))
			}
			foot = append(foot, tr("n phone number"), tr("esc cancel"))
		}
	case linkFailed:
		title(tr("Link this device to WhatsApp"))
		text(tr("It did not link."), stErr)
		body = append(body, "")
		text(l.err, plain)
		foot = []string{tr("enter try again"), tr("n phone number"), tr("esc back")}
	}

	for len(body) < h {
		body = append(body, "")
	}
	return strings.Join([]string{m.renderHeader(), strings.Join(body[:h], "\n"), stMuted.Render(hints(m.width, "", foot...))}, "\n")
}

// renderQR draws the QR code centred, with how to scan it below.
func (m Model) renderQR() string {
	lines := m.link.qr.Lines(qrQuiet)
	cols, _ := m.link.qr.Cells(qrQuiet)
	left := strings.Repeat(" ", max((m.width-cols)/2, 0))
	h := max(m.height-2, 1)
	body := make([]string, 0, h)
	for i := 0; i < (h-len(lines))/2; i++ {
		body = append(body, "")
	}
	for _, l := range lines {
		body = append(body, left+l)
	}
	for len(body) < h {
		body = append(body, "")
	}
	foot := hints(m.width, "", tr("scan it: WhatsApp → Linked devices → Link a device"), tr("n phone number"), tr("esc cancel"))
	return strings.Join([]string{m.renderHeader(), strings.Join(body[:h], "\n"), stMuted.Render(ansi.Truncate(foot, m.width, "…"))}, "\n")
}
