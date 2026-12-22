package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func flattenView(v *wire.View) string {
	var b strings.Builder
	b.WriteString(v.Title)
	b.WriteByte('\n')
	for _, s := range v.Sections {
		b.WriteString(s.Title)
		b.WriteByte('\n')
		for _, it := range s.Items {
			b.WriteString(it.Title)
			b.WriteByte(' ')
			b.WriteString(it.Text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func TestEnglishL10nManifest(t *testing.T) {
	raw, err := os.ReadFile("l10n/en.json")
	if err != nil {
		t.Fatalf("read l10n/en.json: %v", err)
	}
	var tr struct {
		Name          string `json:"name"`
		Description   string `json:"description"`
		Configuration map[string]struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		} `json:"configuration"`
		UI map[string]string `json:"ui"`
	}
	if err := json.Unmarshal(raw, &tr); err != nil {
		t.Fatalf("unmarshal l10n/en.json: %v", err)
	}
	if tr.Name != "Feishu Sidebar" || tr.Description == "" {
		t.Fatalf("unexpected l10n/en.json name/description: %+v", tr)
	}

	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	var cfg struct {
		Properties map[string]struct {
			Title       string `json:"title"`
			Description string `json:"description"`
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

func TestEnglishAndChinesePageAndStatus(t *testing.T) {
	// 1. Unconfigured
	a := newApp()
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{Locale: "en-US"}}}, nil); err != nil {
		t.Fatal(err)
	}
	st := a.status()
	if st["state"] != "not_configured" || !strings.Contains(st["error"].(string), "Public Hub URL") {
		t.Fatalf("English unconfigured status = %#v", st)
	}
	vEn, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(vEn); err != nil {
		t.Fatal(err)
	}
	if vEn.Title != "Feishu Sidebar" || containsHan(flattenView(vEn)) {
		t.Fatalf("English unconfigured page invalid:\n%s", flattenView(vEn))
	}
	vZh, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans"}})
	if err != nil {
		t.Fatal(err)
	}
	if vZh.Title != "飞书侧边栏" || !strings.Contains(flattenView(vZh), "还没有 hub 的对外地址") {
		t.Fatalf("zh-Hans unconfigured page changed:\n%s", flattenView(vZh))
	}

	// 2. Invalid hub_url
	badCfg, _ := json.Marshal(Config{HubURL: "ftp://bad.example.com"})
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config: badCfg, Hub: wire.HubInfo{Locale: "en"},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	st = a.status()
	if st["state"] != "error" || !strings.Contains(st["error"].(string), "not an http(s) URL") {
		t.Fatalf("English bad URL status = %#v", st)
	}
	vBadEn, _ := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}})
	if containsHan(flattenView(vBadEn)) || !strings.Contains(flattenView(vBadEn), "not an http(s) URL") {
		t.Fatalf("English bad URL page invalid:\n%s", flattenView(vBadEn))
	}

	// 3. Valid hub_url + path
	okCfg, _ := json.Marshal(Config{HubURL: "https://persona.example.com", Path: "/j/chat-1"})
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config: okCfg, Hub: wire.HubInfo{Locale: "en"},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	st = a.status()
	if st["state"] != "ok" || st["account"] != "No account or Feishu app required" {
		t.Fatalf("English ok status = %#v", st)
	}
	vOkEn, _ := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}})
	if err := wire.CheckView(vOkEn); err != nil {
		t.Fatal(err)
	}
	textEn := flattenView(vOkEn)
	for _, want := range []string{"Feishu Sidebar", "Open Persona in Feishu", "Open in Feishu sidebar", "Notes", "Opens: https://persona.example.com/j/chat-1"} {
		if !strings.Contains(textEn, want) {
			t.Errorf("English ok page missing %q in:\n%s", want, textEn)
		}
	}
	if containsHan(textEn) {
		t.Errorf("English ok page contains Chinese:\n%s", textEn)
	}

	// 4. Default zh-Hans status unchanged
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config: okCfg, Hub: wire.HubInfo{Locale: "zh-Hans"},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := a.status()["account"]; got != "不用账号，不需要飞书应用" {
		t.Fatalf("zh-Hans ok account = %q", got)
	}
}
