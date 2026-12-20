package i18n

import (
	"strings"
	"testing"
	"testing/fstest"
)

func testBundle(t *testing.T, files map[string]string) *Bundle {
	t.Helper()
	fsys := fstest.MapFS{}
	for name, body := range files {
		fsys["locales/"+name] = &fstest.MapFile{Data: []byte(body)}
	}
	b, err := Load(fsys, "locales")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestInterpolationAndFallback(t *testing.T) {
	b := testBundle(t, map[string]string{
		"en.json": `{"hello": "Hello {name}!", "only_en": "English only"}`,
		"id.json": `{"hello": "Halo {name}!"}`,
	})
	if got := b.T("id", "hello", "name", "Rina"); got != "Halo Rina!" {
		t.Errorf("id hello = %q", got)
	}
	if got := b.T("en", "hello", "name", "Rina"); got != "Hello Rina!" {
		t.Errorf("en hello = %q", got)
	}
	if got := b.T("id", "only_en"); got != "English only" {
		t.Errorf("missing id key should fall back to English, got %q", got)
	}
	if got := b.T("xx", "hello", "name", "A"); got != "Hello A!" {
		t.Errorf("unknown language should fall back to English, got %q", got)
	}
	if got := b.T("en", "hello"); got != "Hello {name}!" {
		t.Errorf("a missing parameter should leave the placeholder visible, got %q", got)
	}
}

func TestMissingKeyIsMarkedNotFatal(t *testing.T) {
	b := testBundle(t, map[string]string{"en.json": `{"a": "A"}`})
	if got := b.T("en", "nope.nothing"); got != "[[nope.nothing]]" {
		t.Errorf("got %q", got)
	}
}

func TestPlurals(t *testing.T) {
	b := testBundle(t, map[string]string{
		"en.json": `{"items": {"one": "{count} item", "other": "{count} items"}}`,
		"id.json": `{"items": {"other": "{count} barang"}}`,
	})
	cases := []struct {
		lang  string
		count int
		want  string
	}{
		{"en", 0, "0 items"},
		{"en", 1, "1 item"},
		{"en", 5, "5 items"},
		{"id", 0, "0 barang"},
		{"id", 1, "1 barang"},
		{"id", 5, "5 barang"},
	}
	for _, c := range cases {
		if got := b.T(c.lang, "items", "count", c.count); got != c.want {
			t.Errorf("%s count=%d: got %q, want %q", c.lang, c.count, got, c.want)
		}
	}
}

func TestAddingALanguageNeedsOnlyAFile(t *testing.T) {
	b := testBundle(t, map[string]string{
		"en.json": `{"meta.language_name": "English", "greet": "Hi"}`,
		"de.json": `{"meta.language_name": "Deutsch", "greet": "Hallo"}`,
	})
	if got := b.Languages(); len(got) != 2 || got[0] != "de" || got[1] != "en" {
		t.Errorf("languages = %v", got)
	}
	if got := b.T("de", "greet"); got != "Hallo" {
		t.Errorf("got %q", got)
	}
	if got := b.Name("de"); got != "Deutsch" {
		t.Errorf("name = %q", got)
	}
}

func TestLoadRejectsBadCatalogs(t *testing.T) {
	cases := map[string]map[string]string{
		"no fallback":       {"id.json": `{"a":"b"}`},
		"invalid json":      {"en.json": `{`},
		"plural no other":   {"en.json": `{"a": {"one": "x"}}`},
		"value wrong shape": {"en.json": `{"a": 3}`},
	}
	for name, files := range cases {
		fsys := fstest.MapFS{}
		for n, body := range files {
			fsys["locales/"+n] = &fstest.MapFile{Data: []byte(body)}
		}
		if _, err := Load(fsys, "locales"); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestEmbeddedBundleLoads(t *testing.T) {
	b, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if !b.Has("en") || !b.Has("id") {
		t.Fatalf("languages = %v", b.Languages())
	}
	l := b.For("id", nil)
	name, meaning := l.Term("energy")
	if !strings.Contains(name, "kWh") || !strings.Contains(meaning, "tagihan") {
		t.Errorf("energy term = %q / %q", name, meaning)
	}
	if got := b.For("zz", nil).Lang; got != "en" {
		t.Errorf("unknown language resolved to %q", got)
	}
}
