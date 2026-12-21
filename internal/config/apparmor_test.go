package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestAppArmorProfileForBLE(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "apparmor", "vitawatt-docker"))
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	text := string(raw)
	if !strings.Contains(text, "profile vitawatt-docker") {
		t.Error("profile must declare profile vitawatt-docker")
	}
	if !strings.Contains(text, "Apache-2.0") || !strings.Contains(text, "moby") {
		t.Error("profile must keep the Moby source and license note")
	}
	// The official template references peer=unconfined for host signals.
	// Reject only unconfined profile selection, not those peer labels.
	for i, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || !strings.Contains(trimmed, "unconfined") {
			continue
		}
		if !strings.Contains(trimmed, "peer=") && !strings.Contains(trimmed, "ptrace") {
			t.Errorf("line %d selects an unconfined profile: %q", i+1, line)
		}
	}
	if strings.Contains(strings.ToLower(text), "apparmor=unconfined") {
		t.Error("profile must not use apparmor=unconfined")
	}

	noComments := regexp.MustCompile(`(?m)^\s*#.*$`).ReplaceAllString(text, "")
	flat := strings.Join(strings.Fields(noComments), " ")
	if !strings.Contains(flat, `dbus send bus=system peer=(name="org.bluez")`) {
		t.Error("profile must allow sending D-Bus messages to org.bluez")
	}
	if !strings.Contains(flat, `dbus receive bus=system peer=(name="org.bluez")`) {
		t.Error("profile must allow receiving D-Bus messages from org.bluez")
	}
	if !strings.Contains(flat, `peer=(name="org.freedesktop.DBus")`) {
		t.Error("profile must allow the system bus daemon rules")
	}
	if !strings.Contains(flat, "member={Hello,AddMatch,RemoveMatch,GetNameOwner,NameHasOwner,ListNames}") {
		t.Error("profile must limit org.freedesktop.DBus methods to the client methods")
	}
	// Every dbus rule must be restricted to one of the two allowed peers.
	rule := regexp.MustCompile(`dbus (?:send|receive) bus=system .*?peer=\(name="([^"]+)"\)`)
	matches := rule.FindAllStringSubmatch(flat, -1)
	if len(matches) != 4 {
		t.Fatalf("found %d restricted dbus rules, want 4: %s", len(matches), flat)
	}
	ruleWords := strings.Count(flat, "dbus send ") + strings.Count(flat, "dbus receive ")
	if ruleWords != len(matches) {
		t.Errorf("found %d dbus rules but %d matched the peer restriction", ruleWords, len(matches))
	}
	for _, m := range matches {
		if m[1] != "org.bluez" && m[1] != "org.freedesktop.DBus" {
			t.Errorf("dbus rule grants access to unexpected peer %q", m[1])
		}
		if strings.ContainsAny(m[1], "*?[]{}") {
			t.Errorf("dbus rule uses a wildcard destination %q", m[1])
		}
	}
}

func TestComposeExampleDocumentsOptInBLEProfile(t *testing.T) {
	for _, name := range []string{"compose.yaml", "compose.rpi.example.yaml"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		commentMentionsProfile, commentMentionsLoad := false, false
		for _, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "#") {
				if strings.Contains(trimmed, "apparmor=vitawatt-docker") {
					commentMentionsProfile = true
				}
				if strings.Contains(trimmed, "apparmor_parser -r -W deploy/apparmor/vitawatt-docker") {
					commentMentionsLoad = true
				}
				continue
			}
			if strings.Contains(trimmed, "apparmor=vitawatt-docker") {
				t.Errorf("%s enables the profile by default; keep it opt-in in comments", name)
			}
		}
		if !commentMentionsProfile || !commentMentionsLoad {
			t.Errorf("%s must document loading and enabling the vitawatt-docker profile in comments", name)
		}
		if !strings.Contains(string(raw), "no-new-privileges:true") {
			t.Errorf("%s must keep no-new-privileges:true", name)
		}
	}
}
