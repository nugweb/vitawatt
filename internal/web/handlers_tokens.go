package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/mcp"
)

type mcpTokenView struct {
	ID         int64
	Name       string
	CreatedAt  string
	ExpiresAt  string
	LastUsedAt string
	Revoked    bool
	RevokedAt  string
	UsageCount int
}

type mcpSettingsView struct {
	Enabled  bool
	NewToken string
	Tokens   []mcpTokenView
}

func (w *Web) populateMCPSettings(ctx context.Context, l i18nLocalizer) mcpSettingsView {
	v := mcpSettingsView{Enabled: mcp.Enabled(ctx, w.auth.DB())}
	tokens, err := mcp.ListTokens(ctx, w.auth.DB())
	if err != nil {
		w.opts.Log.Error("list MCP tokens", "err", err)
		return v
	}
	for _, t := range tokens {
		tv := mcpTokenView{
			ID: t.ID, Name: t.Name, CreatedAt: l.DateTime(t.CreatedAt),
			Revoked: t.RevokedAt != nil,
		}
		if t.ExpiresAt != nil {
			tv.ExpiresAt = l.DateTime(*t.ExpiresAt)
		}
		if t.LastUsedAt != nil {
			tv.LastUsedAt = l.DateTime(*t.LastUsedAt)
		}
		if t.RevokedAt != nil {
			tv.RevokedAt = l.DateTime(*t.RevokedAt)
		}
		if n, err := mcp.UsageCount(ctx, w.auth.DB(), t.ID); err == nil {
			tv.UsageCount = n
		}
		v.Tokens = append(v.Tokens, tv)
	}
	return v
}

func (w *Web) handleSettingsTokenCreate(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.mcp.error.name", "", "", "")
		return
	}
	var expires *time.Time
	if raw := strings.TrimSpace(r.PostFormValue("expires")); raw != "" {
		day, err := time.ParseInLocation("2006-01-02", raw, w.opts.Location)
		if err != nil {
			w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.mcp.error.expiry", "", "", "")
			return
		}
		end := day.Add(24*time.Hour - time.Second)
		if !end.After(w.auth.Now()) {
			w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.mcp.error.expiry", "", "", "")
			return
		}
		expires = &end
	}
	rawToken, _, err := mcp.CreateToken(r.Context(), w.auth.DB(), name, expires, w.auth.Now())
	if err != nil {
		status := http.StatusInternalServerError
		key := "error.internal"
		switch {
		case errors.Is(err, mcp.ErrTokenExpiry):
			status, key = http.StatusBadRequest, "settings.mcp.error.expiry"
		case errors.Is(err, mcp.ErrTokenName):
			status, key = http.StatusBadRequest, "settings.mcp.error.name"
		}
		w.opts.Log.Error("create MCP token", "err", err)
		w.renderSettings(wr, r, user, status, "", key, "", "", "")
		return
	}
	w.renderSettings(wr, r, user, http.StatusOK, "mcp_token_created", "", "", "", "", func(v *settingsView) {
		v.MCP.NewToken = rawToken
	})
}

func (w *Web) handleSettingsTokenRevoke(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	id, ok := parseFormID(r, "token_id")
	if !ok {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	if err := mcp.RevokeToken(r.Context(), w.auth.DB(), id, w.auth.Now()); err != nil {
		w.opts.Log.Error("revoke MCP token", "err", err)
		w.renderSettings(wr, r, user, http.StatusInternalServerError, "", "error.internal", "", "", "")
		return
	}
	http.Redirect(wr, r, "/settings?notice=mcp_token_revoked", http.StatusSeeOther)
}

func (w *Web) handleSettingsMCPEnabled(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	on := r.PostFormValue("enabled") != ""
	if err := mcp.SetEnabled(r.Context(), w.auth.DB(), on); err != nil {
		w.opts.Log.Error("save MCP switch", "err", err)
		w.renderSettings(wr, r, user, http.StatusInternalServerError, "", "error.internal", "", "", "")
		return
	}
	http.Redirect(wr, r, "/settings?notice=mcp_settings_saved", http.StatusSeeOther)
}
