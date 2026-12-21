package web

import (
	"context"
	"errors"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/telegram"
)

type thresholdFieldView struct {
	Name  string
	Label string
	Hint  string
	Value string
}

type thresholdSpec struct {
	Name    string
	Setting string
	Label   string
	Hint    string
}

var thresholdSpecs = []thresholdSpec{
	{"soc_low", events.SettingSOCLow, "settings.threshold.soc_low", "settings.threshold.soc_low_hint"},
	{"soc_recover", events.SettingSOCRecover, "settings.threshold.soc_recover", "settings.threshold.soc_recover_hint"},
	{"cell_delta_mv", events.SettingCellDeltaMV, "settings.threshold.cell_delta", "settings.threshold.cell_delta_hint"},
	{"stabilize_seconds", events.SettingStabilizeSeconds, "settings.threshold.stabilize", "settings.threshold.stabilize_hint"},
	{"inverter_temp_c", events.SettingInverterTempC, "settings.threshold.inverter_temp", "settings.threshold.inverter_temp_hint"},
	{"bms_temp_c", events.SettingBMSTempC, "settings.threshold.bms_temp", "settings.threshold.bms_temp_hint"},
	{"battery_critical_v", events.SettingBatteryCriticalV, "settings.threshold.critical_v", "settings.threshold.critical_v_hint"},
	{"battery_full_soc", events.SettingBatteryFullSOC, "settings.threshold.full_soc", "settings.threshold.full_soc_hint"},
	{"disconnected_seconds", events.SettingDisconnectedSec, "settings.threshold.disconnected", "settings.threshold.disconnected_hint"},
}

func formatThresholdValue(v float64) string {
	if v == math.Trunc(v) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func thresholdFieldValues(t events.Thresholds) map[string]float64 {
	return map[string]float64{
		"soc_low":              t.SOCLow,
		"soc_recover":          t.SOCRecover,
		"cell_delta_mv":        t.CellDeltaV * 1000,
		"stabilize_seconds":    t.Stabilize.Seconds(),
		"inverter_temp_c":      t.InverterTempC,
		"bms_temp_c":           t.BMSTempC,
		"battery_critical_v":   t.BatteryCriticalV,
		"battery_full_soc":     t.BatteryFullSOC,
		"disconnected_seconds": t.DisconnectedAfter.Seconds(),
	}
}

func (w *Web) thresholdFields(ctx context.Context, l i18nLocalizer) []thresholdFieldView {
	vals := thresholdFieldValues(events.LoadThresholds(ctx, w.auth.DB()))
	fields := make([]thresholdFieldView, 0, len(thresholdSpecs))
	for _, spec := range thresholdSpecs {
		fields = append(fields, thresholdFieldView{
			Name:  spec.Name,
			Label: l.T(spec.Label),
			Hint:  l.T(spec.Hint),
			Value: formatThresholdValue(vals[spec.Name]),
		})
	}
	return fields
}

func saveThresholds(ctx context.Context, db interface {
	SetSetting(context.Context, string, string) error
}, form func(string) string) error {
	values := make(map[string]string, len(thresholdSpecs))
	for _, spec := range thresholdSpecs {
		raw := strings.TrimSpace(form(spec.Name))
		if raw == "" {
			return errBadThreshold
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || v <= 0 {
			return errBadThreshold
		}
		if (spec.Name == "soc_low" || spec.Name == "soc_recover" || spec.Name == "battery_full_soc") && v > 100 {
			return errBadThreshold
		}
		values[spec.Setting] = raw
	}
	low, _ := strconv.ParseFloat(values[events.SettingSOCLow], 64)
	rec, _ := strconv.ParseFloat(values[events.SettingSOCRecover], 64)
	if rec < low {
		return errBadThreshold
	}
	for k, v := range values {
		if err := db.SetSetting(ctx, k, v); err != nil {
			return err
		}
	}
	return nil
}

var errBadThreshold = errors.New("invalid threshold value")

type deviceParamView struct {
	Key   string
	Value string
}

type deviceView struct {
	ID      string
	Name    string
	Kind    string
	Driver  string
	Address string
	Port    string
	Baud    string
	Params  []deviceParamView
}

type langOption struct {
	Value string
	Label string
}

type settingsView struct {
	Devices            []deviceView
	Thresholds         []thresholdFieldView
	RetentionDays      string
	BackupKeep         string
	DefaultLanguage    string
	Languages          []langOption
	TelegramConfigured bool
	Demo               bool
	DemoSetting        bool
	Notice             string
	Error              string
	TestResult         string
	TestError          string
	BackupPath         string
	InverterEnabled    bool
	Telegram           telegramSettingsView
	MCP                mcpSettingsView
}

func (w *Web) buildSettingsView(ctx context.Context, r *http.Request, user auth.User, notice, errKey, testResult, testErr, backupPath string) settingsView {
	pLang := w.r.NewPage(r, w.opts.Location, "").L
	v := settingsView{
		Thresholds:         w.thresholdFields(ctx, pLang),
		TelegramConfigured: w.opts.TelegramConfigured,
		Demo:               w.opts.Demo,
		TestResult:         testResult,
		TestError:          testErr,
		BackupPath:         backupPath,
	}
	if notice != "" {
		v.Notice = pLang.T("settings.notice." + notice)
	}
	if errKey != "" {
		v.Error = pLang.T(errKey)
	}
	if list, err := device.List(ctx, w.auth.DB()); err == nil {
		for _, d := range list {
			dv := deviceView{
				ID: d.ID, Name: d.Name, Kind: string(d.Kind), Driver: d.Driver,
				Address: d.Params["address"], Port: d.Params["port"], Baud: d.Params["baud"],
			}
			for _, k := range device.SortedParamKeys(d.Params) {
				if k == "address" || k == "port" || k == "baud" {
					continue
				}
				dv.Params = append(dv.Params, deviceParamView{Key: k, Value: d.Params[k]})
			}
			v.Devices = append(v.Devices, dv)
		}
	}
	if days, err := history.RetentionDays(ctx, w.auth.DB()); err == nil {
		v.RetentionDays = strconv.Itoa(days)
	}
	if keep, err := history.BackupKeep(ctx, w.auth.DB()); err == nil {
		v.BackupKeep = strconv.Itoa(keep)
	}
	v.DefaultLanguage = "en"
	if raw, ok, err := w.auth.DB().GetSetting(ctx, "default_language"); err == nil && ok {
		v.DefaultLanguage = raw
	}
	if raw, ok, err := w.auth.DB().GetSetting(ctx, "demo_mode"); err == nil && ok && raw == "true" {
		v.DemoSetting = true
	}
	for _, lang := range pLang.Languages() {
		v.Languages = append(v.Languages, langOption{Value: lang, Label: pLang.LanguageName(lang)})
	}
	if raw, ok, err := w.auth.DB().GetSetting(ctx, "inverter_changes_enabled"); err == nil && ok && raw == "true" {
		v.InverterEnabled = true
	}
	v.Telegram.Configured = w.opts.TelegramConfigured
	v.Telegram.DailyHour = strconv.Itoa(telegram.LoadDailyHour(ctx, w.auth.DB()))
	if chats, err := telegram.ListChats(ctx, w.auth.DB()); err == nil {
		for _, chat := range chats {
			cv := telegramChatView{
				ChatID:   chat.ChatID,
				Language: chat.Language,
				PairedAt: pLang.DateTime(chat.PairedAt),
			}
			for _, spec := range telegramCategorySpecs {
				cv.Categories = append(cv.Categories, telegramCategoryView{
					Key:     spec.Key,
					Label:   pLang.T(spec.Label),
					Checked: chat.Prefs.Enabled(spec.Key),
				})
			}
			v.Telegram.Chats = append(v.Telegram.Chats, cv)
		}
	}
	v.MCP = w.populateMCPSettings(ctx, pLang)
	return v
}

func (w *Web) renderSettings(wr http.ResponseWriter, r *http.Request, user auth.User, status int, notice, errKey, testResult, testErr, backupPath string, extra ...func(*settingsView)) {
	p := w.r.NewPage(r, w.opts.Location, "settings.title")
	p.Current = "settings"
	p.Nav = buildNav(w.navItems(p.L, user.IsAdmin()))
	if !auth.RequestHTTPS(r) {
		p.Banners = append(p.Banners, InsecureBanner(p.L))
	}
	view := w.buildSettingsView(r.Context(), r, user, notice, errKey, testResult, testErr, backupPath)
	for _, fn := range extra {
		fn(&view)
	}
	p.Data = view
	w.r.Render(wr, status, "settings", p)
}

func (w *Web) handleSettings(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	w.renderSettings(wr, r, user, http.StatusOK, r.URL.Query().Get("notice"), r.URL.Query().Get("error"), "", "", "")
}

func (w *Web) applyDevices(ctx context.Context) {
	if w.opts.DeviceApplier == nil || w.auth == nil || w.auth.DB() == nil {
		return
	}
	list, err := device.List(ctx, w.auth.DB())
	if err != nil {
		w.opts.Log.Error("list devices for collector", "err", err)
		return
	}
	if err := w.opts.DeviceApplier.Apply(ctx, list); err != nil {
		w.opts.Log.Error("apply devices to collector", "err", err)
	}
}

func (w *Web) defaultDeviceName(r *http.Request, kind device.Kind) string {
	switch kind {
	case device.KindBMS:
		return w.r.NewPage(r, w.opts.Location, "").L.T("device.default_name.bms")
	case device.KindInverter:
		return w.r.NewPage(r, w.opts.Location, "").L.T("device.default_name.inverter")
	default:
		return ""
	}
}

func (w *Web) handleSettingsDeviceSave(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	params := map[string]string{}
	address := strings.TrimSpace(r.PostFormValue("address"))
	port := strings.TrimSpace(r.PostFormValue("port"))
	baud := strings.TrimSpace(r.PostFormValue("baud"))
	if address != "" {
		params["address"] = address
	}
	if port != "" {
		params["port"] = port
	}
	if baud != "" {
		params["baud"] = baud
	}
	kind := device.Kind(r.PostFormValue("kind"))
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		name = w.defaultDeviceName(r, kind)
	}
	cfg := device.Config{
		ID:     strings.TrimSpace(r.PostFormValue("id")),
		Name:   name,
		Kind:   kind,
		Driver: r.PostFormValue("driver"),
		Params: params,
	}
	if _, err := device.Save(r.Context(), w.auth.DB(), cfg, w.auth.Now()); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.error.device", "", "", "")
		return
	}
	w.applyDevices(r.Context())
	http.Redirect(wr, r, "/settings?notice=device_saved", http.StatusSeeOther)
}

func (w *Web) handleSettingsDeviceDelete(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	id := strings.TrimSpace(r.PostFormValue("id"))
	if err := device.Delete(r.Context(), w.auth.DB(), id); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.error.device", "", "", "")
		return
	}
	w.applyDevices(r.Context())
	http.Redirect(wr, r, "/settings?notice=device_deleted", http.StatusSeeOther)
}

func (w *Web) handleSettingsDeviceTest(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	id := strings.TrimSpace(r.PostFormValue("id"))
	cfg, err := device.Get(r.Context(), w.auth.DB(), id)
	if err != nil {
		w.renderSettings(wr, r, user, http.StatusNotFound, "", "settings.error.device", "", "", "")
		return
	}
	values, err := w.opts.Devices.Tester.TestRead(r.Context(), cfg)
	if err != nil {
		key := "settings.error.test_failed"
		switch {
		case errors.Is(err, device.ErrUnsupportedDriver):
			key = "settings.error.test_unsupported"
		case errors.Is(err, device.ErrNoPort):
			key = "settings.error.test_port"
		}
		pl := w.r.NewPage(r, w.opts.Location, "").L
		w.renderSettings(wr, r, user, http.StatusOK, "", "", "", pl.T(key), "")
		return
	}
	pl := w.r.NewPage(r, w.opts.Location, "").L
	w.renderSettings(wr, r, user, http.StatusOK, "", "", formatTestResult(pl, values), "", "")
}

func formatTestResult(l i18nLocalizer, values map[metric.ID]float64) string {
	parts := make([]string, 0, 3)
	if v, ok := values[metric.BMSSOC]; ok {
		parts = append(parts, l.T("settings.test.soc", "value", l.Quantity(v, 0, "%")))
	}
	if v, ok := values[metric.BMSVoltage]; ok {
		parts = append(parts, l.T("settings.test.voltage", "value", l.Quantity(v, 1, "V")))
	}
	if v, ok := values[metric.PVPower]; ok {
		parts = append(parts, l.T("settings.test.solar", "value", l.Power(v)))
	}
	if len(parts) == 0 {
		return l.T("settings.test.ok")
	}
	return l.T("settings.test.ok") + " " + strings.Join(parts, ", ")
}

func (w *Web) handleSettingsThresholds(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	if err := saveThresholds(r.Context(), w.auth.DB(), r.PostFormValue); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.error.threshold", "", "", "")
		return
	}
	http.Redirect(wr, r, "/settings?notice=thresholds_saved", http.StatusSeeOther)
}

func (w *Web) handleSettingsGeneral(wr http.ResponseWriter, r *http.Request, user auth.User, sess auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	ctx := r.Context()
	lang := r.PostFormValue("default_language")
	if lang != "en" && lang != "id" {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.error.general", "", "", "")
		return
	}
	days, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("retention_days")))
	if err != nil || days < 1 {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.error.general", "", "", "")
		return
	}
	keep, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("backup_keep")))
	if err != nil || keep < 1 {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.error.general", "", "", "")
		return
	}
	if err := w.auth.DB().SetSetting(ctx, "default_language", lang); err != nil {
		w.opts.Log.Error("save default language", "err", err)
		w.renderSettings(wr, r, user, http.StatusInternalServerError, "", "error.internal", "", "", "")
		return
	}
	if err := history.SetRetentionDays(ctx, w.auth.DB(), days); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.error.general", "", "", "")
		return
	}
	if err := history.SetBackupKeep(ctx, w.auth.DB(), keep); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "settings.error.general", "", "", "")
		return
	}
	demoVal := "false"
	if r.PostFormValue("demo_mode") != "" {
		demoVal = "true"
	}
	if err := w.auth.DB().SetSetting(ctx, "demo_mode", demoVal); err != nil {
		w.opts.Log.Error("save demo mode", "err", err)
		w.renderSettings(wr, r, user, http.StatusInternalServerError, "", "error.internal", "", "", "")
		return
	}
	_, _ = w.auth.UpdatePreferences(ctx, user, lang, user.Timezone, w.auth.Now(), ClientIP(r))
	_ = sess
	http.Redirect(wr, r, "/settings?notice=general_saved", http.StatusSeeOther)
}

func (w *Web) handleSettingsBackup(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	path, err := history.Backup(r.Context(), w.auth.DB(), history.BackupOptions{})
	if err != nil {
		w.opts.Log.Error("backup", "err", err)
		w.renderSettings(wr, r, user, http.StatusInternalServerError, "", "settings.error.backup", "", "", "")
		return
	}
	w.renderSettings(wr, r, user, http.StatusOK, "backup_done", "", "", "", filepath.Base(path))
}
