package main

import (
	"github.com/nwverse/persona/sdk/go/wire"
	"slices"
	"strings"
	"testing"
)

func TestAssistantReadsHealthWithoutBindingOrReadingText(t *testing.T) {
	s, h := fixture(t, exampleRecord())
	s.host = h
	s.relayGranted = true
	s.statusEnabled = true
	s.cfg = config{}
	h.devices[1].Name = "Target"
	h.changeReply = func(r *wire.DeviceRelayCallResult) {
		r.Result = []byte(`{"connected":true,"transcript_sync":false,"private":"private"}`)
	}
	if !strings.Contains(s.probe(t.Context(), ""), "指定") || len(h.trace) > 0 {
		t.Fatal(h.trace)
	}
	for _, args := range []string{`{"op":"pull"}`, `{"name":"record"}`, `{"device":"Target","device":"Target"}`} {
		if _, err := s.connector(t.Context(), "tools.call", []byte(`{"contribution":"rayneo","name":"rayneo_status","args":`+args+`}`)); err == nil {
			t.Fatal("unexpected arguments")
		}
	}
	if len(h.trace) > 0 {
		t.Fatal(h.trace)
	}
	if s.probe(t.Context(), "Target") != "手机在线，眼镜已连接。" || !slices.Equal(h.trace, []string{"devices", `{"op":"status"}`}) || s.selection() != "" {
		t.Fatal(h.trace)
	}
	h.trace = nil
	h.devices[0].Name = "Target"
	if !strings.Contains(s.probe(t.Context(), "Target"), "同名") || len(h.trace) != 1 {
		t.Fatal(h.trace)
	}
	s.cfg = config{Device: "test-device", Import: true, Periodic: true, Summarize: true}
	h.trace = nil
	res, err := s.run(t.Context(), h, false)
	if err != nil || !strings.Contains(res.note, "未读取") || !slices.Equal(h.trace, []string{"devices", `{"op":"status"}`}) {
		t.Fatal(err, h.trace)
	}
	s.relayGranted = false
	h.trace = nil
	if !strings.Contains(s.probe(t.Context(), ""), "未授权") || len(h.trace) > 0 {
		t.Fatal(h.trace)
	}
}
