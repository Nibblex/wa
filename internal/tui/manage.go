package tui

// Chat management: archive (synced, through the sync daemon), delete
// messages for me (synced) and remove a chat's local copy. The last two need
// wacli's store lock, so they run in a `wa maint` child that pauses
// `wa sync` for them (see packages maint and supervise).

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/Nibblex/wa/internal/maint"
	"github.com/Nibblex/wa/internal/wacli"
)

// pending is a destructive action waiting for confirmation in the footer,
// with an optional variant (see confirmKey).
type pending struct {
	prompt  string
	req     maint.Request
	busy    string // shown while it runs
	alt     *maint.Request
	altBusy string
}

type archiveMsg struct {
	jids     []string // archived/unarchived successfully
	archived bool
	errs     []string
}

type maintMsg struct {
	req maint.Request
	res maint.Result
	err error
}

// block is the span of content lines one message occupies in the viewport.
type block struct{ start, end int }

func (m Model) archiveCmd(chats []wacli.Chat, archived bool) tea.Cmd {
	wa := m.wa
	return func() tea.Msg {
		res := archiveMsg{archived: archived}
		for _, c := range chats {
			if err := wa.SetArchived(context.Background(), c.JID, archived); err != nil {
				res.errs = append(res.errs, c.Title()+": "+err.Error())
				continue
			}
			res.jids = append(res.jids, c.JID)
		}
		return res
	}
}

// targets are the marked chats, or the selected one when none is marked.
func (m Model) targets() []wacli.Chat {
	var out []wacli.Chat
	for _, c := range m.chats {
		if m.markedChats[c.JID] {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		if c, ok := m.selected(); ok {
			out = append(out, c)
		}
	}
	return out
}

// describe names a set of chats for prompts: «Ana» or 3 chats (Ana, Juan, …).
func (m Model) describe(chats []wacli.Chat) string {
	if len(chats) == 1 {
		return "«" + oneLine(m.title(chats[0])) + "»"
	}
	return tr("%d chats (%s)", len(chats), m.names(chats))
}

// names lists up to three chat names: "Ana, Juan, Pedro, …".
func (m Model) names(chats []wacli.Chat) string {
	var names []string
	for i, c := range chats {
		if i == 3 {
			names = append(names, "…")
			break
		}
		names = append(names, oneLine(m.title(c)))
	}
	return strings.Join(names, ", ")
}

// toggleChatMark marks the selected chat for a batch action and moves on.
func (m Model) toggleChatMark() (tea.Model, tea.Cmd) {
	jid := m.selectedJID()
	if jid == "" {
		return m, nil
	}
	if m.markedChats[jid] {
		delete(m.markedChats, jid)
	} else {
		m.markedChats[jid] = true
	}
	return m.move(1)
}

func maintCmd(req maint.Request) tea.Cmd {
	return func() tea.Msg {
		res, err := maint.Spawn(req)
		return maintMsg{req: req, res: res, err: err}
	}
}

// guardBusy reports (and notes) whether another long operation is running.
func (m *Model) guardBusy() bool {
	if m.busy != "" {
		m.setNote(tr("wait: %s", m.busy), true)
		return true
	}
	return false
}

// toggleArchive archives the targets, or unarchives them in the archived view.
// It is reversible, so it does not ask.
func (m Model) toggleArchive() (tea.Model, tea.Cmd) {
	chats := m.targets()
	if len(chats) == 0 || m.guardBusy() {
		return m, nil
	}
	archive := !m.showArchived
	if archive {
		m.busy = tr("archiving %s…", m.describe(chats))
	} else {
		m.busy = tr("unarchiving %s…", m.describe(chats))
	}
	return m, m.archiveCmd(chats, archive)
}

func (m Model) onArchive(msg archiveMsg) (tea.Model, tea.Cmd) {
	m.busy = ""
	done := map[string]bool{}
	for _, j := range msg.jids {
		done[j] = true
		delete(m.markedChats, j)
	}
	note := tr("archived: %d", len(msg.jids))
	if !msg.archived {
		note = tr("unarchived: %d", len(msg.jids))
	}
	switch {
	case len(msg.errs) > 0:
		m.setNote(note+tr(" · with errors: %d (%s)", len(msg.errs), msg.errs[0]), true)
	case msg.archived:
		m.setNote(note+tr(" · A shows the archived chats"), false)
	default:
		m.setNote(note, false)
	}
	// Reflect it now; the next refresh confirms it from the mirror.
	prev := m.selectedJID()
	for i := range m.chats {
		if done[m.chats[i].JID] {
			m.chats[i].Archived = msg.archived
		}
	}
	m.applyFilter(prev)
	return m, tea.Batch(m.afterMove(prev), m.refresh())
}

func (m Model) toggleArchivedView() (tea.Model, tea.Cmd) {
	prev := m.selectedJID()
	m.showArchived = !m.showArchived
	m.markedChats = map[string]bool{} // never act on chats out of sight
	m.cursor, m.offset = 0, 0
	m.applyFilter(prev)
	return m, m.afterMove(prev)
}

func (m Model) askClearLocal() (tea.Model, tea.Cmd) {
	chats := m.targets()
	if len(chats) == 0 || m.guardBusy() {
		return m, nil
	}
	jids := make([]string, 0, len(chats))
	for _, c := range chats {
		jids = append(jids, c.JID)
	}
	what := m.describe(chats)
	m.confirm = &pending{
		prompt: tr("Delete the local copy of %[1]s? %[2]s/N · only in wa, it stays on the phone · pauses sync for a few seconds", what, yesKey()),
		req:    maint.Request{Op: maint.OpClearLocal, Chats: jids},
		busy:   tr("deleting the local copy of %s (sync paused)…", what),
	}
	return m, nil
}

// ---- message selection --------------------------------------------------------

func (m Model) enterMessages() (tea.Model, tea.Cmd) {
	if len(m.msgs) == 0 || m.openJID == "" || m.openJID != m.selectedJID() {
		return m, nil
	}
	m.focus = onMessages
	m.marked = map[string]bool{}
	m.selIdx = len(m.msgs) - 1
	m.selMsg = m.msgs[m.selIdx].MsgID
	m.renderMessages()
	m.ensureSelVisible()
	return m, nil
}

func (m *Model) leaveMessages() {
	m.focus = onList
	m.marked = nil
	m.selMsg = ""
	m.renderMessages()
}

func (m Model) messagesKey(k string) (tea.Model, tea.Cmd) {
	switch k {
	case "esc", "m", "left", "h":
		m.leaveMessages()
		return m, nil
	case "up", "k":
		m.moveSel(-1)
	case "down", "j":
		m.moveSel(1)
	case "home", "g":
		m.moveSel(-len(m.msgs))
	case "end", "G":
		m.moveSel(len(m.msgs))
	case "space":
		if m.selMsg != "" {
			if m.marked[m.selMsg] {
				delete(m.marked, m.selMsg)
			} else {
				m.marked[m.selMsg] = true
			}
			m.renderMessages()
			m.moveSel(-1) // walk towards older messages while marking
		}
	case "d", "delete":
		return m.askDeleteForMe()
	case "enter":
		if m.selIdx < 0 || m.selIdx >= len(m.msgs) {
			return m, nil
		}
		if sel := m.msgs[m.selIdx]; sel.MediaType != "audio" {
			if _, _, ok := viewable(sel); ok {
				return m.viewSelected(sel)
			}
			m.setNote(tr("that message has no photo, video or audio"), false)
			return m, nil
		}
		return m.playSelected()
	case "?":
		return m.openHelp()
	case "p":
		return m.stopAudio()
	}
	return m, nil
}

func (m *Model) moveSel(delta int) {
	if len(m.msgs) == 0 {
		return
	}
	m.selIdx = max(0, min(len(m.msgs)-1, m.selIdx+delta))
	m.selMsg = m.msgs[m.selIdx].MsgID
	m.renderMessages()
	m.ensureSelVisible()
}

// relocateSel keeps the cursor on the same message after a reload, or on its
// neighbour when that message is gone.
func (m *Model) relocateSel() {
	if len(m.msgs) == 0 {
		m.leaveMessages()
		return
	}
	for i, msg := range m.msgs {
		if msg.MsgID == m.selMsg {
			m.selIdx = i
			return
		}
	}
	m.selIdx = max(0, min(len(m.msgs)-1, m.selIdx))
	m.selMsg = m.msgs[m.selIdx].MsgID
	for id := range m.marked {
		found := false
		for _, msg := range m.msgs {
			found = found || msg.MsgID == id
		}
		if !found {
			delete(m.marked, id)
		}
	}
}

func (m *Model) ensureSelVisible() {
	if m.selIdx < 0 || m.selIdx >= len(m.blocks) {
		return
	}
	b := m.blocks[m.selIdx]
	top, h := m.vp.YOffset(), m.vp.Height()
	switch {
	case b.start < top || b.end-b.start >= h:
		m.vp.SetYOffset(b.start)
	case b.end >= top+h:
		m.vp.SetYOffset(b.end - h + 1)
	}
}

func (m Model) askDeleteForMe() (tea.Model, tea.Cmd) {
	if m.guardBusy() {
		return m, nil
	}
	var refs []maint.MsgRef
	for _, msg := range m.msgs {
		if (m.marked[msg.MsgID] || (len(m.marked) == 0 && msg.MsgID == m.selMsg)) && !msg.Deleted() {
			refs = append(refs, maint.MsgRef{Chat: msg.ChatJID, ID: msg.MsgID})
		}
	}
	if len(refs) == 0 {
		m.setNote(tr("no messages to delete"), true)
		return m, nil
	}
	what := tr("this message")
	if len(refs) > 1 {
		what = tr("%d messages", len(refs))
	}
	m.confirm = &pending{
		prompt: tr("Delete %[1]s for me? %[2]s/N · it disappears from your WhatsApp (phone included), not for the others · pauses sync for a few seconds", what, yesKey()),
		req:    maint.Request{Op: maint.OpDeleteForMe, Messages: refs},
		busy:   tr("deleting %s (sync paused)…", what),
	}
	return m, nil
}

// yesKey and variantKey are the confirmation keys of the interface language
// (s and b in Spanish); the English y and d work in every language too.
func yesKey() string     { return tr("y") }
func variantKey() string { return tr("d") }

// confirmKey answers the pending question: yes runs it, the variant key runs
// the variant when there is one, anything else cancels.
func (m Model) confirmKey(k string) (tea.Model, tea.Cmd) {
	p := m.confirm
	m.confirm = nil
	switch k = strings.ToLower(k); {
	case k == "y" || k == yesKey():
		m.busy = p.busy
		return m, maintCmd(p.req)
	case (k == "d" || k == variantKey()) && p.alt != nil:
		m.busy = p.altBusy
		return m, maintCmd(*p.alt)
	}
	m.setNote(tr("canceled"), false)
	return m, nil
}

// askLeaveGroups leaves the targeted groups; the variant also drops their
// local copy.
func (m Model) askLeaveGroups() (tea.Model, tea.Cmd) {
	if m.guardBusy() {
		return m, nil
	}
	var groups []wacli.Chat
	targets := m.targets()
	for _, c := range targets {
		if strings.HasSuffix(c.JID, "@g.us") {
			groups = append(groups, c)
		}
	}
	if len(groups) == 0 {
		m.setNote(tr("no groups selected: L leaves groups"), true)
		return m, nil
	}
	jids := make([]string, 0, len(groups))
	for _, c := range groups {
		jids = append(jids, c.JID)
	}
	var what string
	if len(groups) == 1 {
		what = tr("the group %s", m.describe(groups))
	} else {
		what = tr("%d groups (%s)", len(groups), m.names(groups))
	}
	prompt := tr("Leave %[1]s? %[2]s leave · %[3]s leave and delete the local copy · N cancel · everyone will see you left", what, yesKey(), variantKey())
	if skipped := len(targets) - len(groups); skipped > 0 {
		prompt += tr(" · %d chats that are not groups are ignored", skipped)
	}
	alt := maint.Request{Op: maint.OpLeaveGroups, Chats: jids, ClearLocal: true}
	m.confirm = &pending{
		prompt:  prompt,
		req:     maint.Request{Op: maint.OpLeaveGroups, Chats: jids},
		busy:    tr("leaving %s (sync paused)…", what),
		alt:     &alt,
		altBusy: tr("leaving %s and deleting the local copy (sync paused)…", what),
	}
	return m, nil
}

func (m Model) onMaint(msg maintMsg) (tea.Model, tea.Cmd) {
	m.busy = ""
	res := msg.res
	switch {
	case msg.err != nil:
		m.setNote(tr("failed: %v", msg.err), true)
	case res.Paused && !res.Resumed:
		m.setNote(tr("sync was left paused! %s", res.ResumeError), true)
	case res.Error != "":
		m.setNote(tr("could not do it: %s", res.Error), true)
	default:
		var s string
		switch msg.req.Op {
		case maint.OpDeleteForMe:
			s = tr("deleted for you: %d", res.Done)
		case maint.OpLeaveGroups:
			s = tr("left %d group(s)", res.Done)
			if res.Cleared > 0 {
				s += tr(" · local copy deleted for %d (%d messages)", res.Cleared, res.Messages)
			}
		default:
			s = tr("local copy deleted: %d chat(s), %d messages", res.Done, res.Messages)
		}
		if n := len(res.Failed); n > 0 {
			s += tr(" · %d failed: %s", n, res.Failed[0].Error)
		}
		m.setNote(s, len(res.Failed) > 0)
	}
	if msg.req.Op == maint.OpDeleteForMe && m.focus == onMessages {
		for _, r := range msg.req.Messages {
			delete(m.marked, r.ID)
		}
	}
	if msg.req.Op == maint.OpClearLocal || msg.req.Op == maint.OpLeaveGroups {
		m.markedChats = map[string]bool{}
		if m.focus == onMessages {
			m.leaveMessages()
		}
	}
	return m, tea.Batch(m.refresh(), m.loadStatus())
}

// gutter marks the selected and the marked messages in message mode.
func (m Model) gutter(msg wacli.Message) string {
	if m.focus != onMessages {
		return "  "
	}
	if m.marked[msg.MsgID] {
		return stAccent.Render("● ")
	}
	return "  "
}

func archivedCount(chats []wacli.Chat) int {
	n := 0
	for _, c := range chats {
		if c.Archived {
			n++
		}
	}
	return n
}
