package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	jsonv2 "encoding/json/v2"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (s *importer) canPick() bool {
	return (s.cfg.Import && s.granted) || ((s.cfg.Push || s.cfg.Voice) && s.relayGranted)
}

var pushTool = wire.ConnectorTool{
	Name:        "rayneo_push",
	Description: "向绑定手机当前连接的眼镜发送一条非敏感短卡。仅用单行纯文本，不发送链接、验证码、隐私或转发手机通知。过期不补发，不重试。写出不表示镜片可见。",
	InputSchema: []byte(`{"type":"object","additionalProperties":false,"required":["title","body"],"properties":{
		"title":{"type":"string","minLength":1,"maxLength":24},
		"body":{"type":"string","minLength":1,"maxLength":96},
		"ttl_s":{"type":"integer","minimum":1,"maximum":30,"default":10,"description":"执行起算的发送有效期，无法指定镜片停留时长"}
	}}`),
}

type pushArgs struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	TTL   int    `json:"ttl_s"`
}

var pushUnsafe = regexp.MustCompile(`(?i)://|www\.|验证码|密码|口令|密钥|password|bearer |api[_ -]?key|[0-9]{6,}`)

func pushText(s string, limit int) bool {
	if s == "" || strings.TrimSpace(s) != s || utf8.RuneCountInString(s) > limit || pushUnsafe.MatchString(s) {
		return false
	}
	for _, c := range s {
		if !unicode.IsPrint(c) || strings.ContainsRune("<>\uFFFD", c) {
			return false
		}
	}
	return true
}

func (s *importer) pushEnabled() bool {
	return s.cfg.Push && s.relayGranted && s.statusEnabled
}

// Only a gated connector write may send. Describe is local and has no side effects.
func (s *importer) pushAction(ctx context.Context, method string, raw []byte) (any, error) {
	enabled := s.pushEnabled()
	if method == "actions.list" {
		var list wire.ConnectorTools
		if enabled {
			list.Tools = []wire.ConnectorTool{pushTool}
		}
		return list, nil
	}
	if !enabled || s.selection() == "" {
		return nil, &ext.Error{Code: "disabled", Message: "请允许短卡、检查中继权限并选择已配对的设备。"}
	}
	var call wire.ConnectorDoParams
	args := pushArgs{TTL: 10}
	if jsonv2.Unmarshal(raw, &call) != nil || call.Name != pushTool.Name ||
		len(call.Args) > 2048 || jsonv2.Unmarshal(call.Args, &args, jsonv2.RejectUnknownMembers(true)) != nil ||
		!pushText(args.Title, 24) || !pushText(args.Body, 96) || args.TTL < 1 || args.TTL > 30 ||
		(method == "actions.do" && (strings.TrimSpace(call.RequestID) == "" || len(call.RequestID) > 128)) {
		return nil, &ext.Error{Code: "invalid", Message: "短卡需要安全的单行标题和正文，有效期为 1 到 30 秒。"}
	}
	if method == "actions.describe" {
		return wire.ConnectorDescribeResult{Action: wire.ConnectorAction{Name: "发送雷鸟短卡", Visible: "执行时绑定的手机及其当前连接的眼镜，旁人可能看到。"},
			Summary: fmt.Sprintf("%s\n%s\n发送有效期 %d 秒", args.Title, args.Body, args.TTL)}, nil
	}
	return wire.ConnectorCallResult{Text: s.push(ctx, call.RequestID, args)}, nil
}

// Serialize against selection changes but leave the sync lock free. Retain
// digests only, including ambiguous sends. Never retry an uncertain write.
type pushWindow struct {
	mu   sync.Mutex
	last time.Time
	seen map[[32]byte]time.Time
}

func (w *pushWindow) reserve(now time.Time, id, content [32]byte) string {
	if w.seen == nil {
		w.seen = make(map[[32]byte]time.Time)
	}
	for k, expiry := range w.seen {
		if !now.Before(expiry) {
			delete(w.seen, k)
		}
	}
	if !w.seen[id].IsZero() || !w.seen[content].IsZero() {
		return "重复短卡，未发送。"
	}
	if now.Sub(w.last) < 10*time.Second {
		return "短卡限频，未发送。"
	}
	w.last = now
	w.seen[id] = now.Add(10 * time.Minute)
	w.seen[content] = now.Add(time.Minute)
	return ""
}

func (s *importer) push(ctx context.Context, requestID string, a pushArgs) string {
	if !s.pushes.mu.TryLock() {
		return "正在处理其他设备请求，短卡已丢弃。"
	}
	defer s.pushes.mu.Unlock()
	key := s.selection()
	if key == "" || s.host == nil || ctx.Err() != nil {
		return "未连接指定设备，未发送。"
	}
	now := time.Now()
	ttl := time.Duration(a.TTL) * time.Second
	end := now.Add(ttl)
	ctx, cancel := context.WithTimeout(ctx, min(ttl, 7*time.Second))
	defer cancel()
	list, err := s.host.DeviceRelayDevices(ctx, wire.DeviceRelayDevicesParams{Channel: channel})
	device, ok := eligible(list.Devices)[key]
	if err != nil || !ok || s.selection() != key {
		return "绑定的设备不可用，未发送。"
	}
	id := sha256.Sum256([]byte(requestID))
	payload, err := jsonv2.Marshal(map[string]any{
		"op": "push_card", "id": fmt.Sprintf("%x", id), "title": a.Title, "body": a.Body,
		"issued_ms": now.UnixMilli(), "expires_ms": end.UnixMilli(),
	})
	if err != nil || ctx.Err() != nil || !time.Now().Before(end) {
		return "短卡已过期或取消，未发送。"
	}
	if reason := s.pushes.reserve(time.Now(), id, sha256.Sum256([]byte(a.Title+"\x00"+a.Body))); reason != "" {
		return reason
	}
	p := wire.DeviceRelayCallParams{DeviceID: device.DeviceID, Channel: channel, CallID: wire.DeviceRelayCallID(rand.Text()), TimeoutMs: 5000, Payload: payload}
	r, err := s.host.DeviceRelayCall(ctx, p)
	const unknown = "未获可靠的短卡写出结果，镜片可见性未验证。请勿重试。"
	if err != nil || r.DeviceID != p.DeviceID || r.Channel != p.Channel || r.CallID != p.CallID {
		return unknown
	}
	if !r.Ok && r.Error != nil && len(r.Result) == 0 {
		switch r.Error.Code {
		case "disabled":
			return "手机未授权短卡。"
		case "quiet":
			return "手机短卡免打扰中，已丢弃。"
		case "duplicate":
			return "手机已丢弃重复短卡。"
		case "rate_limited":
			return "手机短卡限频，已丢弃。"
		case "expired":
			return "手机已丢弃过期短卡。"
		case "no_link":
			return "眼镜未连接，短卡已丢弃。"
		case "busy":
			return "设备忙，短卡已丢弃。"
		case "write_failed":
			return "手机报告蓝牙写出异常，镜片可见性未验证。请勿重试。"
		case "invalid_request":
			return "手机拒绝了短卡格式或内容。"
		case "cancelled":
			return "手机已取消短卡请求。"
		}
	}
	var result struct {
		Stage   string `json:"stage"`
		Visible string `json:"visible"`
	}
	if !r.Ok || r.Error != nil || len(r.Result) > 256 || jsonv2.Unmarshal(r.Result, &result, jsonv2.RejectUnknownMembers(true)) != nil || result.Visible != "unverified" {
		return unknown
	}
	switch result.Stage {
	case "queued":
		return "手机已排队，蓝牙写出未确认，镜片可见性未验证。请勿重试。"
	case "written":
		return "手机已通过蓝牙写出短卡，镜片可见性未验证。"
	}
	return unknown
}
