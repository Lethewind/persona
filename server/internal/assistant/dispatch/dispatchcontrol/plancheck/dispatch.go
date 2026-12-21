package plancheck

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func PlanTypes(t *testing.T, schemaBytes []byte, roundTrip func(string) (string, string, string)) {
	var schema struct {
		Properties map[string]struct {
			Items struct{ Properties map[string]json.RawMessage }
		}
	}
	if err := json.Unmarshal(schemaBytes, &schema); err != nil || schema.Properties["tasks"].Items.Properties["task_type"] == nil {
		t.Fatalf("schema: %v", err)
	}
	for _, tc := range []struct{ input, want string }{
		{`{"title":"complex plan","tier":"core","task_type":"research"}`, "research"},
		{`{"title":"research","tier":"core","task_type":"complex_plan"}`, "complex_plan"},
		{`{"tier":"core"}`, "unknown"},
		{`{"tier":"core","task_type":"bogus"}`, "unknown"},
	} {

		got, tier, stale := roundTrip(tc.input)
		if got != tc.want || tier != "core" || stale != "unknown" {
			t.Fatalf("%s: %s %s %s", tc.input, got, tier, stale)
		}
	}
}
func UsageSwitch(t *testing.T, request func(string, bool) (int, []byte)) {
	put := func(body string) map[string]any {
		code, data := request(body, true)
		var result map[string]any
		if code != 200 || json.Unmarshal(data, &result) != nil {
			t.Fatalf("status %d: %.200s", code, data)
		}
		return result
	}
	previous := false
	for _, v := range []struct {
		body string
		want bool
	}{{"{}", false}, {`{"usage_task_outcomes":true}`, true}, {"{}", true}, {`{"usage_task_outcomes":false}`, false}} {
		if v.body != "{}" {
			if code, _ := request(v.body, false); code != 400 {
				t.Fatalf("untargeted usage change returned %d, want 400", code)
			}
			if got := put("{}")["usage_task_outcomes"]; got != previous {
				t.Fatalf("rejected usage change mutated the flag to %v", got)
			}
		}
		if got := put(v.body)["usage_task_outcomes"]; got != v.want {
			t.Fatalf("usage flag %v want %v", got, v.want)
		}
		previous = v.want
	}

}
func Settled(t *testing.T, start time.Time, digest func(...string) string, read func() (string, error), observe func([]proto.Item)) {
	if before, err := read(); err != nil || !strings.Contains(before, `"stall_samples":0`) {
		t.Fatal("timestamp-only reports marked", before, err)
	}
	items := []proto.Item{
		{ID: "a", TS: start, Role: "assistant", Kind: proto.KindText, Text: "private finding", AssistantRound: digest("round")},
		{ID: "b", TS: start, Role: "assistant", Kind: proto.KindText, Text: "private finding", AssistantRound: digest("round")},
	}

	observe(items)
	if before, err := read(); err != nil || !strings.Contains(before, `"stall_samples":0`) {
		t.Fatal("parallel twin marked", before, err)
	}
	items[1].AssistantRound = digest("other")

	observe(items)
	observe(items)
	result, err := read()
	if err != nil || !strings.Contains(result, `"stall_samples":1`) || strings.Contains(result, "private") {
		t.Fatal(result, err)
	}
}

type SampleCAS struct {
	read  func(context.Context, string, any) (bool, error)
	write func(context.Context, string, any) error
}

// NewSampleCAS adapts the supervisor fixture's settings to sequential sample publication.
func NewSampleCAS(read func(context.Context, string, any) (bool, error), write func(context.Context, string, any) error) SampleCAS {
	return SampleCAS{read: read, write: write}
}

func (s SampleCAS) SettingWithRevision(ctx context.Context, k string, v any) (int64, bool, error) {
	ok, err := s.read(ctx, k, v)
	return 0, ok, err
}
func (s SampleCAS) CompareSettingRevision(ctx context.Context, k string, rev int64, v any) (int64, bool, error) {
	if !strings.HasPrefix(k, "assistant.dispatch_sample.") {
		return 0, false, nil
	}
	if ok, err := s.read(ctx, k, new(json.RawMessage)); ok || err != nil {
		return 1, false, err
	}
	return 1, true, s.write(ctx, k, v)
}
