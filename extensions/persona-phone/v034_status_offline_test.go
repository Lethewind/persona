package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func assertValidConnectorStatus(t *testing.T, st map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal connector.status: %v", err)
	}
	if err := wire.ValidateJSON("ConnectorStatus", raw); err != nil {
		t.Fatalf("connector.status failed ConnectorStatus schema: %v\n%s", err, string(raw))
	}
	return string(raw)
}

// Scenario 1: 0 online devices (e.g. phone screen-off / switching network transiently offline).
// status() must stay ok with truthful offline text; doctor/list_devices/task history tools must work;
// write/state tools must safely refuse; console page must truthfully show offline card.
func TestV034Scenario1_ZeroOnlineDevicesOfflineDiagnosticsAndHistory(t *testing.T) {
	dev := sampleDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1", true, true)
	hub := newFakeDeviceRelayHub(dev)
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t_hist"}), nil
		case phoneControlOpObserve:
			return okCallResult(p, screenObserveResponse{SnapshotID: "snap_1", TopPackage: "com.test", Width: 1080, Height: 2340}), nil
		}
		return okCallResult(p, map[string]any{"ok": true}), nil
	}
	hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		return wire.ModelCompleteResult{
			Model: "gemini-2.5-flash",
			JSON:  json.RawMessage(`{"action":"finish","answer":"历史任务已完成","verified":true}`),
		}, nil
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{
		"default_wait_seconds": 25,
		"require_confirmation": false,
	}), hub); err != nil {
		t.Fatalf("init: %v", err)
	}

	// Complete one task while phone is online so we can verify history tools still work after disconnect.
	startText, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"检查天气"}`))
	if err != nil {
		t.Fatalf("seed run_task failed: %v", err)
	}
	taskID := extractStartedTaskID(t, startText)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cur, ok := a.snapshot().runner.get("dev_demo_2", taskID); ok && isTerminalStatus(cur.Status) {
			break
		}
		<-time.After(15 * time.Millisecond)
	}

	// Phone now goes offline (0 devices returned by device.relay.devices).
	hub.mu.Lock()
	hub.devices = nil
	hub.mu.Unlock()
	a.invalidateDeviceCache()

	st := a.status(context.Background())
	raw := assertValidConnectorStatus(t, st)
	if st["state"] != wire.ConnectorStateOk {
		t.Fatalf("0 online devices must keep connector state=ok, got %s", raw)
	}
	if strings.Contains(raw, "not_configured") {
		t.Fatalf("0 online devices status must never contain not_configured: %s", raw)
	}
	for _, want := range []string{"暂无在线手机", "暂离线", "设置 › 连接器 › 这台手机", "设置 › 扩展 › Persona 手机操控"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("0 online devices status missing %q:\n%s", want, raw)
		}
	}

	// Read-only diagnostics succeed with human-readable offline guidance.
	docOut, err := a.callTool(context.Background(), "personaphone_doctor", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("personaphone_doctor with 0 online devices must return readable diagnostics, got error: %v", err)
	}
	if strings.Contains(strings.ToLower(docOut), "not_configured") {
		t.Fatalf("personaphone_doctor must not mention not_configured:\n%s", docOut)
	}
	for _, want := range []string{"NO ONLINE PHONES", "Extension status: OK", "Online Android phones: 0", "设置 › 连接器 › 这台手机", "无障碍", "悬浮窗", "personaphone_list_tasks"} {
		if !strings.Contains(docOut, want) {
			t.Fatalf("personaphone_doctor offline output missing %q:\n%s", want, docOut)
		}
	}

	docSelOut, err := a.callTool(context.Background(), "personaphone_doctor", json.RawMessage(`{"device":"Beta"}`))
	if err != nil || !strings.Contains(docSelOut, "Requested device: Beta (not currently online)") {
		t.Fatalf("personaphone_doctor(device=Beta) unexpected: out=%q err=%v", docSelOut, err)
	}

	listOut, err := a.callTool(context.Background(), "personaphone_list_devices", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("personaphone_list_devices failed: %v", err)
	}
	if strings.Contains(strings.ToLower(listOut), "not_configured") {
		t.Fatalf("personaphone_list_devices must not mention not_configured:\n%s", listOut)
	}
	for _, want := range []string{"Online Persona Android phones: 0", "设置 › 连接器 › 这台手机", "personaphone_doctor", "personaphone_list_tasks"} {
		if !strings.Contains(listOut, want) {
			t.Fatalf("personaphone_list_devices offline output missing %q:\n%s", want, listOut)
		}
	}

	// History / task query tools continue working cleanly while phone is offline.
	tasksOut, err := a.callTool(context.Background(), "personaphone_list_tasks", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(tasksOut, taskID) {
		t.Fatalf("personaphone_list_tasks offline failed: out=%q err=%v", tasksOut, err)
	}
	statusOut, err := a.callTool(context.Background(), "personaphone_task_status", mustJSON(map[string]any{"task_id": taskID}))
	if err != nil || !strings.Contains(statusOut, "offline/disconnected") || !strings.Contains(statusOut, "历史任务已完成") {
		t.Fatalf("personaphone_task_status offline failed: out=%q err=%v", statusOut, err)
	}
	exportOut, err := a.callTool(context.Background(), "personaphone_export_task", mustJSON(map[string]any{"task_id": taskID}))
	if err != nil || !strings.Contains(exportOut, taskID) {
		t.Fatalf("personaphone_export_task offline failed: out=%q err=%v", exportOut, err)
	}

	// Live phone probe & write tools safely refuse with errNoDevices (never crash or emit not_configured).
	if _, err := a.callTool(context.Background(), "personaphone_device_state", json.RawMessage(`{}`)); !errors.Is(err, errNoDevices) || strings.Contains(strings.ToLower(err.Error()), "not_configured") {
		t.Fatalf("expected errNoDevices from personaphone_device_state, got: %v", err)
	}
	if _, err := a.callTool(context.Background(), "personaphone_screenshot", json.RawMessage(`{}`)); !errors.Is(err, errNoDevices) {
		t.Fatalf("expected errNoDevices from personaphone_screenshot, got: %v", err)
	}
	if _, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"打开微信"}`)); !errors.Is(err, errNoDevices) || strings.Contains(strings.ToLower(err.Error()), "not_configured") {
		t.Fatalf("expected errNoDevices from personaphone_run_task, got: %v", err)
	}

	// Console page truthfully displays offline empty card (passes wire.CheckView).
	for _, platform := range []string{"web", "android"} {
		view, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "zh-Hans",
			Platform:  platform,
			UIVersion: 6,
		}})
		if err != nil {
			t.Fatalf("render(%s) offline failed: %v", platform, err)
		}
		if err := wire.CheckView(view); err != nil {
			t.Fatalf("render(%s) offline failed CheckView: %v", platform, err)
		}
		vb, _ := json.Marshal(view)
		if !strings.Contains(string(vb), "phone-empty") || !strings.Contains(string(vb), "当前无在线安卓手机") || !strings.Contains(string(vb), "暂离线") {
			t.Fatalf("render(%s) offline page did not truthfully display offline state:\n%s", platform, string(vb))
		}
	}
}

// Scenario 2: Phone online, but remote screen control shell switch is OFF (enabledCount == 0).
func TestV034Scenario2_OnlineButControlDisabled(t *testing.T) {
	disabledMeta, _ := json.Marshal(map[string]any{
		"manufacturer":    "exampleoem",
		"model":           "EX-BETA1",
		"android_release": "17",
		"android_sdk":     37,
		"enabled":         false,
		"ready":           false,
		"permissions":     map[string]bool{"accessibility": true, "notification_listener": true, "overlay": true, "battery_optimization_ignored": true},
		"safety_policy":   map[string]bool{"allow_notification_otp_auto_login": true, "block_real_payment": true},
	})
	dev := wire.DeviceRelayDevice{
		DeviceID:        "dev_demo_2_off",
		Channel:         phoneControlChannel,
		Name:            "ExamplePhone Beta",
		Platform:        "android",
		Online:          true,
		Primary:         true,
		ProtocolVersion: 1,
		Meta:            disabledMeta,
	}
	hub := newFakeDeviceRelayHub(dev)
	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatalf("init: %v", err)
	}

	st := a.status(context.Background())
	raw := assertValidConnectorStatus(t, st)
	if st["state"] != wire.ConnectorStateOk {
		t.Fatalf("enabledCount==0 must keep connector state=ok, got %s", raw)
	}
	if strings.Contains(raw, "not_configured") {
		t.Fatalf("enabledCount==0 status must not contain not_configured: %s", raw)
	}
	for _, want := range []string{"远程操控开关未开启", "远程屏幕操控", "设置 › 连接器 › 这台手机"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("enabledCount==0 status missing %q:\n%s", want, raw)
		}
	}

	docOut, err := a.callTool(context.Background(), "personaphone_doctor", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("personaphone_doctor failed: %v", err)
	}
	for _, want := range []string{"CONTROL DISABLED ON PHONE", "Remote control shell enabled: false", "设置 › 连接器 › 这台手机", "远程屏幕操控"} {
		if !strings.Contains(docOut, want) {
			t.Fatalf("personaphone_doctor disabled output missing %q:\n%s", want, docOut)
		}
	}

	listOut, err := a.callTool(context.Background(), "personaphone_list_devices", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("personaphone_list_devices failed: %v", err)
	}
	for _, want := range []string{"shell_enabled: false", "status: control_disabled", "设置 › 连接器 › 这台手机"} {
		if !strings.Contains(listOut, want) {
			t.Fatalf("personaphone_list_devices disabled output missing %q:\n%s", want, listOut)
		}
	}

	// device_state and write tools safely refuse with errControlDisabled.
	if _, err := a.callTool(context.Background(), "personaphone_device_state", json.RawMessage(`{}`)); !errors.Is(err, errControlDisabled) {
		t.Fatalf("expected errControlDisabled from personaphone_device_state, got: %v", err)
	}
	if _, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"打开设置"}`)); !errors.Is(err, errControlDisabled) {
		t.Fatalf("expected errControlDisabled from personaphone_run_task, got: %v", err)
	}

	// Console page shows caution badge and explicit enable guidance.
	view, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", Platform: "android", UIVersion: 6}})
	if err != nil || wire.CheckView(view) != nil {
		t.Fatalf("render disabled device failed: err=%v check=%v", err, wire.CheckView(view))
	}
	vb, _ := json.Marshal(view)
	for _, want := range []string{"未开启", "conn-guidance", "远程屏幕操控", "设置 › 连接器 › 这台手机"} {
		if !strings.Contains(string(vb), want) {
			t.Fatalf("disabled device page missing %q:\n%s", want, string(vb))
		}
	}
}

// Scenario 3: Phone online & switch enabled, but permissions/accessibility/lock not ready (readyCount == 0).
func TestV034Scenario3_OnlineButNotReadyPermissionsLockAndTransientError(t *testing.T) {
	t.Run("missing_accessibility_and_overlay", func(t *testing.T) {
		meta, _ := json.Marshal(map[string]any{
			"manufacturer":    "google",
			"model":           "Pixel 9",
			"android_release": "16",
			"android_sdk":     36,
			"ready":           false,
			"permissions": map[string]bool{
				"accessibility":                false,
				"notification_listener":        false,
				"overlay":                      false,
				"battery_optimization_ignored": false,
			},
			"runtime": map[string]any{
				"interactive":      true,
				"helper_available": false,
				"user_unlocked":    true,
				"ready":            false,
			},
		})
		dev := wire.DeviceRelayDevice{
			DeviceID:        "dev_unready",
			Channel:         phoneControlChannel,
			Name:            "Pixel 9",
			Platform:        "android",
			Online:          true,
			Primary:         true,
			ProtocolVersion: 1,
			Meta:            meta,
		}
		hub := newFakeDeviceRelayHub(dev)
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			if payload.Op == phoneControlOpDeviceState {
				return okCallResult(p, deviceResponse{
					Status: "not_ready",
					Ready:  false,
					Device: &deviceState{Interactive: true, HelperAvailable: false, UserUnlocked: true, Ready: false},
					Permissions: &permissionStatus{
						Accessibility:              false,
						NotificationListener:       false,
						Overlay:                    false,
						BatteryOptimizationIgnored: false,
					},
				}), nil
			}
			return okCallResult(p, map[string]any{"ok": true}), nil
		}

		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
			t.Fatalf("init: %v", err)
		}

		st := a.status(context.Background())
		raw := assertValidConnectorStatus(t, st)
		if st["state"] != wire.ConnectorStateOk {
			t.Fatalf("readyCount==0 must keep connector state=ok, got %s", raw)
		}
		for _, want := range []string{"权限/无障碍未就绪", "无障碍未开启", "悬浮窗未授权", "personaphone_doctor"} {
			if !strings.Contains(raw, want) {
				t.Fatalf("readyCount==0 status missing %q:\n%s", want, raw)
			}
		}

		docOut, err := a.callTool(context.Background(), "personaphone_doctor", json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("personaphone_doctor failed: %v", err)
		}
		for _, want := range []string{"Persona Phone Doctor: NOT READY", "Missing / pending items:", "无障碍服务未开启", "悬浮窗权限未授予", "通知使用权未授予"} {
			if !strings.Contains(docOut, want) {
				t.Fatalf("personaphone_doctor not-ready output missing %q:\n%s", want, docOut)
			}
		}

		listOut, err := a.callTool(context.Background(), "personaphone_list_devices", json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("personaphone_list_devices failed: %v", err)
		}
		for _, want := range []string{"status: accessibility_disabled", "Missing / pending:", "无障碍服务未开启", "悬浮窗权限未授予"} {
			if !strings.Contains(listOut, want) {
				t.Fatalf("personaphone_list_devices not-ready output missing %q:\n%s", want, listOut)
			}
		}

		if _, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"打开设置"}`)); !errors.Is(err, errAccessibilityOffline) {
			t.Fatalf("expected errAccessibilityOffline from personaphone_run_task, got: %v", err)
		}

		view, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", Platform: "web", UIVersion: 6}})
		if err != nil || wire.CheckView(view) != nil {
			t.Fatalf("render not-ready device failed: err=%v check=%v", err, wire.CheckView(view))
		}
		vb, _ := json.Marshal(view)
		for _, want := range []string{"无障碍未开启", "conn-guidance", "悬浮窗权限未授予"} {
			if !strings.Contains(string(vb), want) {
				t.Fatalf("not-ready device page missing %q:\n%s", want, string(vb))
			}
		}
	})

	t.Run("locked_phone_not_ready", func(t *testing.T) {
		meta, _ := json.Marshal(map[string]any{
			"model":       "EX-BETA1",
			"ready":       false,
			"permissions": map[string]bool{"accessibility": true, "notification_listener": true, "overlay": true, "battery_optimization_ignored": true},
			"runtime":     map[string]any{"interactive": false, "device_locked": true, "keyguard_showing": true, "helper_available": true, "ready": false},
		})
		dev := wire.DeviceRelayDevice{
			DeviceID: "dev_locked", Channel: phoneControlChannel, Name: "ExamplePhone Beta",
			Platform: "android", Online: true, Primary: true, ProtocolVersion: 1, Meta: meta,
		}
		hub := newFakeDeviceRelayHub(dev)
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, _ phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			return okCallResult(p, deviceResponse{
				Status:      "locked",
				Ready:       false,
				Device:      &deviceState{Interactive: false, DeviceLocked: true, KeyguardShowing: true, HelperAvailable: true, Ready: false},
				Permissions: &permissionStatus{Accessibility: true, NotificationListener: true, Overlay: true, BatteryOptimizationIgnored: true},
			}), nil
		}
		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), nil), hub); err != nil {
			t.Fatal(err)
		}
		st := a.status(context.Background())
		raw := assertValidConnectorStatus(t, st)
		if st["state"] != wire.ConnectorStateOk || !strings.Contains(raw, "手机已锁屏/未就绪") {
			t.Fatalf("locked phone status unexpected: %s", raw)
		}
		docOut, err := a.callTool(context.Background(), "personaphone_doctor", json.RawMessage(`{}`))
		if err != nil || !strings.Contains(docOut, "NOT READY") || !strings.Contains(docOut, "手机屏幕已锁定") {
			t.Fatalf("locked phone doctor unexpected: out=%q err=%v", docOut, err)
		}
		view, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", Platform: "web", UIVersion: 6}})
		if err != nil || wire.CheckView(view) != nil {
			t.Fatalf("locked phone render failed: err=%v check=%v", err, wire.CheckView(view))
		}
		vb, _ := json.Marshal(view)
		if !strings.Contains(string(vb), "锁屏 / 息屏") || !strings.Contains(string(vb), "conn-guidance") {
			t.Fatalf("locked phone page missing lock status/guidance:\n%s", string(vb))
		}
	})

	t.Run("transient_probe_error_does_not_lock_out_doctor", func(t *testing.T) {
		dev := sampleDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1", true, true)
		hub := newFakeDeviceRelayHub(dev)
		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), nil), hub); err != nil {
			t.Fatal(err)
		}
		a.recordDevice("dev_demo_2", errDeviceDisconnected)
		st := a.status(context.Background())
		raw := assertValidConnectorStatus(t, st)
		if st["state"] != wire.ConnectorStateOk || !strings.Contains(raw, "最近探测异常") {
			t.Fatalf("transient probe error should keep state=ok with warning instead of locking out tools, got: %s", raw)
		}
	})

	t.Run("offline_entries_in_relay_list", func(t *testing.T) {
		dev := sampleDevice("dev_off", "ExamplePhone Beta", "EX-BETA1", true, true)
		dev.Online = false
		hub := newFakeDeviceRelayHub(dev)
		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), nil), hub); err != nil {
			t.Fatal(err)
		}
		st := a.status(context.Background())
		raw := assertValidConnectorStatus(t, st)
		if st["state"] != wire.ConnectorStateOk || !strings.Contains(raw, "暂离线（0/1 在线）") {
			t.Fatalf("offline relay device status unexpected: %s", raw)
		}
		docOut, err := a.callTool(context.Background(), "personaphone_doctor", json.RawMessage(`{}`))
		if err != nil || !strings.Contains(docOut, "Persona Phone Doctor: OFFLINE") {
			t.Fatalf("offline relay device doctor unexpected: out=%q err=%v", docOut, err)
		}
		view, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", Platform: "web", UIVersion: 6}})
		if err != nil || wire.CheckView(view) != nil {
			t.Fatalf("offline relay device page failed: err=%v check=%v", err, wire.CheckView(view))
		}
		vb, _ := json.Marshal(view)
		if !strings.Contains(string(vb), "离线") || !strings.Contains(string(vb), "conn-guidance") {
			t.Fatalf("offline relay device page missing offline guidance:\n%s", string(vb))
		}
	})
}

// Scenario 4: Missing Hub permission (errPermissionDenied / no_permission) and genuine extension/Hub failure.
// Must strictly preserve non-ok blocking states without relaxing security boundaries.
func TestV034Scenario4_MissingHubPermissionAndExtensionFailure(t *testing.T) {
	t.Run("discover_permission_denied", func(t *testing.T) {
		hub := newFakeDeviceRelayHub()
		hub.devicesErr = &ext.Error{Code: relayErrorPermissionDenied, Message: "scope device.relay:phone_control not granted"}
		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), nil), hub); err != nil {
			t.Fatal(err)
		}

		st := a.status(context.Background())
		raw := assertValidConnectorStatus(t, st)
		if st["state"] != wire.ConnectorStateNoPermission {
			t.Fatalf("permission denied must strictly return no_permission, got: %s", raw)
		}
		if !strings.Contains(raw, "device.relay:phone_control") || !strings.Contains(raw, "missing_scopes") {
			t.Fatalf("no_permission status missing scope details:\n%s", raw)
		}

		for _, toolName := range []string{"personaphone_doctor", "personaphone_list_devices"} {
			_, err := a.connector(context.Background(), "tools.call", mustJSON(map[string]any{
				"contribution": connectorID,
				"name":         toolName,
				"args":         map[string]any{},
			}))
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != relayErrorPermissionDenied {
				t.Fatalf("%s expected ext.Error(permission_denied), got: %v", toolName, err)
			}
		}

		view, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", Platform: "web", UIVersion: 6}})
		if err != nil || wire.CheckView(view) != nil {
			t.Fatalf("no_permission render failed: err=%v check=%v", err, wire.CheckView(view))
		}
		vb, _ := json.Marshal(view)
		if !strings.Contains(string(vb), "phone-no-perm") || !strings.Contains(string(vb), "device.relay:phone_control") {
			t.Fatalf("no_permission page missing permission card:\n%s", string(vb))
		}
	})

	t.Run("recorded_permission_denied_blocks_status", func(t *testing.T) {
		dev := sampleDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1", true, true)
		hub := newFakeDeviceRelayHub(dev)
		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), nil), hub); err != nil {
			t.Fatal(err)
		}
		a.recordDevice("dev_demo_2", errPermissionDenied)
		st := a.status(context.Background())
		raw := assertValidConnectorStatus(t, st)
		if st["state"] != wire.ConnectorStateNoPermission {
			t.Fatalf("recorded permission denied must strictly return no_permission, got: %s", raw)
		}
	})

	t.Run("extension_uninitialized_or_hub_rpc_error_returns_error", func(t *testing.T) {
		uninit := newApp()
		stUninit := uninit.status(context.Background())
		rawUninit := assertValidConnectorStatus(t, stUninit)
		if stUninit["state"] != wire.ConnectorStateError {
			t.Fatalf("uninitialized extension must return error state, got: %s", rawUninit)
		}

		hub := newFakeDeviceRelayHub()
		hub.devicesErr = errors.New("hub rpc closed")
		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), nil), hub); err != nil {
			t.Fatal(err)
		}
		stErr := a.status(context.Background())
		rawErr := assertValidConnectorStatus(t, stErr)
		if stErr["state"] != wire.ConnectorStateError {
			t.Fatalf("hub RPC error must return error state, got: %s", rawErr)
		}
	})
}
