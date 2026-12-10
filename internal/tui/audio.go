package tui

// Voice notes and audio: Enter in message mode fetches the audio into the
// media cache (see media.go) and plays it with mpv in the background.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Nibblex/wa/internal/i18n"
	"github.com/Nibblex/wa/internal/wacli"
)

// player owns at most one playback process. Model copies share the pointer.
type player struct {
	mu  sync.Mutex
	cmd *exec.Cmd
}

// audioState is what the footer shows; gen tells stale messages apart.
type audioState struct {
	gen     int
	msgID   string
	who     string
	playing bool // false while downloading
	started time.Time
	dur     time.Duration
}

type audioReadyMsg struct {
	gen  int
	path string
	dur  time.Duration
	err  error
}

type audioDoneMsg struct{ gen int }
type audioTickMsg struct{ gen int }

// fetchAudioCmd makes sure the audio is cached and measures it.
func (m Model) fetchAudioCmd(gen int, msg wacli.Message) tea.Cmd {
	wa := m.wa
	return func() tea.Msg {
		path, err := fetchMedia(wa, msg, i18n.Mark("this audio"))
		if err != nil {
			return audioReadyMsg{gen: gen, err: err}
		}
		return audioReadyMsg{gen: gen, path: path, dur: probeDuration(path)}
	}
}

// probeDuration asks ffprobe for the length; zero when unknown.
func probeDuration(path string) time.Duration {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1", path).Output()
	if err != nil {
		return 0
	}
	secs, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0
	}
	return time.Duration(secs * float64(time.Second))
}

// playerCommand picks $WA_PLAYER, mpv or ffplay, always without a window or
// terminal of their own.
func playerCommand(path string) (*exec.Cmd, error) {
	if p := strings.TrimSpace(os.Getenv("WA_PLAYER")); p != "" {
		return exec.Command(p, path), nil
	}
	if bin, err := exec.LookPath("mpv"); err == nil {
		return exec.Command(bin, "--no-config", "--no-video", "--no-terminal", "--really-quiet", "--force-window=no", path), nil
	}
	if bin, err := exec.LookPath("ffplay"); err == nil {
		return exec.Command(bin, "-nodisp", "-autoexit", "-loglevel", "quiet", path), nil
	}
	return nil, errors.New(tr("no player found: install mpv"))
}

// start plays path, replacing any current playback.
func (p *player) start(path string) (*exec.Cmd, error) {
	p.stop()
	cmd, err := playerCommand(path)
	if err != nil {
		return nil, err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil // never touch the TUI's terminal
	cmd.SysProcAttr = childAttrs()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.cmd = cmd
	p.mu.Unlock()
	return cmd, nil
}

// stop ends the current playback, if any.
func (p *player) stop() {
	p.mu.Lock()
	cmd := p.cmd
	p.cmd = nil
	p.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
}

func audioTick(gen int) tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return audioTickMsg{gen: gen} })
}

// playSelected plays the selected message, or stops it if it is playing.
func (m Model) playSelected() (tea.Model, tea.Cmd) {
	if m.selIdx < 0 || m.selIdx >= len(m.msgs) {
		return m, nil
	}
	msg := m.msgs[m.selIdx]
	if msg.MediaType != "audio" || msg.Deleted() {
		m.setNote(tr("that message is not an audio"), false)
		return m, nil
	}
	if m.audio != nil && m.audio.msgID == msg.MsgID {
		return m.stopAudio()
	}
	m.player.stop()
	who := tr("me")
	if !msg.FromMe {
		who = oneLine(msg.SenderName)
		if who == "" {
			who = wacli.ShortJID(msg.SenderJID)
		}
	}
	m.audioGen++
	m.audio = &audioState{gen: m.audioGen, msgID: msg.MsgID, who: who}
	m.renderMessages()
	return m, m.fetchAudioCmd(m.audioGen, msg)
}

func (m Model) stopAudio() (tea.Model, tea.Cmd) {
	if m.audio == nil {
		return m, nil
	}
	m.player.stop()
	m.audio = nil
	m.renderMessages()
	m.setNote(tr("audio stopped"), false)
	return m, nil
}

func (m Model) onAudioReady(msg audioReadyMsg) (tea.Model, tea.Cmd) {
	if m.audio == nil || m.audio.gen != msg.gen {
		return m, nil // stopped or replaced meanwhile
	}
	if msg.err != nil {
		m.audio = nil
		m.renderMessages()
		m.setNote(tr("could not download the audio: %v", msg.err), true)
		return m, nil
	}
	cmd, err := m.player.start(msg.path)
	if err != nil {
		m.audio = nil
		m.renderMessages()
		m.setNote(tr("could not play it: %v", err), true)
		return m, nil
	}
	m.audio.playing, m.audio.started, m.audio.dur = true, time.Now(), msg.dur
	gen := msg.gen
	wait := func() tea.Msg {
		_ = cmd.Wait()
		return audioDoneMsg{gen: gen}
	}
	m.renderMessages()
	return m, tea.Batch(wait, audioTick(gen))
}

func (m Model) onAudioDone(msg audioDoneMsg) (tea.Model, tea.Cmd) {
	if m.audio != nil && m.audio.gen == msg.gen {
		m.audio = nil
		m.renderMessages()
	}
	return m, nil
}

func (m Model) onAudioTick(msg audioTickMsg) (tea.Model, tea.Cmd) {
	if m.audio == nil || m.audio.gen != msg.gen || !m.audio.playing {
		return m, nil
	}
	return m, audioTick(msg.gen) // re-render the elapsed time
}

// audioLine is the footer while an audio downloads or plays.
func (m Model) audioLine() string {
	a := m.audio
	if !a.playing {
		return tr("⏳ downloading the audio from %s… · p cancels", a.who)
	}
	el := time.Since(a.started)
	if a.dur > 0 && el > a.dur {
		el = a.dur
	}
	s := "▶ " + a.who + " " + clock(el)
	if a.dur > 0 {
		s += " / " + clock(a.dur)
	}
	return s + tr(" · p stops")
}

func clock(d time.Duration) string {
	sec := int(d.Round(time.Second) / time.Second)
	return fmt.Sprintf("%d:%02d", sec/60, sec%60)
}
