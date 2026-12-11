package supervise

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fake is a wacli stand-in: "sync --follow" holds a lock file with its pid
// until it gets SIGTERM; "auth status" reads the linked file.
type fake struct {
	dir  string
	opt  Options
	logs *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newFake(t *testing.T, linked bool) *fake {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
D="` + dir + `"
case "$*" in
  *"auth status"*)
    if [ -f "$D/linked" ]; then echo '{"success":true,"data":{"authenticated":true}}'
    else echo '{"success":true,"data":{"authenticated":false}}'; fi ;;
  "sync --follow"*)
    if [ -f "$D/lock" ] && kill -0 "$(cat "$D/lock")" 2>/dev/null; then echo "store is locked" >&2; exit 1; fi
    echo $$ > "$D/lock"
    echo "start $$" >> "$D/starts"
    trap 'rm -f "$D/lock"; exit 0' TERM INT
    while :; do sleep 1 & wait $!; done ;;
  *) echo '{"success":false,"error":"unexpected"}'; exit 1 ;;
esac
`
	bin := filepath.Join(dir, "wacli")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	f := &fake{dir: dir, logs: &syncBuffer{}}
	f.setLinked(t, linked)
	f.opt = Options{
		Wacli:      bin,
		Socket:     filepath.Join(dir, "sync.sock"),
		Log:        f.logs,
		BackoffMin: 50 * time.Millisecond,
		BackoffMax: 200 * time.Millisecond,
		StableRun:  time.Second,
		AuthPoll:   100 * time.Millisecond,
		StopWait:   2 * time.Second,
	}
	return f
}

func (f *fake) setLinked(t *testing.T, on bool) {
	p := filepath.Join(f.dir, "linked")
	if on {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		os.Remove(p)
	}
}

// pid of the running fake sync, or 0.
func (f *fake) pid() int {
	b, err := os.ReadFile(filepath.Join(f.dir, "lock"))
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid == 0 || syscall.Kill(pid, 0) != nil {
		return 0
	}
	return pid
}

func (f *fake) starts() int {
	b, _ := os.ReadFile(filepath.Join(f.dir, "starts"))
	return strings.Count(string(b), "start ")
}

// run starts a supervisor and stops it at the end of the test. wait returns
// Run's error once it has returned; it may be called any number of times.
func (f *fake) run(t *testing.T) (cancel func(), wait func() error) {
	t.Helper()
	ctx, cancelCtx := context.WithCancel(context.Background())
	finished := make(chan struct{})
	var runErr error
	go func() {
		runErr = Run(ctx, f.opt)
		close(finished)
	}()
	wait = func() error {
		select {
		case <-finished:
			return runErr
		case <-time.After(5 * time.Second):
			return errors.New("supervisor did not stop")
		}
	}
	t.Cleanup(func() {
		cancelCtx()
		if err := wait(); err != nil {
			t.Error(err)
		}
	})
	return cancelCtx, wait
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestStartsAndRestartsWacli(t *testing.T) {
	f := newFake(t, true)
	f.run(t)
	eventually(t, "wacli to start", func() bool { return f.pid() != 0 })
	first := f.pid()

	// A crash (SIGKILL leaves the lock file behind) is followed by a restart.
	syscall.Kill(first, syscall.SIGKILL)
	eventually(t, "a restart", func() bool { p := f.pid(); return p != 0 && p != first })

	st, err := Query(f.opt.Socket)
	if err != nil || !st.Running || st.Restarts < 1 || !st.Linked || st.Paused {
		t.Fatalf("status %+v %v", st, err)
	}
}

func TestWaitsUntilLinked(t *testing.T) {
	f := newFake(t, false)
	f.run(t)
	time.Sleep(400 * time.Millisecond)
	if f.starts() != 0 {
		t.Fatal("started wacli while not linked")
	}
	if !strings.Contains(f.logs.String(), "not linked") {
		t.Fatalf("no hint in the log: %q", f.logs.String())
	}
	f.setLinked(t, true)
	eventually(t, "wacli to start once linked", func() bool { return f.pid() != 0 })
}

func TestPauseIsALease(t *testing.T) {
	f := newFake(t, true)
	f.run(t)
	eventually(t, "wacli to start", func() bool { return f.pid() != 0 })

	lease, err := Pause(f.opt.Socket, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if f.pid() != 0 {
		t.Fatal("Pause returned while wacli still holds the lock")
	}
	time.Sleep(300 * time.Millisecond) // well past BackoffMin
	if f.pid() != 0 {
		t.Fatal("wacli restarted during the pause")
	}
	if st, _ := Query(f.opt.Socket); !st.Paused || st.Running {
		t.Fatalf("status during pause: %+v", st)
	}
	if _, err := Pause(f.opt.Socket, time.Second); err == nil || !strings.Contains(err.Error(), "already paused") {
		t.Fatalf("second pause: %v", err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "wacli after release", func() bool { return f.pid() != 0 })

	// A client that dies while holding the pause cannot leave sync stopped.
	lease, err = Pause(f.opt.Socket, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	lease.conn.Close()
	eventually(t, "wacli after the client vanished", func() bool { return f.pid() != 0 })
	if st, _ := Query(f.opt.Socket); st.Paused || st.Restarts != 0 {
		t.Fatalf("pauses must not count as crashes: %+v", st)
	}
}

func TestPauseExpires(t *testing.T) {
	f := newFake(t, true)
	f.opt.MaxPause = 300 * time.Millisecond
	f.run(t)
	eventually(t, "wacli to start", func() bool { return f.pid() != 0 })
	if _, err := Pause(f.opt.Socket, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	eventually(t, "wacli after the pause expired", func() bool { return f.pid() != 0 })
}

func TestOneSupervisorPerSocket(t *testing.T) {
	f := newFake(t, true)
	f.run(t)
	eventually(t, "the socket", func() bool { _, err := Query(f.opt.Socket); return err == nil })
	err := Run(context.Background(), f.opt)
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second supervisor: %v", err)
	}
}

func TestStopsWacliOnShutdown(t *testing.T) {
	f := newFake(t, true)
	cancel, wait := f.run(t)
	eventually(t, "wacli to start", func() bool { return f.pid() != 0 })
	cancel()
	if err := wait(); err != nil {
		t.Fatal(err)
	}
	if f.pid() != 0 {
		t.Fatal("wacli outlived the supervisor")
	}
	if _, err := os.Stat(f.opt.Socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("socket left behind")
	}
	if strings.Contains(f.logs.String(), "restarting") {
		t.Fatalf("shutdown logged as a crash: %q", f.logs.String())
	}
}

func TestNoSupervisor(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "none.sock")
	if _, err := Pause(sock, time.Second); !errors.Is(err, ErrNoSupervisor) {
		t.Fatalf("%v", err)
	}
	if _, err := Query(sock); !errors.Is(err, ErrNoSupervisor) {
		t.Fatalf("%v", err)
	}
}

func TestSocketPath(t *testing.T) {
	t.Setenv("WA_SYNC_SOCKET", "")
	t.Setenv("XDG_STATE_HOME", "/x/state")
	if SocketPath() != "/x/state/wa/sync.sock" {
		t.Fatal(SocketPath())
	}
	t.Setenv("WA_SYNC_SOCKET", "/y/s.sock")
	if SocketPath() != "/y/s.sock" {
		t.Fatal(SocketPath())
	}
}
