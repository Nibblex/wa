// Package service installs wa sync as a service of the init system, so that
// it keeps WhatsApp online from boot: a systemd user unit, or, as root, a
// system service that runs as the user under OpenRC, runit, s6 or dinit.
// It writes the files in contrib/, filled with the real user and paths, and
// runs the init system's own commands. Only `wa sync --install` and
// `--uninstall` use it: at run time wa never calls an init system.
package service

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Nibblex/wa/contrib"
	"github.com/Nibblex/wa/internal/supervise"
)

// Kind is an init system.
type Kind string

const (
	Systemd Kind = "systemd"
	OpenRC  Kind = "OpenRC"
	Runit   Kind = "runit"
	S6      Kind = "s6"
	Dinit   Kind = "dinit"
)

// System is what the installer looks at and acts on. Real returns the
// actual one; tests build their own.
type System struct {
	Root     string // filesystem root; "" is /
	Euid     int
	Getenv   func(string) string
	Current  func() (*user.User, error)
	Lookup   func(name string) (*user.User, error)
	LookPath func(string) (string, error)
	Run      func(name string, args ...string) (string, error) // output and error
	Query    func(socket string) (supervise.Status, error)
	Exe      string // wa itself, absolute
	Out      io.Writer
	Wait     time.Duration // how long to wait for the service's wa sync
	Poll     time.Duration
}

// Real is this machine.
func Real(out io.Writer) (*System, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return nil, err
	}
	return &System{
		Euid: os.Geteuid(), Getenv: os.Getenv, Current: user.Current, Lookup: user.Lookup,
		LookPath: exec.LookPath, Query: supervise.Query, Exe: exe, Out: out,
		Wait: 30 * time.Second, Poll: 200 * time.Millisecond,
		Run: func(name string, args ...string) (string, error) {
			out, err := exec.Command(name, args...).CombinedOutput()
			return strings.TrimSpace(string(out)), err
		},
	}, nil
}

// Target is one installation: which init, for whom, with which paths.
type Target struct {
	Kind    Kind
	User    string
	Home    string
	Socket  string // the user's wa sync control socket
	WA      string
	Wacli   string
	Path    string // PATH for the service: wa's and wacli's directories first
	UnitDir string // systemd: the user unit directory
	SvDir   string // runit: where service definitions live
	ScanDir string // runit, s6: the directory the supervisor scans
}

// File is a file to write.
type File struct {
	Path string
	Mode fs.FileMode
	Data []byte
}

func (s *System) p(path string) string { return filepath.Join(s.Root, path) }

func (s *System) exists(path string) bool {
	_, err := os.Lstat(s.p(path))
	return err == nil
}

func (s *System) say(format string, args ...any) { fmt.Fprintf(s.Out, format+"\n", args...) }

// Kind tells which init system runs this machine.
func (s *System) Kind() (Kind, error) {
	comm := s.read("/proc/1/comm")
	switch {
	case s.exists("/run/systemd/system"): // how systemd itself tells
		return Systemd, nil
	case comm == "runit" || comm == "runsvdir":
		return Runit, nil
	case comm == "s6-svscan":
		return S6, nil
	case comm == "dinit":
		return Dinit, nil
	case comm == "openrc-init" || s.exists("/run/openrc"):
		return OpenRC, nil
	}
	return "", fmt.Errorf("unknown init system (PID 1 is %q): set wa sync up by hand (contrib/README.md), or let wa start it by itself", comm)
}

func (s *System) read(path string) string {
	b, _ := os.ReadFile(s.p(path))
	return strings.TrimSpace(string(b))
}

var (
	safePath = regexp.MustCompile(`^/[A-Za-z0-9._/+@-]+$`)
	safeUser = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
)

// Target works out the installation for user (as root; SUDO_USER when
// empty), or for the current user under systemd.
func (s *System) Target(name string) (Target, error) {
	var t Target
	kind, err := s.Kind()
	if err != nil {
		return t, err
	}
	t.Kind = kind
	if kind == Systemd {
		if s.Euid == 0 {
			return t, errors.New(`with systemd, wa sync is a user service: run "wa sync --install" as your user, without sudo`)
		}
		u, err := s.Current()
		if err != nil {
			return t, err
		}
		t.User, t.Home = u.Username, u.HomeDir
		if h := s.Getenv("HOME"); h != "" {
			t.Home = h
		}
		cfg := s.Getenv("XDG_CONFIG_HOME")
		if cfg == "" {
			cfg = filepath.Join(t.Home, ".config")
		}
		t.UnitDir = filepath.Join(cfg, "systemd", "user")
		t.Socket = socketPath(s.Getenv, t.Home)
	} else {
		if s.Euid != 0 {
			return t, fmt.Errorf(`this system runs %s, whose services need root: sudo "%s" sync --install`, kind, s.Exe)
		}
		if name == "" {
			name = s.Getenv("SUDO_USER")
		}
		if name == "" || name == "root" {
			return t, errors.New("whose WhatsApp is it? run it with sudo from that user, or pass --user NAME")
		}
		u, err := s.Lookup(name)
		if err != nil {
			return t, err
		}
		t.User, t.Home = u.Username, u.HomeDir
		t.Socket = filepath.Join(t.Home, ".local", "state", "wa", "sync.sock") // services get only HOME
	}
	if !safeUser.MatchString(t.User) {
		return t, fmt.Errorf("unsupported user name %q", t.User)
	}
	t.WA = s.Exe
	if t.Wacli, err = s.findWacli(t.Home); err != nil {
		return t, err
	}
	for _, p := range []string{t.Home, t.WA, t.Wacli, t.UnitDir} {
		if p != "" && !safePath.MatchString(p) {
			return t, fmt.Errorf("unsupported path %q: only letters, digits and ._/+@- are allowed", p)
		}
	}
	t.Path = joinPath(filepath.Dir(t.WA), filepath.Dir(t.Wacli), "/usr/local/bin", "/usr/bin", "/bin")

	switch kind {
	case Runit:
		args, _, ok := s.findProc("runsvdir")
		if !ok {
			return t, errors.New("runsvdir is not running: cannot tell where runit looks for services")
		}
		for _, a := range args[1:] {
			if !strings.HasPrefix(a, "-") {
				t.ScanDir = a
				break
			}
		}
		if t.ScanDir == "" {
			return t, errors.New("cannot tell runsvdir's service directory")
		}
		t.SvDir = "/etc/sv"
		if !s.exists("/etc/sv") && s.exists("/etc/runit/sv") {
			t.SvDir = "/etc/runit/sv"
		}
	case S6:
		if s.exists("/run/s6-rc") {
			return t, errors.New("s6-rc manages the services here: add contrib/s6/wa-sync to your s6-rc source directory and compile it (see contrib/README.md)")
		}
		args, pid, ok := s.findProc("s6-svscan")
		if !ok {
			return t, errors.New("s6-svscan is not running")
		}
		if last := args[len(args)-1]; len(args) > 1 && !strings.HasPrefix(last, "-") {
			t.ScanDir = last
		} else if cwd, err := os.Readlink(s.p("/proc/" + strconv.Itoa(pid) + "/cwd")); err == nil {
			t.ScanDir = cwd
		} else {
			return t, errors.New("cannot tell s6-svscan's scan directory")
		}
	}
	return t, nil
}

// socketPath mirrors supervise.SocketPath for the given environment.
func socketPath(getenv func(string) string, home string) string {
	if p := strings.TrimSpace(getenv("WA_SYNC_SOCKET")); p != "" {
		return p
	}
	if x := strings.TrimSpace(getenv("XDG_STATE_HOME")); x != "" {
		return filepath.Join(x, "wa", "sync.sock")
	}
	return filepath.Join(home, ".local", "state", "wa", "sync.sock")
}

func joinPath(dirs ...string) string {
	var out []string
	seen := map[string]bool{}
	for _, d := range dirs {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return strings.Join(out, ":")
}

// findWacli finds the wacli the service will run. The service finds it
// through PATH, so it must be called wacli.
func (s *System) findWacli(home string) (string, error) {
	var candidates []string
	if b := s.Getenv("WA_WACLI_BIN"); filepath.IsAbs(b) {
		candidates = append(candidates, b)
	}
	if p, err := s.LookPath("wacli"); err == nil {
		candidates = append(candidates, p)
	}
	candidates = append(candidates, filepath.Join(home, ".local/bin/wacli"), filepath.Join(home, "go/bin/wacli"), "/usr/local/bin/wacli")
	for _, c := range candidates {
		if st, err := os.Stat(s.p(c)); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			if filepath.Base(c) != "wacli" {
				return "", fmt.Errorf("%s: the service finds wacli through PATH, so the binary must be called wacli", c)
			}
			return c, nil
		}
	}
	return "", errors.New("cannot find wacli; install it, or set WA_WACLI_BIN (with sudo: sudo --preserve-env=WA_WACLI_BIN …)")
}

// findProc finds a running process by name and returns its arguments.
func (s *System) findProc(name string) (args []string, pid int, ok bool) {
	entries, _ := os.ReadDir(s.p("/proc"))
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil || s.read("/proc/"+e.Name()+"/comm") != name {
			continue
		}
		raw, _ := os.ReadFile(s.p("/proc/" + e.Name() + "/cmdline"))
		args = strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		if len(args) > 0 && args[0] != "" {
			return args, n, true
		}
	}
	return nil, 0, false
}

// Files are the service files for t, rendered from contrib/.
func Files(t Target) ([]File, error) {
	tmpl := func(path string, mode fs.FileMode, dest string, swaps ...string) (File, error) {
		b, err := contrib.Files.ReadFile(path)
		if err != nil {
			return File{}, err
		}
		s := string(b)
		for i := 0; i+1 < len(swaps); i += 2 {
			if n := strings.Count(s, swaps[i]); n != 1 {
				return File{}, fmt.Errorf("contrib/%s: expected %q once, found it %d times", path, swaps[i], n)
			}
			s = strings.Replace(s, swaps[i], swaps[i+1], 1)
		}
		return File{Path: dest, Mode: mode, Data: []byte(s)}, nil
	}
	const examplePath = "PATH=/usr/local/bin:/usr/bin:/bin"
	var out []File
	add := func(f File, err error) error {
		if err == nil {
			out = append(out, f)
		}
		return err
	}
	var err error
	switch t.Kind {
	case Systemd:
		err = add(tmpl("systemd/wa-sync.service", 0o644, filepath.Join(t.UnitDir, "wa-sync.service"),
			"Environment=PATH=%h/.local/bin:%h/go/bin:/usr/local/bin:/usr/bin:/bin", "Environment=PATH="+t.Path,
			"ExecStart=%h/.local/bin/wa sync", "ExecStart="+t.WA+" sync"))
	case OpenRC:
		if err = add(tmpl("openrc/wa-sync", 0o755, "/etc/init.d/wa-sync",
			`command="/usr/local/bin/wa"`, `command="`+t.WA+`"`)); err == nil {
			out = append(out, File{Path: "/etc/conf.d/wa-sync", Mode: 0o644, Data: []byte(
				"# Written by wa sync --install.\nWA_SYNC_USER=" + t.User + "\nWA_SYNC_PATH=" + t.Path + "\n")})
		}
	case Runit:
		dir := filepath.Join(t.SvDir, "wa-sync")
		if err = add(tmpl("runit/wa-sync/run", 0o755, filepath.Join(dir, "run"),
			"WA_SYNC_USER=alice", "WA_SYNC_USER="+t.User,
			examplePath+" wa sync", "PATH="+t.Path+" "+t.WA+" sync")); err == nil {
			err = add(tmpl("runit/wa-sync/log/run", 0o755, filepath.Join(dir, "log", "run")))
		}
	case S6:
		err = add(tmpl("s6/wa-sync/run", 0o755, filepath.Join(t.ScanDir, "wa-sync", "run"),
			"WA_SYNC_USER=alice", "WA_SYNC_USER="+t.User,
			examplePath+" wa sync", "PATH="+t.Path+" "+t.WA+" sync"))
	case Dinit:
		if err = add(tmpl("dinit/wa-sync", 0o644, "/etc/dinit.d/wa-sync",
			"command = /usr/local/bin/wa sync", "command = "+t.WA+" sync",
			"run-as = alice", "run-as = "+t.User)); err == nil {
			err = add(tmpl("dinit/wa-sync.env", 0o644, "/etc/dinit.d/wa-sync.env",
				"HOME=/home/alice", "HOME="+t.Home,
				examplePath, "PATH="+t.Path))
		}
	default:
		err = fmt.Errorf("unknown init system %q", t.Kind)
	}
	return out, err
}

// write puts a file in place atomically.
func (s *System) write(f File) error {
	dest := s.p(f.Path)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(dest), ".wa-install-"+filepath.Base(dest))
	if err := os.WriteFile(tmp, f.Data, f.Mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, f.Mode); err != nil { // the umask may have cut it
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return err
	}
	s.say("  wrote %s", f.Path)
	return nil
}

// must runs a command that has to work.
func (s *System) must(name string, args ...string) error {
	s.say("  %s %s", name, strings.Join(args, " "))
	out, err := s.Run(name, args...)
	if err != nil {
		if out != "" {
			return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, out)
		}
		return fmt.Errorf("%s %s: %v", name, strings.Join(args, " "), err)
	}
	return nil
}

// try runs a command whose failure is fine (stopping what is not running).
func (s *System) try(name string, args ...string) (string, error) {
	s.say("  %s %s", name, strings.Join(args, " "))
	return s.Run(name, args...)
}

// Install installs and starts the service, then waits until its wa sync
// answers. Running it again updates the files and restarts the service.
func (s *System) Install(t Target) error {
	before, _ := s.Query(t.Socket)
	files, err := Files(t)
	if err != nil {
		return err
	}
	if t.Kind == Systemd {
		s.say("Installing wa sync as a systemd user service for %s:", t.User)
	} else {
		s.say("Installing wa sync as a %s service that runs as %s:", t.Kind, t.User)
	}
	if t.Kind == S6 {
		err = s.writeS6(t, files)
	} else {
		for _, f := range files {
			if err = s.write(f); err != nil {
				break
			}
		}
	}
	if err != nil {
		return err
	}

	switch t.Kind {
	case Systemd:
		for _, args := range [][]string{{"daemon-reload"}, {"enable", "wa-sync"}, {"restart", "wa-sync"}} {
			if err := s.must("systemctl", append([]string{"--user"}, args...)...); err != nil {
				return err
			}
		}
		s.linger(t)
	case OpenRC:
		if out, err := s.try("rc-update", "add", "wa-sync", "default"); err != nil && !strings.Contains(out, "already") {
			return fmt.Errorf("rc-update: %v: %s", err, out)
		}
		if err := s.must("rc-service", "wa-sync", "restart"); err != nil {
			return err
		}
	case Runit:
		link := filepath.Join(t.ScanDir, "wa-sync")
		if !s.exists(link) {
			if err := os.Symlink(filepath.Join(t.SvDir, "wa-sync"), s.p(link)); err != nil {
				return err
			}
			s.say("  linked %s -> %s", link, filepath.Join(t.SvDir, "wa-sync"))
		}
		// runsvdir looks every five seconds; runsv opens supervise/ok.
		if err := s.waitFor(filepath.Join(t.SvDir, "wa-sync", "supervise", "ok"), true); err != nil {
			return errors.New("runsv did not pick wa-sync up; is runsvdir watching " + t.ScanDir + "?")
		}
		if err := s.must("sv", "restart", link); err != nil {
			return err
		}
	case S6:
		dir := filepath.Join(t.ScanDir, "wa-sync")
		if err := s.must("s6-svscanctl", "-a", t.ScanDir); err != nil {
			return err
		}
		if err := s.waitFor(filepath.Join(dir, "supervise", "control"), true); err != nil {
			return errors.New("s6-supervise did not pick wa-sync up")
		}
		if err := s.must("s6-svc", "-u", "-r", dir); err != nil {
			return err
		}
	case Dinit:
		_, _ = s.try("dinitctl", "stop", "wa-sync")
		_, _ = s.try("dinitctl", "reload", "wa-sync") // a new description, if it was loaded
		if out, err := s.try("dinitctl", "enable", "wa-sync"); err != nil {
			if !strings.Contains(out, "already") {
				return fmt.Errorf("dinitctl enable: %v: %s", err, out)
			}
			if err := s.must("dinitctl", "start", "wa-sync"); err != nil {
				return err
			}
		}
	}
	return s.waitStarted(t, before)
}

// linger lets the systemd user manager, and so wa sync, run without a
// login session.
func (s *System) linger(t Target) {
	if out, _ := s.Run("loginctl", "show-user", t.User, "--property=Linger", "--value"); out == "yes" {
		s.say("  lingering is on: it runs without a login session too")
		return
	}
	if _, err := s.try("loginctl", "enable-linger"); err != nil {
		s.say("  could not turn lingering on; to keep it running after you log out:\n    sudo loginctl enable-linger %s", t.User)
		return
	}
	s.say("  lingering is on: it runs without a login session too")
}

// writeS6 puts the service directory in the scan directory in one step:
// s6-svscan must never see it half written.
func (s *System) writeS6(t Target, files []File) error {
	dir := filepath.Join(t.ScanDir, "wa-sync")
	if s.exists(dir) {
		for _, f := range files {
			if err := s.write(f); err != nil {
				return err
			}
		}
		return nil
	}
	stage := filepath.Join(t.ScanDir, ".wa-sync-new") // s6-svscan skips dot names
	_ = os.RemoveAll(s.p(stage))
	staged := make([]File, len(files))
	for i, f := range files {
		staged[i] = f
		staged[i].Path = filepath.Join(stage, strings.TrimPrefix(f.Path, dir+"/"))
		if err := s.write(staged[i]); err != nil {
			return err
		}
	}
	if err := os.Rename(s.p(stage), s.p(dir)); err != nil {
		return err
	}
	s.say("  moved it into %s", dir)
	return nil
}

// waitFor waits for a supervisor's FIFO to have a reader (up) or none.
func (s *System) waitFor(fifo string, up bool) error {
	deadline := time.Now().Add(s.Wait)
	for {
		f, err := os.OpenFile(s.p(fifo), os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			f.Close()
		}
		if (err == nil) == up {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("timed out")
		}
		time.Sleep(s.Poll)
	}
}

// waitStarted waits until the service's own wa sync answers: a new process,
// not an autostarted one.
func (s *System) waitStarted(t Target, before supervise.Status) error {
	deadline := time.Now().Add(s.Wait)
	var last supervise.Status
	for {
		st, err := s.Query(t.Socket)
		if err == nil && !st.Autostarted && st.Supervisor != before.Supervisor {
			s.say("wa sync is running (pid %d) and starts with the system.", st.Supervisor)
			return nil
		}
		if err == nil {
			last = st
		}
		if time.Now().After(deadline) {
			if last.Supervisor != 0 && !last.Autostarted && last.Supervisor == before.Supervisor {
				return fmt.Errorf("another wa sync (pid %d), not run by this service, keeps the control socket; stop it and run this again", last.Supervisor)
			}
			return fmt.Errorf("the service does not answer yet; see %s", logHint(t))
		}
		time.Sleep(s.Poll)
	}
}

func logHint(t Target) string {
	switch t.Kind {
	case Systemd:
		return "journalctl --user -u wa-sync"
	case Runit:
		return "/var/log/wa-sync/current"
	case S6:
		return "the output of s6-svscan"
	}
	return "/var/log/wa-sync.log"
}

// Uninstall stops and removes the service.
func (s *System) Uninstall(t Target) error {
	before, _ := s.Query(t.Socket)
	s.say("Removing the %s service of wa sync:", t.Kind)
	files, err := Files(t)
	if err != nil {
		return err
	}
	remove := func() error {
		for _, f := range files {
			if err := os.Remove(s.p(f.Path)); err == nil {
				s.say("  removed %s", f.Path)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	switch t.Kind {
	case Systemd:
		_, _ = s.try("systemctl", "--user", "disable", "--now", "wa-sync")
		if err := remove(); err != nil {
			return err
		}
		if err := s.must("systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
	case OpenRC:
		_, _ = s.try("rc-service", "wa-sync", "stop")
		_, _ = s.try("rc-update", "del", "wa-sync", "default")
		if err := remove(); err != nil {
			return err
		}
	case Runit:
		link := filepath.Join(t.ScanDir, "wa-sync")
		_, _ = s.try("sv", "down", link)
		if err := os.Remove(s.p(link)); err == nil {
			s.say("  removed %s", link)
		}
		if err := s.waitFor(filepath.Join(t.SvDir, "wa-sync", "supervise", "ok"), false); err != nil {
			return errors.New("runsv for wa-sync did not stop")
		}
		if err := os.RemoveAll(s.p(filepath.Join(t.SvDir, "wa-sync"))); err != nil {
			return err
		}
		s.say("  removed %s", filepath.Join(t.SvDir, "wa-sync"))
	case S6:
		dir := filepath.Join(t.ScanDir, "wa-sync")
		_, _ = s.try("s6-svc", "-d", dir)
		gone := filepath.Join(t.ScanDir, ".wa-sync-removed")
		_ = os.RemoveAll(s.p(gone))
		if err := os.Rename(s.p(dir), s.p(gone)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		_, _ = s.try("s6-svscanctl", "-an", t.ScanDir)
		_ = s.waitFor(filepath.Join(gone, "supervise", "control"), false)
		_ = os.RemoveAll(s.p(gone))
		s.say("  removed %s", dir)
	case Dinit:
		_, _ = s.try("dinitctl", "disable", "wa-sync")
		_, _ = s.try("dinitctl", "stop", "wa-sync")
		_, _ = s.try("dinitctl", "unload", "wa-sync")
		if err := remove(); err != nil {
			return err
		}
	}
	// Its wa sync goes away; one that wa autostarts later is fine.
	deadline := time.Now().Add(s.Wait)
	for {
		st, err := s.Query(t.Socket)
		if err != nil || before.Supervisor == 0 || st.Supervisor != before.Supervisor {
			s.say("wa sync no longer starts with the system; wa starts it when you open it.")
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("wa sync (pid %d) still runs", st.Supervisor)
		}
		time.Sleep(s.Poll)
	}
}
