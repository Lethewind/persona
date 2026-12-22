package main

import (
	"encoding/json"
	"github.com/nwverse/persona/sdk/go/wire"
	"strings"
	"testing"
)

func TestSpeakerTagsNegotiatedAndScoped(t *testing.T) {
	a := exampleRecord()
	a.Speaker = "self"
	a.Session = "0123abcd"
	b := a
	b.ID = "b1b2c3d4-1111-4222-8333-444455556666"
	b.At++
	b.Session = "feed1234"
	b.Speaker = "A"
	s, h := fixture(t, a, b)
	s.cfg.Summarize = true
	s.models = true
	h.changeReply = func(r *wire.DeviceRelayCallResult) {
		if len(h.trace) == 2 {
			r.Result = []byte(`{"transcript_sync":true,"speaker_tags":true}`)
		}
	}
	h.model = func(p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		var entries []map[string]any
		raw := p.Messages[0].Content
		if json.Unmarshal([]byte(raw), &entries) != nil || len(entries) != 2 || entries[0]["说话人估计"] != "疑似本人" || entries[1]["说话人估计"] != "匿名说话人 A" || entries[0]["录音编号"] == entries[1]["录音编号"] || strings.Contains(raw, a.Session) || strings.Contains(raw, b.Session) {
			t.Fatal("incorrect speaker scope")
		}
		return wire.ModelCompleteResult{Text: "synthetic", StopReason: "end_turn"}, nil
	}
	result, err := s.run(t.Context(), h, false)
	if err != nil || result.count != 2 || len(h.docs) != 3 || !strings.Contains(h.trace[2], `"speaker_tags":true`) {
		t.Fatal(result, err, h.trace)
	}
	d := document(s.cfg.Device, a)
	if !d.Sensitive || !strings.Contains(d.Body, "疑似本人") || strings.Contains(d.Title, a.Session) {
		t.Fatal("unsafe doc")
	}
}
func TestRejectForgedSpeakerFields(t *testing.T) {
	r := exampleRecord()
	for _, pair := range [][2]string{{"self", ""}, {"", "00001111"}, {"forged", "00001111"}, {"self", "invalid!"}, {"A\n", "00001111"}} {
		r.Speaker, r.Session = pair[0], pair[1]
		if _, ok := parseBatch(encode(map[string]any{"records": []record{r}})); ok {
			t.Fatal(pair)
		}
	}
}
