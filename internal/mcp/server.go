package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/status"
	"github.com/nugweb/vitawatt/internal/store"
	"github.com/nugweb/vitawatt/internal/version"
)

// DefaultRateLimit is the per-token request budget per minute.
const DefaultRateLimit = 60

type tokenCtxKey struct{}

// Options configures the MCP server.
type Options struct {
	DB        *store.DB
	Source    status.Source
	Bundle    *i18n.Bundle
	Location  *time.Location
	Log       *slog.Logger
	Clock     clock.Clock
	Origin    driver.Origin
	Interval  time.Duration
	Demo      bool
	RateLimit int // requests per minute per token; default 60
}

// Server is the authenticated read-only MCP HTTP handler.
type Server struct {
	db       *store.DB
	source   status.Source
	bundle   *i18n.Bundle
	location *time.Location
	log      *slog.Logger
	clock    clock.Clock
	origin   driver.Origin
	interval time.Duration
	demo     bool
	limit    int
	handler  http.Handler

	limiterMu sync.Mutex
	windows   map[int64][]time.Time
}

// NewServer builds the MCP handler. The endpoint answers 404 while disabled
// and authenticates every request with its own bearer token.
func NewServer(opt Options) (*Server, error) {
	if opt.DB == nil {
		return nil, errors.New("mcp: server needs a database")
	}
	if opt.Bundle == nil {
		b, err := i18n.Default()
		if err != nil {
			return nil, err
		}
		opt.Bundle = b
	}
	if opt.Location == nil {
		opt.Location = time.UTC
	}
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	if opt.Clock == nil {
		opt.Clock = clock.Real{}
	}
	if opt.Interval <= 0 {
		opt.Interval = 5 * time.Second
	}
	if opt.RateLimit <= 0 {
		opt.RateLimit = DefaultRateLimit
	}
	if opt.Origin == "" {
		sim, known := store.PathMode(opt.DB.Path())
		if known && sim {
			opt.Origin = driver.OriginSimulator
		} else {
			opt.Origin = driver.OriginReal
		}
	}
	s := &Server{
		db: opt.DB, source: opt.Source, bundle: opt.Bundle, location: opt.Location,
		log: opt.Log, clock: opt.Clock, origin: opt.Origin, interval: opt.Interval,
		demo: opt.Demo, limit: opt.RateLimit, windows: map[int64][]time.Time{},
	}
	s.handler = sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		id, _ := r.Context().Value(tokenCtxKey{}).(int64)
		if id == 0 {
			return nil
		}
		return s.newSDKServer(id)
	}, &sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return s, nil
}

// ServeHTTP implements the bearer-authenticated Streamable HTTP endpoint.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !Enabled(ctx, s.db) {
		http.NotFound(w, r)
		return
	}
	raw, ok := bearerToken(r.Header.Get("Authorization"))
	if !ok {
		unauthorized(w)
		return
	}
	now := s.clock.Now()
	tok, err := Authenticate(ctx, s.db, raw, now)
	if err != nil {
		unauthorized(w)
		return
	}
	if !s.allow(tok.ID, now) {
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limit_exceeded"})
		return
	}
	ctx = context.WithValue(ctx, tokenCtxKey{}, tok.ID)
	s.handler.ServeHTTP(w, r.WithContext(ctx))
}

func bearerToken(header string) (string, bool) {
	fields := strings.Fields(header)
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") || fields[1] == "" {
		return "", false
	}
	return fields[1], true
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Server) allow(tokenID int64, now time.Time) bool {
	cutoff := now.Add(-time.Minute)
	s.limiterMu.Lock()
	defer s.limiterMu.Unlock()
	items := s.windows[tokenID]
	kept := items[:0]
	for _, at := range items {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	if len(kept) >= s.limit {
		s.windows[tokenID] = kept
		return false
	}
	kept = append(kept, now)
	s.windows[tokenID] = kept
	return true
}

func (s *Server) newSDKServer(tokenID int64) *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{Name: "vitawatt", Version: version.Get().Version}, nil)
	s.registerTools(server, tokenID)
	return server
}

func (s *Server) recordToolCall(ctx context.Context, tokenID int64, tool string) {
	if err := RecordUsage(ctx, s.db, tokenID, tool, s.clock.Now()); err != nil {
		s.log.Warn("record MCP tool usage", "tool", tool, "err", err)
	}
}

func (s *Server) localizer(lang string) i18n.Localizer {
	return s.bundle.For(strings.ToLower(strings.TrimSpace(lang)), s.location)
}
