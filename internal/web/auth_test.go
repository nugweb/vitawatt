package web

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/store"
	"github.com/nugweb/vitawatt/internal/web/middleware"
)

type webHarness struct {
	t      *testing.T
	h      http.Handler
	router *Router
	svc    *auth.Service
	db     *store.DB
	dir    string
	clk    clock.Clock
}

func newAuthHarness(t *testing.T, opt auth.Options) *webHarness {
	t.Helper()
	return newAuthHarnessWithWeb(t, opt, nil)
}

func newAuthHarnessWithWeb(t *testing.T, opt auth.Options, configure func(*Options)) *webHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(context.Background(), filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	if opt.Sleep == nil {
		opt.Sleep = func(context.Context, time.Duration) bool { return true }
	}
	svc := auth.NewService(db, opt)
	webOpts := Options{
		Location: time.UTC,
		Log:      slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		Auth:     svc,
	}
	if configure != nil {
		configure(&webOpts)
	}
	rt, err := NewRouter(webOpts)
	if err != nil {
		t.Fatal(err)
	}
	return &webHarness{t: t, h: rt, router: rt, svc: svc, db: db, dir: dir, clk: opt.Clock}
}

func (h *webHarness) setupAdmin() auth.User {
	h.t.Helper()
	now := time.Now()
	if h.clk != nil {
		now = h.clk.Now()
	}
	token, err := h.svc.EnsureSetupToken(context.Background(), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), "http://localhost", now)
	if err != nil {
		h.t.Fatal(err)
	}
	u, err := h.svc.CompleteSetup(context.Background(), token, auth.SetupInput{
		Username: "admin", Password: "correct horse battery", Language: "en", Timezone: "UTC",
	}, now, "127.0.0.1")
	if err != nil {
		h.t.Fatal(err)
	}
	return u
}

func (h *webHarness) request(method, target string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	h.t.Helper()
	if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete {
		clone := url.Values{}
		for k, v := range form {
			clone[k] = append([]string(nil), v...)
		}
		if clone.Get("csrf_token") == "" {
			token, extra := h.csrfCredential(method, target, cookies)
			clone.Set("csrf_token", token)
			cookies = append(append([]*http.Cookie(nil), cookies...), extra...)
		}
		form = clone
	}
	return h.rawRequest(method, target, form, cookies...)
}

func (h *webHarness) rawRequest(method, target string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	h.t.Helper()
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequestWithContext(context.Background(), method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	return rec
}

func (h *webHarness) csrfCredential(method, target string, cookies []*http.Cookie) (string, []*http.Cookie) {
	h.t.Helper()
	for _, c := range cookies {
		if c.Name == "vw_session" || c.Name == "__Host-vw_session" {
			return middleware.CSRFTokenForSessionToken(c.Value), nil
		}
		if c.Name == middleware.CSRFCookieName || c.Name == middleware.CSRFCookieNameHTTPS {
			return c.Value, nil
		}
	}
	// Fetch the anonymous page so the server issues its double-submit cookie.
	rec := h.rawRequest(http.MethodGet, target, nil, cookies...)
	for _, c := range rec.Result().Cookies() {
		if c.Name == middleware.CSRFCookieName || c.Name == middleware.CSRFCookieNameHTTPS {
			return c.Value, []*http.Cookie{c}
		}
	}
	h.t.Fatalf("no CSRF credential issued for %s %s", method, target)
	return "", nil
}

func (h *webHarness) loginCookie(username, password string) *http.Cookie {
	h.t.Helper()
	rec := h.request(http.MethodPost, "http://example.test/login", url.Values{
		"username": {username}, "password": {password},
	})
	if rec.Code != http.StatusSeeOther {
		h.t.Fatalf("login status = %d body=%s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "vw_session" {
			return c
		}
	}
	h.t.Fatal("login did not set a session cookie")
	return nil
}

func findCookie(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestSetupRedirectTokenFlowAndInsecureBanner(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	if rec := h.request(http.MethodGet, "http://example.test/", nil); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/setup" {
		t.Fatalf("root without admin = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := h.request(http.MethodGet, "http://example.test/setup", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "setup token") {
		t.Errorf("setup page without token = %d body=%s", rec.Code, rec.Body.String())
	}

	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, nil))
	token, err := h.svc.EnsureSetupToken(context.Background(), log, "http://localhost:31100", now)
	if err != nil {
		t.Fatal(err)
	}
	rec := h.request(http.MethodGet, "http://example.test/setup?token="+url.QueryEscape(token), nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Create the first admin account") {
		t.Fatalf("setup page = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logBuf.String(), token) {
		t.Error("setup token was not logged")
	}
	rec = h.request(http.MethodPost, "http://example.test/setup", url.Values{
		"token": {token}, "username": {"admin"}, "display_name": {"Boss"},
		"password": {"correct horse battery"}, "language": {"id"}, "timezone": {"Asia/Jakarta"},
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("setup POST = %d %q body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	cookie := findCookie(rec, "vw_session")
	if cookie == nil || !cookie.HttpOnly || cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("HTTP session cookie = %+v", cookie)
	}
	rec = h.request(http.MethodGet, "http://example.test/account", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("account page = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `<html lang="id"`) || !strings.Contains(body, "admin") || !strings.Contains(body, "tidak memakai HTTPS") {
		t.Errorf("account page missing Indonesian content or insecure banner: %s", body)
	}
	if raw, ok, err := h.db.GetSetting(context.Background(), "instance_timezone"); err != nil || !ok || raw != "Asia/Jakarta" {
		t.Errorf("instance_timezone setting = %q, %v, %v; want Asia/Jakarta", raw, ok, err)
	}
	ansiReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.test/login", nil)
	if p := h.router.web.r.NewPage(ansiReq, time.UTC, ""); p.L.Loc.String() != "Asia/Jakarta" {
		t.Errorf("anonymous page time zone = %s, want instance zone Asia/Jakarta", p.L.Loc.String())
	}

	// The token is single use and setup cannot run again.
	rec = h.request(http.MethodPost, "http://example.test/setup", url.Values{
		"token": {token}, "username": {"other"}, "password": {"another passphrase!"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("reused setup token status = %d", rec.Code)
	}
	if users, _ := h.svc.ListUsers(context.Background()); len(users) != 1 {
		t.Errorf("setup token reuse created extra users: %+v", users)
	}
}

func TestExpiredSetupTokenIsRejected(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now.Add(25 * time.Hour))
	h := newAuthHarness(t, auth.Options{Clock: clk})
	token, err := h.svc.EnsureSetupToken(context.Background(), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), "http://localhost", now)
	if err != nil {
		t.Fatal(err)
	}
	rec := h.request(http.MethodGet, "http://example.test/setup?token="+url.QueryEscape(token), nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "expired") {
		t.Errorf("expired setup token GET = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = h.request(http.MethodPost, "http://example.test/setup", url.Values{
		"token": {token}, "username": {"admin"}, "password": {"correct horse battery"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expired setup token POST status = %d", rec.Code)
	}
	if exists, _ := h.svc.AdminExists(context.Background()); exists {
		t.Error("expired token must not create an admin")
	}
}

func TestSetupPasswordValidationUsesI18n(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	token, err := h.svc.EnsureSetupToken(context.Background(), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), "http://localhost", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec := h.request(http.MethodPost, "http://example.test/setup", url.Values{
		"token": {token}, "username": {"admin"}, "password": {"short"},
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Use at least 12 characters.") {
		t.Errorf("short password response = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = h.request(http.MethodPost, "http://example.test/setup", url.Values{
		"token": {token}, "username": {"admin"}, "password": {"unbelievable"},
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "too common") {
		t.Errorf("common password response = %d body=%s", rec.Code, rec.Body.String())
	}
	if exists, _ := h.svc.AdminExists(context.Background()); exists {
		t.Error("rejected passwords must not create an admin")
	}
}

func TestLoginCookiesRotationAndUniformFailure(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	h.setupAdmin()

	// HTTP login: plain cookie name, no Secure.
	rec := h.request(http.MethodPost, "http://example.test/login", url.Values{
		"username": {"admin"}, "password": {"correct horse battery"},
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("HTTP login = %d %q body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	httpCookie := findCookie(rec, "vw_session")
	if httpCookie == nil || !httpCookie.HttpOnly || httpCookie.Secure || httpCookie.Path != "/" || httpCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("HTTP cookie = %+v", httpCookie)
	}

	// HTTPS login: __Host- prefix and Secure.
	rec = h.request(http.MethodPost, "https://example.test/login", url.Values{
		"username": {"admin"}, "password": {"correct horse battery"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("HTTPS login = %d body=%s", rec.Code, rec.Body.String())
	}
	httpsCookie := findCookie(rec, "__Host-vw_session")
	if httpsCookie == nil || !httpsCookie.HttpOnly || !httpsCookie.Secure || httpsCookie.Path != "/" || httpsCookie.Domain != "" || httpsCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("HTTPS cookie = %+v", httpsCookie)
	}
	if rec := h.request(http.MethodGet, "https://example.test/account", nil, httpsCookie); rec.Code != http.StatusOK {
		t.Errorf("HTTPS account = %d", rec.Code)
	}

	// Successful login with the old cookie rotates the old session away.
	rec = h.request(http.MethodPost, "http://example.test/login", url.Values{
		"username": {"admin"}, "password": {"correct horse battery"},
	}, httpCookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("rotating login = %d", rec.Code)
	}
	if rec := h.request(http.MethodGet, "http://example.test/account", nil, httpCookie); rec.Code != http.StatusFound {
		t.Errorf("old session cookie should redirect to login, got %d", rec.Code)
	}

	// Unknown account and wrong password give the same status and message.
	recA := h.request(http.MethodPost, "http://example.test/login", url.Values{
		"username": {"admin"}, "password": {"definitely wrong password"},
	})
	recB := h.request(http.MethodPost, "http://example.test/login", url.Values{
		"username": {"ghost"}, "password": {"definitely wrong password"},
	})
	if recA.Code != http.StatusUnauthorized || recB.Code != http.StatusUnauthorized {
		t.Errorf("failed login statuses = %d, %d", recA.Code, recB.Code)
	}
	for _, rec := range []*httptest.ResponseRecorder{recA, recB} {
		if !strings.Contains(rec.Body.String(), "Username or password is incorrect") {
			t.Errorf("failure page does not use generic message: %s", rec.Body.String())
		}
	}

	// Logout removes the session on the server and clears the cookie.
	login := h.request(http.MethodPost, "http://example.test/login", url.Values{
		"username": {"admin"}, "password": {"correct horse battery"},
	})
	active := findCookie(login, "vw_session")
	rec = h.request(http.MethodPost, "http://example.test/logout", url.Values{}, active)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("logout = %d", rec.Code)
	}
	if cleared := findCookie(rec, "vw_session"); cleared == nil || cleared.MaxAge >= 0 {
		t.Errorf("logout did not clear cookie: %+v", cleared)
	}
	if rec := h.request(http.MethodGet, "http://example.test/account", nil, active); rec.Code != http.StatusFound {
		t.Errorf("logged-out session still works: %d", rec.Code)
	}
}

func TestViewerIsForbiddenFromAdminHandlers(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	admin := h.setupAdmin()
	viewer, err := h.svc.CreateUser(context.Background(), admin, auth.NewUserInput{
		Username: "viewer", Password: "viewer passphrase!!", Role: auth.RoleViewer,
	}, time.Now(), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	cookie := h.loginCookie("viewer", "viewer passphrase!!")
	if rec := h.request(http.MethodGet, "http://example.test/account", nil, cookie); rec.Code != http.StatusOK {
		t.Fatalf("viewer account page = %d", rec.Code)
	}
	checks := []struct {
		method string
		path   string
		form   url.Values
	}{
		{http.MethodGet, "/admin/users", nil},
		{http.MethodPost, "/admin/users", url.Values{"username": {"new"}, "password": {"new password value!"}, "role": {"admin"}}},
		{http.MethodPost, "/admin/users/role", url.Values{"user_id": {"1"}, "role": {"viewer"}}},
		{http.MethodPost, "/admin/users/status", url.Values{"user_id": {"1"}, "disabled": {"true"}}},
		{http.MethodPost, "/admin/users/delete", url.Values{"user_id": {"1"}}},
		{http.MethodPost, "/admin/users/reset-password", url.Values{"user_id": {"1"}, "password": {"hijack password value"}}},
		{http.MethodPost, "/admin/settings/require-2fa", url.Values{"required": {"true"}}},
	}
	for _, c := range checks {
		rec := h.request(c.method, "http://example.test"+c.path, c.form, cookie)
		if rec.Code != http.StatusForbidden {
			t.Errorf("viewer %s %s = %d (location %q), want 403", c.method, c.path, rec.Code, rec.Header().Get("Location"))
		}
		if strings.Contains(rec.Body.String(), "goroutine") || strings.Contains(rec.Body.String(), "/home/") {
			t.Errorf("forbidden page leaked internals: %s", rec.Body.String())
		}
	}
	if users, _ := h.svc.ListUsers(context.Background()); len(users) != 2 {
		t.Errorf("viewer action changed users: %+v", users)
	}
	if got, _ := h.svc.GetUser(context.Background(), viewer.ID); got.Disabled || got.Role != auth.RoleViewer {
		t.Errorf("viewer account was modified: %+v", got)
	}
	if required, _ := h.svc.Require2FA(context.Background()); required {
		t.Error("viewer enabled the 2FA requirement")
	}
	if rec := h.request(http.MethodGet, "http://example.test/admin/users", nil, cookie); rec.Code != http.StatusForbidden {
		t.Errorf("viewer admin page = %d", rec.Code)
	}
}

func TestAdminUserManagementHandlers(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	h.setupAdmin()
	adminCookie := h.loginCookie("admin", "correct horse battery")

	rec := h.request(http.MethodGet, "http://example.test/admin/users", nil, adminCookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Create user") {
		t.Fatalf("admin users page = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = h.request(http.MethodPost, "http://example.test/admin/users", url.Values{
		"username": {"bob"}, "display_name": {"Bob"}, "role": {"viewer"},
		"password": {"bob passphrase!!"}, "language": {"en"}, "timezone": {"UTC"},
	}, adminCookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create user = %d body=%s", rec.Code, rec.Body.String())
	}
	users, err := h.svc.ListUsers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var bobID int64
	for _, u := range users {
		if u.Username == "bob" {
			bobID = u.ID
		}
	}
	if bobID == 0 {
		t.Fatal("bob was not created")
	}

	post := func(path string, form url.Values) *httptest.ResponseRecorder {
		return h.request(http.MethodPost, "http://example.test"+path, form, adminCookie)
	}
	bob := strconv.FormatInt(bobID, 10)
	if rec := post("/admin/users/role", url.Values{"user_id": {bob}, "role": {"admin"}}); rec.Code != http.StatusSeeOther {
		t.Errorf("role change = %d body=%s", rec.Code, rec.Body.String())
	}
	if u, _ := h.svc.GetUser(context.Background(), bobID); u.Role != auth.RoleAdmin {
		t.Errorf("bob role = %q", u.Role)
	}
	if rec := post("/admin/users/status", url.Values{"user_id": {bob}, "disabled": {"true"}}); rec.Code != http.StatusSeeOther {
		t.Errorf("disable = %d body=%s", rec.Code, rec.Body.String())
	}
	if u, _ := h.svc.GetUser(context.Background(), bobID); !u.Disabled {
		t.Error("bob should be disabled")
	}
	if rec := post("/admin/users/reset-password", url.Values{"user_id": {bob}, "password": {"temporary bob passphrase"}}); rec.Code != http.StatusSeeOther {
		t.Errorf("reset password = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := post("/admin/settings/require-2fa", url.Values{"required": {"true"}}); rec.Code != http.StatusSeeOther {
		t.Errorf("require 2fa = %d body=%s", rec.Code, rec.Body.String())
	}
	if req, _ := h.svc.Require2FA(context.Background()); !req {
		t.Error("require 2fa setting not changed")
	}
	if rec := post("/admin/users/delete", url.Values{"user_id": {bob}}); rec.Code != http.StatusSeeOther {
		t.Errorf("delete = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := h.svc.GetUser(context.Background(), bobID); err == nil {
		t.Error("bob should be deleted")
	}
}

func TestTOTPAndRequired2FAHandlers(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	h.setupAdmin()
	adminCookie := h.loginCookie("admin", "correct horse battery")

	rec := h.request(http.MethodGet, "http://example.test/account/2fa", nil, adminCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("2FA page = %d", rec.Code)
	}
	secretRe := regexp.MustCompile(`<code class="num">([A-Z2-7]+)</code>`)
	m := secretRe.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("secret not shown: %s", rec.Body.String())
	}
	secret := m[1]
	code, err := auth.TOTPCode(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec = h.request(http.MethodPost, "http://example.test/account/2fa", url.Values{"code": {code}}, adminCookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Recovery codes") {
		t.Fatalf("enable 2FA = %d body=%s", rec.Code, rec.Body.String())
	}
	// Recovery codes appear as list items; make sure 10 were rendered.
	if got := strings.Count(rec.Body.String(), "<li class=\"num\">"); got != 10 {
		t.Errorf("rendered recovery codes = %d, want 10", got)
	}

	// Login now requires a code.
	rec = h.request(http.MethodPost, "http://example.test/login", url.Values{
		"username": {"admin"}, "password": {"correct horse battery"},
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("login without TOTP = %d", rec.Code)
	}
	code, _ = auth.TOTPCode(secret, time.Now())
	rec = h.request(http.MethodPost, "http://example.test/login", url.Values{
		"username": {"admin"}, "password": {"correct horse battery"}, "code": {code},
	})
	if rec.Code != http.StatusSeeOther {
		t.Errorf("login with TOTP = %d body=%s", rec.Code, rec.Body.String())
	}

	// Required 2FA for a new account redirects to enrollment.
	adminList, err := h.svc.ListUsers(context.Background())
	if err != nil || len(adminList) == 0 {
		t.Fatalf("list users: %v %v", adminList, err)
	}
	actor := adminList[0]
	if err := h.svc.SetRequire2FA(context.Background(), actor, true, time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.CreateUser(context.Background(), actor, auth.NewUserInput{
		Username: "carol", Password: "carol passphrase!!", Role: auth.RoleViewer,
	}, time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	rec = h.request(http.MethodPost, "http://example.test/login", url.Values{
		"username": {"carol"}, "password": {"carol passphrase!!"},
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/account/2fa" {
		t.Fatalf("pending 2FA login = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	carolCookie := findCookie(rec, "vw_session")
	if carolCookie == nil {
		t.Fatal("no carol cookie")
	}
	if rec := h.request(http.MethodGet, "http://example.test/account", nil, carolCookie); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/account/2fa" {
		t.Errorf("limited session account = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = h.request(http.MethodGet, "http://example.test/account/2fa", nil, carolCookie)
	m = secretRe.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("carol secret missing: %s", rec.Body.String())
	}
	carolCode, _ := auth.TOTPCode(m[1], time.Now())
	rec = h.request(http.MethodPost, "http://example.test/account/2fa", url.Values{"code": {carolCode}}, carolCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("carol enable 2FA = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := h.request(http.MethodGet, "http://example.test/account", nil, carolCookie); rec.Code != http.StatusOK {
		t.Errorf("carol account after enrollment = %d", rec.Code)
	}
}

func TestResetPageAndForcedPasswordChange(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	admin := h.setupAdmin()
	token, _, err := h.svc.IssueResetToken(context.Background(), "admin", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rec := h.request(http.MethodGet, "http://example.test/reset?token="+url.QueryEscape(token), nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Choose a new admin password") {
		t.Fatalf("reset page = %d body=%s", rec.Code, rec.Body.String())
	}
	rec := h.request(http.MethodPost, "http://example.test/reset", url.Values{
		"token": {token}, "password": {"brand new admin passphrase"}, "confirm": {"brand new admin passphrase"},
	})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Fatalf("reset POST = %d %q body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if rec := h.request(http.MethodPost, "http://example.test/reset", url.Values{
		"token": {token}, "password": {"brand new admin passphrase"}, "confirm": {"brand new admin passphrase"},
	}); rec.Code != http.StatusUnauthorized {
		t.Errorf("reset token reuse = %d", rec.Code)
	}
	// Log in with the new password, then change it via the forced-change page.
	cookie := h.loginCookie("admin", "brand new admin passphrase")
	if rec := h.request(http.MethodGet, "http://example.test/account", nil, cookie); rec.Code != http.StatusOK {
		t.Fatalf("account after reset = %d", rec.Code)
	}
	if err := h.svc.ResetPasswordByAdmin(context.Background(), admin, admin.ID, "temporary admin passphrase", time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	cookie = h.loginCookie("admin", "temporary admin passphrase")
	if rec := h.request(http.MethodGet, "http://example.test/account", nil, cookie); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/account/password" {
		t.Fatalf("must-change redirect = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = h.request(http.MethodPost, "http://example.test/account/password", url.Values{
		"current_password": {"temporary admin passphrase"},
		"new_password":     {"final admin passphrase"},
		"confirm_password": {"final admin passphrase"},
	}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/account?changed=1" {
		t.Fatalf("change password = %d %q body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	newCookie := findCookie(rec, "vw_session")
	if newCookie == nil {
		t.Fatal("password change did not rotate session cookie")
	}
	if rec := h.request(http.MethodGet, "http://example.test/account", nil, newCookie); rec.Code != http.StatusOK {
		t.Errorf("account after password change = %d", rec.Code)
	}
}

func TestLoginStaySignedInChoice(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	h.setupAdmin()

	page := h.request(http.MethodGet, "http://example.test/login", nil)
	if body := page.Body.String(); !strings.Contains(body, `name="remember"`) || !strings.Contains(body, "Stay signed in") {
		t.Errorf("login page lacks the stay-signed-in checkbox: %s", body)
	}

	login := func(remember bool) *http.Cookie {
		form := url.Values{"username": {"admin"}, "password": {"correct horse battery"}}
		if remember {
			form.Set("remember", "true")
		}
		rec := h.request(http.MethodPost, "http://example.test/login", form)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("login status = %d body=%s", rec.Code, rec.Body.String())
		}
		c := findCookie(rec, "vw_session")
		if c == nil {
			t.Fatal("login did not set a session cookie")
		}
		return c
	}
	if c := login(false); c.MaxAge != 0 || !c.Expires.IsZero() {
		t.Errorf("ordinary login cookie should end with the browser session: %+v", c)
	}
	remembered := login(true)
	if remembered.MaxAge < 80*24*3600 {
		t.Errorf("remembered login cookie lasts %ds, want about 90 days", remembered.MaxAge)
	}
	if rec := h.request(http.MethodGet, "http://example.test/account", nil, remembered); rec.Code != http.StatusOK {
		t.Errorf("remembered session rejected: %d", rec.Code)
	}
}
