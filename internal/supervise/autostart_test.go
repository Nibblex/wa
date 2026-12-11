package supervise

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestHelperSupervisor is not a test: Ensure runs the test binary with this
// name as the autostarted wa sync.
func TestHelperSupervisor(t *testing.T) {
	if os.Getenv("WA_TEST_HELPER_SUPERVISOR") != "1" {
		t.Skip("helper process")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	err := Run(ctx, Options{
		Wacli: os.Getenv("WA_TEST_WACLI"), Socket: os.Getenv("WA_TEST_SOCKET"), Autostarted: true,
		BackoffMin: 50 * time.Millisecond, AuthPoll: 100 * time.Millisecond, StopWait: 2 * time.Second,
	})
	if err != nil {
		os.Stderr.WriteString("helper: " + err.Error() + "\n")
		os.Exit(1)
	}
	os.Exit(0)
}

// useHelper makes Ensure start the helper over f's fake wacli, and counts
// how many it starts.
func useHelper(t *testing.T, f *fake) *int {
	t.Helper()
	var mu sync.Mutex
	n := 0
	prev := autostartCommand
	autostartCommand = func(socket string) (*exec.Cmd, error) {
		mu.Lock()
		n++
		mu.Unlock()
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperSupervisor$")
		cmd.Env = append(os.Environ(), "WA_TEST_HELPER_SUPERVISOR=1", "WA_TEST_WACLI="+f.opt.Wacli, "WA_TEST_SOCKET="+socket)
		return cmd, nil
	}
	t.Cleanup(func() {
		autostartCommand = prev
		_ = Quit(f.opt.Socket, 10*time.Second) // whatever is still running
	})
	return &n
}

func TestEnsureStartsOneInTheBackground(t *testing.T) {
	t.Setenv("WA_SYNC_AUTOSTART", "")
	f := newFake(t, false)
	starts := useHelper(t, f)

	var wg sync.WaitGroup
	results := make([]bool, 3)
	errs := make([]error, 3)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = Ensure(f.opt.Socket)
		}(i)
	}
	wg.Wait()
	started := 0
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("Ensure %d: %v", i, errs[i])
		}
		if results[i] {
			started++
		}
	}
	if started != 1 || *starts != 1 {
		t.Fatalf("started %d (commands %d), want exactly one", started, *starts)
	}
	st, err := Query(f.opt.Socket)
	if err != nil || !st.Autostarted || st.Supervisor == os.Getpid() || st.Supervisor == 0 {
		t.Fatalf("status %+v %v", st, err)
	}
	if _, err := os.Stat(LogPath(f.opt.Socket)); err != nil {
		t.Fatalf("no log: %v", err)
	}
	// Already running: nothing to do.
	if again, err := Ensure(f.opt.Socket); again || err != nil || *starts != 1 {
		t.Fatalf("second Ensure: %v %v", again, err)
	}
}

func TestEnsureCanBeTurnedOff(t *testing.T) {
	f := newFake(t, false)
	starts := useHelper(t, f)
	for _, v := range []string{"0", "off", "false", "No"} {
		t.Setenv("WA_SYNC_AUTOSTART", v)
		if started, err := Ensure(f.opt.Socket); started || !errors.Is(err, ErrAutostartOff) {
			t.Fatalf("%s: %v %v", v, started, err)
		}
	}
	if *starts != 0 {
		t.Fatal("started anyway")
	}
}

// A wa sync run by an init system replaces an autostarted one: the old one
// stops its wacli and exits, and the socket stays the new one's.
func TestInitSystemTakesOverAutostarted(t *testing.T) {
	t.Setenv("WA_SYNC_AUTOSTART", "")
	f := newFake(t, true)
	useHelper(t, f)
	if started, err := Ensure(f.opt.Socket); !started || err != nil {
		t.Fatalf("Ensure: %v %v", started, err)
	}
	f.waitRunning(t)
	old, _ := Query(f.opt.Socket)

	// Another autostarted one does not take over.
	opt := f.opt
	opt.Autostarted = true
	if err := Run(context.Background(), opt); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("autostarted over autostarted: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, f.opt) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, err := Query(f.opt.Socket)
		if err == nil && !st.Autostarted && st.Running {
			if st.PID == old.PID {
				t.Fatal("same wacli as before")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no takeover: %+v %v", st, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if syscall.Kill(old.Supervisor, 0) != syscall.ESRCH {
		t.Fatal("the autostarted wa sync is still alive")
	}
	if syscall.Kill(old.PID, 0) != syscall.ESRCH {
		t.Fatal("its wacli is still alive")
	}
	if _, err := os.Stat(f.opt.Socket); err != nil {
		t.Fatalf("the old one removed the new socket: %v", err)
	}
}

func (f *fake) waitRunning(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if st, err := Query(f.opt.Socket); err == nil && st.Running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("wacli did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
