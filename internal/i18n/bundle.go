// Package i18n holds VitaWatt's translations and locale-aware formatting.
//
// Every language is one JSON file in locales/ named after its tag ("en.json").
// A value is a plain string, or an object keyed by plural category for
// messages that depend on a count. Adding a language needs a new file and
// nothing else.
package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
)

//go:embed locales/*.json
var embedded embed.FS

// Fallback is the language used when a key is missing from the requested one.
const Fallback = "en"

type message struct {
	text   string            // plain message
	plural map[string]string // plural category -> text; nil for plain messages
}

type catalog map[string]message

// Bundle holds every loaded language.
type Bundle struct {
	langs    map[string]catalog
	warnOnce sync.Map
}

var (
	defaultOnce   sync.Once
	defaultBundle *Bundle
	defaultErr    error
)

// Default returns the bundle built from the embedded locales.
func Default() (*Bundle, error) {
	defaultOnce.Do(func() {
		defaultBundle, defaultErr = Load(embedded, "locales")
	})
	return defaultBundle, defaultErr
}

// MustDefault is Default for callers that cannot continue without translations.
func MustDefault() *Bundle {
	b, err := Default()
	if err != nil {
		panic("i18n: embedded locales are invalid: " + err.Error())
	}
	return b
}

// Load reads every *.json file in dir of fsys as one language.
func Load(fsys fs.FS, dir string) (*Bundle, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read locales: %w", err)
	}
	b := &Bundle{langs: map[string]catalog{}}
	for _, e := range entries {
		if e.IsDir() || path.Ext(e.Name()) != ".json" {
			continue
		}
		lang := strings.TrimSuffix(e.Name(), ".json")
		raw, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", e.Name(), err)
		}
		cat, err := parseCatalog(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		b.langs[lang] = cat
	}
	if _, ok := b.langs[Fallback]; !ok {
		return nil, fmt.Errorf("fallback language %q is missing", Fallback)
	}
	return b, nil
}

func parseCatalog(raw []byte) (catalog, error) {
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(raw, &generic); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	cat := make(catalog, len(generic))
	for key, v := range generic {
		var s string
		if err := json.Unmarshal(v, &s); err == nil {
			cat[key] = message{text: s}
			continue
		}
		var forms map[string]string
		if err := json.Unmarshal(v, &forms); err != nil {
			return nil, fmt.Errorf("key %q must be a string or an object of plural forms", key)
		}
		if _, ok := forms["other"]; !ok {
			return nil, fmt.Errorf("key %q: plural messages need an \"other\" form", key)
		}
		cat[key] = message{plural: forms}
	}
	return cat, nil
}

// Languages returns the loaded language tags, sorted.
func (b *Bundle) Languages() []string {
	out := make([]string, 0, len(b.langs))
	for l := range b.langs {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

// Has reports whether lang is loaded.
func (b *Bundle) Has(lang string) bool {
	_, ok := b.langs[lang]
	return ok
}

// Name returns the language's own name, for a language switcher.
func (b *Bundle) Name(lang string) string {
	if m, ok := b.langs[lang]["meta.language_name"]; ok {
		return m.text
	}
	return lang
}

var placeholder = regexp.MustCompile(`\{([a-z0-9_]+)\}`)

// T translates key into lang. params are name/value pairs for {name}
// placeholders. A message with plural forms picks its form from the "count"
// parameter. A key missing from lang falls back to English; a key missing
// everywhere returns "[[key]]" and logs once.
func (b *Bundle) T(lang, key string, params ...any) string {
	msg, ok := b.lookup(lang, key)
	if !ok {
		if _, seen := b.warnOnce.LoadOrStore(key, true); !seen {
			slog.Warn("missing translation", "key", key, "lang", lang)
		}
		return "[[" + key + "]]"
	}
	vals := pairs(params)
	text := msg.text
	if msg.plural != nil {
		text = pickPlural(lang, msg.plural, vals["count"])
	}
	return placeholder.ReplaceAllStringFunc(text, func(m string) string {
		name := m[1 : len(m)-1]
		if v, ok := vals[name]; ok {
			return fmt.Sprint(v)
		}
		return m
	})
}

func (b *Bundle) lookup(lang, key string) (message, bool) {
	if m, ok := b.langs[lang][key]; ok {
		return m, true
	}
	m, ok := b.langs[Fallback][key]
	return m, ok
}

func pairs(params []any) map[string]any {
	out := make(map[string]any, len(params)/2)
	for i := 0; i+1 < len(params); i += 2 {
		if k, ok := params[i].(string); ok {
			out[k] = params[i+1]
		}
	}
	return out
}

// pluralCategory returns the CLDR plural category for n in lang. Only the
// categories VitaWatt's languages use are modeled; a language without a rule
// of its own follows the English one.
func pluralCategory(lang string, n float64) string {
	switch lang {
	case "id":
		return "other"
	default:
		if n == 1 {
			return "one"
		}
		return "other"
	}
}

func pickPlural(lang string, forms map[string]string, count any) string {
	n, _ := toFloat(count)
	if s, ok := forms[pluralCategory(lang, n)]; ok {
		return s
	}
	return forms["other"]
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	}
	return 0, false
}
