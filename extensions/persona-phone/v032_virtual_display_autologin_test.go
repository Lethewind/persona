package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestAutoLoginPromptAvoidsPrematureHandToUserOnPasswordScreen(t *testing.T) {
	pEnabled := buildHubSystemPrompt(safetyPolicy{
		AllowNotificationOtpAutoLogin:  true,
		BlockRealPayment:               true,
		AllowNormalActionsDirectly:     true,
		RequirePhoneForBiometricOrCapt: true,
	})
	for _, want := range []string{
		"DO NOT immediately call hand_to_user",
		"短信验证码登录",
		"获取验证码",
		"fill_verification_code",
		"prefer_virtual_display defaults to true",
	} {
		if !strings.Contains(pEnabled, want) {
			t.Fatalf("enabled auto-login system prompt missing %q:\n%s", want, pEnabled)
		}
	}

	pDisabled := buildHubSystemPrompt(safetyPolicy{AllowNotificationOtpAutoLogin: false})
	if !strings.Contains(pDisabled, "Notification/SMS OTP auto-login is DISABLED") {
		t.Fatalf("disabled auto-login system prompt unexpected:\n%s", pDisabled)
	}

	obsPrompt := buildHubObservationPrompt("登录 ExampleCarrier 查询余额", 2, 25, "Opened login screen", screenObserveResponse{
		DisplayID:        7,
		Width:            1080,
		Height:           2340,
		TopPackage:       "com.example.carrier",
		HasPasswordField: true,
		SafetyPolicy: safetyPolicy{
			AllowNotificationOtpAutoLogin: true,
			BlockRealPayment:              true,
		},
	})
	if !strings.Contains(obsPrompt, "Do NOT stop with hand_to_user yet") {
		t.Fatalf("observation prompt should guide planner to try SMS/OTP login on password screen:\n%s", obsPrompt)
	}
}

func TestLaunchAppDefaultsPreferVirtualDisplayTrueAndSurfacesVirtualDisplayDiagnostics(t *testing.T) {
	var capturedLaunch screenActionRequest
	var modelCalls atomic.Int32

	hub := newFakeDeviceRelayHub(wire.DeviceRelayDevice{
		DeviceID: "dev_demo_2",
		Channel:  phoneControlChannel,
		Name:     "Beta",
		Online:   true,
		Primary:  true,
		Meta: wire.DeviceRelayMeta(`{
			"manufacturer":"exampleoem",
			"model":"Example X1",
			"android_release":"16",
			"android_sdk":36,
			"ready":true,
			"capabilities":["device_state","observe","action","session","otp_consume","fill_verification_code","virtual_display_shell"],
			"permissions":{"accessibility":true,"notification_listener":true,"overlay":true,"battery_optimization_ignored":true},
			"safety_policy":{"allow_notification_otp_auto_login":true,"block_real_payment":true,"allow_normal_actions_directly":true,"require_phone_for_biometric_or_captcha":true},
			"runtime":{"interactive":true,"helper_available":true,"user_unlocked":true,"ready":true,"virtual_display_active":false,"virtual_display_backend":"wireless_adb","virtual_display_ready":true,"wireless_adb_paired":true,"shizuku_ready":false}
		}`),
	})
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpDeviceState:
			return okCallResult(p, deviceResponse{
				Status: "ok",
				Ready:  true,
				Device: &deviceState{
					Interactive:           true,
					HelperAvailable:       true,
					UserUnlocked:          true,
					Ready:                 true,
					VirtualDisplayActive:  true,
					VirtualDisplayBackend: "wireless_adb",
					VirtualDisplayReady:   true,
					WirelessAdbPaired:     true,
					ShizukuReady:          false,
				},
				Permissions:  &permissionStatus{Accessibility: true, NotificationListener: true, Overlay: true},
				SafetyPolicy: &safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true},
			}), nil
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			return okCallResult(p, screenObserveResponse{
				SnapshotID:          "snap_1",
				DisplayID:           9,
				UsingVirtualDisplay: true,
				TopPackage:          "com.android.launcher",
				SafetyPolicy:        safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true},
			}), nil
		case phoneControlOpAction:
			var req screenActionRequest
			_ = json.Unmarshal(payload.Args, &req)
			if req.Action == "launch_app" {
				capturedLaunch = req
			}
			return okCallResult(p, screenActionResponse{OK: true, Detail: "launched on virtual display"}), nil
		default:
			return okCallResult(p, map[string]any{}), nil
		}
	}
	hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		if modelCalls.Add(1) == 1 {
			return wire.ModelCompleteResult{
				Model: "test-model",
				JSON:  json.RawMessage(`{"action":"launch_app","app":"ExampleCarrier","narration":"在后台虚拟屏打开 ExampleCarrier"}`),
			}, nil
		}
		return wire.ModelCompleteResult{
			Model: "test-model",
			JSON:  json.RawMessage(`{"action":"finish","answer":"完成","verified":true}`),
		}, nil
	}

	a := newApp()
	a.runner.overlayPollMs = 5 * time.Millisecond
	initObj := testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false})
	if _, err := a.initWithHub(context.Background(), initObj, hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}

	// 1. Check doctor and list_devices surface virtual display backend & pairing fields
	listOut, err := a.callTool(context.Background(), "personaphone_list_devices", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("list_devices: %v", err)
	}
	if !strings.Contains(listOut, "backend=wireless_adb") || !strings.Contains(listOut, "wireless_adb_paired=true") {
		t.Fatalf("list_devices missing virtual display fields:\n%s", listOut)
	}

	docOut, err := a.callTool(context.Background(), "personaphone_doctor", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if !strings.Contains(docOut, "Virtual Display: ready=true | active=true | backend=wireless_adb | wireless_adb_paired=true | shizuku_ready=false") {
		t.Fatalf("doctor missing virtual display diagnostics:\n%s", docOut)
	}

	// 2. Check page overview renders virtual display row
	view, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", Platform: "android"}})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	foundVD := false
	for _, sec := range view.Sections {
		for _, item := range sec.Items {
			if item.Key == "device-virtual-display" && item.Badge != nil && strings.Contains(item.Badge.Text, "无线调试") {
				foundVD = true
			}
		}
	}
	if !foundVD {
		t.Fatalf("overview view missing device-virtual-display row with wireless_adb badge")
	}

	// 3. Run task and verify launch_app automatically sets prefer_virtual_display=true
	dev, err := a.resolveControllableDevice(context.Background(), "")
	if err != nil {
		t.Fatalf("resolveControllableDevice: %v", err)
	}
	st := a.snapshot()
	task, err := st.runner.start(dev, st.hub, st.bridge, "打开 ExampleCarrier", "", "", a.recordDevice)
	if err != nil {
		t.Fatalf("runner.start: %v", err)
	}
	doneTask, _, err := st.runner.wait(context.Background(), dev.id, task.TaskID, 5)
	if err != nil {
		t.Fatalf("runner.wait: %v", err)
	}
	for i := 0; i < 5 && !isTerminalStatus(doneTask.Status); i++ {
		doneTask, _, _ = st.runner.wait(context.Background(), dev.id, task.TaskID, 5)
	}
	if doneTask.Status != "done" {
		t.Fatalf("expected task done, got %s (%s)", doneTask.Status, doneTask.Reason)
	}
	if capturedLaunch.Action != "launch_app" {
		t.Fatalf("expected launch_app action, got %+v", capturedLaunch)
	}
	if pv, ok := capturedLaunch.Params["prefer_virtual_display"].(bool); !ok || !pv {
		t.Fatalf("expected launch_app params.prefer_virtual_display=true, got %#v", capturedLaunch.Params)
	}
}
