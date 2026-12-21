package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/telegram"
)

func TestTelegramSettingsPairPrefsDailyAndRevoke(t *testing.T) {
	const secret = "999999:DO-NOT-RENDER-THIS-TOKEN"
	t.Setenv("VITAWATT_TELEGRAM_TOKEN", secret)
	h := newAuthHarnessWithWeb(t, auth.Options{}, func(opts *Options) {
		opts.TelegramConfigured = true
	})
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")

	rec := h.request(http.MethodGet, "http://example.test/settings", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"Create pairing code", "Daily summary hour", "No chats are paired yet"} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page missing %q", want)
		}
	}
	if strings.Contains(body, secret) {
		t.Fatal("Telegram token leaked into settings HTML")
	}

	rec = h.request(http.MethodPost, "http://example.test/settings/telegram/pair", url.Values{}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("pair = %d body=%s", rec.Code, rec.Body.String())
	}
	body = rec.Body.String()
	if strings.Contains(body, secret) {
		t.Fatal("Telegram token leaked into pairing HTML")
	}
	m := regexp.MustCompile(`Pairing code: ([A-Z2-9]{4}-[A-Z2-9]{4})`).FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("pairing code not shown once in response:\n%s", body)
	}
	chat, err := telegram.PairWithCode(context.Background(), h.db, m[1], 12345, time.Now())
	if err != nil || chat.ChatID != 12345 {
		t.Fatalf("pairing code did not work: %+v, %v", chat, err)
	}

	rec = h.request(http.MethodGet, "http://example.test/settings", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "12345") {
		t.Fatalf("paired chat not listed: %d %s", rec.Code, rec.Body.String())
	}
	rec = h.request(http.MethodPost, "http://example.test/settings/telegram/prefs", url.Values{
		"chat_id": {"12345"}, "notify_battery": {"true"}, "notify_bms": {"true"},
	}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?notice=telegram_prefs_saved" {
		t.Fatalf("prefs = %d loc=%s", rec.Code, rec.Header().Get("Location"))
	}
	chat, err = telegram.GetChat(context.Background(), h.db, 12345)
	if err != nil {
		t.Fatal(err)
	}
	if chat.Prefs.Enabled(telegram.CategoryGrid) || !chat.Prefs.Enabled(telegram.CategoryBattery) || !chat.Prefs.Enabled(telegram.CategoryBMS) {
		t.Errorf("prefs = %+v", chat.Prefs)
	}

	rec = h.request(http.MethodPost, "http://example.test/settings/telegram/daily", url.Values{"daily_hour": {"21"}}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?notice=telegram_daily_saved" {
		t.Fatalf("daily hour = %d loc=%s", rec.Code, rec.Header().Get("Location"))
	}
	if got := telegram.LoadDailyHour(context.Background(), h.db); got != 21 {
		t.Errorf("daily hour = %d, want 21", got)
	}
	rec = h.request(http.MethodPost, "http://example.test/settings/telegram/daily", url.Values{"daily_hour": {"99"}}, cookie)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid daily hour status = %d, want 400", rec.Code)
	}

	rec = h.request(http.MethodPost, "http://example.test/settings/telegram/revoke", url.Values{"chat_id": {"12345"}}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?notice=telegram_revoked" {
		t.Fatalf("revoke = %d loc=%s", rec.Code, rec.Header().Get("Location"))
	}
	if chats, err := telegram.ListChats(context.Background(), h.db); err != nil || len(chats) != 0 {
		t.Fatalf("chats after revoke = %+v, %v", chats, err)
	}
}

func TestTelegramSettingsDisabledWithoutToken(t *testing.T) {
	h := newAuthHarnessWithWeb(t, auth.Options{}, nil)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	rec := h.request(http.MethodGet, "http://example.test/settings", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Telegram is off") {
		t.Fatalf("settings without token = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Create pairing code") {
		t.Error("pairing button should be hidden when Telegram is not configured")
	}
}
