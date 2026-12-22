package main

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"strings"
	"time"
)

// This namespace cannot trigger recording, binding, sync, acknowledgements or model calls.
// A read before binding requires an explicit, unique device name. Never guess a target.
func (s *importer) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
	}
	invalid := &ext.Error{Code: "invalid", Message: "无效的状态查询。"}
	if jsonv2.Unmarshal(raw, &in) != nil || in.Contribution != "rayneo" || !s.statusEnabled {
		return nil, invalid
	}
	switch method {
	case "actions.list", "actions.describe", "actions.do":
		return s.pushAction(ctx, method, raw)
	case "inbox.collect":
		return s.inbox(time.Now()), nil
	case "inbox.settle":
		return wire.ConnectorSettled{}, nil
	case "status":
		if s.cfg.Gateway && !s.relayGranted && s.portal.kb && s.portal.client != nil {
			return map[string]any{"state": wire.ConnectorStateOk, "account": "官方智记 · 同步状态见扩展页"}, nil
		}
		state := wire.ConnectorStateOk
		if !s.relayGranted {
			state = wire.ConnectorStateNoPermission
		}
		return map[string]any{"state": state, "account": "雷鸟眼镜状态"}, nil
	case "tools.list":
		return map[string]any{"tools": []any{map[string]any{
			"name":        "rayneo_status",
			"description": "只读检查已授权的 Persona Next 手机与眼镜的连接、重试、音频解码进度。已绑定时省略 device，未绑定时须给出确切手机型号。不读取转写，不控制录音。",
			"input_schema": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
				"device": map[string]any{"type": "string", "maxLength": 64, "description": "未绑定时的精确手机型号"},
			}},
		}}}, nil
	case "tools.call":
		var args struct {
			Device string `json:"device"`
		}
		if in.Name != "rayneo_status" || len(in.Args) > 512 || (len(in.Args) > 0 && jsonv2.Unmarshal(in.Args, &args, jsonv2.RejectUnknownMembers(true)) != nil) || len(args.Device) > 64 || strings.TrimSpace(args.Device) != args.Device {
			return nil, invalid
		}
		return map[string]any{"text": s.probe(ctx, args.Device)}, nil
	default:
		return nil, invalid
	}
}

func (s *importer) probe(ctx context.Context, name string) string {
	if !s.relayGranted || s.host == nil {
		return "未授权设备状态查询。"
	}
	if !s.mu.TryLock() {
		return "同步正在进行，请稍后重试。"
	}
	defer s.mu.Unlock()
	key := s.selection()
	if key == "" && name == "" {
		return "尚未绑定，请指定完整手机型号。"
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	list, err := s.host.DeviceRelayDevices(ctx, wire.DeviceRelayDevicesParams{Channel: channel})
	if err != nil {
		return "查询手机连接失败。"
	}
	var id wire.DeviceRelayDeviceID
	for k, d := range eligible(list.Devices) {
		if (key != "" && key != k) || (name != "" && d.Name != name) {
			continue
		}
		if id != "" {
			return "有多台同名手机，请先在扩展中选择设备。"
		}
		id = d.DeviceID
	}
	if id == "" {
		return "未找到匹配的在线设备，请检查 Persona Next 配对和状态共享。"
	}
	status, ok := relay(ctx, s.host, id, request{Op: "status"})
	if !ok {
		return "手机在线，但未收到可用的眼镜状态。"
	}
	return healthNote(status)
}
