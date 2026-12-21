package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvExampleDocumentsEveryConfigVariable(t *testing.T) {
	path := filepath.Join("..", "..", ".env.example")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read .env.example: %v", err)
	}
	text := string(raw)
	active := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) != key || key == "" {
			t.Errorf("malformed .env.example line %q", line)
			continue
		}
		if _, dup := active[key]; dup {
			t.Errorf(".env.example defines %s twice", key)
		}
		active[key] = value
	}
	// Compose-only variables are substituted by Docker Compose, not read by
	// the app, so they have no *_FILE variant and are not in Vars.
	composeOnly := map[string]bool{
		"VITAWATT_UID": true,
		"VITAWATT_GID": true,
	}
	known := map[string]Var{}
	for _, v := range Vars {
		known[v.Name] = v
		if _, ok := active[v.Name]; !ok {
			t.Errorf(".env.example is missing %s", v.Name)
		}
		if !strings.Contains(text, v.Name+"_FILE") {
			t.Errorf(".env.example does not document %s_FILE", v.Name)
		}
	}
	for key := range composeOnly {
		if _, ok := active[key]; !ok {
			t.Errorf(".env.example is missing compose variable %s", key)
		}
	}
	for key, value := range active {
		v, ok := known[key]
		if !ok {
			if composeOnly[key] {
				if strings.TrimSpace(value) == "" {
					t.Errorf("compose variable %s must have a sample value", key)
				}
				continue
			}
			t.Errorf(".env.example has unknown variable %s", key)
			continue
		}
		if v.Secret && value != "" {
			t.Errorf("secret variable %s must not have a sample value", key)
		}
	}
	for _, want := range []string{"Docker secrets", "*_FILE"} {
		if !strings.Contains(text, want) {
			t.Errorf(".env.example should explain %q", want)
		}
	}
}

func TestConfigurationDocMentionsEveryConfigVariable(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "configuration.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read docs/configuration.md: %v", err)
	}
	text := string(raw)
	for _, v := range Vars {
		if !strings.Contains(text, "`"+v.Name+"`") {
			t.Errorf("docs/configuration.md is missing %s", v.Name)
		}
		if !strings.Contains(text, "`"+v.Name+"_FILE`") {
			t.Errorf("docs/configuration.md is missing %s_FILE", v.Name)
		}
	}
}
