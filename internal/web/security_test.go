package web

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/web/middleware"
)

func csrfTokenForTest(cookie *http.Cookie) string {
	return middleware.CSRFTokenForSessionToken(cookie.Value)
}

func TestRoutePolicyEnumerationRejectsUnclassifiedRoute(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	routes := h.router.Routes()
	if len(routes) < 20 {
		t.Fatalf("enumerated only %d routes", len(routes))
	}
	if err := ValidateRoutes(routes); err != nil {
		t.Fatalf("registered routes must all declare a policy: %v", err)
	}
	for _, rt := range routes {
		if rt.Policy == "" || rt.Method == "" || rt.Path == "" {
			t.Errorf("incomplete route declaration: %+v", rt)
		}
	}
	// A new route without a policy must fail the same enumeration.
	bad := append(append([]Route(nil), routes...), Route{Method: "POST", Path: "/test-unclassified", Pattern: "POST /test-unclassified"})
	if err := ValidateRoutes(bad); err == nil || !strings.Contains(err.Error(), "/test-unclassified") {
		t.Errorf("unclassified route validation = %v, want error naming the route", err)
	}
	if err := h.router.Handle("POST /test-unclassified", "", http.NotFoundHandler()); err == nil {
		t.Error("Handle must reject a route without a policy")
	}
}

func TestCSRFRejectsEveryStateChangingRoute(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	h.setupAdmin()
	adminCookie := h.loginCookie("admin", "correct horse battery")
	unsafe := map[string]bool{"POST": true, "PUT": true, "PATCH": true, "DELETE": true}
	checked := 0
	for _, rt := range h.router.Routes() {
		if !unsafe[rt.Method] || rt.Policy == PolicyAPIToken {
			continue
		}
		checked++
		path := samplePath(rt.Path)

		// No token at all: rejected before reaching the handler.
		rec := h.rawRequest(rt.Method, "http://example.test"+path, url.Values{})
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without CSRF = %d, want 403", rt.Method, path, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "goroutine") || strings.Contains(rec.Body.String(), "/home/") {
			t.Errorf("%s %s CSRF error leaked internals", rt.Method, path)
		}

		// Valid token but foreign Origin: rejected.
		var cookies []*http.Cookie
		var token string
		if rt.Policy == PolicyPublic {
			recGet := h.rawRequest(http.MethodGet, "http://example.test/login", nil)
			ck := findCookie(recGet, "vw_csrf")
			if ck == nil {
				t.Fatalf("GET /login did not issue anonymous CSRF cookie")
			}
			cookies = []*http.Cookie{ck}
			token = ck.Value
		} else {
			cookies = []*http.Cookie{adminCookie}
			token = csrfTokenForTest(adminCookie)
		}
		req := httptest.NewRequestWithContext(t.Context(), rt.Method, "http://example.test"+path, strings.NewReader(url.Values{"csrf_token": {token}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://evil.example")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec = httptest.NewRecorder()
		h.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s with foreign Origin = %d, want 403", rt.Method, path, rec.Code)
		}
	}
	if checked < 10 {
		t.Fatalf("only enumerated %d state-changing routes", checked)
	}
}

func TestCSRFHeaderAndOriginSameOriginWork(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	h.setupAdmin()
	rec := h.rawRequest(http.MethodGet, "http://example.test/login", nil)
	ck := findCookie(rec, "vw_csrf")
	if ck == nil {
		t.Fatal("no anonymous CSRF cookie")
	}
	body := url.Values{"username": {"admin"}, "password": {"correct horse battery"}}.Encode()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://example.test/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.test")
	req.Header.Set("X-CSRF-Token", ck.Value)
	req.AddCookie(ck)
	rec = httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login with header token and same Origin = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSecurityHeadersCSPAndNoInlineScriptStyle(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	h.setupAdmin()
	rec := h.rawRequest(http.MethodGet, "http://example.test/login", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login page = %d", rec.Code)
	}
	hdr := rec.Header()
	if csp := hdr.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") ||
		!strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "base-uri 'none'") ||
		!strings.Contains(csp, "form-action 'self'") || strings.Contains(csp, "unsafe-inline") ||
		strings.Contains(csp, "http://") || strings.Contains(csp, "https://") {
		t.Errorf("CSP = %q", csp)
	}
	for name, want := range map[string]string{
		"X-Content-Type-Options":     "nosniff",
		"Referrer-Policy":            "strict-origin-when-cross-origin",
		"Cross-Origin-Opener-Policy": "same-origin",
		"Cache-Control":              "no-store",
	} {
		if got := hdr.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if hdr.Get("Permissions-Policy") == "" {
		t.Error("Permissions-Policy header missing")
	}
	if hdr.Get("Strict-Transport-Security") != "" {
		t.Error("HSTS must not be sent on plain HTTP")
	}
	body := rec.Body.String()
	for _, m := range regexp.MustCompile(`<script\b([^>]*)>(.*?)</script>`).FindAllStringSubmatch(body, -1) {
		if !strings.Contains(m[1], "src=") || strings.TrimSpace(m[2]) != "" {
			t.Errorf("page contains an inline script: <script%s>%s</script>", m[1], m[2])
		}
	}
	if strings.Contains(body, "<style") || regexp.MustCompile(`\sstyle=`).MatchString(body) {
		t.Error("page contains inline style")
	}
	meta := regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`).FindStringSubmatch(body)
	field := regexp.MustCompile(`<input type="hidden" name="csrf_token" value="([^"]+)"`).FindStringSubmatch(body)
	if meta == nil || field == nil || meta[1] != field[1] || meta[1] == "" {
		t.Errorf("meta and form CSRF token must match: meta=%v field=%v", meta, field)
	}
}

func TestForgedForwardedHeadersIgnoredAndTrustedProxyUsed(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	h := newAuthHarnessWithWeb(t, auth.Options{}, func(o *Options) {
		o.TrustedProxies = trusted
	})
	h.setupAdmin()

	// Untrusted peer: X-Forwarded-* ignored for scheme, host, and IP.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://app.test/login", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-For", "198.51.100.1")
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	if rec.Header().Get("Strict-Transport-Security") != "" {
		t.Error("untrusted X-Forwarded-Proto must not enable HTTPS/HSTS")
	}
	if ck := findCookie(rec, "vw_csrf"); ck == nil || ck.Secure {
		t.Errorf("untrusted proxy must not produce a Secure cookie: %+v", ck)
	}

	// Trusted proxy: effective IP flows into login audit/session records.
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://app.test/login", nil)
	req.RemoteAddr = "10.0.0.2:443"
	req.Header.Set("X-Forwarded-For", "203.0.113.77, 10.0.0.3")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "solar.example")
	rec = httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	if rec.Header().Get("Strict-Transport-Security") == "" {
		t.Error("trusted X-Forwarded-Proto https should emit HSTS")
	}
	ck := findCookie(rec, "__Host-vw_csrf")
	if ck == nil || !ck.Secure || !ck.HttpOnly || ck.Path != "/" || ck.Domain != "" || ck.SameSite != http.SameSiteLaxMode {
		t.Fatalf("trusted HTTPS proxy should issue Secure __Host- CSRF cookie: %+v", ck)
	}
	body := url.Values{
		"username": {"admin"}, "password": {"correct horse battery"}, "csrf_token": {ck.Value},
	}.Encode()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://solar.example/login", strings.NewReader(body))
	req.RemoteAddr = "10.0.0.2:443"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-For", "203.0.113.77, 10.0.0.3")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "solar.example")
	req.Header.Set("Origin", "https://solar.example")
	req.AddCookie(ck)
	rec = httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login behind trusted proxy = %d body=%s", rec.Code, rec.Body.String())
	}
	sessionCookie := findCookie(rec, "__Host-vw_session")
	if sessionCookie == nil || !sessionCookie.Secure {
		t.Fatalf("HTTPS login behind trusted proxy should set Secure __Host- cookie: %+v", sessionCookie)
	}
	records, err := auth.AuditRecords(context.Background(), h.db, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range records {
		if r.Event == auth.EventLoginSuccess {
			found = true
			if r.IP != "203.0.113.77" {
				t.Errorf("login audit IP = %q, want resolved client 203.0.113.77", r.IP)
			}
		}
	}
	if !found {
		t.Error("login success audit entry missing")
	}
}

func TestViewerGets403OnEveryAdminRoute(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	admin := h.setupAdmin()
	if _, err := h.svc.CreateUser(context.Background(), admin, auth.NewUserInput{
		Username: "viewer2", Password: "viewer2 passphrase!!", Role: auth.RoleViewer,
	}, time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	cookie := h.loginCookie("viewer2", "viewer2 passphrase!!")
	checked := 0
	for _, rt := range h.router.Routes() {
		if rt.Policy != PolicyAdmin {
			continue
		}
		checked++
		path := samplePath(rt.Path)
		rec := h.request(rt.Method, "http://example.test"+path, url.Values{}, cookie)
		if rec.Code != http.StatusForbidden {
			t.Errorf("viewer %s %s = %d, want 403", rt.Method, path, rec.Code)
		}
	}
	if checked < 7 {
		t.Fatalf("only enumerated %d admin routes", checked)
	}
}

func TestOversizedBodyIsRejected(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	h.setupAdmin()
	big := bytes.Repeat([]byte("a"), int(1<<20)+10)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://example.test/login", bytes.NewReader(big))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body status = %d, want 413", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "goroutine") || strings.Contains(rec.Body.String(), "/home/") {
		t.Error("oversized body response leaked internals")
	}
}
