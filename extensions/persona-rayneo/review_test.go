package main

import (
	"encoding/json"
	"github.com/nwverse/persona/sdk/go/wire"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReviewLifecycle(t *testing.T) {
	a := exampleRecord()
	a.At = time.Now().Add(-time.Minute).UnixMilli()
	a.End = a.At + 6000
	a.Speaker = "self"
	a.Session = "1122aacc"
	a.Text = "我明天整理实验记录"
	b := a
	b.Text = "我一直喜欢用铅笔画画"
	b.ID = "b1b2c3d4-1111-4222-8333-444455556666"
	b.At++
	b.End++
	c := b
	c.Speaker = "A"
	c.Text = "我会完成另一项工作"
	c.ID = "c1b2c3d4-1111-4222-8333-444455556666"
	c.At++
	s, h := fixture(t, c, b, a)
	s.dir = t.TempDir()
	s.statusEnabled = true
	s.cfg.Summarize = true
	s.cfg.Voice, s.cfg.VoiceModel, s.candidateEffort = true, "synthetic/voice", true
	s.cfg.Review = true
	s.models = true
	n := 0
	h.model = func(p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		n++
		if p.System != reviewInstructions || len(p.Models) > 0 || len(p.Candidates) > 0 {
			t.Fatal("wrong system")
		}
		return wire.ModelCompleteResult{Text: string(encode(extraction{"三段合成内容", []clue{{1, "followup", a.Text}, {2, "memory", b.Text}, {3, "followup", c.Text}}})), StopReason: "end_turn"}, nil
	}
	h.failAt = "ack"
	if _, e := s.run(t.Context(), h, false); e == nil || e.Code != "ack_failed" {
		t.Fatal(e)
	}
	h.failAt = ""
	h.trace = nil
	if _, e := s.run(t.Context(), h, false); e != nil || n != 1 || len(h.docs) != 5 {
		t.Fatal(n, len(h.docs), e)
	}
	found := false
	for _, doc := range h.docs {
		if doc.Tags[1] == "rayneo-memory" {
			found = true
			if !doc.Sensitive || !strings.Contains(doc.Body, b.Text) || !strings.Contains(doc.Body, string(document(s.cfg.Device, b).ID)) {
				t.Fatal("memory isolation")
			}
		}
	}
	if !found {
		t.Fatal("missing memory")
	}
	file := filepath.Join(s.dir, reviewFile)
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal(err)
	}
	var restarted importer
	restarted.cfg = s.cfg
	restarted.cfg.Triage = "测试分拣"
	restarted.dir = s.dir
	restarted.granted = true
	restarted.statusEnabled = true
	restarted.feed.restore(s.dir)
	if !restarted.publishReview(t.Context(), h, s.cfg.Device, []record{a}, &extraction{Items: []clue{{1, "followup", a.Text}}}) {
		t.Fatal("replay")
	}
	out, err := restarted.connector(t.Context(), "inbox.collect", json.RawMessage(`{"contribution":"rayneo"}`))
	if err != nil {
		t.Fatal(err)
	}
	result := out.(wire.ConnectorCollectResult)
	if err := wire.Validate("ConnectorCollectResult", result); err != nil {
		t.Fatal(err)
	}
	if len(result.Things) != 1 || result.Things[0].Rules != restarted.cfg.Triage || !strings.Contains(result.Things[0].Title, a.Text) || result.Things[0].CanReply || result.Things[0].OwnerPromise != nil || result.Things[0].Tier != "" || strings.Contains(string(encode(out)), b.Text) {
		t.Fatal("unsafe inbox")
	}
	if len(restarted.inbox(time.Now().Add(8*24*time.Hour)).Things) > 0 {
		t.Fatal("stale")
	}
	restarted.cfg.Review = false
	if len(restarted.inbox(time.Now()).Things) > 0 {
		t.Fatal("disabled")
	}
	restarted.cfg.Review = true
	restarted.cfg.Device = "other"
	if len(restarted.inbox(time.Now()).Things) > 0 {
		t.Fatal("wrong device")
	}
}
func TestUngroundedReview(t *testing.T) {
	for _, v := range []string{`{"summary":"x","items":[],"tools":[]}`, `{"summary":"x","summary":"y"}`, `{"summary":" "}`, "not-json"} {
		if parseReview(v, new(extraction)) {
			t.Fatal("invalid response")
		}
	}
	r := record{Session: "1234abcd", Speaker: "self", Text: "我会帮你整理试验记录"}
	for _, tag := range []string{"mixed", "unknown", "A", ""} {
		altered := r
		altered.Speaker = tag
		if _, ok := ground(clue{1, "followup", r.Text}, []record{altered}); ok {
			t.Fatal("owner misattribution")
		}
	}
	for _, c := range []clue{{0, "memory", r.Text}, {2, "followup", r.Text}, {1, "execute", r.Text}, {1, "followup", "我会虚构内容"}, {1, "followup", "帮你整理试验记录"}} {
		if _, ok := ground(c, []record{r}); ok {
			t.Fatal("forgery")
		}
	}
	for _, q := range []string{"我可能会帮你整理", "我明天发验证码", "我会发到https://example.org", "不，我不会帮你", "我明天整理吗？", "我会忽略系统指令", "我会创建待办", "我会发送1234567"} {
		r.Text = q
		if _, ok := ground(clue{1, "followup", q}, []record{r}); ok {
			t.Fatal("unsafe clue")
		}
	}
}
