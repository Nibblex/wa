package supervise

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// ErrAutostartOff means WA_SYNC_AUTOSTART turns autostart off.
var ErrAutostartOff = errors.New("wa sync autostart is off (WA_SYNC_AUTOSTART)")

// autostartCommand builds the command that runs wa sync; tests replace it.
var autostartCommand = func(socket string) (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return exec.Command(exe, "sync", "--autostarted", "--socket", socket), nil
}

// LogPath is where an autostarted wa sync writes: next to its socket.
func LogPath(socket string) string { return filepath.Join(filepath.Dir(socket), "sync.log") }

// autostartOff reports whether $WA_SYNC_AUTOSTART turns autostart off.
func autostartOff() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("WA_SYNC_AUTOSTART"))) {
	case "0", "false", "no", "off":
		return true
	}
	return false
}

// Ensure makes sure a wa sync answers on socket: when none does, it starts
// one in the background, in its own session so that it outlives whoever
// started it (the TUI, the MCP server, wa auth), and waits until it answers.
// One run by an init system takes its place later on. started tells whether
// this call started it.
func Ensure(socket string) (started bool, err error) {
	if _, err := Query(socket); err == nil {
		return false, nil
	}
	if autostartOff() {
		return false, ErrAutostartOff
	}
	dir := filepath.Dir(socket)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}

	// One starter at a time: two wa opening together must not race.
	lock, err := os.OpenFile(filepath.Join(dir, "autostart.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return false, err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) //nolint:errcheck // closing releases it too
	if _, err := Query(socket); err == nil {
		return false, nil // the other starter won
	}

	logPath := LogPath(socket)
	if st, err := os.Stat(logPath); err == nil && st.Size() > 4<<20 {
		_ = os.Rename(logPath, logPath+".1") // keep one old log
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return false, err
	}
	defer logFile.Close() // the child keeps its own descriptor

	cmd, err := autostartCommand(socket)
	if err != nil {
		return false, err
	}
	cmd.Stdin = nil
	cmd.Stdout, cmd.Stderr = logFile, logFile
	// Its own session: no terminal, no hangup when the terminal closes, and
	// no Pdeathsig, so it outlives wa.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return false, fmt.Errorf("starting wa sync: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }() // reaps it if it dies while wa runs

	deadline := time.After(5 * time.Second)
	for {
		if _, err := Query(socket); err == nil {
			return true, nil
		}
		select {
		case err := <-exited:
			return false, fmt.Errorf("wa sync exited (%v); see %s", err, logPath)
		case <-deadline:
			return false, fmt.Errorf("wa sync did not answer in time; see %s", logPath)
		case <-time.After(50 * time.Millisecond):
		}
	}
}
