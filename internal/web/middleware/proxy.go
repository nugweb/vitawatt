package middleware

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ProxyResolver resolves the client address and request scheme behind
// explicitly trusted reverse proxies. Without trusted prefixes all forwarded
// headers are ignored.
type ProxyResolver struct {
	trusted []netip.Prefix
}

// Resolved is the effective request context after proxy resolution.
type Resolved struct {
	ClientIP string
	Scheme   string
	Host     string
	ViaProxy bool
}

// NewProxyResolver builds a resolver from CIDR prefixes.
func NewProxyResolver(trusted []netip.Prefix) *ProxyResolver {
	cp := make([]netip.Prefix, 0, len(trusted))
	for _, p := range trusted {
		cp = append(cp, p.Masked())
	}
	return &ProxyResolver{trusted: cp}
}

func (p *ProxyResolver) isTrusted(addr netip.Addr) bool {
	if p == nil || !addr.IsValid() {
		return false
	}
	for _, prefix := range p.trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// Resolve computes the effective client IP, scheme and host for r.
func (p *ProxyResolver) Resolve(r *http.Request) Resolved {
	remoteText := r.RemoteAddr
	remote, ok := parseIP(remoteText)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	res := Resolved{ClientIP: hostOnly(remoteText), Scheme: scheme, Host: r.Host}
	if !ok || !p.isTrusted(remote) {
		return res
	}
	res.ViaProxy = true

	if xff := r.Header.Get("X-Forwarded-For"); strings.TrimSpace(xff) != "" {
		var chain []netip.Addr
		for _, part := range strings.Split(xff, ",") {
			if addr, ok := parseIP(part); ok {
				chain = append(chain, addr)
			}
		}
		if len(chain) > 0 {
			chosen := chain[0]
			for i := len(chain) - 1; i >= 0; i-- {
				if !p.isTrusted(chain[i]) {
					chosen = chain[i]
					break
				}
			}
			res.ClientIP = chosen.String()
		}
	}
	if proto := firstHeaderValue(r.Header.Get("X-Forwarded-Proto")); proto != "" {
		proto = strings.ToLower(proto)
		if proto == "http" || proto == "https" {
			res.Scheme = proto
		}
	}
	if host := firstHeaderValue(r.Header.Get("X-Forwarded-Host")); validHost(host) {
		res.Host = host
	}
	return res
}

// Middleware applies Resolve and updates the request view used by handlers and
// auth helpers (RemoteAddr, Host, TLS).
func (p *ProxyResolver) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res := p.Resolve(r)
		r2 := r.Clone(r.Context())
		r2.RemoteAddr = res.ClientIP
		r2.Host = res.Host
		if res.Scheme == "https" {
			if r2.TLS == nil {
				r2.TLS = &tls.ConnectionState{}
			}
		} else {
			r2.TLS = nil
		}
		next.ServeHTTP(w, r2)
	})
}

func firstHeaderValue(v string) string {
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

func validHost(host string) bool {
	if host == "" || strings.ContainsAny(host, " \t\r\n/\\") {
		return false
	}
	return true
}

func hostOnly(addr string) string {
	if a, ok := parseIP(addr); ok {
		return a.String()
	}
	host, _, err := net.SplitHostPort(addr)
	if err == nil {
		return host
	}
	return strings.Trim(strings.TrimSpace(addr), "[]")
}

func parseIP(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Addr{}, false
	}
	if i := strings.IndexByte(s, ','); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	s = strings.Trim(s, "\"")
	if a, err := netip.ParseAddr(strings.Trim(s, "[]")); err == nil {
		return a.Unmap(), true
	}
	host, _, err := net.SplitHostPort(s)
	if err != nil {
		return netip.Addr{}, false
	}
	a, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}
