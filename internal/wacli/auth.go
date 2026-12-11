package wacli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// AuthEventKind tells the steps of linking apart.
type AuthEventKind int

const (
	AuthQR       AuthEventKind = iota + 1 // show Code as a QR code; a new one replaces it every ~20 s
	AuthPairCode                          // the phone must type Code (pairing by phone number)
	AuthLinked                            // paired and connected; recent history follows
	AuthProgress                          // Messages stored so far
	AuthWarning                           // Text is a warning from wacli
)

// AuthEvent is one step of `wacli auth`, read from its --events stream.
type AuthEvent struct {
	Kind     AuthEventKind
	Code     string
	Messages int64
	Text     string
}

// AuthOptions configures `wacli auth`.
type AuthOptions struct {
	Phone string   // pair by phone number (international, digits) instead of QR
	Args  []string // more `wacli auth` flags, such as history limits
}

// ErrAuthExpired means the QR codes or the pairing code ran out before the
// phone used them.
var ErrAuthExpired = errors.New("the code expired before the phone used it")

// Auth runs `wacli auth`: it pairs a new linked device, then stores the
// recent history the phone sends and exits once that goes quiet. on receives
// every step (from this goroutine). Cancelling ctx interrupts wacli, which
// stops cleanly; a device already paired stays linked. Auth needs the store
// lock, so nothing else may hold it.
func (c *Client) Auth(ctx context.Context, opt AuthOptions, on func(AuthEvent)) (messages int64, err error) {
	argv := []string{"--json", "--events", "auth"}
	if opt.Phone != "" {
		argv = append(argv, "--phone="+opt.Phone)
	}
	argv = append(argv, opt.Args...)

	cmd := exec.CommandContext(ctx, c.Bin, argv...)
	cmd.Env = env(true)
	cmd.Stdin = nil
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return 0, err
	}
	// Its own process group keeps the terminal's ^C for wa, which passes it
	// on; Pdeathsig ends wacli if wa dies. wacli stops cleanly on SIGINT.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGINT) }
	cmd.WaitDelay = 20 * time.Second
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("wacli auth: %w", err)
	}

	var lastErr, lastLine string
	lines := bufio.NewScanner(stderr)
	lines.Buffer(make([]byte, 64*1024), 4<<20) // panics carry stack traces
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" {
			continue
		}
		var ev struct {
			Event string `json:"event"`
			Data  struct {
				Code     string `json:"code"` // the QR or pairing code; a warning's code
				Message  string `json:"message"`
				Messages int64  `json:"messages_synced"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Event == "" {
			lastLine = line
			continue
		}
		d := ev.Data
		switch ev.Event {
		case "qr_code":
			on(AuthEvent{Kind: AuthQR, Code: d.Code})
		case "pair_code":
			on(AuthEvent{Kind: AuthPairCode, Code: d.Code})
		case "connected":
			on(AuthEvent{Kind: AuthLinked})
		case "progress":
			messages = max(messages, d.Messages)
			on(AuthEvent{Kind: AuthProgress, Messages: d.Messages})
		case "warning":
			if d.Code != "sync_storage_uncapped" && d.Message != "" { // wa sync runs uncapped on purpose
				on(AuthEvent{Kind: AuthWarning, Text: d.Message})
			}
		case "error":
			lastErr = d.Message
		}
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return messages, ctx.Err()
	}

	var res envelope
	var data struct {
		Authenticated  bool  `json:"authenticated"`
		MessagesStored int64 `json:"messages_stored"`
	}
	if out := bytes.TrimSpace(stdout.Bytes()); len(out) > 0 && json.Unmarshal(out, &res) == nil {
		if res.Success && json.Unmarshal(res.Data, &data) == nil && data.Authenticated {
			return max(messages, data.MessagesStored), nil
		}
		if res.Error != nil && strings.TrimSpace(*res.Error) != "" {
			lastErr = strings.TrimSpace(*res.Error)
		}
	}
	switch {
	case lastErr == "" && lastLine != "":
		lastErr = lastLine
	case lastErr == "" && waitErr != nil:
		lastErr = waitErr.Error()
	case lastErr == "":
		lastErr = "wacli ended without linking"
	}
	if strings.Contains(lastErr, "timed out") || strings.Contains(lastErr, "QR channel closed") {
		return messages, ErrAuthExpired
	}
	return messages, errors.New(lastErr)
}
