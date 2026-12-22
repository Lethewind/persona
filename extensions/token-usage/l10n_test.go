package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestEnglishL10nManifest(t *testing.T) {
	raw, err := os.ReadFile("l10n/en.json")
	if err != nil {
		t.Fatalf("read l10n/en.json: %v", err)
	}
	var tr struct {
		Name        string            `json:"name"`
		Description string            `json:"description"`
		UI          map[string]string `json:"ui"`
	}
	if err := json.Unmarshal(raw, &tr); err != nil {
		t.Fatalf("unmarshal l10n/en.json: %v", err)
	}
	if tr.Name != "Token Usage" {
		t.Errorf("l10n/en.json name = %q, want %q", tr.Name, "Token Usage")
	}
	if tr.Description == "" {
		t.Error("l10n/en.json description is empty")
	}

	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	for _, u := range m.Contributes.UI {
		if tr.UI[u.ID] == "" {
			t.Errorf("l10n/en.json missing ui translation for %q", u.ID)
		}
	}
	if len(tr.UI) != len(m.Contributes.UI) {
		t.Errorf("l10n/en.json ui count = %d, manifest count = %d", len(tr.UI), len(m.Contributes.UI))
	}
}
