package maint

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Nibblex/wa/internal/supervise"
	"github.com/Nibblex/wa/internal/wacli"
)

// world is a fake wacli whose store lock is a pid file: "sync --follow" holds
// it until SIGTERM, and store writes fail while anyone holds it. The log
// records sync starts and stops and every store write, in order.
type world struct {
	dir string
	bin string
	r   *Runner
}

type mode int

const (
	noDaemon   mode = iota // nothing holds the store
	supervised             // wa sync runs wacli
	foreign                // a wacli started by someone else holds the store
)

func newWorld(t *testing.T, m mode) *world {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "wacli")
	script := `#!/bin/sh
D="` + dir + `"
held() { [ -f "$D/lock" ] && kill -0 "$(cat "$D/lock")" 2>/dev/null; }
locked=false; held && locked=true
write() { echo "wacli $*" | sed 's/--json --timeout=[^ ]* //' >> "$D/log"; }
case "$*" in
  *"auth status"*) echo '{"success":true,"data":{"authenticated":true}}' ;;
  "sync --follow"*)
    if held; then echo "store is locked" >&2; exit 1; fi
    if [ -f "$D/broken" ]; then echo "cannot start" >&2; exit 1; fi
    echo $$ > "$D/lock"; echo "sync start" >> "$D/log"
    trap 'rm -f "$D/lock"; echo "sync stop" >> "$D/log"; exit 0' TERM INT
    while :; do sleep 1 & wait $!; done ;;
  *doctor*)
    pid=0; held && pid=$(cat "$D/lock")
    echo "{\"success\":true,\"data\":{\"lock_held\":$locked,\"lock_owner_pid\":$pid}}" ;;
  *"contacts resolve"*) echo '{"success":true,"data":[{"jid":"111@s.whatsapp.net","lid":"999@lid"}]}' ;;
  *"messages delete"*)
    write "$@"
    if $locked; then echo '{"success":false,"error":"store is locked"}'
    elif echo "$*" | grep -q -- '--id=BAD'; then echo '{"success":false,"error":"message not found"}'
    else echo '{"success":true,"data":{"deleted_for_me":true}}'; fi ;;
  *"groups leave"*)
    write "$@"
    if $locked; then echo '{"success":false,"error":"store is locked"}'
    elif echo "$*" | grep -q -- '--jid=999@g.us'; then echo '{"success":false,"error":"not a participant"}'
    else echo '{"success":true,"data":{"left":true}}'; fi ;;
  *"chats cleanup"*)
    write "$@"
    if $locked; then echo '{"success":false,"error":"store is locked"}'
    elif echo "$*" | grep -q -- '--jid=111@s.whatsapp.net'; then echo '{"success":true,"data":{"deleted":1,"jid":"111@s.whatsapp.net","messages_deleted":5}}'
    elif echo "$*" | grep -q -- '--jid=333@g.us'; then echo '{"success":true,"data":{"deleted":1,"jid":"333@g.us","messages_deleted":7}}'
    else echo '{"success":false,"error":"chat not found: x"}'; fi ;;
  *) echo '{"success":false,"error":"unexpected"}' ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	wa := wacli.New()
	wa.Bin = bin
	w := &world{dir: dir, bin: bin, r: &Runner{WA: wa, Socket: filepath.Join(dir, "sync.sock"), Settle: 2 * time.Second}}

	switch m {
	case supervised:
		w.supervise(t)
	case foreign:
		w.foreign(t)
	}
	if m != noDaemon {
		w.eventually(t, "the store lock", w.held)
	}
	return w
}

// supervise runs wa sync's supervisor over the fake wacli.
func (w *world) supervise(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = supervise.Run(ctx, supervise.Options{
			Wacli: w.bin, Socket: w.r.Socket, Log: io.Discard,
			BackoffMin: 50 * time.Millisecond, BackoffMax: 200 * time.Millisecond,
			AuthPoll: 100 * time.Millisecond, StopWait: 2 * time.Second,
		})
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
}

// foreign starts a wacli sync that wa sync does not manage.
func (w *world) foreign(t *testing.T) {
	cmd := exec.Command(w.bin, "sync", "--follow")
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Signal(syscall.SIGTERM); _ = cmd.Wait() })
}

func (w *world) held() bool {
	b, err := os.ReadFile(filepath.Join(w.dir, "lock"))
	if err != nil {
		return false
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid > 0 && syscall.Kill(pid, 0) == nil
}

func (w *world) eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (w *world) log() []string {
	b, _ := os.ReadFile(filepath.Join(w.dir, "log"))
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (w *world) count(frag string) int {
	n := 0
	for _, l := range w.log() {
		if strings.Contains(l, frag) {
			n++
		}
	}
	return n
}

func TestPausesRunsAndResumes(t *testing.T) {
	w := newWorld(t, supervised)
	res := w.r.Do(context.Background(), Request{Op: OpDeleteForMe, Messages: []MsgRef{{"111@s.whatsapp.net", "A"}, {"111@s.whatsapp.net", "BAD"}}})
	if !res.Paused || !res.Resumed || res.Done != 1 || len(res.Failed) != 1 || res.Error != "" {
		t.Fatalf("result %+v", res)
	}
	log := w.log()
	want := []string{"sync start", "sync stop", "--id=A", "--id=BAD", "sync start"}
	if len(log) != len(want) {
		t.Fatalf("log %q", log)
	}
	for i, frag := range want {
		if !strings.Contains(log[i], frag) {
			t.Fatalf("step %d: %q does not contain %q (log %q)", i, log[i], frag, log)
		}
	}
	if !strings.Contains(log[2], "--lock-wait=15s") || !strings.Contains(log[2], "--for-me") || strings.Contains(log[2], "--read-only") {
		t.Fatalf("delete args %q", log[2])
	}
	if !w.held() {
		t.Fatal("sync left stopped")
	}
}

func TestRefusesForeignLockHolder(t *testing.T) {
	w := newWorld(t, foreign)
	res := w.r.Do(context.Background(), Request{Op: OpDeleteForMe, Messages: []MsgRef{{"111@s.whatsapp.net", "A"}}})
	if res.Error == "" || !strings.Contains(res.Error, "wa sync") || res.Paused {
		t.Fatalf("result %+v", res)
	}
	if w.count("messages delete") != 0 || w.count("sync stop") != 0 || !w.held() {
		t.Fatalf("touched something: %q", w.log())
	}
}

// A foreign wacli next to a running wa sync: pausing the supervisor does not
// free the lock, so nothing runs and the pause ends.
func TestForeignHolderBesideSupervisor(t *testing.T) {
	w := newWorld(t, foreign)
	w.supervise(t) // its wacli cannot start while the foreign one holds the lock
	w.eventually(t, "the supervisor", func() bool { _, err := supervise.Query(w.r.Socket); return err == nil })
	res := w.r.Do(context.Background(), Request{Op: OpDeleteForMe, Messages: []MsgRef{{"111@s.whatsapp.net", "A"}}})
	if res.Error == "" || !strings.Contains(res.Error, "outside wa sync") || res.Paused {
		t.Fatalf("result %+v", res)
	}
	if st, err := supervise.Query(w.r.Socket); err != nil || st.Paused {
		t.Fatalf("pause not released: %+v %v", st, err)
	}
	if w.count("messages delete") != 0 {
		t.Fatalf("ran with the lock held: %q", w.log())
	}
}

func TestNoDaemonNoPause(t *testing.T) {
	w := newWorld(t, noDaemon)
	res := w.r.Do(context.Background(), Request{Op: OpDeleteForMe, Messages: []MsgRef{{"111@s.whatsapp.net", "A"}}})
	if res.Paused || res.Done != 1 {
		t.Fatalf("result %+v", res)
	}
	if w.count("sync") != 0 || w.held() {
		t.Fatalf("started a daemon that was not running: %q", w.log())
	}
}

func TestClearLocalCoversPhoneAndLID(t *testing.T) {
	w := newWorld(t, supervised)
	res := w.r.Do(context.Background(), Request{Op: OpClearLocal, Chats: []string{"111@s.whatsapp.net"}})
	if res.Done != 1 || res.Messages != 5 || len(res.Failed) != 0 || !res.Resumed {
		t.Fatalf("result %+v", res)
	}
	var cleaned []string
	for _, l := range w.log() {
		if strings.Contains(l, "chats cleanup") {
			cleaned = append(cleaned, l)
		}
	}
	if len(cleaned) != 2 || !strings.Contains(cleaned[0], "--jid=111@s.whatsapp.net") || !strings.Contains(cleaned[1], "--jid=999@lid") {
		t.Fatalf("cleanup calls %q", cleaned)
	}
}

// If wacli cannot start again, the result says so, and the supervisor keeps
// trying: once the cause is gone, sync comes back by itself.
func TestReportsFailedResumeAndRecovers(t *testing.T) {
	w := newWorld(t, supervised)
	if err := os.WriteFile(filepath.Join(w.dir, "broken"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res := w.r.Do(context.Background(), Request{Op: OpDeleteForMe, Messages: []MsgRef{{"111@s.whatsapp.net", "A"}}})
	if !res.Paused || res.Resumed || !strings.Contains(res.ResumeError, "has not taken the store back") || res.Done != 1 {
		t.Fatalf("result %+v", res)
	}
	os.Remove(filepath.Join(w.dir, "broken"))
	w.eventually(t, "sync to recover", w.held)
}

func TestRejectsBadRequests(t *testing.T) {
	w := newWorld(t, supervised)
	for _, req := range []Request{{Op: "drop-table"}, {Op: OpDeleteForMe}, {Op: OpClearLocal}, {Op: OpClearLocal, Chats: []string{" "}}} {
		if res := w.r.Do(context.Background(), req); res.Error == "" || res.Paused {
			t.Fatalf("%+v accepted: %+v", req, res)
		}
	}
	if w.count("sync stop") != 0 || !w.held() {
		t.Fatal("bad request paused sync")
	}
}

func TestClearLocalSeveralChatsInOnePause(t *testing.T) {
	w := newWorld(t, supervised)
	res := w.r.Do(context.Background(), Request{Op: OpClearLocal, Chats: []string{"111@s.whatsapp.net", "222@g.us"}})
	// 111 is removed (5 messages); 222@g.us is not in the fake mirror.
	if res.Done != 1 || res.Messages != 5 || res.Error != "" || !res.Resumed {
		t.Fatalf("result %+v", res)
	}
	if stops := w.count("sync stop"); stops != 1 {
		t.Fatalf("expected one pause, got %d: %q", stops, w.log())
	}
}

func TestLeaveGroups(t *testing.T) {
	for _, clear := range []bool{false, true} {
		w := newWorld(t, supervised)
		res := w.r.Do(context.Background(), Request{Op: OpLeaveGroups, Chats: []string{"333@g.us", "999@g.us"}, ClearLocal: clear})
		if res.Done != 1 || len(res.Failed) != 1 || res.Failed[0].ID != "999@g.us" || !res.Resumed {
			t.Fatalf("clear=%v: %+v", clear, res)
		}
		var cleaned []string
		for _, l := range w.log() {
			if strings.Contains(l, "chats cleanup") {
				cleaned = append(cleaned, l)
			}
		}
		if stops := w.count("sync stop"); stops != 1 {
			t.Fatalf("clear=%v: %d pauses", clear, stops)
		}
		if !clear && (len(cleaned) != 0 || res.Cleared != 0) {
			t.Fatalf("cleared without being asked: %q", cleaned)
		}
		// Only the group actually left loses its local copy.
		if clear && (len(cleaned) != 1 || !strings.Contains(cleaned[0], "--jid=333@g.us") || res.Cleared != 1 || res.Messages != 7) {
			t.Fatalf("clear: %q %+v", cleaned, res)
		}
	}
}

func TestLeaveRejectsNonGroups(t *testing.T) {
	w := newWorld(t, supervised)
	res := w.r.Do(context.Background(), Request{Op: OpLeaveGroups, Chats: []string{"333@g.us", "111@s.whatsapp.net"}})
	if res.Error == "" || res.Paused || res.Done != 0 {
		t.Fatalf("%+v", res)
	}
}
