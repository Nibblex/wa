// Package tui is a small terminal client over the wacli mirror. It reads with
// `wacli --read-only` and sends through the running sync daemon, so it never
// becomes a second linked device.
package tui

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Nibblex/wa/internal/i18n"
	"github.com/Nibblex/wa/internal/link"
	"github.com/Nibblex/wa/internal/supervise"
	"github.com/Nibblex/wa/internal/wacli"
)

const (
	pollEvery   = 1500 * time.Millisecond // stat of the mirror files
	statusEvery = 15 * time.Second        // wacli doctor
	openDelay   = 120 * time.Millisecond  // debounce while scrolling the list
	chatLimit   = 500
	msgLimit    = 150
)

type focus int

const (
	onList focus = iota
	onInput
	onFilter
	onMessages // selecting messages in the open chat
)

var (
	stAccent  = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true)
	stMine    = lipgloss.NewStyle().Foreground(lipgloss.Color("2")).Bold(true)
	stMuted   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	stErr     = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	stOK      = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	stWarn    = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	stBold    = lipgloss.NewStyle().Bold(true)
	stSel     = lipgloss.NewStyle().Reverse(true)
	stSelDim  = lipgloss.NewStyle().Background(lipgloss.Color("8"))
	stSep     = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	stQuote   = lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Italic(true)
	mediaName = map[string]string{ // translated with tr when shown
		"image": i18n.Mark("photo"), "video": i18n.Mark("video"), "audio": i18n.Mark("audio"),
		"document": i18n.Mark("document"), "sticker": i18n.Mark("sticker"), "gif": i18n.Mark("GIF"),
		"location": i18n.Mark("location"), "contact": i18n.Mark("contact")}
)

// lang translates the interface; Run sets it before the program starts.
var lang = i18n.New(i18n.English)

// tr translates an interface message (English source text) and formats it.
func tr(msg string, args ...any) string { return lang.T(msg, args...) }

// Model is the Bubble Tea model.
type Model struct {
	wa       *wacli.Client
	storeDir string

	width, height int
	leftW, bodyH  int
	focus         focus

	chats  []wacli.Chat
	shown  []int // indexes into chats after filtering
	cursor int   // index into shown
	offset int   // first visible row of shown

	filter textinput.Model
	input  textinput.Model
	drafts map[string]string
	vp     viewport.Model

	openJID string
	msgs    []wacli.Message
	seq     int // bumps on every selection change; stale loads are dropped

	sig        string // mirror signature of the data on screen
	refreshing bool
	status     *wacli.Status
	statusErr  error

	showArchived bool            // list shows archived chats instead of the rest
	markedChats  map[string]bool // JIDs marked for a batch action (a, D)

	selIdx int             // message under the cursor (onMessages)
	selMsg string          // its MsgID, to survive reloads
	marked map[string]bool // MsgIDs marked for deletion
	blocks []block         // content lines of each message in m.msgs

	confirm *pending // destructive action awaiting s/N
	busy    string   // long operation in progress

	showHelp bool
	helpVP   *viewport.Model

	viewer  *viewer    // shared by every copy of the model
	view    *viewState // picture downloading or on screen, nil when idle
	viewGen int

	player   *player     // shared by every copy of the model
	audio    *audioState // audio downloading or playing, nil when idle
	audioGen int

	linker  *link.Runner
	linkJob *linkJob   // shared by every copy of the model
	link    *linkState // the linking screen, nil when closed
	linkGen int
	linking bool // paired; wacli is still bringing the recent history

	sending bool
	note    string
	noteErr bool
}

// New builds the model.
func New(wa *wacli.Client) Model {
	in := textinput.New()
	in.Prompt = "› "
	in.Placeholder = tr("Write a message…")
	in.CharLimit = 4096

	fl := textinput.New()
	fl.Prompt = "/"
	fl.Placeholder = tr("filter chats")

	vp := viewport.New()
	vp.SoftWrap = false

	return Model{wa: wa, storeDir: wacli.DefaultStoreDir(), filter: fl, input: in, vp: vp,
		drafts: map[string]string{}, markedChats: map[string]bool{}, player: &player{}, viewer: &viewer{},
		linker: link.NewRunner(wa), linkJob: &linkJob{}}
}

// Run starts the TUI.
func Run(wa *wacli.Client, l i18n.Lang) error {
	lang = i18n.New(l)
	go pruneMediaCache()
	go pruneSockets()
	go removeQRFiles(false)
	m := New(wa)
	p := tea.NewProgram(m)

	// A closed terminal (SIGHUP) or a kill must not leave a picture on the
	// panel or audio playing.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGHUP, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go func() {
		if _, ok := <-sigs; ok {
			m.player.stop()
			m.viewer.stop()
			m.linkJob.stop()
			p.Kill()
		}
	}()

	_, err := p.Run()
	m.player.stop() // no audio, picture or wacli auth outlives the TUI
	m.viewer.stop()
	m.linkJob.stop()
	removeQRFiles(true)
	if errors.Is(err, tea.ErrProgramKilled) {
		return nil
	}
	return err
}

// childAttrs puts mpv in its own process group (so the terminal's signals do
// not reach it) and has the kernel stop it if wa dies, even by SIGKILL.
func childAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
}

// ---- messages and commands --------------------------------------------------

type pollMsg struct{ sig string }
type statusTickMsg struct{}
type openMsg struct{ seq int }

type chatsMsg struct {
	sig   string
	chats []wacli.Chat
	err   error
}

type statusMsg struct {
	st  wacli.Status
	err error
}

type autostartMsg struct {
	started bool
	err     error
}

// autostart starts wa sync in the background when none runs, so that
// WhatsApp stays online without setting anything up.
func autostart() tea.Msg {
	started, err := supervise.Ensure(supervise.SocketPath())
	return autostartMsg{started: started, err: err}
}

type msgsMsg struct {
	jid  string
	seq  int
	msgs []wacli.Message
	err  error
}

type sentMsg struct {
	jid, text string
	res       wacli.SendResult
	err       error
}

func (m Model) poll() tea.Cmd {
	dir := m.storeDir
	return tea.Tick(pollEvery, func(time.Time) tea.Msg { return pollMsg{sig: wacli.MirrorSignature(dir)} })
}

func statusTick() tea.Cmd {
	return tea.Tick(statusEvery, func(time.Time) tea.Msg { return statusTickMsg{} })
}

func (m Model) loadChats(sig string) tea.Cmd {
	wa := m.wa
	return func() tea.Msg {
		chats, err := wa.Chats(context.Background(), wacli.ChatQuery{Limit: chatLimit})
		return chatsMsg{sig: sig, chats: chats, err: err}
	}
}

func (m Model) loadStatus() tea.Cmd {
	wa := m.wa
	return func() tea.Msg {
		st, err := wa.Status(context.Background())
		return statusMsg{st: st, err: err}
	}
}

func (m Model) loadMsgs(jid string, seq int) tea.Cmd {
	if jid == "" {
		return nil
	}
	wa := m.wa
	return func() tea.Msg {
		msgs, err := wa.Messages(context.Background(), wacli.MessageQuery{Chat: jid, Limit: msgLimit})
		return msgsMsg{jid: jid, seq: seq, msgs: msgs, err: err}
	}
}

func (m Model) send(jid, text string) tea.Cmd {
	wa := m.wa
	self := m.status != nil && wacli.SameAccount(jid, m.status.LinkedJID)
	return func() tea.Msg {
		res, err := wa.SendText(context.Background(), jid, text, self)
		return sentMsg{jid: jid, text: text, res: res, err: err}
	}
}

// refresh reloads the chat list and the open chat now.
func (m *Model) refresh() tea.Cmd {
	m.refreshing = true
	sig := wacli.MirrorSignature(m.storeDir)
	return tea.Batch(m.loadChats(sig), m.loadMsgs(m.selectedJID(), m.seq))
}

// ---- Bubble Tea ---------------------------------------------------------------

func (m Model) Init() tea.Cmd {
	return tea.Batch(m.loadChats(wacli.MirrorSignature(m.storeDir)), m.loadStatus(), m.poll(), statusTick(), autostart)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.layout()
		return m, nil

	case pollMsg:
		cmds := []tea.Cmd{m.poll()}
		if msg.sig != m.sig && !m.refreshing {
			cmds = append(cmds, m.refresh())
		}
		return m, tea.Batch(cmds...)

	case statusTickMsg:
		return m, tea.Batch(m.loadStatus(), statusTick())

	case statusMsg:
		if msg.err != nil {
			m.statusErr = msg.err
		} else {
			st := msg.st
			m.status, m.statusErr = &st, nil
		}
		return m, nil

	case autostartMsg:
		switch {
		case msg.started:
			m.setNote(tr("wa sync started in the background: it keeps WhatsApp online"), false)
			return m, m.loadStatus()
		case msg.err != nil && !errors.Is(msg.err, supervise.ErrAutostartOff):
			m.setNote(tr("could not start wa sync: %v", msg.err), true)
		}
		return m, nil

	case chatsMsg:
		m.refreshing = false
		if msg.err != nil && !mirrorExists(m.storeDir) {
			msg.err = nil // nothing linked yet, so nothing to read: not an error
		}
		if msg.err != nil {
			m.setNote(tr("could not read the chats: %v", msg.err), true)
			return m, nil
		}
		m.sig = msg.sig
		prev := m.selectedJID()
		m.chats = msg.chats
		m.applyFilter(prev)
		return m, m.afterMove(prev)

	case openMsg:
		if msg.seq != m.seq {
			return m, nil
		}
		return m, m.loadMsgs(m.selectedJID(), m.seq)

	case msgsMsg:
		if msg.seq != m.seq || msg.jid != m.selectedJID() {
			return m, nil
		}
		if msg.err != nil {
			m.setNote(tr("could not read the messages: %v", msg.err), true)
			return m, nil
		}
		fresh := msg.jid != m.openJID
		bottom := m.vp.AtBottom()
		m.openJID, m.msgs = msg.jid, msg.msgs
		if m.focus == onMessages {
			m.relocateSel()
			m.renderMessages()
			m.ensureSelVisible()
			return m, nil
		}
		m.renderMessages()
		if fresh || bottom {
			m.vp.GotoBottom()
		}
		return m, nil

	case sentMsg:
		m.sending = false
		switch {
		case errors.Is(msg.err, wacli.ErrTimeout):
			m.setNote(tr("outcome unknown: wacli did not answer in time; check the history before resending"), true)
			return m, nil
		case msg.err != nil:
			m.setNote(tr("not sent: %v", msg.err), true)
			return m, nil
		}
		delete(m.drafts, msg.jid)
		if msg.jid == m.selectedJID() && strings.TrimSpace(m.input.Value()) == msg.text {
			m.input.Reset()
		}
		m.setNote(tr("sent ✓"), false)
		if msg.res.StoreWarning != nil {
			m.setNote(tr("sent, but not saved to the local history: %v", msg.res.StoreWarning), true)
		}
		return m, m.refresh()

	case archiveMsg:
		return m.onArchive(msg)

	case viewReadyMsg:
		return m.onViewReady(msg)

	case viewDoneMsg:
		return m.onViewDone(msg)

	case audioReadyMsg:
		return m.onAudioReady(msg)

	case audioDoneMsg:
		return m.onAudioDone(msg)

	case audioTickMsg:
		return m.onAudioTick(msg)

	case maintMsg:
		return m.onMaint(msg)

	case linkEventMsg:
		return m.onLinkEvent(msg)

	case linkDoneMsg:
		return m.onLinkDone(msg)

	case linkViewerDoneMsg:
		return m.onLinkViewerDone(msg)

	case tea.KeyPressMsg:
		return m.key(msg)

	case tea.PasteMsg:
		if m.link != nil {
			if m.link.phase != linkNumber {
				return m, nil
			}
			var cmd tea.Cmd
			m.link.number, cmd = m.link.number.Update(msg)
			return m, cmd
		}
		return m.toFocused(msg)
	}

	// Cursor blink and other component messages.
	var c1, c2, c3 tea.Cmd
	m.input, c1 = m.input.Update(msg)
	m.filter, c2 = m.filter.Update(msg)
	if m.link != nil {
		m.link.number, c3 = m.link.number.Update(msg)
	}
	return m, tea.Batch(c1, c2, c3)
}

func (m Model) toFocused(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch m.focus {
	case onInput:
		m.input, cmd = m.input.Update(msg)
	case onFilter:
		prev := m.selectedJID()
		m.filter, cmd = m.filter.Update(msg)
		m.applyFilter(prev)
		return m, tea.Batch(cmd, m.afterMove(prev))
	}
	return m, cmd
}

func (m Model) key(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if k == "ctrl+c" {
		return m, tea.Quit // a running `wa maint` finishes and resumes sync on its own
	}
	if m.view != nil {
		return m.viewKey(k)
	}
	if m.link != nil {
		return m.linkKey(msg)
	}
	if m.confirm != nil {
		return m.confirmKey(k)
	}
	if m.showHelp {
		return m.helpKey(k)
	}
	if !m.sending && m.busy == "" {
		m.note, m.noteErr = "", false
	}
	switch k {
	case "pgup":
		m.vp.HalfPageUp()
		return m, nil
	case "pgdown":
		m.vp.HalfPageDown()
		return m, nil
	}

	switch m.focus {
	case onMessages:
		return m.messagesKey(k)
	case onInput:
		switch k {
		case "esc", "tab":
			m.focus = onList
			m.input.Blur()
			return m, nil
		case "enter":
			return m.submit()
		case "up":
			m.vp.ScrollUp(1)
			return m, nil
		case "down":
			m.vp.ScrollDown(1)
			return m, nil
		}
		return m.toFocused(msg)

	case onFilter:
		switch k {
		case "esc":
			prev := m.selectedJID()
			m.filter.Reset()
			m.filter.Blur()
			m.focus = onList
			m.applyFilter(prev)
			return m, m.afterMove(prev)
		case "enter":
			m.filter.Blur()
			m.focus = onList
			return m, nil
		case "up", "down":
			return m.move(map[string]int{"up": -1, "down": 1}[k])
		}
		return m.toFocused(msg)
	}

	// list
	switch k {
	case "q":
		return m, tea.Quit
	case "ctrl+u":
		m.vp.HalfPageUp()
	case "ctrl+d":
		m.vp.HalfPageDown()
	case "up", "k":
		return m.move(-1)
	case "down", "j":
		return m.move(1)
	case "home", "g":
		return m.move(-len(m.shown))
	case "end", "G":
		return m.move(len(m.shown))
	case "enter", "tab", "i", "l", "right":
		if m.selectedJID() == "" {
			return m, nil
		}
		m.focus = onInput
		return m, m.input.Focus()
	case "/":
		m.focus = onFilter
		return m, m.filter.Focus()
	case "space":
		return m.toggleChatMark()
	case "p":
		return m.stopAudio()
	case "m":
		return m.enterMessages()
	case "a":
		return m.toggleArchive()
	case "A":
		return m.toggleArchivedView()
	case "D":
		return m.askClearLocal()
	case "L":
		return m.askLeaveGroups()
	case "c":
		return m.openLink()
	case "?":
		return m.openHelp()
	case "esc":
		if m.filter.Value() != "" {
			prev := m.selectedJID()
			m.filter.Reset()
			m.applyFilter(prev)
			return m, m.afterMove(prev)
		}
		if len(m.markedChats) > 0 {
			m.markedChats = map[string]bool{}
			m.setNote(tr("marks cleared"), false)
		}
	case "r":
		m.setNote(tr("reloading…"), false)
		return m, tea.Batch(m.refresh(), m.loadStatus())
	}
	return m, nil
}

func (m Model) submit() (tea.Model, tea.Cmd) {
	text := strings.TrimSpace(m.input.Value())
	jid := m.selectedJID()
	if text == "" || jid == "" || m.sending || m.guardBusy() {
		return m, nil
	}
	m.sending = true
	m.note, m.noteErr = tr("sending…"), false
	return m, m.send(jid, text)
}

func (m *Model) setNote(s string, isErr bool) { m.note, m.noteErr = s, isErr }

// ---- selection ----------------------------------------------------------------

func (m Model) selectedJID() string {
	if m.cursor < 0 || m.cursor >= len(m.shown) {
		return ""
	}
	return m.chats[m.shown[m.cursor]].JID
}

// title names the account's own chat explicitly.
func (m Model) title(c wacli.Chat) string {
	if m.status != nil && wacli.SameAccount(c.JID, m.status.LinkedJID) {
		return tr("Me (message to myself)")
	}
	return c.Title()
}

func (m Model) selected() (wacli.Chat, bool) {
	if m.cursor < 0 || m.cursor >= len(m.shown) {
		return wacli.Chat{}, false
	}
	return m.chats[m.shown[m.cursor]], true
}

// applyFilter recomputes the visible rows, keeping keep selected if visible.
func (m *Model) applyFilter(keep string) {
	f := strings.ToLower(strings.TrimSpace(m.filter.Value()))
	m.shown = m.shown[:0]
	m.cursor = 0
	for i, c := range m.chats {
		if c.Archived != m.showArchived {
			continue
		}
		if f != "" && !strings.Contains(strings.ToLower(m.title(c)), f) && !strings.Contains(c.JID, f) {
			continue
		}
		if c.JID == keep {
			m.cursor = len(m.shown)
		}
		m.shown = append(m.shown, i)
	}
	m.scrollList()
}

func (m Model) move(delta int) (tea.Model, tea.Cmd) {
	prev := m.selectedJID()
	m.cursor = max(0, min(len(m.shown)-1, m.cursor+delta))
	m.scrollList()
	return m, m.afterMove(prev)
}

// afterMove swaps drafts and schedules loading the newly selected chat.
func (m *Model) afterMove(prev string) tea.Cmd {
	cur := m.selectedJID()
	if cur == prev && (cur == "" || m.openJID == cur) {
		return nil
	}
	if cur != prev {
		if prev != "" {
			if v := m.input.Value(); strings.TrimSpace(v) != "" {
				m.drafts[prev] = v
			} else {
				delete(m.drafts, prev)
			}
		}
		m.input.SetValue(m.drafts[cur])
		m.input.CursorEnd()
		if m.focus == onMessages {
			m.focus, m.marked, m.selMsg = onList, nil, ""
		}
		m.openJID, m.msgs = "", nil
		m.renderMessages()
	}
	m.seq++
	seq := m.seq
	return tea.Tick(openDelay, func(time.Time) tea.Msg { return openMsg{seq: seq} })
}

func (m *Model) listHeight() int {
	h := m.bodyH
	if m.focus == onFilter || m.filter.Value() != "" {
		h-- // filter line
	}
	return max(h, 1)
}

func (m *Model) scrollList() {
	h := m.listHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
	m.offset = max(0, min(m.offset, max(0, len(m.shown)-h)))
}

// ---- layout and rendering ---------------------------------------------------

func (m *Model) layout() {
	m.bodyH = max(m.height-3, 1) // header, input, footer
	m.leftW = max(18, min(36, m.width/3))
	rightW := max(m.width-m.leftW-1, 10)
	m.vp.SetWidth(rightW)
	m.vp.SetHeight(max(m.bodyH-1, 1)) // chat title line
	m.input.SetWidth(max(m.width-4, 10))
	m.filter.SetWidth(max(m.leftW-3, 5))
	m.scrollList()
	if m.helpVP != nil {
		m.layoutHelp()
	}
	bottom := m.vp.AtBottom()
	m.renderMessages()
	if bottom {
		m.vp.GotoBottom()
	}
}

func (m Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.WindowTitle = "wa · WhatsApp"
	return v
}

func (m Model) render() string {
	if m.width < 40 || m.height < 8 {
		return tr("wa: the terminal is too small")
	}
	if m.showHelp {
		return m.renderHelp()
	}
	if m.link != nil {
		return m.renderLink()
	}
	left := m.renderList()
	right := m.renderRight()
	sep := stSep.Render(strings.TrimSuffix(strings.Repeat("│\n", m.bodyH), "\n"))
	body := lipgloss.JoinHorizontal(lipgloss.Top, left, sep, right)
	return strings.Join([]string{m.renderHeader(), body, m.renderInput(), m.renderFooter()}, "\n")
}

func (m Model) renderHeader() string {
	left := stAccent.Render("wa") + stMuted.Render(" · WhatsApp")
	if m.showArchived {
		left += stWarn.Render(tr(" · Archived"))
	}
	var right string
	switch st := m.status; {
	case m.statusErr != nil:
		right = stErr.Render("wacli: " + oneLine(m.statusErr.Error()))
	case st == nil:
		right = stMuted.Render("…")
	case m.linking: // wa sync waits while wacli auth brings the history
		right = stOK.Render(tr("✓ linked"))
	case st.SessionRevoked:
		right = stErr.Render(tr("session closed from the phone"))
	case !st.Authenticated:
		right = stErr.Render(tr("not linked · c links it"))
	case st.SyncRunning():
		right = stOK.Render(tr("● sync running"))
	default:
		right = stWarn.Render(tr("○ sync stopped · run wa sync"))
	}
	switch n := archivedCount(m.chats); {
	case m.showArchived:
		right += stMuted.Render(tr(" · %d archived", n))
	case n > 0:
		right += stMuted.Render(tr(" · %d chats · %d archived", len(m.chats)-n, n))
	default:
		right += stMuted.Render(tr(" · %d chats", len(m.chats)))
	}
	gap := max(1, m.width-lipgloss.Width(left)-lipgloss.Width(right))
	return ansi.Truncate(left+strings.Repeat(" ", gap)+right, m.width, "…")
}

func (m Model) renderList() string {
	w := m.leftW
	lines := make([]string, 0, m.bodyH)
	if m.focus == onFilter || m.filter.Value() != "" {
		lines = append(lines, pad(ansi.Truncate(m.filter.View(), w, "…"), w))
	}
	h := m.listHeight()
	for row := m.offset; row < len(m.shown) && len(lines) < m.bodyH && row < m.offset+h; row++ {
		lines = append(lines, m.chatRow(m.chats[m.shown[row]], row == m.cursor, w))
	}
	if len(m.shown) == 0 && len(lines) < m.bodyH {
		msg := tr("no chats")
		switch {
		case m.filter.Value() != "":
			msg = tr("nothing matches")
		case m.showArchived:
			msg = tr("no archived chats · A goes back")
		}
		lines = append(lines, pad(stMuted.Render(" "+msg), w))
	}
	for len(lines) < m.bodyH {
		lines = append(lines, strings.Repeat(" ", w))
	}
	return strings.Join(lines, "\n")
}

func (m Model) chatRow(c wacli.Chat, sel bool, w int) string {
	mark := " "
	switch {
	case m.markedChats[c.JID]:
		mark = "●"
	case c.Pinned:
		mark = "▪"
	}
	badge := ""
	if c.UnreadCount > 0 {
		badge = " " + strconv.Itoa(c.UnreadCount) + " "
	} else if c.Unread {
		badge = " • "
	}
	bw := lipgloss.Width(badge)
	name := ansi.Truncate(oneLine(m.title(c)), w-2-bw, "…")
	if c.Muted() {
		name = stMuted.Render(name)
	} else if badge != "" && !sel {
		name = stBold.Render(name)
	}
	if mark == "●" && !sel {
		mark = stAccent.Render(mark)
	}
	line := pad(mark+" "+name, w-bw)
	if badge != "" {
		line += stAccent.Render(badge)
	}
	switch {
	case sel && m.focus != onInput && m.focus != onMessages:
		return stSel.Render(ansi.Strip(line))
	case sel:
		return stSelDim.Render(ansi.Strip(line))
	}
	return line
}

func (m Model) renderRight() string {
	w := m.vp.Width()
	title := ""
	if c, ok := m.selected(); ok {
		title = stBold.Render(oneLine(m.title(c))) + stMuted.Render("  "+c.JID)
	}
	title = pad(ansi.Truncate(title, w, "…"), w)
	return title + "\n" + m.vp.View()
}

func (m *Model) renderMessages() {
	w := max(m.vp.Width(), 10)
	switch {
	case m.status != nil && m.status.SessionRevoked && len(m.chats) == 0:
		m.vp.SetContent(stMuted.Render(lipgloss.Wrap(tr(revokedText), w, "")))
		return
	case m.status != nil && !m.status.Authenticated && len(m.chats) == 0:
		m.vp.SetContent(stMuted.Render(lipgloss.Wrap(
			tr("WhatsApp is not linked.\n\nPress c to link this device, with a QR code or with your phone number.\n\nOnce linked, wa sync keeps it online."), w, "")))
		return
	case m.selectedJID() == "":
		m.vp.SetContent("")
		return
	case m.openJID == "":
		m.vp.SetContent(stMuted.Render(tr("loading…")))
		return
	case len(m.msgs) == 0:
		m.vp.SetContent(stMuted.Render(tr("no messages in the local mirror")))
		return
	}

	var out []string
	var lastDay, lastWho string
	var lastAt time.Time
	m.blocks = make([]block, len(m.msgs))
	for i, msg := range m.msgs {
		t := msg.Timestamp.Local()
		if day := t.Format("2006-01-02"); day != lastDay {
			if lastDay != "" {
				out = append(out, "")
			}
			label := " " + dayLabel(t) + " "
			out = append(out, stMuted.Render(lipgloss.PlaceHorizontal(w, lipgloss.Center, label, lipgloss.WithWhitespaceChars("─"))))
			lastDay, lastWho = day, ""
		}

		who := tr("me")
		if !msg.FromMe {
			who = oneLine(msg.SenderName)
			if who == "" {
				who = wacli.ShortJID(msg.SenderJID)
			}
		}
		start := len(out) // the message's block starts at its header, if it has one
		if who != lastWho || t.Sub(lastAt) > 10*time.Minute {
			style := stAccent
			if msg.FromMe {
				style = stMine
			}
			head := style.Render(who) + " " + stMuted.Render(t.Format("15:04"))
			var flags []string
			if msg.IsForwarded {
				flags = append(flags, tr("forwarded"))
			}
			if msg.Edited {
				flags = append(flags, tr("edited"))
			}
			if len(flags) > 0 {
				head += stMuted.Render(" · " + strings.Join(flags, " · "))
			}
			out = append(out, ansi.Truncate(head, w, "…"))
		}
		lastWho, lastAt = who, t

		g := m.gutter(msg)
		for _, l := range messageLines(msg, w-2, m.mediaMark(msg)) {
			out = append(out, g+l)
		}
		m.blocks[i] = block{start: start, end: len(out) - 1}
		if m.focus == onMessages && i == m.selIdx {
			for j := start; j < len(out); j++ {
				out[j] = stSel.Render(pad(ansi.Strip(out[j]), w))
			}
		}
	}
	m.vp.SetContent(strings.Join(out, "\n"))
}

// mediaMark is the suffix for the media label of the audio playing or the
// picture on screen, or of either while it downloads.
func (m Model) mediaMark(msg wacli.Message) string {
	switch {
	case m.view != nil && m.view.msgID == msg.MsgID && m.view.showing:
		return " ◉"
	case m.view != nil && m.view.msgID == msg.MsgID:
		return " ⏳"
	case m.audio == nil || m.audio.msgID != msg.MsgID:
		return ""
	case m.audio.playing:
		return " ▶"
	}
	return " ⏳"
}

func messageLines(msg wacli.Message, w int, mark string) []string {
	if msg.Deleted() {
		return []string{stMuted.Render(tr("(message deleted)"))}
	}
	var out []string
	if msg.ReactionToID != "" {
		return []string{stMuted.Render(tr("reacted %s", clean(msg.ReactionEmoji)))}
	}
	if q := oneLine(msg.QuotedText); q != "" {
		who := oneLine(msg.QuotedSenderName)
		if who != "" {
			who += ": "
		}
		out = append(out, stQuote.Render(ansi.Truncate("│ "+who+q, w, "…")))
	}
	if msg.MediaType != "" {
		label := msg.MediaType
		if name, ok := mediaName[msg.MediaType]; ok {
			label = tr(name)
		}
		if f := oneLine(msg.Filename); f != "" {
			label += " " + f
		}
		style := stMuted
		if mark != "" {
			style = stOK
		}
		out = append(out, style.Render(ansi.Truncate("["+label+mark+"]", w, "…")))
	}
	if body := clean(msg.Body()); body != "" {
		out = append(out, strings.Split(lipgloss.Wrap(body, w, ""), "\n")...)
	}
	if len(out) == 0 {
		out = append(out, stMuted.Render(tr("(no content)")))
	}
	return out
}

func (m Model) renderInput() string {
	if m.focus != onInput && m.input.Value() == "" {
		if c, ok := m.selected(); ok {
			return stMuted.Render(ansi.Truncate(tr("  enter to write to %s", oneLine(m.title(c))), m.width, "…"))
		}
		return ""
	}
	return ansi.Truncate(m.input.View(), m.width, "…")
}

func (m Model) renderFooter() string {
	if m.confirm != nil {
		return stWarn.Render(ansi.Truncate(m.confirm.prompt, m.width, "…"))
	}
	if m.busy != "" && m.note == "" {
		return stWarn.Render(ansi.Truncate(m.busy, m.width, "…"))
	}
	if m.note == "" && m.view != nil {
		return stOK.Render(ansi.Truncate(m.viewLine(), m.width, "…"))
	}
	if m.note == "" && m.audio != nil {
		return stOK.Render(ansi.Truncate(m.audioLine(), m.width, "…"))
	}
	if m.note != "" {
		if m.noteErr {
			return stErr.Render(ansi.Truncate(oneLine(m.note), m.width, "…"))
		}
		return stMuted.Render(ansi.Truncate(oneLine(m.note), m.width, "…"))
	}
	more := tr("? help")
	var line string
	switch m.focus {
	case onInput: // "?" is just text here
		line = hints(m.width, "", tr("enter send"), tr("esc back"), tr("PgUp/PgDn history"))
	case onFilter:
		line = hints(m.width, "", tr("enter accept"), tr("esc clear"))
	case onMessages:
		items := []string{tr("space mark"), tr("d delete for me"), tr("esc back")}
		if m.selIdx >= 0 && m.selIdx < len(m.msgs) {
			if sel := m.msgs[m.selIdx]; sel.MediaType == "audio" && !sel.Deleted() {
				items = append([]string{tr("enter listen")}, items...)
			} else if _, _, ok := viewable(sel); ok {
				items = append([]string{tr("enter view")}, items...)
			}
		}
		line = hints(m.width, more, items...)
	default:
		if n := len(m.markedChats); n > 0 {
			line = hints(m.width, more, tr("%d marked", n), tr("D delete"), tr("L leave groups"), tr("a archive"), tr("esc unmark"))
		} else if st := m.status; st != nil && (!st.Authenticated || st.SessionRevoked) {
			line = hints(m.width, more, tr("c link this device"), tr("q quit"))
		} else {
			line = hints(m.width, more, tr("enter write"), tr("m messages"), tr("/ filter"), tr("space mark"), tr("q quit"))
		}
	}
	return stMuted.Render(line)
}

// hints joins key hints in priority order and drops the least important ones
// until the line fits; tail (the pointer to the full help) always stays last.
func hints(width int, tail string, items ...string) string {
	for n := len(items); n >= 0; n-- {
		parts := append([]string{}, items[:n]...)
		if tail != "" {
			parts = append(parts, tail)
		}
		if s := strings.Join(parts, " · "); lipgloss.Width(s) <= width {
			return s
		}
	}
	return ansi.Truncate(tail, width, "")
}

// ---- text helpers -------------------------------------------------------------

// clean removes control characters and bidi overrides so message content
// cannot drive the terminal or visually reorder text.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case r < 0x20, r == 0x7f, r >= 0x80 && r < 0xa0:
			return -1
		case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
			return -1
		}
		return r
	}, s)
}

func oneLine(s string) string { return strings.Join(strings.Fields(clean(s)), " ") }

func pad(s string, w int) string {
	if d := w - lipgloss.Width(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

func dayLabel(t time.Time) string {
	now := time.Now()
	y1, m1, d1 := now.Date()
	y2, m2, d2 := t.Date()
	today := time.Date(y1, m1, d1, 0, 0, 0, 0, time.Local)
	day := time.Date(y2, m2, d2, 0, 0, 0, 0, time.Local)
	switch today.Sub(day) {
	case 0:
		return tr("today")
	case 24 * time.Hour:
		return tr("yesterday")
	}
	if y2 != y1 {
		return tr("%[1]s, %[3]s %[2]d, %[4]d", lang.Weekday(t.Weekday()), d2, lang.Month(m2), y2)
	}
	return tr("%[1]s, %[3]s %[2]d", lang.Weekday(t.Weekday()), d2, lang.Month(m2))
}

// mirrorExists reports whether wacli has created its local mirror; before
// the first link there is none.
func mirrorExists(storeDir string) bool {
	_, err := os.Stat(filepath.Join(storeDir, "wacli.db"))
	return !errors.Is(err, fs.ErrNotExist)
}
