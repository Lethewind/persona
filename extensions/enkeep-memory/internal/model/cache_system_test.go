package model

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSupportsCacheSystemCapability(t *testing.T) {
	if SupportsCacheSystem(nil) || SupportsCacheSystem([]string{"other", "model_complete", "model_candidate_effort"}) {
		t.Fatal("unrelated capabilities must not enable system caching")
	}
	if !SupportsCacheSystem([]string{"other", capabilityModelCacheSystem}) {
		t.Fatal("advertised cache capability not recognized")
	}
	if !(Hub{SupportsCacheSystem: true}).CacheSystemSupported() {
		t.Fatal("hub capability method disagrees with its field")
	}
	if !ModelSupportsCacheSystem(&Metered{Model: Hub{SupportsCacheSystem: true}}) {
		t.Fatal("metered wrapper must expose the transport capability")
	}
	if ModelSupportsCacheSystem(&Metered{Model: Hub{}}) {
		t.Fatal("a transport without the capability must stay unsupported")
	}
}

func TestCacheSystemWireNegotiation(t *testing.T) {
	tests := []struct {
		name      string
		capable   bool
		requested bool
		wantKey   bool
	}{
		{name: "old hub never receives field", capable: false, requested: true, wantKey: false},
		{name: "capable hub honors opt in", capable: true, requested: true, wantKey: true},
		{name: "capable hub omits opt out", capable: true, requested: false, wantKey: false},
		{name: "default request stays off", capable: false, requested: false, wantKey: false},
	}
	for _, chained := range []bool{false, true} {
		for _, tc := range tests {
			name := tc.name
			if chained {
				name = "chained/" + name
			} else {
				name = "legacy/" + name
			}
			t.Run(name, func(t *testing.T) {
				var got any
				h := Hub{SupportsCacheSystem: tc.capable, call: func(_ context.Context, params, _ any) error {
					got = params
					return nil
				}}
				r := Request{Step: "daily", User: "synthetic input", CacheSystem: tc.requested}
				var err error
				if chained {
					_, err = h.chained(context.Background(), r, []string{"synthetic-model"})
				} else {
					_, err = h.legacy(context.Background(), r)
				}
				if err != nil {
					t.Fatal(err)
				}
				b, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				has := strings.Contains(string(b), `"cache_system":true`)
				if has != tc.wantKey {
					t.Fatalf("cache_system presence = %v, want %v: %s", has, tc.wantKey, b)
				}
				if !tc.wantKey && strings.Contains(string(b), "cache_system") {
					t.Fatalf("disabled cache field must be omitted entirely: %s", b)
				}
			})
		}
	}
}

func TestChainedCandidatesAndCacheSystemCompose(t *testing.T) {
	var got chainParams
	h := Hub{SupportsCandidateEffort: true, SupportsCacheSystem: true, call: func(_ context.Context, params, _ any) error {
		got = params.(chainParams)
		return nil
	}}
	_, err := h.chained(context.Background(), Request{Step: "daily", Effort: "low", CacheSystem: true},
		[]string{"synthetic-fast", "synthetic-deep"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Models != nil || len(got.Candidates) != 2 {
		t.Fatalf("candidate form = models %v, candidates %#v", got.Models, got.Candidates)
	}
	if !got.CacheSystem {
		t.Fatal("cache_system was dropped from the candidates request")
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if !strings.Contains(text, `"candidates":[`) || !strings.Contains(text, `"cache_system":true`) {
		t.Fatalf("combined request missing candidates or cache_system: %s", text)
	}
}

func TestCacheUsageResponseFields(t *testing.T) {
	out := wire.ModelCompleteResult{Model: "synthetic", Usage: wire.ModelUsage{
		InputTokens: 10, CacheReadInputTokens: 20, CacheCreationInputTokens: 5, OutputTokens: 7,
	}}
	resp := response(Request{}, out)
	if resp.InTokens != 35 || resp.OutTokens != 7 {
		t.Fatalf("totals = %d in / %d out, want 35 / 7", resp.InTokens, resp.OutTokens)
	}
	if resp.CacheReadTokens != 20 || resp.CacheWriteTokens != 5 {
		t.Fatalf("cache tokens = %d read / %d write, want 20 / 5", resp.CacheReadTokens, resp.CacheWriteTokens)
	}

	bad := json.RawMessage(`{"text":"{\"ok\":true}","problem":"missing field","usage":{` +
		`"input_tokens":3,"cache_read_input_tokens":11,"cache_creation_input_tokens":4,"output_tokens":2}}`)
	invalid, ok := fromInvalidOutput(bad)
	if !ok {
		t.Fatal("valid invalid_output payload was not accepted")
	}
	if invalid.InTokens != 18 || invalid.CacheReadTokens != 11 || invalid.CacheWriteTokens != 4 {
		t.Fatalf("invalid_output usage = in %d read %d write %d, want 18 / 11 / 4",
			invalid.InTokens, invalid.CacheReadTokens, invalid.CacheWriteTokens)
	}
}

type recordingCacheUsage struct {
	records []cacheRecord
}

type cacheRecord struct {
	day, step             string
	in, out               int
	cacheRead, cacheWrite int
}

func (u *recordingCacheUsage) Record(day, step string, in, out int) {
	u.records = append(u.records, cacheRecord{day: day, step: step, in: in, out: out})
}

func (u *recordingCacheUsage) RecordCache(day, step string, in, out, cacheRead, cacheWrite int) {
	u.records = append(u.records, cacheRecord{day: day, step: step, in: in, out: out, cacheRead: cacheRead, cacheWrite: cacheWrite})
}

type recordingLegacyUsage struct {
	calls   int
	in, out int
}

func (u *recordingLegacyUsage) Record(_, _ string, in, out int) {
	u.calls++
	u.in += in
	u.out += out
}

type fixedResponseModel struct {
	resp Response
}

func (m fixedResponseModel) Complete(context.Context, Request) (Response, error) { return m.resp, nil }

func TestMeteredRecordsCacheUsageWithoutBreakingLegacySink(t *testing.T) {
	resp := Response{InTokens: 30, OutTokens: 9, CacheReadTokens: 17, CacheWriteTokens: 6}
	cacheSink := &recordingCacheUsage{}
	metered := &Metered{Model: fixedResponseModel{resp: resp}, Usage: cacheSink, Day: "2026-12-13"}
	if _, err := metered.Complete(context.Background(), Request{Step: "daily"}); err != nil {
		t.Fatal(err)
	}
	want := cacheRecord{day: "2026-12-13", step: "daily", in: 30, out: 9, cacheRead: 17, cacheWrite: 6}
	if len(cacheSink.records) != 1 || cacheSink.records[0] != want {
		t.Fatalf("cache records = %#v, want %#v", cacheSink.records, want)
	}

	legacySink := &recordingLegacyUsage{}
	metered = &Metered{Model: fixedResponseModel{resp: resp}, Usage: legacySink, Day: "2026-12-13"}
	if _, err := metered.Complete(context.Background(), Request{Step: "daily"}); err != nil {
		t.Fatal(err)
	}
	if legacySink.calls != 1 || legacySink.in != 30 || legacySink.out != 9 {
		t.Fatalf("legacy sink = %d calls, %d in, %d out; want 1, 30, 9", legacySink.calls, legacySink.in, legacySink.out)
	}
}

func TestBatchCacheAllowlistAndExclusions(t *testing.T) {
	allowed := []string{
		"daily", "ledger_map", "cards", "consolidate", "merge",
		"export_rewrite", "export_emptiness", "overview_synth", "overview_contracts",
		"triage", "signals_mine", "signals_dig", "signals_correct",
		"abstract", "review", "weekly", "rule_backfill_meta", "graph_resolve",
	}
	for _, step := range allowed {
		if !BatchCache(step, true) {
			t.Errorf("%s should opt in for a repeated pass", step)
		}
		if BatchCache(step, false) {
			t.Errorf("%s must stay off for a single call", step)
		}
	}
	excluded := []string{
		"portrait_synth", "profile_summary", "overview_reconcile", "overview_profile_core",
		"overview_merge_v2", "overview_merge", "seed_sensitive", "signals_issues",
		"overview_audit", "rewrite", "overview_predict", "rulebook_dedup", "overview_counter",
	}
	for _, step := range excluded {
		if BatchCache(step, true) {
			t.Errorf("%s must stay excluded even in a repeated pass", step)
		}
	}
	if BatchCache("unknown_step", true) {
		t.Fatal("unknown steps must not opt in")
	}
}
