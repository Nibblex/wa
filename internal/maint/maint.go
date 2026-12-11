// Package maint runs the operations wacli only performs while holding its
// store lock (delete for me, leaving groups, local chat removal). The sync
// daemon holds that lock, so maint asks `wa sync` (package supervise) for a
// pause, runs the operations and ends the pause. The pause is a lease held by
// maint's connection: if maint dies, the supervisor resumes on its own. This
// works under any init system, or none.
//
// The TUI does not do this itself: it spawns `wa maint` in its own session
// (Spawn), so closing the terminal or the TUI mid-operation does not cut the
// operations short. The child ignores hangups and interrupts and reports a
// JSON Result.
package maint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Nibblex/wa/internal/supervise"
	"github.com/Nibblex/wa/internal/wacli"
)

// Operations.
const (
	OpDeleteForMe = "delete-for-me"
	OpClearLocal  = "clear-local"
	OpLeaveGroups = "leave-groups"
)

// MsgRef names one stored message.
type MsgRef struct {
	Chat string `json:"chat"`
	ID   string `json:"id"`
}

// Request is what the TUI asks the child to do.
type Request struct {
	Op         string   `json:"op"`
	Chats      []string `json:"chats,omitempty"`       // clear-local, leave-groups
	Messages   []MsgRef `json:"messages,omitempty"`    // delete-for-me
	ClearLocal bool     `json:"clear_local,omitempty"` // leave-groups: also drop the local copy
}

// Failure is one item that could not be processed.
type Failure struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

// Result reports what happened. Done counts messages deleted, chats whose
// local copy was removed, or groups left. Error is set when nothing could be
// attempted; ResumeError is set when sync was paused and could not be resumed.
type Result struct {
	Done        int       `json:"done"`
	Cleared     int       `json:"cleared,omitempty"`  // leave-groups: local copies removed
	Messages    int       `json:"messages,omitempty"` // local messages removed
	Failed      []Failure `json:"failed,omitempty"`
	Paused      bool      `json:"paused"`
	Resumed     bool      `json:"resumed"`
	Error       string    `json:"error,omitempty"`
	ResumeError string    `json:"resume_error,omitempty"`
}

// Runner performs requests.
type Runner struct {
	WA     *wacli.Client
	Socket string        // control socket of `wa sync`
	Settle time.Duration // how long to wait for the resumed daemon to take the lock

	lease *supervise.Lease
}

// NewRunner talks to the `wa sync` of this user.
func NewRunner(wa *wacli.Client) *Runner {
	return &Runner{WA: wa, Socket: supervise.SocketPath(), Settle: 20 * time.Second}
}

// Do validates the request, pauses sync if it is running, runs the operation
// and resumes sync even if the operation failed.
func (r *Runner) Do(ctx context.Context, req Request) (res Result) {
	var targets [][]string // clear-local: every stored identity of each chat
	switch req.Op {
	case OpDeleteForMe:
		if len(req.Messages) == 0 {
			res.Error = "no messages to delete"
			return res
		}
	case OpClearLocal:
		for _, chat := range req.Chats {
			if strings.TrimSpace(chat) != "" {
				targets = append(targets, r.WA.Identities(ctx, chat)) // read-only, before pausing
			}
		}
		if len(targets) == 0 {
			res.Error = "no chats to remove"
			return res
		}
	case OpLeaveGroups:
		if len(req.Chats) == 0 {
			res.Error = "no groups to leave"
			return res
		}
		for _, jid := range req.Chats {
			if !strings.HasSuffix(strings.TrimSpace(jid), "@g.us") {
				res.Error = jid + " is not a group"
				return res
			}
		}
	default:
		res.Error = fmt.Sprintf("unknown operation %q", req.Op)
		return res
	}

	paused, err := r.pause(ctx)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.Paused = paused
	if paused {
		defer func() {
			// A cancelled ctx must not prevent the restart.
			if err := r.resume(context.WithoutCancel(ctx)); err != nil {
				res.ResumeError = err.Error()
			} else {
				res.Resumed = true
			}
		}()
	}

	switch req.Op {
	case OpDeleteForMe:
		for _, m := range req.Messages {
			if err := r.WA.DeleteForMe(ctx, m.Chat, m.ID); err != nil {
				res.Failed = append(res.Failed, Failure{ID: m.ID, Error: err.Error()})
				continue
			}
			res.Done++
		}
	case OpClearLocal:
		for _, ids := range targets {
			removed := false
			for _, jid := range ids {
				n, err := r.WA.ClearLocal(ctx, jid)
				switch {
				case errors.Is(err, wacli.ErrChatNotFound):
				case err != nil:
					res.Failed = append(res.Failed, Failure{ID: jid, Error: err.Error()})
				default:
					removed = true
					res.Messages += n
				}
			}
			if removed {
				res.Done++
			}
		}
		if res.Done == 0 && len(res.Failed) == 0 {
			res.Error = "none of those chats is in the local mirror"
		}
	case OpLeaveGroups:
		for _, jid := range req.Chats {
			if err := r.WA.LeaveGroup(ctx, jid); err != nil {
				res.Failed = append(res.Failed, Failure{ID: jid, Error: err.Error()})
				continue // never drop the local copy of a group we are still in
			}
			res.Done++
			if !req.ClearLocal {
				continue
			}
			n, err := r.WA.ClearLocal(ctx, jid)
			switch {
			case errors.Is(err, wacli.ErrChatNotFound):
			case err != nil:
				res.Failed = append(res.Failed, Failure{ID: jid, Error: "left, but the local copy stayed: " + err.Error()})
			default:
				res.Cleared++
				res.Messages += n
			}
		}
	}
	return res
}

// pause gets the store lock free when a wacli holds it. Only a wacli run by
// `wa sync` can be paused; any other is left alone, since stopping it is not
// wa's call.
func (r *Runner) pause(ctx context.Context) (bool, error) {
	st, err := r.WA.Status(ctx)
	if err != nil {
		return false, fmt.Errorf("cannot read wacli state: %w", err)
	}
	if !st.LockHeld {
		return false, nil
	}
	lease, err := supervise.Pause(r.Socket, time.Minute)
	if errors.Is(err, supervise.ErrNoSupervisor) {
		return false, fmt.Errorf("the WhatsApp store is held by a wacli process (pid %d) that wa sync does not run; stop it and keep \"wa sync\" running instead", st.LockOwnerPID)
	}
	if err != nil {
		return false, fmt.Errorf("cannot pause wa sync: %w", err)
	}
	// The supervisor stopped its wacli; another one may still hold the lock.
	if st, err := r.WA.Status(ctx); err == nil && st.LockHeld {
		_ = lease.Release()
		return false, fmt.Errorf("the WhatsApp store is still held by a wacli process (pid %d) outside wa sync; stop it and retry", st.LockOwnerPID)
	}
	r.lease = lease
	return true, nil
}

// resume ends the pause and waits until the supervisor's wacli owns the store
// again. Even when this fails the lease is over: closing the connection ends
// it, and the supervisor keeps retrying on its own.
func (r *Runner) resume(ctx context.Context) error {
	lease := r.lease
	r.lease = nil
	if lease != nil {
		if err := lease.Release(); err != nil {
			return fmt.Errorf("wa sync did not confirm the resume (%v); it resumes on its own when this process exits", err)
		}
	}
	deadline := time.Now().Add(r.Settle)
	for {
		if st, err := r.WA.Status(ctx); err == nil && st.LockHeld {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("wa sync has not taken the store back after %s; see its log", r.Settle)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// Main is the body of the hidden `wa maint` command: it reads a Request on
// stdin and writes a Result on stdout.
func Main(wa *wacli.Client) int {
	// Survive the TUI going away: its terminal hangup, a Ctrl-C, or a closed
	// result pipe must not stop us before sync is resumed.
	signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGPIPE)

	var req Request
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&req); err != nil {
		_ = json.NewEncoder(os.Stdout).Encode(Result{Error: "invalid request: " + err.Error()})
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	res := NewRunner(wa).Do(ctx, req)
	_ = json.NewEncoder(os.Stdout).Encode(res)
	if res.Error != "" || res.ResumeError != "" {
		return 1
	}
	return 0
}

// Spawn runs `wa maint` in a new session and waits for its Result. If the
// caller dies meanwhile, the child keeps going and resumes sync on its own.
func Spawn(req Request) (Result, error) {
	exe, err := os.Executable()
	if err != nil {
		return Result{}, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Result{}, err
	}
	cmd := exec.Command(exe, "maint") // deliberately not tied to a context
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin = bytes.NewReader(body)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	runErr := cmd.Run()

	var res Result
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		if runErr != nil {
			return Result{}, fmt.Errorf("wa maint: %w", runErr)
		}
		return Result{}, fmt.Errorf("wa maint: unreadable result: %w", err)
	}
	return res, nil
}
