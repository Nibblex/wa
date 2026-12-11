package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/charmbracelet/x/term"

	"github.com/Nibblex/wa/internal/i18n"
	"github.com/Nibblex/wa/internal/link"
	"github.com/Nibblex/wa/internal/wacli"
)

// authLang translates what wa auth tells the person linking.
var authLang = i18n.New(i18n.English)

func tr(msg string, args ...any) string { return authLang.T(msg, args...) }

// quietExit ends wa with a status once wa auth has already said why.
type quietExit int

func (q quietExit) Error() string { return fmt.Sprintf("exit status %d", int(q)) }

// runAuth links this device from a terminal: wa auth [--phone NUMBER]
// [--lang CODE] [-- WACLI_AUTH_ARGS].
func runAuth(wa *wacli.Client, args []string) error {
	fs := flag.NewFlagSet("auth", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage()) }
	phone := fs.String("phone", "", "pair with this phone number instead of a QR code")
	code := fs.String("lang", "", "language people read")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			os.Exit(0)
		}
		os.Exit(2)
	}
	lang, err := resolveLang(*code)
	if err != nil {
		return err
	}
	authLang = i18n.New(lang)
	extra := fs.Args()
	if err := link.CheckArgs(extra); err != nil {
		return err
	}
	var number string
	if *phone != "" {
		if number, err = link.Phone(*phone); err != nil {
			return err
		}
	}

	ensureSync() // so that it takes over as soon as the phone is linked
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	out := &authOutput{w: os.Stdout, fd: os.Stdout.Fd(), tty: term.IsTerminal(os.Stdout.Fd())}
	res, err := link.NewRunner(wa).Link(ctx, wacli.AuthOptions{Phone: number, Args: extra}, out.event)
	out.endLine()

	var already *link.AlreadyLinkedError
	switch {
	case err == nil:
		fmt.Fprintln(out.w, "✓ "+tr("Done: %d messages stored.", res.Messages))
		if res.Supervised {
			fmt.Fprintln(out.w, tr("wa sync takes over now and keeps WhatsApp online."))
		} else {
			fmt.Fprintln(out.w, tr("Keep WhatsApp online with wa sync; the wa repository has files for each init system in contrib/."))
		}
		return nil
	case errors.As(err, &already):
		if already.Phone != "" {
			fmt.Fprintln(out.w, tr("WhatsApp is already linked (+%s).", already.Phone))
		} else {
			fmt.Fprintln(out.w, tr("WhatsApp is already linked."))
		}
		return nil
	case out.paired && errors.Is(err, context.Canceled):
		fmt.Fprintln(os.Stderr, tr("Linked. wa sync brings the rest of the recent messages."))
		return quietExit(130)
	case out.paired:
		fmt.Fprintln(os.Stderr, tr("Linked, but the first sync stopped early: %v", err))
		return quietExit(1)
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(os.Stderr, tr("Cancelled."))
		return quietExit(130)
	case errors.Is(err, link.ErrRevoked):
		fmt.Fprintln(os.Stderr, tr("This device was unlinked from the phone, and wacli still keeps that session. Clear it with:\n\n  wacli auth logout\n\nthen run wa auth again."))
		return quietExit(1)
	case errors.Is(err, wacli.ErrAuthExpired):
		fmt.Fprintln(os.Stderr, tr("The code expired before the phone used it. Run wa auth again."))
		return quietExit(1)
	}
	return err
}

// authOutput shows the steps of linking in a terminal.
type authOutput struct {
	w        io.Writer
	fd       uintptr
	tty      bool
	told     bool // the QR instructions are out
	inPlace  bool // the QR fits on screen, so a new one replaces it
	qrLines  int  // lines of the last QR drawn
	progress bool // a progress line is open
	paired   bool
}

func (o *authOutput) event(ev wacli.AuthEvent) {
	switch ev.Kind {
	case wacli.AuthQR:
		o.qr(ev.Code)
	case wacli.AuthPairCode:
		fmt.Fprintf(o.w, "%s\n\n    \x1b[1m%s\x1b[0m\n\n%s\n", tr("On your phone, open WhatsApp → Linked devices → Link a device → Link with phone number instead, and type this code:"), ev.Code, tr("Keep wa auth running until the phone is linked."))
	case wacli.AuthLinked:
		o.paired = true
		if o.inPlace && o.qrLines > 0 { // a used QR code is of no use on screen
			fmt.Fprintf(o.w, "\x1b[%dF\x1b[J", o.qrLines)
			o.qrLines = 0
		}
		fmt.Fprintln(o.w, "✓ "+tr("Linked. Bringing the recent messages…"))
	case wacli.AuthProgress:
		if o.tty {
			fmt.Fprintf(o.w, "\r\x1b[K  %s", tr("%d messages", ev.Messages))
			o.progress = true
		}
	case wacli.AuthWarning:
		o.endLine()
		fmt.Fprintln(os.Stderr, ev.Text)
	}
}

func (o *authOutput) qr(payload string) {
	q, err := link.NewQR(payload)
	if err != nil {
		fmt.Fprintln(os.Stderr, "wa:", err)
		return
	}
	cols, rows := q.Cells(2)
	if !o.told {
		o.told = true
		fmt.Fprintln(o.w, tr("Scan this QR code from WhatsApp on your phone: Linked devices → Link a device."))
		if o.tty {
			w, h, err := term.GetSize(o.fd)
			o.inPlace = err == nil && cols <= w && rows+3 <= h
			if err == nil && !o.inPlace {
				fmt.Fprintln(o.w, tr("It needs %d×%d characters and the terminal has %d×%d: make it bigger or the font smaller, or use wa auth --phone NUMBER.", cols, rows+3, w, h))
			}
		}
	}
	if o.inPlace && o.qrLines > 0 {
		fmt.Fprintf(o.w, "\x1b[%dF\x1b[J", o.qrLines) // back to where the last one started
	}
	lines := q.Lines(2)
	fmt.Fprintln(o.w, strings.Join(lines, "\n"))
	o.qrLines = len(lines)
}

// endLine finishes a progress line.
func (o *authOutput) endLine() {
	if o.progress {
		fmt.Fprintln(o.w)
		o.progress = false
	}
}
