package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const expectedManifestVersion = "0.7.38"

func TestRayNeoCatalogMetadata(t *testing.T) {
	var source struct {
		Icon    string
		Tags    []string
		Engines struct{ Persona string }
	}
	if err := json.Unmarshal(authorManifest, &source); err != nil {
		t.Fatal(err)
	}
	if source.Icon != "assets/icon.png" || !slices.Equal(source.Tags, []string{"穿戴设备", "转写"}) {
		t.Fatal("missing RayNeo catalog icon or tags")
	}
	if source.Engines.Persona != ">=202611291340" {
		t.Fatal("check the Hub floor for setup guide support")
	}
	var packaged map[string]json.RawMessage
	if err := json.Unmarshal(program().Manifest, &packaged); err != nil {
		t.Fatal(err)
	}
	if packaged["tags"] != nil || packaged["icon"] != nil || packaged["setup_guide"] == nil {
		t.Fatal("the runtime manifest must retain the guide and omit catalog metadata")
	}
}

func TestManifestAndOptIn(t *testing.T) {
	p := program()
	if p.ID != "persona-rayneo" || p.Version != expectedManifestVersion || len(p.UI) != 2 || len(p.Schedules) != 2 || p.Schedules["gateway"] == nil || p.HTTP != nil || len(p.Namespaces) != 1 || p.Namespaces["connector"] == nil {
		t.Fatal("unexpected program")
	}
	if err := wire.ValidateJSON("Manifest", p.Manifest); err != nil {
		t.Fatal(err)
	}
	var m struct {
		Permissions   wire.Permissions
		Configuration struct {
			Properties map[string]struct {
				Default any
				Type    string
			}
		}
	}
	if err := json.Unmarshal(p.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Permissions.Hub, []string{"device.relay:wearable", "kb.write", "models"}) || m.Permissions.HubAPI || !slices.Equal(m.Permissions.Network, []string{gatewayHost}) {
		t.Fatal("unexpected privileges")
	}
	props := m.Configuration.Properties
	if props["voice_model"].Type != "string" || props["voice_model"].Default != "" {
		t.Fatal("voice model should inherit by default")
	}
	if len(props) != 16 || props["gateway_context_inbox"].Type != "boolean" || props["gateway_context_inbox"].Default != false || props["gateway_tag_setup"].Type != "boolean" || props["gateway_tag_setup"].Default != false || props["gateway_tag_release"].Type != "boolean" || props["gateway_tag_release"].Default != false || props["gateway_tagged_inbox"].Type != "boolean" || props["gateway_tagged_inbox"].Default != false || props["gateway_inbox"].Type != "boolean" || props["gateway_inbox"].Default != false || props["gateway_enabled"].Default != false || props["gateway_periodic"].Default != false || props["gateway_since"].Default != "" || props["voice_enabled"].Default != false || props["push_enabled"].Default != false || props["triage_rules"].Type != "string" || props["triage_rules"].Default != nil || props["review_enabled"].Default != false || props["summarize_enabled"].Default != false || props["import_enabled"].Default != false || props["periodic_enabled"].Default != false {
		t.Fatal("unsafe defaults")
	}
	for _, raw := range []string{`{}`, `{"device_id":"test-device","periodic_enabled":true}`, `{"device_id":"test-device","import_enabled":true}`, `{"device_id":"test-device","import_enabled":true,"periodic_enabled":true}`} {
		t.Run(raw, func(t *testing.T) {
			p := program()
			in := &ext.Init{InitializeParams: wire.InitializeParams{Config: []byte(raw), Granted: m.Permissions, Active: map[string][]string{"ui": {"rayneo"}}}}
			if _, err := p.Init(t.Context(), in, nil); err != nil {
				t.Fatal(err)
			}
			page := p.UI["rayneo"]
			v, err := page.Render(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encode(v)), "test-device") {
				t.Fatal("device id leaked")
			}
			// A nil hub makes unintended scheduled work fail immediately.
			if _, err := p.Schedules["sync"](t.Context(), nil, wire.ScheduleRunParams{}); err != nil {
				t.Fatal(err)
			}
			if _, err := page.Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Action: "record"}}); err == nil {
				t.Fatal("unexpected control")
			}
			if !strings.Contains(raw, `"import_enabled":true`) {
				res, err := page.Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Action: "sync", Values: map[string]string{"import_enabled": "true"}}})
				if err != nil || !strings.Contains(res.Toast, "关闭") || len(v.Sections[0].Items) != 1 {
					t.Fatal(res, err)
				}
			} else if len(v.Sections[0].Items) != 3 {
				t.Fatal("missing buttons")
			}
		})
	}
}

func TestConfigAndScheduleGates(t *testing.T) {
	ctx := t.Context()
	for _, raw := range []string{
		`{"voice_model":true}`,
		`{"voice_model":"synthetic-only\nmodel"}`,
		`{"voice_model":"` + strings.Repeat("a", 257) + `"}`,
		`{"import_enabled":"true"}`,
		`{"device_id":["a","b"]}`,
		`{"device_id":"a","device_id":"b"}`,
		`{"device_id":"a","model":"synthetic-only"}`,
	} {
		in := &ext.Init{InitializeParams: wire.InitializeParams{Config: []byte(raw)}}
		if _, err := program().Init(ctx, in, nil); err == nil || strings.Contains(err.Error(), "synthetic-only") {
			t.Fatal(err)
		}
	}
	for _, cfg := range []config{{Device: "test-device", Periodic: true}, {Device: "test-device", Import: true}, {Import: true, Periodic: true}, {Device: "test-device", Import: true, Periodic: true}} {
		var s importer
		in := &ext.Init{InitializeParams: wire.InitializeParams{Config: encode(cfg), Active: map[string][]string{"schedules": {"sync"}}}}
		if _, err := s.initialize(ctx, in, nil); err != nil {
			t.Fatal(err)
		}
		_, err := s.scheduled(ctx, nil, wire.ScheduleRunParams{})
		if (err != nil) != (cfg.Import && cfg.Periodic && cfg.Device != "") {
			t.Fatal("incorrect automatic gate", err)
		}
	}
}

func TestCancellationBeforeAck(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s, h := fixture(t, exampleRecord())
	h.badWrite = func(*wire.KBPutDocResult) { cancel() }
	if _, err := s.run(ctx, h, false); err == nil || err.Code != "ack_failed" || len(h.trace) != 4 {
		t.Fatal(err, h.trace)
	}
}

func TestManifestAndPageDescribeBoundedCatchUp(t *testing.T) {
	p := program()
	var m struct {
		Version       string           `json:"version"`
		Permissions   wire.Permissions `json:"permissions"`
		Configuration struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		} `json:"configuration"`
		Contributes struct {
			Schedules []struct {
				ID           string `json:"id"`
				EveryMinutes int    `json:"every_minutes"`
			} `json:"schedules"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(p.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != expectedManifestVersion || len(m.Contributes.Schedules) != 2 || m.Contributes.Schedules[1].ID != "gateway" || m.Contributes.Schedules[1].EveryMinutes != 5 || m.Contributes.Schedules[0].EveryMinutes != 5 {
		t.Fatal("schedule/version changed")
	}
	description := m.Configuration.Properties["periodic_enabled"].Description
	if !strings.Contains(description, "12 批") || !strings.Contains(description, "100 秒") || !strings.Contains(description, "最多 10 条") {
		t.Fatal("outdated periodic description", description)
	}
	raw := `{"device_id":"test-device","import_enabled":true,"periodic_enabled":true}`
	in := &ext.Init{InitializeParams: wire.InitializeParams{Config: []byte(raw), Granted: m.Permissions, Active: map[string][]string{"ui": {"rayneo"}}}}
	if _, err := p.Init(t.Context(), in, nil); err != nil {
		t.Fatal(err)
	}
	v, err := p.UI["rayneo"].Render(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encode(v))
	if !strings.Contains(text, "每批最多 10 条") || !strings.Contains(text, "12 批") || !strings.Contains(text, "约 100 秒") || !strings.Contains(text, "积压") {
		t.Fatal("page copy outdated", text)
	}
	if strings.Contains(text, "每次最多 10 条") || strings.Contains(text, "test-device") {
		t.Fatal("old text or identifier leaked")
	}
}
