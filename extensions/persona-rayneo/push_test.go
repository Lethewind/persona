package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type pushHub struct {
	*testHub
	answer func(*wire.DeviceRelayCallResult)
}

func (h *pushHub) DeviceRelayCall(ctx context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
	if ctx.Err() != nil || p.Channel != "wearable" || p.DeviceID != "test-device" || p.TimeoutMs != 5000 || p.CallID == "" {
		h.t.Fatal("bad target")
	}
	if err := wire.Validate("DeviceRelayCallParams", p); err != nil {
		h.t.Fatal(err)
	}
	h.trace = append(h.trace, string(p.Payload))
	res := wire.DeviceRelayCallResult{DeviceID: p.DeviceID, Channel: p.Channel, CallID: p.CallID, Ok: true,
		Result: []byte(`{"stage":"written","visible":"unverified"}`)}
	if h.answer != nil {
		h.answer(&res)
	}
	return res, nil
}

func pushFixture(t *testing.T) (*importer, *pushHub) {
	s, base := fixture(t)
	h := &pushHub{testHub: base}
	s.granted = false
	s.cfg.Import = false
	s.cfg.Push = true
	s.host = h
	s.relayGranted = true
	s.statusEnabled = true
	return s, h
}

const pushCall = `{"contribution":"rayneo","name":"rayneo_push","request_id":"synthetic-id","args":{"title":"休息提示","body":"抬头看看蓝色风车。","ttl_s":12}}`

func TestPushGatedActionToSelectedPhone(t *testing.T) {
	s, h := pushFixture(t)
	for method, kind := range map[string]string{"actions.list": "ConnectorTools", "actions.describe": "ConnectorDescribeResult"} {
		res, err := s.connector(t.Context(), method, []byte(pushCall))
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.ValidateJSON(kind, encode(res)); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(encode(res)), map[string]string{"actions.list": "rayneo_push", "actions.describe": "蓝色风车"}[method]) {
			t.Fatal(res)
		}
	}
	if _, err := s.connector(t.Context(), "tools.call", []byte(pushCall)); err == nil || len(h.trace) != 0 {
		t.Fatal("read or preview sent card")
	}
	res, err := s.connector(t.Context(), "actions.do", []byte(pushCall))
	if err != nil || len(h.trace) != 2 || h.trace[0] != "devices" || !strings.Contains(res.(wire.ConnectorCallResult).Text, "镜片可见性未验证") {
		t.Fatal(res, err, h.trace)
	}
	var p map[string]any
	if json.Unmarshal([]byte(h.trace[1]), &p) != nil || len(p) != 6 || p["op"] != "push_card" || p["title"] != "休息提示" || p["body"] != "抬头看看蓝色风车。" || len(p["id"].(string)) != 64 || p["expires_ms"].(float64)-p["issued_ms"].(float64) != 12000 {
		t.Fatal(p)
	}
	if path := os.Getenv("PUSH_FIXTURE"); path != "" {
		if err := os.WriteFile(path, []byte(h.trace[1]), 0600); err != nil {
			t.Fatal(err)
		}
		t.Log("exported synthetic wearable v1 push_card payload for JVM")
	}
	for _, args := range []string{pushCall, strings.Replace(pushCall, "synthetic-id", "id-2", 1), strings.ReplaceAll(pushCall, "蓝色", "黄色")} {
		res, err = s.connector(t.Context(), "actions.do", []byte(args))
		if err != nil || !strings.Contains(res.(wire.ConnectorCallResult).Text, "重复") {
			t.Fatal(res, err)
		}
	}
	if strings.Count(strings.Join(h.trace, " "), "push_card") != 1 {
		t.Fatal(h.trace)
	}
}

func TestPushDisabledInvalidOfflineAndCancelled(t *testing.T) {
	for _, alter := range []func(*importer){func(s *importer) { s.cfg.Push = false }, func(s *importer) { s.statusEnabled = false }, func(s *importer) { s.relayGranted = false }, func(s *importer) { s.cfg.Device = "" }} {
		s, h := pushFixture(t)
		alter(s)
		if _, err := s.connector(t.Context(), "actions.do", []byte(pushCall)); err == nil || len(h.trace) > 0 {
			t.Fatal(h.trace)
		}
	}
	s, h := pushFixture(t)
	for _, raw := range []string{`"ttl_s":0`, `"ttl_s":null`, `"ttl_s":31`, `"ttl_s":1.5`, `"device":"other"`, `"title":"duplicate"`, `"op":"pull"`} {
		if _, err := s.connector(t.Context(), "actions.do", []byte(strings.Replace(pushCall, `"ttl_s":12`, raw, 1))); err == nil {
			t.Fatal(raw)
		}
	}
	for _, bad := range []string{"", "\u202E恶意", "测试\n", "<a>", "https://example.invalid", "验证码", "123456", strings.Repeat("字", 25)} {
		if _, err := s.connector(t.Context(), "actions.do", []byte(strings.Replace(pushCall, `"休息提示"`, string(encode(bad)), 1))); err == nil {
			t.Fatal(bad)
		}
	}
	if len(h.trace) != 0 {
		t.Fatal(h.trace)
	}
	ctx, cancel := context.WithCancel(t.Context())
	h.onDiscover = cancel
	defer cancel()
	_, _ = s.connector(ctx, "actions.do", []byte(pushCall))
	h.devices = append(h.devices, h.devices[1])
	_, _ = s.connector(t.Context(), "actions.do", []byte(pushCall))
	h.devices = h.devices[:1]
	_, _ = s.connector(t.Context(), "actions.do", []byte(pushCall))
	if strings.Join(h.trace, "/") != "devices/devices/devices" {
		t.Fatal(h.trace)
	}
}

func TestPushReplyCorrelationAndNoEcho(t *testing.T) {
	for _, tc := range []struct {
		want   string
		change func(*wire.DeviceRelayCallResult)
	}{
		{"排队", func(r *wire.DeviceRelayCallResult) { r.Result = []byte(`{"stage":"queued","visible":"unverified"}`) }},
		{"免打扰", func(r *wire.DeviceRelayCallResult) {
			r.Ok = false
			r.Result = nil
			r.Error = &wire.DeviceRelayError{Code: "quiet", Message: "secret"}
		}},
		{"未获", func(r *wire.DeviceRelayCallResult) { r.DeviceID = "other" }},
		{"未获", func(r *wire.DeviceRelayCallResult) { r.Channel = "other" }},
		{"未获", func(r *wire.DeviceRelayCallResult) { r.CallID = "other" }},
		{"未获", func(r *wire.DeviceRelayCallResult) { r.Result = []byte(`{"stage":"written","visible":"confirmed"}`) }},
		{"未获", func(r *wire.DeviceRelayCallResult) {
			r.Result = []byte(`{"stage":"written","visible":"unverified","secret":true}`)
		}},
	} {
		s, h := pushFixture(t)
		h.answer = tc.change
		res, err := s.connector(t.Context(), "actions.do", []byte(pushCall))
		if err != nil || !strings.Contains(res.(wire.ConnectorCallResult).Text, tc.want) || strings.Contains(string(encode(res)), "secret") || len(h.trace) != 2 {
			t.Fatal(res, err)
		}
	}
}

func TestPushLeavesSyncAvailableButFreezesSelection(t *testing.T) {
	s, h := pushFixture(t)
	s.cfg.Import = true
	s.granted = true
	h.answer = func(_ *wire.DeviceRelayCallResult) {
		if s.pick(t.Context(), h, "clear").Toast == "" {
			t.Fatal("binding changed during push")
		}
		if _, err := s.run(t.Context(), h.testHub, true); err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.connector(t.Context(), "actions.do", []byte(strings.Replace(pushCall, `,"ttl_s":12`, "", 1)))
	if err != nil || len(h.trace) != 4 || h.trace[3] != `{"op":"status"}` {
		t.Fatal(h.trace, err)
	}
	var p map[string]any
	if json.Unmarshal([]byte(h.trace[1]), &p) != nil || p["expires_ms"].(float64)-p["issued_ms"].(float64) != 10000 {
		t.Fatal("default TTL")
	}
}

func TestPushPickerWithoutImportAndRateWindow(t *testing.T) {
	s, h := pushFixture(t)
	s.cfg.Device = ""
	s.dir = t.TempDir()
	h.devices[1].Name = "Synthetic wearable"
	token := openPicker(t, s, h.testHub)
	if result := s.pick(t.Context(), h, token); result.View == nil || s.selection() != deviceKey("test-device") || s.readiness().Code != "disabled" {
		t.Fatal(result)
	}
	var w pushWindow
	start := time.Now()
	for i, tc := range []struct {
		sec  int
		want string
	}{{0, ""}, {9, "限频"}, {10, "重复"}, {60, ""}} {
		if reason := w.reserve(start.Add(time.Duration(tc.sec)*time.Second), [32]byte{byte(i + 1)}, [32]byte{byte(i%2 + 10)}); (tc.want == "" && reason != "") || !strings.Contains(reason, tc.want) {
			t.Fatal(tc, reason)
		}
	}
}
