// Package link links this computer to WhatsApp as a linked device. wacli
// does the pairing (`wacli auth`); wa shows its QR or pairing code and
// coordinates with wa sync, which waits while WhatsApp is not linked: it is
// paused for the pairing, because `wacli auth` needs wacli's store lock, and
// takes over the session as soon as the pairing ends.
//
// Linking gives full access to the account, so only a person at the TUI or
// at `wa auth` can start it; the MCP server never does.
package link

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Nibblex/wa/internal/supervise"
	"github.com/Nibblex/wa/internal/wacli"
)

// Runner links this device.
type Runner struct {
	WA     *wacli.Client
	Socket string // wa sync control socket
}

// NewRunner uses wa sync's usual socket.
func NewRunner(wa *wacli.Client) *Runner {
	return &Runner{WA: wa, Socket: supervise.SocketPath()}
}

// AlreadyLinkedError means there is nothing to do.
type AlreadyLinkedError struct{ Phone string }

func (e *AlreadyLinkedError) Error() string {
	if e.Phone != "" {
		return "WhatsApp is already linked (+" + e.Phone + ")"
	}
	return "WhatsApp is already linked"
}

// ErrRevoked means the phone removed this device and wacli still keeps that
// session; `wacli auth` cannot pair again until it is cleared.
var ErrRevoked = errors.New(`this device was unlinked from the phone and wacli still keeps that session: run "wacli auth logout", then link again`)

// Result tells how linking went.
type Result struct {
	Messages   int64 // messages stored while linking
	Supervised bool  // wa sync is running and takes over the session now
}

// Link pairs this device with `wacli auth` and returns once wacli has stored
// the recent history. on receives the QR codes, the pairing code and the
// progress. Cancelling ctx stops wacli; if the phone had already paired,
// the device stays linked and wa sync fetches the rest.
func (r *Runner) Link(ctx context.Context, opt wacli.AuthOptions, on func(wacli.AuthEvent)) (Result, error) {
	var res Result
	st, err := r.WA.Status(ctx)
	if err != nil {
		return res, err
	}
	if err := linkable(st); err != nil {
		return res, err
	}

	// wa sync, if running, waits for a link and holds nothing; the pause
	// keeps it from starting wacli halfway through, and ending it makes wa
	// sync start right away instead of at its next check.
	lease, err := supervise.Pause(r.Socket, time.Minute)
	switch {
	case err == nil:
		res.Supervised = true
		defer lease.Release() //nolint:errcheck // an expired lease has already ended
	case errors.Is(err, supervise.ErrNoSupervisor):
	default:
		return res, fmt.Errorf("could not pause wa sync: %w", err)
	}

	if st, err = r.WA.Status(ctx); err != nil {
		return res, err
	}
	if err := linkable(st); err != nil {
		return res, err
	}
	if st.LockHeld {
		return res, fmt.Errorf("a wacli that wa sync does not run (pid %d) is using the store; stop it and try again", st.LockOwnerPID)
	}
	res.Messages, err = r.WA.Auth(ctx, opt, on)
	return res, err
}

func linkable(st wacli.Status) error {
	switch {
	case st.SessionRevoked:
		return ErrRevoked
	case st.Authenticated:
		return &AlreadyLinkedError{Phone: PhoneOf(st.LinkedJID)}
	}
	return nil
}

// PhoneOf is the phone number in a linked JID ("5491112345678:7@s.whatsapp.net").
func PhoneOf(jid string) string {
	user, _, _ := strings.Cut(jid, "@")
	user, _, _ = strings.Cut(user, ":")
	user, _, _ = strings.Cut(user, ".")
	for _, r := range user {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return user
}

// ErrBadPhone means the text is not an international phone number.
var ErrBadPhone = errors.New("not an international phone number: write the country code first, like +44 7700 900123")

// Phone turns what a person types ("+54 9 351 123-4567", "0044 …") into the
// number wacli pairs with: digits only, country code first.
func Phone(s string) (string, error) {
	s = strings.TrimSpace(s)
	plus := strings.HasPrefix(s, "+")
	var b strings.Builder
	for _, r := range strings.TrimPrefix(s, "+") {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case strings.ContainsRune(" -.()/", r):
		default:
			return "", ErrBadPhone
		}
	}
	d := b.String()
	if !plus && strings.HasPrefix(d, "00") { // the international prefix in most countries
		d = d[2:]
	}
	if len(d) < 8 || len(d) > 15 || d[0] == '0' { // E.164: at most 15 digits, no leading 0
		return "", ErrBadPhone
	}
	return d, nil
}

// CheckArgs refuses `wacli auth` flags that wa sets itself, that would
// link another store, or that would keep wacli running after linking (wa
// sync does that).
func CheckArgs(args []string) error {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			continue // a flag's value, as in --history-days 7
		}
		name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		switch name {
		case "follow":
			return errors.New("--follow is not needed: wa sync keeps WhatsApp online after linking")
		case "phone":
			return errors.New("use wa auth --phone NUMBER")
		case "events", "json", "qr-format", "read-only", "store", "account", "help", "h":
			return fmt.Errorf("wa auth does not pass %s to wacli", a)
		}
	}
	return nil
}
