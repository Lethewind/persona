package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestEnglishL10nManifest(t *testing.T) {
	raw, err := os.ReadFile("l10n/en.json")
	if err != nil {
		t.Fatalf("read l10n/en.json: %v", err)
	}
	var tr struct {
		Name          string `json:"name"`
		Description   string `json:"description"`
		Configuration map[string]struct {
			Title       string            `json:"title"`
			Description string            `json:"description"`
			Choices     map[string]string `json:"choices"`
		} `json:"configuration"`
		UI map[string]string `json:"ui"`
	}
	if err := json.Unmarshal(raw, &tr); err != nil {
		t.Fatalf("unmarshal l10n/en.json: %v", err)
	}
	if tr.Name == "" || tr.Description == "" {
		t.Fatalf("missing name or description in l10n/en.json: %+v", tr)
	}

	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	var cfg struct {
		Properties map[string]struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			OneOf       []struct {
				Const string `json:"const"`
			} `json:"oneOf"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(m.Configuration, &cfg); err != nil {
		t.Fatalf("unmarshal configuration: %v", err)
	}
	for key, prop := range cfg.Properties {
		entry, ok := tr.Configuration[key]
		if !ok {
			t.Errorf("l10n/en.json missing configuration key %q", key)
			continue
		}
		if prop.Title != "" && entry.Title == "" {
			t.Errorf("l10n/en.json configuration.%s missing title", key)
		}
		if prop.Description != "" && entry.Description == "" {
			t.Errorf("l10n/en.json configuration.%s missing description", key)
		}
		for _, c := range prop.OneOf {
			if entry.Choices[c.Const] == "" {
				t.Errorf("l10n/en.json configuration.%s missing choice %q", key, c.Const)
			}
		}
	}
	if len(tr.Configuration) != len(cfg.Properties) {
		t.Errorf("l10n/en.json configuration count = %d, manifest count = %d", len(tr.Configuration), len(cfg.Properties))
	}
	for _, u := range m.Contributes.UI {
		if tr.UI[u.ID] == "" {
			t.Errorf("l10n/en.json missing ui translation for %q", u.ID)
		}
	}
}

func TestStatusAccountLocale(t *testing.T) {
	cases := []struct {
		locale string
		want   string
	}{
		{"", "公开内容，不用账号"},
		{"zh-Hans", "公开内容，不用账号"},
		{"en", "Public content, no account required"},
		{"en-US", "Public content, no account required"},
		{"ja", "公開コンテンツ・アカウント不要"},
	}
	for _, tc := range cases {
		a := newApp()
		in := &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{Locale: tc.locale}}}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatalf("init(%q): %v", tc.locale, err)
		}
		got := a.status().Account
		if got != tc.want {
			t.Errorf("locale %q: account = %q, want %q", tc.locale, got, tc.want)
		}
	}
}
