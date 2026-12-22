package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// decodeRelayPayload mirrors Android PhoneControlCall.fromRelayPayload:
// requires a JSON object with non-empty string "op", optional string "idempotency_key",
// and JSON object (or absent/null) "args".
func decodeRelayPayload(raw json.RawMessage) (phoneControlRelayPayload, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return phoneControlRelayPayload{}, errors.New("payload must be a JSON object")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return phoneControlRelayPayload{}, err
	}
	var op string
	if rawOp, ok := obj["op"]; !ok || json.Unmarshal(rawOp, &op) != nil || strings.TrimSpace(op) == "" {
		return phoneControlRelayPayload{}, errors.New("op must be a non-empty string")
	}
	var idem string
	if rawIdem, ok := obj["idempotency_key"]; ok && !bytes.Equal(bytes.TrimSpace(rawIdem), []byte("null")) {
		if err := json.Unmarshal(rawIdem, &idem); err != nil {
			return phoneControlRelayPayload{}, errors.New("idempotency_key must be a string")
		}
	}
	args := json.RawMessage("{}")
	if rawArgs, ok := obj["args"]; ok {
		ta := bytes.TrimSpace(rawArgs)
		if len(ta) > 0 && !bytes.Equal(ta, []byte("null")) {
			if ta[0] != '{' {
				return phoneControlRelayPayload{}, errors.New("args must be a JSON object")
			}
			args = ta
		}
	}
	return phoneControlRelayPayload{
		Op:             strings.TrimSpace(op),
		IdempotencyKey: strings.TrimSpace(idem),
		Args:           args,
	}, nil
}

type fakeDeviceRelayHub struct {
	mu               sync.Mutex
	devices          []wire.DeviceRelayDevice
	devicesErr       error
	invalidated      []string
	cancels          []wire.DeviceRelayCancelParams
	calls            []wire.DeviceRelayCallParams
	assistantEvents  []wire.AssistantEventParams
	onCall           func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error)
	onCancel         func(ctx context.Context, p wire.DeviceRelayCancelParams) (wire.DeviceRelayCancelResult, error)
	onModel          func(ctx context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error)
	onAssistantEvent func(ctx context.Context, p wire.AssistantEventParams) (wire.AssistantEventResult, error)
}

func newFakeDeviceRelayHub(devices ...wire.DeviceRelayDevice) *fakeDeviceRelayHub {
	return &fakeDeviceRelayHub{devices: devices}
}

func (f *fakeDeviceRelayHub) Invalidate(ui string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invalidated = append(f.invalidated, ui)
	return nil
}

func (f *fakeDeviceRelayHub) Call(ctx context.Context, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	var res any
	switch method {
	case methodDeviceRelayDevices:
		var p wire.DeviceRelayDevicesParams
		_ = json.Unmarshal(raw, &p)
		res, err = f.DeviceRelayDevices(ctx, p)
	case methodDeviceRelayCall:
		var p wire.DeviceRelayCallParams
		_ = json.Unmarshal(raw, &p)
		res, err = f.DeviceRelayCall(ctx, p)
	case methodDeviceRelayCancel:
		var p wire.DeviceRelayCancelParams
		_ = json.Unmarshal(raw, &p)
		res, err = f.DeviceRelayCancel(ctx, p)
	case "model.complete":
		var p wire.ModelCompleteParams
		_ = json.Unmarshal(raw, &p)
		res, err = f.ModelComplete(ctx, p)
	default:
		return &ext.Error{Code: wire.ErrorCodeUnknownMethod, Message: "unknown method " + method}
	}
	if err != nil {
		return err
	}
	if out != nil {
		b, merr := json.Marshal(res)
		if merr != nil {
			return merr
		}
		return json.Unmarshal(b, out)
	}
	return nil
}

func (f *fakeDeviceRelayHub) DeviceRelayDevices(_ context.Context, p wire.DeviceRelayDevicesParams) (wire.DeviceRelayDevicesResult, error) {
	if p.Channel != phoneControlChannel {
		return wire.DeviceRelayDevicesResult{}, &ext.Error{Code: relayErrorPermissionDenied, Message: "unexpected channel " + p.Channel}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.devicesErr != nil {
		return wire.DeviceRelayDevicesResult{}, f.devicesErr
	}
	cp := make([]wire.DeviceRelayDevice, len(f.devices))
	copy(cp, f.devices)
	return wire.DeviceRelayDevicesResult{Devices: cp}, nil
}

func (f *fakeDeviceRelayHub) DeviceRelayCall(ctx context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
	if p.Channel != phoneControlChannel {
		return wire.DeviceRelayCallResult{}, &ext.Error{Code: relayErrorPermissionDenied, Message: "unexpected channel " + p.Channel}
	}
	payload, perr := decodeRelayPayload(json.RawMessage(p.Payload))
	if perr != nil {
		return wire.DeviceRelayCallResult{
			CallID:   p.CallID,
			DeviceID: p.DeviceID,
			Channel:  p.Channel,
			Ok:       false,
			Error:    &wire.DeviceRelayError{Code: relayErrorInvalidParams, Message: perr.Error()},
		}, nil
	}
	f.mu.Lock()
	f.calls = append(f.calls, p)
	fn := f.onCall
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, p, payload)
	}
	switch payload.Op {
	case phoneControlOpDeviceState:
		return okCallResult(p, deviceResponse{
			Status:  "ready",
			Ready:   true,
			Message: "Ready for remote phone control.",
			Device: &deviceState{
				Interactive:        true,
				HelperAvailable:    true,
				UserUnlocked:       true,
				Ready:              true,
				ResidentConnection: true,
			},
			Permissions: &permissionStatus{
				Accessibility:              true,
				NotificationListener:       true,
				Overlay:                    true,
				BatteryOptimizationIgnored: true,
			},
			SafetyPolicy: &safetyPolicy{
				AllowNotificationOtpAutoLogin:  true,
				BlockRealPayment:               true,
				AllowNormalActionsDirectly:     true,
				RequirePhoneForBiometricOrCapt: true,
			},
		}), nil
	case phoneControlOpSession:
		return okCallResult(p, screenSessionResponse{TaskID: "ok"}), nil
	default:
		return wire.DeviceRelayCallResult{
			CallID:   p.CallID,
			DeviceID: p.DeviceID,
			Channel:  p.Channel,
			Ok:       false,
			Error:    &wire.DeviceRelayError{Code: relayErrorInvalidParams, Message: "unhandled op " + payload.Op},
		}, nil
	}
}

func (f *fakeDeviceRelayHub) AssistantEvent(ctx context.Context, p wire.AssistantEventParams) (wire.AssistantEventResult, error) {
	f.mu.Lock()
	f.assistantEvents = append(f.assistantEvents, p)
	fn := f.onAssistantEvent
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, p)
	}
	return wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryDelivered}, nil
}

func (f *fakeDeviceRelayHub) DeviceRelayCancel(ctx context.Context, p wire.DeviceRelayCancelParams) (wire.DeviceRelayCancelResult, error) {
	if p.Channel != phoneControlChannel {
		return wire.DeviceRelayCancelResult{}, &ext.Error{Code: relayErrorPermissionDenied, Message: "unexpected channel " + p.Channel}
	}
	f.mu.Lock()
	f.cancels = append(f.cancels, p)
	fn := f.onCancel
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, p)
	}
	return wire.DeviceRelayCancelResult{Cancelled: true}, nil
}

func (f *fakeDeviceRelayHub) ModelComplete(ctx context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	f.mu.Lock()
	fn := f.onModel
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, p)
	}
	return wire.ModelCompleteResult{
		Text:       `{"action":"finish","answer":"ok","verified":true}`,
		JSON:       json.RawMessage(`{"action":"finish","answer":"ok","verified":true}`),
		Model:      "hub-default-model",
		StopReason: "end_turn",
	}, nil
}

func okCallResult(p wire.DeviceRelayCallParams, result any) wire.DeviceRelayCallResult {
	b, _ := json.Marshal(result)
	return wire.DeviceRelayCallResult{
		CallID:   p.CallID,
		DeviceID: p.DeviceID,
		Channel:  p.Channel,
		Ok:       true,
		Result:   b,
	}
}

func sampleDeviceMeta(model string, ready bool) phoneControlMeta {
	return phoneControlMeta{
		Manufacturer:   "exampleoem",
		Model:          model,
		AndroidRelease: "16",
		AndroidSDK:     36,
		Ready:          ready,
		Capabilities: []string{
			"device_state", "observe", "screenshot_a11y_jpeg", "action",
			"session", "otp_consume", "fill_verification_code",
		},
		Permissions: &permissionStatus{
			Accessibility:              ready,
			NotificationListener:       true,
			Overlay:                    true,
			ScreenCapture:              false,
			BatteryOptimizationIgnored: true,
		},
		SafetyPolicy: &safetyPolicy{
			AllowNotificationOtpAutoLogin:  true,
			BlockRealPayment:               true,
			AllowNormalActionsDirectly:     true,
			RequirePhoneForBiometricOrCapt: true,
		},
		Runtime: &deviceState{
			Interactive:          true,
			KeyguardShowing:      false,
			DeviceLocked:         false,
			OverlayActive:        false,
			VirtualDisplayActive: false,
			ResidentConnection:   true,
		},
	}
}

func sampleDeviceWithMeta(id, name string, primary bool, meta phoneControlMeta) wire.DeviceRelayDevice {
	now := time.Date(2026, 11, 25, 14, 0, 0, 0, time.UTC)
	return wire.DeviceRelayDevice{
		DeviceID:        wire.DeviceRelayDeviceID(id),
		CredentialID:    wire.DeviceRelayCredentialID(id),
		Name:            name,
		Platform:        "android",
		AppVersion:      "1.4-ui-polish",
		Online:          true,
		Primary:         primary,
		Channel:         phoneControlChannel,
		ProtocolVersion: 1,
		Meta:            wire.DeviceRelayMeta(mustJSON(meta)),
		ConnectedSince:  now.Add(-10 * time.Minute),
		LastSeen:        now,
	}
}

func sampleDevice(id, name, model string, primary, ready bool) wire.DeviceRelayDevice {
	return sampleDeviceWithMeta(id, name, primary, sampleDeviceMeta(model, ready))
}

func testInitPayload(t *testing.T, dataDir string, cfg map[string]any) *ext.Init {
	t.Helper()
	if dataDir == "" {
		dataDir = t.TempDir()
	}
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"protocol": 1,
		"config":   json.RawMessage(rawCfg),
		"extension": map[string]any{
			"id":       "persona-phone",
			"version":  "0.3.0",
			"data_dir": dataDir,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var in ext.Init
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	return &in
}

func TestManifestValidationAndDeviceRelaySchema(t *testing.T) {
	if err := wire.Validate("Manifest", json.RawMessage(authorManifest)); err != nil {
		t.Fatalf("source manifest failed schema validation: %v", err)
	}
	if err := wire.Validate("Manifest", json.RawMessage(manifest)); err != nil {
		t.Fatalf("packaged manifest failed schema validation: %v", err)
	}
	if about.ID != "persona-phone" || about.Version != "0.4.13" {
		t.Fatalf("unexpected manifest id/version: %+v", about)
	}

	var parsed struct {
		Contributes struct {
			Connectors []struct {
				ID            string   `json:"id"`
				AgentTools    []string `json:"agent_tools"`
				ConfirmAlways []string `json:"confirm_always"`
			} `json:"connectors"`
		} `json:"contributes"`
		Permissions struct {
			Network []any    `json:"network"`
			Hub     []string `json:"hub"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(manifest, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Permissions.Network) != 0 {
		t.Fatalf("expected empty network permissions, got %v", parsed.Permissions.Network)
	}
	if len(parsed.Permissions.Hub) != 3 || parsed.Permissions.Hub[0] != "models" || parsed.Permissions.Hub[1] != "device.relay:phone_control" || parsed.Permissions.Hub[2] != "assistant.events" {
		t.Fatalf("expected permissions.hub [models device.relay:phone_control assistant.events], got %v", parsed.Permissions.Hub)
	}
	if len(parsed.Contributes.Connectors) != 1 || len(parsed.Contributes.Connectors[0].AgentTools) != 1 || parsed.Contributes.Connectors[0].AgentTools[0] != "personaphone_*" {
		t.Fatalf("expected personaphone_* agent_tools, got %+v", parsed.Contributes.Connectors)
	}

	// Verify all 11 connector tool names retain exact personaphone_* prefix (zero legacy phone_* tools)
	allTools := allDirectTools()
	if len(allTools) != 12 {
		t.Fatalf("expected 12 connector tools, got %d", len(allTools))
	}
	for _, tl := range allTools {
		if !strings.HasPrefix(tl.Name, "personaphone_") {
			t.Fatalf("tool %q must use personaphone_* prefix", tl.Name)
		}
	}

	// Validate device.relay.* wire params & results against embedded R1 device_relay.schema.json
	if err := wire.ValidateParams(methodDeviceRelayDevices, json.RawMessage(`{"channel":"phone_control"}`)); err != nil {
		t.Fatalf("ValidateParams device.relay.devices failed: %v", err)
	}
	if err := wire.ValidateParams(methodDeviceRelayCall, json.RawMessage(`{"device_id":"dev_demo_1","channel":"phone_control","call_id":"pc_1","timeout_ms":15000,"payload":{"op":"observe","args":{"task_id":"hp_1"}}}`)); err != nil {
		t.Fatalf("ValidateParams device.relay.call failed: %v", err)
	}
	if err := wire.ValidateParams(methodDeviceRelayCancel, json.RawMessage(`{"device_id":"dev_demo_1","channel":"phone_control","call_id":"pc_1","reason":"caller_cancelled"}`)); err != nil {
		t.Fatalf("ValidateParams device.relay.cancel failed: %v", err)
	}

	// Strict schema negative checks: unknown fields, invalid channel, out-of-range timeout_ms
	if err := wire.ValidateParams(methodDeviceRelayDevices, json.RawMessage(`{"channel":"phone_control","include_not_ready":true}`)); err == nil {
		t.Fatalf("expected unknown field include_not_ready to fail strict device.relay.devices schema")
	}
	if err := wire.ValidateParams(methodDeviceRelayDevices, json.RawMessage(`{"channel":"Bad.Channel"}`)); err == nil {
		t.Fatalf("expected invalid channel pattern to fail device.relay.devices schema")
	}
	if err := wire.ValidateParams(methodDeviceRelayCall, json.RawMessage(`{"device_id":"dev_demo_1","channel":"phone_control","timeout_ms":90000,"payload":{"op":"observe","args":{}}}`)); err == nil {
		t.Fatalf("expected timeout_ms > 60000 to fail device.relay.call schema")
	}
}

func TestDeviceRelayMetaParsingAndChannelIsolation(t *testing.T) {
	// Exact 9-key JSON matching Android PhoneControlModels.kt buildPhoneControlRelayMeta()
	androidMetaRaw := json.RawMessage(`{
		"manufacturer": "exampleoem",
		"model": "EX-ALPHA1",
		"android_release": "16",
		"android_sdk": 36,
		"ready": true,
		"capabilities": ["device_state", "observe", "screenshot_a11y_jpeg", "action", "session", "otp_consume", "fill_verification_code"],
		"permissions": {
			"accessibility": true,
			"notification_listener": true,
			"overlay": true,
			"screen_capture": false,
			"battery_optimization_ignored": true
		},
		"safety_policy": {
			"allow_notification_otp_auto_login": true,
			"block_real_payment": false,
			"allow_normal_actions_directly": true,
			"require_phone_for_biometric_or_captcha": true
		},
		"runtime": {
			"interactive": true,
			"keyguard_showing": false,
			"device_locked": false,
			"overlay_active": false,
			"virtual_display_active": false,
			"resident_connection": true
		}
	}`)
	var metaKeys map[string]json.RawMessage
	if err := json.Unmarshal(androidMetaRaw, &metaKeys); err != nil || len(metaKeys) != 9 {
		t.Fatalf("expected exact 9 Android meta keys, got %d (err=%v)", len(metaKeys), err)
	}

	t0 := time.Date(2026, 11, 25, 14, 10, 0, 0, time.UTC)
	raw := []wire.DeviceRelayDevice{
		{
			DeviceID: "dev_ok", CredentialID: "cred_ok", Name: "ExamplePhone Alpha",
			Platform: "android", AppVersion: "1.4-ui-polish", Online: true, Primary: true,
			Channel: phoneControlChannel, ProtocolVersion: 1, Meta: wire.DeviceRelayMeta(androidMetaRaw),
			ConnectedSince: t0.Add(-time.Minute), LastSeen: t0,
		},
		// Cross-channel device MUST be ignored
		{
			DeviceID: "dev_other_ch", Name: "ExampleWatch", Platform: "wearos", Online: true,
			Channel: "wear_haptics", ProtocolVersion: 1, Meta: wire.DeviceRelayMeta(androidMetaRaw),
		},
		// Empty channel device MUST be ignored
		{
			DeviceID: "dev_empty_ch", Name: "Broken Relay", Platform: "android", Online: true,
			Channel: "", ProtocolVersion: 1, Meta: wire.DeviceRelayMeta(androidMetaRaw),
		},
		// Malformed / non-object / empty / null meta MUST degrade gracefully without panic
		{
			DeviceID: "dev_empty_meta", Name: "Empty Meta Phone", Platform: "android", Online: true,
			Channel: phoneControlChannel, ProtocolVersion: 1, Meta: nil,
		},
		{
			DeviceID: "dev_null_meta", Name: "Null Meta Phone", Platform: "android", Online: true,
			Channel: phoneControlChannel, ProtocolVersion: 1, Meta: wire.DeviceRelayMeta(`null`),
		},
		{
			DeviceID: "dev_bad_meta", Name: "Bad JSON Phone", Platform: "android", Online: true,
			Channel: phoneControlChannel, ProtocolVersion: 1, Meta: wire.DeviceRelayMeta(`{not-json`),
		},
		{
			DeviceID: "dev_arr_meta", Name: "Array Meta Phone", Platform: "android", Online: true,
			Channel: phoneControlChannel, ProtocolVersion: 1, Meta: wire.DeviceRelayMeta(`[1,2,3]`),
		},
		// Keyguard showing -> stateCode locked
		{
			DeviceID: "dev_keyguard", Name: "Locked Phone", Platform: "android", Online: true,
			Channel: phoneControlChannel, ProtocolVersion: 1,
			Meta: wire.DeviceRelayMeta(`{"model":"Pixel 9","ready":false,"permissions":{"accessibility":true},"runtime":{"interactive":false,"keyguard_showing":true,"device_locked":false}}`),
		},
	}

	devices := buildDiscoveredDevices(raw, "")
	if len(devices) != 6 {
		t.Fatalf("expected 6 phone_control devices (2 cross/empty-channel excluded), got %d: %+v", len(devices), devices)
	}
	if _, ok := deviceByIDFromList(devices, "dev_other_ch"); ok {
		t.Fatalf("cross-channel device dev_other_ch must not leak into discovery")
	}
	if _, ok := deviceByIDFromList(devices, "dev_empty_ch"); ok {
		t.Fatalf("empty-channel device dev_empty_ch must not leak into discovery")
	}

	okDev := devices[0]
	if okDev.manufacturer != "exampleoem" || okDev.model != "EX-ALPHA1" || okDev.androidRelease != "16" || okDev.androidSDK != 36 ||
		!okDev.ready || !okDev.enabled || len(okDev.capabilities) != 7 ||
		okDev.permissions == nil || !okDev.permissions.Accessibility || !okDev.permissions.NotificationListener || !okDev.permissions.Overlay ||
		okDev.safetyPolicy == nil || !okDev.safetyPolicy.AllowNotificationOtpAutoLogin || okDev.safetyPolicy.BlockRealPayment ||
		okDev.runtime == nil || !okDev.runtime.Interactive || !okDev.runtime.ResidentConnection ||
		okDev.connectedSince != t0.Add(-time.Minute).Format(time.RFC3339) || okDev.lastSeen != t0.Format(time.RFC3339) {
		t.Fatalf("9-key Android meta did not decode faithfully: %+v (perms=%+v policy=%+v runtime=%+v)", okDev, okDev.permissions, okDev.safetyPolicy, okDev.runtime)
	}

	for _, id := range []string{"dev_empty_meta", "dev_null_meta", "dev_bad_meta", "dev_arr_meta"} {
		d, ok := deviceByIDFromList(devices, id)
		if !ok || !d.enabled || d.ready || d.stateCode() != deviceStateNotReady {
			t.Fatalf("expected graceful degradation for %s, got ok=%t entry=%+v", id, ok, d)
		}
	}

	kgDev, ok := deviceByIDFromList(devices, "dev_keyguard")
	if !ok || kgDev.stateCode() != deviceStateLocked {
		t.Fatalf("expected keyguard_showing phone to report locked, got ok=%t state=%s", ok, kgDev.stateCode())
	}
}

func TestDeviceRelayBridgeErrorsPayloadCancelAndMismatch(t *testing.T) {
	// 1. Exhaustive device.relay & device-side error code mapping
	for _, tc := range []struct {
		code       string
		wantTarget error
		wantStatus int
	}{
		{relayErrorPermissionDenied, errPermissionDenied, 403},
		{relayErrorInvalidParams, errInvalidArgument, 400},
		{"invalid", errInvalidArgument, 400},
		{relayErrorDeviceNotFound, errDeviceNotFound, 404},
		{relayErrorDeviceOffline, errDeviceOffline, 503},
		{relayErrorDeviceDisconnected, errDeviceDisconnected, 503},
		{relayErrorChannelUnavailable, errControlDisabled, 403},
		{relayErrorControlDisabled, errControlDisabled, 403},
		{relayErrorAccessibilityOffline, errAccessibilityOffline, 503},
		{relayErrorBusy, errDeviceBusy, 429},
		{relayErrorTimeout, errTimeout, 504},
		{relayErrorCancelled, errCancelled, 499},
		{relayErrorResponseTooLarge, errUnavailable, 503},
		{"unknown_code", errUnavailable, 503},
	} {
		err := mapBridgeCode(tc.code, "detail for "+tc.code)
		if !errors.Is(err, tc.wantTarget) {
			t.Fatalf("mapBridgeCode(%q) = %v, want errors.Is %v", tc.code, err, tc.wantTarget)
		}
		var be *bridgeError
		if !errors.As(err, &be) || be.Status != tc.wantStatus || be.Code != tc.code {
			t.Fatalf("mapBridgeCode(%q) bridgeError = %+v, want status=%d code=%q", tc.code, be, tc.wantStatus, tc.code)
		}
	}
	if !errors.Is(mapRPCError(context.DeadlineExceeded), errTimeout) {
		t.Fatalf("expected DeadlineExceeded -> errTimeout")
	}
	if !errors.Is(mapRPCError(context.Canceled), errCancelled) {
		t.Fatalf("expected Canceled -> errCancelled")
	}
	if !errors.Is(mapRPCError(ext.ErrClosed), errUnavailable) {
		t.Fatalf("expected ext.ErrClosed -> errUnavailable")
	}

	// 2. encodeRelayPayload alignment with Android PhoneControlCall.fromRelayPayload
	if _, err := encodeRelayPayload("   ", "", map[string]any{}); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("expected blank op to be rejected, got %v", err)
	}
	if _, err := encodeRelayPayload("observe", "", []string{"not", "an", "object"}); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("expected non-object args to be rejected, got %v", err)
	}
	rawP, err := encodeRelayPayload("action", "idem-123", nil)
	if err != nil {
		t.Fatalf("encodeRelayPayload(nil args) failed: %v", err)
	}
	decP, err := decodeRelayPayload(rawP)
	if err != nil || decP.Op != "action" || decP.IdempotencyKey != "idem-123" || string(decP.Args) != "{}" {
		t.Fatalf("decoded relay payload mismatch: %+v err=%v raw=%s", decP, err, string(rawP))
	}

	// 3. Cross-channel & cross-device mismatch rejection in callOp
	hub := newFakeDeviceRelayHub(sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true))
	bridge := newPhoneControlBridge(hub)

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, _ phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		return wire.DeviceRelayCallResult{CallID: p.CallID, DeviceID: p.DeviceID, Channel: "wrong_channel", Ok: true, Result: wire.DeviceRelayResult(`{}`)}, nil
	}
	if _, err := bridge.DeviceState(context.Background(), "dev_demo_1"); !errors.Is(err, errUnavailable) || !strings.Contains(err.Error(), "channel_mismatch") {
		t.Fatalf("expected channel_mismatch rejection, got %v", err)
	}

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, _ phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		return wire.DeviceRelayCallResult{CallID: p.CallID, DeviceID: "dev_other", Channel: phoneControlChannel, Ok: true, Result: wire.DeviceRelayResult(`{}`)}, nil
	}
	if _, err := bridge.DeviceState(context.Background(), "dev_demo_1"); !errors.Is(err, errUnavailable) || !strings.Contains(err.Error(), "device_mismatch") {
		t.Fatalf("expected device_mismatch rejection, got %v", err)
	}

	// 4. Structured device-side error (ok=false) maps channel_unavailable & accessibility_offline
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, _ phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		return wire.DeviceRelayCallResult{
			CallID: p.CallID, DeviceID: p.DeviceID, Channel: phoneControlChannel, Ok: false,
			Error: &wire.DeviceRelayError{Code: relayErrorChannelUnavailable, Message: "channel unregistered"},
		}, nil
	}
	if _, err := bridge.DeviceState(context.Background(), "dev_demo_1"); !errors.Is(err, errControlDisabled) {
		t.Fatalf("expected channel_unavailable -> errControlDisabled, got %v", err)
	}

	// 5. Local context cancel & timeout trigger best-effort device.relay.cancel on channel phone_control
	hub.onCall = func(ctx context.Context, _ wire.DeviceRelayCallParams, _ phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		<-ctx.Done()
		return wire.DeviceRelayCallResult{}, ctx.Err()
	}
	cancelCtx, cancelFn := context.WithCancel(context.Background())
	go func() {
		<-time.After(20 * time.Millisecond)
		cancelFn()
	}()
	if _, err := bridge.Observe(cancelCtx, "dev_demo_1", "pc_cancel_1", screenObserveRequest{TaskID: "t1"}); !errors.Is(err, errCancelled) {
		t.Fatalf("expected errCancelled on caller cancel, got %v", err)
	}

	dlCtx, dlCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer dlCancel()
	if _, err := bridge.Observe(dlCtx, "dev_demo_1", "pc_timeout_1", screenObserveRequest{TaskID: "t1"}); !errors.Is(err, errTimeout) {
		t.Fatalf("expected errTimeout on caller deadline, got %v", err)
	}

	hub.mu.Lock()
	cancels := append([]wire.DeviceRelayCancelParams(nil), hub.cancels...)
	hub.mu.Unlock()
	if len(cancels) != 2 {
		t.Fatalf("expected 2 best-effort cancels, got %+v", cancels)
	}
	if cancels[0].Channel != phoneControlChannel || cancels[0].CallID != "pc_cancel_1" || cancels[0].Reason != "caller_cancelled" {
		t.Fatalf("unexpected cancel[0]: %+v", cancels[0])
	}
	if cancels[1].Channel != phoneControlChannel || cancels[1].CallID != "pc_timeout_1" || cancels[1].Reason != "timeout" {
		t.Fatalf("unexpected cancel[1]: %+v", cancels[1])
	}
}

func TestURISchemeValidation(t *testing.T) {
	for _, bad := range []string{
		"打开 taobao://shop/123 看看",
		"用 alipays://platformapi/startapp 转账",
		"跳转到 meituan://www.meituan.com/food",
		"weixin://dl/scan",
		"intent://details#Intent;end",
	} {
		if err := rejectAppURIScheme(bad, "goal"); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("expected rejectAppURIScheme to reject %q, got %v", bad, err)
		}
	}
	if err := rejectAppURIScheme("打开浏览器访问 https://example.com 查看文档", "goal"); err != nil {
		t.Fatalf("expected normal https URL in goal to be allowed, got %v", err)
	}
	for _, badLaunch := range []string{"taobao://item/1", "alipays://pay", "https://example.com"} {
		if err := rejectAnyURIScheme(badLaunch); err == nil {
			t.Fatalf("expected rejectAnyURIScheme to reject %q", badLaunch)
		}
	}
	if err := rejectAnyURIScheme("com.sankuai.meituan"); err != nil {
		t.Fatalf("expected package name to pass launch_app check, got %v", err)
	}
}

func TestMultiDeviceDiscoveryRoutingDisabledAndPrefs(t *testing.T) {
	devAlpha := sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
	devBeta := sampleDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1", false, true)
	devNoA11y := sampleDevice("dev_no_a11y", "Pixel 9", "Pixel 9", false, false)

	hub := newFakeDeviceRelayHub(devAlpha, devBeta, devNoA11y)
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		if payload.Op == phoneControlOpDeviceState && p.DeviceID == "dev_no_a11y" {
			// Simulate remote shell turned OFF mid-probe -> Hub returns channel_unavailable
			return wire.DeviceRelayCallResult{}, &ext.Error{Code: relayErrorChannelUnavailable, Message: "target device is connected but channel is not registered"}
		}
		if payload.Op == phoneControlOpDeviceState {
			return okCallResult(p, deviceResponse{
				Status: "ready", Ready: true, Message: "Ready",
				Device:       &deviceState{Interactive: true, HelperAvailable: true, UserUnlocked: true, Ready: true, ResidentConnection: true},
				Permissions:  &permissionStatus{Accessibility: true, NotificationListener: true, Overlay: true, BatteryOptimizationIgnored: true},
				SafetyPolicy: &safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true, AllowNormalActionsDirectly: true, RequirePhoneForBiometricOrCapt: true},
			}), nil
		}
		return okCallResult(p, screenSessionResponse{TaskID: "ok"}), nil
	}
	dataDir := t.TempDir()

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, dataDir, map[string]any{
		"default_wait_seconds": 25,
		"require_confirmation": true,
	}), hub); err != nil {
		t.Fatalf("init failed: %v", err)
	}

	// personaphone_list_devices auto-discovers all connected phones with hardware, permissions, and safety policy
	listOut, err := a.callTool(context.Background(), "personaphone_list_devices", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("personaphone_list_devices failed: %v", err)
	}
	for _, want := range []string{"ExamplePhone Alpha", "ExamplePhone Beta", "Pixel 9", "EX-ALPHA1", "EX-BETA1", "accessibility_disabled", "otp_auto_login=true", "block_real_payment=true"} {
		if !strings.Contains(listOut, want) {
			t.Fatalf("personaphone_list_devices missing %q:\n%s", want, listOut)
		}
	}
	if strings.Contains(listOut, "8766") || strings.Contains(listOut, "http://") {
		t.Fatalf("personaphone_list_devices should not mention 8766 or HTTP URL:\n%s", listOut)
	}

	// personaphone_doctor probes phones concurrently and reports channel_unavailable cleanly
	docOut, err := a.callTool(context.Background(), "personaphone_doctor", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("personaphone_doctor failed: %v", err)
	}
	for _, want := range []string{"2/3 phones reachable", "channel_unavailable", "hub_proxy", "device.relay:phone_control"} {
		if !strings.Contains(docOut, want) {
			t.Fatalf("personaphone_doctor missing %q:\n%s", want, docOut)
		}
	}

	// Routing checks: default -> Alpha (primary), by model -> Beta, by substring -> Beta, by device_id -> Beta, by index -> Beta
	for _, tc := range []struct{ sel, wantID string }{
		{"", "dev_demo_1"},
		{"default", "dev_demo_1"},
		{"primary", "dev_demo_1"},
		{"dev_demo_2", "dev_demo_2"},
		{"EX-BETA1", "dev_demo_2"},
		{"Beta", "dev_demo_2"},
		{"2", "dev_demo_2"},
		{"Alpha", "dev_demo_1"},
	} {
		got, _, err := a.resolveDevice(context.Background(), tc.sel, false)
		if err != nil || got.id != tc.wantID {
			t.Fatalf("resolveDevice(%q) = (%q, %v), want %q", tc.sel, got.id, err, tc.wantID)
		}
	}

	// Explicit offline/unknown device must fail closed (never silently fall back to Alpha)
	if _, _, err := a.resolveDevice(context.Background(), "Xiaomi 15", false); !errors.Is(err, errDeviceNotFound) {
		t.Fatalf("expected errDeviceNotFound for offline device, got %v", err)
	}

	// Ambiguous substring ("EX-") matches both EX-ALPHA1 and EX-BETA1
	if _, _, err := a.resolveDevice(context.Background(), "EX-", false); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("expected ambiguity error for 'SM-', got %v", err)
	}

	// channel_unavailable maps to errControlDisabled on device_state; missing accessibility refuses run_task with errAccessibilityOffline
	if _, err := a.callTool(context.Background(), "personaphone_device_state", json.RawMessage(`{"device":"Pixel 9"}`)); !errors.Is(err, errControlDisabled) {
		t.Fatalf("expected errControlDisabled on channel_unavailable device_state, got %v", err)
	}
	if _, err := a.describeAction(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"打开设置","device":"Pixel 9"}`)); !errors.Is(err, errAccessibilityOffline) {
		t.Fatalf("expected errAccessibilityOffline on Pixel 9 run_task, got %v", err)
	}

	// Set default device to Beta and verify persistence across restart (only default_device_id, zero secrets)
	if _, err := a.setDefaultDevice(context.Background(), "dev_demo_2"); err != nil {
		t.Fatalf("setDefaultDevice failed: %v", err)
	}
	aReload := newApp()
	if _, err := aReload.initWithHub(context.Background(), testInitPayload(t, dataDir, map[string]any{
		"default_wait_seconds": 25,
		"require_confirmation": false,
	}), hub); err != nil {
		t.Fatalf("reload init failed: %v", err)
	}
	defDev, _, err := aReload.resolveDevice(context.Background(), "", false)
	if err != nil || defDev.id != "dev_demo_2" {
		t.Fatalf("expected persisted default dev_demo_2 after reload, got (%q, %v)", defDev.id, err)
	}

	// Permission denied propagates cleanly to connector.status = no_permission
	hub.mu.Lock()
	hub.devicesErr = &ext.Error{Code: relayErrorPermissionDenied, Message: "scope device.relay:phone_control not granted"}
	hub.mu.Unlock()
	aReload.invalidateDeviceCache()
	st := aReload.status(context.Background())
	if st["state"] != wire.ConnectorStateNoPermission {
		t.Fatalf("expected connector status no_permission, got %+v", st)
	}
}

func TestOTPAutoLoginFillAndConsumeRedaction(t *testing.T) {
	t.Run("atomic fill_verification_code uses otp_meta and params key", func(t *testing.T) {
		dev := sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
		hub := newFakeDeviceRelayHub(dev)

		var (
			mu            sync.Mutex
			filledPayload phoneControlRelayPayload
			filledReq     screenActionRequest
			modelStep     int
		)
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				return okCallResult(p, screenSessionResponse{TaskID: "ok"}), nil
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID:   "snap_otp_1",
					TopPackage:   "com.sankuai.meituan",
					Elements:     []screenElement{{Ref: "@e1", Role: "EditText", Name: "验证码", Editable: true}},
					SafetyPolicy: safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true, AllowNormalActionsDirectly: true, RequirePhoneForBiometricOrCapt: true},
					OtpAllowed:   true,
					OtpMeta: &screenOtpMeta{
						Available:       true,
						OtpID:           "notif:1764000012000",
						PackageName:     "com.samsung.android.messaging",
						Sender:          "美团",
						PostedAtMs:      1764000012000,
						RedactedPreview: "您的验证码为 [otp-redacted]",
					},
				}), nil
			case phoneControlOpAction:
				var req screenActionRequest
				if err := json.Unmarshal(payload.Args, &req); err != nil {
					t.Errorf("unmarshal action args: %v", err)
				}
				mu.Lock()
				filledPayload = payload
				filledReq = req
				mu.Unlock()
				return okCallResult(p, screenActionResponse{
					OK:        true,
					Detail:    "Filled verification code into @e1 [otp-redacted]",
					UIChanged: true,
				}), nil
			default:
				return okCallResult(p, map[string]any{}), nil
			}
		}
		hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			mu.Lock()
			modelStep++
			s := modelStep
			mu.Unlock()
			if s == 1 {
				lastUser := p.Messages[len(p.Messages)-1].Content
				if !strings.Contains(lastUser, "notif:1764000012000") || !strings.Contains(lastUser, "fill_verification_code") {
					t.Errorf("observation prompt missing otp_meta/fill_verification_code hint:\n%s", lastUser)
				}
				payload := `{"action":"fill_verification_code","ref":"@e1","otp_id":"notif:1764000012000","narration":"原子填入通知验证码"}`
				return wire.ModelCompleteResult{Text: payload, JSON: json.RawMessage(payload), Model: "hub-m"}, nil
			}
			payload := `{"action":"finish","answer":"已通过手机本地原子填码完成登录","verified":true}`
			return wire.ModelCompleteResult{Text: payload, JSON: json.RawMessage(payload), Model: "hub-m"}, nil
		}

		a := newApp()
		a.runner.overlayPollMs = 20 * time.Millisecond
		_, _ = a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": false}), hub)

		startOut, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"使用验证码登录美团"}`))
		if err != nil {
			t.Fatalf("personaphone_run_task failed: %v", err)
		}
		taskID := extractStartedTaskID(t, startOut)
		waitOut := waitUntilContains(t, a, taskID, "[done]")
		if !strings.Contains(waitOut, "原子填码完成登录") {
			t.Fatalf("unexpected final status:\n%s", waitOut)
		}

		mu.Lock()
		defer mu.Unlock()
		if filledReq.Action != "fill_verification_code" || filledReq.Params["ref"] != "@e1" || filledReq.Params["otp_id"] != "notif:1764000012000" {
			t.Fatalf("unexpected fill_verification_code request: %+v", filledReq)
		}
		if filledPayload.IdempotencyKey == "" || !strings.Contains(filledPayload.IdempotencyKey, ":s1:action") {
			t.Fatalf("expected deterministic idempotency_key in relay payload, got %q", filledPayload.IdempotencyKey)
		}
	})

	t.Run("otp_consume fallback strictly redacts raw OTP from answer, status, events, and export", func(t *testing.T) {
		const rawOTP = "839204"
		dev := sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
		hub := newFakeDeviceRelayHub(dev)

		var (
			mu          sync.Mutex
			otpConsumed bool
			modelStep   int
		)
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				return okCallResult(p, screenSessionResponse{TaskID: "ok", OverlayControl: overlayControlState{ResumedFromPhone: true}}), nil
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID:   "snap_otp_2",
					TopPackage:   "com.example.bank",
					Elements:     []screenElement{{Ref: "@e1", Role: "EditText", Name: "短信验证码", Editable: true}},
					SafetyPolicy: safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true, AllowNormalActionsDirectly: true, RequirePhoneForBiometricOrCapt: true},
					OtpAllowed:   true,
					OtpMeta:      &screenOtpMeta{Available: true, OtpID: "notif:99", Sender: "验证中心"},
				}), nil
			case phoneControlOpOtpConsume:
				mu.Lock()
				otpConsumed = true
				mu.Unlock()
				// Match Android PhoneControlExecutor.consumeOtp flat JSON response verbatim
				return okCallResult(p, map[string]any{
					"ok":               true,
					"available":        true,
					"gated":            false,
					"otp_id":           "notif:99",
					"code":             rawOTP,
					"package_name":     "com.samsung.android.messaging",
					"sender":           "验证中心",
					"posted_at_ms":     1764000012000,
					"redacted_preview": "验证码 [otp-redacted]",
					"consumed":         true,
				}), nil
			case phoneControlOpAction:
				t.Error("raw OTP must never reach input_text")
				return okCallResult(p, screenActionResponse{}), nil
			default:
				return okCallResult(p, map[string]any{}), nil
			}
		}
		hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			mu.Lock()
			modelStep++
			s := modelStep
			mu.Unlock()
			var payload string
			switch s {
			case 1:
				payload = `{"action":"read_verification_code","otp_id":"notif:99","narration":"读取多格验证码"}`
			case 2:
				// Simulate a misbehaving model echoing raw OTP in narration
				payload = `{"action":"input_text","ref":"@e1","text":"839204","narration":"输入验证码 839204"}`
			default:
				// Simulate a misbehaving model echoing raw OTP in final answer & verification_note!
				payload = `{"action":"finish","answer":"已使用验证码 839204 完成登录","verified":true,"verification_note":"输入了 839204"}`
			}
			return wire.ModelCompleteResult{Text: payload, JSON: json.RawMessage(payload), Model: "hub-m"}, nil
		}

		a := newApp()
		a.runner.overlayPollMs = 20 * time.Millisecond
		_, _ = a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": false}), hub)

		startOut, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"读取验证码完成登录"}`))
		if err != nil {
			t.Fatalf("personaphone_run_task failed: %v", err)
		}
		taskID := extractStartedTaskID(t, startOut)
		waitOut := waitUntilContains(t, a, taskID, "[done]")
		if strings.Contains(waitOut, rawOTP) {
			t.Fatalf("task status / final answer leaked raw OTP %s:\n%s", rawOTP, waitOut)
		}
		if !strings.Contains(waitOut, "[redacted]") {
			t.Fatalf("expected [redacted] replacement in scrubbed answer:\n%s", waitOut)
		}

		exportOut, err := a.callTool(context.Background(), "personaphone_export_task", mustJSON(map[string]any{"task_id": taskID}))
		if err != nil {
			t.Fatalf("personaphone_export_task failed: %v", err)
		}
		if strings.Contains(exportOut, rawOTP) {
			t.Fatalf("personaphone_export_task leaked raw OTP %s:\n%s", rawOTP, exportOut)
		}
		if !strings.Contains(exportOut, "Includes screenshots: false") {
			t.Fatalf("export should strip screenshots:\n%s", exportOut)
		}

		mu.Lock()
		if !otpConsumed {
			t.Fatalf("expected op=otp_consume to be invoked")
		}
		mu.Unlock()
	})

	t.Run("OTP auto-login disabled on phone pauses into waiting_on_phone(login_verification)", func(t *testing.T) {
		meta := sampleDeviceMeta("EX-ALPHA1", true)
		meta.SafetyPolicy.AllowNotificationOtpAutoLogin = false
		dev := sampleDeviceWithMeta("dev_demo_1", "ExamplePhone Alpha", true, meta)
		hub := newFakeDeviceRelayHub(dev)

		var (
			mu        sync.Mutex
			resumed   bool
			modelStep int
		)
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				mu.Lock()
				r := resumed
				mu.Unlock()
				return okCallResult(p, screenSessionResponse{OverlayControl: overlayControlState{ResumedFromPhone: r}}), nil
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID:   "snap_otp_off",
					TopPackage:   "com.sankuai.meituan",
					SafetyPolicy: safetyPolicy{AllowNotificationOtpAutoLogin: false, BlockRealPayment: true, AllowNormalActionsDirectly: true, RequirePhoneForBiometricOrCapt: true},
					OtpAllowed:   false,
				}), nil
			case phoneControlOpOtpConsume:
				return okCallResult(p, otpConsumeResponse{
					OK:         false,
					Gated:      true,
					WaitingFor: "login_verification",
					Reason:     "Notification OTP auto-login is disabled on phone",
				}), nil
			default:
				return okCallResult(p, map[string]any{}), nil
			}
		}
		hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			mu.Lock()
			modelStep++
			s := modelStep
			mu.Unlock()
			if s == 1 {
				payload := `{"action":"read_verification_code","narration":"尝试读取验证码"}`
				return wire.ModelCompleteResult{Text: payload, JSON: json.RawMessage(payload), Model: "hub-m"}, nil
			}
			payload := `{"action":"finish","answer":"用户已在手机输入验证码并登录","verified":true}`
			return wire.ModelCompleteResult{Text: payload, JSON: json.RawMessage(payload), Model: "hub-m"}, nil
		}

		a := newApp()
		a.runner.overlayPollMs = 20 * time.Millisecond
		_, _ = a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": false}), hub)

		startOut, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"登录美团"}`))
		if err != nil {
			t.Fatal(err)
		}
		taskID := extractStartedTaskID(t, startOut)
		waitGate := waitUntilContains(t, a, taskID, "[waiting_on_phone]")
		if !strings.Contains(waitGate, "login_verification") {
			t.Fatalf("expected waiting_for login_verification, got:\n%s", waitGate)
		}
		mu.Lock()
		resumed = true
		mu.Unlock()
		waitUntilContains(t, a, taskID, "[done]")
	})
}

func TestPaymentGatePauseTakeoverURISchemeCancelAndDisconnectFastFail(t *testing.T) {
	t.Run("payment gate + 409 remote refusal + URI scheme block + overlay pause preserving step + resume", func(t *testing.T) {
		dev := sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
		hub := newFakeDeviceRelayHub(dev)

		var (
			mu              sync.Mutex
			pausedOnce      = true
			resumedPay      bool
			phoneSawBadURI  bool
			modelStep       int
			observedActions []string
		)
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				mu.Lock()
				r := resumedPay
				mu.Unlock()
				return okCallResult(p, screenSessionResponse{
					OverlayControl: overlayControlState{Paused: false, ResumedFromPhone: r},
				}), nil
			case phoneControlOpObserve:
				mu.Lock()
				doPause := pausedOnce
				pausedOnce = false
				mu.Unlock()
				return okCallResult(p, screenObserveResponse{
					SnapshotID:     "snap_pay",
					TopPackage:     "com.sankuai.meituan",
					Elements:       []screenElement{{Ref: "@e2", Role: "Button", Name: "立即支付 ¥50", Clickable: true}},
					SafetyPolicy:   safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true, AllowNormalActionsDirectly: true, RequirePhoneForBiometricOrCapt: true},
					OverlayControl: overlayControlState{Paused: doPause},
				}), nil
			case phoneControlOpAction:
				var req screenActionRequest
				_ = json.Unmarshal(payload.Args, &req)
				mu.Lock()
				observedActions = append(observedActions, req.Action)
				if req.Action == "launch_app" && strings.Contains(fmt.Sprint(req.Params["app"]), "://") {
					phoneSawBadURI = true
				}
				r := resumedPay
				mu.Unlock()
				if req.Action == "tap" && req.Params["ref"] == "@e2" && !r {
					return okCallResult(p, screenActionResponse{
						OK:         false,
						Gated:      true,
						WaitingFor: "payment_confirmation",
						Reason:     "检测到真实付款确认按钮，已拦截交由手机本人操作",
						App:        "com.sankuai.meituan",
					}), nil
				}
				return okCallResult(p, screenActionResponse{OK: true, Detail: "done " + req.Action, UIChanged: true}), nil
			default:
				return okCallResult(p, map[string]any{}), nil
			}
		}
		hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			mu.Lock()
			modelStep++
			s := modelStep
			mu.Unlock()
			var payload string
			switch s {
			case 1:
				// Model tries forbidden URI scheme -> hub brain must block BEFORE sending to phone!
				payload = `{"action":"launch_app","app":"meituan://checkout/1","narration":"尝试跳转"}`
			case 2:
				payload = `{"action":"tap","ref":"@e2","narration":"点击立即支付"}`
			default:
				payload = `{"action":"finish","answer":"用户已在手机确认付款","verified":true}`
			}
			return wire.ModelCompleteResult{Text: payload, JSON: json.RawMessage(payload), Model: "hub-m"}, nil
		}

		a := newApp()
		a.runner.overlayPollMs = 20 * time.Millisecond
		_, _ = a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": false}), hub)

		// Reject URI scheme directly at tool entry too
		if _, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"打开 taobao://shop/1"}`)); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("expected URI scheme rejection in personaphone_run_task, got %v", err)
		}

		startOut, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"在美团完成下单付款"}`))
		if err != nil {
			t.Fatal(err)
		}
		taskID := extractStartedTaskID(t, startOut)

		// Pause resumes automatically (session poll returns Paused=false) -> hits payment gate
		waitPay := waitUntilContains(t, a, taskID, "[waiting_on_phone]")
		if !strings.Contains(waitPay, "payment_confirmation") {
			t.Fatalf("expected payment_confirmation gate, got:\n%s", waitPay)
		}

		// Both personaphone_answer and personaphone_steer_task MUST be refused with 409 during waiting_on_phone
		if _, err := a.callWriteTool(context.Background(), "personaphone_answer", mustJSON(map[string]any{"task_id": taskID, "text": "确认支付"})); !errors.Is(err, errConflict) {
			t.Fatalf("expected 409 conflict on personaphone_answer during waiting_on_phone, got %v", err)
		}
		if _, err := a.callWriteTool(context.Background(), "personaphone_steer_task", mustJSON(map[string]any{"task_id": taskID, "text": "继续付"})); !errors.Is(err, errConflict) {
			t.Fatalf("expected 409 conflict on personaphone_steer_task during waiting_on_phone, got %v", err)
		}

		// User taps "交回控制" on phone overlay
		mu.Lock()
		resumedPay = true
		mu.Unlock()

		doneOut := waitUntilContains(t, a, taskID, "[done]")
		if !strings.Contains(doneOut, "用户已在手机确认付款") {
			t.Fatalf("unexpected completion output:\n%s", doneOut)
		}

		mu.Lock()
		if phoneSawBadURI {
			t.Fatalf("forbidden URI scheme launch_app should have been blocked before reaching phone!")
		}
		mu.Unlock()
	})

	t.Run("mid-call device_disconnected fast-fails and task remains inspectable/exportable", func(t *testing.T) {
		dev := sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
		hub := newFakeDeviceRelayHub(dev)
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			if payload.Op == phoneControlOpSession {
				return okCallResult(p, screenSessionResponse{}), nil
			}
			// Simulate phone WebSocket disconnecting mid-observe!
			hub.mu.Lock()
			hub.devices = nil
			hub.mu.Unlock()
			return wire.DeviceRelayCallResult{}, &ext.Error{
				Code:    relayErrorDeviceDisconnected,
				Message: "target device disconnected mid-call",
			}
		}

		a := newApp()
		_, _ = a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": false}), hub)

		start := time.Now()
		startOut, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"打开设置"}`))
		if err != nil {
			t.Fatal(err)
		}
		taskID := extractStartedTaskID(t, startOut)
		failOut := waitUntilContains(t, a, taskID, "[failed]")
		if time.Since(start) > 3*time.Second {
			t.Fatalf("disconnect should fast-fail, took %v", time.Since(start))
		}
		if !strings.Contains(failOut, "device_unavailable") || !strings.Contains(failOut, "断开 Hub 长连接") {
			t.Fatalf("expected device_unavailable disconnect reason, got:\n%s", failOut)
		}

		// Even with 0 online devices now, personaphone_task_status and personaphone_export_task still succeed!
		statusOut, err := a.callTool(context.Background(), "personaphone_task_status", mustJSON(map[string]any{"task_id": taskID}))
		if err != nil || !strings.Contains(statusOut, "[failed]") {
			t.Fatalf("expected task status after disconnect, got (%q, %v)", statusOut, err)
		}
		exportOut, err := a.callTool(context.Background(), "personaphone_export_task", mustJSON(map[string]any{"task_id": taskID}))
		if err != nil || !strings.Contains(exportOut, "device_unavailable") {
			t.Fatalf("expected task export after disconnect, got (%q, %v)", exportOut, err)
		}
	})

	t.Run("mid-call channel_unavailable (shell unregistered) fast-fails as control_disabled and invalidates cache", func(t *testing.T) {
		dev := sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
		hub := newFakeDeviceRelayHub(dev)
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			if payload.Op == phoneControlOpSession {
				return okCallResult(p, screenSessionResponse{}), nil
			}
			// Simulate user turning off Remote Screen Control -> Android emits device_relay_unregister -> Hub fails call with channel_unavailable
			hub.mu.Lock()
			hub.devices = nil
			hub.mu.Unlock()
			return wire.DeviceRelayCallResult{}, &ext.Error{
				Code:    relayErrorChannelUnavailable,
				Message: "relay channel unregistered on target device",
			}
		}

		a := newApp()
		_, _ = a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": false}), hub)

		startOut, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"打开设置"}`))
		if err != nil {
			t.Fatal(err)
		}
		taskID := extractStartedTaskID(t, startOut)
		failOut := waitUntilContains(t, a, taskID, "[failed]")
		if !strings.Contains(failOut, "device_unavailable") || !strings.Contains(failOut, "远程屏幕操控") {
			t.Fatalf("expected control_disabled failure message on channel_unavailable, got:\n%s", failOut)
		}
		// Cache must have been invalidated so subsequent discover sees empty device list immediately
		devs, err := a.discoverDevices(context.Background(), false)
		if err != nil || len(devs) != 0 {
			t.Fatalf("expected invalidated discovery cache with 0 devices, got (%d, %v)", len(devs), err)
		}
	})

	t.Run("remote personaphone_cancel_task propagates device.relay.cancel and session(cancelled)", func(t *testing.T) {
		dev := sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
		hub := newFakeDeviceRelayHub(dev)
		observeEntered := make(chan struct{})
		var cancelledSession atomic.Bool

		hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				var req screenSessionRequest
				_ = json.Unmarshal(payload.Args, &req)
				if req.Status == "cancelled" {
					cancelledSession.Store(true)
				}
				return okCallResult(p, screenSessionResponse{}), nil
			case phoneControlOpObserve:
				select {
				case <-observeEntered:
				default:
					close(observeEntered)
				}
				<-ctx.Done()
				return wire.DeviceRelayCallResult{}, ctx.Err()
			default:
				return okCallResult(p, map[string]any{}), nil
			}
		}

		a := newApp()
		_, _ = a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": false}), hub)

		startOut, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"慢慢打开应用"}`))
		if err != nil {
			t.Fatal(err)
		}
		taskID := extractStartedTaskID(t, startOut)

		select {
		case <-observeEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for observe to start")
		}

		cancelOut, err := a.callWriteTool(context.Background(), "personaphone_cancel_task", mustJSON(map[string]any{"task_id": taskID}))
		if err != nil || !strings.Contains(cancelOut, "accepted: true") {
			t.Fatalf("personaphone_cancel_task failed: %q err=%v", cancelOut, err)
		}
		statusOut, err := a.callTool(context.Background(), "personaphone_task_status", mustJSON(map[string]any{"task_id": taskID}))
		if err != nil || !strings.Contains(statusOut, "[cancelled]") {
			t.Fatalf("expected cancelled status, got %q err=%v", statusOut, err)
		}

		hub.mu.Lock()
		cancels := append([]wire.DeviceRelayCancelParams(nil), hub.cancels...)
		hub.mu.Unlock()
		if len(cancels) == 0 || cancels[0].Channel != phoneControlChannel {
			t.Fatalf("expected device.relay.cancel(channel=phone_control) to be sent for in-flight observe call, got %+v", cancels)
		}
		if !cancelledSession.Load() {
			t.Fatalf("expected session(status=cancelled) to be synced to phone overlay")
		}
	})

	t.Run("busy retry + ask_user + steer + actions.do idempotency", func(t *testing.T) {
		dev := sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
		hub := newFakeDeviceRelayHub(dev)
		var (
			mu        sync.Mutex
			busyCount int
			modelStep int
			sawAnswer bool
			sawSteer  bool
		)
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			if payload.Op == phoneControlOpObserve {
				mu.Lock()
				busyCount++
				c := busyCount
				mu.Unlock()
				if c == 1 {
					return wire.DeviceRelayCallResult{
						CallID: p.CallID, DeviceID: p.DeviceID, Channel: p.Channel, Ok: false,
						Error: &wire.DeviceRelayError{Code: relayErrorBusy, Message: "queue full"},
					}, nil
				}
				return okCallResult(p, screenObserveResponse{
					SnapshotID:   "snap_1",
					TopPackage:   "com.android.settings",
					SafetyPolicy: safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true, AllowNormalActionsDirectly: true, RequirePhoneForBiometricOrCapt: true},
				}), nil
			}
			return okCallResult(p, screenSessionResponse{}), nil
		}
		hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			lastUser := p.Messages[len(p.Messages)-1].Content
			mu.Lock()
			if strings.Contains(lastUser, "Wi-Fi") {
				sawAnswer = true
			}
			if strings.Contains(lastUser, "顺便看下") {
				sawSteer = true
			}
			modelStep++
			s := modelStep
			mu.Unlock()
			var payload string
			switch s {
			case 1:
				payload = `{"action":"ask_user","question":"查看 Wi-Fi 还是蓝牙？","options":["Wi-Fi","蓝牙"]}`
			case 2:
				payload = `{"action":"wait","ms":200,"narration":"稍等"}`
			default:
				payload = `{"action":"finish","answer":"Wi-Fi 已连接","verified":true}`
			}
			return wire.ModelCompleteResult{Text: payload, JSON: json.RawMessage(payload), Model: "hub-m"}, nil
		}

		a := newApp()
		a.runner.busyRetryBase = 10 * time.Millisecond
		_, _ = a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": true}), hub)

		// actions.describe shows device model & safety policy, zero URL
		desc, err := a.describeAction(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"检查网络设置"}`))
		if err != nil {
			t.Fatalf("describeAction failed: %v", err)
		}
		sum := desc["summary"].(string)
		if !strings.Contains(sum, "ExamplePhone Alpha") || !strings.Contains(sum, "OTP=ON, PayGate=ON") || strings.Contains(sum, "8766") {
			t.Fatalf("unexpected describe summary:\n%s", sum)
		}

		// actions.do idempotent receipt replay & mismatch rejection
		out1, err := a.doAction(context.Background(), "req-idem-1", "personaphone_run_task", json.RawMessage(`{"goal":"检查网络设置"}`))
		if err != nil {
			t.Fatalf("doAction failed: %v", err)
		}
		out2, err := a.doAction(context.Background(), "req-idem-1", "personaphone_run_task", json.RawMessage(`{"goal":"检查网络设置"}`))
		if err != nil || out1["text"] != out2["text"] {
			t.Fatalf("expected identical idempotent replay, got %+v vs %+v (err=%v)", out1, out2, err)
		}
		if _, err := a.doAction(context.Background(), "req-idem-1", "personaphone_run_task", json.RawMessage(`{"goal":"不同目标"}`)); err == nil {
			t.Fatalf("expected error on reused request_id with different params")
		}

		taskID := extractStartedTaskID(t, out1["text"].(string))
		waitUntilContains(t, a, taskID, "[waiting_for_answer]")

		if _, err := a.doAction(context.Background(), "req-ans-1", "personaphone_answer", mustJSON(map[string]any{"task_id": taskID, "text": "Wi-Fi"})); err != nil {
			t.Fatalf("personaphone_answer failed: %v", err)
		}
		waitUntilContains(t, a, taskID, "[done]")

		mu.Lock()
		if !sawAnswer || busyCount < 2 {
			t.Fatalf("expected sawAnswer=true and busy retry >=2, got sawAnswer=%t sawSteer=%t busyCount=%d", sawAnswer, sawSteer, busyCount)
		}
		mu.Unlock()
	})

	t.Run("steer joins running task + emergency stop + takeover + timeout", func(t *testing.T) {
		// 1. Steer joins running task (and URI scheme in steer is rejected)
		dev := sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
		hub := newFakeDeviceRelayHub(dev)
		step2Gate := make(chan struct{})
		step1Reached := make(chan struct{})
		var (
			mu       sync.Mutex
			mStep    int
			sawSteer bool
		)
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID:   "snap_st",
					TopPackage:   "com.android.settings",
					SafetyPolicy: safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true, AllowNormalActionsDirectly: true, RequirePhoneForBiometricOrCapt: true},
				}), nil
			case phoneControlOpAction:
				select {
				case <-step1Reached:
				default:
					close(step1Reached)
				}
				<-step2Gate
				return okCallResult(p, screenActionResponse{OK: true, Detail: "waited"}), nil
			default:
				return okCallResult(p, screenSessionResponse{}), nil
			}
		}
		hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			lastUser := p.Messages[len(p.Messages)-1].Content
			mu.Lock()
			if strings.Contains(lastUser, "顺便截断确认 IP") {
				sawSteer = true
			}
			mStep++
			s := mStep
			mu.Unlock()
			if s == 1 {
				payload := `{"action":"wait","ms":200,"narration":"等待中"}`
				return wire.ModelCompleteResult{Text: payload, JSON: json.RawMessage(payload), Model: "hub-m"}, nil
			}
			payload := `{"action":"finish","answer":"已执行追加指示","verified":true}`
			return wire.ModelCompleteResult{Text: payload, JSON: json.RawMessage(payload), Model: "hub-m"}, nil
		}

		a := newApp()
		a.runner.overlayPollMs = 20 * time.Millisecond
		_, _ = a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": false}), hub)

		startOut, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"查看网络"}`))
		if err != nil {
			t.Fatal(err)
		}
		taskID := extractStartedTaskID(t, startOut)
		<-step1Reached

		// Reject URI scheme in personaphone_steer_task
		if _, err := a.callWriteTool(context.Background(), "personaphone_steer_task", mustJSON(map[string]any{"task_id": taskID, "text": "打开 alipays://pay"})); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("expected URI scheme rejection in steer, got %v", err)
		}
		steerOut, err := a.callWriteTool(context.Background(), "personaphone_steer_task", mustJSON(map[string]any{"task_id": taskID, "text": "顺便截断确认 IP"}))
		if err != nil || !strings.Contains(steerOut, "accepted: true") {
			t.Fatalf("personaphone_steer_task failed: %q err=%v", steerOut, err)
		}
		close(step2Gate)

		doneOut := waitUntilContains(t, a, taskID, "[done]")
		if !strings.Contains(doneOut, ":joined") {
			t.Fatalf("expected joined steer in status:\n%s", doneOut)
		}
		mu.Lock()
		if !sawSteer {
			t.Fatalf("expected model to receive queued steer instruction")
		}
		mu.Unlock()

		// 2. Overlay manual takeover -> waiting_on_phone(manual_takeover) -> emergency stop -> cancelled
		hub2 := newFakeDeviceRelayHub(dev)
		var stopNow atomic.Bool
		hub2.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID:     "snap_tk",
					TopPackage:     "com.android.settings",
					OverlayControl: overlayControlState{TakeoverRequested: true},
					SafetyPolicy:   safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true, AllowNormalActionsDirectly: true, RequirePhoneForBiometricOrCapt: true},
				}), nil
			case phoneControlOpSession:
				return okCallResult(p, screenSessionResponse{
					OverlayControl: overlayControlState{StopRequested: stopNow.Load()},
				}), nil
			default:
				return okCallResult(p, map[string]any{}), nil
			}
		}
		a2 := newApp()
		a2.runner.overlayPollMs = 20 * time.Millisecond
		_, _ = a2.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": false}), hub2)
		st2, err := a2.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"演示人工接管与急停"}`))
		if err != nil {
			t.Fatal(err)
		}
		id2 := extractStartedTaskID(t, st2)
		tkOut := waitUntilContains(t, a2, id2, "[waiting_on_phone]")
		if !strings.Contains(tkOut, "manual_takeover") {
			t.Fatalf("expected manual_takeover, got:\n%s", tkOut)
		}
		stopNow.Store(true)
		cancelOut := waitUntilContains(t, a2, id2, "[cancelled]")
		if !strings.Contains(cancelOut, "急停") {
			t.Fatalf("expected overlay emergency stop cancel reason, got:\n%s", cancelOut)
		}

		// 3. Timeout error maps to failure_kind=timeout
		hub3 := newFakeDeviceRelayHub(dev)
		hub3.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			if payload.Op == phoneControlOpSession {
				return okCallResult(p, screenSessionResponse{}), nil
			}
			return wire.DeviceRelayCallResult{}, &ext.Error{Code: relayErrorTimeout, Message: "timed out waiting for target device"}
		}
		a3 := newApp()
		_, _ = a3.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": false}), hub3)
		st3, err := a3.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"测试超时"}`))
		if err != nil {
			t.Fatal(err)
		}
		id3 := extractStartedTaskID(t, st3)
		timeoutOut := waitUntilContains(t, a3, id3, "[failed]")
		if !strings.Contains(timeoutOut, "(timeout)") {
			t.Fatalf("expected timeout failure kind, got:\n%s", timeoutOut)
		}
	})
}

func TestSimplifiedNavPageUI(t *testing.T) {
	hub := newFakeDeviceRelayHub()
	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{
		"default_wait_seconds": 25,
		"require_confirmation": true,
	}), hub); err != nil {
		t.Fatal(err)
	}

	// 1. Empty state: zero 8766/URL/Token forms, passes wire.CheckView
	emptyView, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 6}})
	if err != nil {
		t.Fatalf("render empty failed: %v", err)
	}
	if err := wire.CheckView(emptyView); err != nil {
		t.Fatalf("empty view failed CheckView: %v", err)
	}
	emptyJSON, _ := json.Marshal(emptyView)
	if strings.Contains(string(emptyJSON), "add_device") || strings.Contains(string(emptyJSON), "field-token") || strings.Contains(string(emptyJSON), "field-url") {
		t.Fatalf("empty view must not contain legacy add_device/url/token fields:\n%s", string(emptyJSON))
	}

	// 2. Permission denied state passes wire.CheckView and guides device.relay:phone_control
	hub.mu.Lock()
	hub.devicesErr = &ext.Error{Code: relayErrorPermissionDenied, Message: "missing device.relay:phone_control"}
	hub.mu.Unlock()
	a.invalidateDeviceCache()
	permView, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 6}})
	if err != nil || wire.CheckView(permView) != nil {
		t.Fatalf("permission denied view failed: err=%v check=%v", err, wire.CheckView(permView))
	}
	permJSON, _ := json.Marshal(permView)
	if !strings.Contains(string(permJSON), "device.relay:phone_control") {
		t.Fatalf("permission denied view should reference device.relay:phone_control:\n%s", string(permJSON))
	}

	// 3. Multi-device overview passes wire.CheckView and renders shell/permissions/read-only safety gates
	hub.mu.Lock()
	hub.devicesErr = nil
	hub.devices = []wire.DeviceRelayDevice{
		sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true),
		sampleDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1", false, true),
	}
	hub.mu.Unlock()
	a.invalidateDeviceCache()

	overview, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 6}})
	if err != nil {
		t.Fatalf("render overview failed: %v", err)
	}
	if err := wire.CheckView(overview); err != nil {
		t.Fatalf("overview failed CheckView: %v", err)
	}
	ovJSON, _ := json.Marshal(overview)
	for _, want := range []string{"device-picker", "device-shell", "device-perms", "device-safety", "ext-confirm-policy", "btn-test", "btn-refresh", "设置 › 连接器 › 这台手机", "ID: dev_demo_1"} {
		if !strings.Contains(string(ovJSON), want) {
			t.Fatalf("overview missing %q:\n%s", want, string(ovJSON))
		}
	}
	for _, forbidden := range []string{"add_device", "device_edit", "save_add", "save_edit", "btn-delete", "field-token", "field-url"} {
		if strings.Contains(string(ovJSON), forbidden) {
			t.Fatalf("overview must not contain legacy %q:\n%s", forbidden, string(ovJSON))
		}
	}

	// 4. Test connection & set default actions work and return valid views
	testRes, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 6, Action: "test:dev_demo_1"}})
	if err != nil || testRes.View == nil || wire.CheckView(testRes.View) != nil || !strings.Contains(testRes.Toast, "连通正常") {
		t.Fatalf("test action failed: res=%+v err=%v", testRes, err)
	}
	defRes, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 6, Action: "set_default:dev_demo_2"}})
	if err != nil || defRes.View == nil || wire.CheckView(defRes.View) != nil || !strings.Contains(defRes.Toast, "ExamplePhone Beta") {
		t.Fatalf("set_default action failed: res=%+v err=%v", defRes, err)
	}

	// 5. Removed legacy UI actions & modes are strictly rejected
	for _, removedAction := range []string{"add_device", "save_add", "edit:dev_demo_1", "save_edit:dev_demo_1", "delete:dev_demo_1"} {
		if _, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 6, Action: removedAction}}); err == nil {
			t.Fatalf("expected removed legacy action %q to be rejected", removedAction)
		}
	}
}

func waitUntilContains(t *testing.T, a *app, taskID, want string) string {
	t.Helper()
	var out string
	var err error
	for range 25 {
		out, err = a.callTool(context.Background(), "personaphone_wait_task", mustJSON(map[string]any{"task_id": taskID, "timeout_s": 1}))
		if err != nil {
			t.Fatalf("personaphone_wait_task(%s) failed: %v", taskID, err)
		}
		if strings.Contains(out, want) {
			return out
		}
	}
	t.Fatalf("timed out waiting for %q on task %s; last output:\n%s", want, taskID, out)
	return ""
}

func extractStartedTaskID(t *testing.T, text string) string {
	t.Helper()
	const prefix = "Started Persona Phone task "
	idx := strings.Index(text, prefix)
	if idx < 0 {
		t.Fatalf("could not parse task_id from: %s", text)
	}
	rest := text[idx+len(prefix):]
	id, _, ok := strings.Cut(rest, " ")
	if !ok || id == "" {
		t.Fatalf("could not split task_id from: %s", text)
	}
	return id
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
