package web

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/chart"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/store"
	"github.com/nugweb/vitawatt/internal/web/middleware"
)

//go:embed templates
var templateFiles embed.FS

// Banner is a message shown above the page content.
type Banner struct {
	Kind string // "info", "demo", "warn" or "danger"
	Icon string
	Text string // already translated
}

// PageUser is the small identity block shown in the account menu.
type PageUser struct {
	DisplayName string
	RoleLabel   string
}

// Page is everything the layout needs to render one page.
type Page struct {
	Title     string // already translated
	L         i18n.Localizer
	Theme     string // "light", "dark" or "" for the system setting
	Nav       Nav
	User      *PageUser // set on signed-in pages; nil on login, setup and reset
	Current   string
	Banners   []Banner
	CSRF      string
	Scripts   []string
	Data      any
	MainClass string
}

func newPageUser(l i18n.Localizer, u auth.User) *PageUser {
	name := u.DisplayName
	if name == "" {
		name = u.Username
	}
	roleKey := "auth.account.role_viewer"
	if u.IsAdmin() {
		roleKey = "auth.account.role_admin"
	}
	return &PageUser{DisplayName: name, RoleLabel: l.T(roleKey)}
}

// Renderer renders pages from embedded templates.
type Renderer struct {
	assets *Assets
	bundle *i18n.Bundle
	pages  map[string]*template.Template
	log    *slog.Logger

	// AllowQueryOverrides lets ?lang= and ?theme= pick the language and theme.
	// It is for development and screenshots only: production reads cookies.
	AllowQueryOverrides bool

	// InstanceLocation returns the instance time zone saved by setup. Nil
	// falls back to the location passed by the caller (VITAWATT_TZ).
	InstanceLocation func() *time.Location
}

// NewRenderer parses every page template against the shared layout and
// component set, so template mistakes surface at startup, not on first visit.
func NewRenderer(assets *Assets, bundle *i18n.Bundle, log *slog.Logger) (*Renderer, error) {
	r := &Renderer{assets: assets, bundle: bundle, pages: map[string]*template.Template{}, log: log}
	entries, err := templateFiles.ReadDir("templates/pages")
	if err != nil {
		return nil, fmt.Errorf("read page templates: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if len(name) < 6 || name[len(name)-5:] != ".html" {
			continue
		}
		page := name[:len(name)-5]
		t, err := template.New("layout").Funcs(r.funcs()).ParseFS(templateFiles,
			"templates/layout.html", "templates/components.html", "templates/settings_telegram.html", "templates/settings_tokens.html", "templates/pages/"+name)
		if err != nil {
			return nil, fmt.Errorf("parse template %s: %w", name, err)
		}
		r.pages[page] = t
	}
	return r, nil
}

var (
	iconName  = regexp.MustCompile(`^[a-z0-9-]+$`)
	iconClass = regexp.MustCompile(`^[a-z0-9_-]+$`)
)

func (r *Renderer) funcs() template.FuncMap {
	return template.FuncMap{
		"asset": r.assets.URL,
		// icon renders an inline reference to the SVG sprite. The name is
		// validated, so the returned HTML is safe by construction.
		"icon": func(name string, class ...string) (template.HTML, error) {
			if !iconName.MatchString(name) {
				return "", fmt.Errorf("invalid icon name %q", name)
			}
			cls := "icon"
			for _, c := range class {
				if !iconClass.MatchString(c) {
					return "", fmt.Errorf("invalid icon class %q", c)
				}
				cls += " " + c
			}
			href := template.HTMLEscapeString(r.assets.URL("icons/sprite.svg"))
			markup := `<svg class="` + cls + `" aria-hidden="true" focusable="false"><use href="` + href + `#` + name + `"></use></svg>`
			return template.HTML(markup), nil //nolint:gosec // name and classes are validated above, href is escaped
		},
		"flowClass": flowClasses,
		// eventMarker draws the same shape as the chart marker for legends and
		// event lists. chart.MarkerIcon sanitizes its class names.
		"eventMarker": func(shape, class string) template.HTML {
			return template.HTML(chart.MarkerIcon(shape, class)) //nolint:gosec // shape and class are sanitized, markup is fixed
		},
		"dict": func(kv ...any) (map[string]any, error) {
			if len(kv)%2 != 0 {
				return nil, fmt.Errorf("dict needs an even number of arguments")
			}
			m := make(map[string]any, len(kv)/2)
			for i := 0; i < len(kv); i += 2 {
				k, ok := kv[i].(string)
				if !ok {
					return nil, fmt.Errorf("dict key %v is not a string", kv[i])
				}
				m[k] = kv[i+1]
			}
			return m, nil
		},
	}
}

// Render writes the named page. The body is rendered to memory first so a
// template error produces a clean 500 instead of a half-written page.
func (r *Renderer) Render(w http.ResponseWriter, status int, page string, p *Page) {
	t, ok := r.pages[page]
	if !ok {
		r.log.Error("unknown page template", "page", page)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", p); err != nil {
		r.log.Error("render page", "page", page, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// Request preferences. Handlers add account-level preferences on top of these.
const (
	langCookie  = "vw_lang"
	themeCookie = "vw_theme"
)

type pagePrefsKey struct{}

type pagePrefs struct {
	language string
	timezone string
}

func withPagePrefs(req *http.Request, language, timezone string) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), pagePrefsKey{}, pagePrefs{language: language, timezone: timezone}))
}

func pagePrefsFrom(req *http.Request) pagePrefs {
	p, _ := req.Context().Value(pagePrefsKey{}).(pagePrefs)
	return p
}

// NewPage builds a Page for r. Language order is account, cookie, browser,
// then English; the page time zone is the account's, then the instance's
// saved zone, then loc. The theme comes from its cookie.
func (r *Renderer) NewPage(req *http.Request, loc *time.Location, titleKey string) *Page {
	cookie := ""
	if c, err := req.Cookie(langCookie); err == nil {
		cookie = c.Value
	}
	if q := req.URL.Query().Get("lang"); r.AllowQueryOverrides && q != "" {
		cookie = q
	}
	prefs := pagePrefsFrom(req)
	lang := i18n.Pick(r.bundle.Languages(), i18n.Fallback, prefs.language, cookie, req.Header.Get("Accept-Language"))
	pageLoc := loc
	if r.InstanceLocation != nil {
		if l := r.InstanceLocation(); l != nil {
			pageLoc = l
		}
	}
	if prefs.timezone != "" {
		if l, err := time.LoadLocation(prefs.timezone); err == nil {
			pageLoc = l
		}
	}
	l := r.bundle.For(lang, pageLoc)

	theme := ""
	if c, err := req.Cookie(themeCookie); err == nil && (c.Value == "light" || c.Value == "dark") {
		theme = c.Value
	}
	if q := req.URL.Query().Get("theme"); r.AllowQueryOverrides && (q == "light" || q == "dark") {
		theme = q
	}
	p := &Page{L: l, Theme: theme, CSRF: middleware.Token(req)}
	if id := currentRouteIdentity(req); id.ok && id.user.ID > 0 {
		p.User = newPageUser(l, id.user)
	}
	if titleKey != "" {
		p.Title = l.T(titleKey)
	}
	return p
}

// DemoBanner tells the reader the data is simulated.
func DemoBanner(l i18n.Localizer) Banner {
	return Banner{Kind: "demo", Icon: "info", Text: l.T("banner.demo")}
}

// StaleBanner says how old the newest data is.
func StaleBanner(l i18n.Localizer, age time.Duration) Banner {
	return Banner{Kind: "warn", Icon: "clock", Text: l.T("banner.stale", "age", l.Duration(age))}
}

// DisconnectedBanner says a device is not connected.
func DisconnectedBanner(l i18n.Localizer, device string) Banner {
	return Banner{Kind: "warn", Icon: "plug-zap", Text: l.T("banner.disconnected", "device", device)}
}

// InsecureBanner warns that the page is served without HTTPS.
func InsecureBanner(l i18n.Localizer) Banner {
	return Banner{Kind: "danger", Icon: "triangle-alert", Text: l.T("banner.insecure")}
}

// locationFor returns the time zone a page handler should use for the request:
// the account's zone, then the instance zone saved at setup, then VITAWATT_TZ.
func (w *Web) locationFor(r *http.Request) *time.Location {
	prefs := pagePrefsFrom(r)
	if prefs.timezone != "" {
		if l, err := time.LoadLocation(prefs.timezone); err == nil {
			return l
		}
	}
	var db *store.DB
	if w.auth != nil {
		db = w.auth.DB()
	}
	return w.instanceLocationFor(r.Context(), db)
}
