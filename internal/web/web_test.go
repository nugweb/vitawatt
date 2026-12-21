package web

import (
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/i18n"
)

func newTestRouter(t *testing.T, dev bool) *Router {
	t.Helper()
	rt, err := NewRouter(Options{Dev: dev, Location: time.UTC, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func newTestHandler(t *testing.T, dev bool) http.Handler {
	t.Helper()
	return newTestRouter(t, dev)
}

func get(t *testing.T, h http.Handler, target string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestStyleguideOnlyInDevMode(t *testing.T) {
	if rec := get(t, newTestHandler(t, false), "/_styleguide"); rec.Code != http.StatusNotFound {
		t.Errorf("production mode: status = %d, want 404", rec.Code)
	}
	if rec := get(t, newTestHandler(t, true), "/_styleguide"); rec.Code != http.StatusOK {
		t.Errorf("dev mode: status = %d, want 200", rec.Code)
	}
}

func TestStyleguideShowsEveryComponentAndState(t *testing.T) {
	body := get(t, newTestHandler(t, true), "/_styleguide").Body.String()
	wants := []string{
		"stat--solar", "stat--battery", "stat--grid", "stat--load",
		"pill--ok", "pill--info", "pill--warn", "pill--danger", "pill--solar", "pill--battery", "pill--grid", "pill--load",
		"btn--primary", "btn--danger", "btn--icon", "disabled",
		`aria-invalid="true"`, "field__error", "field__hint",
		"table-wrap", "banner--demo", "banner--warn", "banner--danger",
		"skeleton", `aria-busy="true"`, "state--error", "class=\"state\"",
		"<dialog", "popover", "sg-chip--solar-fill",
	}
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("styleguide is missing %q", w)
		}
	}
}

func TestLanguageFollowsCookieAndShowsTranslatedChrome(t *testing.T) {
	h := newTestHandler(t, true)
	id := get(t, h, "/_styleguide", &http.Cookie{Name: "vw_lang", Value: "id"}).Body.String()
	if !strings.Contains(id, `<html lang="id"`) || !strings.Contains(id, "Lewati ke konten") || !strings.Contains(id, "Mode demo.") {
		t.Error("Indonesian page should be in Indonesian")
	}
	if !strings.Contains(id, "1.240") && !strings.Contains(id, "12,3 kWh") {
		t.Error("Indonesian numbers should use the local format")
	}
	en := get(t, h, "/_styleguide", &http.Cookie{Name: "vw_lang", Value: "en"}).Body.String()
	if !strings.Contains(en, `<html lang="en"`) || !strings.Contains(en, "Skip to content") || !strings.Contains(en, "Demo mode.") {
		t.Error("English page should be in English")
	}
	if !strings.Contains(en, "12.3 kWh") {
		t.Error("English energy should use a dot decimal")
	}
}

func TestAcceptLanguageIsUsedWithoutCookie(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/_styleguide", nil)
	req.Header.Set("Accept-Language", "id-ID,id;q=0.9,en;q=0.5")
	rec := httptest.NewRecorder()
	newTestHandler(t, true).ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `<html lang="id"`) {
		t.Error("Accept-Language should select Indonesian")
	}
}

func TestThemeCookieSetsAttributeAndPressedState(t *testing.T) {
	h := newTestHandler(t, true)
	dark := get(t, h, "/_styleguide", &http.Cookie{Name: "vw_theme", Value: "dark"}).Body.String()
	if !strings.Contains(dark, `data-theme="dark"`) {
		t.Error("dark cookie should set data-theme=dark on <html>")
	}
	if !regexp.MustCompile(`data-set-theme="dark" aria-pressed="true"`).MatchString(dark) {
		t.Error("the dark button should be marked pressed")
	}
	system := get(t, h, "/_styleguide").Body.String()
	if strings.Contains(system, "data-theme=") && regexp.MustCompile(`<html[^>]*data-theme`).MatchString(system) {
		t.Error("no cookie means the system setting: <html> must not carry data-theme")
	}
	if !regexp.MustCompile(`data-set-theme="system" aria-pressed="true"`).MatchString(system) {
		t.Error("the system button should be marked pressed by default")
	}
	junk := get(t, h, "/_styleguide", &http.Cookie{Name: "vw_theme", Value: `"><script>`}).Body.String()
	if strings.Contains(junk, "<script>") || regexp.MustCompile(`<html[^>]*data-theme`).MatchString(junk) {
		t.Error("an invalid theme cookie must be ignored")
	}
}

var (
	assetRef  = regexp.MustCompile(`(?:href|src)="(/static/[^"]+)"`)
	cssURLRef = regexp.MustCompile(`url\("([^"]+)"\)`)
)

func TestEveryReferencedAssetIsServed(t *testing.T) {
	h := newTestHandler(t, true)
	page := get(t, h, "/_styleguide").Body.String()
	refs := map[string]bool{}
	for _, m := range assetRef.FindAllStringSubmatch(page, -1) {
		refs[strings.ReplaceAll(m[1], "&amp;", "&")] = true
	}
	// <use href> points into the sprite.
	for _, m := range regexp.MustCompile(`<use href="(/static/[^"#]+)`).FindAllStringSubmatch(page, -1) {
		refs[m[1]] = true
	}
	// Fonts referenced from CSS resolve relative to the CSS file.
	for _, css := range []string{"css/base.css"} {
		for _, m := range cssURLRef.FindAllStringSubmatch(readAsset(t, css), -1) {
			refs["/static/"+path.Join(path.Dir(css), m[1])] = true
		}
	}
	if len(refs) < 8 {
		t.Fatalf("expected several asset references, found %d", len(refs))
	}
	for ref := range refs {
		rec := get(t, h, ref)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", ref, rec.Code)
		}
	}
}

func TestAssetCachingAndNoDirectoryListing(t *testing.T) {
	h := newTestHandler(t, false)
	a, err := NewAssets()
	if err != nil {
		t.Fatal(err)
	}
	u := a.URL("css/app.css")
	if !regexp.MustCompile(`^/static/css/app\.css\?v=[0-9a-f]{10}$`).MatchString(u) {
		t.Fatalf("URL = %q", u)
	}
	if cc := get(t, h, u).Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("versioned asset Cache-Control = %q, want immutable", cc)
	}
	if cc := get(t, h, "/static/css/app.css").Header().Get("Cache-Control"); strings.Contains(cc, "immutable") {
		t.Errorf("unversioned asset must not be immutable, got %q", cc)
	}
	for _, dir := range []string{"/static/", "/static/css/", "/static/fonts/"} {
		if rec := get(t, h, dir); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 (no directory listing)", dir, rec.Code)
		}
	}
	if !strings.Contains(a.URL("nope.css"), "missing") {
		t.Error("unknown assets should produce a visibly broken URL")
	}
}

func TestNoExternalRequests(t *testing.T) {
	page := get(t, newTestHandler(t, true), "/_styleguide").Body.String()
	external := regexp.MustCompile(`(?i)(?:href|src|action|poster|srcset)\s*=\s*["']?\s*(?:https?:)?//`)
	if m := external.FindString(page); m != "" {
		t.Errorf("page references an external host: %q", m)
	}
	for _, name := range []string{"css/tokens.css", "css/base.css", "css/components.css", "css/app.css", "css/chart.css", "js/ui.js", "js/chart.js"} {
		src := cssComment.ReplaceAllString(readAsset(t, name), "")
		if regexp.MustCompile(`https?://|@import`).MatchString(src) {
			t.Errorf("%s makes or allows an external request", name)
		}
	}
	// The sprite may declare the SVG namespace but must not load anything.
	sprite := readAsset(t, "icons/sprite.svg")
	if strings.Contains(sprite, "href=") || strings.Contains(sprite, "<image") {
		t.Error("the icon sprite must not reference other files")
	}
}

// emoji covers the pictograph blocks; plain symbols like × and ° are fine.
var emoji = regexp.MustCompile("[\U0001F000-\U0001FAFF☀-➿⬀-⯿️]")

func TestNoEmojiInTemplatesOrCopy(t *testing.T) {
	err := fs.WalkDir(templateFiles, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(templateFiles, p)
		if err != nil {
			return err
		}
		if m := emoji.FindString(string(b)); m != "" {
			t.Errorf("%s contains the emoji %q; use an icon", p, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	b := i18n.MustDefault()
	for _, lang := range b.Languages() {
		for _, key := range []string{"banner.demo", "banner.stale", "banner.disconnected", "banner.insecure", "glossary.term.watt.meaning"} {
			if emoji.MatchString(b.T(lang, key, "age", "1", "device", "x")) {
				t.Errorf("%s/%s contains an emoji", lang, key)
			}
			if strings.ContainsRune(b.T(lang, key, "age", "1", "device", "x"), '—') {
				t.Errorf("%s/%s contains an em dash", lang, key)
			}
		}
	}
}

func TestEveryIconUsedExistsInTheSprite(t *testing.T) {
	sprite := readAsset(t, "icons/sprite.svg")
	have := map[string]bool{}
	for _, m := range regexp.MustCompile(`<symbol id="([a-z0-9-]+)"`).FindAllStringSubmatch(sprite, -1) {
		have[m[1]] = true
	}
	used := map[string]bool{}
	scan := func(src string) {
		for _, m := range regexp.MustCompile(`icon "([a-z0-9-]+)"`).FindAllStringSubmatch(src, -1) {
			used[m[1]] = true
		}
		for _, m := range regexp.MustCompile(`Icon:\s*"([a-z0-9-]+)"`).FindAllStringSubmatch(src, -1) {
			used[m[1]] = true
		}
	}
	_ = fs.WalkDir(templateFiles, "templates", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := fs.ReadFile(templateFiles, p)
			scan(string(b))
		}
		return nil
	})
	for _, f := range []string{"render.go", "styleguide.go"} {
		b, err := readSource(f)
		if err != nil {
			t.Fatal(err)
		}
		scan(b)
	}
	if len(used) < 10 {
		t.Fatalf("found only %d icons in use; the scan is broken", len(used))
	}
	for name := range used {
		if !have[name] {
			t.Errorf("icon %q is used but missing from the sprite", name)
		}
	}
}

func TestLayoutLandmarksAndAccessibleNames(t *testing.T) {
	page := get(t, newTestHandler(t, true), "/_styleguide").Body.String()

	if n := strings.Count(page, "<h1"); n != 1 {
		t.Errorf("page has %d <h1>, want exactly 1", n)
	}
	for _, want := range []string{`<main id="main"`, `class="skip-link" href="#main"`, `<nav class="nav" aria-label="`, `<meta name="viewport"`, `<header class="topbar">`} {
		if !strings.Contains(page, want) {
			t.Errorf("layout is missing %q", want)
		}
	}
	if strings.Index(page, "skip-link") > strings.Index(page, `class="topbar"`) {
		t.Error("the skip link must come before the navigation")
	}

	// Every button needs a name: visible text, an aria-label, or screen-reader text.
	for _, m := range regexp.MustCompile(`(?s)<button\b([^>]*)>(.*?)</button>`).FindAllStringSubmatch(page, -1) {
		attrs, inner := m[1], m[2]
		text := strings.TrimSpace(regexp.MustCompile(`(?s)<svg.*?</svg>|<[^>]+>`).ReplaceAllString(inner, ""))
		if text == "" && !strings.Contains(attrs, "aria-label=") {
			t.Errorf("button without an accessible name: <button%s>", attrs)
		}
	}
	// Every field has a label and, when it has hints or errors, a description.
	for _, m := range regexp.MustCompile(`<input[^>]*\sid="([^"]+)"`).FindAllStringSubmatch(page, -1) {
		if !strings.Contains(page, `for="`+m[1]+`"`) {
			t.Errorf("input %q has no <label>", m[1])
		}
	}
	// Decorative icons are hidden from assistive technology.
	if strings.Contains(page, `<svg class="icon"`) && !strings.Contains(page, `aria-hidden="true" focusable="false"`) {
		t.Error("icons must be aria-hidden")
	}
	// Errors are announced.
	if !strings.Contains(page, `role="alert"`) {
		t.Error("error states and danger banners need role=alert")
	}
}

func TestIconHelperRejectsBadNames(t *testing.T) {
	a, err := NewAssets()
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRenderer(a, i18n.MustDefault(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	icon := r.funcs()["icon"].(func(string, ...string) (templateHTML, error))
	if _, err := icon(`x"><script>`); err == nil {
		t.Error("an icon name containing markup must be rejected")
	}
	if _, err := icon("sun", `bad class`); err == nil {
		t.Error("an icon class containing a space must be rejected")
	}
	if h, err := icon("sun", "stat__icon"); err != nil || !strings.Contains(string(h), `#sun"`) {
		t.Errorf("icon = %q, %v", h, err)
	}
}

func TestBannerConstructorsSpeakBothLanguages(t *testing.T) {
	b := i18n.MustDefault()
	en, id := b.For("en", time.UTC), b.For("id", time.UTC)
	if got := StaleBanner(en, 26*time.Minute).Text; got != "The data is 26 minutes old. The device may have stopped sending." {
		t.Errorf("en stale = %q", got)
	}
	if got := StaleBanner(id, 26*time.Minute).Text; got != "Data sudah 26 menit tidak diperbarui. Perangkat mungkin berhenti mengirim." {
		t.Errorf("id stale = %q", got)
	}
	if got := DisconnectedBanner(id, "Baterai").Text; got != "Baterai tidak terhubung." {
		t.Errorf("id disconnected = %q", got)
	}
	if !strings.Contains(url.QueryEscape(InsecureBanner(en).Kind), "danger") {
		t.Error("the insecure banner must be a danger banner")
	}
}

func TestQueryOverridesWorkOnlyInDevMode(t *testing.T) {
	dev := get(t, newTestHandler(t, true), "/_styleguide?lang=id&theme=dark").Body.String()
	if !strings.Contains(dev, `<html lang="id" data-theme="dark"`) {
		t.Error("dev mode should honor ?lang and ?theme")
	}
	// The override exists only on the dev style guide; other handlers built on
	// NewPage in production mode must never read the query string.
	a, err := NewAssets()
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRenderer(a, i18n.MustDefault(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?lang=id&theme=dark", nil)
	p := r.NewPage(req, time.UTC, "")
	if p.L.Lang != "en" || p.Theme != "" {
		t.Errorf("production NewPage must ignore the query string, got lang=%s theme=%q", p.L.Lang, p.Theme)
	}
}
