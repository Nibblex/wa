// Command wa is a local WhatsApp TUI and MCP server. Both share the single
// linked device owned by `wacli sync --follow`.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/Nibblex/wa/internal/i18n"
	"github.com/Nibblex/wa/internal/maint"
	"github.com/Nibblex/wa/internal/mcpserver"
	"github.com/Nibblex/wa/internal/supervise"
	"github.com/Nibblex/wa/internal/tui"
	"github.com/Nibblex/wa/internal/wacli"
)

var version = "0.3.0"

func usage() string {
	var langs []string
	for _, l := range i18n.Supported() {
		langs = append(langs, fmt.Sprintf("%s (%s)", l, i18n.Name(l)))
	}
	return `wa — local WhatsApp on top of wacli

Usage:
  wa [tui] [--lang CODE]   terminal interface (default; ? lists the keys)
  wa mcp [--lang CODE]     MCP server over stdio
  wa auth [--phone NUMBER] [--lang CODE] [-- ARGS]
                           link this device: shows a QR code, or with --phone
                           a code to type on that phone (ARGS go to wacli auth)
  wa sync [-- ARGS]        keep "wacli sync --follow" running (ARGS go to it)
  wa status                wacli and wa sync state as JSON
  wa version

The WhatsApp session belongs to wacli. Link once with "wa auth" (or c in the
TUI), then keep "wa sync" running under your init system, or in a terminal:
it runs "wacli sync --follow", restarts it, and pauses it when wa needs
wacli's store lock. The TUI and the MCP server read wacli's local mirror and
hand sends over to that process, so everything counts as a single linked
device.

Languages: ` + strings.Join(langs, ", ") + `.
The TUI, wa auth and the send confirmation dialog of the MCP server use
--lang, then $WA_LANG, then the locale ($LC_ALL, $LC_MESSAGES, $LANG);
English otherwise.
Everything a model or a script reads stays in English.

Environment: WA_LANG, WA_WACLI_BIN (wacli binary), WACLI_STORE_DIR (wacli
store), WA_SYNC_SOCKET (wa sync control socket), WA_MPV_ARGS (how mpv shows
pictures), WA_PLAYER (audio player).

Documentation: https://github.com/Nibblex/wa
`
}

func main() {
	args := os.Args[1:]
	cmd := "tui"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	wa := wacli.New()

	var err error
	switch cmd {
	case "tui":
		err = runTUI(wa, args)
	case "mcp":
		var lang i18n.Lang
		if lang, err = parseLang("mcp", args); err == nil {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			err = mcpserver.Run(ctx, wa, mcpserver.Options{Version: version, Lang: lang})
		}
	case "auth":
		err = runAuth(wa, args)
	case "sync":
		err = runSync(wa, args)
	case "status":
		var st wacli.Status
		if st, err = wa.Status(context.Background()); err == nil {
			out := map[string]any{"wacli": st, "wa_sync": nil}
			if sup, serr := supervise.Query(supervise.SocketPath()); serr == nil {
				out["wa_sync"] = sup
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			err = enc.Encode(out)
		}
	case "maint": // internal: spawned by the TUI to pause sync around store writes
		os.Exit(maint.Main(wa))
	case "version":
		fmt.Println("wa", version)
	case "help":
		fmt.Print(usage())
	default:
		fmt.Fprintf(os.Stderr, "wa: unknown command %q\n\n%s", cmd, usage())
		os.Exit(2)
	}
	var quiet quietExit
	if errors.As(err, &quiet) {
		os.Exit(int(quiet))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "wa:", err)
		os.Exit(1)
	}
}

// runSync supervises wacli sync --follow until a signal arrives.
func runSync(wa *wacli.Client, args []string) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage()) }
	socket := fs.String("socket", supervise.SocketPath(), "control socket")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			os.Exit(0)
		}
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return supervise.Run(ctx, supervise.Options{Wacli: wa.Bin, SyncArgs: fs.Args(), Socket: *socket})
}

func runTUI(wa *wacli.Client, args []string) error {
	lang, err := parseLang("tui", args)
	if err != nil {
		return err
	}
	return tui.Run(wa, lang)
}

// parseLang reads a command's flags (--lang, --version, --help) and picks
// the language people read: --lang, else $WA_LANG and the locale.
func parseLang(name string, args []string) (i18n.Lang, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage()) }
	code := fs.String("lang", "", "language people read")
	showVersion := fs.Bool("version", false, "print the version")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			os.Exit(0)
		}
		os.Exit(2)
	}
	if *showVersion {
		fmt.Println("wa", version)
		os.Exit(0)
	}
	return resolveLang(*code)
}

// resolveLang is --lang when given, else $WA_LANG and the locale.
func resolveLang(code string) (i18n.Lang, error) {
	if code == "" {
		return i18n.Detect(os.Getenv), nil
	}
	l, ok := i18n.Parse(code)
	if !ok {
		return "", fmt.Errorf("unsupported language %q", code)
	}
	return l, nil
}
