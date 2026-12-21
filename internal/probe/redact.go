package probe

import (
	"regexp"
	"sort"
	"strings"
)

var (
	serialPattern = regexp.MustCompile(`(?i)\b(?:serial(?:\s*(?:number|no\.?|#))?|s/n|sn|qid)[\s:=_-]*[A-Za-z0-9._:/-]{4,}`)
	pathPattern   = regexp.MustCompile(`(?:[A-Za-z]:\\\S+|/(?:dev|home|Users|media|mnt)/\S+)`)
	macPattern    = regexp.MustCompile(`(?i)\b(?:[0-9a-f]{2}:){5}[0-9a-f]{2}\b`)
)

// Redact removes device paths, MAC addresses, and serial-number-like fields
// from free text.
func Redact(s string) string {
	s = pathPattern.ReplaceAllString(s, "[redacted path]")
	s = macPattern.ReplaceAllString(s, "[redacted identity]")
	s = serialPattern.ReplaceAllString(s, "[redacted serial]")
	return s
}

// RedactValue redacts an individual command answer. QID identifies the
// specific device, so it is always replaced as a whole.
func RedactValue(command, value string) string {
	switch command {
	case "QID":
		return "[redacted]"
	case "QPIGS", "QMOD", "QPIWS", "QPIRI", "QPI":
		// These payloads contain measurements or protocol identifiers only.
		return strings.TrimSpace(value)
	default:
		return Redact(strings.TrimSpace(value))
	}
}

// Markdown renders a report suitable for pasting into a GitHub issue.
func (r Report) Markdown() string {
	var b strings.Builder
	b.WriteString("## Hardware compatibility report\n\n")
	b.WriteString("- Protocol: " + r.Protocol + "\n")
	if r.Baud > 0 {
		b.WriteString("- Baud: " + itoa(r.Baud) + "\n")
	}
	compatible := "no"
	if r.Compatible {
		compatible = "yes"
	}
	b.WriteString("- Compatible: " + compatible + "\n")
	b.WriteString("- Summary: " + Redact(r.Summary) + "\n")
	if len(r.MappedFields) > 0 {
		fields := append([]string(nil), r.MappedFields...)
		sort.Strings(fields)
		b.WriteString("- Mapped fields: " + strings.Join(fields, ", ") + "\n")
	}
	if len(r.Answers) > 0 {
		b.WriteString("- Answers:\n")
		keys := make([]string, 0, len(r.Answers))
		for k := range r.Answers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString("  - " + k + ": " + RedactValue(k, r.Answers[k]) + "\n")
		}
	}
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
