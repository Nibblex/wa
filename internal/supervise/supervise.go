// Package supervise runs `wacli sync --follow`, the process that owns the
// WhatsApp session, so that any init system (or none) can keep it online by
// running `wa sync`.
//
// The supervisor restarts wacli when it exits, waits without spinning while
// WhatsApp is not linked, and serves a private control socket. Through it a
// client (package maint) pauses the sync to let wacli take its store lock for
// a moment. A pause is a lease: it lasts while the client's connection stays
// open, so a client that dies mid-operation can never leave sync stopped.
package supervise

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// SocketPath is where the control socket lives: $WA_SYNC_SOCKET, else
// $XDG_STATE_HOME/wa/sync.sock, else ~/.local/state/wa/sync.sock. It depends
// on HOME, not on a login session, so a service started by any init and the
// TUI in a terminal agree on it.
func SocketPath() string {
	if p := strings.TrimSpace(os.Getenv("WA_SYNC_SOCKET")); p != "" {
		return p
	}
	if x := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); x != "" {
		return filepath.Join(x, "wa", "sync.sock")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "wa", "sync.sock")
}

// Options configures a supervisor.
type Options struct {
	Wacli    string   // wacli binary
	SyncArgs []string // extra arguments for `wacli sync --follow`
	Socket   string   // control socket path
	Log      io.Writer

	// Timings; zero picks the defaults.
	BackoffMin time.Duration // first restart delay (2s)
	BackoffMax time.Duration // longest restart delay (1m)
	StableRun  time.Duration // a run this long resets the backoff (1m)
	AuthPoll   time.Duration // how often to check for a link while unlinked (30s)
	StopWait   time.Duration // grace before SIGKILL when stopping wacli (30s)
	MaxPause   time.Duration // a lease ends after this even if held (30m)

	// Autostarted marks a wa sync that wa started by itself (see Ensure).
	// One run by an init system takes its place: it asks it to quit.
	Autostarted bool
}

func (o *Options) defaults() {
	set := func(d *time.Duration, v time.Duration) {
		if *d == 0 {
			*d = v
		}
	}
	set(&o.BackoffMin, 2*time.Second)
	set(&o.BackoffMax, time.Minute)
	set(&o.StableRun, time.Minute)
	set(&o.AuthPoll, 30*time.Second)
	set(&o.StopWait, 30*time.Second)
	set(&o.MaxPause, 30*time.Minute)
	if o.Log == nil {
		o.Log = os.Stderr
	}
	if o.Wacli == "" {
		o.Wacli = "wacli"
	}
	if o.Socket == "" {
		o.Socket = SocketPath()
	}
}

// Status is what the control socket reports.
type Status struct {
	Running     bool `json:"running"` // wacli sync is up
	PID         int  `json:"pid,omitempty"`
	Paused      bool `json:"paused"`      // a client holds a pause
	Linked      bool `json:"linked"`      // wacli reports an authenticated store
	Restarts    int  `json:"restarts"`    // unexpected exits since start
	Autostarted bool `json:"autostarted"` // started by wa, not by an init system
	Supervisor  int  `json:"supervisor_pid"`
}

// request and reply are the control protocol: one JSON object per line.
type request struct {
	Op string `json:"op"` // "pause", "resume", "status", "quit"
}

type reply struct {
	OK     bool    `json:"ok"`
	Error  string  `json:"error,omitempty"`
	Status *Status `json:"status,omitempty"`
}

type supervisor struct {
	opt Options

	mu       sync.Mutex
	cmd      *exec.Cmd
	exited   chan struct{} // closed when cmd exits
	paused   bool
	linked   bool
	checked  bool // linked holds a real answer
	restarts int
	wake     chan struct{} // nudges the main loop (pause ended)
	quit     context.CancelFunc
}

// Run supervises wacli until ctx ends (or a client asks it to quit), then
// stops it and returns nil.
func Run(ctx context.Context, opt Options) error {
	opt.defaults()
	ctx, quit := context.WithCancel(ctx)
	defer quit()
	s := &supervisor{opt: opt, wake: make(chan struct{}, 1), quit: quit}

	ln, err := listen(opt.Socket, opt.Autostarted, opt.StopWait+10*time.Second)
	if err != nil {
		return err
	}
	mine, _ := os.Stat(opt.Socket)
	defer func() { // unless a successor already put its own socket there
		if cur, err := os.Stat(opt.Socket); err == nil && mine != nil && os.SameFile(cur, mine) {
			_ = os.Remove(opt.Socket)
		}
	}()
	defer ln.Close()
	go s.serve(ctx, ln)

	s.logf("supervising %s sync --follow; control socket %s", opt.Wacli, opt.Socket)
	backoff := opt.BackoffMin
	for {
		if ctx.Err() != nil {
			s.stopChild()
			s.logf("stopped")
			return nil
		}
		if s.isPaused() {
			s.sleep(ctx, time.Hour) // until resumed or cancelled
			continue
		}
		if !s.checkLinked(ctx) {
			s.sleep(ctx, opt.AuthPoll)
			continue
		}
		started := time.Now()
		exited, err := s.startChild()
		if errors.Is(err, errPaused) {
			continue // a pause arrived while checking the link
		}
		if err != nil {
			s.logf("cannot start wacli: %v; retrying in %s", err, backoff)
			s.sleep(ctx, backoff)
			backoff = min(backoff*2, opt.BackoffMax)
			continue
		}
		select {
		case <-ctx.Done():
			continue // the loop head stops the child
		case <-exited:
		}
		code := s.reap()
		if s.isPaused() || ctx.Err() != nil {
			continue // stopped on purpose
		}
		if time.Since(started) >= opt.StableRun {
			backoff = opt.BackoffMin
		}
		s.mu.Lock()
		s.restarts++
		s.mu.Unlock()
		s.logf("wacli sync exited (%s) after %s; restarting in %s", code, time.Since(started).Round(time.Second), backoff)
		s.sleep(ctx, backoff)
		backoff = min(backoff*2, opt.BackoffMax)
	}
}

func (s *supervisor) logf(format string, args ...any) {
	fmt.Fprintf(s.opt.Log, "wa sync: "+format+"\n", args...)
}

// sleep waits for d, a cancelled ctx, or a wake-up.
func (s *supervisor) sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	case <-s.wake:
	}
}

func (s *supervisor) nudge() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *supervisor) isPaused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused
}

// checkLinked asks wacli whether the store is authenticated, logging only
// when the answer changes.
func (s *supervisor) checkLinked(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.opt.Wacli, "--read-only", "--json", "auth", "status")
	cmd.Env = append(os.Environ(), "WACLI_READONLY=1")
	out, err := cmd.Output()
	var env struct {
		Success bool `json:"success"`
		Data    struct {
			Authenticated bool `json:"authenticated"`
		} `json:"data"`
	}
	linked := err == nil && json.Unmarshal(out, &env) == nil && env.Success && env.Data.Authenticated
	s.mu.Lock()
	changed := !s.checked || linked != s.linked
	s.linked, s.checked = linked, true
	s.mu.Unlock()
	if changed || !linked && err != nil {
		switch {
		case err != nil:
			s.logf("cannot ask wacli for its link state: %v; retrying every %s", err, s.opt.AuthPoll)
		case !linked:
			s.logf("WhatsApp is not linked; run \"wa auth\", or press c in wa. Checking again every %s", s.opt.AuthPoll)
		}
	}
	return linked
}

var errPaused = errors.New("paused")

// startChild starts wacli unless a pause is held. The check and the start
// happen under the same lock as pause, so wacli can never start after a pause
// was granted.
func (s *supervisor) startChild() (<-chan struct{}, error) {
	args := append([]string{"sync", "--follow"}, s.opt.SyncArgs...)
	cmd := exec.Command(s.opt.Wacli, args...)
	cmd.Stdout, cmd.Stderr = s.opt.Log, s.opt.Log
	// wacli must never outlive its supervisor: a leftover wacli would keep
	// the store lock with nobody able to pause it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	exited := make(chan struct{})
	s.mu.Lock()
	if s.paused {
		s.mu.Unlock()
		return nil, errPaused
	}
	if err := cmd.Start(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.cmd, s.exited = cmd, exited
	s.mu.Unlock()
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	s.logf("started wacli sync (pid %d)", cmd.Process.Pid)
	return exited, nil
}

// reap forgets the exited child and describes how it ended.
func (s *supervisor) reap() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	code := "unknown status"
	if s.cmd != nil && s.cmd.ProcessState != nil {
		code = s.cmd.ProcessState.String()
	}
	s.cmd, s.exited = nil, nil
	return code
}

// stopChild ends wacli: SIGTERM, then SIGKILL after StopWait. It returns once
// the process is gone, so its store lock is free.
func (s *supervisor) stopChild() {
	s.mu.Lock()
	cmd, exited := s.cmd, s.exited
	s.mu.Unlock()
	if cmd == nil || exited == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(s.opt.StopWait):
		s.logf("wacli did not stop within %s; killing it", s.opt.StopWait)
		_ = cmd.Process.Kill()
		<-exited
	}
}

// ---- control socket -----------------------------------------------------------

// listen opens the control socket, replacing a stale socket file. When
// another supervisor answers, it refuses, unless that one was autostarted
// and this one was not: then it asks it to quit and takes its place.
func listen(path string, autostarted bool, quitWait time.Duration) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		st, err := Query(path)
		if err != nil || !st.Autostarted || autostarted {
			return nil, fmt.Errorf("another wa sync is already running (%s)", path)
		}
		if err := Quit(path, quitWait); err != nil {
			return nil, fmt.Errorf("the wa sync that wa started could not be stopped: %w", err)
		}
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// Owner only. Until the chmod the default mode already denies others
	// write access, which connecting needs; handle also checks the peer.
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false) // Run removes it
	return ln, nil
}

func (s *supervisor) serve(ctx context.Context, ln net.Listener) {
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go s.handle(ctx, c.(*net.UnixConn))
	}
}

// sameUser accepts only connections from our own user (the socket's mode
// already does; this guards against a too permissive umask or directory),
// and from root, which can do anything anyway and checks the service it
// installs (wa sync --install).
func sameUser(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || credErr != nil {
		return false
	}
	return int(cred.Uid) == os.Getuid() || cred.Uid == 0
}

func (s *supervisor) handle(ctx context.Context, c *net.UnixConn) {
	defer c.Close()
	if !sameUser(c) {
		return
	}
	enc := json.NewEncoder(c)
	lines := bufio.NewScanner(c)
	holding := false
	defer func() {
		if holding { // the client went away: end its lease
			s.resume("client disconnected")
		}
	}()

	// While holding a lease, a closed connection or MaxPause ends it.
	reqs := make(chan request)
	go func() {
		defer close(reqs)
		for lines.Scan() {
			var r request
			if json.Unmarshal(lines.Bytes(), &r) != nil {
				r.Op = "invalid"
			}
			reqs <- r
		}
	}()
	var leaseEnd <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-leaseEnd:
			s.logf("pause lasted %s; resuming", s.opt.MaxPause)
			holding = false
			s.resume("")
			_ = enc.Encode(reply{OK: false, Error: "pause expired"})
			return
		case r, ok := <-reqs:
			if !ok {
				return
			}
			switch r.Op {
			case "status":
				st := s.status()
				_ = enc.Encode(reply{OK: true, Status: &st})
			case "pause":
				if holding {
					_ = enc.Encode(reply{OK: true})
					continue
				}
				if err := s.pause(); err != nil {
					_ = enc.Encode(reply{Error: err.Error()})
					continue
				}
				holding = true
				leaseEnd = time.After(s.opt.MaxPause)
				_ = enc.Encode(reply{OK: true})
			case "resume":
				if holding {
					holding, leaseEnd = false, nil
					s.resume("")
				}
				_ = enc.Encode(reply{OK: true})
			case "quit":
				s.logf("asked to quit")
				_ = enc.Encode(reply{OK: true})
				s.quit()
			default:
				_ = enc.Encode(reply{Error: fmt.Sprintf("unknown op %q", r.Op)})
			}
		}
	}
}

var errBusy = errors.New("sync is already paused by another client")

// pause stops wacli and keeps it stopped until resume.
func (s *supervisor) pause() error {
	s.mu.Lock()
	if s.paused {
		s.mu.Unlock()
		return errBusy
	}
	s.paused = true
	s.mu.Unlock()
	s.stopChild()
	s.logf("paused")
	return nil
}

func (s *supervisor) resume(why string) {
	s.mu.Lock()
	s.paused = false
	s.mu.Unlock()
	if why != "" {
		s.logf("resuming: %s", why)
	} else {
		s.logf("resuming")
	}
	s.nudge()
}

func (s *supervisor) status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{Paused: s.paused, Linked: s.linked, Restarts: s.restarts,
		Autostarted: s.opt.Autostarted, Supervisor: os.Getpid()}
	if s.cmd != nil && s.cmd.Process != nil {
		st.Running, st.PID = true, s.cmd.Process.Pid
	}
	return st
}

// ---- client -------------------------------------------------------------------

// ErrNoSupervisor means nothing answers on the control socket.
var ErrNoSupervisor = errors.New("wa sync is not running")

// Lease is a held pause; Release (or closing, or the holder dying) ends it.
type Lease struct {
	conn net.Conn
	r    *bufio.Scanner
}

// Pause asks the supervisor at socket to stop wacli and returns once it is
// stopped, so its store lock is free.
func Pause(socket string, timeout time.Duration) (*Lease, error) {
	c, err := net.DialTimeout("unix", socket, 2*time.Second)
	if err != nil {
		return nil, ErrNoSupervisor
	}
	l := &Lease{conn: c, r: bufio.NewScanner(c)}
	if err := l.call("pause", timeout); err != nil {
		c.Close()
		return nil, err
	}
	return l, nil
}

// Release ends the pause; the supervisor starts wacli again.
func (l *Lease) Release() error {
	defer l.conn.Close()
	return l.call("resume", 10*time.Second)
}

func (l *Lease) call(op string, timeout time.Duration) error {
	_ = l.conn.SetDeadline(time.Now().Add(timeout))
	defer l.conn.SetDeadline(time.Time{})
	if err := json.NewEncoder(l.conn).Encode(request{Op: op}); err != nil {
		return err
	}
	if !l.r.Scan() {
		if err := l.r.Err(); err != nil {
			return err
		}
		return errors.New("wa sync closed the connection")
	}
	var rep reply
	if err := json.Unmarshal(l.r.Bytes(), &rep); err != nil {
		return err
	}
	if !rep.OK {
		return errors.New(rep.Error)
	}
	return nil
}

// Quit asks the supervisor at socket to stop wacli and exit, and waits
// until its process is gone, so wacli's store lock is free.
func Quit(socket string, wait time.Duration) error {
	st, err := Query(socket)
	if err != nil {
		return ErrNoSupervisor
	}
	c, err := net.DialTimeout("unix", socket, 2*time.Second)
	if err != nil {
		return ErrNoSupervisor
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(c).Encode(request{Op: "quit"}); err != nil {
		return err
	}
	var rep reply
	if err := json.NewDecoder(c).Decode(&rep); err != nil {
		return err
	}
	if !rep.OK {
		return errors.New(rep.Error)
	}
	gone := func() bool {
		if st.Supervisor > 0 && st.Supervisor != os.Getpid() {
			return syscall.Kill(st.Supervisor, 0) == syscall.ESRCH
		}
		_, err := Query(socket)
		return err != nil
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if gone() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("wa sync still runs after %s", wait)
}

// Query returns the supervisor's status.
func Query(socket string) (Status, error) {
	c, err := net.DialTimeout("unix", socket, 2*time.Second)
	if err != nil {
		return Status{}, ErrNoSupervisor
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(c).Encode(request{Op: "status"}); err != nil {
		return Status{}, err
	}
	var rep reply
	if err := json.NewDecoder(c).Decode(&rep); err != nil {
		return Status{}, err
	}
	if !rep.OK || rep.Status == nil {
		return Status{}, errors.New(rep.Error)
	}
	return *rep.Status, nil
}
