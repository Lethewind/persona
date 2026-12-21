package scriptnotify

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func identityFit(in extwire.NotifyRequest, _ string) string { return in.Body }

func TestDecodeScriptLocalizesDeadLetterByTargetLanguage(t *testing.T) {
	raw := json.RawMessage(`{
		"title":"A worker report never reached its supervisor",
		"body":"English fallback body",
		"level":"active",
		"silent":true,
		"push_level":"P2",
		"dead_letter":{"class":"other","todo_id":"todo_1","report_id":"rep_1"}
	}`)
	in, loc, err := DecodeScript(raw, "box1", "Studio", identityFit)
	if err != nil {
		t.Fatal(err)
	}
	if loc == nil {
		t.Fatal("expected localizer for valid dead_letter template")
	}
	if in.PushLevel != "P2" || !in.Silent || in.Level != extwire.LevelActive {
		t.Fatalf("unexpected urgency metadata: %+v", in)
	}

	zh := RenderFor(in, "Studio", i18n.ZhHans, loc, identityFit)
	if zh.Title != "一个 Agent 报告未能送达主管" || !strings.Contains(zh.Body, "todo_1") || !strings.Contains(zh.Body, "rep_1") {
		t.Fatalf("zh-Hans render mismatch: %+v", zh)
	}
	ja := RenderFor(in, "Studio", i18n.Ja, loc, identityFit)
	if ja.Title != "ワーカーのレポートが監督者に届きませんでした" {
		t.Fatalf("ja render mismatch: %+v", ja)
	}
	en := RenderFor(in, "Studio", i18n.En, loc, identityFit)
	if en.Title != "A worker report never reached its supervisor" {
		t.Fatalf("en render mismatch: %+v", en)
	}
}

func TestDecodeScriptTimeSensitivePreservesWarningPrefix(t *testing.T) {
	raw := json.RawMessage(`{
		"title":"⚠️ A worker report never reached its supervisor",
		"body":"English fallback body",
		"level":"time-sensitive",
		"push_level":"P1",
		"dead_letter":{"class":"delivery_pr","todo_id":"todo_2","report_id":"rep_2"}
	}`)
	in, loc, err := DecodeScript(raw, "box1", "Studio", identityFit)
	if err != nil {
		t.Fatal(err)
	}
	if got := RenderFor(in, "Studio", i18n.ZhHans, loc, identityFit).Title; got != "⚠️ 一个 Agent 报告未能送达主管" {
		t.Fatalf("zh time-sensitive title = %q", got)
	}
	if got := RenderFor(in, "Studio", i18n.Ja, loc, identityFit).Title; got != "⚠️ ワーカーのレポートが監督者に届きませんでした" {
		t.Fatalf("ja time-sensitive title = %q", got)
	}
	if got := RenderFor(in, "Studio", i18n.En, loc, identityFit).Title; got != "⚠️ A worker report never reached its supervisor" {
		t.Fatalf("en time-sensitive title = %q", got)
	}
}

func TestDecodeScriptFallbackOnLegacyAndInvalidDeadLetter(t *testing.T) {
	for _, raw := range []string{
		`{"title":"Legacy title","body":"Legacy body","level":"active"}`,
		`{"title":"Invalid class title","body":"Fallback body","level":"active","dead_letter":{"class":"unknown"}}`,
		`{"title":"Bad id title","body":"Fallback body","level":"active","dead_letter":{"class":"other","todo_id":"bad id"}}`,
	} {
		in, loc, err := DecodeScript(json.RawMessage(raw), "box1", "Studio", identityFit)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if loc != nil {
			t.Fatalf("%s: expected nil localizer fallback", raw)
		}
		if !strings.Contains(in.Title, "title") || !strings.Contains(strings.ToLower(in.Body), "body") {
			t.Fatalf("%s: fallback altered: %+v", raw, in)
		}
	}
}

func TestFitBodyAndCutRunes(t *testing.T) {
	payload := func(in extwire.NotifyRequest, machine, _ string) map[string]any {
		return map[string]any{"title": in.Title, "body": in.Body, "machine": machine}
	}
	in := extwire.NotifyRequest{Title: "t", Body: strings.Repeat("字", 2000)}
	got := FitBody(in, "Studio", 300, payload)
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("expected truncated body ending with ellipsis, got len=%d", len(got))
	}
	if b, _ := json.Marshal(payload(extwire.NotifyRequest{Title: "t", Body: got}, "Studio", "")); len(b) > 300 {
		t.Fatalf("fitted payload exceeds budget: %d bytes", len(b))
	}
	if CutRunes("hello", 5) != "hello" || CutRunes("hello world", 6) != "hello…" {
		t.Fatal("CutRunes mismatch")
	}
}
