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
	if !strings.Contains(flat, `dbus receive bus=system path=/org/bluez{,/**} peer=(name="org.bluez")`) {
		t.Error("profile must allow receiving BlueZ D-Bus replies on BlueZ paths")
	}
	if !strings.Contains(flat, `dbus receive bus=system path=/org/bluez{,/**} peer=(label=unconfined)`) {
		t.Error("profile must allow BlueZ signals by peer label on BlueZ paths")
	}
	if !strings.Contains(flat, `dbus receive bus=system path=/ interface=org.freedesktop.DBus.ObjectManager peer=(label=unconfined)`) {
		t.Error("profile must allow ObjectManager signals by peer label")
	}
	if !strings.Contains(flat, `peer=(name="org.freedesktop.DBus")`) {
		t.Error("profile must allow the system bus daemon rules")
	}
	if !strings.Contains(flat, "member={Hello,AddMatch,RemoveMatch,GetNameOwner,NameHasOwner,ListNames}") {
		t.Error("profile must limit org.freedesktop.DBus methods to the client methods")
	}
	if !strings.Contains(flat, `dbus receive bus=system path=/org/freedesktop/DBus interface=org.freedesktop.DBus member=NameOwnerChanged peer=(label=unconfined)`) {
		t.Error("profile must allow the NameOwnerChanged bus signal by peer label")
	}

	// Every dbus rule must be limited to the system bus, an explicit peer,
	// and every receive must also name a path. Signals use the sender's
	// unique bus name, so only label=unconfined may be used for signals and
	// only on BlueZ paths or the two explicit bus rules above.
	pathRe := regexp.MustCompile(`(?:^|\s)path=([^\s]+)`)
	peerRe := regexp.MustCompile(`(?:^|\s)peer=\(([^)]*)\)`)
	ifaceRe := regexp.MustCompile(`(?:^|\s)interface=([^\s]+)`)
	memberRe := regexp.MustCompile(`(?:^|\s)member=(\{[^}]*\}|[^\s]+)`)
	parts := strings.Split(flat, "dbus ")
	if len(parts) < 2 {
		t.Fatal("profile contains no dbus rules")
	}
	receiveCount := 0
	for _, part := range parts[1:] {
		rule := "dbus " + strings.TrimSpace(part)
		if !strings.Contains(rule, "bus=system") {
			t.Errorf("dbus rule must target bus=system: %s", rule)
		}
		send := strings.HasPrefix(rule, "dbus send ")
		receive := strings.HasPrefix(rule, "dbus receive ")
		if !send && !receive {
			t.Errorf("unexpected dbus rule: %s", rule)
			continue
		}
		peerMatch := peerRe.FindStringSubmatch(rule)
		if peerMatch == nil {
			t.Errorf("dbus rule missing an explicit peer restriction: %s", rule)
			continue
		}
		peer := strings.TrimSpace(peerMatch[1])
		pathMatch := pathRe.FindStringSubmatch(rule)
		if receive {
			receiveCount++
			if pathMatch == nil {
				t.Errorf("dbus receive rule missing a path restriction: %s", rule)
			}
		}
		switch {
		case strings.HasPrefix(peer, `name="`):
			name := strings.TrimSuffix(strings.TrimPrefix(peer, `name="`), `"`)
			if name != "org.bluez" && name != "org.freedesktop.DBus" {
				t.Errorf("dbus rule grants access to unexpected peer %q", name)
			}
			if strings.ContainsAny(name, "*?[]{}") {
				t.Errorf("dbus rule uses a wildcard destination %q", name)
			}
			if receive && name == "org.bluez" {
				if pathMatch == nil || pathMatch[1] != "/org/bluez{,/**}" {
					t.Errorf("BlueZ receive rule must be limited to BlueZ paths: %s", rule)
				}
			}
			if send && name == "org.freedesktop.DBus" {
				if pathMatch == nil || pathMatch[1] != "/org/freedesktop/DBus" {
					t.Errorf("bus daemon send rule must be limited to the bus daemon path: %s", rule)
				}
				ifaceMatch := ifaceRe.FindStringSubmatch(rule)
				if ifaceMatch == nil || ifaceMatch[1] != "org.freedesktop.DBus" {
					t.Errorf("bus daemon send rule must target the bus daemon interface: %s", rule)
				}
			}
		case peer == "label=unconfined":
			if send {
				t.Errorf("dbus send rule must use a peer name, not a label: %s", rule)
			}
			if pathMatch == nil {
				t.Errorf("label-based dbus receive rule missing a path restriction: %s", rule)
				continue
			}
			switch pathMatch[1] {
			case "/org/bluez{,/**}":
			case "/":
				ifaceMatch := ifaceRe.FindStringSubmatch(rule)
				if ifaceMatch == nil || ifaceMatch[1] != "org.freedesktop.DBus.ObjectManager" {
					t.Errorf("root path receive rule must be limited to the ObjectManager interface: %s", rule)
				}
			case "/org/freedesktop/DBus":
				ifaceMatch := ifaceRe.FindStringSubmatch(rule)
				memberMatch := memberRe.FindStringSubmatch(rule)
				if ifaceMatch == nil || ifaceMatch[1] != "org.freedesktop.DBus" ||
					memberMatch == nil || memberMatch[1] != "NameOwnerChanged" {
					t.Errorf("bus signal receive rule must be limited to the bus daemon interface and NameOwnerChanged: %s", rule)
				}
			default:
				t.Errorf("unconfined peer label receive rule on an unexpected path: %s", rule)
			}
			if strings.ContainsAny(peer, "*?[]{}") || strings.Contains(rule, "label=") && !strings.Contains(rule, "peer=(label=unconfined)") {
				t.Errorf("dbus rule uses a wildcard or unexpected label: %s", rule)
			}
		default:
			t.Errorf("dbus rule has an unexpected peer restriction %q: %s", peer, rule)
		}
	}
	if receiveCount < 4 {
		t.Errorf("found %d dbus receive rules, want at least 4 for BlueZ, ObjectManager, and bus signals", receiveCount)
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
