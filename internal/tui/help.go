package tui

import (
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Nibblex/wa/internal/i18n"
)

type helpSection struct {
	title string
	rows  []helpRow
}

// helpRow is one key and what it does, in English; the description is
// translated when shown, and the key too when it is a word or a letter that
// changes with the language (localKey).
type helpRow struct {
	key, desc string
	localKey  bool
}

func row(key, desc string) helpRow      { return helpRow{key: key, desc: desc} }
func localRow(key, desc string) helpRow { return helpRow{key: key, desc: desc, localKey: true} }

var helpSections = []helpSection{
	{title: i18n.Mark("Chat list"), rows: []helpRow{
		row("↑↓  j k", i18n.Mark("move")),
		row("g  G", i18n.Mark("first / last")),
		row("enter  i  tab", i18n.Mark("write in the chat")),
		row("/", i18n.Mark("filter chats (enter accepts, esc clears)")),
		localRow(i18n.Mark("space"), i18n.Mark("mark / unmark (for a, D and L)")),
		row("esc", i18n.Mark("clear the filter, then the marks")),
		row("a", i18n.Mark("archive; in the archived view, unarchive")),
		row("A", i18n.Mark("show archived / go back")),
		row("D", i18n.Mark("delete the local copy (only in wa)")),
		row("L", i18n.Mark("leave groups, optionally deleting the local copy")),
		row("m", i18n.Mark("message mode")),
		row("p", i18n.Mark("stop the audio")),
		row("c", i18n.Mark("link this device to WhatsApp, when it is not linked")),
		row("r", i18n.Mark("reload")),
		row("q", i18n.Mark("quit wa")),
	}},
	{title: i18n.Mark("Writing"), rows: []helpRow{
		row("enter", i18n.Mark("send")),
		row("esc  tab", i18n.Mark("back to the list")),
		row("↑↓", i18n.Mark("scroll the history")),
	}},
	{title: i18n.Mark("Message mode (m)"), rows: []helpRow{
		row("↑↓  j k", i18n.Mark("choose a message")),
		row("g  G", i18n.Mark("first / last")),
		row("enter", i18n.Mark("listen to an audio, view a photo or video")),
		row("p", i18n.Mark("stop the audio")),
		localRow(i18n.Mark("space"), i18n.Mark("mark / unmark")),
		row("d", i18n.Mark("delete for me (marked or current)")),
		row("esc  m", i18n.Mark("back to the list")),
	}},
	{title: i18n.Mark("Viewing a photo or video"), rows: []helpRow{
		row("esc  q  enter", i18n.Mark("close and return to wa")),
		localRow(i18n.Mark("space"), i18n.Mark("pause (videos)")),
		row("←→  ↑↓", i18n.Mark("5 s / 30 s back or forward")),
	}},
	{title: i18n.Mark("Anywhere"), rows: []helpRow{
		row("PgUp  PgDn", i18n.Mark("scroll the history")),
		row("?", i18n.Mark("this help")),
		row("ctrl+c", i18n.Mark("quit wa")),
	}},
	{title: i18n.Mark("Confirmations"), rows: []helpRow{
		localRow(i18n.Mark("y"), i18n.Mark("confirm")),
		localRow(i18n.Mark("d"), i18n.Mark("the variant, when offered")),
		localRow(i18n.Mark("any other key"), i18n.Mark("cancel")),
	}},
}

func renderSection(sec helpSection, keyW, width int) []string {
	out := []string{stAccent.Render(tr(sec.title))}
	for _, r := range sec.rows {
		key := r.key
		if r.localKey {
			key = tr(key)
		}
		line := stBold.Render(pad(key, keyW)) + " " + tr(r.desc)
		out = append(out, ansi.Truncate(line, width, "…"))
	}
	return append(out, "")
}

// helpContent lays the sections out in two columns when they fit.
func helpContent(width int) string {
	const keyW, colW, gap = 14, 56, 4
	if width >= 2*colW+gap {
		var left, right []string
		left = renderSection(helpSections[0], keyW, colW)
		for _, sec := range helpSections[1:] {
			right = append(right, renderSection(sec, keyW, colW)...)
		}
		l := lipgloss.NewStyle().Width(colW + gap).Render(strings.Join(left, "\n"))
		return lipgloss.JoinHorizontal(lipgloss.Top, l, strings.Join(right, "\n"))
	}
	var all []string
	for _, sec := range helpSections {
		all = append(all, renderSection(sec, keyW, width)...)
	}
	return strings.Join(all, "\n")
}

func (m *Model) layoutHelp() {
	if m.helpVP == nil {
		vp := viewport.New()
		m.helpVP = &vp
	}
	w := max(m.width-2, 20)
	m.helpVP.SetWidth(w)
	m.helpVP.SetHeight(max(m.bodyH+1, 3)) // the body plus the input line
	m.helpVP.SetContent(helpContent(w))
}

func (m Model) openHelp() (tea.Model, tea.Cmd) {
	m.showHelp = true
	m.layoutHelp()
	m.helpVP.GotoTop()
	return m, nil
}

func (m Model) helpKey(k string) (tea.Model, tea.Cmd) {
	switch k {
	case "?", "esc", "q":
		m.showHelp = false
	case "up", "k":
		m.helpVP.ScrollUp(1)
	case "down", "j":
		m.helpVP.ScrollDown(1)
	case "pgup":
		m.helpVP.HalfPageUp()
	case "pgdown", "space":
		m.helpVP.HalfPageDown()
	case "home", "g":
		m.helpVP.GotoTop()
	case "end", "G":
		m.helpVP.GotoBottom()
	}
	return m, nil
}

func (m Model) renderHelp() string {
	body := lipgloss.NewStyle().PaddingLeft(1).Render(m.helpVP.View())
	foot := tr("↑↓ scroll · ? or esc close")
	if m.helpVP.TotalLineCount() <= m.helpVP.Height() {
		foot = tr("? or esc close")
	}
	return strings.Join([]string{m.renderHeader(), body, stMuted.Render(foot)}, "\n")
}
