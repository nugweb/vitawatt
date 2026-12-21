package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/settings"
)

type inverterOptionView struct {
	Value    string
	Label    string
	Selected bool
}

type inverterSettingView struct {
	Key          string
	Label        string
	Impact       string
	Kind         string
	Unit         string
	Current      string
	CurrentLabel string
	CurrentError string
	Min          string
	Max          string
	Step         string
	Options      []inverterOptionView
	CanChange    bool
	ShowForm     bool
	ShowDisabled bool
	Reasons      []string
}

type inverterDeviceView struct {
	ID       string
	Name     string
	Driver   string
	Model    string
	Error    string
	Settings []inverterSettingView
}

type inverterConfirmationView struct {
	Device     string
	DeviceName string
	Setting    string
	Label      string
	Impact     string
	OldValue   string
	OldLabel   string
	NewValue   string
	NewLabel   string
	HasTOTP    bool
}

type deviceSettingsView struct {
	Devices      []inverterDeviceView
	Enabled      bool
	IsAdmin      bool
	UserTOTP     bool
	Notice       string
	Error        string
	Confirmation *inverterConfirmationView
}

func (w *Web) renderDeviceSettings(wr http.ResponseWriter, r *http.Request, user auth.User, status int, view deviceSettingsView) {
	p := w.r.NewPage(r, w.opts.Location, "inverter.title")
	p.Current = "inverter"
	p.Nav = buildNav(w.navItems(p.L, user.IsAdmin()))
	if !auth.RequestHTTPS(r) {
		p.Banners = append(p.Banners, InsecureBanner(p.L))
	}
	p.Data = view
	w.r.Render(wr, status, "device_settings", p)
}

func inverterSettingValueLabel(l i18nLocalizer, setting driver.Setting, value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return l.T("inverter.value_unavailable")
	}
	if setting.Kind == driver.SettingEnum {
		for _, opt := range setting.Options {
			if opt.Value == value {
				return l.T(opt.LabelKey)
			}
		}
	}
	if setting.Unit != "" {
		return value + " " + setting.Unit
	}
	return value
}

func (w *Web) deviceSettingsViewFromSnapshots(r *http.Request, user auth.User, snaps []settings.DeviceSnapshot, enabled bool, noticeKey, errKey string, confirm *inverterConfirmationView) deviceSettingsView {
	l := w.r.NewPage(r, w.opts.Location, "").L
	view := deviceSettingsView{
		Enabled: enabled, IsAdmin: user.IsAdmin(), UserTOTP: user.TOTPEnabled,
		Confirmation: confirm,
	}
	if noticeKey != "" {
		view.Notice = l.T(noticeKey)
	}
	if errKey != "" {
		view.Error = l.T(errKey)
	}
	for _, snap := range snaps {
		dv := inverterDeviceView{
			ID: snap.Device.ID, Name: snap.Device.Name, Driver: snap.Device.Driver, Model: snap.Model,
		}
		if snap.Err != nil {
			dv.Error = l.T("inverter.error.device")
			view.Devices = append(view.Devices, dv)
			continue
		}
		for _, ss := range snap.Settings {
			sv := inverterSettingView{
				Key:     ss.Setting.Key,
				Label:   l.T(ss.Setting.LabelKey),
				Impact:  l.T(ss.Setting.ImpactKey),
				Kind:    string(ss.Setting.Kind),
				Unit:    ss.Setting.Unit,
				Min:     formatThresholdValue(ss.Setting.Min),
				Max:     formatThresholdValue(ss.Setting.Max),
				Step:    formatThresholdValue(ss.Setting.Step),
				Current: ss.Current,
			}
			if ss.ReadErr != nil {
				sv.CurrentError = l.T("inverter.error.read_failed")
				sv.CurrentLabel = l.T("inverter.value_unavailable")
			} else {
				sv.CurrentLabel = inverterSettingValueLabel(l, ss.Setting, ss.Current)
			}
			for _, opt := range ss.Setting.Options {
				sv.Options = append(sv.Options, inverterOptionView{
					Value: opt.Value, Label: l.T(opt.LabelKey), Selected: opt.Value == ss.Current,
				})
			}
			for _, reason := range ss.ReasonKeys {
				sv.Reasons = append(sv.Reasons, l.T(reason))
			}
			if ss.ReadErr != nil {
				sv.Reasons = append(sv.Reasons, l.T("inverter.error.read_failed"))
			}
			sv.CanChange = ss.CanChange && ss.ReadErr == nil
			sv.ShowForm = user.IsAdmin() && sv.CanChange
			sv.ShowDisabled = user.IsAdmin() && !sv.CanChange
			dv.Settings = append(dv.Settings, sv)
		}
		view.Devices = append(view.Devices, dv)
	}
	return view
}

func (w *Web) buildDeviceSettingsView(r *http.Request, user auth.User, noticeKey, errKey string, confirm *inverterConfirmationView) (deviceSettingsView, error) {
	if w.inverter == nil {
		return deviceSettingsView{}, errors.New("inverter settings service is unavailable")
	}
	snaps, err := w.inverter.Snapshot(r.Context())
	if err != nil {
		return deviceSettingsView{}, err
	}
	enabled, err := w.inverter.Enabled(r.Context())
	if err != nil {
		return deviceSettingsView{}, err
	}
	return w.deviceSettingsViewFromSnapshots(r, user, snaps, enabled, noticeKey, errKey, confirm), nil
}

func (w *Web) handleDeviceSettings(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	noticeKey := ""
	switch r.URL.Query().Get("notice") {
	case "changed":
		noticeKey = "inverter.notice.changed"
	}
	view, err := w.buildDeviceSettingsView(r, user, noticeKey, "", nil)
	if err != nil {
		w.opts.Log.Error("load inverter settings", "err", err)
		w.renderError(wr, r, user, http.StatusInternalServerError, "error.internal")
		return
	}
	w.renderDeviceSettings(wr, r, user, http.StatusOK, view)
}

func (w *Web) handleDeviceSettingsConfirm(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if w.inverter == nil {
		w.renderError(wr, r, user, http.StatusInternalServerError, "error.internal")
		return
	}
	deviceID := strings.TrimSpace(r.URL.Query().Get("device"))
	settingKey := strings.TrimSpace(r.URL.Query().Get("key"))
	rawValue := r.URL.Query().Get("value")
	snaps, err := w.inverter.Snapshot(r.Context())
	if err != nil {
		w.opts.Log.Error("load inverter settings for confirmation", "err", err)
		w.renderError(wr, r, user, http.StatusInternalServerError, "error.internal")
		return
	}
	enabled, err := w.inverter.Enabled(r.Context())
	if err != nil {
		w.opts.Log.Error("read inverter settings switch", "err", err)
		w.renderError(wr, r, user, http.StatusInternalServerError, "error.internal")
		return
	}
	var (
		deviceName string
		setting    driver.Setting
		current    string
		verified   bool
		found      bool
		deniedKey  string
	)
	for _, snap := range snaps {
		if snap.Device.ID != deviceID {
			continue
		}
		deviceName = snap.Device.Name
		for _, ss := range snap.Settings {
			if ss.Setting.Key != settingKey {
				continue
			}
			setting, current, verified, found = ss.Setting, ss.Current, ss.Verified, true
			if !verified {
				deniedKey = "inverter.error.unverified"
			} else if !enabled {
				deniedKey = "inverter.error.disabled"
			} else if ss.ReadErr != nil {
				deniedKey = "inverter.error.read_failed"
			}
			break
		}
		break
	}
	if !found {
		view := w.deviceSettingsViewFromSnapshots(r, user, snaps, enabled, "", "inverter.error.unknown_setting", nil)
		w.renderDeviceSettings(wr, r, user, http.StatusBadRequest, view)
		return
	}
	if deniedKey != "" {
		view := w.deviceSettingsViewFromSnapshots(r, user, snaps, enabled, "", deniedKey, nil)
		w.renderDeviceSettings(wr, r, user, http.StatusForbidden, view)
		return
	}
	value, err := setting.NormalizeValue(rawValue)
	if err != nil {
		view := w.deviceSettingsViewFromSnapshots(r, user, snaps, enabled, "", "inverter.error.invalid_value", nil)
		w.renderDeviceSettings(wr, r, user, http.StatusBadRequest, view)
		return
	}
	l := w.r.NewPage(r, w.opts.Location, "").L
	confirm := &inverterConfirmationView{
		Device: deviceID, DeviceName: deviceName, Setting: setting.Key,
		Label: l.T(setting.LabelKey), Impact: l.T(setting.ImpactKey),
		OldValue: current, OldLabel: inverterSettingValueLabel(l, setting, current),
		NewValue: value, NewLabel: inverterSettingValueLabel(l, setting, value),
		HasTOTP: user.TOTPEnabled,
	}
	view := w.deviceSettingsViewFromSnapshots(r, user, snaps, enabled, "", "", confirm)
	w.renderDeviceSettings(wr, r, user, http.StatusOK, view)
}

func deviceSettingsError(err error) (string, int) {
	switch {
	case errors.Is(err, settings.ErrForbidden):
		return "error.forbidden", http.StatusForbidden
	case errors.Is(err, settings.ErrDisabled):
		return "inverter.error.disabled", http.StatusForbidden
	case errors.Is(err, settings.ErrUnverified):
		return "inverter.error.unverified", http.StatusForbidden
	case errors.Is(err, settings.ErrUnknownSetting):
		return "inverter.error.unknown_setting", http.StatusBadRequest
	case errors.Is(err, settings.ErrInvalidValue):
		return "inverter.error.invalid_value", http.StatusBadRequest
	case errors.Is(err, settings.ErrReauthFailed):
		return "inverter.error.reauth", http.StatusBadRequest
	case errors.Is(err, settings.ErrRateLimited):
		return "inverter.error.rate_limited", http.StatusTooManyRequests
	case errors.Is(err, settings.ErrUnknownDevice), errors.Is(err, settings.ErrUnsupported):
		return "inverter.error.device", http.StatusNotFound
	case errors.Is(err, settings.ErrReadFailed):
		return "inverter.error.read_failed", http.StatusBadGateway
	case errors.Is(err, settings.ErrWriteFailed):
		return "inverter.error.write_failed", http.StatusBadGateway
	case errors.Is(err, settings.ErrReadbackMismatch), errors.Is(err, settings.ErrReadbackFailed):
		return "inverter.error.readback_failed", http.StatusConflict
	default:
		return "error.internal", http.StatusInternalServerError
	}
}

func (w *Web) handleDeviceSettingsChange(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderError(wr, r, user, http.StatusBadRequest, "error.bad_request")
		return
	}
	if w.inverter == nil {
		w.renderError(wr, r, user, http.StatusInternalServerError, "error.internal")
		return
	}
	_, err := w.inverter.Change(r.Context(), settings.ChangeRequest{
		Actor:    user,
		Device:   strings.TrimSpace(r.PostFormValue("device")),
		Setting:  strings.TrimSpace(r.PostFormValue("setting")),
		Value:    r.PostFormValue("value"),
		Password: r.PostFormValue("password"),
		TOTPCode: r.PostFormValue("totp_code"),
		IP:       ClientIP(r),
	})
	if err != nil {
		errKey, status := deviceSettingsError(err)
		if status == http.StatusInternalServerError {
			w.opts.Log.Error("change inverter setting", "err", err)
		}
		view, verr := w.buildDeviceSettingsView(r, user, "", errKey, nil)
		if verr != nil {
			w.opts.Log.Error("reload inverter settings after failure", "err", verr)
			w.renderError(wr, r, user, http.StatusInternalServerError, "error.internal")
			return
		}
		w.renderDeviceSettings(wr, r, user, status, view)
		return
	}
	http.Redirect(wr, r, "/inverter?notice=changed", http.StatusSeeOther)
}

func (w *Web) handleSettingsInverterEnabled(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", "error.bad_request", "", "", "")
		return
	}
	if w.inverter == nil {
		w.renderSettings(wr, r, user, http.StatusInternalServerError, "", "error.internal", "", "", "")
		return
	}
	enabled := r.PostFormValue("inverter_changes_enabled") != ""
	if err := w.inverter.SetEnabled(r.Context(), user, enabled, w.auth.Now(), ClientIP(r)); err != nil {
		w.opts.Log.Error("save inverter settings switch", "err", err)
		key := "settings.error.inverter"
		if errors.Is(err, settings.ErrForbidden) {
			key = "error.forbidden"
		}
		w.renderSettings(wr, r, user, http.StatusBadRequest, "", key, "", "", "")
		return
	}
	http.Redirect(wr, r, "/settings?notice=inverter_changes_saved", http.StatusSeeOther)
}
