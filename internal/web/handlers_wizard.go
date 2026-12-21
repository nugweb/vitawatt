package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/driver/antble"
	"github.com/nugweb/vitawatt/internal/metric"
)

type wizardStepLink struct {
	Number int
	Label  string
	Href   string
	Active bool
}

type wizardDeviceView struct {
	Name     string
	Address  string
	RSSI     int
	Selected bool
}

type wizardOption struct {
	Value string
	Label string
}

type wizardView struct {
	Step                int
	Steps               []wizardStepLink
	Languages           []langOption
	Language            string
	Timezone            string
	Demo                bool
	BLEOnlyDemo         bool
	BLEs                []wizardDeviceView
	Serials             []device.SerialPort
	Drivers             []wizardOption
	Port                string
	Driver              string
	Selected            string
	ProbeSummary        string
	ProbeOK             bool
	TestResult          string
	ErrorKey            string
	ErrorText           string
	Empty               bool
	Loading             bool
	Chemistry           string
	NominalVoltage      string
	CapacityAh          string
	Thresholds          []thresholdFieldView
	TelegramConfigured  bool
	DefaultBMSName      string
	DefaultInverterName string
	Notice              string
}

var wizardSteps = []string{
	"wizard.step.basics",
	"wizard.step.bms",
	"wizard.step.inverter",
	"wizard.step.battery",
	"wizard.step.thresholds",
	"wizard.step.telegram",
}

var wizardChemistries = []string{"lifepo4", "lead_acid", "other"}

func (w *Web) wizardView(r *http.Request, user auth.User, step int) wizardView {
	pl := w.r.NewPage(r, w.opts.Location, "").L
	v := wizardView{
		Step:                step,
		Language:            user.Language,
		Timezone:            user.Timezone,
		Demo:                w.opts.Demo,
		TelegramConfigured:  w.opts.TelegramConfigured,
		DefaultBMSName:      pl.T("device.default_name.bms"),
		DefaultInverterName: pl.T("device.default_name.inverter"),
		Driver:              "pi30",
	}
	if v.Language == "" {
		v.Language = "en"
	}
	if v.Timezone == "" {
		v.Timezone = "UTC"
	}
	for i, key := range wizardSteps {
		v.Steps = append(v.Steps, wizardStepLink{Number: i + 1, Label: pl.T(key), Href: "/wizard?step=" + strconv.Itoa(i+1), Active: i+1 == step})
	}
	for _, lang := range pl.Languages() {
		v.Languages = append(v.Languages, langOption{Value: lang, Label: pl.LanguageName(lang)})
	}
	v.Thresholds = w.thresholdFields(r.Context(), pl)
	ctx := r.Context()
	switch step {
	case 2:
		devs, err := w.opts.Devices.Scanner.Scan(ctx)
		if err != nil {
			if errors.Is(err, device.ErrScannerUnavailable) {
				v.ErrorKey = "wizard.error.scanner_unavailable"
			} else {
				v.ErrorKey = "wizard.error.scan_failed"
			}
			break
		}
		if len(devs) == 0 {
			v.Empty = true
			break
		}
		for _, d := range devs {
			v.BLEs = append(v.BLEs, wizardDeviceView{Name: d.Name, Address: d.Address, RSSI: d.RSSI})
		}
	case 3:
		ports, err := w.opts.Devices.Serial.List(ctx)
		if err != nil {
			v.ErrorKey = "wizard.error.ports_failed"
			break
		}
		if len(ports) == 0 {
			v.Empty = true
			break
		}
		v.Serials = ports
		if w.opts.Demo {
			v.Drivers = []wizardOption{
				{Value: "simulator", Label: pl.T("wizard.driver.simulator")},
				{Value: "pi30", Label: pl.T("wizard.driver.pi30")},
			}
			v.Driver = "simulator"
		} else {
			v.Drivers = []wizardOption{{Value: "pi30", Label: pl.T("wizard.driver.pi30")}}
		}
	case 4:
		v.Chemistry = "lifepo4"
		v.NominalVoltage = "25.6"
		v.CapacityAh = "200"
		db := w.auth.DB()
		if raw, ok, err := db.GetSetting(ctx, "battery.chemistry"); err == nil && ok && raw != "" {
			v.Chemistry = raw
		}
		if raw, ok, err := db.GetSetting(ctx, "battery.nominal_voltage"); err == nil && ok && raw != "" {
			v.NominalVoltage = raw
		}
		if raw, ok, err := db.GetSetting(ctx, "battery.capacity_ah"); err == nil && ok && raw != "" {
			v.CapacityAh = raw
		}
		// Default the battery profile from the BMS when one is saved and the
		// operator has not set the profile yet.
		_, hasCapacity, _ := db.GetSetting(ctx, "battery.capacity_ah")
		_, hasNominal, _ := db.GetSetting(ctx, "battery.nominal_voltage")
		if list, err := device.List(ctx, db); err == nil {
			for _, d := range list {
				if d.Kind != device.KindBMS {
					continue
				}
				vals, terr := w.opts.Devices.Tester.TestRead(ctx, d)
				if terr != nil {
					break
				}
				if !hasCapacity {
					if capAh, ok := vals[metric.BMSCapacityAh]; ok {
						v.CapacityAh = formatThresholdValue(capAh)
					}
				}
				if !hasNominal {
					if volt, ok := vals[metric.BMSVoltage]; ok {
						v.NominalVoltage = formatThresholdValue(volt)
					}
				}
				break
			}
		}
	}
	return v
}

func (w *Web) renderWizard(wr http.ResponseWriter, r *http.Request, user auth.User, status int, v wizardView) {
	p := w.r.NewPage(r, w.opts.Location, "wizard.title")
	p.Current = "wizard"
	p.Nav = buildNav(w.navItems(p.L, user.IsAdmin()))
	if !auth.RequestHTTPS(r) {
		p.Banners = append(p.Banners, InsecureBanner(p.L))
	}
	if w.opts.Demo {
		p.Banners = append(p.Banners, DemoBanner(p.L))
	}
	p.Data = v
	w.r.Render(wr, status, "wizard", p)
}

func parseWizardStep(r *http.Request) int {
	step, err := strconv.Atoi(r.URL.Query().Get("step"))
	if err != nil || step < 1 || step > len(wizardSteps) {
		return 1
	}
	return step
}

func (w *Web) handleWizard(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	step := parseWizardStep(r)
	v := w.wizardView(r, user, step)
	w.renderWizard(wr, r, user, http.StatusOK, v)
}

func (w *Web) handleWizardBasics(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		v := w.wizardView(r, user, 1)
		v.ErrorKey = "error.bad_request"
		w.renderWizard(wr, r, user, http.StatusBadRequest, v)
		return
	}
	lang := r.PostFormValue("language")
	tz := r.PostFormValue("timezone")
	updated, err := w.auth.UpdatePreferences(r.Context(), user, lang, tz, w.auth.Now(), ClientIP(r))
	if err != nil {
		v := w.wizardView(r, user, 1)
		v.ErrorKey = authErrorKey(err)
		w.renderWizard(wr, r, user, http.StatusBadRequest, v)
		return
	}
	// The language cookie is a non-sensitive UI preference read by client JS too.
	http.SetCookie(wr, &http.Cookie{Name: langCookie, Value: updated.Language, Path: "/", MaxAge: 365 * 24 * 3600, SameSite: http.SameSiteLaxMode}) //nolint:gosec // non-sensitive preference cookie
	if r.PostFormValue("demo_mode") != "" {
		if err := w.auth.DB().SetSetting(r.Context(), "demo_mode", "true"); err != nil {
			w.opts.Log.Error("save demo mode", "err", err)
		}
	}
	http.Redirect(wr, r, "/wizard?step=2", http.StatusSeeOther)
}

func (w *Web) handleWizardDemo(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := w.auth.DB().SetSetting(r.Context(), "demo_mode", "true"); err != nil {
		w.opts.Log.Error("save demo mode", "err", err)
		v := w.wizardView(r, user, 1)
		v.ErrorKey = "error.internal"
		w.renderWizard(wr, r, user, http.StatusInternalServerError, v)
		return
	}
	http.Redirect(wr, r, "/wizard?step=1&notice=demo_selected", http.StatusSeeOther)
}

func (w *Web) bmsDriver(current string) string {
	if current != "" {
		return current
	}
	if w.opts.Demo {
		return "simulator-bms"
	}
	return "ant-ble"
}

func (w *Web) handleWizardBMS(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		v := w.wizardView(r, user, 2)
		v.ErrorKey = "error.bad_request"
		w.renderWizard(wr, r, user, http.StatusBadRequest, v)
		return
	}
	action := r.PostFormValue("action")
	name := strings.TrimSpace(r.PostFormValue("name"))
	address := strings.TrimSpace(r.PostFormValue("address"))
	cfg := device.Config{
		Name:   name,
		Kind:   device.KindBMS,
		Driver: w.bmsDriver(r.PostFormValue("driver")),
		Params: map[string]string{"address": address},
	}
	if cfg.Name == "" {
		cfg.Name = w.defaultDeviceName(r, device.KindBMS)
	}
	if action == "save" {
		if _, err := device.Save(r.Context(), w.auth.DB(), cfg, w.auth.Now()); err != nil {
			v := w.wizardView(r, user, 2)
			v.ErrorKey = "wizard.error.save"
			w.renderWizard(wr, r, user, http.StatusBadRequest, v)
			return
		}
		w.applyDevices(r.Context())
		http.Redirect(wr, r, "/wizard?step=3", http.StatusSeeOther)
		return
	}
	v := w.wizardView(r, user, 2)
	v.Selected = address
	for i := range v.BLEs {
		if v.BLEs[i].Address == address {
			v.BLEs[i].Selected = true
		}
	}
	if action == "test" {
		vals, err := w.opts.Devices.Tester.TestRead(r.Context(), cfg)
		if err != nil {
			v.ErrorKey = testErrorKey(err)
		} else {
			v.TestResult = formatTestResult(w.r.NewPage(r, w.opts.Location, "").L, vals)
		}
	}
	w.renderWizard(wr, r, user, http.StatusOK, v)
}

func (w *Web) handleWizardInverter(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		v := w.wizardView(r, user, 3)
		v.ErrorKey = "error.bad_request"
		w.renderWizard(wr, r, user, http.StatusBadRequest, v)
		return
	}
	action := r.PostFormValue("action")
	port := strings.TrimSpace(r.PostFormValue("port"))
	name := strings.TrimSpace(r.PostFormValue("name"))
	driver := strings.TrimSpace(r.PostFormValue("driver"))
	if driver == "" {
		if w.opts.Demo {
			driver = "simulator"
		} else {
			driver = "pi30"
		}
	}
	cfg := device.Config{
		Name:   name,
		Kind:   device.KindInverter,
		Driver: driver,
		Params: map[string]string{"port": port},
	}
	if cfg.Name == "" {
		cfg.Name = w.defaultDeviceName(r, device.KindInverter)
	}
	if action == "save" {
		if _, err := device.Save(r.Context(), w.auth.DB(), cfg, w.auth.Now()); err != nil {
			v := w.wizardView(r, user, 3)
			v.ErrorKey = "wizard.error.save"
			w.renderWizard(wr, r, user, http.StatusBadRequest, v)
			return
		}
		w.applyDevices(r.Context())
		http.Redirect(wr, r, "/wizard?step=4", http.StatusSeeOther)
		return
	}
	v := w.wizardView(r, user, 3)
	v.Selected = port
	v.Driver = driver
	switch action {
	case "probe":
		report, err := w.opts.Devices.Prober.Probe(r.Context(), port, driver)
		if err != nil {
			v.ErrorKey = "wizard.error.probe"
		} else {
			v.ProbeOK = report.Compatible
			v.ProbeSummary = report.Summary
			if !report.Compatible {
				v.ErrorKey = "wizard.error.probe_incompatible"
			}
		}
	case "test":
		vals, err := w.opts.Devices.Tester.TestRead(r.Context(), cfg)
		if err != nil {
			v.ErrorKey = testErrorKey(err)
		} else {
			v.TestResult = formatTestResult(w.r.NewPage(r, w.opts.Location, "").L, vals)
		}
	}
	w.renderWizard(wr, r, user, http.StatusOK, v)
}

func testErrorKey(err error) string {
	switch {
	case errors.Is(err, device.ErrUnsupportedDriver):
		return "settings.error.test_unsupported"
	case errors.Is(err, device.ErrNoPort):
		return "settings.error.test_port"
	case errors.Is(err, antble.ErrInUse):
		return "settings.error.test_in_use"
	default:
		return "settings.error.test_failed"
	}
}

func (w *Web) handleWizardBattery(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		v := w.wizardView(r, user, 4)
		v.ErrorKey = "error.bad_request"
		w.renderWizard(wr, r, user, http.StatusBadRequest, v)
		return
	}
	chemistry := r.PostFormValue("chemistry")
	valid := false
	for _, c := range wizardChemistries {
		if c == chemistry {
			valid = true
		}
	}
	nominal, nomErr := strconv.ParseFloat(strings.TrimSpace(r.PostFormValue("nominal_voltage")), 64)
	capacity, capErr := strconv.ParseFloat(strings.TrimSpace(r.PostFormValue("capacity_ah")), 64)
	if !valid || nomErr != nil || nominal <= 0 || capErr != nil || capacity <= 0 {
		v := w.wizardView(r, user, 4)
		v.ErrorKey = "wizard.error.battery"
		w.renderWizard(wr, r, user, http.StatusBadRequest, v)
		return
	}
	ctx := r.Context()
	for k, val := range map[string]string{
		"battery.chemistry":       chemistry,
		"battery.nominal_voltage": formatThresholdValue(nominal),
		"battery.capacity_ah":     formatThresholdValue(capacity),
	} {
		if err := w.auth.DB().SetSetting(ctx, k, val); err != nil {
			w.opts.Log.Error("save battery profile", "err", err)
			v := w.wizardView(r, user, 4)
			v.ErrorKey = "error.internal"
			w.renderWizard(wr, r, user, http.StatusInternalServerError, v)
			return
		}
	}
	http.Redirect(wr, r, "/wizard?step=5", http.StatusSeeOther)
}

func (w *Web) handleWizardThresholds(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := r.ParseForm(); err != nil {
		v := w.wizardView(r, user, 5)
		v.ErrorKey = "error.bad_request"
		w.renderWizard(wr, r, user, http.StatusBadRequest, v)
		return
	}
	if err := saveThresholds(r.Context(), w.auth.DB(), r.PostFormValue); err != nil {
		v := w.wizardView(r, user, 5)
		v.ErrorKey = "settings.error.threshold"
		w.renderWizard(wr, r, user, http.StatusBadRequest, v)
		return
	}
	http.Redirect(wr, r, "/wizard?step=6", http.StatusSeeOther)
}

func (w *Web) handleWizardFinish(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	if err := w.auth.DB().SetSetting(r.Context(), "wizard_complete", "true"); err != nil {
		w.opts.Log.Error("save wizard completion", "err", err)
		v := w.wizardView(r, user, 6)
		v.ErrorKey = "error.internal"
		w.renderWizard(wr, r, user, http.StatusInternalServerError, v)
		return
	}
	http.Redirect(wr, r, "/", http.StatusSeeOther)
}
