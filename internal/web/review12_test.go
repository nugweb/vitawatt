package web

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/i18n"
)

func newReview12Harness(t *testing.T) (*webHarness, auth.User, auth.User, *http.Cookie, *http.Cookie) {
	t.Helper()
	h := newTask11Harness(t, true, demoHome(), nil)
	admin := h.setupAdmin()
	viewer, err := h.svc.CreateUser(context.Background(), admin, auth.NewUserInput{
		Username: "reviewviewer", DisplayName: "Review Viewer", Password: "review viewer passphrase",
		Role: auth.RoleViewer, Language: "en", Timezone: "UTC",
	}, time.Now(), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return h, admin, viewer, h.loginCookie("admin", "correct horse battery"),
		h.loginCookie("reviewviewer", "review viewer passphrase")
}

func TestReview12LanguageSelectOnlyOnAccountlessPages(t *testing.T) {
	h, _, _, adminCookie, viewerCookie := newReview12Harness(t)
	authenticated := []struct {
		target string
		cookie *http.Cookie
	}{
		{"/", adminCookie}, {"/history", adminCookie}, {"/battery", adminCookie},
		{"/events", adminCookie}, {"/inverter", adminCookie}, {"/learn", adminCookie},
		{"/export", adminCookie}, {"/account", adminCookie}, {"/settings", adminCookie},
		{"/wizard", adminCookie},
		{"/", viewerCookie}, {"/history", viewerCookie}, {"/battery", viewerCookie},
		{"/events", viewerCookie}, {"/inverter", viewerCookie}, {"/learn", viewerCookie},
		{"/export", viewerCookie}, {"/account", viewerCookie},
	}
	for _, tc := range authenticated {
		target, cookie := tc.target, tc.cookie
		rec := h.request(http.MethodGet, "http://example.test"+target, nil, cookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", target, rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, `data-set-lang`) || strings.Contains(body, `id="lang-select"`) {
			t.Errorf("authenticated page %s still has the language select in the top bar", target)
		}
		if !strings.Contains(body, `data-user-menu`) {
			t.Errorf("authenticated page %s has no user menu", target)
		}
		if regexp.MustCompile(`(?i)(?:href|src|action)\s*=\s*["']?\s*(?:https?:)?//`).MatchString(body) {
			t.Errorf("authenticated page %s references an external host", target)
		}
	}

	// Login, setup and reset have no account preference, so the compact
	// language select stays in their top bar.
	anon := newAuthHarness(t, auth.Options{})
	setup := anon.request(http.MethodGet, "http://example.test/setup", nil).Body.String()
	reset := anon.request(http.MethodGet, "http://example.test/reset", nil).Body.String()
	anon.setupAdmin()
	login := anon.request(http.MethodGet, "http://example.test/login", nil).Body.String()
	for name, body := range map[string]string{"setup": setup, "reset": reset, "login": login} {
		if !regexp.MustCompile(`<select[^>]*id="lang-select"[^>]*data-set-lang`).MatchString(body) {
			t.Errorf("%s is missing the compact language select", name)
		}
		if !strings.Contains(body, `class="topbar__theme"`) || !strings.Contains(body, `data-set-theme="light"`) {
			t.Errorf("%s is missing the top bar theme control", name)
		}
		if strings.Contains(body, `data-user-menu`) {
			t.Errorf("%s must not show an account menu", name)
		}
	}
}

func TestReview12ThemeControlInSidebarAndMoreMenu(t *testing.T) {
	h, _, _, adminCookie, viewerCookie := newReview12Harness(t)
	for name, cookie := range map[string]*http.Cookie{"admin": adminCookie, "viewer": viewerCookie} {
		body := h.request(http.MethodGet, "http://example.test/", nil, cookie).Body.String()
		nav := regexp.MustCompile(`(?s)<nav class="nav"[^>]*>(.*?)</nav>`).FindStringSubmatch(body)
		if nav == nil {
			t.Fatalf("%s: no nav", name)
		}
		navHTML := nav[1]
		desktopList := strings.Index(navHTML, `class="nav__list nav__list--desktop"`)
		sidebarTheme := strings.Index(navHTML, `class="nav__theme"`)
		if desktopList < 0 || sidebarTheme < 0 || sidebarTheme < desktopList {
			t.Errorf("%s: desktop sidebar must show the theme control after the nav list", name)
		}
		if !strings.Contains(navHTML[sidebarTheme:], `data-set-theme="light"`) ||
			!strings.Contains(navHTML[sidebarTheme:], `data-set-theme="dark"`) ||
			!strings.Contains(navHTML[sidebarTheme:], `data-set-theme="system"`) {
			t.Errorf("%s: sidebar theme control is missing one of the three choices", name)
		}

		more := regexp.MustCompile(`(?s)<ul class="nav-more__menu">(.*?)</ul>`).FindStringSubmatch(body)
		if more == nil {
			t.Fatalf("%s: no More menu", name)
		}
		moreHTML := more[1]
		account := strings.Index(moreHTML, `href="/account"`)
		theme := strings.Index(moreHTML, `class="nav-more__theme"`)
		if account < 0 || theme < 0 || theme < account {
			t.Errorf("%s: More menu must list the theme control after My account", name)
		}
		if !strings.Contains(moreHTML[theme:], `data-set-theme="dark"`) {
			t.Errorf("%s: More menu theme control has no buttons", name)
		}
		if name == "viewer" && strings.Contains(moreHTML, `href="/settings"`) {
			t.Error("viewer More menu must not link to admin settings")
		}
	}

	appCSS := readAsset(t, "css/app.css")
	if !regexp.MustCompile(`(?s)@media \(min-width: 56rem\)\s*\{.*?\.nav\s*\{[^}]*flex-direction:\s*column`).MatchString(appCSS) {
		t.Error("desktop sidebar must be a flex column")
	}
	if !regexp.MustCompile(`(?s)\.nav__theme\s*\{[^}]*margin-top:\s*auto`).MatchString(appCSS) {
		t.Error("desktop sidebar theme control must be pushed to the bottom with margin-top: auto")
	}
	if !regexp.MustCompile(`(?s)\.nav\s*\{[^}]*height:\s*calc\(100dvh - var\(--topbar-h\)\)`).MatchString(appCSS) {
		t.Error("desktop sidebar must be viewport tall below the top bar")
	}
	if !regexp.MustCompile(`(?s)\.nav-more__theme\s*\{`).MatchString(appCSS) {
		t.Error("mobile More menu needs a theme control block")
	}
}

func TestReview12UserMenuMarkupCSRFAndLanguages(t *testing.T) {
	h, _, viewer, _, viewerCookie := newReview12Harness(t)
	body := h.request(http.MethodGet, "http://example.test/", nil, viewerCookie).Body.String()
	menu := regexp.MustCompile(`(?s)<details class="user-menu"[^>]*data-user-menu>(.*?)</details>`).FindStringSubmatch(body)
	if menu == nil {
		t.Fatal("user menu is missing")
	}
	menuHTML := menu[1]
	for _, want := range []string{
		`<summary class="btn btn--icon user-menu__trigger" aria-label="Account menu"`,
		`<span class="user-menu__name">Review Viewer</span>`,
		`<span class="user-menu__role">Viewer</span>`,
		`href="/account"`,
		`form class="user-menu__form" method="post" action="/logout"`,
		`type="submit"`,
		`Sign out`,
	} {
		if !strings.Contains(menuHTML, want) {
			t.Errorf("user menu is missing %q", want)
		}
	}
	if regexp.MustCompile(`<a[^>]*href="/logout"`).MatchString(body) {
		t.Error("logout must be a POST form, not a GET link")
	}
	csrf := regexp.MustCompile(`<input type="hidden" name="csrf_token" value="([^"]+)"`).FindStringSubmatch(menuHTML)
	if len(csrf) < 2 || csrf[1] == "" {
		t.Error("logout form must carry a non-empty CSRF token")
	}
	metaToken := regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`).FindStringSubmatch(body)
	if len(metaToken) < 2 || len(csrf) < 2 || csrf[1] != metaToken[1] {
		t.Error("logout form CSRF token must match the page session token")
	}
	identity := regexp.MustCompile(`(?s)<div class="user-menu__identity">(.*?)</div>`).FindStringSubmatch(menuHTML)
	if identity == nil || strings.Contains(identity[1], "<a") {
		t.Error("display name and role must be plain text, not a link")
	}
	if strings.Contains(menuHTML, `href="/settings"`) {
		t.Error("viewer user menu must not offer admin settings")
	}

	if _, err := h.svc.UpdatePreferences(context.Background(), viewer, "id", "UTC", time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	idBody := h.request(http.MethodGet, "http://example.test/", nil, viewerCookie).Body.String()
	for _, want := range []string{
		`aria-label="Menu akun"`,
		`<span class="user-menu__name">Review Viewer</span>`,
		`<span class="user-menu__role">Penonton</span>`,
		`<span>Akun saya</span>`,
		`<span>Keluar</span>`,
	} {
		if !strings.Contains(idBody, want) {
			t.Errorf("Indonesian user menu is missing %q", want)
		}
	}

	// The logout form works with the CSRF token from the page.
	rec := h.request(http.MethodPost, "http://example.test/logout", nil, viewerCookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Errorf("logout = %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// The account name falls back to the username when no display name is set.
	adminCookie := h.loginCookie("admin", "correct horse battery")
	adminBody := h.request(http.MethodGet, "http://example.test/", nil, adminCookie).Body.String()
	if !strings.Contains(adminBody, `<span class="user-menu__name">admin</span>`) ||
		!strings.Contains(adminBody, `<span class="user-menu__role">Admin</span>`) {
		t.Error("admin user menu should show the username fallback and the Admin role")
	}
}

func TestReview12SettingsAndAccountLanguageLinks(t *testing.T) {
	h, _, _, adminCookie, _ := newReview12Harness(t)
	settings := h.request(http.MethodGet, "http://example.test/settings", nil, adminCookie).Body.String()
	if !strings.Contains(settings, `href="/account#account-preferences-heading"`) ||
		!strings.Contains(settings, "Change your language in My account") {
		t.Error("settings must link to the personal language section of My account")
	}
	account := h.request(http.MethodGet, "http://example.test/account", nil, adminCookie).Body.String()
	if !strings.Contains(account, `id="account-preferences-heading"`) ||
		!strings.Contains(account, "Language and time zone") {
		t.Error("My account must clearly label the language and time zone section")
	}

	b := i18n.MustDefault()
	for _, key := range []string{
		"user_menu.label",
		"settings.general.personal_language_hint",
		"settings.general.personal_language_link",
	} {
		for _, lang := range []string{"en", "id"} {
			if strings.ContainsRune(b.T(lang, key), '—') {
				t.Errorf("%s/%s contains an em dash", lang, key)
			}
		}
	}
}
