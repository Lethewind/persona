package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHealthReportsOnlyPublicCounters(t *testing.T) {
	for raw, want := range map[string]string{
		`{}`:                  "未能确认",
		`{"connected":false}`: "眼镜未连接",
		`{"connected":false,"stop_unconfirmed":true}`:                                    "停止尚未确认",
		`{"connected":true,"recording":true}`:                                            "音频状态未知",
		`{"connected":true,"recording":true,"voice_rounds":0}`:                           "等待语音触发",
		`{"connected":true,"recording":true,"voice_rounds":2}`:                           "尚未收到音频",
		`{"connected":true,"recording":true,"audio_received":true}`:                      "等待解码",
		`{"connected":true,"recording":true,"audio_received":true,"audio_decoded":true}`: "成功解码",
		`{"connected":true,"uptime_s":-1}`:                                               "未能确认",
		`{"connected":true,"connected":false}`:                                           "未能确认",
	} {
		if got := healthNote([]byte(raw)); !strings.Contains(got, want) {
			t.Fatal(raw, got)
		}
	}
	s, h := fixture(t)
	h.changeReply = func(r *wire.DeviceRelayCallResult) {
		r.Result = []byte(`{"connected":true,"uptime_s":325,"status_replies":35,"retry_total":1,"message":"private"}`)
	}
	result, err := s.run(t.Context(), h, true)
	if err != nil || result.note != "眼镜已连接 5 分 25 秒，累计回执 35 次，重试 1 次。" || !slices.Equal(h.trace, []string{"devices", `{"op":"status"}`}) {
		t.Fatal(err, result.note, h.trace)
	}
}

func TestVoiceCountersAreOptionalAndRedacted(t *testing.T) {
	const prefix = `{"connected":true,"uptime_s":75,"status_replies":5,"retry_total":0,"message":"private",`
	for suffix, want := range map[string]string{
		`"qa_enabled":true,"qa_background":true,"qa_wakes":2,"qa_accepted":1,"qa_audio":0}`:   "问答允许后台。本次连接收到唤醒 2 次，接听 1 轮，收到音频 0 轮。",
		`"qa_enabled":false,"qa_background":false,"qa_wakes":4,"qa_accepted":2,"qa_audio":2}`: "问答关闭。",
		`"qa_enabled":true,"qa_background":false,"qa_wakes":1,"qa_accepted":2,"qa_audio":2}`:  "问答仅本页。",
		`"qa_enabled":true,"qa_background":false,"qa_wakes":1,"qa_accepted":0,"qa_audio":1}`:  "",
		`"qa_enabled":true}`: "",
		`"recording":true,"qa_enabled":true,"qa_background":true,"qa_wakes":2,"qa_accepted":1,"qa_audio":0}`: "",
	} {
		got := healthNote([]byte(prefix + suffix))
		if strings.Contains(got, "private") || !strings.Contains(got, want) || (want == "" && strings.Contains(got, "问答")) {
			t.Fatal(got)
		}
	}
}

func TestHandoffStatusWithVoiceCounters(t *testing.T) {
	for fields, want := range map[string]string{
		`"notes_handoff":0,"recording":true,"voice_rounds":0`: "智记已开启",
		`"notes_handoff":1`: "正在暂停",
		`"notes_handoff":2`: "已为问答暂停",
		`"notes_handoff":3`: "正在恢复",
	} {
		got := healthNote([]byte(`{"connected":true,"qa_enabled":true,"qa_background":true,"qa_wakes":3,"qa_accepted":2,"qa_audio":1,` + fields + `}`))
		if !strings.Contains(got, want) || !strings.Contains(got, "收到唤醒 3 次") {
			t.Fatal(got)
		}
	}
	for _, raw := range []string{
		`{"connected":true,"notes_handoff":2,"recording":true}`,
		`{"connected":true,"notes_handoff":7}`,
	} {
		if got := healthNote([]byte(raw)); !strings.Contains(got, "未能确认") {
			t.Fatal(got)
		}
	}
}
