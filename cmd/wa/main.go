// Command wa is a local WhatsApp TUI and MCP server. Both share the single
// linked device owned by `wacli sync --follow`.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/Nibblex/wa/internal/i18n"
	"github.com/Nibblex/wa/internal/maint"
	"github.com/Nibblex/wa/internal/mcpserver"
	"github.com/Nibblex/wa/internal/tui"
	"github.com/Nibblex/wa/internal/wacli"
)

var version = "0.1.0"

func usage() string {
	var langs []string
	for _, l := range i18n.Supported() {
		langs = append(langs, fmt.Sprintf("%s (%s)", l, i18n.Name(l)))
	}
	return `wa — local WhatsApp on top of wacli

Usage:
  wa [tui] [--lang CODE]   terminal interface (default; ? lists the keys)
  wa mcp [--lang CODE]     MCP server over stdio
  wa status                wacli state (link, daemon, mirror) as JSON
  wa version

The WhatsApp session belongs to wacli. Link once with "wacli auth" and keep
"wacli sync --follow" running (user unit wacli-sync.service): the TUI and the
MCP server read its local mirror and hand sends over to it, so everything
counts as a single linked device.

Languages: ` + strings.Join(langs, ", ") + `.
The TUI and the send confirmation dialog of the MCP server use --lang, then
$WA_LANG, then the locale ($LC_ALL, $LC_MESSAGES, $LANG); English otherwise.
Everything a model or a script reads stays in English.

Environment: WA_LANG, WA_WACLI_BIN (wacli binary), WACLI_STORE_DIR (wacli
store), WA_MPV_ARGS (how mpv shows pictures), WA_PLAYER (audio player).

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
	case "status":
		var st wacli.Status
		if st, err = wa.Status(context.Background()); err == nil {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			err = enc.Encode(st)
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
	if err != nil {
		fmt.Fprintln(os.Stderr, "wa:", err)
		os.Exit(1)
	}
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
	if *code == "" {
		return i18n.Detect(os.Getenv), nil
	}
	l, ok := i18n.Parse(*code)
	if !ok {
		return "", fmt.Errorf("unsupported language %q", *code)
	}
	return l, nil
}
