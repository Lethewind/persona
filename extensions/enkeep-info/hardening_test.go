package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestReadOnlyProductionSourceHasNoWriteSurface(t *testing.T) {
	files := []string{"app.go", "client.go", "tools.go", "model.go", "main.go"}
	methodPattern := regexp.MustCompile(`http\.Method[A-Za-z]+`)
	forbidden := []string{
		"actions." + "list",
		"actions." + "describe",
		"actions." + "do",
		"runtime." + "hello",
		"session." + "start",
		"nav_" + "page",
		"memory_" + "sources",
		"go func(",
		"os.Open",
		"os.ReadFile",
		"database/sql",
		"filepath.",
		`Header.Set("Cookie"`,
		`Header.Set("Origin"`,
	}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		source := string(data)
		for _, method := range methodPattern.FindAllString(source, -1) {
			if method != "http.MethodGet" {
				t.Fatalf("%s uses %s; only read-only GET is allowed", name, method)
			}
		}
		for _, needle := range forbidden {
			if strings.Contains(source, needle) {
				t.Fatalf("%s contains forbidden read/write surface %q", name, needle)
			}
		}
	}
}

func TestManifestRequestsNoKnowledgeOrMemoryPermissions(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, scope := range []string{
		"kb.read", "kb.write", "assistant.entries.read", "assistant.entries.write",
		"assistant.memory.read", "assistant.memory.write", "owner_trust",
	} {
		if strings.Contains(text, scope) {
			t.Fatalf("manifest requests forbidden scope or trust %q", scope)
		}
	}
	for _, key := range []string{
		`"write_policies"`, `"confirm_always"`, `"contributes": {"ui"`, `"memory_sources"`,
	} {
		if strings.Contains(text, key) {
			t.Fatalf("manifest contains forbidden key %s", key)
		}
	}
}

func TestManifestNetworkPermissionIsOnlyTheConfiguredInstanceURL(t *testing.T) {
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
	if len(network) != 1 || network[0] != "config:instance_url" {
		t.Fatalf("network = %#v, want exactly [config:instance_url]", network)
	}
	for _, rule := range network {
		for _, forbidden := range []string{"*", ":http", "://", "localhost", "127.0.0.1"} {
			if strings.Contains(rule, forbidden) {
				t.Fatalf("network rule %q contains forbidden broad or plain-HTTP grant %q", rule, forbidden)
			}
		}
	}
	field, ok := m.Configuration.Properties["instance_url"]
	if !ok {
		t.Fatal("configuration.properties.instance_url is missing")
	}
	if field.Type != "string" || field.Format != "uri" || len(field.Default) != 0 {
		t.Fatalf("instance_url must be a required string/uri without a default: %#v", field)
	}
}

func TestFixturesUseSyntheticIdentifiersOnly(t *testing.T) {
	files := []string{"enkeep_info_test.go"}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for _, realWorldMarker := range []string{
			"enkeep_session=", "ejv_", "ghp_", "AKIA", "BEGIN PRIVATE KEY",
		} {
			if strings.Contains(text, realWorldMarker) {
				t.Fatalf("%s contains credential-shaped fixture marker %q", name, realWorldMarker)
			}
		}
	}
}
