package config

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
)

func env(m map[string]string) Lookup {
	return func(name string) (string, bool) {
		v, ok := m[name]
		return v, ok
	}
}

func noFiles(string) ([]byte, error) { return nil, os.ErrNotExist }

func TestDefaults(t *testing.T) {
	c, err := Load(env(nil), noFiles)
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:8080" || c.DataDir != "./data" || c.LogFormat != "text" {
		t.Errorf("unexpected defaults: %+v", c)
	}
	if c.LogLevel != slog.LevelInfo || c.Demo || c.TelegramToken != "" || len(c.TrustedProxies) != 0 {
		t.Errorf("unexpected defaults: %+v", c)
	}
}

func TestOverrides(t *testing.T) {
	c, err := Load(env(map[string]string{
		"VITAWATT_LISTEN":          "0.0.0.0:9000",
		"VITAWATT_DATA_DIR":        "/data",
		"VITAWATT_LOG_LEVEL":       "debug",
		"VITAWATT_LOG_FORMAT":      "JSON",
		"VITAWATT_TZ":              "Asia/Jakarta",
		"VITAWATT_TRUSTED_PROXIES": "10.0.0.0/8, 192.168.1.5 ,fd00::/8",
		"VITAWATT_DEMO":            "true",
		"VITAWATT_DEV":             "1",
	}), noFiles)
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "0.0.0.0:9000" || c.DataDir != "/data" || c.LogLevel != slog.LevelDebug || c.LogFormat != "json" || !c.Demo || !c.Dev {
		t.Errorf("overrides not applied: %+v", c)
	}
	if c.Location.String() != "Asia/Jakarta" {
		t.Errorf("location = %s", c.Location)
	}
	if len(c.TrustedProxies) != 3 || c.TrustedProxies[1].String() != "192.168.1.5/32" {
		t.Errorf("proxies = %v", c.TrustedProxies)
	}
}

func TestFileVariant(t *testing.T) {
	files := map[string]string{"/run/secrets/tg": "123:abc\n"}
	c, err := Load(env(map[string]string{"VITAWATT_TELEGRAM_TOKEN_FILE": "/run/secrets/tg"}),
		func(p string) ([]byte, error) {
			if v, ok := files[p]; ok {
				return []byte(v), nil
			}
			return nil, os.ErrNotExist
		})
	if err != nil {
		t.Fatal(err)
	}
	if c.TelegramToken != "123:abc" {
		t.Errorf("token = %q, want trimmed file content", c.TelegramToken)
	}
}

func TestBothDirectAndFileIsAnError(t *testing.T) {
	_, err := Load(env(map[string]string{
		"VITAWATT_TELEGRAM_TOKEN":      "x",
		"VITAWATT_TELEGRAM_TOKEN_FILE": "/run/secrets/tg",
	}), noFiles)
	if err == nil || !strings.Contains(err.Error(), "both set") {
		t.Fatalf("want 'both set' error, got %v", err)
	}
}

func TestUnreadableFileIsAnError(t *testing.T) {
	_, err := Load(env(map[string]string{"VITAWATT_TELEGRAM_TOKEN_FILE": "/nope"}), noFiles)
	if err == nil || !strings.Contains(err.Error(), "VITAWATT_TELEGRAM_TOKEN_FILE") {
		t.Fatalf("want error naming the variable, got %v", err)
	}
}

func TestInvalidValuesReportedTogether(t *testing.T) {
	_, err := Load(env(map[string]string{
		"VITAWATT_LISTEN":          "nonsense",
		"VITAWATT_LOG_LEVEL":       "loud",
		"VITAWATT_LOG_FORMAT":      "xml",
		"VITAWATT_TZ":              "Mars/Olympus",
		"VITAWATT_TRUSTED_PROXIES": "not-an-ip",
		"VITAWATT_DEMO":            "maybe",
		"VITAWATT_DEV":             "perhaps",
	}), noFiles)
	if err == nil {
		t.Fatal("want an error")
	}
	for _, name := range []string{"VITAWATT_LISTEN", "VITAWATT_LOG_LEVEL", "VITAWATT_LOG_FORMAT", "VITAWATT_TZ", "VITAWATT_TRUSTED_PROXIES", "VITAWATT_DEMO", "VITAWATT_DEV"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not mention %s: %v", name, err)
		}
	}
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) {
		t.Error("errors should be joined so all problems are reported at once")
	}
}

func TestSecretsNeverLogged(t *testing.T) {
	const secret = "123456:super-secret-token"
	c, err := Load(env(map[string]string{"VITAWATT_TELEGRAM_TOKEN": secret}), noFiles)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("config", "config", c)
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("config", "config", c)
	if strings.Contains(buf.String(), secret) {
		t.Fatalf("secret leaked into log output: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "telegram_configured") {
		t.Errorf("expected a configured flag in log output: %s", buf.String())
	}
}

func TestVarsTableIsComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, v := range Vars {
		if !strings.HasPrefix(v.Name, "VITAWATT_") {
			t.Errorf("%s: variables must use the VITAWATT_ prefix", v.Name)
		}
		if seen[v.Name] {
			t.Errorf("%s is listed twice", v.Name)
		}
		seen[v.Name] = true
		if v.Description == "" {
			t.Errorf("%s has no description", v.Name)
		}
	}
}
