package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestReadOnlyProductionSourceHasNoWriteSurface(t *testing.T) {
	files := []string{
		"app.go",
		"client.go",
		"config.go",
		"inbox.go",
		"main.go",
		"model.go",
		"redact.go",
		"store.go",
		"sync.go",
		"tools.go",
	}
	methodPattern := regexp.MustCompile(`http\.Method[A-Za-z]+`)
	forbidden := []string{
		"actions." + "list",
		"actions." + "describe",
		"actions." + "do",
		"mail." + "send",
		"mail." + "write",
		"mailbox." + "write",
		"domain." + "write",
		"webhook." + "write",
		"notify." + "write",
		`Header.Set("Cookie"`,
		`Header.Set("Origin"`,
		"os/exec",
	}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		source := string(data)
		for _, method := range methodPattern.FindAllString(source, -1) {
			if method != "http.MethodGet" {
				t.Fatalf("%s uses %s; only read-only http.MethodGet is allowed", name, method)
			}
		}
		for _, needle := range forbidden {
			if strings.Contains(source, needle) {
				t.Fatalf("%s contains forbidden write/exec surface %q", name, needle)
			}
		}
	}
}

func TestManifestIsStrictlyReadOnlyAndHTTPS(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Permissions   map[string]json.RawMessage `json:"permissions"`
		Configuration struct {
			Properties map[string]struct {
				Type    string          `json:"type"`
				Format  string          `json:"format"`
				Default json.RawMessage `json:"default"`
			} `json:"properties"`
		} `json:"configuration"`
		Secrets []struct {
			Name     string `json:"name"`
			Hint     string `json:"hint"`
			Required bool   `json:"required"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Permissions) != 1 {
		t.Fatalf("permissions = %#v, want only network", m.Permissions)
	}
	var network []string
	if err := json.Unmarshal(m.Permissions["network"], &network); err != nil {
		t.Fatal(err)
	}
	if len(network) != 1 || network[0] != "config:base_url" {
		t.Fatalf("permissions.network = %#v, want [config:base_url]", network)
	}
	for _, rule := range network {
		for _, bad := range []string{"*", ":http", "://", "localhost", "127.0.0.1"} {
			if strings.Contains(rule, bad) {
				t.Fatalf("network rule %q contains forbidden %q", rule, bad)
			}
		}
	}
	baseField, ok := m.Configuration.Properties["base_url"]
	if !ok || baseField.Type != "string" || baseField.Format != "uri" || len(baseField.Default) != 0 {
		t.Fatalf("base_url must be string/uri without default: %#v", baseField)
	}
	if len(m.Secrets) != 1 || m.Secrets[0].Name != "api_key" || m.Secrets[0].Hint != "last4" {
		t.Fatalf("unexpected secrets spec: %#v", m.Secrets)
	}
}

func TestFixturesUseSyntheticIdentifiersOnly(t *testing.T) {
	files := []string{"plugin_test.go", "hpc_mail_test.go", "regression_test.go"}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for _, marker := range []string{"ghp_", "gho_", "github_pat_", "AKIA", "BEGIN PRIVATE KEY"} {
			if strings.Contains(text, marker) {
				t.Fatalf("%s contains prohibited real credential marker %q", name, marker)
			}
		}
	}
}
