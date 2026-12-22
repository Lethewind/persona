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
		Name        string            `json:"name"`
		Description string            `json:"description"`
		UI          map[string]string `json:"ui"`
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
	for _, u := range m.Contributes.UI {
		if tr.UI[u.ID] == "" {
			t.Errorf("l10n/en.json missing ui translation for %q", u.ID)
		}
	}
	if len(tr.UI) != len(m.Contributes.UI) {
		t.Errorf("l10n/en.json ui count = %d, manifest count = %d", len(tr.UI), len(m.Contributes.UI))
	}
}

func TestStatusAccountLocale(t *testing.T) {
	cases := []struct {
		locale string
		want   string
	}{
		{"", "arXiv 公开研究论文"},
		{"zh-Hans", "arXiv 公开研究论文"},
		{"zh-CN", "arXiv 公开研究论文"},
		{"en", "arXiv public research papers"},
		{"en-US", "arXiv public research papers"},
		{"ja", "arXiv 公開研究論文"},
	}
	for _, tc := range cases {
		a := newApp()
		in := &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{Locale: tc.locale}}}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatalf("init(%q): %v", tc.locale, err)
		}
		got := a.status()["account"]
		if got != tc.want {
			t.Errorf("locale %q: account = %q, want %q", tc.locale, got, tc.want)
		}
	}
}
