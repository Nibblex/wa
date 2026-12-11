package i18n

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	for in, want := range map[string]Lang{
		"es": Spanish, "ES": Spanish, "es_ES.UTF-8": Spanish, "es-MX": Spanish, "es-419": Spanish,
		"es-AR": SpanishAR, "es_AR.UTF-8": SpanishAR, "es_UY": SpanishAR, "ES-ar": SpanishAR,
		"en-GB": English, "en_US.UTF-8": English, "pt_BR.UTF-8": Portuguese, "pt": Portuguese,
		"fr_FR.UTF-8": French, "de_DE@euro": German, "it": Italian,
	} {
		if got, ok := Parse(in); !ok || got != want {
			t.Errorf("Parse(%q) = %q,%v", in, got, ok)
		}
	}
	for _, in := range []string{"", "C", "POSIX", "ja_JP.UTF-8", "xx"} {
		if _, ok := Parse(in); ok {
			t.Errorf("Parse(%q) accepted", in)
		}
	}
}

func TestDetect(t *testing.T) {
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	cases := []struct {
		env  func(string) string
		want Lang
	}{
		{env(), English},
		{env("LANG", "es_AR.UTF-8"), SpanishAR},
		{env("LANG", "es_ES.UTF-8"), Spanish},
		{env("LANG", "en_US.UTF-8", "WA_LANG", "es"), Spanish},              // WA_LANG wins
		{env("LANG", "es_AR.UTF-8", "WA_LANG", "klingon"), SpanishAR},       // invalid WA_LANG is ignored
		{env("LANG", "es_AR.UTF-8", "LC_MESSAGES", "en_GB.UTF-8"), English}, // POSIX precedence
		{env("LANG", "es_AR.UTF-8", "LC_ALL", "C"), English},                // LC_ALL decides, even "C"
		{env("LANG", "ja_JP.UTF-8"), English},
		{env("WA_LANG", "es-AR"), SpanishAR}, // unsupported: English
	}
	for i, c := range cases {
		if got := Detect(c.env); got != c.want {
			t.Errorf("case %d: got %q want %q", i, got, c.want)
		}
	}
}

func TestPrinter(t *testing.T) {
	es, en := New(Spanish), New(English)
	if got := es.T("archived: %d", 3); got != "archivados: 3" {
		t.Fatalf("es: %q", got)
	}
	if got := en.T("archived: %d", 3); got != "archived: 3" {
		t.Fatalf("en: %q", got)
	}
	if got := es.T("not in any catalog %d", 1); got != "not in any catalog 1" {
		t.Fatalf("fallback: %q", got)
	}
	if got := es.T("100% literal"); got != "100% literal" {
		t.Fatalf("no args must not format: %q", got)
	}
	ar := New(SpanishAR)
	if got := ar.T("wait: %s", "x"); got != "esperá: x" {
		t.Fatalf("es-AR own: %q", got)
	}
	if got := ar.T("archived: %d", 3); got != "archivados: 3" {
		t.Fatalf("es-AR inherited: %q", got)
	}
	if ar.Weekday(time.Monday) != "lunes" {
		t.Fatal("es-AR weekdays")
	}
	if got := es.T("wait: %s", "x"); got != "espera: x" {
		t.Fatalf("es neutral: %q", got)
	}
	if New("xx").Lang() != English {
		t.Fatal("unsupported language must fall back to English")
	}
	if es.Weekday(time.Wednesday) != "miércoles" || en.Month(time.December) != "Dec" {
		t.Fatal("calendar names")
	}
	// Reordered arguments.
	if got := es.T("%[1]s, %[3]s %[2]d", "lunes", 7, "dic"); got != "lunes 7 dic" {
		t.Fatalf("reorder: %q", got)
	}
}

var verbRE = regexp.MustCompile(`%(\[(\d+)\])?[-+# 0]*\d*(\.\d+)?([a-zA-Z%])`)

// verbs lists a format string's verbs as "argument:verb", resolving the
// implicit argument numbering of fmt.
func verbs(s string) []string {
	var out []string
	next := 1
	for _, m := range verbRE.FindAllStringSubmatch(s, -1) {
		if m[4] == "%" {
			continue
		}
		arg := next
		if m[2] != "" {
			arg, _ = strconv.Atoi(m[2])
		}
		next = arg + 1
		out = append(out, strconv.Itoa(arg)+":"+m[4])
	}
	sort.Strings(out)
	return out
}

func TestCatalogs(t *testing.T) {
	for _, l := range Supported() {
		c := catalogs[l]
		if c.name == "" {
			t.Errorf("%s: no name", l)
		}
		for i, d := range c.weekdays {
			if d == "" {
				t.Errorf("%s: weekday %d missing", l, i)
			}
		}
		for i, m := range c.months {
			if m == "" {
				t.Errorf("%s: month %d missing", l, i)
			}
		}
		if c.parent != "" {
			p, ok := catalogs[c.parent]
			if !ok || p.parent != "" {
				t.Errorf("%s: parent %q must be a top-level catalog", l, c.parent)
			}
			for src, tr := range c.messages {
				if p != nil && p.messages[src] == tr {
					t.Errorf("%s: %q repeats its parent; drop it", l, src)
				}
			}
		}
		// Confirmation keys: one lowercase letter each, never "n" (the
		// default no), and never clashing with the English y/d, which work
		// in every language.
		pr := New(l)
		yes, variant := pr.T("y"), pr.T("d")
		for _, k := range []string{yes, variant} {
			if len([]rune(k)) != 1 || k != strings.ToLower(k) || k == "n" {
				t.Errorf("%s: bad confirmation key %q", l, k)
			}
		}
		if yes == variant || yes == "d" || variant == "y" {
			t.Errorf("%s: confirmation keys clash: yes %q, variant %q", l, yes, variant)
		}
		if Name(l) == string(l) {
			t.Errorf("%s: no display name", l)
		}
		for src, tr := range c.messages {
			if tr == "" {
				t.Errorf("%s: empty translation for %q", l, src)
				continue
			}
			if a, b := verbs(src), verbs(tr); len(a) != len(b) || !equal(a, b) {
				t.Errorf("%s: %q has verbs %v, translation %q has %v", l, src, a, tr, b)
			}
		}
	}
}

func equal(a, b []string) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// translatedPackages show text to people (the TUI, the MCP dialog and wa
// auth) through tr(...), h.tr(...) or
// i18n.Mark(...).
var translatedPackages = []string{"../tui", "../mcpserver", "../../cmd/wa"}

// interfaceMessages finds every literal passed to those calls.
func interfaceMessages(t *testing.T) map[string]token.Position {
	t.Helper()
	fset := token.NewFileSet()
	found := map[string]token.Position{}
	for _, dir := range translatedPackages {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: no Go files (%v)", dir, err)
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				switch fn := call.Fun.(type) {
				case *ast.Ident:
					if fn.Name != "tr" {
						return true
					}
				case *ast.SelectorExpr:
					x, _ := fn.X.(*ast.Ident)
					if fn.Sel.Name != "tr" && !(x != nil && x.Name == "i18n" && fn.Sel.Name == "Mark") {
						return true
					}
				default:
					return true
				}
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true // a value marked elsewhere
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("%s: %v", fset.Position(lit.Pos()), err)
				}
				found[s] = fset.Position(lit.Pos())
				return true
			})
		}
	}
	return found
}

// Every message shown to people has a translation in every language (own or
// inherited), and no catalog keeps messages nobody shows any more.
func TestEveryMessageIsTranslated(t *testing.T) {
	used := interfaceMessages(t)
	if len(used) < 150 {
		t.Fatalf("found only %d messages; is the scan broken?", len(used))
	}
	for _, l := range Supported() {
		if l == English {
			continue
		}
		var missing, stale []string
		for msg, pos := range used {
			if !Translates(l, msg) {
				missing = append(missing, pos.String()+": "+strconv.Quote(msg))
			}
		}
		for msg := range Messages(l) {
			if _, ok := used[msg]; !ok {
				stale = append(stale, strconv.Quote(msg))
			}
		}
		sort.Strings(missing)
		sort.Strings(stale)
		if len(missing) > 0 {
			t.Errorf("%s: %d untranslated:\n  %s", l, len(missing), strings.Join(missing, "\n  "))
		}
		if len(stale) > 0 {
			t.Errorf("%s: %d unused translations:\n  %s", l, len(stale), strings.Join(stale, "\n  "))
		}
	}
}
