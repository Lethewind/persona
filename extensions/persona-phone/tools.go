package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

var taskIDSchema = map[string]any{
	"type":      "string",
	"minLength": 1,
	"maxLength": 128,
}

var deviceSchema = map[string]any{
	"type":        "string",
	"minLength":   1,
	"maxLength":   maxDeviceSel,
	"description": "Optional target phone device_id, name, model (case-insensitive), or 1-based index. Omit unless the user explicitly names a specific phone; omitting device routes automatically by priority: origin Android device > configured default_device > first ready online phone. Never hardcode device #1 from personaphone_list_devices.",
}

var readTools = []tool{
	{
		Name:        "personaphone_list_devices",
		Description: "Auto-discover all online Persona Android phones connected via Persona Hub's encrypted WebSocket, showing device_id, name, model, Android version, remote-control shell switch, permission readiness, safety_policy, and default/primary flag (read-only).",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	},
	{
		Name:        "personaphone_doctor",
		Description: "Run live diagnostics on auto-discovered Persona Android phones via device.relay.devices and device.relay.call(channel=phone_control, op=device_state): check Hub bridge reachability, remote-control shell switch, permissions, phone-side safety gate policy, and Hub model mode (read-only; does not invoke the model or start a task). Omit device to check all connected phones.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"device": deviceSchema,
			},
		},
	},
	{
		Name:        "personaphone_device_state",
		Description: "Read live phone screen, lock state, accessibility/notification/overlay permissions, active task, overlay control state, and phone-side safety gate switches via device.relay.call(channel=phone_control, op=device_state) (read-only).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"device": deviceSchema,
			},
		},
	},
	{
		Name:        "personaphone_task_status",
		Description: "Read the current status, step, progress, open question, phone takeover/payment gate notice, steers, and final answer of a remote Persona Phone task.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"task_id"},
			"properties": map[string]any{
				"task_id": taskIDSchema,
				"device":  deviceSchema,
			},
		},
	},
	{
		Name:        "personaphone_wait_task",
		Description: "Long-poll up to timeout_s (1-50s, default 25s recommended to avoid 30s hub tool timeouts) for a Persona Phone task's status to change or finish. Returns current status and changed flag; timeout without change is not a failure.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"task_id"},
			"properties": map[string]any{
				"task_id":   taskIDSchema,
				"timeout_s": map[string]any{"type": "integer", "minimum": minWaitSeconds, "maximum": maxWaitSeconds},
				"device":    deviceSchema,
			},
		},
	},
	{
		Name:        "personaphone_list_tasks",
		Description: "List recent remote tasks submitted to Persona Phone (newest first, limit 1-50, default 10, optional before pagination cursor).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": maxListLimit},
				"before": map[string]any{"type": "string", "minLength": 1, "maxLength": 256},
				"device": deviceSchema,
			},
		},
	},
	{
		Name:        "personaphone_export_task",
		Description: "Export the redacted run record (header, summary, and events without screenshot bytes or raw OTP codes) for a Persona Phone task ID or run ID.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"task_id"},
			"properties": map[string]any{
				"task_id":    taskIDSchema,
				"max_events": map[string]any{"type": "integer", "minimum": 1, "maximum": 200},
				"device":     deviceSchema,
			},
		},
	},
	{
		Name:        "personaphone_screenshot",
		Description: "Capture a read-only live screenshot of the target Android phone (virtual display if active, otherwise main display), save it locally under the extension data directory, and return the file path, display/app metadata, and pixel luma stats to verify UI layout or non-black frames.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"device":   deviceSchema,
				"max_edge": map[string]any{"type": "integer", "minimum": 320, "maximum": 1440},
				"quality":  map[string]any{"type": "integer", "minimum": 40, "maximum": 95},
			},
		},
	},
}

var actionTools = []tool{
	{
		Name:        "personaphone_run_task",
		Description: "Dispatch a remote automation task to an auto-discovered Persona Android phone over Persona Hub's encrypted bridge using Hub.ModelComplete. Notification OTP auto-login and real-payment interception follow the phone's live safety gate switches; biometric/slider CAPTCHAs always pause into waiting_on_phone; URI schemes / deep links are strictly forbidden. Pass a lowercase UUID request_id for idempotency; if an MCP client times out while waiting on an approval card, check personaphone_list_tasks before retrying. To allow the verified paste fallback for a custom field that rejects input_text, first write the non-sensitive text with the Persona clipboard tool (phone_clipboard_set), compute its SHA-256 over the exact UTF-8 text, and pass it as clipboard_sha256; paste stays disabled without it.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"goal"},
			"properties": map[string]any{
				"goal":            map[string]any{"type": "string", "minLength": 1, "maxLength": maxGoalChars},
				"conversation_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 128},
				"request_id":      map[string]any{"type": "string", "minLength": 36, "maxLength": 36},
				"device":          deviceSchema,
				"max_steps":       map[string]any{"type": "integer", "minimum": minTaskMaxSteps, "maximum": maxTaskMaxSteps, "description": "Optional maximum automation steps for this task (5-60). Overrides extension default_max_steps (default 40)."},
				"clipboard_sha256": map[string]any{
					"type":        "string",
					"pattern":     "^[a-f0-9]{64}$",
					"description": "Optional lowercase SHA-256 hex digest of the exact non-sensitive text this task wrote to the phone clipboard via Persona's clipboard tool. When set, the planner may use action=paste only after input_text fails on a focused non-sensitive field; the phone verifies the live clipboard hash atomically before pasting. Never send a hash for passwords, codes or secrets.",
				},
				"clipboard_nonce": map[string]any{
					"type":        "string",
					"minLength":   8,
					"maxLength":   128,
					"description": "Optional write-ledger nonce returned by phone_clipboard_set on builds that provide it; paired with clipboard_sha256 so the phone can confirm the clip was written by Persona for this task.",
				},
			},
		},
	},
	{
		Name:        "personaphone_answer",
		Description: "Answer an open question for a task in waiting_for_answer state. Cannot remotely bypass waiting_on_phone gates (payments, biometrics, manual takeover).",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"task_id", "text"},
			"properties": map[string]any{
				"task_id": taskIDSchema,
				"text":    map[string]any{"type": "string", "minLength": 1, "maxLength": maxAnswerChars},
				"device":  deviceSchema,
			},
		},
	},
	{
		Name:        "personaphone_steer_task",
		Description: "Append follow-up instructions to a currently running Persona Phone task without restarting it (URI schemes / deep links are forbidden).",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"task_id", "text"},
			"properties": map[string]any{
				"task_id": taskIDSchema,
				"text":    map[string]any{"type": "string", "minLength": 1, "maxLength": maxSteerChars},
				"device":  deviceSchema,
			},
		},
	},
	{
		Name:        "personaphone_cancel_task",
		Description: "Request cancellation of an active remote Persona Phone task (propagates device.relay.cancel and collapses phone overlay). Poll personaphone_task_status until status becomes cancelled.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"task_id"},
			"properties": map[string]any{
				"task_id": taskIDSchema,
				"device":  deviceSchema,
			},
		},
	},
}

var directWriteTools = []tool{
	{
		Name:        "personaphone_run_task",
		Description: "Dispatch a remote automation task directly to an auto-discovered Persona Android phone (Persona confirmation card disabled in settings; phone-side safety switches still apply).",
		InputSchema: actionTools[0].InputSchema,
	},
	{
		Name:        "personaphone_answer",
		Description: "Answer an open question for a waiting_for_answer task directly (cannot bypass waiting_on_phone gates).",
		InputSchema: actionTools[1].InputSchema,
	},
	{
		Name:        "personaphone_steer_task",
		Description: "Append follow-up instructions to a currently running Persona Phone task directly.",
		InputSchema: actionTools[2].InputSchema,
	},
	{
		Name:        "personaphone_cancel_task",
		Description: "Request cancellation of an active remote Persona Phone task directly.",
		InputSchema: actionTools[3].InputSchema,
	},
}

func allDirectTools() []tool {
	out := make([]tool, 0, len(readTools)+len(directWriteTools))
	out = append(out, readTools...)
	out = append(out, directWriteTools...)
	return out
}

func decode(raw json.RawMessage, out any) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%w: invalid arguments: %v", errInvalidArgument, err)
	}
	if dec.More() {
		return fmt.Errorf("%w: invalid arguments: trailing JSON value", errInvalidArgument)
	}
	return nil
}

type doctorProbeResult struct {
	entry  deviceEntry
	dev    *deviceResponse
	devErr error
}

func (a *app) probeDeviceDoctor(ctx context.Context, bridge *phoneControlBridge, d deviceEntry) doctorProbeResult {
	res := doctorProbeResult{entry: d}
	if !d.online {
		res.devErr = errDeviceOffline
		return res
	}
	if !d.enabled {
		res.devErr = errControlDisabled
		return res
	}
	dev, err := bridge.DeviceState(ctx, d.id)
	a.recordDevice(d.id, err)
	if err != nil {
		res.devErr = err
		return res
	}
	res.dev = &dev
	return res
}

func (a *app) resolveTaskDeviceHeader(ctx context.Context, st appConfig, rawDevice, taskID string) (string, string, error) {
	sel, err := validDeviceSelector(rawDevice)
	if err != nil {
		return "", "", err
	}
	devices, derr := a.discoverDevices(ctx, false)
	if derr == nil && len(devices) > 0 {
		if dev, rerr := resolveDeviceFromList(devices, sel); rerr == nil {
			return dev.id, formatDeviceHeader(dev), nil
		} else if sel != "" && st.runner != nil {
			// Allow inspecting a task whose phone just disconnected if selector matches task's recorded device
			if mt := st.runner.findBySelector("", sel, taskID); mt != nil {
				return mt.deviceID, formatDisconnectedTaskDeviceHeader(mt), nil
			}
			return "", "", rerr
		}
	}
	// Fallback: inspect task directly from hubRunner even if phone disconnected or list is empty
	if st.runner != nil {
		if mt := st.runner.findBySelector("", sel, taskID); mt != nil {
			return mt.deviceID, formatDisconnectedTaskDeviceHeader(mt), nil
		}
	}
	if derr != nil {
		return "", "", derr
	}
	return "", "", errNotFound
}

func (a *app) callTool(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	st := a.snapshot()
	switch name {
	case "personaphone_list_devices":
		var empty struct{}
		if err := decode(raw, &empty); err != nil {
			return "", err
		}
		devices, err := a.discoverDevices(ctx, true)
		if err != nil {
			return "", err
		}
		return clipText(formatDeviceList(devices, st.health, a.effectiveDefaultSelector()), 90000), nil

	case "personaphone_doctor":
		var in struct {
			Device string `json:"device"`
		}
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		sel, err := validDeviceSelector(in.Device)
		if err != nil {
			return "", err
		}
		devices, err := a.discoverDevices(ctx, true)
		if err != nil {
			return "", err
		}
		if len(devices) == 0 {
			return clipText(formatNoDevicesDoctor(sel), 90000), nil
		}
		if sel == "" && len(devices) > 1 {
			results := make([]doctorProbeResult, len(devices))
			var wg sync.WaitGroup
			for i, d := range devices {
				wg.Add(1)
				go func(idx int, entry deviceEntry) {
					defer wg.Done()
					results[idx] = a.probeDeviceDoctor(ctx, st.bridge, entry)
				}(i, d)
			}
			wg.Wait()
			return clipText(formatMultiDoctor(results), 90000), nil
		}
		dev, err := resolveDeviceFromList(devices, sel)
		if err != nil {
			return "", err
		}
		res := a.probeDeviceDoctor(ctx, st.bridge, dev)
		return clipText(formatDoctor(res), 90000), nil

	case "personaphone_device_state":
		var in struct {
			Device string `json:"device"`
		}
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		res, _, err := a.resolveDeviceWithMeta(ctx, in.Device, false, false)
		if err != nil {
			return "", err
		}
		dev := res.device
		if !dev.online {
			return "", fmt.Errorf("%w: device %s is offline", errDeviceOffline, dev.label())
		}
		if !dev.enabled {
			return "", fmt.Errorf(
				"%w: device %s has remote screen control turned off; enable it in Persona App › Settings › Connectors › This Phone",
				errControlDisabled, dev.label(),
			)
		}
		resp, err := st.bridge.DeviceState(ctx, dev.id)
		a.recordDevice(dev.id, err)
		if err != nil {
			return "", err
		}
		return clipText(formatDeviceHeaderWithNote(dev, res.defaultFallbackNote)+formatDeviceState(resp), 90000), nil

	case "personaphone_task_status":
		var in struct {
			TaskID string `json:"task_id"`
			Device string `json:"device"`
		}
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		id := strings.TrimSpace(in.TaskID)
		if err := validTaskID(id); err != nil {
			return "", err
		}
		devID, header, err := a.resolveTaskDeviceHeader(ctx, st, in.Device, id)
		if err != nil {
			return "", err
		}
		if st.runner == nil {
			return "", errNotFound
		}
		task, ok := st.runner.readStatus(devID, id, originConversationIDFrom(ctx))
		if !ok {
			return "", fmt.Errorf("%w: task %s", errNotFound, id)
		}
		return clipText(header+formatTask(task, true), 90000), nil

	case "personaphone_wait_task":
		var in struct {
			TaskID   string `json:"task_id"`
			TimeoutS *int   `json:"timeout_s"`
			Device   string `json:"device"`
		}
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		id := strings.TrimSpace(in.TaskID)
		if err := validTaskID(id); err != nil {
			return "", err
		}
		waitS := st.defaultWait
		if in.TimeoutS != nil {
			waitS = *in.TimeoutS
		}
		if waitS < minWaitSeconds || waitS > maxWaitSeconds {
			return "", fmt.Errorf("%w: timeout_s must be between %d and %d", errInvalidArgument, minWaitSeconds, maxWaitSeconds)
		}
		devID, header, err := a.resolveTaskDeviceHeader(ctx, st, in.Device, id)
		if err != nil {
			return "", err
		}
		if st.runner == nil {
			return "", errNotFound
		}
		task, ok, werr := st.runner.wait(ctx, devID, id, waitS)
		if !ok {
			return "", fmt.Errorf("%w: task %s", errNotFound, id)
		}
		if werr != nil {
			return "", werr
		}
		return clipText(header+formatTask(task, true), 90000), nil

	case "personaphone_list_tasks":
		var in struct {
			Limit  *int   `json:"limit"`
			Before string `json:"before"`
			Device string `json:"device"`
		}
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		limit := defaultListLimit
		if in.Limit != nil {
			limit = *in.Limit
		}
		if limit < 1 || limit > maxListLimit {
			return "", fmt.Errorf("%w: limit must be between 1 and %d", errInvalidArgument, maxListLimit)
		}
		before := strings.TrimSpace(in.Before)
		if len(before) > 256 {
			return "", fmt.Errorf("%w: before cursor is too long", errInvalidArgument)
		}
		sel, err := validDeviceSelector(in.Device)
		if err != nil {
			return "", err
		}
		devID := ""
		header := "Scope: all Persona Phone devices\n"
		if devices, derr := a.discoverDevices(ctx, false); derr == nil && len(devices) > 0 {
			if dev, rerr := resolveDeviceFromList(devices, sel); rerr == nil {
				devID = dev.id
				header = formatDeviceHeader(dev)
			} else if sel != "" {
				return "", rerr
			}
		} else if sel != "" {
			if derr != nil {
				return "", derr
			}
			return "", errNoDevices
		}
		res := taskListResponse{Tasks: []remoteTask{}}
		if st.runner != nil {
			res = st.runner.listForDevice(devID, limit, before)
		}
		return clipText(header+formatTaskList(res), 90000), nil

	case "personaphone_export_task":
		var in struct {
			TaskID    string `json:"task_id"`
			MaxEvents *int   `json:"max_events"`
			Device    string `json:"device"`
		}
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		id := strings.TrimSpace(in.TaskID)
		if err := validTaskID(id); err != nil {
			return "", err
		}
		maxEvents := 50
		if in.MaxEvents != nil {
			if *in.MaxEvents < 1 || *in.MaxEvents > 200 {
				return "", fmt.Errorf("%w: max_events must be between 1 and 200", errInvalidArgument)
			}
			maxEvents = *in.MaxEvents
		}
		devID, header, err := a.resolveTaskDeviceHeader(ctx, st, in.Device, id)
		if err != nil {
			return "", err
		}
		if st.runner == nil {
			return "", errNotFound
		}
		rec, ok, eerr := st.runner.export(devID, id, originConversationIDFrom(ctx))
		if !ok {
			return "", fmt.Errorf("%w: task %s", errNotFound, id)
		}
		if eerr != nil {
			return "", eerr
		}
		return clipText(header+formatExport(rec, maxEvents), 90000), nil

	case "personaphone_screenshot":
		var in struct {
			Device  string `json:"device"`
			MaxEdge *int   `json:"max_edge"`
			Quality *int   `json:"quality"`
		}
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		maxEdge := 1080
		if in.MaxEdge != nil {
			if *in.MaxEdge < 320 || *in.MaxEdge > 1440 {
				return "", fmt.Errorf("%w: max_edge must be between 320 and 1440", errInvalidArgument)
			}
			maxEdge = *in.MaxEdge
		}
		quality := 85
		if in.Quality != nil {
			if *in.Quality < 40 || *in.Quality > 95 {
				return "", fmt.Errorf("%w: quality must be between 40 and 95", errInvalidArgument)
			}
			quality = *in.Quality
		}
		res, err := a.resolveControllableDeviceWithMeta(ctx, in.Device)
		if err != nil {
			return "", err
		}
		dev := res.device
		if st.bridge == nil {
			return "", errors.New("Persona Hub bridge is unavailable")
		}
		obs, err := st.bridge.Observe(ctx, dev.id, "shot_"+randomHex(4), screenObserveRequest{
			IncludeScreenshot: true,
			ScreenshotMaxEdge: maxEdge,
			ScreenshotQuality: quality,
			IncludeOtpMeta:    false,
		})
		a.recordDevice(dev.id, err)
		if err != nil {
			return "", err
		}
		out, err := formatScreenshotCapture(dev, obs, st.dataDir)
		if err != nil {
			return "", err
		}
		if res.defaultFallbackNote != "" {
			out = "Routing note: " + res.defaultFallbackNote + "\n" + out
		}
		return out, nil
	}
	return "", fmt.Errorf("no tool %s", name)
}

func formatDeviceHeader(d deviceEntry) string {
	return fmt.Sprintf("Device: %s | ID: %s | Hardware: %s\n", d.label(), d.id, d.hardwareSummary())
}

func formatDeviceHeaderWithNote(d deviceEntry, fallbackNote string) string {
	if strings.TrimSpace(fallbackNote) == "" {
		return formatDeviceHeader(d)
	}
	return formatDeviceHeader(d) + "Routing note: " + fallbackNote + "\n"
}

func formatDisconnectedTaskDeviceHeader(mt *hubManagedTask) string {
	name := firstNonEmpty(mt.deviceName, mt.deviceID)
	if mt.deviceModel != "" {
		return fmt.Sprintf("Device: %s (%s) | ID: %s | Status: offline/disconnected\n", name, mt.deviceModel, mt.deviceID)
	}
	return fmt.Sprintf("Device: %s | ID: %s | Status: offline/disconnected\n", name, mt.deviceID)
}

func missingReadinessItems(d deviceEntry, live *deviceResponse) []string {
	perms := d.permissions
	if live != nil && live.Permissions != nil {
		perms = live.Permissions
	}
	rt := d.runtime
	if live != nil && live.Device != nil {
		rt = live.Device
	}
	var missing []string
	a11yMissing := (perms != nil && !perms.Accessibility) || (rt != nil && !rt.HelperAvailable)
	if a11yMissing {
		missing = append(missing, "无障碍服务未开启 (accessibility/helper)")
	}
	if rt != nil && (rt.DeviceLocked || rt.KeyguardShowing) {
		missing = append(missing, "手机屏幕已锁定 (locked/keyguard)")
	}
	if perms != nil && !perms.Overlay {
		missing = append(missing, "悬浮窗权限未授予 (overlay)")
	}
	if perms != nil && !perms.NotificationListener {
		missing = append(missing, "通知使用权未授予 (notification_listener)")
	}
	if perms != nil && !perms.BatteryOptimizationIgnored {
		missing = append(missing, "未忽略电池优化/后台保活未开启 (battery_opt_ignored)")
	}
	ready := d.ready
	if live != nil {
		ready = live.Ready
	}
	if !ready && len(missing) == 0 {
		missing = append(missing, "手机端尚未报告就绪状态 (ready=false)")
	}
	return missing
}

func formatNoDevicesDoctor(requestedSelector string) string {
	var b strings.Builder
	b.WriteString("Persona Phone Doctor: NO ONLINE PHONES (0 connected)\n")
	b.WriteString("Extension status: OK (Hub permission device.relay:phone_control granted, Hub bridge reachable)\n")
	b.WriteString("Online Android phones: 0\n")
	fmt.Fprintf(&b, "Transport: Persona Hub encrypted WebSocket bridge (device.relay:%s)\n", phoneControlChannel)
	b.WriteString("Model mode: hub_proxy (Persona Hub ModelComplete)\n")
	if strings.TrimSpace(requestedSelector) != "" {
		fmt.Fprintf(&b, "Requested device: %s (not currently online)\n", strings.TrimSpace(requestedSelector))
	}
	b.WriteString("\nLikely causes / 可能原因:\n")
	b.WriteString("- 手机息屏或切换网络导致短暂断开，尚未重连到 Persona Hub。\n")
	b.WriteString("- 手机端 Persona App 未在后台运行，或未开启「远程屏幕操控」总开关。\n")
	b.WriteString("\nAction required / 排查指引:\n")
	b.WriteString("1. 检查手机网络连接并打开安卓手机上的 Persona App，等待几秒自动重连当前 Hub。\n")
	b.WriteString("2. 在手机端进入「设置 › 连接器 › 这台手机」（Settings › Connectors › This Phone），确认已开启「远程屏幕操控」总开关。\n")
	b.WriteString("3. 确认已授予「无障碍服务」「悬浮窗」与「通知验证码」权限，并建议关闭电池优化以保持后台长连。\n")
	b.WriteString("4. 重连后重新运行 personaphone_list_devices 或 personaphone_doctor 复核；历史任务仍可通过 personaphone_list_tasks 查询。\n")
	return b.String()
}

func formatDeviceList(devices []deviceEntry, health map[string]deviceHealth, defaultSelector string) string {
	cfgDef := strings.TrimSpace(defaultSelector)
	if len(devices) == 0 {
		prefix := ""
		if cfgDef != "" {
			prefix = fmt.Sprintf("Configured default_device: %s (currently offline)\n", cfgDef)
		}
		return prefix + "Online Persona Android phones: 0 (no online Persona Android phone is currently connected; the phone may be temporarily offline while screen-off/switching networks, or Remote Screen Control may be turned off).\n" +
			"排查指引 / Next steps:\n" +
			"1. 检查手机网络并打开安卓手机上的 Persona App，确认已连接当前 Hub。\n" +
			"2. 进入「设置 › 连接器 › 这台手机」（Settings › Connectors › This Phone），开启「远程屏幕操控」总开关。\n" +
			"3. 授予无障碍服务、悬浮窗与通知权限，并建议关闭电池优化以保持后台长连。\n" +
			"4. 可调用 personaphone_doctor 查看详细诊断，历史任务仍可通过 personaphone_list_tasks 查询。\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Auto-discovered Persona Android phones (%d):\n", len(devices))
	if cfgDef != "" {
		if len(devices) > 0 && devices[0].defaultDev {
			fmt.Fprintf(&b, "Configured default_device: %s -> %s (%s)\n", cfgDef, devices[0].name, devices[0].id)
		} else {
			fmt.Fprintf(&b, "Configured default_device: %s (currently offline; auto-routing falls back to the first ready online phone)\n", cfgDef)
		}
	} else {
		b.WriteString("Configured default_device: (auto — none configured; no device is forced as default)\n")
	}
	for _, d := range devices {
		fmt.Fprintf(&b, "- %s | id: %s | hardware: %s | online: %t | shell_enabled: %t | status: %s\n",
			d.label(), d.id, d.hardwareSummary(), d.online, d.enabled, d.stateCode())
		if d.permissions != nil {
			p := d.permissions
			fmt.Fprintf(&b, "  Permissions: accessibility=%t | notification_listener=%t | overlay=%t | battery_opt_ignored=%t\n",
				p.Accessibility, p.NotificationListener, p.Overlay, p.BatteryOptimizationIgnored)
		}
		if d.runtime != nil {
			fmt.Fprintf(&b, "  Virtual Display: ready=%t | active=%t | backend=%s | wireless_adb_paired=%t | shizuku_ready=%t\n",
				d.runtime.VirtualDisplayReady, d.runtime.VirtualDisplayActive, formatVirtualDisplayBackend(d.runtime.VirtualDisplayBackend), d.runtime.WirelessAdbPaired, d.runtime.ShizukuReady)
		}
		if d.safetyPolicy != nil {
			b.WriteString("  " + formatSafetyPolicy(*d.safetyPolicy))
		}
		switch {
		case !d.online:
			b.WriteString("  Note: Phone is currently offline/disconnected; check phone network and Persona App.\n")
		case !d.enabled:
			b.WriteString("  Note: Remote screen control shell is OFF on phone (enable in Persona App › Settings › Connectors › This Phone / 设置 › 连接器 › 这台手机).\n")
		case d.stateCode() != deviceStateReady:
			if missing := missingReadinessItems(d, nil); len(missing) > 0 {
				fmt.Fprintf(&b, "  Missing / pending: %s\n", strings.Join(missing, "; "))
			}
		}
		if h, ok := health[d.id]; ok {
			if h.lastErr != nil {
				fmt.Fprintf(&b, "  Last error: %s\n", clipText(h.lastErr.Error(), 200))
			} else if !h.lastOK.IsZero() {
				fmt.Fprintf(&b, "  Last check: OK at %s\n", h.lastOK.UTC().Format(time.RFC3339))
			}
		}
	}
	b.WriteString("\nRouting priority when device is omitted: origin Android device > configured default_device > first ready online phone. Omit device unless the user explicitly names a specific phone; never hardcode #1 from this list.\n")
	return b.String()
}

func formatMultiDoctor(results []doctorProbeResult) string {
	okCount := 0
	for _, r := range results {
		if r.dev != nil && r.devErr == nil {
			okCount++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Persona Phone Doctor Summary: %d/%d phones reachable via Hub encrypted bridge\n", okCount, len(results))
	for _, r := range results {
		fmt.Fprintf(&b, "\n=== Device: %s ===\n", r.entry.label())
		b.WriteString(formatDoctor(r))
	}
	return b.String()
}

func formatDoctor(r doctorProbeResult) string {
	d := r.entry
	var b strings.Builder
	switch {
	case !d.online:
		b.WriteString("Persona Phone Doctor: OFFLINE\n")
	case !d.enabled:
		b.WriteString("Persona Phone Doctor: CONTROL DISABLED ON PHONE\n")
	case r.devErr != nil:
		b.WriteString("Persona Phone Doctor: ERROR\n")
	case r.dev != nil && r.dev.Ready:
		b.WriteString("Persona Phone Doctor: OK\n")
	default:
		b.WriteString("Persona Phone Doctor: NOT READY\n")
	}

	fmt.Fprintf(&b, "Device: %s\n", d.label())
	fmt.Fprintf(&b, "Device ID: %s\n", d.id)
	fmt.Fprintf(&b, "Hardware: %s\n", d.hardwareSummary())
	fmt.Fprintf(&b, "Transport: Persona Hub encrypted WebSocket bridge (device.relay:%s, protocol v%d)\n", phoneControlChannel, max(1, d.protocolVersion))
	b.WriteString("Model mode: hub_proxy (Persona Hub ModelComplete)\n")
	fmt.Fprintf(&b, "Remote control shell enabled: %t\n", d.enabled)
	if len(d.capabilities) > 0 {
		fmt.Fprintf(&b, "Capabilities: %s\n", strings.Join(d.capabilities, ", "))
	}

	if r.dev != nil {
		b.WriteString("\n" + formatDeviceState(*r.dev))
	} else {
		if d.permissions != nil {
			p := d.permissions
			fmt.Fprintf(&b, "Permissions: accessibility=%t | notification_listener=%t | overlay=%t | screen_capture=%t | battery_opt_ignored=%t\n",
				p.Accessibility, p.NotificationListener, p.Overlay, p.ScreenCapture, p.BatteryOptimizationIgnored)
		}
		if d.safetyPolicy != nil {
			b.WriteString(formatSafetyPolicy(*d.safetyPolicy))
		}
		if r.devErr != nil {
			fmt.Fprintf(&b, "Diagnostic error: %s\n", clipText(r.devErr.Error(), 300))
		}
	}

	switch {
	case !d.online:
		b.WriteString("Action required: 检查手机网络连接并打开 Persona App，待手机重连 Hub 后重新运行 personaphone_doctor。\n")
	case !d.enabled:
		b.WriteString("Action required: Enable Remote Screen Control in Persona App › Settings › Connectors › This Phone (设置 › 连接器 › 这台手机 › 开启「远程屏幕操控」).\n")
	case r.devErr != nil:
		if errors.Is(r.devErr, errControlDisabled) {
			b.WriteString("Action required: 手机端「远程屏幕操控」总开关已关闭，请在「设置 › 连接器 › 这台手机」重新开启。\n")
		} else if errors.Is(r.devErr, errAccessibilityOffline) {
			b.WriteString("Action required: 请在手机系统无障碍设置中重新开启 Persona 远程操控无障碍服务。\n")
		} else {
			b.WriteString("Action required: 检查手机网络与 Persona App 前台/后台连接，确认「设置 › 连接器 › 这台手机」状态后重试 personaphone_doctor。\n")
		}
	default:
		if missing := missingReadinessItems(d, r.dev); len(missing) > 0 && (r.dev == nil || !r.dev.Ready) {
			fmt.Fprintf(&b, "Missing / pending items: %s\n", strings.Join(missing, "; "))
			b.WriteString("Action required: 请在对应安卓手机的「设置 › 连接器 › 这台手机」补齐上述权限/无障碍并解锁屏幕，随后重新运行 personaphone_doctor。\n")
		} else if r.dev != nil && r.dev.Permissions != nil && !r.dev.Permissions.Accessibility {
			b.WriteString("Action required: Enable Persona Remote Control in Android Accessibility settings (无障碍设置).\n")
		} else if r.dev != nil && r.dev.Device != nil && r.dev.Device.DeviceLocked {
			b.WriteString("Action required: Unlock the Android phone screen before starting a task (解锁手机屏幕).\n")
		}
	}
	return b.String()
}

func formatSafetyPolicy(p safetyPolicy) string {
	return fmt.Sprintf(
		"Phone Safety Gates (read-only, change on phone): otp_auto_login=%t | block_real_payment=%t | normal_actions_direct=%t | biometric_or_captcha_on_phone=%t\n",
		p.AllowNotificationOtpAutoLogin, p.BlockRealPayment, p.AllowNormalActionsDirectly, p.RequirePhoneForBiometricOrCapt,
	)
}

func formatDeviceState(dev deviceResponse) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Device status: %s (ready: %t)\n", dev.Status, dev.Ready)
	if dev.Device != nil {
		d := dev.Device
		fmt.Fprintf(&b, "Runtime: ready=%t | interactive=%t | locked=%t | helper=%t | overlay=%t | virtual_display=%t | resident=%t\n",
			d.Ready, d.Interactive, d.DeviceLocked, d.HelperAvailable, d.OverlayActive, d.VirtualDisplayActive, d.ResidentConnection)
		fmt.Fprintf(&b, "Virtual Display: ready=%t | active=%t | backend=%s | wireless_adb_paired=%t | shizuku_ready=%t\n",
			d.VirtualDisplayReady, d.VirtualDisplayActive, formatVirtualDisplayBackend(d.VirtualDisplayBackend), d.WirelessAdbPaired, d.ShizukuReady)
	}
	if dev.Permissions != nil {
		p := dev.Permissions
		fmt.Fprintf(&b, "Permissions: accessibility=%t | notification_listener=%t | overlay=%t | screen_capture=%t | battery_opt_ignored=%t\n",
			p.Accessibility, p.NotificationListener, p.Overlay, p.ScreenCapture, p.BatteryOptimizationIgnored)
	}
	if dev.SafetyPolicy != nil {
		b.WriteString(formatSafetyPolicy(*dev.SafetyPolicy))
	}
	if dev.ActiveTaskID != "" {
		fmt.Fprintf(&b, "Active task ID: %s\n", dev.ActiveTaskID)
	}
	if dev.OverlayControl != nil {
		c := dev.OverlayControl
		extra := ""
		if c.HandoverPhase != "" {
			extra += " | handover_phase=" + c.HandoverPhase
		}
		if c.UserCancelled {
			extra += " | user_cancelled=true"
		}
		fmt.Fprintf(&b, "Overlay control: paused=%t | takeover_requested=%t | stop_requested=%t | resumed_from_phone=%t%s\n",
			c.Paused, c.TakeoverRequested, c.StopRequested, c.ResumedFromPhone, extra)
	}
	if dev.Message != "" {
		fmt.Fprintf(&b, "Message: %s\n", clipText(dev.Message, 300))
	}
	return b.String()
}

func formatTaskList(res taskListResponse) string {
	if len(res.Tasks) == 0 {
		return "No remote tasks found.\n"
	}
	var b strings.Builder
	for _, item := range res.Tasks {
		b.WriteString(formatTask(item, false))
	}
	if res.NextBefore != "" {
		fmt.Fprintf(&b, "Next before cursor: %s\n", res.NextBefore)
	}
	return b.String()
}

func formatTask(t remoteTask, detail bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- Task %s [%s]\n", t.TaskID, t.Status)
	if t.Goal != "" {
		fmt.Fprintf(&b, "  Goal: %s\n", clipText(t.Goal, 500))
	}
	if t.StartedAtMs > 0 {
		fmt.Fprintf(&b, "  Started: %s\n", time.UnixMilli(t.StartedAtMs).UTC().Format(time.RFC3339))
	}
	if detail {
		if t.Conversation != "" {
			fmt.Fprintf(&b, "  Conversation: %s\n", t.Conversation)
		}
		if t.RunID != "" {
			fmt.Fprintf(&b, "  Run ID: %s\n", t.RunID)
		}
		if t.Changed != nil {
			fmt.Fprintf(&b, "  Changed: %t\n", *t.Changed)
		}
		if t.Step != nil {
			fmt.Fprintf(&b, "  Step: %d\n", *t.Step)
		}
		fmt.Fprintf(&b, "  Answerable: %t\n", t.Answerable)
	}
	if t.Progress != "" {
		fmt.Fprintf(&b, "  Progress: %s\n", clipText(t.Progress, 1000))
	}
	if t.WaitingFor != "" {
		line := "  Waiting for: " + t.WaitingFor
		if t.App != "" {
			line += " (app: " + t.App + ")"
		}
		b.WriteString(line + "\n")
	}
	if t.HandoverPhase != "" || t.HandoverMode != "" {
		fmt.Fprintf(&b, "  Handover: phase=%s | mode=%s\n", firstNonEmpty(t.HandoverPhase, "pending_attention"), firstNonEmpty(t.HandoverMode, "inline"))
	}
	if t.Question != "" {
		fmt.Fprintf(&b, "  Question: %s\n", clipText(t.Question, 2000))
	}
	if len(t.Options) > 0 {
		fmt.Fprintf(&b, "  Options: %s\n", strings.Join(t.Options, " | "))
	}
	if t.Message != "" {
		fmt.Fprintf(&b, "  Message: %s\n", clipText(t.Message, 1000))
	}
	if t.Note != "" {
		fmt.Fprintf(&b, "  Note: %s\n", clipText(t.Note, 1000))
	}
	if t.Answer != "" {
		limit := 600
		if detail {
			limit = 30000
		}
		fmt.Fprintf(&b, "  Answer: %s\n", clipText(t.Answer, limit))
	}
	if t.Verified != nil {
		fmt.Fprintf(&b, "  Verified: %t\n", *t.Verified)
	}
	if t.VerificationNote != "" {
		fmt.Fprintf(&b, "  Verification note: %s\n", clipText(t.VerificationNote, 1000))
	}
	if len(t.Unconfirmed) > 0 {
		fmt.Fprintf(&b, "  Unconfirmed: %s\n", strings.Join(t.Unconfirmed, "; "))
	}
	if t.Reason != "" {
		line := "  Reason: " + clipText(t.Reason, 1000)
		if t.FailureKind != "" {
			line += " (" + t.FailureKind + ")"
		}
		b.WriteString(line + "\n")
	}
	if detail && len(t.Steers) > 0 {
		parts := make([]string, 0, len(t.Steers))
		for _, s := range t.Steers {
			parts = append(parts, s.MessageID+":"+s.State)
		}
		fmt.Fprintf(&b, "  Steers: %s\n", strings.Join(parts, ", "))
	}
	if detail {
		if hint := taskNextStepHint(t); hint != "" {
			fmt.Fprintf(&b, "  Next: %s\n", hint)
		}
	}
	return b.String()
}

func taskNextStepHint(t remoteTask) string {
	switch t.Status {
	case "waiting_for_answer":
		return "Relay the question to the user and reply via personaphone_answer."
	case "waiting_on_phone":
		return "Action required on the Android phone (notified non-intrusively via edge capsule pulse & notification banner without stealing foreground). The user can tap the capsule/notification to handle it in the in-place virtual-display overlay or switch to fullscreen on demand, then tap '已完成，交回控制'. Once the user taps '已完成，交回控制', this extension automatically wakes this conversation via assistant.event to report progress/final results — do NOT ask the user to manually reply in chat after finishing on the phone. You may also watch in the background with personaphone_wait_task(timeout_s=25) until resumed or timeout."
	case "paused":
		return "Task is paused on the phone (overlay pause or screen locked). Ask the user to resume/unlock on the phone, then keep waiting."
	case "starting", "running", "queued":
		if t.Changed != nil && !*t.Changed {
			return "Wait window elapsed with no status change; task is still active. Call personaphone_wait_task(timeout_s=25) again."
		}
		return "Task is still active. Follow up with personaphone_wait_task(timeout_s=25)."
	default:
		return ""
	}
}

func formatExport(rec exportRecord, maxEvents int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Persona Phone Run Export (format %d)\n", rec.ExportFormat)
	fmt.Fprintf(&b, "Task ID: %s | Conversation ID: %s | Run ID: %s\n", rec.TaskID, rec.ConversationID, rec.RunID)
	fmt.Fprintf(&b, "Partial: %t | Includes screenshots: %t | Events: %d\n", rec.Partial, rec.IncludesScreenshots, len(rec.Events))
	if len(rec.Run) > 0 && string(rec.Run) != "null" {
		fmt.Fprintf(&b, "\nRun summary:\n%s\n", clipText(string(rec.Run), 8000))
	}
	shown := min(len(rec.Events), maxEvents)
	if shown > 0 {
		fmt.Fprintf(&b, "\nEvents (showing %d of %d):\n", shown, len(rec.Events))
		for i := 0; i < shown; i++ {
			fmt.Fprintf(&b, "%d. %s\n", i+1, clipText(string(rec.Events[i]), 1200))
		}
	}
	if len(rec.Events) > shown {
		fmt.Fprintf(&b, "... (%d more events omitted)\n", len(rec.Events)-shown)
	}
	return b.String()
}

func formatVirtualDisplayBackend(backend string) string {
	switch strings.TrimSpace(strings.ToLower(backend)) {
	case "wireless_adb":
		return "wireless_adb"
	case "shizuku":
		return "shizuku"
	case "", "none":
		return "none"
	default:
		return strings.TrimSpace(backend)
	}
}

func formatScreenshotCapture(dev deviceEntry, obs screenObserveResponse, dataDir string) (string, error) {
	var b strings.Builder
	b.WriteString(formatDeviceHeader(dev))
	fmt.Fprintf(&b, "Display: id=%d | virtual=%t | size=%dx%d | top_package=%s | password_field=%t\n",
		obs.DisplayID, obs.UsingVirtualDisplay, obs.Width, obs.Height, firstNonEmpty(obs.TopPackage, "(unknown)"), obs.HasPasswordField)
	if obs.Screenshot == nil || strings.TrimSpace(obs.Screenshot.DataBase64) == "" {
		b.WriteString("Screenshot: none. " + noScreenshotNote(obs.ScreenshotOmittedReason) + "\n")
		writeVisibleTextSample(&b, obs.VisibleTexts)
		return b.String(), nil
	}
	rawBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(obs.Screenshot.DataBase64))
	if err != nil {
		return "", fmt.Errorf("failed to decode screenshot base64: %w", err)
	}
	saveDir := filepath.Join(os.TempDir(), "persona-phone-screenshots")
	if strings.TrimSpace(dataDir) != "" {
		saveDir = filepath.Join(dataDir, "screenshots")
	}
	if err := os.MkdirAll(saveDir, 0700); err != nil {
		return "", err
	}
	extName := ".jpg"
	if strings.Contains(strings.ToLower(obs.Screenshot.MimeType), "png") {
		extName = ".png"
	}
	fileName := fmt.Sprintf("phone-%s-%s%s", time.Now().UTC().Format("20060102-150405"), randomHex(3), extName)
	outPath := filepath.Join(saveDir, fileName)
	if err := os.WriteFile(outPath, rawBytes, 0600); err != nil {
		return "", err
	}
	pruneOldScreenshots(saveDir, 20)

	imgW, imgH := obs.Screenshot.Width, obs.Screenshot.Height
	nonBlackPct, avgLuma, decoded := analyzeScreenshotLuma(rawBytes)
	fmt.Fprintf(&b, "Screenshot saved: %s\n", outPath)
	fmt.Fprintf(&b, "Image: %s | %dx%d | %d bytes", firstNonEmpty(obs.Screenshot.MimeType, "image/jpeg"), imgW, imgH, len(rawBytes))
	if decoded {
		fmt.Fprintf(&b, " | non_black=%.1f%% | avg_luma=%.1f/255", nonBlackPct, avgLuma)
	}
	b.WriteString("\n")
	if obs.ScreenshotRedacted {
		b.WriteString(redactedScreenshotNote + "\n")
	}
	writeVisibleTextSample(&b, obs.VisibleTexts)
	return b.String(), nil
}

func writeVisibleTextSample(b *strings.Builder, texts []string) {
	if len(texts) == 0 {
		return
	}
	preview := texts
	if len(preview) > 12 {
		preview = preview[:12]
	}
	fmt.Fprintf(b, "Visible texts (sample): %s\n", strings.Join(preview, " | "))
}

func analyzeScreenshotLuma(data []byte) (nonBlackPct float64, avgLuma float64, ok bool) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return 0, 0, false
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return 0, 0, false
	}
	stepX := max(1, w/64)
	stepY := max(1, h/64)
	var total, nonBlack int
	var lumaSum float64
	for y := bounds.Min.Y; y < bounds.Max.Y; y += stepY {
		for x := bounds.Min.X; x < bounds.Max.X; x += stepX {
			r, g, bl, _ := img.At(x, y).RGBA()
			r8, g8, b8 := float64(r>>8), float64(g>>8), float64(bl>>8)
			luma := 0.299*r8 + 0.587*g8 + 0.114*b8
			lumaSum += luma
			if luma > 8.0 {
				nonBlack++
			}
			total++
		}
	}
	if total == 0 {
		return 0, 0, false
	}
	return float64(nonBlack) * 100.0 / float64(total), lumaSum / float64(total), true
}

func pruneOldScreenshots(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= keep {
		return
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() > entries[j].Name()
	})
	for _, e := range entries[keep:] {
		if !e.IsDir() {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
