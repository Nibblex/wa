# Translating wa

wa translates what people read: the terminal interface, `wa auth` and the
confirmation dialog of the MCP server. What models and scripts read stays in English (tool
descriptions, tool results, errors, `wa help`).

| Code | Language | Catalog |
|---|---|---|
| `en` | English | the source text in the code |
| `es` | Spanish, neutral (tú) | [internal/i18n/es.go](../internal/i18n/es.go) |
| `es-AR` | Spanish, Rioplatense (vos) | [internal/i18n/es_ar.go](../internal/i18n/es_ar.go), on top of `es` |
| `pt` | Portuguese (Brazil) | [internal/i18n/pt.go](../internal/i18n/pt.go) |
| `fr` | French | [internal/i18n/fr.go](../internal/i18n/fr.go) |
| `de` | German | [internal/i18n/de.go](../internal/i18n/de.go) |
| `it` | Italian | [internal/i18n/it.go](../internal/i18n/it.go) |

The Portuguese, French, German and Italian catalogs have not been reviewed
by native speakers yet. Corrections are very welcome.

Only languages whose script renders in a typical Linux console font are
included. Right-to-left scripts need bidirectional text support, which
terminals lack, and wa strips bidi controls from messages for safety.

## How it works

The code is written in English, and the English text is the key (gettext
style):

```go
m.setNote(tr("archived: %d", n), false)          // TUI
prompt := h.tr("Send this WhatsApp message?")    // MCP dialog
var nounPhoto = mediaNoun{i18n.Mark("photo"), i18n.Mark("this photo")} // tables
```

A catalog maps each English text to its translation:

```go
"archived: %d": "archivados: %d",
```

A text missing from a catalog shows in English. A regional variant (`es-AR`)
names a `parent` and only holds what differs from it.

## Fixing a translation

Edit the catalog file and run the tests:

```sh
go test ./internal/i18n ./internal/tui ./internal/mcpserver
```

To see the result, run `wa --lang CODE`. The MCP dialog uses
`wa mcp --lang CODE`.

## Adding a language

1. Copy a catalog, for example `internal/i18n/fr.go`, to `xx.go`. Rename the
   variable, set `name` to the language's own name, and translate `weekdays`
   (Sunday first), `months` (abbreviated) and every message.
2. Register it in `internal/i18n/i18n.go`: a `Lang` constant, an entry in
   `catalogs`, and its place in `Supported()`. For a regional variant also add
   its region to `regional` (as `es-ar` maps to `es-AR`).
3. Run the tests. They fail until the catalog is complete and correct.

A regional variant sets `parent`, reuses the parent's `weekdays` and
`months`, and keeps only the messages that differ.

## Rules the tests enforce

- **Complete.** Every text passed to `tr`, `h.tr` or `i18n.Mark` in the TUI
  and the MCP server has a translation in every language, its own or its
  parent's.
- **No leftovers.** A catalog has no entry the code no longer uses, and a
  variant does not repeat its parent.
- **Same format verbs.** A translation keeps every `%d`, `%s` and `%v` of the
  source. It may reorder them with explicit indexes, as
  `"%[1]s, %[3]s %[2]d"` → `"%[1]s %[2]d %[3]s"` does for dates.
- **Confirmation keys.** The translations of `"y"` (yes) and `"d"` (the
  variant, for example "leave and delete") are single lowercase letters that
  differ from each other, are never `n`, and do not swap the English `y`
  and `d`, which work in every language. Prompts receive these keys as
  arguments (`%[2]s/N`), so a prompt always names the right key.
- **Nothing untranslated reaches the screen.** A literal sentence passed
  straight to the screen without `tr` fails a test.

## Style

- Keep it short: the footer drops hints that do not fit, and long prompts
  are cut at the terminal width.
- Keep key names as they are printed on keyboards (`enter`, `esc`,
  `PgUp`); translate `space`.
- Pick a demonstrative that fits the noun (`"this photo"` → `"esta foto"`)
  and avoid pronouns whose gender depends on a noun filled in later.
- Use the register people expect from an app in that language: `tú` in
  neutral Spanish, `vos` in Rioplatense, `você` in Brazilian Portuguese,
  `du` in German, `vous` in French, `tu` in Italian.
