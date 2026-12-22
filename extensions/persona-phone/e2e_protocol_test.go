package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type rpcFrame struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Event  string          `json:"event,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *ext.Error      `json:"error,omitempty"`
}

// TestStdioPluginProtocolFakeHubE2E exercises the real ext.Serve JSON-Lines transport and
// real (*ext.Hub).DeviceRelayDevices / DeviceRelayCall / DeviceRelayCancel / ModelComplete
// methods end-to-end over io.Pipe against a schema-validating fake Hub RPC peer.
func TestStdioPluginProtocolFakeHubE2E(t *testing.T) {
	hubToExtR, hubToExtW := io.Pipe()
	extToHubR, extToHubW := io.Pipe()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	a := newApp()
	a.runner.overlayPollMs = 20 * time.Millisecond

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- ext.Serve(ctx, hubToExtR, extToHubW, program(a))
	}()

	var (
		wmu           sync.Mutex
		stateMu       sync.Mutex
		pending       = map[string]chan rpcFrame{}
		pmu           sync.Mutex
		nextID        = 0
		methodsSeen   []string
		modelStep     int
		resumedPay    bool
		validatedOps  = map[string]int{}
		cancelsSeen   []wire.DeviceRelayCancelParams
		blockOnCancel bool
		observeReady  = make(chan struct{})
		observeClosed bool
	)

	writeFrame := func(f rpcFrame) error {
		b, err := json.Marshal(f)
		if err != nil {
			return err
		}
		b = append(b, '\n')
		wmu.Lock()
		defer wmu.Unlock()
		_, err = hubToExtW.Write(b)
		return err
	}

	callExt := func(method string, params any) (json.RawMessage, *ext.Error) {
		pmu.Lock()
		nextID++
		id := fmt.Sprintf("h%d", nextID)
		ch := make(chan rpcFrame, 1)
		pending[id] = ch
		pmu.Unlock()

		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatalf("marshal params for %s: %v", method, err)
		}
		if err := writeFrame(rpcFrame{ID: id, Method: method, Params: raw}); err != nil {
			t.Fatalf("writeFrame %s: %v", method, err)
		}
		select {
		case resp := <-ch:
			return resp.Result, resp.Error
		case <-ctx.Done():
			t.Fatalf("timed out waiting for extension response to %s", method)
			return nil, nil
		}
	}

	cancelCh := make(chan string, 4)

	// Fake Hub reader loop answering extension -> hub RPC calls (device.relay.* & model.complete)
	go func() {
		sc := bufio.NewScanner(extToHubR)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var f rpcFrame
			if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
				continue
			}
			if f.ID != "" && f.Method == "" {
				pmu.Lock()
				ch := pending[f.ID]
				delete(pending, f.ID)
				pmu.Unlock()
				if ch != nil {
					ch <- f
				}
				continue
			}
			if f.Method == "" {
				continue
			}

			// Handle extension -> hub call asynchronously so bidirectional calls never deadlock
			go func(req rpcFrame) {
				stateMu.Lock()
				methodsSeen = append(methodsSeen, req.Method)
				stateMu.Unlock()

				if err := wire.ValidateParams(req.Method, req.Params); err != nil {
					t.Errorf("hub->schema ValidateParams(%s) failed: %v (raw=%s)", req.Method, err, string(req.Params))
				}

				var (
					resObj any
					rpcErr *ext.Error
				)
				switch req.Method {
				case methodDeviceRelayDevices:
					var dp wire.DeviceRelayDevicesParams
					_ = json.Unmarshal(req.Params, &dp)
					if dp.Channel != phoneControlChannel {
						rpcErr = &ext.Error{Code: relayErrorPermissionDenied, Message: "unexpected channel " + dp.Channel}
						break
					}
					resObj = wire.DeviceRelayDevicesResult{
						Devices: []wire.DeviceRelayDevice{
							sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true),
							sampleDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1", false, true),
						},
					}
				case methodDeviceRelayCall:
					var cp wire.DeviceRelayCallParams
					_ = json.Unmarshal(req.Params, &cp)
					if cp.Channel != phoneControlChannel {
						rpcErr = &ext.Error{Code: relayErrorPermissionDenied, Message: "unexpected channel " + cp.Channel}
						break
					}
					payload, perr := decodeRelayPayload(json.RawMessage(cp.Payload))
					if perr != nil {
						resObj = wire.DeviceRelayCallResult{
							CallID: cp.CallID, DeviceID: cp.DeviceID, Channel: cp.Channel, Ok: false,
							Error: &wire.DeviceRelayError{Code: relayErrorInvalidParams, Message: perr.Error()},
						}
						break
					}
					stateMu.Lock()
					validatedOps[payload.Op]++
					r := resumedPay
					block := blockOnCancel
					stateMu.Unlock()
					switch payload.Op {
					case phoneControlOpDeviceState:
						resObj = okCallResult(cp, deviceResponse{
							Status: "ready", Ready: true, Message: "Ready",
							Device:       &deviceState{Interactive: true, HelperAvailable: true, UserUnlocked: true, Ready: true, ResidentConnection: true},
							Permissions:  &permissionStatus{Accessibility: true, NotificationListener: true, Overlay: true, BatteryOptimizationIgnored: true},
							SafetyPolicy: &safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true, AllowNormalActionsDirectly: true, RequirePhoneForBiometricOrCapt: true},
						})
					case phoneControlOpSession:
						resObj = okCallResult(cp, screenSessionResponse{
							TaskID:         "e2e",
							OverlayControl: overlayControlState{ResumedFromPhone: r},
						})
					case phoneControlOpObserve:
						if block {
							stateMu.Lock()
							if !observeClosed {
								observeClosed = true
								close(observeReady)
							}
							stateMu.Unlock()
							select {
							case <-cancelCh:
								rpcErr = &ext.Error{Code: relayErrorCancelled, Message: "device relay call cancelled"}
							case <-ctx.Done():
								rpcErr = &ext.Error{Code: relayErrorCancelled, Message: "context done"}
							}
							break
						}
						resObj = okCallResult(cp, screenObserveResponse{
							SnapshotID: "snap_e2e_1",
							TopPackage: "com.sankuai.meituan",
							Elements: []screenElement{
								{Ref: "@e1", Role: "EditText", Name: "验证码", Editable: true},
								{Ref: "@e2", Role: "Button", Name: "立即支付 ¥38", Clickable: true},
							},
							SafetyPolicy: safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true, AllowNormalActionsDirectly: true, RequirePhoneForBiometricOrCapt: true},
							OtpAllowed:   true,
							OtpMeta:      &screenOtpMeta{Available: true, OtpID: "notif:e2e1", Sender: "美团", RedactedPreview: "验证码 [otp-redacted]"},
						})
					case phoneControlOpAction:
						var actReq screenActionRequest
						_ = json.Unmarshal(payload.Args, &actReq)
						if actReq.Action == "tap" && actReq.Params["ref"] == "@e2" && !r {
							resObj = okCallResult(cp, screenActionResponse{
								OK:         false,
								Gated:      true,
								WaitingFor: "payment_confirmation",
								Reason:     "触发真实付款门禁",
								App:        "com.sankuai.meituan",
							})
						} else {
							resObj = okCallResult(cp, screenActionResponse{
								OK:        true,
								Detail:    "executed " + actReq.Action,
								UIChanged: true,
							})
						}
					default:
						resObj = okCallResult(cp, map[string]any{})
					}
				case methodDeviceRelayCancel:
					var xp wire.DeviceRelayCancelParams
					_ = json.Unmarshal(req.Params, &xp)
					if xp.Channel != phoneControlChannel {
						rpcErr = &ext.Error{Code: relayErrorPermissionDenied, Message: "unexpected channel " + xp.Channel}
						break
					}
					stateMu.Lock()
					cancelsSeen = append(cancelsSeen, xp)
					stateMu.Unlock()
					select {
					case cancelCh <- string(xp.CallID):
					default:
					}
					resObj = wire.DeviceRelayCancelResult{Cancelled: true}
				case "model.complete":
					stateMu.Lock()
					modelStep++
					s := modelStep
					stateMu.Unlock()
					var payload string
					switch s {
					case 1:
						payload = `{"action":"fill_verification_code","ref":"@e1","otp_id":"notif:e2e1","narration":"原子填入验证码"}`
					case 2:
						payload = `{"action":"tap","ref":"@e2","narration":"点击立即支付"}`
					default:
						payload = `{"action":"finish","answer":"通过加密长连接完成验证码登录与手机端付款确认","verified":true}`
					}
					resObj = wire.ModelCompleteResult{
						Text:       payload,
						JSON:       json.RawMessage(payload),
						Model:      "fake-hub-e2e",
						StopReason: "end_turn",
						Usage:      wire.ModelUsage{InputTokens: 100, OutputTokens: 30, Requests: 1},
					}
				default:
					rpcErr = &ext.Error{Code: wire.ErrorCodeUnknownMethod, Message: "unknown method " + req.Method}
				}

				if rpcErr != nil {
					_ = writeFrame(rpcFrame{ID: req.ID, Error: rpcErr})
					return
				}
				resRaw, _ := json.Marshal(resObj)
				if err := wire.ValidateResult(req.Method, resRaw); err != nil {
					t.Errorf("hub->schema ValidateResult(%s) failed: %v", req.Method, err)
				}
				_ = writeFrame(rpcFrame{ID: req.ID, Result: resRaw})
			}(f)
		}
	}()

	// 1. Initialize over stdio JSON-Lines
	initRes, initErr := callExt(wire.MethodInitialize, map[string]any{
		"protocol": 1,
		"config":   map[string]any{"default_wait_seconds": 10, "require_confirmation": true},
		"extension": map[string]any{
			"id":       "persona-phone",
			"version":  "0.4.13",
			"data_dir": t.TempDir(),
		},
	})
	if initErr != nil || !strings.Contains(string(initRes), `"version":"0.4.13"`) {
		t.Fatalf("initialize failed: res=%s err=%v", string(initRes), initErr)
	}

	// 2. connector.status -> ok with auto-discovered devices
	stRes, stErr := callExt("connector.status", map[string]any{"contribution": connectorID})
	if stErr != nil || !strings.Contains(string(stRes), `"state":"ok"`) {
		t.Fatalf("connector.status failed: res=%s err=%v", string(stRes), stErr)
	}

	// 3. Verify all 11 MCP tools are exposed across tools.list (7 read) + actions.list (4 write)
	readRes, _ := callExt("connector.tools.list", map[string]any{"contribution": connectorID})
	actRes, _ := callExt("connector.actions.list", map[string]any{"contribution": connectorID})
	combinedTools := string(readRes) + string(actRes)
	for _, toolName := range []string{
		"personaphone_list_devices", "personaphone_doctor", "personaphone_device_state",
		"personaphone_run_task", "personaphone_wait_task", "personaphone_task_status",
		"personaphone_answer", "personaphone_steer_task", "personaphone_cancel_task",
		"personaphone_list_tasks", "personaphone_export_task",
	} {
		if !strings.Contains(combinedTools, `"`+toolName+`"`) {
			t.Fatalf("missing MCP tool %s in tools/actions list", toolName)
		}
	}

	// 4. personaphone_doctor over real stdio RPC
	docRaw, docErr := callExt("connector.tools.call", map[string]any{
		"contribution": connectorID,
		"name":         "personaphone_doctor",
		"args":         map[string]any{},
	})
	if docErr != nil || !strings.Contains(string(docRaw), "2/2 phones reachable") || !strings.Contains(string(docRaw), "device.relay:phone_control") {
		t.Fatalf("personaphone_doctor failed: res=%s err=%v", string(docRaw), docErr)
	}

	// 5. Start task via connector.actions.do -> fills OTP atomically -> hits payment gate -> phone resumes -> done!
	doRaw, doErr := callExt("connector.actions.do", map[string]any{
		"contribution": connectorID,
		"request_id":   "e2e-req-1",
		"name":         "personaphone_run_task",
		"args":         map[string]any{"goal": "自动验证码登录并在美团确认付款", "device": "Beta"},
	})
	if doErr != nil {
		t.Fatalf("actions.do personaphone_run_task failed: %v", doErr)
	}
	var textResp struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(doRaw, &textResp)
	taskID := extractStartedTaskID(t, textResp.Text)

	// Wait for payment gate
	var waitText string
	for range 20 {
		wRaw, wErr := callExt("connector.tools.call", map[string]any{
			"contribution": connectorID,
			"name":         "personaphone_wait_task",
			"args":         map[string]any{"task_id": taskID, "device": "Beta", "timeout_s": 1},
		})
		if wErr != nil {
			t.Fatalf("personaphone_wait_task failed: %v", wErr)
		}
		_ = json.Unmarshal(wRaw, &textResp)
		waitText = textResp.Text
		if strings.Contains(waitText, "[waiting_on_phone]") {
			break
		}
	}
	if !strings.Contains(waitText, "payment_confirmation") {
		t.Fatalf("expected payment_confirmation gate over stdio E2E, got:\n%s", waitText)
	}

	// Resume from phone overlay
	stateMu.Lock()
	resumedPay = true
	stateMu.Unlock()

	for range 20 {
		wRaw, wErr := callExt("connector.tools.call", map[string]any{
			"contribution": connectorID,
			"name":         "personaphone_wait_task",
			"args":         map[string]any{"task_id": taskID, "device": "Beta", "timeout_s": 1},
		})
		if wErr != nil {
			t.Fatalf("personaphone_wait_task after resume failed: %v", wErr)
		}
		_ = json.Unmarshal(wRaw, &textResp)
		waitText = textResp.Text
		if strings.Contains(waitText, "[done]") {
			break
		}
	}
	if !strings.Contains(waitText, "[done]") {
		t.Fatalf("expected [done] after phone resume, got:\n%s", waitText)
	}

	// 6. Export task and render UI over real stdio RPC
	expRaw, expErr := callExt("connector.tools.call", map[string]any{
		"contribution": connectorID,
		"name":         "personaphone_export_task",
		"args":         map[string]any{"task_id": taskID, "device": "Beta"},
	})
	if expErr != nil || !strings.Contains(string(expRaw), "Includes screenshots: false") {
		t.Fatalf("personaphone_export_task failed: res=%s err=%v", string(expRaw), expErr)
	}

	uiRaw, uiErr := callExt("ui.render", map[string]any{
		"contribution":     pageUI,
		"placement":        "extension_page",
		"platform":         "android",
		"locale":           "zh-Hans",
		"ui_version":       6,
		"viewer_device_id": "dev_demo_2",
	})
	if uiErr != nil {
		t.Fatalf("ui.render failed: %v", uiErr)
	}
	if err := wire.CheckViewJSON(uiRaw); err != nil {
		t.Fatalf("stdio ui.render failed CheckViewJSON: %v", err)
	}
	var view wire.View
	if err := json.Unmarshal(uiRaw, &view); err != nil {
		t.Fatalf("unmarshal rendered view: %v", err)
	}
	if err := wire.CheckView(&view); err != nil {
		t.Fatalf("stdio ui.render failed CheckView: %v", err)
	}
	if !strings.Contains(string(uiRaw), "ExamplePhone Beta · 本机") || !strings.Contains(string(uiRaw), `"btn-open-phone-settings"`) {
		t.Fatalf("stdio ui.render missing viewer_device_id label or Android phone settings button:\n%s", string(uiRaw))
	}
	openRaw, openErr := callExt("ui.action", map[string]any{
		"contribution":     pageUI,
		"placement":        "extension_page",
		"platform":         "android",
		"locale":           "zh-Hans",
		"ui_version":       6,
		"viewer_device_id": "dev_demo_2",
		"action":           actionOpenPhoneSettings,
	})
	if openErr != nil {
		t.Fatalf("stdio ui.action(%s) failed: %v", actionOpenPhoneSettings, openErr)
	}
	if err := wire.ValidateJSON("ActionResult", openRaw); err != nil {
		t.Fatalf("stdio ui.action(%s) failed ActionResult schema: %v\n%s", actionOpenPhoneSettings, err, string(openRaw))
	}
	var openRes wire.ActionResult
	if err := json.Unmarshal(openRaw, &openRes); err != nil || openRes.OpenURL != phoneConnectorSettingsURL {
		t.Fatalf("stdio ui.action(%s) unexpected result: %s (err=%v)", actionOpenPhoneSettings, string(openRaw), err)
	}

	// 7. Cancel an in-flight task over real stdio RPC and verify schema-validated device.relay.cancel
	stateMu.Lock()
	blockOnCancel = true
	stateMu.Unlock()

	doCancelTaskRaw, doCancelTaskErr := callExt("connector.actions.do", map[string]any{
		"contribution": connectorID,
		"request_id":   "e2e-req-cancel-1",
		"name":         "personaphone_run_task",
		"args":         map[string]any{"goal": "测试实时取消透传", "device": "Alpha"},
	})
	if doCancelTaskErr != nil {
		t.Fatalf("actions.do personaphone_run_task (cancel test) failed: %v", doCancelTaskErr)
	}
	_ = json.Unmarshal(doCancelTaskRaw, &textResp)
	cancelTaskID := extractStartedTaskID(t, textResp.Text)

	select {
	case <-observeReady:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight observe in stdio cancel test")
	}

	cancelResRaw, cancelResErr := callExt("connector.actions.do", map[string]any{
		"contribution": connectorID,
		"request_id":   "e2e-req-cancel-2",
		"name":         "personaphone_cancel_task",
		"args":         map[string]any{"task_id": cancelTaskID, "device": "Alpha"},
	})
	if cancelResErr != nil || !strings.Contains(string(cancelResRaw), "accepted: true") {
		t.Fatalf("actions.do personaphone_cancel_task failed: res=%s err=%v", string(cancelResRaw), cancelResErr)
	}

	// Clean shutdown
	_ = hubToExtW.Close()
	select {
	case <-serveDone:
	case <-time.After(3 * time.Second):
		t.Fatal("ext.Serve did not exit after closing stdin pipe")
	}

	stateMu.Lock()
	defer stateMu.Unlock()
	if validatedOps[phoneControlOpDeviceState] == 0 || validatedOps[phoneControlOpObserve] == 0 ||
		validatedOps[phoneControlOpAction] == 0 || validatedOps[phoneControlOpSession] == 0 {
		t.Fatalf("expected all core device.relay.call ops to execute over stdio RPC, got: %+v", validatedOps)
	}
	if len(cancelsSeen) == 0 || cancelsSeen[0].Channel != phoneControlChannel || cancelsSeen[0].DeviceID != "dev_demo_1" {
		t.Fatalf("expected schema-validated device.relay.cancel on channel phone_control, got: %+v", cancelsSeen)
	}
}
