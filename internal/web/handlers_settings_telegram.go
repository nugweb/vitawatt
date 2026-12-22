package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/telegram"
)

type telegramCategoryView struct {
	Key     string
	Label   string
	Checked bool
}

type telegramChatView struct {
	ChatID     int64
	Language   string
	PairedAt   string
	Categories []telegramCategoryView
}

type telegramSettingsView struct {
	Configured  bool
	NewCode     string
	ExpiresText string
	DailyHour   string
	Chats       []telegramChatView
}

var telegramCategorySpecs = []struct {
	Key   string
	Label string
}{
	{telegram.CategoryGrid, "settings.telegram.category.grid"},
	{telegram.CategoryBattery, "settings.telegram.category.battery"},
	{telegram.CategoryBatteryMode, "settings.telegram.category.battery_mode"},
	{telegram.CategoryConnection, "settings.telegram.category.connection"},
	{telegram.CategoryInverter, "settings.telegram.category.inverter"},
	{telegram.CategoryBMS, "settings.telegram.category.bms"},
	{telegram.CategoryTemperature, "settings.telegram.category.temperature"},
	{telegram.CategoryImbalance, "settings.telegram.category.imbalance"},
}

func (w *Web) handleSettingsTelegramPair(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if !w.opts.TelegramConfigured {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.telegram.error.not_configured", "", "", "")
		return
	}
	code, expires, err := telegram.CreatePairingCode(r.Context(), w.auth.DB(), w.auth.Now(), telegram.DefaultPairingTTL)
	if err != nil {
		w.opts.Log.Error("create telegram pairing code", "err", err)
		w.renderSettings(wr, r, user, http.StatusInternalServerError, "", "error.internal", "", "", "")
		return
	}
	l := w.r.NewPage(r, w.opts.Location, "").L
	w.renderSettings(wr, r, user, http.StatusOK, "telegram_code_created", "", "", "", "", func(v *settingsView) {
		v.Telegram.NewCode = code
		v.Telegram.ExpiresText = l.DateTime(expires)
	})
}

func parseTelegramChatID(raw string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	return id, err == nil && id != 0
}

func (w *Web) handleSettingsTelegramRevoke(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	chatID, ok := parseTelegramChatID(r.PostFormValue("chat_id"))
	if !ok {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	if err := telegram.RevokeChat(r.Context(), w.auth.DB(), chatID); err != nil && !errors.Is(err, telegram.ErrChatNotFound) {
		w.opts.Log.Error("revoke telegram chat", "err", err)
		w.renderSettings(wr, r, user, http.StatusInternalServerError, "", "error.internal", "", "", "")
		return
	}
	http.Redirect(wr, r, "/settings?notice=telegram_revoked", http.StatusSeeOther)
}

func (w *Web) handleSettingsTelegramPrefs(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	chatID, ok := parseTelegramChatID(r.PostFormValue("chat_id"))
	if !ok {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	prefs := telegram.ChatPrefs{}
	for _, cat := range telegram.Categories {
		prefs[cat] = r.PostFormValue("notify_"+cat) != ""
	}
	if err := telegram.SetPrefs(r.Context(), w.auth.DB(), chatID, prefs); err != nil {
		if errors.Is(err, telegram.ErrChatNotFound) {
			w.renderSettings(wr, r, user, http.StatusNotFound, "", "error.bad_request", "", "", "")
			return
		}
		w.opts.Log.Error("save telegram prefs", "err", err)
		w.renderSettings(wr, r, user, http.StatusInternalServerError, "", "error.internal", "", "", "")
		return
	}
	http.Redirect(wr, r, "/settings?notice=telegram_prefs_saved", http.StatusSeeOther)
}

func (w *Web) handleSettingsTelegramDaily(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	hour, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("daily_hour")))
	if err != nil || hour < 0 || hour > 23 {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.error.general", "", "", "")
		return
	}
	if err := w.auth.DB().SetSetting(r.Context(), "telegram_daily_hour", strconv.Itoa(hour)); err != nil {
		w.opts.Log.Error("save telegram daily hour", "err", err)
		w.renderSettings(wr, r, user, http.StatusInternalServerError, "", "error.internal", "", "", "")
		return
	}
	http.Redirect(wr, r, "/settings?notice=telegram_daily_saved", http.StatusSeeOther)
}
