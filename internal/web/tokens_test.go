package web

import (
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
	"github.com/nugweb/vitawatt/internal/mcp"
)

func TestMCPSettingsTokenLifecycleShownOnceAndRevoke(t *testing.T) {
	h := newAuthHarnessWithWeb(t, auth.Options{}, nil)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	ctx := context.Background()

	rec := h.request(http.MethodGet, "http://example.test/settings", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"MCP for AI", "No tokens have been created yet", "Allow MCP access"} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page missing %q", want)
		}
	}
	if mcp.Enabled(ctx, h.db) {
		t.Fatal("MCP should be disabled by default")
	}

	// Empty name is rejected.
	rec = h.request(http.MethodPost, "http://example.test/settings/mcp/tokens", url.Values{"name": {""}}, cookie)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("empty token name = %d, want 400", rec.Code)
	}
	// Past expiry is rejected.
	rec = h.request(http.MethodPost, "http://example.test/settings/mcp/tokens", url.Values{
		"name": {"Old"}, "expires": {"2020-01-01"},
	}, cookie)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("past expiry = %d, want 400", rec.Code)
	}

	expires := time.Now().Add(48 * time.Hour).Format("2006-01-02")
	rec = h.request(http.MethodPost, "http://example.test/settings/mcp/tokens", url.Values{
		"name": {"Test token"}, "expires": {expires},
	}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("create token = %d body=%s", rec.Code, rec.Body.String())
	}
	body = rec.Body.String()
	m := regexp.MustCompile(`vw_[A-Za-z0-9_-]{43}`).FindString(body)
	if m == "" || !strings.Contains(body, "New token (shown once)") {
		t.Fatalf("new token was not shown once:\n%s", body)
	}
	raw := m
	if !mcp.Enabled(ctx, h.db) {
		t.Error("creating the first token should enable MCP")
	}
	tokens, err := mcp.ListTokens(ctx, h.db)
	if err != nil || len(tokens) != 1 || tokens[0].Name != "Test token" {
		t.Fatalf("tokens = %+v, %v", tokens, err)
	}
	var stored string
	if err := h.db.QueryRowContext(ctx, `SELECT token_hash FROM api_tokens WHERE id = ?`, tokens[0].ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == raw || strings.Contains(stored, raw) {
		t.Error("raw token stored in database")
	}

	// A later page view lists the token but never shows the raw value again.
	rec = h.request(http.MethodGet, "http://example.test/settings", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings after create = %d", rec.Code)
	}
	body = rec.Body.String()
	if strings.Contains(body, raw) {
		t.Error("raw token rendered again after creation")
	}
	for _, want := range []string{"Test token", "Active"} {
		if !strings.Contains(body, want) {
			t.Errorf("settings after create missing %q", want)
		}
	}

	// Global switch off returns the state in the UI.
	rec = h.request(http.MethodPost, "http://example.test/settings/mcp/enabled", url.Values{}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?notice=mcp_settings_saved" {
		t.Fatalf("disable switch = %d loc=%s", rec.Code, rec.Header().Get("Location"))
	}
	if mcp.Enabled(ctx, h.db) {
		t.Error("MCP should be disabled after clearing the switch")
	}
	// Creating another token turns it back on.
	rec = h.request(http.MethodPost, "http://example.test/settings/mcp/tokens", url.Values{"name": {"Second"}}, cookie)
	if rec.Code != http.StatusOK || !mcp.Enabled(ctx, h.db) {
		t.Fatalf("second token create = %d enabled=%v", rec.Code, mcp.Enabled(ctx, h.db))
	}

	// Revoke the first token.
	rec = h.request(http.MethodPost, "http://example.test/settings/mcp/tokens/revoke", url.Values{
		"token_id": {itoa64(tokens[0].ID)},
	}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?notice=mcp_token_revoked" {
		t.Fatalf("revoke = %d loc=%s", rec.Code, rec.Header().Get("Location"))
	}
	revoked, err := mcp.GetToken(ctx, h.db, tokens[0].ID)
	if err != nil || revoked.RevokedAt == nil {
		t.Fatalf("revoked token = %+v, %v", revoked, err)
	}
	rec = h.request(http.MethodGet, "http://example.test/settings", nil, cookie)
	if !strings.Contains(rec.Body.String(), "Revoked") {
		t.Error("revoked state not shown in settings")
	}
}

func itoa64(n int64) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var buf [24]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = digits[n%10]
		n /= 10
	}
	return string(buf[i:])
}

func TestMCPRouteUsesAPITokenPolicyWithoutCSRFAndKeepsSecurityMiddleware(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	h := newAuthHarnessWithWeb(t, auth.Options{}, func(o *Options) {
		o.TrustedProxies = trusted
	})
	var gotIP, gotHeader string
	err := h.router.Handle("POST /mcp", PolicyAPIToken, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotIP = ClientIP(r)
		gotHeader = middlewareSecurityHeaderCSP(w)
		w.WriteHeader(http.StatusNoContent)
	}))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://app.test/mcp", strings.NewReader("{}"))
	req.RemoteAddr = "10.0.0.2:443"
	req.Header.Set("X-Forwarded-For", "203.0.113.55")
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST /mcp without CSRF = %d, want handler reached (204)", rec.Code)
	}
	if gotIP != "203.0.113.55" {
		t.Errorf("resolved client IP = %q, want trusted proxy result", gotIP)
	}
	if !strings.Contains(gotHeader, "default-src 'self'") {
		t.Errorf("MCP route missing CSP header: %q", gotHeader)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("MCP route missing security headers: %v", rec.Header())
	}
	found := false
	for _, rt := range h.router.Routes() {
		if rt.Pattern == "POST /mcp" && rt.Policy == PolicyAPIToken {
			found = true
		}
	}
	if !found {
		t.Error("POST /mcp route declaration missing APIToken policy")
	}
}

func middlewareSecurityHeaderCSP(w http.ResponseWriter) string {
	// The handler runs after the global middleware sets the header.
	h := w.Header()
	if h == nil {
		return ""
	}
	return h.Get("Content-Security-Policy")
}
