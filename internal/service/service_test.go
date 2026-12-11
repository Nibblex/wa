package service

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Nibblex/wa/internal/supervise"
)

// fakeSys is a machine under a temporary root: a /proc with the given
// processes, the init's traces, a wacli, and init commands that only log.
type fakeSys struct {
	*System
	root string

	mu      sync.Mutex
	ran     []string
	running bool              // the service's wa sync answers
	answer  map[string]string // canned output per command
	fail    map[string]bool
}

func newSys(t *testing.T, euid int, pid1 string, procs map[int][]string, traces ...string) *fakeSys {
	t.Helper()
	root := t.TempDir()
	mk := func(path, body string, mode os.FileMode) {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	mk("proc/1/comm", pid1+"\n", 0o644)
	for pid, args := range procs {
		dir := filepath.Join("proc", strconv.Itoa(pid))
		mk(filepath.Join(dir, "comm"), filepath.Base(args[0])+"\n", 0o644)
		mk(filepath.Join(dir, "cmdline"), strings.Join(args, "\x00")+"\x00", 0o644)
	}
	for _, tr := range traces {
		if err := os.MkdirAll(filepath.Join(root, tr), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk("usr/local/bin/wacli", "#!/bin/sh\n", 0o755)
	f := &fakeSys{root: root, answer: map[string]string{}, fail: map[string]bool{}}
	env := map[string]string{"HOME": "/home/alice", "SUDO_USER": "alice"}
	alice := &user.User{Username: "alice", HomeDir: "/home/alice", Uid: "1000"}
	f.System = &System{
		Root: root, Euid: euid, Exe: "/usr/local/bin/wa", Out: &strings.Builder{},
		Wait: 2 * time.Second, Poll: 10 * time.Millisecond,
		Getenv:   func(k string) string { return env[k] },
		Current:  func() (*user.User, error) { return alice, nil },
		Lookup:   func(n string) (*user.User, error) { return alice, nil },
		LookPath: func(string) (string, error) { return "/usr/local/bin/wacli", nil },
		Run:      f.run,
		Query:    f.query,
	}
	return f
}

var starts = []string{"systemctl --user restart wa-sync", "rc-service wa-sync restart", "sv restart", "s6-svc -u -r", "dinitctl enable wa-sync", "dinitctl start wa-sync"}
var stops = []string{"systemctl --user disable --now wa-sync", "rc-service wa-sync stop", "sv down", "s6-svc -d", "dinitctl stop wa-sync"}

func (f *fakeSys) run(name string, args ...string) (string, error) {
	cmd := strings.TrimSpace(name + " " + strings.Join(args, " "))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ran = append(f.ran, cmd)
	for _, s := range starts {
		if strings.HasPrefix(cmd, s) && !f.fail[cmd] {
			f.running = true
		}
	}
	for _, s := range stops {
		if strings.HasPrefix(cmd, s) {
			f.running = false
		}
	}
	if f.fail[cmd] {
		return f.answer[cmd], errors.New("exit status 1")
	}
	return f.answer[cmd], nil
}

func (f *fakeSys) query(string) (supervise.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.running {
		return supervise.Status{}, supervise.ErrNoSupervisor
	}
	return supervise.Status{Supervisor: 4242}, nil
}

func (f *fakeSys) commands() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.ran, "\n")
}

func (f *fakeSys) out() string { return f.Out.(*strings.Builder).String() }

func (f *fakeSys) file(t *testing.T, path string) (string, os.FileMode) {
	t.Helper()
	full := filepath.Join(f.root, path)
	b, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(full)
	return string(b), st.Mode().Perm()
}

// supervisorFIFO plays runsv or s6-supervise: once dir exists, it makes the
// control FIFO and keeps it open for reading.
func (f *fakeSys) supervisorFIFO(t *testing.T, fifo string) {
	t.Helper()
	full := filepath.Join(f.root, fifo)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(10 * time.Millisecond):
			}
			if _, err := os.Stat(filepath.Dir(filepath.Dir(full))); err != nil {
				continue
			}
			_ = os.MkdirAll(filepath.Dir(full), 0o755)
			if err := syscall.Mkfifo(full, 0o600); err != nil && !errors.Is(err, os.ErrExist) {
				return
			}
			r, err := os.OpenFile(full, os.O_RDONLY|syscall.O_NONBLOCK, 0)
			if err != nil {
				return
			}
			<-done
			r.Close()
			return
		}
	}()
}

func TestKind(t *testing.T) {
	for _, c := range []struct {
		pid1   string
		traces []string
		want   Kind
	}{
		{"systemd", []string{"run/systemd/system"}, Systemd},
		{"runit", nil, Runit},
		{"runsvdir", nil, Runit},
		{"s6-svscan", nil, S6},
		{"dinit", nil, Dinit},
		{"init", []string{"run/openrc"}, OpenRC},
		{"openrc-init", nil, OpenRC},
	} {
		f := newSys(t, 0, c.pid1, nil, c.traces...)
		if k, err := f.Kind(); err != nil || k != c.want {
			t.Errorf("%s: %v %v", c.pid1, k, err)
		}
	}
	if _, err := newSys(t, 0, "bash", nil).Kind(); err == nil {
		t.Error("bash taken for an init system")
	}
}

func TestTargetRefuses(t *testing.T) {
	if _, err := newSys(t, 0, "systemd", nil, "run/systemd/system").Target(""); err == nil || !strings.Contains(err.Error(), "without sudo") {
		t.Errorf("systemd as root: %v", err)
	}
	if _, err := newSys(t, 1000, "init", nil, "run/openrc").Target(""); err == nil || !strings.Contains(err.Error(), "sudo") {
		t.Errorf("OpenRC as a user: %v", err)
	}
	f := newSys(t, 0, "init", nil, "run/openrc")
	f.Getenv = func(string) string { return "" }
	if _, err := f.Target(""); err == nil || !strings.Contains(err.Error(), "--user") {
		t.Errorf("root without SUDO_USER: %v", err)
	}
	if _, err := f.Target("root"); err == nil {
		t.Error("installed for root")
	}
	f = newSys(t, 0, "init", nil, "run/openrc")
	f.Exe = "/opt/my apps/wa"
	if _, err := f.Target(""); err == nil || !strings.Contains(err.Error(), "unsupported path") {
		t.Errorf("path with a space: %v", err)
	}
	f = newSys(t, 0, "init", nil, "run/openrc")
	os.Remove(filepath.Join(f.root, "usr/local/bin/wacli"))
	if _, err := f.Target(""); err == nil || !strings.Contains(err.Error(), "cannot find wacli") {
		t.Errorf("no wacli: %v", err)
	}
	if _, err := newSys(t, 0, "s6-svscan", map[int][]string{1: {"s6-svscan", "/run/service"}}, "run/s6-rc").Target(""); err == nil || !strings.Contains(err.Error(), "s6-rc") {
		t.Errorf("s6-rc: %v", err)
	}
}

func TestInstallSystemd(t *testing.T) {
	f := newSys(t, 1000, "systemd", nil, "run/systemd/system")
	f.answer["loginctl show-user alice --property=Linger --value"] = "no"
	tg, err := f.Target("")
	if err != nil {
		t.Fatal(err)
	}
	if tg.Socket != "/home/alice/.local/state/wa/sync.sock" || tg.Path != "/usr/local/bin:/usr/bin:/bin" {
		t.Fatalf("target %+v", tg)
	}
	if err := f.Install(tg); err != nil {
		t.Fatal(err, f.out())
	}
	unit, mode := f.file(t, "/home/alice/.config/systemd/user/wa-sync.service")
	if !strings.Contains(unit, "\nExecStart=/usr/local/bin/wa sync\n") || !strings.Contains(unit, "\nEnvironment=PATH=/usr/local/bin:/usr/bin:/bin\n") || strings.Contains(unit, "%h/.local/bin/wa") || mode != 0o644 {
		t.Fatalf("unit (%v):\n%s", mode, unit)
	}
	want := "systemctl --user daemon-reload\nsystemctl --user enable wa-sync\nsystemctl --user restart wa-sync\nloginctl show-user alice --property=Linger --value\nloginctl enable-linger"
	if f.commands() != want {
		t.Fatalf("commands:\n%s", f.commands())
	}
	if !strings.Contains(f.out(), "running (pid 4242)") {
		t.Fatalf("output:\n%s", f.out())
	}

	// No lingering allowed: say how to get it.
	f = newSys(t, 1000, "systemd", nil, "run/systemd/system")
	f.fail["loginctl enable-linger"] = true
	tg, _ = f.Target("")
	if err := f.Install(tg); err != nil || !strings.Contains(f.out(), "sudo loginctl enable-linger alice") {
		t.Fatalf("%v\n%s", err, f.out())
	}

	if err := f.Uninstall(tg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.root, "home/alice/.config/systemd/user/wa-sync.service")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unit left behind")
	}
	if !strings.HasSuffix(f.commands(), "systemctl --user disable --now wa-sync\nsystemctl --user daemon-reload") {
		t.Fatalf("commands:\n%s", f.commands())
	}
}

func TestInstallOpenRC(t *testing.T) {
	f := newSys(t, 0, "init", nil, "run/openrc")
	f.LookPath = func(string) (string, error) { return "", errors.New("not in root's PATH") }
	if err := os.MkdirAll(filepath.Join(f.root, "home/alice/.local/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "home/alice/.local/bin/wacli"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.Exe = "/home/alice/.local/bin/wa"
	tg, err := f.Target("")
	if err != nil {
		t.Fatal(err)
	}
	if tg.Wacli != "/home/alice/.local/bin/wacli" || tg.Path != "/home/alice/.local/bin:/usr/local/bin:/usr/bin:/bin" {
		t.Fatalf("target %+v", tg)
	}
	if err := f.Install(tg); err != nil {
		t.Fatal(err, f.out())
	}
	script, mode := f.file(t, "/etc/init.d/wa-sync")
	if !strings.Contains(script, `command="/home/alice/.local/bin/wa"`) || mode != 0o755 {
		t.Fatalf("init script (%v)", mode)
	}
	conf, _ := f.file(t, "/etc/conf.d/wa-sync")
	if !strings.Contains(conf, "WA_SYNC_USER=alice\n") || !strings.Contains(conf, "WA_SYNC_PATH=/home/alice/.local/bin:/usr/local/bin:/usr/bin:/bin\n") {
		t.Fatalf("conf:\n%s", conf)
	}
	if f.commands() != "rc-update add wa-sync default\nrc-service wa-sync restart" {
		t.Fatalf("commands:\n%s", f.commands())
	}
	if err := f.Uninstall(tg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.root, "etc/init.d/wa-sync")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("init script left behind")
	}
}

func TestInstallRunit(t *testing.T) {
	f := newSys(t, 0, "runit", map[int][]string{57: {"runsvdir", "-P", "/var/service", "log: ......"}}, "etc/sv", "var/service")
	tg, err := f.Target("")
	if err != nil {
		t.Fatal(err)
	}
	if tg.ScanDir != "/var/service" || tg.SvDir != "/etc/sv" {
		t.Fatalf("target %+v", tg)
	}
	f.supervisorFIFO(t, "/etc/sv/wa-sync/supervise/ok")
	if err := f.Install(tg); err != nil {
		t.Fatal(err, f.out())
	}
	run, mode := f.file(t, "/etc/sv/wa-sync/run")
	if !strings.Contains(run, "WA_SYNC_USER=alice\n") || !strings.Contains(run, "PATH=/usr/local/bin:/usr/bin:/bin /usr/local/bin/wa sync\n") || mode != 0o755 {
		t.Fatalf("run (%v):\n%s", mode, run)
	}
	if _, mode := f.file(t, "/etc/sv/wa-sync/log/run"); mode != 0o755 {
		t.Fatalf("log/run mode %v", mode)
	}
	if dest, err := os.Readlink(filepath.Join(f.root, "var/service/wa-sync")); err != nil || dest != "/etc/sv/wa-sync" {
		t.Fatalf("link %q %v", dest, err)
	}
	if f.commands() != "sv restart /var/service/wa-sync" {
		t.Fatalf("commands:\n%s", f.commands())
	}
}

func TestInstallS6(t *testing.T) {
	f := newSys(t, 0, "s6-svscan", map[int][]string{1: {"s6-svscan", "-t0", "/etc/s6"}}, "etc/s6")
	tg, err := f.Target("")
	if err != nil {
		t.Fatal(err)
	}
	if tg.ScanDir != "/etc/s6" {
		t.Fatalf("scan dir %q", tg.ScanDir)
	}
	f.supervisorFIFO(t, "/etc/s6/wa-sync/supervise/control")
	if err := f.Install(tg); err != nil {
		t.Fatal(err, f.out())
	}
	if run, _ := f.file(t, "/etc/s6/wa-sync/run"); !strings.Contains(run, "PATH=/usr/local/bin:/usr/bin:/bin /usr/local/bin/wa sync\n") {
		t.Fatalf("run:\n%s", run)
	}
	if _, err := os.Stat(filepath.Join(f.root, "etc/s6/.wa-sync-new")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("staging directory left behind")
	}
	if f.commands() != "s6-svscanctl -a /etc/s6\ns6-svc -u -r /etc/s6/wa-sync" {
		t.Fatalf("commands:\n%s", f.commands())
	}
}

func TestInstallDinit(t *testing.T) {
	f := newSys(t, 0, "dinit", nil, "etc/dinit.d")
	f.fail["dinitctl enable wa-sync"] = true
	f.answer["dinitctl enable wa-sync"] = "dinitctl: service already enabled."
	tg, err := f.Target("")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Install(tg); err != nil {
		t.Fatal(err, f.out())
	}
	svc, _ := f.file(t, "/etc/dinit.d/wa-sync")
	env, _ := f.file(t, "/etc/dinit.d/wa-sync.env")
	if !strings.Contains(svc, "command = /usr/local/bin/wa sync\n") || !strings.Contains(svc, "run-as = alice\n") || !strings.Contains(env, "HOME=/home/alice\n") {
		t.Fatalf("service:\n%s\nenv:\n%s", svc, env)
	}
	if f.commands() != "dinitctl stop wa-sync\ndinitctl reload wa-sync\ndinitctl enable wa-sync\ndinitctl start wa-sync" {
		t.Fatalf("commands:\n%s", f.commands())
	}
}

// A wa sync started by hand keeps the socket: the service's own cannot
// start, and the installer says so instead of reporting success.
func TestInstallSeesAForeignWaSync(t *testing.T) {
	f := newSys(t, 0, "init", nil, "run/openrc")
	f.Query = func(string) (supervise.Status, error) { return supervise.Status{Supervisor: 777}, nil }
	f.Wait = 100 * time.Millisecond
	tg, _ := f.Target("")
	if err := f.Install(tg); err == nil || !strings.Contains(err.Error(), "pid 777") {
		t.Fatalf("err %v", err)
	}
}

// Every file in contrib/ still holds what the installer fills in.
func TestFilesFromContrib(t *testing.T) {
	for _, k := range []Kind{Systemd, OpenRC, Runit, S6, Dinit} {
		files, err := Files(Target{Kind: k, User: "bob", Home: "/home/bob", WA: "/opt/wa", Wacli: "/opt/wacli", Path: "/opt:/usr/bin", UnitDir: "/u", SvDir: "/sv", ScanDir: "/scan"})
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		for _, file := range files {
			for _, line := range strings.Split(string(file.Data), "\n") {
				if !strings.HasPrefix(strings.TrimSpace(line), "#") && strings.Contains(line, "alice") {
					t.Errorf("%s %s: %q", k, file.Path, line)
				}
			}
		}
	}
}
