// Package config reads VitaWatt's runtime configuration from environment
// variables. Every variable also accepts a *_FILE variant that names a file
// holding the value, so secrets can come from Docker secrets.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

// Var documents one environment variable. The table below is the single
// source of truth: Load reads it, and the docs and .env.example are checked
// against it.
type Var struct {
	Name        string
	Default     string
	Secret      bool
	Description string
}

// Vars lists every environment variable VitaWatt reads.
var Vars = []Var{
	{Name: "VITAWATT_LISTEN", Default: "127.0.0.1:8080", Description: "Address the web server listens on, as host:port."},
	{Name: "VITAWATT_DATA_DIR", Default: "./data", Description: "Directory for the database and backups."},
	{Name: "VITAWATT_LOG_LEVEL", Default: "info", Description: "Log level: debug, info, warn or error."},
	{Name: "VITAWATT_LOG_FORMAT", Default: "text", Description: "Log format: text or json."},
	{Name: "VITAWATT_TZ", Default: "", Description: "IANA time zone for the instance, for example Asia/Jakarta. Empty uses the system zone."},
	{Name: "VITAWATT_TRUSTED_PROXIES", Default: "", Description: "Comma-separated IPs or CIDRs of reverse proxies whose X-Forwarded-* headers are trusted."},
	{Name: "VITAWATT_DEMO", Default: "false", Description: "Run with simulated devices and a separate demo database."},
	{Name: "VITAWATT_DEV", Default: "false", Description: "Development mode: enables the /_styleguide page. Leave off in production."},
	{Name: "VITAWATT_TELEGRAM_TOKEN", Default: "", Secret: true, Description: "Telegram bot token. Telegram support is off when empty."},
}

// Config is the validated runtime configuration.
type Config struct {
	Listen         string
	DataDir        string
	LogLevel       slog.Level
	LogFormat      string
	Location       *time.Location
	TrustedProxies []netip.Prefix
	Demo           bool
	Dev            bool
	TelegramToken  string
}

// Lookup returns the value of an environment variable, if set.
type Lookup func(name string) (string, bool)

// FileReader reads the file named by a *_FILE variable.
type FileReader func(path string) ([]byte, error)

// FromEnv loads the configuration from the process environment.
func FromEnv() (*Config, error) {
	return Load(os.LookupEnv, os.ReadFile)
}

// Load builds a Config. All problems are reported together so an operator can
// fix them in one pass.
func Load(lookup Lookup, readFile FileReader) (*Config, error) {
	r := &reader{lookup: lookup, readFile: readFile}
	var errs []error

	c := &Config{
		Listen:        r.get("VITAWATT_LISTEN"),
		DataDir:       r.get("VITAWATT_DATA_DIR"),
		LogFormat:     strings.ToLower(r.get("VITAWATT_LOG_FORMAT")),
		TelegramToken: r.get("VITAWATT_TELEGRAM_TOKEN"),
	}

	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		errs = append(errs, fmt.Errorf("VITAWATT_LISTEN: %q is not a valid host:port address", c.Listen))
	}
	if strings.TrimSpace(c.DataDir) == "" {
		errs = append(errs, errors.New("VITAWATT_DATA_DIR: must not be empty"))
	}

	if err := c.LogLevel.UnmarshalText([]byte(r.get("VITAWATT_LOG_LEVEL"))); err != nil {
		errs = append(errs, fmt.Errorf("VITAWATT_LOG_LEVEL: %q is not one of debug, info, warn, error", r.get("VITAWATT_LOG_LEVEL")))
	}
	if c.LogFormat != "text" && c.LogFormat != "json" {
		errs = append(errs, fmt.Errorf("VITAWATT_LOG_FORMAT: %q is not one of text, json", c.LogFormat))
	}

	c.Location = time.Local
	if tz := r.get("VITAWATT_TZ"); tz != "" {
		loc, err := time.LoadLocation(tz)
		if err != nil {
			errs = append(errs, fmt.Errorf("VITAWATT_TZ: %q is not a known IANA time zone", tz))
		} else {
			c.Location = loc
		}
	}

	proxies, err := parseProxies(r.get("VITAWATT_TRUSTED_PROXIES"))
	if err != nil {
		errs = append(errs, fmt.Errorf("VITAWATT_TRUSTED_PROXIES: %w", err))
	}
	c.TrustedProxies = proxies

	demo := r.get("VITAWATT_DEMO")
	c.Demo, err = strconv.ParseBool(demo)
	if err != nil {
		errs = append(errs, fmt.Errorf("VITAWATT_DEMO: %q is not a boolean (use true or false)", demo))
	}

	dev := r.get("VITAWATT_DEV")
	c.Dev, err = strconv.ParseBool(dev)
	if err != nil {
		errs = append(errs, fmt.Errorf("VITAWATT_DEV: %q is not a boolean (use true or false)", dev))
	}

	errs = append(errs, r.errs...)
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return c, nil
}

// LogValue implements slog.LogValuer. Secrets are never included.
func (c *Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("listen", c.Listen),
		slog.String("data_dir", c.DataDir),
		slog.String("log_level", c.LogLevel.String()),
		slog.String("timezone", c.Location.String()),
		slog.Int("trusted_proxies", len(c.TrustedProxies)),
		slog.Bool("demo", c.Demo),
		slog.Bool("telegram_configured", c.TelegramToken != ""),
	)
}

type reader struct {
	lookup   Lookup
	readFile FileReader
	errs     []error
}

// get resolves NAME, falling back to NAME_FILE, then to the documented default.
func (r *reader) get(name string) string {
	direct, hasDirect := r.lookup(name)
	filePath, hasFile := r.lookup(name + "_FILE")
	switch {
	case hasDirect && direct != "" && hasFile && filePath != "":
		r.errs = append(r.errs, fmt.Errorf("%s and %s_FILE are both set; set only one", name, name))
		return ""
	case hasFile && filePath != "":
		b, err := r.readFile(filePath)
		if err != nil {
			r.errs = append(r.errs, fmt.Errorf("%s_FILE: cannot read %q: %w", name, filePath, err))
			return ""
		}
		return strings.TrimSpace(string(b))
	case hasDirect && direct != "":
		return strings.TrimSpace(direct)
	}
	return defaultFor(name)
}

func defaultFor(name string) string {
	for _, v := range Vars {
		if v.Name == name {
			return v.Default
		}
	}
	return ""
}

func parseProxies(s string) ([]netip.Prefix, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	var out []netip.Prefix
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if p, err := netip.ParsePrefix(part); err == nil {
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("%q is not an IP address or CIDR", part)
		}
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}
