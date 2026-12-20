package i18n

import (
	"sort"
	"strconv"
	"strings"
)

// Pick chooses the language for a request. Order: the account's saved
// preference, then the language cookie, then the browser's Accept-Language
// header, then fallback. Only languages in supported are ever returned.
func Pick(supported []string, fallback, account, cookie, acceptLanguage string) string {
	if l := match(supported, account); l != "" {
		return l
	}
	if l := match(supported, cookie); l != "" {
		return l
	}
	for _, tag := range parseAcceptLanguage(acceptLanguage) {
		if l := match(supported, tag); l != "" {
			return l
		}
	}
	return fallback
}

// match maps a tag such as "id-ID" or "EN_gb" to a supported primary language.
func match(supported []string, tag string) string {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if tag == "" {
		return ""
	}
	if i := strings.IndexAny(tag, "-_"); i >= 0 {
		tag = tag[:i]
	}
	for _, s := range supported {
		if s == tag {
			return s
		}
	}
	return ""
}

// parseAcceptLanguage returns the tags of an Accept-Language header, best
// first. Entries with q=0 and the wildcard are dropped.
func parseAcceptLanguage(h string) []string {
	type entry struct {
		tag string
		q   float64
	}
	var entries []entry
	for _, part := range strings.Split(h, ",") {
		tag, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		tag = strings.TrimSpace(tag)
		if tag == "" || tag == "*" {
			continue
		}
		q := 1.0
		for _, p := range strings.Split(params, ";") {
			if k, v, ok := strings.Cut(strings.TrimSpace(p), "="); ok && strings.EqualFold(k, "q") {
				if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = f
				}
			}
		}
		if q > 0 {
			entries = append(entries, entry{tag, q})
		}
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].q > entries[j].q })
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.tag
	}
	return out
}
