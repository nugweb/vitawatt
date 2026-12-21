package middleware

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func prefixes(t *testing.T, values ...string) []netip.Prefix {
	t.Helper()
	out := make([]netip.Prefix, 0, len(values))
	for _, v := range values {
		p, err := netip.ParsePrefix(v)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestProxyResolutionTable(t *testing.T) {
	resolver := NewProxyResolver(prefixes(t, "10.0.0.0/8", "192.168.0.0/16", "2001:db8::/32"))
	tests := []struct {
		name       string
		remote     string
		xff        string
		xfp        string
		xfh        string
		tls        bool
		wantIP     string
		wantScheme string
		wantHost   string
	}{
		{name: "untrusted ignores forwarded", remote: "203.0.113.9:1234", xff: "198.51.100.1", xfp: "https", xfh: "evil.test", wantIP: "203.0.113.9", wantScheme: "http", wantHost: "app.test"},
		{name: "trusted single proxy", remote: "10.0.0.2:443", xff: "198.51.100.1", xfp: "https", xfh: "solar.example", wantIP: "198.51.100.1", wantScheme: "https", wantHost: "solar.example"},
		{name: "trusted chain skips trusted hops", remote: "10.0.0.2:443", xff: "198.51.100.1, 172.16.0.4, 10.0.0.7", xfp: "https", xfh: "solar.example", wantIP: "172.16.0.4", wantScheme: "https", wantHost: "solar.example"},
		{name: "all trusted falls back leftmost", remote: "10.0.0.2:443", xff: "192.168.1.10, 10.0.0.9", wantIP: "192.168.1.10", wantScheme: "http", wantHost: "app.test"},
		{name: "spoofed left entry ignored", remote: "10.0.0.2:443", xff: "203.0.113.200, 198.51.100.8", wantIP: "198.51.100.8", wantScheme: "http", wantHost: "app.test"},
		{name: "ipv6 proxy and client", remote: "[2001:db8::1]:443", xff: "2001:db8:1::44, 2001:db8::9", xfp: "https", xfh: "v6.example", tls: true, wantIP: "2001:db8:1::44", wantScheme: "https", wantHost: "v6.example"},
		{name: "ipv6 forwarded with port", remote: "10.0.0.2:443", xff: "[2001:db9::5]:5555", wantIP: "2001:db9::5", wantScheme: "http", wantHost: "app.test"},
		{name: "direct https without proxy", remote: "203.0.113.4:5555", tls: true, wantIP: "203.0.113.4", wantScheme: "https", wantHost: "app.test"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://app.test/", nil)
			if !tc.tls {
				req.TLS = nil
				req.URL.Scheme = "http"
			}
			req.RemoteAddr = tc.remote
			req.Host = "app.test"
			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			if tc.xfp != "" {
				req.Header.Set("X-Forwarded-Proto", tc.xfp)
			}
			if tc.xfh != "" {
				req.Header.Set("X-Forwarded-Host", tc.xfh)
			}
			got := resolver.Resolve(req)
			if got.ClientIP != tc.wantIP || got.Scheme != tc.wantScheme || got.Host != tc.wantHost {
				t.Errorf("Resolve = %+v, want ip=%s scheme=%s host=%s", got, tc.wantIP, tc.wantScheme, tc.wantHost)
			}
		})
	}
}

func TestProxyMiddlewareAppliesEffectiveRequest(t *testing.T) {
	resolver := NewProxyResolver(prefixes(t, "10.0.0.0/8"))
	var seenIP, seenHost string
	var seenTLS bool
	h := resolver.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seenIP = r.RemoteAddr
		seenHost = r.Host
		seenTLS = r.TLS != nil
	}))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://app.test/", nil)
	req.RemoteAddr = "10.0.0.2:1234"
	req.Header.Set("X-Forwarded-For", "198.51.100.7")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "solar.example")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seenIP != "198.51.100.7" || seenHost != "solar.example" || !seenTLS {
		t.Errorf("handler saw ip=%q host=%q tls=%v", seenIP, seenHost, seenTLS)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://app.test/account", nil)
	h.ServeHTTP(rec, req)
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") ||
		!strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "base-uri 'none'") ||
		!strings.Contains(csp, "form-action 'self'") || strings.Contains(csp, "unsafe-inline") {
		t.Errorf("CSP = %q", csp)
	}
	for name, want := range map[string]string{
		"X-Content-Type-Options":     "nosniff",
		"Referrer-Policy":            "strict-origin-when-cross-origin",
		"Cross-Origin-Opener-Policy": "same-origin",
		"Cache-Control":              "no-store",
		"Permissions-Policy":         "camera=(), geolocation=(), microphone=(), payment=(), usb=()",
		"Strict-Transport-Security":  "",
	} {
		if got := rec.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	httpsRec := httptest.NewRecorder()
	h.ServeHTTP(httpsRec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://app.test/account", nil))
	if hsts := httpsRec.Header().Get("Strict-Transport-Security"); !strings.Contains(hsts, "max-age=31536000") {
		t.Errorf("HTTPS HSTS = %q", hsts)
	}
}

func TestLimitBody(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("read"))
	})
	h := LimitBody(next, 8)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://app.test/", strings.NewReader("123456789"))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized status = %d, want 413", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://app.test/", strings.NewReader("12345678"))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("within limit status = %d", rec.Code)
	}
}

func TestPolicyAuthorize(t *testing.T) {
	for _, p := range []Policy{PolicyPublic, PolicyLogin, PolicyAdmin} {
		if !p.Valid() {
			t.Errorf("%q should be valid", p)
		}
	}
	if Policy("").Valid() || Policy("owner").Valid() {
		t.Error("unknown policies must be invalid")
	}
	if !Authorize(PolicyPublic, Principal{}) {
		t.Error("public should allow anonymous")
	}
	if Authorize(PolicyLogin, Principal{}) || Authorize(PolicyAdmin, Principal{}) {
		t.Error("anonymous must not pass login/admin")
	}
	if !Authorize(PolicyLogin, Principal{Authenticated: true}) {
		t.Error("authenticated login should pass")
	}
	if Authorize(PolicyAdmin, Principal{Authenticated: true}) {
		t.Error("viewer must not pass admin")
	}
	if !Authorize(PolicyAdmin, Principal{Authenticated: true, Admin: true}) {
		t.Error("admin should pass admin")
	}
}
