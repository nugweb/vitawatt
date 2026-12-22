package web

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/order"
)

// ClientIP returns the effective client address without its port. The proxy
// middleware has already replaced RemoteAddr with the resolved client IP when
// the request came through a trusted proxy.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return strings.Trim(strings.TrimSpace(r.RemoteAddr), "[]")
	}
	return host
}

type authedHandler func(w http.ResponseWriter, r *http.Request, user auth.User, sess auth.Session)

func (w *Web) sessionToken(r *http.Request) string {
	https := auth.RequestHTTPS(r)
	if c, err := r.Cookie(auth.CookieName(https)); err == nil && c.Value != "" {
		return c.Value
	}
	if c, err := r.Cookie(auth.CookieName(!https)); err == nil {
		return c.Value
	}
	return ""
}

func (w *Web) currentUser(r *http.Request) (auth.User, auth.Session, error) {
	token := w.sessionToken(r)
	if token == "" {
		return auth.User{}, auth.Session{}, auth.ErrInvalidSession
	}
	return w.auth.ValidateSession(r.Context(), token, w.auth.Now())
}

func (w *Web) pageFor(r *http.Request, titleKey string, data map[string]any) *Page {
	p := w.r.NewPage(r, w.opts.Location, titleKey)
	p.Data = data
	return p
}

func (w *Web) renderAuthPage(wr http.ResponseWriter, r *http.Request, status int, page, titleKey string, data map[string]any, errorsKey string) {
	if data == nil {
		data = map[string]any{}
	}
	if errorsKey != "" {
		data["ErrorKey"] = errorsKey
	}
	p := w.pageFor(r, titleKey, data)
	if !auth.RequestHTTPS(r) {
		p.Banners = append(p.Banners, InsecureBanner(p.L))
	}
	w.r.Render(wr, status, page, p)
}

func (w *Web) renderError(wr http.ResponseWriter, r *http.Request, user auth.User, status int, key string) {
	if user.ID > 0 {
		r = withPagePrefs(r, user.Language, user.Timezone)
	}
	data := map[string]any{"Key": key, "Status": status}
	if user.ID > 0 {
		data["User"] = user
	}
	p := w.pageFor(r, "error.title", data)
	if user.ID > 0 {
		p.User = newPageUser(p.L, user)
	}
	if !auth.RequestHTTPS(r) {
		p.Banners = append(p.Banners, InsecureBanner(p.L))
	}
	w.r.Render(wr, status, "error", p)
}

func authErrorKey(err error) string {
	switch {
	case errors.Is(err, auth.ErrPasswordTooShort):
		return "auth.error.password_short"
	case errors.Is(err, auth.ErrPasswordCommon):
		return "auth.error.password_common"
	case errors.Is(err, auth.ErrUsernameTaken):
		return "auth.error.username_taken"
	case errors.Is(err, auth.ErrInvalidUsername):
		return "auth.error.username_invalid"
	case errors.Is(err, auth.ErrInvalidRole):
		return "auth.error.role_invalid"
	case errors.Is(err, auth.ErrInvalidLanguage):
		return "auth.error.language_invalid"
	case errors.Is(err, auth.ErrInvalidTimezone):
		return "auth.error.timezone_invalid"
	case errors.Is(err, auth.ErrSetupTokenInvalid):
		return "auth.error.setup_token_invalid"
	case errors.Is(err, auth.ErrSetupTokenExpired):
		return "auth.error.setup_token_expired"
	case errors.Is(err, auth.ErrSetupAlreadyDone):
		return "auth.error.setup_already_done"
	case errors.Is(err, auth.ErrResetTokenInvalid):
		return "auth.error.reset_token_invalid"
	case errors.Is(err, auth.ErrResetTokenExpired):
		return "auth.error.reset_token_expired"
	case errors.Is(err, auth.ErrWrongPassword):
		return "auth.error.password_wrong"
	case errors.Is(err, auth.ErrInvalidCode), errors.Is(err, auth.ErrTOTPNotStarted):
		return "auth.error.code_invalid"
	case errors.Is(err, auth.ErrTOTPAlreadyEnabled):
		return "auth.error.totp_enabled"
	case errors.Is(err, auth.ErrTOTPNotEnabled):
		return "auth.error.totp_disabled"
	case errors.Is(err, auth.ErrLastAdmin):
		return "auth.error.last_admin"
	case errors.Is(err, auth.ErrUserNotFound):
		return "auth.error.user_not_found"
	case errors.Is(err, auth.ErrForbidden):
		return "error.forbidden"
	case errors.Is(err, auth.ErrInvalidCredentials):
		return "auth.error.invalid_credentials"
	default:
		return "error.internal"
	}
}

func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.ContainsAny(next, "\\\r\n") {
		return "/"
	}
	return next
}

func parseFormID(r *http.Request, field string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue(field)), 10, 64)
	return id, err == nil && id > 0
}

func (w *Web) registerAuthRoutes(rt *Router) error {
	routes := []struct {
		pattern string
		policy  Policy
		handler http.Handler
	}{
		{"GET /{$}", PolicyPublic, http.HandlerFunc(w.handleIndex)},
		{"GET /setup", PolicyPublic, http.HandlerFunc(w.handleSetupGet)},
		{"POST /setup", PolicyPublic, http.HandlerFunc(w.handleSetupPost)},
		{"GET /login", PolicyPublic, http.HandlerFunc(w.handleLoginGet)},
		{"POST /login", PolicyPublic, http.HandlerFunc(w.handleLoginPost)},
		{"POST /logout", PolicyLogin, http.HandlerFunc(w.handleLogout)},
		{"GET /reset", PolicyPublic, http.HandlerFunc(w.handleResetGet)},
		{"POST /reset", PolicyPublic, http.HandlerFunc(w.handleResetPost)},
		{"GET /events/stream", PolicyLogin, w.authed(func(wr http.ResponseWriter, r *http.Request, _ auth.User, _ auth.Session) {
			w.handleHomeStream(wr, r)
		})},
		{"GET /learn", PolicyLogin, w.authed(func(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
			w.handleLearn(wr, r, user)
		})},
		{"GET /history", PolicyLogin, w.authed(w.handleHistory)},
		{"GET /battery", PolicyLogin, w.authed(w.handleBattery)},
		{"GET /inverter", PolicyLogin, w.authed(w.handleDeviceSettings)},
		{"GET /inverter/confirm", PolicyAdmin, w.authed(w.handleDeviceSettingsConfirm)},
		{"POST /inverter/change", PolicyAdmin, w.authed(w.handleDeviceSettingsChange)},
		{"GET /events", PolicyLogin, w.authed(w.handleEvents)},
		{"GET /export", PolicyLogin, w.authed(w.handleExport)},
		{"GET /export/download", PolicyLogin, w.authed(w.handleExportDownload)},
		{"GET /account", PolicyLogin, w.authed(w.handleAccount)},
		{"POST /account/preferences", PolicyLogin, w.authed(w.handleAccountPreferences)},
		{"GET /account/password", PolicyLogin, w.authed(w.handlePasswordGet)},
		{"POST /account/password", PolicyLogin, w.authed(w.handlePasswordPost)},
		{"GET /account/2fa", PolicyLogin, w.authed(w.handle2FAGet)},
		{"POST /account/2fa", PolicyLogin, w.authed(w.handle2FAPost)},
		{"POST /account/2fa/disable", PolicyLogin, w.authed(w.handle2FADisable)},
		{"POST /account/sessions/revoke", PolicyLogin, w.authed(w.handleSessionRevoke)},
		{"GET /admin/users", PolicyAdmin, w.authed(w.handleAdminUsers)},
		{"POST /admin/users", PolicyAdmin, w.authed(w.handleAdminCreateUser)},
		{"POST /admin/users/role", PolicyAdmin, w.authed(w.handleAdminRole)},
		{"POST /admin/users/status", PolicyAdmin, w.authed(w.handleAdminStatus)},
		{"POST /admin/users/delete", PolicyAdmin, w.authed(w.handleAdminDelete)},
		{"POST /admin/users/reset-password", PolicyAdmin, w.authed(w.handleAdminResetPassword)},
		{"POST /admin/settings/require-2fa", PolicyAdmin, w.authed(w.handleAdminRequire2FA)},
		{"GET /settings", PolicyAdmin, w.authed(w.handleSettings)},
		{"POST /settings/devices", PolicyAdmin, w.authed(w.handleSettingsDeviceSave)},
		{"POST /settings/devices/delete", PolicyAdmin, w.authed(w.handleSettingsDeviceDelete)},
		{"POST /settings/devices/test", PolicyAdmin, w.authed(w.handleSettingsDeviceTest)},
		{"POST /settings/thresholds", PolicyAdmin, w.authed(w.handleSettingsThresholds)},
		{"POST /settings/general", PolicyAdmin, w.authed(w.handleSettingsGeneral)},
		{"POST /settings/backup", PolicyAdmin, w.authed(w.handleSettingsBackup)},
		{"POST /settings/inverter-enabled", PolicyAdmin, w.authed(w.handleSettingsInverterEnabled)},
		{"POST /settings/telegram/pair", PolicyAdmin, w.authed(w.handleSettingsTelegramPair)},
		{"POST /settings/telegram/revoke", PolicyAdmin, w.authed(w.handleSettingsTelegramRevoke)},
		{"POST /settings/telegram/prefs", PolicyAdmin, w.authed(w.handleSettingsTelegramPrefs)},
		{"POST /settings/telegram/daily", PolicyAdmin, w.authed(w.handleSettingsTelegramDaily)},
		{"POST /settings/mcp/tokens", PolicyAdmin, w.authed(w.handleSettingsTokenCreate)},
		{"POST /settings/mcp/tokens/revoke", PolicyAdmin, w.authed(w.handleSettingsTokenRevoke)},
		{"POST /settings/mcp/enabled", PolicyAdmin, w.authed(w.handleSettingsMCPEnabled)},
		{"GET /wizard", PolicyAdmin, w.authed(w.handleWizard)},
		{"POST /wizard/basics", PolicyAdmin, w.authed(w.handleWizardBasics)},
		{"POST /wizard/demo", PolicyAdmin, w.authed(w.handleWizardDemo)},
		{"POST /wizard/bms", PolicyAdmin, w.authed(w.handleWizardBMS)},
		{"POST /wizard/inverter", PolicyAdmin, w.authed(w.handleWizardInverter)},
		{"POST /wizard/battery", PolicyAdmin, w.authed(w.handleWizardBattery)},
		{"POST /wizard/thresholds", PolicyAdmin, w.authed(w.handleWizardThresholds)},
		{"POST /wizard/finish", PolicyAdmin, w.authed(w.handleWizardFinish)},
	}
	for _, route := range routes {
		if err := rt.Handle(route.pattern, route.policy, route.handler); err != nil {
			return err
		}
	}
	return nil
}

func (w *Web) authed(fn authedHandler) http.Handler {
	return http.HandlerFunc(func(wr http.ResponseWriter, r *http.Request) {
		id := currentRouteIdentity(r)
		if !id.ok {
			w.renderError(wr, r, auth.User{}, http.StatusUnauthorized, "error.forbidden")
			return
		}
		fn(wr, r, id.user, id.sess)
	})
}

func (w *Web) handleIndex(wr http.ResponseWriter, r *http.Request) {
	exists, err := w.auth.AdminExists(r.Context())
	if err != nil {
		w.opts.Log.Error("check admin existence", "err", err)
		w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
		return
	}
	if !exists {
		http.Redirect(wr, r, "/setup", http.StatusFound)
		return
	}
	if user, _, err := w.currentUser(r); err == nil {
		w.renderHome(wr, r, user)
		return
	}
	http.Redirect(wr, r, "/login", http.StatusFound)
}

func (w *Web) handleSetupGet(wr http.ResponseWriter, r *http.Request) {
	exists, err := w.auth.AdminExists(r.Context())
	if err != nil {
		w.opts.Log.Error("check admin existence", "err", err)
		w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
		return
	}
	if exists {
		http.Redirect(wr, r, "/login", http.StatusFound)
		return
	}
	token := r.URL.Query().Get("token")
	errKey := ""
	if token == "" {
		errKey = "auth.error.setup_token_invalid"
	} else if err := w.auth.CheckSetupToken(r.Context(), token, time.Time{}); err != nil {
		errKey = authErrorKey(err)
	}
	w.renderAuthPage(wr, r, http.StatusOK, "setup", "auth.setup.title", map[string]any{
		"Token": token, "Timezone": w.instanceTimezoneName(),
	}, errKey)
}

func (w *Web) handleSetupPost(wr http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.renderAuthPage(wr, r, http.StatusBadRequest, "setup", "auth.setup.title", nil, "error.bad_request")
		return
	}
	token := r.PostFormValue("token")
	user, err := w.auth.CompleteSetup(r.Context(), token, auth.SetupInput{
		Username:    r.PostFormValue("username"),
		DisplayName: r.PostFormValue("display_name"),
		Password:    r.PostFormValue("password"),
		Language:    r.PostFormValue("language"),
		Timezone:    r.PostFormValue("timezone"),
	}, time.Time{}, ClientIP(r))
	if err != nil {
		w.renderAuthPage(wr, r, http.StatusBadRequest, "setup", "auth.setup.title", map[string]any{"Token": token}, authErrorKey(err))
		return
	}
	w.startSession(wr, r, user, false)
	http.Redirect(wr, r, "/", http.StatusSeeOther)
}

// startSession replaces the browser's session. remember carries over a
// "stay signed in" choice, for example across a password change.
func (w *Web) startSession(wr http.ResponseWriter, r *http.Request, user auth.User, remember bool) {
	newSession := w.auth.NewSession
	if remember {
		newSession = w.auth.NewRememberedSession
	}
	token, sess, err := newSession(r.Context(), user, ClientIP(r), r.UserAgent(), time.Time{})
	if err != nil {
		w.opts.Log.Error("create session", "err", err)
		return
	}
	https := auth.RequestHTTPS(r)
	http.SetCookie(wr, auth.SessionCookie(token, https, sess, w.auth.Now()))
}

func (w *Web) handleLoginGet(wr http.ResponseWriter, r *http.Request) {
	exists, err := w.auth.AdminExists(r.Context())
	if err != nil {
		w.opts.Log.Error("check admin existence", "err", err)
		w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
		return
	}
	if !exists {
		http.Redirect(wr, r, "/setup", http.StatusFound)
		return
	}
	if _, _, err := w.currentUser(r); err == nil {
		http.Redirect(wr, r, "/", http.StatusFound)
		return
	}
	next := safeNext(r.URL.Query().Get("next"))
	w.renderAuthPage(wr, r, http.StatusOK, "login", "auth.login.title", map[string]any{
		"Next": next, "ResetOK": r.URL.Query().Get("reset") == "1",
	}, "")
}

func (w *Web) handleLoginPost(wr http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.renderAuthPage(wr, r, http.StatusBadRequest, "login", "auth.login.title", nil, "error.bad_request")
		return
	}
	next := safeNext(r.PostFormValue("next"))
	res, err := w.auth.Login(r.Context(), auth.LoginInput{
		Username:      r.PostFormValue("username"),
		Password:      r.PostFormValue("password"),
		Code:          r.PostFormValue("code"),
		IP:            ClientIP(r),
		UserAgent:     r.UserAgent(),
		ExistingToken: w.sessionToken(r),
		Remember:      r.PostFormValue("remember") == "true",
		Now:           time.Time{},
	})
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			w.renderAuthPage(wr, r, http.StatusUnauthorized, "login", "auth.login.title", map[string]any{"Next": next}, "auth.error.invalid_credentials")
			return
		}
		w.opts.Log.Error("login", "err", err)
		w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
		return
	}
	https := auth.RequestHTTPS(r)
	http.SetCookie(wr, auth.SessionCookie(res.Token, https, res.Session, w.auth.Now()))
	if res.Pending2FA {
		http.Redirect(wr, r, "/account/2fa", http.StatusSeeOther)
		return
	}
	target := next
	if target == "/login" {
		target = "/"
	}
	http.Redirect(wr, r, target, http.StatusSeeOther) //nolint:gosec // target comes from safeNext, which only allows local paths
}

func (w *Web) handleLogout(wr http.ResponseWriter, r *http.Request) {
	_ = w.auth.RevokeSessionByToken(r.Context(), w.sessionToken(r), time.Time{}, ClientIP(r))
	http.SetCookie(wr, auth.ClearSessionCookie(auth.RequestHTTPS(r)))
	http.Redirect(wr, r, "/login", http.StatusSeeOther)
}

func (w *Web) handleResetGet(wr http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	w.renderAuthPage(wr, r, http.StatusOK, "reset", "auth.reset.title", map[string]any{"Token": token}, "")
}

func (w *Web) handleResetPost(wr http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.renderAuthPage(wr, r, http.StatusBadRequest, "reset", "auth.reset.title", nil, "error.bad_request")
		return
	}
	token := r.PostFormValue("token")
	password := r.PostFormValue("password")
	confirm := r.PostFormValue("confirm")
	if password != confirm {
		w.renderAuthPage(wr, r, http.StatusBadRequest, "reset", "auth.reset.title", map[string]any{"Token": token}, "auth.error.password_mismatch")
		return
	}
	if _, err := w.auth.ConsumeResetToken(r.Context(), token, password, time.Time{}, ClientIP(r)); err != nil {
		status := http.StatusBadRequest
		if !errors.Is(err, auth.ErrPasswordTooShort) && !errors.Is(err, auth.ErrPasswordCommon) {
			status = http.StatusUnauthorized
		}
		w.renderAuthPage(wr, r, status, "reset", "auth.reset.title", map[string]any{"Token": token}, authErrorKey(err))
		return
	}
	http.Redirect(wr, r, "/login?reset=1", http.StatusSeeOther)
}

func (w *Web) renderAccount(wr http.ResponseWriter, r *http.Request, user auth.User, sess auth.Session, status int, errorsKey string) {
	sessions, err := w.auth.ListSessions(r.Context(), user.ID, time.Time{})
	if err != nil {
		w.opts.Log.Error("list sessions", "err", err)
		w.renderError(wr, r, user, http.StatusInternalServerError, "error.internal")
		return
	}
	sessions = order.NewestFirst(sessions, func(s auth.Session) time.Time { return s.CreatedAt })
	remaining, _ := w.auth.RecoveryCodesRemaining(r.Context(), user.ID)
	instanceZone := w.instanceTimezoneNameFor(r.Context())
	l := w.r.NewPage(r, w.opts.Location, "").L
	timezoneDisplay := user.Timezone
	if timezoneDisplay == "" {
		timezoneDisplay = l.T("auth.account.timezone_following", "instance", instanceZone)
	}
	timezoneNote := ""
	if user.Timezone != "" && user.Timezone != instanceZone {
		timezoneNote = l.T("auth.account.timezone_mismatch", "account", user.Timezone, "instance", instanceZone)
	}
	w.renderAuthPage(wr, r, status, "account", "auth.account.title", map[string]any{
		"User": user, "Sessions": sessions, "CurrentSessionID": sess.ID,
		"Changed":             r.URL.Query().Get("changed") == "1",
		"PreferencesSaved":    r.URL.Query().Get("preferences") == "1",
		"RecoveryRemaining":   remaining,
		"InstanceTimezone":    instanceZone,
		"TimezoneDisplay":     timezoneDisplay,
		"TimezoneHint":        l.T("auth.account.timezone_hint", "instance", instanceZone),
		"FollowInstanceLabel": l.T("auth.account.follow_instance", "instance", instanceZone),
		"TimezoneNote":        timezoneNote,
	}, errorsKey)
}

func (w *Web) handleAccount(wr http.ResponseWriter, r *http.Request, user auth.User, sess auth.Session) {
	w.renderAccount(wr, r, user, sess, http.StatusOK, "")
}

func (w *Web) handleAccountPreferences(wr http.ResponseWriter, r *http.Request, user auth.User, sess auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderAccount(wr, r, user, sess, http.StatusBadRequest, "error.bad_request")
		return
	}
	timezone := r.PostFormValue("timezone")
	if r.PostFormValue("follow_instance") != "" {
		timezone = ""
	}
	updated, err := w.auth.UpdatePreferences(r.Context(), user, r.PostFormValue("language"), timezone, w.auth.Now(), ClientIP(r))
	if err != nil {
		w.renderAccount(wr, r, user, sess, http.StatusBadRequest, authErrorKey(err))
		return
	}
	http.SetCookie(wr, &http.Cookie{Name: langCookie, Value: updated.Language, Path: "/", MaxAge: 365 * 24 * 3600, SameSite: http.SameSiteLaxMode}) //nolint:gosec // non-sensitive preference cookie
	http.Redirect(wr, r, "/account?preferences=1", http.StatusSeeOther)
}

func (w *Web) handlePasswordGet(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	w.renderAuthPage(wr, r, http.StatusOK, "account_password", "auth.password.title", map[string]any{"User": user}, "")
}

func (w *Web) handlePasswordPost(wr http.ResponseWriter, r *http.Request, user auth.User, sess auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderAuthPage(wr, r, http.StatusBadRequest, "account_password", "auth.password.title", map[string]any{"User": user}, "error.bad_request")
		return
	}
	current := r.PostFormValue("current_password")
	next := r.PostFormValue("new_password")
	if next != r.PostFormValue("confirm_password") {
		w.renderAuthPage(wr, r, http.StatusBadRequest, "account_password", "auth.password.title", map[string]any{"User": user}, "auth.error.password_mismatch")
		return
	}
	if err := w.auth.ChangePassword(r.Context(), user, current, next, time.Time{}, ClientIP(r)); err != nil {
		w.renderAuthPage(wr, r, http.StatusBadRequest, "account_password", "auth.password.title", map[string]any{"User": user}, authErrorKey(err))
		return
	}
	updated, err := w.auth.GetUser(r.Context(), user.ID)
	if err != nil {
		w.opts.Log.Error("reload user", "err", err)
		w.renderError(wr, r, user, http.StatusInternalServerError, "error.internal")
		return
	}
	w.startSession(wr, r, updated, sess.Remember)
	http.Redirect(wr, r, "/account?changed=1", http.StatusSeeOther)
}

func (w *Web) render2FA(wr http.ResponseWriter, r *http.Request, status int, user auth.User, errKey string, recoveryCodes []string) {
	data := map[string]any{"User": user, "Enabled": user.TOTPEnabled, "RecoveryCodes": recoveryCodes}
	if user.TOTPEnabled {
		remaining, _ := w.auth.RecoveryCodesRemaining(r.Context(), user.ID)
		data["RecoveryRemaining"] = remaining
	} else if secret, uri, err := w.auth.BeginTOTPSetup(r.Context(), user.ID, time.Time{}); err == nil {
		data["Secret"] = secret
		data["URI"] = uri
	}
	w.renderAuthPage(wr, r, status, "account_2fa", "auth.twofa.title", data, errKey)
}

func (w *Web) handle2FAGet(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	w.render2FA(wr, r, http.StatusOK, user, "", nil)
}

func (w *Web) handle2FAPost(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.render2FA(wr, r, http.StatusBadRequest, user, "error.bad_request", nil)
		return
	}
	codes, err := w.auth.EnableTOTP(r.Context(), user.ID, r.PostFormValue("code"), time.Time{}, ClientIP(r))
	if err != nil {
		w.render2FA(wr, r, http.StatusBadRequest, user, authErrorKey(err), nil)
		return
	}
	updated, err := w.auth.GetUser(r.Context(), user.ID)
	if err != nil {
		w.opts.Log.Error("reload user", "err", err)
		w.renderError(wr, r, user, http.StatusInternalServerError, "error.internal")
		return
	}
	w.render2FA(wr, r, http.StatusOK, updated, "", codes)
}

func (w *Web) handle2FADisable(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.render2FA(wr, r, http.StatusBadRequest, user, "error.bad_request", nil)
		return
	}
	if err := w.auth.DisableTOTP(r.Context(), user.ID, r.PostFormValue("code"), time.Time{}, ClientIP(r)); err != nil {
		w.render2FA(wr, r, http.StatusBadRequest, user, authErrorKey(err), nil)
		return
	}
	http.Redirect(wr, r, "/account/2fa", http.StatusSeeOther)
}

func (w *Web) handleSessionRevoke(wr http.ResponseWriter, r *http.Request, user auth.User, sess auth.Session) {
	if err := r.ParseForm(); err != nil {
		http.Redirect(wr, r, "/account", http.StatusSeeOther)
		return
	}
	id, ok := parseFormID(r, "session_id")
	if !ok {
		w.renderAuthPage(wr, r, http.StatusBadRequest, "account", "auth.account.title", map[string]any{"User": user}, "error.bad_request")
		return
	}
	if err := w.auth.RevokeSessionByID(r.Context(), user, id, time.Time{}, ClientIP(r)); err != nil {
		w.opts.Log.Error("revoke session", "err", err)
	}
	if id == sess.ID {
		http.SetCookie(wr, auth.ClearSessionCookie(auth.RequestHTTPS(r)))
		http.Redirect(wr, r, "/login", http.StatusSeeOther)
		return
	}
	http.Redirect(wr, r, "/account", http.StatusSeeOther)
}

func (w *Web) renderAdminUsers(wr http.ResponseWriter, r *http.Request, status int, user auth.User, errKey string) {
	users, err := w.auth.ListUsers(r.Context())
	if err != nil {
		w.opts.Log.Error("list users", "err", err)
		w.renderError(wr, r, user, http.StatusInternalServerError, "error.internal")
		return
	}
	required, _ := w.auth.Require2FA(r.Context())
	instanceZone := w.instanceTimezoneNameFor(r.Context())
	l := w.r.NewPage(r, w.opts.Location, "").L
	w.renderAuthPage(wr, r, status, "admin_users", "auth.admin_users.title", map[string]any{
		"User": user, "Users": users, "Require2FA": required,
		"InstanceTimezone": instanceZone,
		"TimezoneHint":     l.T("auth.admin_users.timezone_hint", "instance", instanceZone),
	}, errKey)
}

func (w *Web) handleAdminUsers(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	w.renderAdminUsers(wr, r, http.StatusOK, user, "")
}

func (w *Web) handleAdminCreateUser(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderAdminUsers(wr, r, http.StatusBadRequest, user, "error.bad_request")
		return
	}
	_, err := w.auth.CreateUser(r.Context(), user, auth.NewUserInput{
		Username:    r.PostFormValue("username"),
		DisplayName: r.PostFormValue("display_name"),
		Password:    r.PostFormValue("password"),
		Role:        r.PostFormValue("role"),
		Language:    r.PostFormValue("language"),
		Timezone:    r.PostFormValue("timezone"),
	}, time.Time{}, ClientIP(r))
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, auth.ErrForbidden) {
			status = http.StatusForbidden
		}
		w.renderAdminUsers(wr, r, status, user, authErrorKey(err))
		return
	}
	http.Redirect(wr, r, "/admin/users", http.StatusSeeOther)
}

func (w *Web) handleAdminRole(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderAdminUsers(wr, r, http.StatusBadRequest, user, "error.bad_request")
		return
	}
	id, ok := parseFormID(r, "user_id")
	if !ok {
		w.renderAdminUsers(wr, r, http.StatusBadRequest, user, "error.bad_request")
		return
	}
	if err := w.auth.UpdateRole(r.Context(), user, id, r.PostFormValue("role"), time.Time{}, ClientIP(r)); err != nil {
		status, key := adminActionError(err)
		w.renderAdminUsers(wr, r, status, user, key)
		return
	}
	http.Redirect(wr, r, "/admin/users", http.StatusSeeOther)
}

func adminActionError(err error) (int, string) {
	if errors.Is(err, auth.ErrForbidden) {
		return http.StatusForbidden, authErrorKey(err)
	}
	return http.StatusBadRequest, authErrorKey(err)
}

func (w *Web) handleAdminStatus(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderAdminUsers(wr, r, http.StatusBadRequest, user, "error.bad_request")
		return
	}
	id, ok := parseFormID(r, "user_id")
	if !ok {
		w.renderAdminUsers(wr, r, http.StatusBadRequest, user, "error.bad_request")
		return
	}
	disabled := r.PostFormValue("disabled") == "true" || r.PostFormValue("disabled") == "1"
	if err := w.auth.SetUserDisabled(r.Context(), user, id, disabled, time.Time{}, ClientIP(r)); err != nil {
		status, key := adminActionError(err)
		w.renderAdminUsers(wr, r, status, user, key)
		return
	}
	http.Redirect(wr, r, "/admin/users", http.StatusSeeOther)
}

func (w *Web) handleAdminDelete(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderAdminUsers(wr, r, http.StatusBadRequest, user, "error.bad_request")
		return
	}
	id, ok := parseFormID(r, "user_id")
	if !ok {
		w.renderAdminUsers(wr, r, http.StatusBadRequest, user, "error.bad_request")
		return
	}
	if err := w.auth.DeleteUser(r.Context(), user, id, time.Time{}, ClientIP(r)); err != nil {
		status, key := adminActionError(err)
		w.renderAdminUsers(wr, r, status, user, key)
		return
	}
	http.Redirect(wr, r, "/admin/users", http.StatusSeeOther)
}

func (w *Web) handleAdminResetPassword(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderAdminUsers(wr, r, http.StatusBadRequest, user, "error.bad_request")
		return
	}
	id, ok := parseFormID(r, "user_id")
	if !ok {
		w.renderAdminUsers(wr, r, http.StatusBadRequest, user, "error.bad_request")
		return
	}
	if err := w.auth.ResetPasswordByAdmin(r.Context(), user, id, r.PostFormValue("password"), time.Time{}, ClientIP(r)); err != nil {
		status, key := adminActionError(err)
		w.renderAdminUsers(wr, r, status, user, key)
		return
	}
	http.Redirect(wr, r, "/admin/users", http.StatusSeeOther)
}

func (w *Web) handleAdminRequire2FA(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderAdminUsers(wr, r, http.StatusBadRequest, user, "error.bad_request")
		return
	}
	required := r.PostFormValue("required") == "true" || r.PostFormValue("required") == "1"
	if err := w.auth.SetRequire2FA(r.Context(), user, required, time.Time{}, ClientIP(r)); err != nil {
		status, key := adminActionError(err)
		w.renderAdminUsers(wr, r, status, user, key)
		return
	}
	http.Redirect(wr, r, "/admin/users", http.StatusSeeOther)
}
