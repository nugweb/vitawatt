package middleware

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

const (
	// CSRFCookieName holds the anonymous CSRF secret. Authenticated requests
	// derive their token from the session cookie instead.
	CSRFCookieName = "vw_csrf"
	// CSRFCookieNameHTTPS is the anonymous CSRF cookie name under HTTPS.
	// The __Host- prefix is only valid over HTTPS with Secure and Path=/.
	CSRFCookieNameHTTPS = "__Host-" + CSRFCookieName
	// CSRFFormField is the hidden form field name.
	CSRFFormField = "csrf_token"
	// CSRFHeaderName is the fetch/XHR header name.
	CSRFHeaderName = "X-CSRF-Token"
)

var (
	ErrCSRF        = errors.New("middleware: missing or invalid CSRF token")
	ErrCSRFOrigin  = errors.New("middleware: cross-origin state-changing request")
	ErrRequestBody = errors.New("middleware: could not read request form")
)

type tokenCtxKey struct{}

// CSRFConfig configures the CSRF layer.
type CSRFConfig struct {
	CookieName   string
	Secure       func(*http.Request) bool
	SessionToken func(*http.Request) string
}

// CSRF issues and validates per-session tokens. Authenticated tokens are
// derived from the high-entropy session token; anonymous forms use a
// double-submit cookie.
type CSRF struct {
	cfg CSRFConfig
}

// NewCSRF creates a CSRF helper.
func NewCSRF(cfg CSRFConfig) *CSRF {
	if cfg.CookieName == "" {
		cfg.CookieName = CSRFCookieName
	}
	if cfg.Secure == nil {
		cfg.Secure = func(*http.Request) bool { return false }
	}
	return &CSRF{cfg: cfg}
}

// Token returns the CSRF token stored on r's context by Protect.
func Token(r *http.Request) string {
	if r == nil {
		return ""
	}
	t, _ := r.Context().Value(tokenCtxKey{}).(string)
	return t
}

// CSRFTokenForSessionToken derives the deterministic token bound to a
// session token.
func CSRFTokenForSessionToken(sessionToken string) string {
	if sessionToken == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("vitawatt-csrf:" + sessionToken))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func isUnsafeMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

// Protect validates unsafe requests and attaches a token for safe requests.
// onError receives a status code; it must render a generic error response.
func (c *CSRF) Protect(next http.Handler, onError func(http.ResponseWriter, *http.Request, int)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isUnsafeMethod(r.Method) {
			if err := c.validate(r); err != nil {
				status := http.StatusForbidden
				if errors.Is(err, ErrRequestBody) {
					status = http.StatusBadRequest
				}
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					status = http.StatusRequestEntityTooLarge
				}
				onError(w, r, status)
				return
			}
			token, _ := c.token(r, false)
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), tokenCtxKey{}, token)))
			return
		}
		token, cookie := c.token(r, true)
		if cookie != nil {
			http.SetCookie(w, cookie)
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), tokenCtxKey{}, token)))
	})
}

func (c *CSRF) cookieName(r *http.Request) string {
	name := c.cfg.CookieName
	if name == "" {
		name = CSRFCookieName
	}
	if c.cfg.Secure(r) && !strings.HasPrefix(name, "__Host-") {
		return "__Host-" + name
	}
	return name
}

func (c *CSRF) token(r *http.Request, create bool) (string, *http.Cookie) {
	if st := c.sessionToken(r); st != "" {
		return CSRFTokenForSessionToken(st), nil
	}
	name := c.cookieName(r)
	if ck, err := r.Cookie(name); err == nil && len(ck.Value) >= 32 {
		return ck.Value, nil
	}
	if !create {
		return "", nil
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil
	}
	value := base64.RawURLEncoding.EncodeToString(raw)
	cookie := &http.Cookie{ //nolint:gosec // Secure follows the effective HTTPS flag; HttpOnly and SameSite are always set
		Name:     name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   c.cfg.Secure(r),
		SameSite: http.SameSiteLaxMode,
	}
	return value, cookie
}

func (c *CSRF) sessionToken(r *http.Request) string {
	if c.cfg.SessionToken == nil {
		return ""
	}
	return c.cfg.SessionToken(r)
}

func (c *CSRF) validate(r *http.Request) error {
	if err := checkOrigin(r); err != nil {
		return err
	}
	expected, _ := c.token(r, false)
	if expected == "" {
		return ErrCSRF
	}
	submitted := strings.TrimSpace(r.Header.Get(CSRFHeaderName))
	if submitted == "" {
		if err := r.ParseForm(); err != nil {
			return errors.Join(ErrRequestBody, err)
		}
		submitted = r.PostFormValue(CSRFFormField)
	}
	if submitted == "" || subtle.ConstantTimeCompare([]byte(submitted), []byte(expected)) != 1 {
		return ErrCSRF
	}
	return nil
}

func checkOrigin(r *http.Request) error {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if origin == "null" {
			return ErrCSRFOrigin
		}
		u, err := url.Parse(origin)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return ErrCSRFOrigin
		}
		if !strings.EqualFold(u.Scheme, scheme) || !strings.EqualFold(canonicalHost(u.Host), canonicalHost(r.Host)) {
			return ErrCSRFOrigin
		}
	}
	if site := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); site != "" {
		if !strings.EqualFold(site, "same-origin") && !strings.EqualFold(site, "none") {
			return ErrCSRFOrigin
		}
	}
	return nil
}

func canonicalHost(host string) string {
	host = strings.TrimSpace(host)
	if h, p, err := splitHostPortLoose(host); err == nil {
		if (p == "80") || (p == "443") {
			return strings.ToLower(h)
		}
		return strings.ToLower(h) + ":" + p
	}
	return strings.ToLower(host)
}

func splitHostPortLoose(host string) (string, string, error) {
	i := strings.LastIndexByte(host, ':')
	if i < 0 || strings.HasSuffix(host, "]") {
		return "", "", errors.New("no port")
	}
	h, p := host[:i], host[i+1:]
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = strings.Trim(h, "[]")
	}
	if h == "" || p == "" || strings.Contains(p, ":") {
		return "", "", errors.New("not host:port")
	}
	for _, r := range p {
		if r < '0' || r > '9' {
			return "", "", errors.New("bad port")
		}
	}
	return h, p, nil
}
