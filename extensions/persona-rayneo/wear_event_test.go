package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const wearViewer = "dev_0123456789ab"

func wearFixture(t *testing.T) (*ext.UIRequest, string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/wear_event.json")
	if err != nil {
		t.Fatal(err)
	}
	var sample struct {
		wire.UIParams
		Extension string
		Result    map[string]string
	}
	if err := json.Unmarshal(raw, &sample); err != nil {
		t.Fatal(err)
	}
	if sample.Extension != "persona-rayneo" || sample.Contribution != "rayneo" || sample.Action != "wear_event" ||
		len(sample.Result) != 1 || sample.Result["toast"] == "" {
		t.Fatal("invalid contract sample")
	}
	sample.Platform, sample.ViewerDeviceID = wire.PlatformAndroid, wearViewer
	return &ext.UIRequest{UIParams: sample.UIParams}, sample.Result["toast"]
}

func TestWearEventContract(t *testing.T) {
	p := program()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  encode(config{Push: true, Device: wearViewer}),
		Granted: wire.Permissions{Hub: []string{"device.relay:wearable"}},
		Active:  map[string][]string{"connectors": {"rayneo"}, "ui": {"rayneo"}},
	}}
	if _, err := p.Init(t.Context(), in, nil); err != nil {
		t.Fatal(err)
	}
	r, want := wearFixture(t)
	var meta wire.Manifest
	if err := json.Unmarshal(p.Manifest, &meta); err != nil {
		t.Fatal(err)
	}
	if want != r.Values["nonce"]+"\nPersona 已连接\nNext 1428 · 雷鸟插件 "+meta.Version {
		t.Fatal("manifest and sample disagree")
	}
	for _, build := range []string{"1428", "1428", "1", "99999"} {
		r.Values["build"] = build
		got, err := p.UI[r.Contribution].Action(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.Validate("ActionResult", got); err != nil {
			t.Fatal(err)
		}
		expected := map[string]string{"toast": strings.Replace(want, "1428", build, 1)}
		if string(encode(got)) != string(encode(expected)) {
			t.Fatal("unexpected result", got)
		}
	}
}

func TestWearEventGates(t *testing.T) {
	for _, mode := range []string{"disabled", "no-relay", "no-connector", "no-page", "unbound", "cleared", "rebound",
		"other", "unidentified", "bad-id", "control-id", "ios", "web", "unknown", "cancelled", "empty-version", "unsafe-version", "long-version", "valid"} {
		t.Run(mode, func(t *testing.T) {
			r, want := wearFixture(t)
			s, h := fixture(t)
			s.host, s.models, s.relayGranted, s.statusEnabled, s.rayneoActive = h, true, true, true, true
			s.cfg = config{Push: true, Voice: true, Import: true, Device: wearViewer}
			s.version = "1.2.3"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch mode {
			case "disabled":
				s.cfg.Push = false
			case "no-relay":
				s.relayGranted = false
			case "no-connector":
				s.statusEnabled = false
			case "no-page":
				s.rayneoActive = false
			case "unbound":
				s.cfg.Device = ""
			case "cleared", "rebound":
				key := ""
				if mode == "rebound" {
					key = deviceKey("dev_0123456789ac")
				}
				s.selected.Store(&key)
			case "other":
				r.ViewerDeviceID = "dev_0123456789ac"
			case "unidentified":
				r.ViewerDeviceID = ""
			case "bad-id":
				r.ViewerDeviceID, s.cfg.Device = "dev_0123456789AB", "dev_0123456789AB"
			case "control-id":
				r.ViewerDeviceID = wearViewer + "\n"
			case "ios", "web":
				r.Platform = mode
			case "unknown":
				r.Platform = ""
			case "cancelled":
				cancel()
			case "empty-version":
				s.version = ""
			case "unsafe-version":
				s.version = "0.7.7\ncontrol"
			case "long-version":
				s.version = strings.Repeat("a", 96)
			}
			before := s.selection()
			got, err := s.action(ctx, r)
			if mode == "valid" {
				if err != nil || got.Toast != strings.Replace(want, program().Version, s.version, 1) {
					t.Fatal(got, err)
				}
			} else if err == nil || got != nil {
				t.Fatal("expected rejection")
			}
			if len(h.trace) != 0 || len(h.docs) != 0 || s.selection() != before || s.pushes.seen != nil || !s.pushes.last.IsZero() {
				t.Fatal("unexpected side effect")
			}
		})
	}
}

func TestWearEventRejectsMalformed(t *testing.T) {
	s := &importer{version: program().Version, cfg: config{Device: wearViewer, Push: true}, relayGranted: true, statusEnabled: true, rayneoActive: true}
	reject := func(r *ext.UIRequest) {
		t.Helper()
		got, err := s.action(t.Context(), r)
		e, ok := err.(*ext.Error)
		if got != nil || !ok || e.Code != "invalid" || e.Message != "无效的连接事件。" {
			t.Fatal("expected fixed error", err)
		}
	}
	for key, bad := range map[string][]string{
		"v":     {"", "01", "2", "1\n"},
		"event": {"", "disconnected", "Connected", " connected", "connected\x00", "connected\u202e", "push_card"},
		"nonce": {"", strings.Repeat("a", 31), strings.Repeat("b", 33), strings.Repeat("A", 32), strings.Repeat("g", 32), strings.Repeat("a", 31) + "\r", strings.Repeat("0", 1<<16)},
		"build": {"", "0", "01", "100000", "1.0", "+1", "-2", "１", "1\n", "1\t", "1 ", strings.Repeat("9", 1<<16)},
	} {
		r, _ := wearFixture(t)
		delete(r.Values, key)
		reject(r)
		for _, v := range bad {
			r.Values[key] = v
			reject(r)
		}
	}
	for _, key := range []string{"viewer_device_id", "model", "command", "title", "body", "version", "transcript", "\n"} {
		r, _ := wearFixture(t)
		r.Values[key] = "synthetic-only"
		reject(r)
	}
	r, _ := wearFixture(t)
	r.State = "synthetic-only"
	reject(r)
	r.State, r.Values = "", nil
	reject(r)
}
