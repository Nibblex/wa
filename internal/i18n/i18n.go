// Package i18n translates the text wa shows to people: the TUI, wa auth and
// the MCP confirmation dialog.
//
// Messages are written in English in the code and looked up by that English
// text (gettext style), so the code reads naturally and a missing translation
// falls back to English. Text meant for programs or models stays in English:
// command-line help, logs, errors, MCP tool descriptions and results.
//
// Adding a language: create a catalog file like fr.go and register it in
// catalogs. A regional variant (es-AR) names a parent and holds only what
// differs. TestCatalogs and TestEveryMessageIsTranslated check that every
// catalog is complete, has no stale entries and keeps every format verb.
package i18n

import (
	"fmt"
	"strings"
	"time"
)

// Lang is an interface language: an ISO 639-1 code, with a region for
// regional variants (BCP 47 style, "es-AR").
type Lang string

// Supported languages.
const (
	English    Lang = "en"
	Spanish    Lang = "es"    // neutral Spanish, with tú
	SpanishAR  Lang = "es-AR" // Rioplatense Spanish, with voseo
	Portuguese Lang = "pt"    // Brazilian Portuguese
	French     Lang = "fr"
	German     Lang = "de"
	Italian    Lang = "it"
)

// catalog holds one language's translations.
type catalog struct {
	name     string            // the language's own name
	parent   Lang              // variant of this language: lookups fall back to it
	messages map[string]string // English source text -> translation
	weekdays [7]string         // Sunday first
	months   [12]string        // abbreviated
}

var english = catalog{
	name:     "English",
	weekdays: [7]string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"},
	months:   [12]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"},
}

var catalogs = map[Lang]*catalog{
	English:    &english,
	Spanish:    &spanish,
	SpanishAR:  &spanishAR,
	Portuguese: &portuguese,
	French:     &french,
	German:     &german,
	Italian:    &italian,
}

// regional maps a language and region to a regional variant.
var regional = map[string]Lang{"es-ar": SpanishAR, "es-uy": SpanishAR}

// Supported lists the interface languages, English first.
func Supported() []Lang {
	return []Lang{English, Spanish, SpanishAR, Portuguese, French, German, Italian}
}

// Name is the language's own name ("English", "Español").
func Name(l Lang) string {
	if c, ok := catalogs[l]; ok {
		return c.name
	}
	return string(l)
}

// Parse accepts a language code, with or without region, or a POSIX locale
// name: "es", "es-AR", "es_AR.UTF-8", "pt_BR", "en-GB". A region selects a
// regional variant when there is one and is ignored otherwise. It reports
// false for unsupported languages, "C" and "POSIX".
func Parse(s string) (Lang, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.IndexAny(s, ".@"); i >= 0 {
		s = s[:i] // drop the codeset and modifier
	}
	base, region, _ := strings.Cut(strings.ReplaceAll(s, "_", "-"), "-")
	if l, ok := regional[base+"-"+region]; ok {
		return l, true
	}
	l := Lang(base)
	_, ok := catalogs[l]
	return l, ok
}

// Detect picks the interface language from $WA_LANG, then from the POSIX
// locale variables in their order of precedence (LC_ALL, LC_MESSAGES, LANG):
// the first one that is set decides. English when none names a supported
// language.
func Detect(getenv func(string) string) Lang {
	if l, ok := Parse(getenv("WA_LANG")); ok {
		return l
	}
	for _, v := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if val := getenv(v); val != "" {
			if l, ok := Parse(val); ok {
				return l
			}
			return English
		}
	}
	return English
}

// Printer translates into one language.
type Printer struct {
	lang Lang
	cat  *catalog
}

// New returns a printer for l, or for English when l is not supported.
func New(l Lang) *Printer {
	c, ok := catalogs[l]
	if !ok {
		l, c = English, &english
	}
	return &Printer{lang: l, cat: c}
}

// Lang is the printer's language.
func (p *Printer) Lang() Lang { return p.lang }

// T translates msg, an English source text, and formats it with args like
// fmt.Sprintf. Without args the text is returned as is, '%' included.
func (p *Printer) T(msg string, args ...any) string {
	for c := p.cat; c != nil; c = catalogs[c.parent] {
		if t, ok := c.messages[msg]; ok && t != "" {
			msg = t
			break
		}
		if c.parent == "" {
			break
		}
	}
	if len(args) == 0 {
		return msg
	}
	return fmt.Sprintf(msg, args...)
}

// Weekday names a day of the week.
func (p *Printer) Weekday(d time.Weekday) string { return p.cat.weekdays[d] }

// Month gives a month's abbreviated name.
func (p *Printer) Month(m time.Month) string { return p.cat.months[m-1] }

// Mark marks text for translation where it is defined (tables, constants)
// and translated later with T. It returns s unchanged; tests use the marks to
// find every message.
func Mark(s string) string { return s }

// Messages returns a copy of a language's own translation table, without
// what it inherits from its parent, for tests.
func Messages(l Lang) map[string]string {
	out := map[string]string{}
	if c, ok := catalogs[l]; ok {
		for k, v := range c.messages {
			out[k] = v
		}
	}
	return out
}

// Translates reports whether l, or the language it is a variant of, has a
// translation for msg.
func Translates(l Lang, msg string) bool {
	for c := catalogs[l]; c != nil; c = catalogs[c.parent] {
		if _, ok := c.messages[msg]; ok {
			return true
		}
		if c.parent == "" {
			return false
		}
	}
	return false
}
