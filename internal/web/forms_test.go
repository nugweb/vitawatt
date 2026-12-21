package web

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"html"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/mcp"
	"github.com/nugweb/vitawatt/internal/settings"
	"github.com/nugweb/vitawatt/internal/store"
	"github.com/nugweb/vitawatt/internal/telegram"
)

type formOption struct {
	Value    string
	Text     string
	Selected bool
}

type formControl struct {
	Tag      string
	ID       string
	Name     string
	Type     string
	Value    string
	Checked  bool
	Disabled bool
	Options  []formOption
}

type formButton struct {
	Name  string
	Value string
}

type htmlForm struct {
	Method   string
	Action   string
	Controls []formControl
	Buttons  []formButton
}

// parseHTMLForms reads the form markup produced by our own templates. It is
// deliberately independent of handler names and template data, so a renamed
// input or a wrong name attribute is caught by the rendered HTML, not by a
// test that guesses the key.
func parseHTMLForms(body string) []htmlForm {
	formRE := regexp.MustCompile(`(?is)<form\b([^>]*)>(.*?)</form>`)
	tagRE := regexp.MustCompile(`(?is)<(/?)([a-z][a-z0-9]*)([^>]*)>`)
	var forms []htmlForm
	for _, fm := range formRE.FindAllStringSubmatch(body, -1) {
		fattrs := parseHTMLAttrs(fm[1])
		f := htmlForm{
			Method: strings.ToLower(strings.TrimSpace(fattrs["method"])),
			Action: strings.TrimSpace(fattrs["action"]),
		}
		if f.Method == "" {
			f.Method = "get"
		}
		inner := fm[2]
		matches := tagRE.FindAllStringSubmatchIndex(inner, -1)
		selectIdx, optionIdx, textareaIdx := -1, -1, -1
		textareaStart := 0
		prevEnd := 0
		for _, idx := range matches {
			start, end := idx[0], idx[1]
			closing := inner[idx[2]:idx[3]] == "/"
			tag := strings.ToLower(inner[idx[4]:idx[5]])
			attrText := inner[idx[6]:idx[7]]
			text := strings.TrimSpace(html.UnescapeString(inner[prevEnd:start]))
			if optionIdx >= 0 && selectIdx >= 0 && text != "" {
				opt := &f.Controls[selectIdx].Options[optionIdx]
				if opt.Value == "" {
					opt.Value = text
				}
				opt.Text = text
			}
			attrs := parseHTMLAttrs(attrText)
			switch tag {
			case "select":
				if closing {
					selectIdx, optionIdx = -1, -1
				} else {
					if name := attrs["name"]; name != "" {
						f.Controls = append(f.Controls, formControl{
							Tag: "select", ID: attrs["id"], Name: name,
							Disabled: hasHTMLAttr(attrs, "disabled"),
						})
						selectIdx = len(f.Controls) - 1
					}
					optionIdx = -1
				}
			case "option":
				if selectIdx >= 0 {
					if closing {
						optionIdx = -1
					} else {
						opt := formOption{
							Value:    attrs["value"],
							Selected: hasHTMLAttr(attrs, "selected"),
						}
						f.Controls[selectIdx].Options = append(f.Controls[selectIdx].Options, opt)
						optionIdx = len(f.Controls[selectIdx].Options) - 1
					}
				}
			case "textarea":
				if closing {
					if textareaIdx >= 0 {
						f.Controls[textareaIdx].Value = html.UnescapeString(inner[textareaStart:start])
						textareaIdx = -1
					}
				} else if name := attrs["name"]; name != "" {
					f.Controls = append(f.Controls, formControl{
						Tag: "textarea", ID: attrs["id"], Name: name,
						Disabled: hasHTMLAttr(attrs, "disabled"),
					})
					textareaIdx = len(f.Controls) - 1
					textareaStart = end
				}
			case "input":
				if !closing {
					name := attrs["name"]
					if name == "" {
						continue
					}
					typ := strings.ToLower(attrs["type"])
					if typ == "" {
						typ = "text"
					}
					if typ == "submit" {
						f.Buttons = append(f.Buttons, formButton{Name: name, Value: attrs["value"]})
						continue
					}
					f.Controls = append(f.Controls, formControl{
						Tag: "input", ID: attrs["id"], Name: name, Type: typ,
						Value: attrs["value"], Checked: hasHTMLAttr(attrs, "checked"),
						Disabled: hasHTMLAttr(attrs, "disabled"),
					})
				}
			case "button":
				if !closing && attrs["name"] != "" {
					typ := strings.ToLower(attrs["type"])
					if typ == "" || typ == "submit" {
						f.Buttons = append(f.Buttons, formButton{Name: attrs["name"], Value: attrs["value"]})
					}
				}
			}
			prevEnd = end
		}
		forms = append(forms, f)
	}
	return forms
}

var htmlAttrRE = regexp.MustCompile(`([a-zA-Z_:][-a-zA-Z0-9_:.]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `/]+)))?`)

func parseHTMLAttrs(s string) map[string]string {
	out := map[string]string{}
	for _, m := range htmlAttrRE.FindAllStringSubmatch(s, -1) {
		key := strings.ToLower(m[1])
		value := m[2]
		if value == "" {
			value = m[3]
		}
		if value == "" {
			value = m[4]
		}
		out[key] = html.UnescapeString(value)
	}
	return out
}

func hasHTMLAttr(attrs map[string]string, name string) bool {
	_, ok := attrs[name]
	return ok
}

func (f htmlForm) names() map[string]bool {
	out := map[string]bool{}
	for _, c := range f.Controls {
		if c.Name != "" {
			out[c.Name] = true
		}
	}
	for _, b := range f.Buttons {
		if b.Name != "" {
			out[b.Name] = true
		}
	}
	return out
}

func (f htmlForm) hasControlID(id string) bool {
	for _, c := range f.Controls {
		if c.ID == id {
			return true
		}
	}
	return false
}

func (f htmlForm) optionValues(name string) []string {
	var out []string
	for _, c := range f.Controls {
		if c.Name != name {
			continue
		}
		if c.Tag == "select" {
			for _, o := range c.Options {
				out = append(out, o.Value)
			}
		} else if c.Type == "radio" || c.Type == "checkbox" {
			out = append(out, c.Value)
		}
	}
	return out
}

// values returns the form submission the browser would send for the rendered
// defaults: checked boxes/radios, selected options, and current input values.
func (f htmlForm) values() url.Values {
	out := url.Values{}
	for _, c := range f.Controls {
		if c.Disabled || c.Name == "" {
			continue
		}
		switch c.Tag {
		case "input":
			switch c.Type {
			case "checkbox", "radio":
				if c.Checked {
					v := c.Value
					if v == "" {
						v = "on"
					}
					out.Add(c.Name, v)
				}
			case "submit", "button", "reset", "file", "image":
			default:
				out.Set(c.Name, c.Value)
			}
		case "select":
			chosen := ""
			found := false
			for _, o := range c.Options {
				if o.Selected {
					chosen, found = o.Value, true
					break
				}
			}
			if !found && len(c.Options) > 0 {
				chosen = c.Options[0].Value
			}
			if found || len(c.Options) > 0 {
				out.Set(c.Name, chosen)
			}
		case "textarea":
			out.Set(c.Name, c.Value)
		}
	}
	return out
}

func findRenderedForm(t *testing.T, body, action string, match func(htmlForm) bool) htmlForm {
	t.Helper()
	var found []htmlForm
	for _, f := range parseHTMLForms(body) {
		if f.Method != "post" || f.Action != action {
			continue
		}
		if match == nil || match(f) {
			found = append(found, f)
		}
	}
	if len(found) != 1 {
		t.Fatalf("found %d POST forms for %s, want 1", len(found), action)
	}
	return found[0]
}

// submitRenderedForm sends a real browser-style POST using the CSRF token and
// field names found in the rendered form. Values can be changed by actual
// rendered name through edit.
func submitRenderedForm(t *testing.T, h *webHarness, cookie *http.Cookie, f htmlForm, edit func(url.Values)) *httptest.ResponseRecorder {
	t.Helper()
	vals := f.values()
	if vals.Get("csrf_token") == "" {
		t.Fatalf("rendered form %s has no csrf_token input", f.Action)
	}
	if edit != nil {
		edit(vals)
	}
	return h.rawRequest(http.MethodPost, "http://example.test"+f.Action, vals, cookie)
}

func assertRenderedFormHas(t *testing.T, f htmlForm, names ...string) {
	t.Helper()
	present := f.names()
	for _, name := range names {
		if !present[name] {
			t.Errorf("form %s does not render field name %q (rendered names: %v)", f.Action, name, sortedNames(present))
		}
	}
}

func sortedNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	// Deterministic output for failure messages.
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestFormRoundTripMCPTokenCreation(t *testing.T) {
	h := newAuthHarnessWithWeb(t, auth.Options{}, nil)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	ctx := context.Background()

	rec := h.request(http.MethodGet, "http://example.test/settings", nil, cookie)
	form := findRenderedForm(t, rec.Body.String(), "/settings/mcp/tokens", nil)
	assertRenderedFormHas(t, form, "name", "expires")
	for _, c := range form.Controls {
		if c.Name == "name" || c.Name == "expires" {
			if c.ID != "mcp-token-"+c.Name {
				t.Errorf("field %q id = %q, want mcp-token-%s", c.Name, c.ID, c.Name)
			}
		}
	}

	expires := time.Now().UTC().AddDate(0, 0, 7).Format("2006-01-02")
	rec = submitRenderedForm(t, h, cookie, form, func(v url.Values) {
		v.Set("name", "Round trip token")
		v.Set("expires", expires)
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create token via rendered form = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	m := regexp.MustCompile(`vw_[A-Za-z0-9_-]{43}`).FindString(body)
	if m == "" {
		t.Fatalf("created token not shown:\n%s", body)
	}
	if n := strings.Count(body, m); n != 1 {
		t.Errorf("token shown %d times in create response, want once", n)
	}
	if !strings.Contains(body, "New token (shown once)") {
		t.Error("shown-once notice missing")
	}
	var name, stored string
	if err := h.db.QueryRowContext(ctx, `SELECT name, token_hash FROM api_tokens WHERE name = ?`, "Round trip token").Scan(&name, &stored); err != nil {
		t.Fatalf("token row missing: %v", err)
	}
	if stored == m || strings.Contains(stored, m) {
		t.Error("raw token stored in api_tokens")
	}
	rec = h.request(http.MethodGet, "http://example.test/settings", nil, cookie)
	if strings.Contains(rec.Body.String(), m) {
		t.Error("token value rendered again on later settings visit")
	}
}

func TestFormRoundTripSettingsDeviceThresholdsAndGeneral(t *testing.T) {
	h := newTask11Harness(t, true, demoHome(), nil)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	ctx := context.Background()

	rec := h.request(http.MethodGet, "http://example.test/settings", nil, cookie)
	body := rec.Body.String()

	addForm := findRenderedForm(t, body, "/settings/devices", func(f htmlForm) bool {
		return f.hasControlID("new-device-name")
	})
	assertRenderedFormHas(t, addForm, "name", "kind", "driver", "address", "port")
	rec = submitRenderedForm(t, h, cookie, addForm, func(v url.Values) {
		v.Set("name", "Round Trip BMS")
		v.Set("kind", "bms")
		v.Set("driver", "simulator-bms")
		v.Set("address", "sim-roundtrip")
		v.Set("port", "")
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?notice=device_saved" {
		t.Fatalf("add device via rendered form = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	list, err := device.List(ctx, h.db)
	if err != nil || len(list) != 1 || list[0].Name != "Round Trip BMS" || list[0].Params["address"] != "sim-roundtrip" {
		t.Fatalf("saved device = %+v, %v", list, err)
	}

	thresholdForm := findRenderedForm(t, body, "/settings/thresholds", nil)
	assertRenderedFormHas(t, thresholdForm,
		"soc_low", "soc_recover", "cell_delta_mv", "stabilize_seconds", "inverter_temp_c",
		"bms_temp_c", "battery_critical_v", "battery_full_soc", "disconnected_seconds")
	rec = submitRenderedForm(t, h, cookie, thresholdForm, func(v url.Values) {
		v.Set("soc_low", "21")
		v.Set("soc_recover", "26")
		v.Set("cell_delta_mv", "110")
		v.Set("stabilize_seconds", "31")
		v.Set("inverter_temp_c", "64")
		v.Set("bms_temp_c", "54")
		v.Set("battery_critical_v", "23.5")
		v.Set("battery_full_soc", "97")
		v.Set("disconnected_seconds", "121")
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?notice=thresholds_saved" {
		t.Fatalf("save thresholds via rendered form = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	th := events.LoadThresholds(ctx, h.db)
	if th.SOCLow != 21 || th.SOCRecover != 26 || th.CellDeltaV != 0.110 || th.DisconnectedAfter != 121*time.Second {
		t.Errorf("thresholds after form save = %+v", th)
	}

	generalForm := findRenderedForm(t, body, "/settings/general", nil)
	assertRenderedFormHas(t, generalForm, "default_language", "retention_days", "backup_keep", "demo_mode")
	rec = submitRenderedForm(t, h, cookie, generalForm, func(v url.Values) {
		v.Set("default_language", "id")
		v.Set("retention_days", "12")
		v.Set("backup_keep", "5")
		v.Del("demo_mode")
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?notice=general_saved" {
		t.Fatalf("save general via rendered form = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if days, err := history.RetentionDays(ctx, h.db); err != nil || days != 12 {
		t.Errorf("retention days = %d, %v", days, err)
	}
	if keep, err := history.BackupKeep(ctx, h.db); err != nil || keep != 5 {
		t.Errorf("backup keep = %d, %v", keep, err)
	}
	if raw, ok, err := h.db.GetSetting(ctx, "default_language"); err != nil || !ok || raw != "id" {
		t.Errorf("default_language = %q, %v, %v", raw, ok, err)
	}
	if raw, ok, err := h.db.GetSetting(ctx, "demo_mode"); err != nil || !ok || raw != "false" {
		t.Errorf("demo_mode after unchecked form = %q, %v, %v", raw, ok, err)
	}
}

func TestFormRoundTripAccountPreferencesAndPassword(t *testing.T) {
	h := newAuthHarnessWithWeb(t, auth.Options{}, nil)
	admin := h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	ctx := context.Background()

	rec := h.request(http.MethodGet, "http://example.test/account", nil, cookie)
	prefsForm := findRenderedForm(t, rec.Body.String(), "/account/preferences", nil)
	assertRenderedFormHas(t, prefsForm, "language", "timezone", "follow_instance")
	rec = submitRenderedForm(t, h, cookie, prefsForm, func(v url.Values) {
		v.Set("language", "id")
		v.Set("timezone", "Asia/Jakarta")
		v.Del("follow_instance")
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/account?preferences=1" {
		t.Fatalf("save preferences via rendered form = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	updated, err := h.svc.GetUser(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Language != "id" || updated.Timezone != "Asia/Jakarta" {
		t.Errorf("preferences after form = language %q timezone %q", updated.Language, updated.Timezone)
	}

	rec = h.request(http.MethodGet, "http://example.test/account/password", nil, cookie)
	passwordForm := findRenderedForm(t, rec.Body.String(), "/account/password", nil)
	assertRenderedFormHas(t, passwordForm, "current_password", "new_password", "confirm_password")
	rec = submitRenderedForm(t, h, cookie, passwordForm, func(v url.Values) {
		v.Set("current_password", "correct horse battery")
		v.Set("new_password", "another correct horse battery")
		v.Set("confirm_password", "another correct horse battery")
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/account?changed=1" {
		t.Fatalf("change password via rendered form = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	// The new password must really be accepted for a fresh login.
	h.loginCookie("admin", "another correct horse battery")
}

func TestFormRoundTripAdminCreateUser(t *testing.T) {
	h := newAuthHarnessWithWeb(t, auth.Options{}, nil)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	ctx := context.Background()

	rec := h.request(http.MethodGet, "http://example.test/admin/users", nil, cookie)
	createForm := findRenderedForm(t, rec.Body.String(), "/admin/users", nil)
	assertRenderedFormHas(t, createForm, "username", "display_name", "role", "password", "language", "timezone")
	rec = submitRenderedForm(t, h, cookie, createForm, func(v url.Values) {
		v.Set("username", "roundtrip-user")
		v.Set("display_name", "Round Trip")
		v.Set("role", "viewer")
		v.Set("password", "round trip password 123")
		v.Set("language", "en")
		v.Set("timezone", "UTC")
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/users" {
		t.Fatalf("create user via rendered form = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	users, err := h.svc.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range users {
		if u.Username == "roundtrip-user" && u.DisplayName == "Round Trip" && u.Role == auth.RoleViewer {
			found = true
		}
	}
	if !found {
		t.Errorf("created user not found in %+v", users)
	}
}

func TestFormRoundTripWizardEveryStep(t *testing.T) {
	h := newTask11Harness(t, true, demoHome(), nil)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	ctx := context.Background()

	rec := h.request(http.MethodGet, "http://example.test/wizard?step=1", nil, cookie)
	basics := findRenderedForm(t, rec.Body.String(), "/wizard/basics", nil)
	assertRenderedFormHas(t, basics, "language", "timezone")
	rec = submitRenderedForm(t, h, cookie, basics, func(v url.Values) {
		v.Set("language", "en")
		v.Set("timezone", "UTC")
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/wizard?step=2" {
		t.Fatalf("wizard basics via rendered form = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}

	rec = h.request(http.MethodGet, "http://example.test/wizard?step=2", nil, cookie)
	bms := findRenderedForm(t, rec.Body.String(), "/wizard/bms", nil)
	assertRenderedFormHas(t, bms, "address", "name", "action")
	addresses := bms.optionValues("address")
	if len(addresses) == 0 {
		t.Fatal("wizard BMS form rendered no address choices")
	}
	rec = submitRenderedForm(t, h, cookie, bms, func(v url.Values) {
		v.Set("address", addresses[0])
		v.Set("name", "Wizard Roundtrip BMS")
		v.Set("action", "save")
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/wizard?step=3" {
		t.Fatalf("wizard BMS save via rendered form = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}

	rec = h.request(http.MethodGet, "http://example.test/wizard?step=3", nil, cookie)
	inverter := findRenderedForm(t, rec.Body.String(), "/wizard/inverter", nil)
	assertRenderedFormHas(t, inverter, "port", "driver", "name", "action")
	ports := inverter.optionValues("port")
	if len(ports) == 0 {
		t.Fatal("wizard inverter form rendered no port choices")
	}
	rec = submitRenderedForm(t, h, cookie, inverter, func(v url.Values) {
		v.Set("port", ports[0])
		v.Set("driver", "simulator")
		v.Set("name", "Wizard Roundtrip Inverter")
		v.Set("action", "save")
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/wizard?step=4" {
		t.Fatalf("wizard inverter save via rendered form = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}

	rec = h.request(http.MethodGet, "http://example.test/wizard?step=4", nil, cookie)
	battery := findRenderedForm(t, rec.Body.String(), "/wizard/battery", nil)
	assertRenderedFormHas(t, battery, "chemistry", "nominal_voltage", "capacity_ah")
	rec = submitRenderedForm(t, h, cookie, battery, func(v url.Values) {
		v.Set("chemistry", "lifepo4")
		v.Set("nominal_voltage", "25.6")
		v.Set("capacity_ah", "200")
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/wizard?step=5" {
		t.Fatalf("wizard battery via rendered form = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}

	rec = h.request(http.MethodGet, "http://example.test/wizard?step=5", nil, cookie)
	thresholds := findRenderedForm(t, rec.Body.String(), "/wizard/thresholds", nil)
	assertRenderedFormHas(t, thresholds,
		"soc_low", "soc_recover", "cell_delta_mv", "stabilize_seconds", "inverter_temp_c",
		"bms_temp_c", "battery_critical_v", "battery_full_soc", "disconnected_seconds")
	rec = submitRenderedForm(t, h, cookie, thresholds, func(v url.Values) {
		v.Set("soc_low", "22")
		v.Set("soc_recover", "27")
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/wizard?step=6" {
		t.Fatalf("wizard thresholds via rendered form = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	th := events.LoadThresholds(ctx, h.db)
	if th.SOCLow != 22 || th.SOCRecover != 27 {
		t.Errorf("thresholds after wizard form = %+v", th)
	}

	rec = h.request(http.MethodGet, "http://example.test/wizard?step=6", nil, cookie)
	finish := findRenderedForm(t, rec.Body.String(), "/wizard/finish", nil)
	rec = submitRenderedForm(t, h, cookie, finish, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("wizard finish via rendered form = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if raw, ok, err := h.db.GetSetting(ctx, "wizard_complete"); err != nil || !ok || raw != "true" {
		t.Errorf("wizard_complete = %q, %v, %v", raw, ok, err)
	}
}

// TestEveryRenderedFormMatchesHandlerKeys is the static guard against the
// form-name class of bug: every key a POST handler reads with
// PostFormValue("x") (or parseFormID(..., "x")) must exist as a name in the
// rendered form that posts to that action.
func TestEveryRenderedFormMatchesHandlerKeys(t *testing.T) {
	templateActions := templatePostFormActions(t)
	routes := postRouteHandlers(t)
	handlerKeys := handlerPostFormKeys(t)

	type renderedForm struct {
		page string
		form htmlForm
	}
	var forms []renderedForm
	collect := func(page string, h *webHarness, target string, cookies ...*http.Cookie) {
		rec := h.request(http.MethodGet, "http://example.test"+target, nil, cookies...)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s (%s) = %d", target, page, rec.Code)
		}
		for _, f := range parseHTMLForms(rec.Body.String()) {
			if f.Method == "post" {
				forms = append(forms, renderedForm{page: page, form: f})
			}
		}
	}

	// Public forms: setup and reset work before an admin exists; login renders
	// once an admin exists.
	pub := newAuthHarnessWithWeb(t, auth.Options{}, nil)
	collect("setup", pub, "/setup?token=roundtrip")
	collect("reset", pub, "/reset?token=roundtrip")

	h := newTask11Harness(t, true, demoHome(), func(o *Options) { o.TelegramConfigured = true })
	admin := h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	ctx := context.Background()

	collect("login", h, "/login")
	collect("account", h, "/account", cookie)
	collect("account password", h, "/account/password", cookie)
	collect("account 2fa enable", h, "/account/2fa", cookie)

	// Make the conditional sections render: a device for edit/test/delete, a
	// paired Telegram chat for preferences/revoke, and an MCP token for revoke.
	if _, err := device.Save(ctx, h.db, device.Config{
		Name: "Existing BMS", Kind: device.KindBMS, Driver: "simulator-bms",
		Params: map[string]string{"address": "sim-bms"},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	pairCode, _, err := telegram.CreatePairingCode(ctx, h.db, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := telegram.PairWithCode(ctx, h.db, pairCode, 12345, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mcp.CreateToken(ctx, h.db, "Existing token", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	collect("settings", h, "/settings", cookie)

	// Enable TOTP so the disable form also renders.
	secret, _, err := h.svc.BeginTOTPSetup(ctx, admin.ID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	code, err := auth.TOTPCode(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.EnableTOTP(ctx, admin.ID, code, time.Time{}, "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	collect("account 2fa disable", h, "/account/2fa", cookie)

	collect("admin users", h, "/admin/users", cookie)
	for step := 1; step <= 6; step++ {
		collect("wizard step", h, "/wizard?step="+itoa64(int64(step)), cookie)
	}

	// The demo-mode button only renders when the instance is not already in
	// demo mode.
	hReal := newTask11Harness(t, false, nil, nil)
	hReal.setupAdmin()
	realCookie := hReal.loginCookie("admin", "correct horse battery")
	collect("wizard demo", hReal, "/wizard?step=1", realCookie)

	// Inverter settings: GET choose form and the POST confirmation dialog.
	hInv := newStaticInverterHarness(t)
	hInv.setupAdmin()
	invCookie := hInv.loginCookie("admin", "correct horse battery")
	if _, err := device.Save(ctx, hInv.db, device.Config{
		ID: "inv-static", Name: "Static inverter", Kind: device.KindInverter, Driver: "pi30",
		Params: map[string]string{"port": "/dev/null"},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := hInv.db.SetSetting(ctx, settings.SettingEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	collect("inverter", hInv, "/inverter", invCookie)
	collect("inverter confirm", hInv, "/inverter/confirm?device=inv-static&key=output_source_priority&value=2", invCookie)

	optional := map[string]map[string]bool{
		// The edit form carries id while the add form omits it; baud has no
		// input in the rendered forms (advanced/manual parameter, optional).
		"/settings/devices": {"id": true, "baud": true},
		// The wizard derives the BMS driver from instance mode unless the
		// selected device provides one; the handler defaults it.
		"/wizard/bms": {"driver": true},
		// demo_mode is hidden once the instance is already running demo mode;
		// the handler treats its absence as false.
		"/wizard/basics": {"demo_mode": true},
	}
	seen := map[string]bool{}
	for _, entry := range forms {
		f := entry.form
		seen[f.Action] = true
		handler, ok := routes[f.Action]
		if !ok {
			t.Errorf("%s: rendered form action %s has no POST route in registerAuthRoutes", entry.page, f.Action)
			continue
		}
		required := map[string]bool{}
		for k := range handlerKeys[handler] {
			required[k] = true
		}
		switch f.Action {
		case "/settings/thresholds", "/wizard/thresholds":
			for _, spec := range thresholdSpecs {
				required[spec.Name] = true
			}
		case "/settings/telegram/prefs":
			required["chat_id"] = true
			for _, cat := range telegram.Categories {
				required["notify_"+cat] = true
			}
		}
		for k := range optional[f.Action] {
			delete(required, k)
		}
		names := f.names()
		for key := range required {
			if !names[key] {
				t.Errorf("%s: form %s does not render name %q read by %s (rendered names: %v)",
					entry.page, f.Action, key, handler, sortedNames(names))
			}
		}
	}
	for action := range templateActions {
		if !seen[action] {
			t.Errorf("template POST form action %s was not rendered/audited by the test", action)
		}
	}
	for action := range seen {
		if !templateActions[action] {
			t.Errorf("rendered POST action %s is not found in templates", action)
		}
	}
}

func templatePostFormActions(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	formTagRE := regexp.MustCompile(`(?is)<form\b([^>]*)>`)
	err := fs.WalkDir(templateFiles, "templates", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".html") {
			return nil
		}
		b, err := templateFiles.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range formTagRE.FindAllStringSubmatch(string(b), -1) {
			attrs := parseTemplateAttrs(m[1])
			method := strings.ToLower(attrs["method"])
			if method == "" {
				method = "get"
			}
			if method == "post" && attrs["action"] != "" {
				out[attrs["action"]] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

var templateAttrRE = regexp.MustCompile(`([a-zA-Z_:][-a-zA-Z0-9_:.]*)(?:\s*=\s*"([^"]*)")?`)

func parseTemplateAttrs(s string) map[string]string {
	out := map[string]string{}
	for _, m := range templateAttrRE.FindAllStringSubmatch(s, -1) {
		out[strings.ToLower(m[1])] = html.UnescapeString(m[2])
	}
	return out
}

func postRouteHandlers(t *testing.T) map[string]string {
	t.Helper()
	routeRE := regexp.MustCompile(`\{"POST ([^"]+)",[^\n]*\bw\.(handle[A-Za-z0-9_]+)`)
	entries, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, name := range entries {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := readSource(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range routeRE.FindAllStringSubmatch(src, -1) {
			out[m[1]] = m[2]
		}
	}
	if len(out) == 0 {
		t.Fatal("no POST route handlers found in source")
	}
	return out
}

func handlerPostFormKeys(t *testing.T) map[string]map[string]bool {
	t.Helper()
	entries, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out := map[string]map[string]bool{}
	for _, name := range entries {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Body == nil {
				continue
			}
			keys := map[string]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch fun := call.Fun.(type) {
				case *ast.SelectorExpr:
					if fun.Sel.Name == "PostFormValue" && len(call.Args) >= 1 {
						if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							keys[strings.Trim(lit.Value, "`\"")] = true
						}
					}
				case *ast.Ident:
					if fun.Name == "parseFormID" && len(call.Args) >= 2 {
						if lit, ok := call.Args[1].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							keys[strings.Trim(lit.Value, "`\"")] = true
						}
					}
				}
				return true
			})
			out[fn.Name.Name] = keys
		}
	}
	return out
}

// staticInverterHarness wires a tiny fake writer so the static form audit can
// render the inverter confirmation form without touching a serial device.
type staticInverterWriter struct{}

func (staticInverterWriter) Info() driver.Info {
	return driver.Info{Driver: "pi30", Model: "PI30"}
}

func (staticInverterWriter) WritableSettings() []driver.Setting {
	return []driver.Setting{{
		Key:       "output_source_priority",
		LabelKey:  "inverter.setting.output_source_priority.label",
		ImpactKey: "inverter.setting.output_source_priority.impact",
		Kind:      driver.SettingEnum,
		Options: []driver.SettingOption{
			{Value: "0", LabelKey: "inverter.setting.output_source_priority.option.0"},
			{Value: "1", LabelKey: "inverter.setting.output_source_priority.option.1"},
			{Value: "2", LabelKey: "inverter.setting.output_source_priority.option.2"},
		},
	}}
}

func (staticInverterWriter) ReadSetting(context.Context, string) (string, error) {
	return "0", nil
}

func (staticInverterWriter) WriteSetting(context.Context, string, string) error {
	return nil
}

func newStaticInverterHarness(t *testing.T) *webHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(context.Background(), filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	authSvc := auth.NewService(db, auth.Options{
		Clock: clk, Sleep: func(context.Context, time.Duration) bool { return true },
	})
	log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	invSvc := settings.NewService(settings.Options{
		DB: db, Auth: authSvc, Log: log, Now: clk.Now,
		Verification: func(string, driver.Setting) driver.Support { return driver.Verified },
		Open: func(context.Context, device.Config) (driver.Writer, func() error, error) {
			return staticInverterWriter{}, func() error { return nil }, nil
		},
	})
	rt, err := NewRouter(Options{
		Location: time.UTC, Log: log, Auth: authSvc,
		InverterSettings: invSvc, Devices: device.DefaultServices(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &webHarness{t: t, h: rt, router: rt, svc: authSvc, db: db, dir: dir, clk: clk}
}
