package tui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Nibblex/wa/internal/i18n"
	"github.com/Nibblex/wa/internal/maint"
	"github.com/Nibblex/wa/internal/wacli"
)

// useLang switches the interface language for one test.
func useLang(t *testing.T, l i18n.Lang) {
	t.Helper()
	prev := lang
	lang = i18n.New(l)
	t.Cleanup(func() { lang = prev })
}

// No interface text bypasses tr: string literals that look like sentences
// for the user must not be passed straight to the screen. Proper names are
// the exception.
func TestNoUntranslatedNotes(t *testing.T) {
	names := map[string]bool{"wa": true, " · WhatsApp": true}
	fset := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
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
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "setNote" && sel.Sel.Name != "Render") || len(call.Args) == 0 {
				return true
			}
			if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				s, _ := strconv.Unquote(lit.Value)
				if strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyz") && !names[s] {
					t.Errorf("%s: literal %q shown without tr", fset.Position(lit.Pos()), s)
				}
			}
			return true
		})
	}
}

func TestFooterAndHelpInBothLanguages(t *testing.T) {
	m := New(nil)
	m.width = 200
	useLang(t, i18n.English)
	if got := m.renderFooter(); !strings.Contains(got, "enter write · m messages · / filter · space mark · q quit · ? help") {
		t.Errorf("en footer: %q", got)
	}
	useLang(t, i18n.Spanish)
	if got := m.renderFooter(); !strings.Contains(got, "enter escribir · m mensajes · / filtrar · espacio marcar · q salir · ? ayuda") {
		t.Errorf("es footer: %q", got)
	}
	help := helpContent(60)
	for _, want := range []string{"Lista de chats", "espacio", "Confirmaciones", "s ", "b ", "otra tecla", "cancelar"} {
		if !strings.Contains(help, want) {
			t.Errorf("es help lacks %q", want)
		}
	}
	if strings.Contains(help, "Chat list") {
		t.Error("es help still in English")
	}
}

func TestDayLabel(t *testing.T) {
	now := time.Now()
	day := func(back int) time.Time { return now.AddDate(0, 0, -back) }
	useLang(t, i18n.Spanish)
	if dayLabel(day(0)) != "hoy" || dayLabel(day(1)) != "ayer" {
		t.Error("es today/yesterday")
	}
	old := time.Date(now.Year()-1, time.December, 7, 12, 0, 0, 0, time.Local)
	if got, want := dayLabel(old), lang.Weekday(old.Weekday())+" 7 dic "+strconv.Itoa(old.Year()); got != want {
		t.Errorf("es: %q want %q", got, want)
	}
	useLang(t, i18n.English)
	if got, want := dayLabel(old), lang.Weekday(old.Weekday())+", Dec 7, "+strconv.Itoa(old.Year()); got != want {
		t.Errorf("en: %q want %q", got, want)
	}
	if dayLabel(day(0)) != "today" {
		t.Error("en today")
	}
}

// Each language confirms with its own keys and always with the English y/d.
func TestConfirmKeysPerLanguage(t *testing.T) {
	cases := []struct {
		lang                 i18n.Lang
		yes, variant, cancel []string
	}{
		{i18n.English, []string{"y", "Y"}, []string{"d"}, []string{"n", "s", "b", "x"}},
		{i18n.Spanish, []string{"s", "S", "y"}, []string{"b", "d"}, []string{"n", "o", "x"}},
		{i18n.SpanishAR, []string{"s", "y"}, []string{"b", "d"}, []string{"n"}},
		{i18n.French, []string{"o", "y"}, []string{"s", "d"}, []string{"n", "b"}},
		{i18n.German, []string{"j", "y"}, []string{"l", "d"}, []string{"n", "s"}},
		{i18n.Italian, []string{"s", "y"}, []string{"e", "d"}, []string{"n", "b"}},
		{i18n.Portuguese, []string{"s", "y"}, []string{"a", "d"}, []string{"n", "b"}},
	}
	for _, c := range cases {
		useLang(t, c.lang)
		try := func(k string) string {
			m := New(nil)
			m.confirm = &pending{busy: "main", altBusy: "variant", alt: &maint.Request{}}
			next, _ := m.confirmKey(k)
			return next.(Model).busy
		}
		for _, k := range c.yes {
			if got := try(k); got != "main" {
				t.Errorf("%s: %q should confirm, got %q", c.lang, k, got)
			}
		}
		for _, k := range c.variant {
			if got := try(k); got != "variant" {
				t.Errorf("%s: %q should pick the variant, got %q", c.lang, k, got)
			}
		}
		for _, k := range c.cancel {
			if got := try(k); got != "" {
				t.Errorf("%s: %q should cancel, got %q", c.lang, k, got)
			}
		}
		// The prompt names the language's own keys.
		m := New(nil)
		m.chats = []wacli.Chat{{JID: "1@g.us", Name: "Fam"}}
		m.shown, m.cursor = []int{0}, 0
		next, _ := m.askLeaveGroups()
		prompt := next.(Model).confirm.prompt
		if !strings.Contains(prompt, " "+yesKey()+" ") || !strings.Contains(prompt, " "+variantKey()+" ") {
			t.Errorf("%s: prompt does not show its keys %q/%q: %q", c.lang, yesKey(), variantKey(), prompt)
		}
	}
}
