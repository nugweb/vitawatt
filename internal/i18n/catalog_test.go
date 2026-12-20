package i18n

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// These tests guard translation quality: every language has every key, the
// placeholders agree, no key is dead, and every key the code asks for exists.

func TestEveryLanguageHasEveryKey(t *testing.T) {
	b := MustDefault()
	en := b.langs[Fallback]
	for _, lang := range b.Languages() {
		if lang == Fallback {
			continue
		}
		for key := range en {
			if _, ok := b.langs[lang][key]; !ok {
				t.Errorf("%s is missing key %q", lang, key)
			}
		}
		for key := range b.langs[lang] {
			if _, ok := en[key]; !ok {
				t.Errorf("%s has key %q that English does not", lang, key)
			}
		}
	}
}

func TestPlaceholdersAgreeAcrossLanguages(t *testing.T) {
	b := MustDefault()
	en := b.langs[Fallback]
	for _, lang := range b.Languages() {
		if lang == Fallback {
			continue
		}
		for key, enMsg := range en {
			msg, ok := b.langs[lang][key]
			if !ok {
				continue // reported by TestEveryLanguageHasEveryKey
			}
			if (enMsg.plural != nil) != (msg.plural != nil) {
				t.Errorf("%s/%s: plural shape differs from English", lang, key)
				continue
			}
			want, got := placeholdersOf(enMsg), placeholdersOf(msg)
			if strings.Join(want, ",") != strings.Join(got, ",") {
				t.Errorf("%s/%s: placeholders %v differ from English %v", lang, key, got, want)
			}
		}
	}
}

func placeholdersOf(m message) []string {
	set := map[string]bool{}
	texts := []string{m.text}
	for _, s := range m.plural {
		texts = append(texts, s)
	}
	for _, s := range texts {
		for _, p := range placeholder.FindAllStringSubmatch(s, -1) {
			set[p[1]] = true
		}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func TestNoUnusedKeysAndNoUnknownKeys(t *testing.T) {
	root := moduleRoot(t)
	sources := readSources(t, root)
	prefixes := dynamicPrefixes(t)
	b := MustDefault()
	en := b.langs[Fallback]

	for key := range en {
		if hasAnyPrefix(key, prefixes) {
			continue
		}
		if !strings.Contains(sources, `"`+key+`"`) {
			t.Errorf("key %q is not used by any code or template; remove it or add its prefix to dynamic_prefixes.txt", key)
		}
	}

	call := regexp.MustCompile(`\.T\(\s*"([a-z][a-z0-9_.]*)"|\.T\s+"([a-z][a-z0-9_.]*)"|\bT\(\s*[A-Za-z.]+\s*,\s*"([a-z][a-z0-9_.]*)"`)
	for _, m := range call.FindAllStringSubmatch(sources, -1) {
		key := m[1] + m[2] + m[3]
		if strings.HasSuffix(key, ".") {
			// A prefix completed at run time must be declared as dynamic.
			if !hasAnyPrefix(key, prefixes) {
				t.Errorf("code builds keys from prefix %q; declare it in dynamic_prefixes.txt", key)
			}
			continue
		}
		if _, ok := en[key]; !ok {
			t.Errorf("code asks for key %q which is missing from the catalog", key)
		}
	}
}

func hasAnyPrefix(key string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

func dynamicPrefixes(t *testing.T) []string {
	t.Helper()
	f, err := os.Open("dynamic_prefixes.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

// readSources concatenates non-test Go files and HTML templates under cmd/ and
// internal/, with whole-line Go comments removed so examples in docs do not count.
func readSources(t *testing.T, root string) string {
	t.Helper()
	var sb strings.Builder
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			name := d.Name()
			isGo := strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
			if !isGo && !strings.HasSuffix(name, ".html") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, line := range strings.Split(string(raw), "\n") {
				if isGo && strings.HasPrefix(strings.TrimSpace(line), "//") {
					continue
				}
				sb.WriteString(line)
				sb.WriteByte('\n')
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return sb.String()
}
