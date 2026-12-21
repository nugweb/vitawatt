package web

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/settings"
	"github.com/nugweb/vitawatt/internal/web/middleware"
)

// Policy re-exports route authorization policies for callers such as cmd.
type Policy = middleware.Policy

const (
	PolicyPublic   = middleware.PolicyPublic
	PolicyLogin    = middleware.PolicyLogin
	PolicyAdmin    = middleware.PolicyAdmin
	PolicyAPIToken = middleware.PolicyAPIToken
)

// Route is one registered HTTP route together with its declared policy.
type Route struct {
	Method  string
	Path    string
	Pattern string
	Policy  Policy
}

// ValidateRoutes fails when any route lacks a valid authorization policy.
func ValidateRoutes(routes []Route) error {
	for _, rt := range routes {
		if !rt.Policy.Valid() {
			return fmt.Errorf("route %q has no valid authorization policy (got %q)", rt.Pattern, rt.Policy)
		}
	}
	return nil
}

// Router is the web application handler. Every route must be registered
// through Handle/HandleFunc with an explicit policy.
type Router struct {
	opts    Options
	web     *Web
	mux     *http.ServeMux
	routes  []Route
	csrf    *middleware.CSRF
	proxy   *middleware.ProxyResolver
	handler http.Handler
}

type routeKey struct{}

type routeIdentity struct {
	user auth.User
	sess auth.Session
	ok   bool
}

// NewRouter builds the web layer and registers its built-in routes.
func NewRouter(opts Options) (*Router, error) {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Location == nil {
		opts.Location = time.UTC
	}
	if opts.Devices == nil {
		opts.Devices = device.DefaultServices(opts.Demo)
	}
	assets, err := NewAssets()
	if err != nil {
		return nil, err
	}
	bundle, err := i18n.Default()
	if err != nil {
		return nil, fmt.Errorf("load translations: %w", err)
	}
	r, err := NewRenderer(assets, bundle, opts.Log)
	if err != nil {
		return nil, err
	}
	r.AllowQueryOverrides = opts.Dev
	if opts.Auth != nil && opts.Auth.DB() != nil {
		r.InstanceLocation = func() *time.Location {
			raw, ok, err := opts.Auth.DB().GetSetting(context.Background(), "instance_timezone")
			if err != nil || !ok || raw == "" {
				return nil
			}
			loc, err := time.LoadLocation(raw)
			if err != nil {
				return nil
			}
			return loc
		}
	}
	inverter := opts.InverterSettings
	if inverter == nil && opts.Auth != nil && opts.Auth.DB() != nil {
		inverter = settings.NewService(settings.Options{
			DB: opts.Auth.DB(), Auth: opts.Auth, Log: opts.Log, Now: opts.Auth.Now,
		})
	}
	w := &Web{opts: opts, assets: assets, r: r, auth: opts.Auth, inverter: inverter}

	rt := &Router{
		opts:  opts,
		web:   w,
		mux:   http.NewServeMux(),
		proxy: middleware.NewProxyResolver(opts.TrustedProxies),
	}
	rt.csrf = middleware.NewCSRF(middleware.CSRFConfig{
		Secure: func(req *http.Request) bool { return auth.RequestHTTPS(req) },
		SessionToken: func(req *http.Request) string {
			if w.auth == nil {
				return ""
			}
			return w.sessionToken(req)
		},
	})
	w.router = rt

	base := http.Handler(rt.mux)
	base = middleware.LimitBody(base, middleware.DefaultMaxBodyBytes)
	base = middleware.SecurityHeaders(base)
	base = rt.proxy.Middleware(base)
	rt.handler = base

	if err := rt.Handle("GET /static/", PolicyPublic, assets.Handler()); err != nil {
		return nil, err
	}
	if opts.Dev {
		if err := rt.HandleFunc("GET /_styleguide", PolicyPublic, w.styleguide); err != nil {
			return nil, err
		}
	}
	if opts.Auth != nil {
		if err := w.registerAuthRoutes(rt); err != nil {
			return nil, err
		}
	}
	return rt, nil
}

// ServeHTTP dispatches through the global middleware chain and the route mux.
func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rt.handler.ServeHTTP(w, r)
}

// Routes returns a copy of every registered route declaration.
func (rt *Router) Routes() []Route {
	out := make([]Route, len(rt.routes))
	copy(out, rt.routes)
	return out
}

func parsePattern(pattern string) (method, path string) {
	if i := strings.IndexByte(pattern, ' '); i >= 0 {
		return pattern[:i], strings.TrimSpace(pattern[i+1:])
	}
	return "", pattern
}

func samplePath(path string) string {
	path = strings.ReplaceAll(path, "{$}", "")
	if path == "" {
		return "/"
	}
	return path
}

// Handle registers a route with an explicit authorization policy.
func (rt *Router) Handle(pattern string, policy Policy, h http.Handler) error {
	if !policy.Valid() {
		return fmt.Errorf("route %q has no valid authorization policy (got %q)", pattern, policy)
	}
	if h == nil {
		return fmt.Errorf("route %q has no handler", pattern)
	}
	method, path := parsePattern(pattern)
	wrapped := rt.protect(policy, h)
	rt.mux.Handle(pattern, wrapped)
	rt.routes = append(rt.routes, Route{Method: method, Path: path, Pattern: pattern, Policy: policy})
	return nil
}

// HandleFunc is Handle for a function handler.
func (rt *Router) HandleFunc(pattern string, policy Policy, fn http.HandlerFunc) error {
	return rt.Handle(pattern, policy, fn)
}

// HandleAuthed registers a handler that receives the authenticated user and session.
func (rt *Router) HandleAuthed(pattern string, policy Policy, fn authedHandler) error {
	if policy != PolicyLogin && policy != PolicyAdmin {
		return fmt.Errorf("route %q needs login or admin policy, got %q", pattern, policy)
	}
	return rt.Handle(pattern, policy, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := currentRouteIdentity(r)
		if !id.ok {
			rt.web.renderError(w, r, auth.User{}, http.StatusUnauthorized, "error.forbidden")
			return
		}
		fn(w, r, id.user, id.sess)
	}))
}

func (rt *Router) protect(policy Policy, next http.Handler) http.Handler {
	if policy == PolicyAPIToken {
		// Bearer-token endpoints authenticate themselves and do not use
		// cookie sessions or CSRF; the global security headers and trusted
		// proxy middleware still wrap the route.
		return next
	}
	authz := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if policy == PolicyPublic {
			next.ServeHTTP(w, r)
			return
		}
		user, sess, err := rt.web.currentUser(r)
		principal := middleware.Principal{Authenticated: err == nil}
		if err == nil {
			principal.Admin = user.IsAdmin()
		}
		if !principal.Authenticated {
			http.Redirect(w, r, "/login?next="+r.URL.Path, http.StatusFound) //nolint:gosec // fixed local login path
			return
		}
		r = withPagePrefs(r, user.Language, user.Timezone)
		if user.MustChangePassword && r.URL.Path != "/account/password" && r.URL.Path != "/logout" {
			http.Redirect(w, r, "/account/password", http.StatusFound)
			return
		}
		if sess.Limited && r.URL.Path != "/account/2fa" && r.URL.Path != "/logout" {
			http.Redirect(w, r, "/account/2fa", http.StatusFound)
			return
		}
		if !middleware.Authorize(policy, principal) {
			rt.web.renderError(w, r, user, http.StatusForbidden, "error.forbidden")
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), routeKey{}, routeIdentity{user: user, sess: sess, ok: true}))
		next.ServeHTTP(w, r)
	})
	return rt.csrf.Protect(authz, func(w http.ResponseWriter, r *http.Request, status int) {
		key := "error.forbidden"
		switch status {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
			key = "error.bad_request"
		}
		rt.web.renderError(w, r, auth.User{}, status, key)
	})
}

func currentRouteIdentity(r *http.Request) routeIdentity {
	id, _ := r.Context().Value(routeKey{}).(routeIdentity)
	return id
}
