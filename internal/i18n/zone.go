package i18n

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	systemZoneFile = "/etc/localtime"
	timezoneFile   = "/etc/timezone"
)

// LocationName returns an IANA time zone name for loc. The special time.Local
// location is resolved from TZ, the system zoneinfo link, or /etc/timezone so
// the UI never shows the unhelpful Go name "Local". When the system zone is
// UTC, the name is "UTC".
func LocationName(loc *time.Location) string {
	if loc == nil {
		return "UTC"
	}
	name := strings.TrimSpace(loc.String())
	if name != "" && name != "Local" {
		return normalizeZoneName(name)
	}
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" {
		if _, err := time.LoadLocation(tz); err == nil {
			return normalizeZoneName(tz)
		}
	}
	if target, err := filepath.EvalSymlinks(systemZoneFile); err == nil {
		target = filepath.ToSlash(target)
		if idx := strings.Index(target, "/zoneinfo/"); idx >= 0 {
			if candidate := target[idx+len("/zoneinfo/"):]; candidate != "" {
				if _, err := time.LoadLocation(candidate); err == nil {
					return normalizeZoneName(candidate)
				}
			}
		}
	}
	if b, err := os.ReadFile(timezoneFile); err == nil {
		if candidate := strings.TrimSpace(string(b)); candidate != "" {
			if _, err := time.LoadLocation(candidate); err == nil {
				return normalizeZoneName(candidate)
			}
		}
	}
	if _, offset := time.Now().In(loc).Zone(); offset == 0 {
		return "UTC"
	}
	if name != "" {
		return name
	}
	return "UTC"
}

func normalizeZoneName(name string) string {
	switch name {
	case "Etc/UTC", "Etc/GMT", "GMT", "Zulu", "UCT", "Universal", "Etc/Universal":
		return "UTC"
	default:
		return name
	}
}

// ZoneLabel describes the time zone of loc for a specific instant. It prefers
// Go's zone abbreviation (t.Format("MST")) when that adds information, and
// otherwise falls back to the IANA name. For example "WIB / Asia/Jakarta" or
// "UTC".
func ZoneLabel(loc *time.Location, t time.Time) string {
	if loc == nil {
		loc = time.UTC
	}
	name := LocationName(loc)
	if t.IsZero() {
		return name
	}
	abbr := strings.TrimSpace(t.In(loc).Format("MST"))
	if abbr == "" || abbr == name || isNumericZone(abbr) {
		return name
	}
	return abbr + " / " + name
}

func isNumericZone(s string) bool {
	if s == "" {
		return true
	}
	if s[0] == '+' || s[0] == '-' {
		return true
	}
	return strings.HasPrefix(s, "GMT+") || strings.HasPrefix(s, "GMT-")
}
