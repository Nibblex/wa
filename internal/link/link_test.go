package link

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Nibblex/wa/internal/supervise"
	"github.com/Nibblex/wa/internal/wacli"
)

// world is a fake wacli with a pid-file store lock: "auth" takes it, shows a
// QR code, waits until the test "scans" it, then links and stores some
// messages; "sync --follow" takes it while linked. The log records who held
// the lock, in order.
type world struct {
	dir string
	bin string
	r   *Runner
}

func newWorld(t *testing.T) *world {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "wacli")
	script := `#!/bin/sh
D="` + dir + `"
held() { [ -f "$D/lock" ] && kill -0 "$(cat "$D/lock")" 2>/dev/null; }
linked() { [ -f "$D/linked" ]; }
case "$*" in
  *"auth status"*)
    if linked; then echo '{"success":true,"data":{"authenticated":true}}'
    else echo '{"success":true,"data":{"authenticated":false}}'; fi ;;
  *doctor*)
    a=false; linked && a=true; r=false; [ -f "$D/revoked" ] && r=true
    l=false; pid=0; if held; then l=true; pid=$(cat "$D/lock"); fi
    jid=""; linked && jid='"linked_jid":"5491112345678:3@s.whatsapp.net",'
    echo "{\"success\":true,\"data\":{$jid\"authenticated\":$a,\"session_revoked\":$r,\"lock_held\":$l,\"lock_owner_pid\":$pid}}" ;;
  "sync --follow"*)
    if held || ! linked; then echo "cannot sync" >&2; exit 1; fi
    echo $$ > "$D/lock"; echo "sync start" >> "$D/log"
    trap 'rm -f "$D/lock"; echo "sync stop" >> "$D/log"; exit 0' TERM INT
    while :; do sleep 1 & wait $!; done ;;
  *"--events auth"*)
    if held; then echo '{"event":"error","data":{"message":"store is locked"}}' >&2; exit 1; fi
    echo $$ > "$D/lock"; echo "auth start" >> "$D/log"
    trap 'rm -f "$D/lock"; echo "auth stop" >> "$D/log"; exit 1' INT TERM
    echo '{"event":"qr_code","data":{"code":"2@ref,AAA,BBB,CCC,1"}}' >&2
    while [ ! -f "$D/scan" ]; do sleep 0.05; done
    touch "$D/linked"
    echo '{"event":"connected"}' >&2
    echo '{"event":"progress","data":{"messages_synced":12}}' >&2
    rm -f "$D/lock"; echo "auth end" >> "$D/log"
    echo '{"success":true,"data":{"authenticated":true,"messages_stored":12}}' ;;
  *) echo '{"success":false,"error":"unexpected"}' ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	wa := wacli.New()
	wa.Bin = bin
	return &world{dir: dir, bin: bin, r: &Runner{WA: wa, Socket: filepath.Join(dir, "sync.sock")}}
}

func (w *world) touch(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (w *world) log() string {
	b, _ := os.ReadFile(filepath.Join(w.dir, "log"))
	return strings.TrimSpace(string(b))
}

// supervise runs wa sync's supervisor. It checks for a link only once an
// hour, so if it takes over right after linking, linking woke it up.
func (w *world) supervise(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = supervise.Run(ctx, supervise.Options{
			Wacli: w.bin, Socket: w.r.Socket, Log: io.Discard,
			BackoffMin: 50 * time.Millisecond, AuthPoll: time.Hour, StopWait: 2 * time.Second,
		})
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	w.eventually(t, "the supervisor", func() bool {
		st, err := supervise.Query(w.r.Socket)
		return err == nil && !st.Linked && !st.Running
	})
}

func (w *world) eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s (log %q)", what, w.log())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLinkPausesWaSyncAndHandsOver(t *testing.T) {
	w := newWorld(t)
	w.supervise(t)
	var kinds []wacli.AuthEventKind
	res, err := w.r.Link(context.Background(), wacli.AuthOptions{}, func(ev wacli.AuthEvent) {
		kinds = append(kinds, ev.Kind)
		if ev.Kind == wacli.AuthQR {
			if st, err := supervise.Query(w.r.Socket); err != nil || !st.Paused || st.Running {
				t.Errorf("wa sync not paused while pairing: %+v %v", st, err)
			}
			w.touch(t, "scan")
		}
	})
	if err != nil || !res.Supervised || res.Messages != 12 {
		t.Fatalf("res %+v err %v", res, err)
	}
	if len(kinds) != 3 || kinds[0] != wacli.AuthQR || kinds[1] != wacli.AuthLinked || kinds[2] != wacli.AuthProgress {
		t.Fatalf("events %v", kinds)
	}
	w.eventually(t, "wa sync to take over", func() bool { return strings.HasSuffix(w.log(), "auth end\nsync start") })
	if st, err := supervise.Query(w.r.Socket); err != nil || st.Paused || !st.Linked {
		t.Fatalf("after linking: %+v %v", st, err)
	}
}

func TestLinkWithoutWaSync(t *testing.T) {
	w := newWorld(t)
	w.touch(t, "scan")
	res, err := w.r.Link(context.Background(), wacli.AuthOptions{}, func(wacli.AuthEvent) {})
	if err != nil || res.Supervised || res.Messages != 12 {
		t.Fatalf("res %+v err %v", res, err)
	}
	if w.log() != "auth start\nauth end" {
		t.Fatalf("log %q", w.log())
	}
}

func TestLinkRefusesWhenNothingToDo(t *testing.T) {
	w := newWorld(t)
	w.touch(t, "linked")
	_, err := w.r.Link(context.Background(), wacli.AuthOptions{}, func(wacli.AuthEvent) {})
	var already *AlreadyLinkedError
	if !errors.As(err, &already) || already.Phone != "5491112345678" {
		t.Fatalf("err %v", err)
	}

	w = newWorld(t)
	w.touch(t, "revoked")
	if _, err := w.r.Link(context.Background(), wacli.AuthOptions{}, func(wacli.AuthEvent) {}); !errors.Is(err, ErrRevoked) {
		t.Fatalf("err %v", err)
	}
	if w.log() != "" {
		t.Fatalf("ran wacli auth: %q", w.log())
	}
}

// Someone else's wacli holds the store: linking does not touch it, and the
// pause it took from wa sync ends.
func TestLinkRefusesForeignLockHolder(t *testing.T) {
	w := newWorld(t)
	w.supervise(t)
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	if err := os.WriteFile(filepath.Join(w.dir, "lock"), []byte(strconv.Itoa(other.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := w.r.Link(context.Background(), wacli.AuthOptions{}, func(wacli.AuthEvent) {})
	if err == nil || !strings.Contains(err.Error(), "pid "+strconv.Itoa(other.Process.Pid)) {
		t.Fatalf("err %v", err)
	}
	if w.log() != "" {
		t.Fatalf("ran wacli auth: %q", w.log())
	}
	if st, err := supervise.Query(w.r.Socket); err != nil || st.Paused {
		t.Fatalf("pause not released: %+v %v", st, err)
	}
}

func TestLinkCancel(t *testing.T) {
	w := newWorld(t)
	w.supervise(t)
	ctx, cancel := context.WithCancel(context.Background())
	_, err := w.r.Link(ctx, wacli.AuthOptions{}, func(ev wacli.AuthEvent) {
		if ev.Kind == wacli.AuthQR {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if w.log() != "auth start\nauth stop" {
		t.Fatalf("log %q", w.log())
	}
	if st, err := supervise.Query(w.r.Socket); err != nil || st.Paused || st.Running {
		t.Fatalf("after cancel: %+v %v", st, err)
	}
}

func TestPhone(t *testing.T) {
	for in, want := range map[string]string{
		"+54 9 351 123-4567":  "5493511234567",
		"+44 (7700) 900.123":  "447700900123",
		"0044 7700 900123":    "447700900123",
		"5493511234567":       "5493511234567",
		" +1 555 010 0001 ":   "15550100001",
		"+54 9 351 abc":       "",
		"1234567":             "",
		"0351 1234567":        "",
		"+1234567890123456":   "",
		"+0054 9 351 1234567": "",
	} {
		got, err := Phone(in)
		if want == "" {
			if !errors.Is(err, ErrBadPhone) {
				t.Errorf("Phone(%q) = %q, %v; want an error", in, got, err)
			}
		} else if got != want || err != nil {
			t.Errorf("Phone(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestPhoneOf(t *testing.T) {
	for in, want := range map[string]string{
		"5491112345678:3@s.whatsapp.net": "5491112345678",
		"5491112345678@s.whatsapp.net":   "5491112345678",
		"123456789@lid":                  "123456789",
		"":                               "",
		"bot@s.whatsapp.net":             "",
	} {
		if got := PhoneOf(in); got != want {
			t.Errorf("PhoneOf(%q) = %q want %q", in, got, want)
		}
	}
}

func TestCheckArgs(t *testing.T) {
	if err := CheckArgs([]string{"--history-days", "7", "--full-history", "--history-size-mb=512", "--download-media"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"--follow", "--follow=true", "--phone=1", "--json", "--events", "--qr-format=text", "--store=/x", "--account", "-h"} {
		if err := CheckArgs([]string{bad}); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

// A real pairing payload is 277 characters; at level L that is a 61-module
// code. Lines must draw exactly the code's modules, and the PNG must be an
// image of it.
func TestQR(t *testing.T) {
	payload := "2@" + strings.Repeat("x", 138) + "," + strings.Repeat("A", 44) + "," + strings.Repeat("B", 44) + "," + strings.Repeat("C", 44) + ",1"
	q, err := NewQR(payload)
	if err != nil {
		t.Fatal(err)
	}
	if q.Size() != 61 {
		t.Fatalf("size %d", q.Size())
	}
	const quiet = 2
	lines := q.Lines(quiet)
	cols, rows := q.Cells(quiet)
	if cols != 65 || rows != 33 || len(lines) != rows {
		t.Fatalf("cells %dx%d, %d lines", cols, rows, len(lines))
	}
	for y, line := range lines {
		if !strings.HasPrefix(line, qrInk) || !strings.HasSuffix(line, qrReset) {
			t.Fatalf("line %d is not black on white", y)
		}
		cells := []rune(strings.TrimSuffix(strings.TrimPrefix(line, qrInk), qrReset))
		if len(cells) != cols {
			t.Fatalf("line %d: %d cells", y, len(cells))
		}
		for x, c := range cells {
			top := q.Dark(x-quiet, 2*y-quiet)
			bottom := q.Dark(x-quiet, 2*y+1-quiet)
			want := map[[2]bool]rune{{true, true}: '█', {true, false}: '▀', {false, true}: '▄', {false, false}: ' '}[[2]bool{top, bottom}]
			if c != want {
				t.Fatalf("cell %d,%d = %q want %q", x, y, c, want)
			}
		}
	}
	img, err := png.Decode(bytes.NewReader(q.PNG(12)))
	if err != nil {
		t.Fatal(err)
	}
	if s := img.Bounds().Size(); s.X != (61+8)*12 || s.Y != s.X {
		t.Fatalf("png %v", s)
	}
	// The top-left finder pattern: dark corner past the four-module margin.
	if r, _, _, _ := img.At(4*12+1, 4*12+1).RGBA(); r != 0 {
		t.Fatal("finder pattern not dark")
	}
	if r, _, _, _ := img.At(1, 1).RGBA(); r == 0 {
		t.Fatal("margin not light")
	}
}
