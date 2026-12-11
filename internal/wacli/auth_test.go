package wacli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeAuth writes a wacli whose auth prints the given stderr lines and
// stdout, then exits with code. With wait, it then sleeps until SIGINT,
// noting that it got it.
func fakeAuth(t *testing.T, stderr []string, stdout string, code int, wait bool) (*Client, string) {
	t.Helper()
	dir := t.TempDir()
	var b strings.Builder
	b.WriteString("#!/bin/sh\nD=\"" + dir + "\"\necho \"$*\" > \"$D/args\"\nenv > \"$D/env\"\n")
	b.WriteString("trap 'echo int > \"$D/signal\"; echo \"{\\\"event\\\":\\\"error\\\",\\\"data\\\":{\\\"message\\\":\\\"context canceled\\\"}}\" >&2; exit 1' INT\n")
	for _, l := range stderr {
		b.WriteString("cat >&2 <<'EOL'\n" + l + "\nEOL\n")
	}
	if wait {
		b.WriteString("while :; do sleep 1 & wait $!; done\n")
	}
	if stdout != "" {
		b.WriteString("cat <<'EOL'\n" + stdout + "\nEOL\n")
	}
	b.WriteString("exit " + string(rune('0'+code)) + "\n")
	bin := filepath.Join(dir, "wacli")
	if err := os.WriteFile(bin, []byte(b.String()), 0o700); err != nil {
		t.Fatal(err)
	}
	c := New()
	c.Bin = bin
	return c, dir
}

func TestAuthReportsEachStep(t *testing.T) {
	t.Setenv("WACLI_READONLY", "1") // must not reach wacli: auth writes the store
	c, dir := fakeAuth(t, []string{
		`{"event":"auth_starting","ts":1}`,
		`{"event":"warning","data":{"code":"sync_storage_uncapped","message":"warning: sync storage is uncapped"},"ts":2}`,
		`{"event":"qr_code","data":{"code":"2@first,AAA,BBB,CCC,1"},"ts":3}`,
		`not json at all`,
		`{"event":"qr_code","data":{"code":"2@second,AAA,BBB,CCC,1"},"ts":4}`,
		`{"event":"connected","ts":5}`,
		`{"event":"warning","data":{"code":"auth_connect_retry","message":"retrying (2/3)"},"ts":6}`,
		`{"event":"progress","data":{"messages_synced":10},"ts":7}`,
		`{"event":"progress","data":{"messages_synced":25},"ts":8}`,
	}, `{"success":true,"data":{"authenticated":true,"messages_stored":30},"error":null}`, 0, false)

	var got []AuthEvent
	n, err := c.Auth(context.Background(), AuthOptions{Phone: "5491112345678", Args: []string{"--history-days=7"}}, func(ev AuthEvent) { got = append(got, ev) })
	if err != nil || n != 30 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	want := []AuthEvent{
		{Kind: AuthQR, Code: "2@first,AAA,BBB,CCC,1"},
		{Kind: AuthQR, Code: "2@second,AAA,BBB,CCC,1"},
		{Kind: AuthLinked},
		{Kind: AuthWarning, Text: "retrying (2/3)"},
		{Kind: AuthProgress, Messages: 10},
		{Kind: AuthProgress, Messages: 25},
	}
	if len(got) != len(want) {
		t.Fatalf("events %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("event %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if strings.TrimSpace(string(args)) != "--json --events auth --phone=5491112345678 --history-days=7" {
		t.Fatalf("args %q", args)
	}
	if env, _ := os.ReadFile(filepath.Join(dir, "env")); strings.Contains(string(env), "WACLI_READONLY") {
		t.Fatal("auth ran read-only")
	}
}

func TestAuthExpiredCode(t *testing.T) {
	c, _ := fakeAuth(t, []string{
		`{"event":"qr_code","data":{"code":"2@x"},"ts":1}`,
		"{\"event\":\"error\",\"data\":{\"message\":\"QR code timed out; run `wacli auth` again to get a new code\"},\"ts\":2}",
	}, "", 1, false)
	if _, err := c.Auth(context.Background(), AuthOptions{}, func(AuthEvent) {}); !errors.Is(err, ErrAuthExpired) {
		t.Fatalf("err %v", err)
	}
}

func TestAuthFailure(t *testing.T) {
	c, _ := fakeAuth(t, []string{`{"event":"error","data":{"message":"pair phone: rate-overlimit"},"ts":1}`}, "", 1, false)
	if _, err := c.Auth(context.Background(), AuthOptions{Phone: "1"}, func(AuthEvent) {}); err == nil || err.Error() != "pair phone: rate-overlimit" {
		t.Fatalf("err %v", err)
	}
	// Without events, the last line wacli printed explains it.
	c, _ = fakeAuth(t, []string{"Error: store is locked by pid 42"}, "", 1, false)
	if _, err := c.Auth(context.Background(), AuthOptions{}, func(AuthEvent) {}); err == nil || !strings.Contains(err.Error(), "locked by pid 42") {
		t.Fatalf("err %v", err)
	}
	// A JSON error envelope on stdout wins.
	c, _ = fakeAuth(t, nil, `{"success":false,"data":null,"error":"invalid --phone: must be an international phone number"}`, 1, false)
	if _, err := c.Auth(context.Background(), AuthOptions{}, func(AuthEvent) {}); err == nil || !strings.Contains(err.Error(), "invalid --phone") {
		t.Fatalf("err %v", err)
	}
}

// Cancelling interrupts wacli with SIGINT, which it handles to stop cleanly.
func TestAuthCancelInterruptsWacli(t *testing.T) {
	c, dir := fakeAuth(t, []string{`{"event":"qr_code","data":{"code":"2@x"},"ts":1}`}, "", 0, true)
	ctx, cancel := context.WithCancel(context.Background())
	start := time.Now()
	_, err := c.Auth(ctx, AuthOptions{}, func(ev AuthEvent) {
		if ev.Kind == AuthQR {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "signal")); strings.TrimSpace(string(b)) != "int" {
		t.Fatal("wacli did not get SIGINT")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s", d)
	}
}
