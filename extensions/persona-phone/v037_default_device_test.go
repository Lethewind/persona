package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func v037TestDevices() (devAlpha, devMain, devFold wire.DeviceRelayDevice) {
	devAlpha = sampleDevice("dev_test_alpha", "ExamplePhone Alpha", "EX-ALPHA1", false, true)
	devMain = sampleDevice("dev_test_main", "ExamplePhone Flagship", "EX-FLAG1", false, true)
	devFold = sampleDevice("dev_test_fold", "ExampleFold", "EX-FOLD1", false, true)
	return devAlpha, devMain, devFold
}

func TestV037ManifestDefaultDeviceAndPermissions(t *testing.T) {
	var parsed struct {
		Version       string `json:"version"`
		Configuration struct {
			Properties map[string]struct {
				Type        string `json:"type"`
				Title       string `json:"title"`
				Description string `json:"description"`
				Default     any    `json:"default"`
			} `json:"properties"`
		} `json:"configuration"`
		Permissions struct {
			Hub []string `json:"hub"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(manifest, &parsed); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if parsed.Version != "0.4.13" {
		t.Fatalf("manifest version = %q, want 0.4.10", parsed.Version)
	}
	prop, ok := parsed.Configuration.Properties["default_device"]
	if !ok {
		t.Fatalf("manifest missing configuration.properties.default_device")
	}
	if prop.Type != "string" || prop.Default != "" || strings.TrimSpace(prop.Title) == "" || strings.TrimSpace(prop.Description) == "" {
		t.Fatalf("unexpected default_device property: %+v", prop)
	}
	hubPerms := strings.Join(parsed.Permissions.Hub, ",")
	for _, want := range []string{"models", "device.relay:phone_control", "assistant.events"} {
		if !strings.Contains(hubPerms, want) {
			t.Fatalf("permissions.hub missing %q: %v", want, parsed.Permissions.Hub)
		}
	}
}

func TestV037FourLevelRoutingPriority(t *testing.T) {
	devAlpha, devMain, devFold := v037TestDevices()
	hub := newFakeDeviceRelayHub(devAlpha, devMain, devFold)

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{
		"default_device":       "dev_test_main",
		"require_confirmation": false,
	}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}

	// Level 1: Explicit device beats origin_device_id and default_device
	ctxOriginFold := withOriginDeviceID(context.Background(), "dev_test_fold")
	res, _, err := a.resolveDeviceWithMeta(ctxOriginFold, "EX-ALPHA1", false, true)
	if err != nil {
		t.Fatalf("explicit resolve failed: %v", err)
	}
	if res.device.id != "dev_test_alpha" || res.source != routeSourceExplicit {
		t.Fatalf("level 1 got (%s, %s), want (dev_test_alpha, explicit)", res.device.id, res.source)
	}

	// Level 2: Originating online controllable Android device beats configured default_device
	res, _, err = a.resolveDeviceWithMeta(ctxOriginFold, "", false, true)
	if err != nil {
		t.Fatalf("origin resolve failed: %v", err)
	}
	if res.device.id != "dev_test_fold" || res.source != routeSourceOrigin {
		t.Fatalf("level 2 got (%s, %s), want (dev_test_fold, origin)", res.device.id, res.source)
	}

	// Level 2 skip when origin is unknown/non-Android/offline -> falls through to Level 3 (default_device)
	ctxDesktop := withOriginDeviceID(context.Background(), "dev_desktop_mac")
	res, _, err = a.resolveDeviceWithMeta(ctxDesktop, "", false, true)
	if err != nil {
		t.Fatalf("default_device resolve failed: %v", err)
	}
	if res.device.id != "dev_test_main" || res.source != routeSourceDefaultDevice || res.defaultFallbackNote != "" {
		t.Fatalf("level 3 got (%s, %s, note=%q), want (dev_test_main, default_device, empty)", res.device.id, res.source, res.defaultFallbackNote)
	}

	// Level 2 via connector RPC call_context.origin_device_id / client_device_id / device_id
	for _, tc := range []struct {
		name    string
		payload map[string]any
		wantID  string
	}{
		{
			name: "call_context_origin_device_id",
			payload: map[string]any{
				"contribution": connectorID,
				"name":         "personaphone_device_state",
				"args":         map[string]any{},
				"call_context": map[string]any{"origin_device_id": "dev_test_fold"},
			},
			wantID: "dev_test_fold",
		},
		{
			name: "call_context_client_device_id",
			payload: map[string]any{
				"contribution": connectorID,
				"name":         "personaphone_device_state",
				"args":         map[string]any{},
				"call_context": map[string]any{"client_device_id": "dev_test_alpha"},
			},
			wantID: "dev_test_alpha",
		},
		{
			name: "top_level_origin_device_id",
			payload: map[string]any{
				"contribution":     connectorID,
				"name":             "personaphone_device_state",
				"args":             map[string]any{},
				"origin_device_id": "dev_test_fold",
			},
			wantID: "dev_test_fold",
		},
		{
			name: "no_origin_uses_default_device",
			payload: map[string]any{
				"contribution": connectorID,
				"name":         "personaphone_device_state",
				"args":         map[string]any{},
			},
			wantID: "dev_test_main",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.payload)
			out, err := a.connector(context.Background(), "tools.call", raw)
			if err != nil {
				t.Fatalf("connector tools.call failed: %v", err)
			}
			text, _ := out.(map[string]any)["text"].(string)
			if !strings.Contains(text, "ID: "+tc.wantID) {
				t.Fatalf("expected ID %s in output:\n%s", tc.wantID, text)
			}
		})
	}
}

func TestV037DefaultDeviceByNameAndOfflineFallback(t *testing.T) {
	devAlpha, devMain, devFold := v037TestDevices()

	// Match default_device by case-insensitive model/name keyword
	hub := newFakeDeviceRelayHub(devAlpha, devMain, devFold)
	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{
		"default_device":       "flagship",
		"require_confirmation": false,
	}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}
	res, _, err := a.resolveDeviceWithMeta(context.Background(), "", false, true)
	if err != nil {
		t.Fatalf("resolve by name failed: %v", err)
	}
	if res.device.id != "dev_test_main" || res.source != routeSourceDefaultDevice {
		t.Fatalf("got (%s, %s), want (dev_test_main, default_device)", res.device.id, res.source)
	}

	// Configured default_device is offline -> falls back to Level 4 (first ready online phone) with clear note
	hubOffline := newFakeDeviceRelayHub(devAlpha, devFold)
	aOff := newApp()
	if _, err := aOff.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{
		"default_device":       "dev_test_offline",
		"require_confirmation": false,
	}), hubOffline); err != nil {
		t.Fatalf("initWithHub offline: %v", err)
	}
	resOff, _, err := aOff.resolveDeviceWithMeta(context.Background(), "", false, true)
	if err != nil {
		t.Fatalf("offline fallback resolve failed: %v", err)
	}
	if resOff.device.id != "dev_test_alpha" || resOff.source != routeSourceOnlineFirst {
		t.Fatalf("offline fallback got (%s, %s), want (dev_test_alpha, online_first)", resOff.device.id, resOff.source)
	}
	if !strings.Contains(resOff.defaultFallbackNote, "dev_test_offline") || !strings.Contains(resOff.defaultFallbackNote, "fell back") {
		t.Fatalf("expected clear fallback note, got %q", resOff.defaultFallbackNote)
	}

	// personaphone_device_state surfaces Routing note on fallback
	stateOut, err := aOff.callTool(context.Background(), "personaphone_device_state", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("device_state fallback failed: %v", err)
	}
	if !strings.Contains(stateOut, "Routing note:") || !strings.Contains(stateOut, "dev_test_offline") {
		t.Fatalf("expected Routing note in device_state output:\n%s", stateOut)
	}

	// status() guide also reports offline configured default_device
	st := aOff.status(context.Background())
	guide, _ := st["guide"].([]string)
	if !strings.Contains(strings.Join(guide, "\n"), "dev_test_offline") {
		t.Fatalf("expected offline default_device notice in status guide, got %+v", st)
	}

	// Invalid default_device rejected at init
	aBad := newApp()
	if _, err := aBad.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{
		"default_device": "bad\x00device",
	}), hub); err == nil {
		t.Fatalf("expected invalid control char default_device to be rejected")
	}
}

func TestV037ListDevicesNoBlindDefaultAndPinConfiguredFirst(t *testing.T) {
	devAlpha, devMain, devFold := v037TestDevices()
	hub := newFakeDeviceRelayHub(devAlpha, devMain, devFold)

	// 1. No default_device configured -> NO device marked as "(#1, default)"
	aAuto := newApp()
	if _, err := aAuto.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), nil), hub); err != nil {
		t.Fatalf("initWithHub auto: %v", err)
	}
	listAuto, err := aAuto.callTool(context.Background(), "personaphone_list_devices", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("list_devices auto failed: %v", err)
	}
	if strings.Contains(listAuto, ", default)") || strings.Contains(listAuto, "(#1, default)") {
		t.Fatalf("unconfigured list_devices must NOT mark #1 as default:\n%s", listAuto)
	}
	if !strings.Contains(listAuto, "ExamplePhone Alpha (#1)") || !strings.Contains(listAuto, "never hardcode #1") {
		t.Fatalf("unexpected auto list_devices output:\n%s", listAuto)
	}

	// 2. Configured default_device -> pinned to #1 with "(#1, default)", Alpha becomes #2 without default
	aCfg := newApp()
	if _, err := aCfg.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{
		"default_device": "dev_test_main",
	}), hub); err != nil {
		t.Fatalf("initWithHub cfg: %v", err)
	}
	listCfg, err := aCfg.callTool(context.Background(), "personaphone_list_devices", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("list_devices cfg failed: %v", err)
	}
	idxMain := strings.Index(listCfg, "ExamplePhone Flagship (#1, default)")
	idxAlpha := strings.Index(listCfg, "ExamplePhone Alpha (#2)")
	if idxMain < 0 || idxAlpha < 0 || idxMain >= idxAlpha {
		t.Fatalf("expected configured default_device pinned at #1 before Alpha #2:\n%s", listCfg)
	}
	if strings.Contains(listCfg, "ExamplePhone Alpha (#1") || strings.Contains(listCfg, "ExamplePhone Alpha (#2, default)") {
		t.Fatalf("Alpha must not be marked default when dev_test_main is configured:\n%s", listCfg)
	}

	// 3. Configured default_device offline -> clear offline notice, no device falsely marked default
	hubOff := newFakeDeviceRelayHub(devAlpha, devFold)
	aOff := newApp()
	if _, err := aOff.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{
		"default_device": "ExamplePhone Flagship",
	}), hubOff); err != nil {
		t.Fatalf("initWithHub off: %v", err)
	}
	listOff, err := aOff.callTool(context.Background(), "personaphone_list_devices", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("list_devices off failed: %v", err)
	}
	if strings.Contains(listOff, ", default)") {
		t.Fatalf("offline default_device must not mark another phone as default:\n%s", listOff)
	}
	if !strings.Contains(listOff, "currently offline") {
		t.Fatalf("expected offline default_device notice:\n%s", listOff)
	}
}

func assertValidViewJSON(t *testing.T, v *wire.View) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	if err := wire.CheckViewJSON(raw); err != nil {
		t.Fatalf("CheckViewJSON failed: %v\n%s", err, string(raw))
	}
}

func TestV037ConsoleUIRendersDefaultDeviceStateAndValidates(t *testing.T) {
	devAlpha, devMain, devFold := v037TestDevices()
	hub := newFakeDeviceRelayHub(devAlpha, devMain, devFold)

	findItem := func(v *wire.View, key string) *wire.Component {
		for _, s := range v.Sections {
			for i := range s.Items {
				if s.Items[i].Key == key {
					return &s.Items[i]
				}
			}
		}
		return nil
	}

	// Case A: Auto (unconfigured)
	aAuto := newApp()
	if _, err := aAuto.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), nil), hub); err != nil {
		t.Fatal(err)
	}
	vAuto, err := aAuto.render(context.Background(), &ext.UIRequest{
		UIParams: wire.UIParams{Contribution: pageUI, Locale: "zh-Hans", UIVersion: 6},
	})
	if err != nil {
		t.Fatalf("render auto: %v", err)
	}
	assertValidViewJSON(t, vAuto)
	rowAlpha := findItem(vAuto, "dev-dev_test_alpha")
	if rowAlpha == nil || strings.Contains(rowAlpha.Title, "默认") {
		t.Fatalf("auto mode must not tag Alpha as default: %+v", rowAlpha)
	}
	policyAuto := findItem(vAuto, "ext-default-device")
	if policyAuto == nil || policyAuto.Badge == nil || policyAuto.Badge.Text != "自动选择" {
		t.Fatalf("expected ext-default-device auto badge, got %+v", policyAuto)
	}

	// Case B: Configured online default_device
	aSet := newApp()
	if _, err := aSet.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{
		"default_device": "dev_test_main",
	}), hub); err != nil {
		t.Fatal(err)
	}
	vSet, err := aSet.render(context.Background(), &ext.UIRequest{
		UIParams: wire.UIParams{Contribution: pageUI, Locale: "zh-Hans", UIVersion: 6},
	})
	if err != nil {
		t.Fatalf("render set: %v", err)
	}
	assertValidViewJSON(t, vSet)
	rowMain := findItem(vSet, "dev-dev_test_main")
	if rowMain == nil || !strings.Contains(rowMain.Title, "默认") {
		t.Fatalf("configured default device must carry 默认 tag: %+v", rowMain)
	}
	policySet := findItem(vSet, "ext-default-device")
	if policySet == nil || policySet.Badge == nil || policySet.Badge.Text != "已设默认" {
		t.Fatalf("expected ext-default-device set badge, got %+v", policySet)
	}

	// Case C: Configured offline default_device
	hubOff := newFakeDeviceRelayHub(devAlpha, devFold)
	aOff := newApp()
	if _, err := aOff.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{
		"default_device": "dev_test_offline",
	}), hubOff); err != nil {
		t.Fatal(err)
	}
	vOff, err := aOff.render(context.Background(), &ext.UIRequest{
		UIParams: wire.UIParams{Contribution: pageUI, Locale: "zh-Hans", UIVersion: 6},
	})
	if err != nil {
		t.Fatalf("render off: %v", err)
	}
	assertValidViewJSON(t, vOff)
	policyOff := findItem(vOff, "ext-default-device")
	if policyOff == nil || policyOff.Badge == nil || policyOff.Badge.Text != "离线回退" {
		t.Fatalf("expected ext-default-device offline fallback badge, got %+v", policyOff)
	}

	// Ensure explicit offline explicit selector still fails closed (no accidental fallback)
	if _, _, err := aOff.resolveDeviceWithMeta(context.Background(), "dev_test_offline", false, true); !errors.Is(err, errDeviceNotFound) {
		t.Fatalf("explicit offline selector must fail closed with errDeviceNotFound, got %v", err)
	}
}
