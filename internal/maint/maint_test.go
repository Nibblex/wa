package maint

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nibblex/wa/internal/wacli"
)

// world fakes wacli and systemctl over a shared state: the store lock is held
// exactly while the unit is "active", and store writes fail while it is.
type world struct {
	dir string
	r   *Runner
}

func newWorld(t *testing.T, state string, managed bool, startFails bool) *world {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("state", state)
	if managed {
		write("managed", "")
	}
	startCmd := `echo active > "$D/state"`
	if startFails {
		startCmd = `echo "Job failed" >&2; exit 1`
	}
	write("systemctl", `#!/bin/sh
D="`+dir+`"
shift # --user
echo "systemctl $*" >> "$D/log"
case "$1" in
  is-active) [ -f "$D/managed" ] && [ "$(cat "$D/state")" = active ] ;;
  stop) echo inactive > "$D/state" ;;
  start) `+startCmd+` ;;
esac
`)
	write("wacli", `#!/bin/sh
D="`+dir+`"
locked=false; [ "$(cat "$D/state")" = active ] && locked=true
case "$*" in
  *doctor*) echo "{\"success\":true,\"data\":{\"lock_held\":$locked,\"lock_owner_pid\":4242}}" ;;
  *"contacts resolve"*) echo '{"success":true,"data":[{"jid":"111@s.whatsapp.net","lid":"999@lid"}]}' ;;
  *"messages delete"*)
    echo "wacli $*" | sed 's/--json --timeout=[^ ]* //' >> "$D/log"
    if $locked; then echo '{"success":false,"error":"store is locked"}'
    elif echo "$*" | grep -q -- '--id=BAD'; then echo '{"success":false,"error":"message not found"}'
    else echo '{"success":true,"data":{"deleted_for_me":true}}'; fi ;;
  *"groups leave"*)
    echo "wacli $*" | sed 's/--json --timeout=[^ ]* //' >> "$D/log"
    if $locked; then echo '{"success":false,"error":"store is locked"}'
    elif echo "$*" | grep -q -- '--jid=999@g.us'; then echo '{"success":false,"error":"not a participant"}'
    else echo '{"success":true,"data":{"left":true}}'; fi ;;
  *"chats cleanup"*)
    echo "wacli $*" | sed 's/--json --timeout=[^ ]* //' >> "$D/log"
    if $locked; then echo '{"success":false,"error":"store is locked"}'
    elif echo "$*" | grep -q -- '--jid=111@s.whatsapp.net'; then echo '{"success":true,"data":{"deleted":1,"jid":"111@s.whatsapp.net","messages_deleted":5}}'
    elif echo "$*" | grep -q -- '--jid=333@g.us'; then echo '{"success":true,"data":{"deleted":1,"jid":"333@g.us","messages_deleted":7}}'
    else echo '{"success":false,"error":"chat not found: x"}'; fi ;;
  *) echo '{"success":false,"error":"unexpected"}' ;;
esac
`)
	wa := wacli.New()
	wa.Bin = filepath.Join(dir, "wacli")
	return &world{dir: dir, r: &Runner{WA: wa, Systemctl: filepath.Join(dir, "systemctl"), Settle: 2 * time.Second}}
}

func (w *world) log(t *testing.T) []string {
	b, _ := os.ReadFile(filepath.Join(w.dir, "log"))
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (w *world) state() string {
	b, _ := os.ReadFile(filepath.Join(w.dir, "state"))
	return strings.TrimSpace(string(b))
}

func TestPausesRunsAndResumes(t *testing.T) {
	w := newWorld(t, "active", true, false)
	res := w.r.Do(context.Background(), Request{Op: OpDeleteForMe, Messages: []MsgRef{{"111@s.whatsapp.net", "A"}, {"111@s.whatsapp.net", "BAD"}}})
	if !res.Paused || !res.Resumed || res.Done != 1 || len(res.Failed) != 1 || res.Error != "" {
		t.Fatalf("result %+v", res)
	}
	log := w.log(t)
	want := []string{"systemctl is-active", "systemctl stop", "--id=A", "--id=BAD", "systemctl start"}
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
	if w.state() != "active" {
		t.Fatal("sync left stopped")
	}
}

func TestRefusesForeignLockHolder(t *testing.T) {
	w := newWorld(t, "active", false, false)
	res := w.r.Do(context.Background(), Request{Op: OpDeleteForMe, Messages: []MsgRef{{"111@s.whatsapp.net", "A"}}})
	if res.Error == "" || !strings.Contains(res.Error, "4242") || res.Paused {
		t.Fatalf("result %+v", res)
	}
	for _, l := range w.log(t) {
		if strings.Contains(l, "stop") || strings.Contains(l, "messages delete") {
			t.Fatalf("touched something: %q", l)
		}
	}
}

func TestNoDaemonNoPause(t *testing.T) {
	w := newWorld(t, "inactive", true, false)
	res := w.r.Do(context.Background(), Request{Op: OpDeleteForMe, Messages: []MsgRef{{"111@s.whatsapp.net", "A"}}})
	if res.Paused || res.Done != 1 {
		t.Fatalf("result %+v", res)
	}
	for _, l := range w.log(t) {
		if strings.HasPrefix(l, "systemctl") {
			t.Fatalf("systemctl used without a daemon: %q", l)
		}
	}
	if w.state() != "inactive" {
		t.Fatal("started a daemon that was not running")
	}
}

func TestClearLocalCoversPhoneAndLID(t *testing.T) {
	w := newWorld(t, "active", true, false)
	res := w.r.Do(context.Background(), Request{Op: OpClearLocal, Chats: []string{"111@s.whatsapp.net"}})
	if res.Done != 1 || res.Messages != 5 || len(res.Failed) != 0 || !res.Resumed {
		t.Fatalf("result %+v", res)
	}
	var cleaned []string
	for _, l := range w.log(t) {
		if strings.Contains(l, "chats cleanup") {
			cleaned = append(cleaned, l)
		}
	}
	if len(cleaned) != 2 || !strings.Contains(cleaned[0], "--jid=111@s.whatsapp.net") || !strings.Contains(cleaned[1], "--jid=999@lid") {
		t.Fatalf("cleanup calls %q", cleaned)
	}
}

func TestReportsFailedResume(t *testing.T) {
	w := newWorld(t, "active", true, true)
	res := w.r.Do(context.Background(), Request{Op: OpDeleteForMe, Messages: []MsgRef{{"111@s.whatsapp.net", "A"}}})
	if !res.Paused || res.Resumed || !strings.Contains(res.ResumeError, "Job failed") {
		t.Fatalf("result %+v", res)
	}
}

func TestRejectsBadRequests(t *testing.T) {
	w := newWorld(t, "active", true, false)
	for _, req := range []Request{{Op: "drop-table"}, {Op: OpDeleteForMe}, {Op: OpClearLocal}, {Op: OpClearLocal, Chats: []string{" "}}} {
		if res := w.r.Do(context.Background(), req); res.Error == "" || res.Paused {
			t.Fatalf("%+v accepted: %+v", req, res)
		}
	}
	if w.state() != "active" {
		t.Fatal("bad request paused sync")
	}
}

func TestClearLocalSeveralChatsInOnePause(t *testing.T) {
	w := newWorld(t, "active", true, false)
	res := w.r.Do(context.Background(), Request{Op: OpClearLocal, Chats: []string{"111@s.whatsapp.net", "222@g.us"}})
	// 111 is removed (5 messages); 222@g.us is not in the fake mirror.
	if res.Done != 1 || res.Messages != 5 || res.Error != "" || !res.Resumed {
		t.Fatalf("result %+v", res)
	}
	stops, starts := 0, 0
	for _, l := range w.log(t) {
		switch {
		case strings.Contains(l, "systemctl stop"):
			stops++
		case strings.Contains(l, "systemctl start"):
			starts++
		}
	}
	if stops != 1 || starts != 1 {
		t.Fatalf("expected one pause, got %d stops / %d starts", stops, starts)
	}
}

func TestLeaveGroups(t *testing.T) {
	for _, clear := range []bool{false, true} {
		w := newWorld(t, "active", true, false)
		res := w.r.Do(context.Background(), Request{Op: OpLeaveGroups, Chats: []string{"333@g.us", "999@g.us"}, ClearLocal: clear})
		if res.Done != 1 || len(res.Failed) != 1 || res.Failed[0].ID != "999@g.us" || !res.Resumed {
			t.Fatalf("clear=%v: %+v", clear, res)
		}
		var cleaned []string
		stops := 0
		for _, l := range w.log(t) {
			if strings.Contains(l, "chats cleanup") {
				cleaned = append(cleaned, l)
			}
			if strings.Contains(l, "systemctl stop") {
				stops++
			}
		}
		if stops != 1 {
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
	w := newWorld(t, "active", true, false)
	res := w.r.Do(context.Background(), Request{Op: OpLeaveGroups, Chats: []string{"333@g.us", "111@s.whatsapp.net"}})
	if res.Error == "" || res.Paused || res.Done != 0 {
		t.Fatalf("%+v", res)
	}
}
