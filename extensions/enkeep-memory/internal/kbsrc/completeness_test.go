package kbsrc

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMetaIsMetadataOnly(t *testing.T) {
	cases := []struct {
		name             string
		meta             Meta
		hasSummaryOrBody bool
		want             bool
	}{
		{name: "complete_with_body", meta: Meta{BodyState: BodyStateComplete, BodyBytes: 512}, hasSummaryOrBody: true, want: false},
		{name: "complete_without_flag", meta: Meta{BodyState: BodyStateComplete}, hasSummaryOrBody: false, want: false},
		{name: "truncated_extractable", meta: Meta{BodyState: BodyStateTruncated, BodyBytes: 1024}, hasSummaryOrBody: true, want: false},
		{name: "pending_sync_skips", meta: Meta{BodyState: BodyStatePendingSync}, hasSummaryOrBody: true, want: true},
		{name: "denied_permission_skips", meta: Meta{BodyState: BodyStateDeniedPermission}, hasSummaryOrBody: true, want: true},
		{name: "restricted_l4_skips", meta: Meta{BodyState: BodyStateRestrictedL4}, hasSummaryOrBody: false, want: true},
		{name: "unsupported_type_skips", meta: Meta{BodyState: BodyStateUnsupportedType}, hasSummaryOrBody: false, want: true},
		{name: "not_found_skips", meta: Meta{BodyState: BodyStateNotFound}, hasSummaryOrBody: false, want: true},
		{name: "too_large_skips", meta: Meta{BodyState: BodyStateTooLarge}, hasSummaryOrBody: false, want: true},
		{name: "no_minutes_without_transcript_skips", meta: Meta{BodyState: BodyStateNoMinutes}, hasSummaryOrBody: false, want: true},
		{name: "no_minutes_with_transcript_extracts", meta: Meta{BodyState: BodyStateNoMinutes}, hasSummaryOrBody: true, want: false},
		{name: "old_hub_empty_shell_skips", meta: Meta{}, hasSummaryOrBody: false, want: true},
		{name: "old_hub_with_summary_extracts", meta: Meta{}, hasSummaryOrBody: true, want: false},
		{name: "old_hub_with_body_bytes_extracts", meta: Meta{BodyBytes: 240}, hasSummaryOrBody: false, want: false},
		{name: "unknown_future_state_with_body_extracts", meta: Meta{BodyState: "future_partial", BodyBytes: 100}, hasSummaryOrBody: true, want: false},
		{name: "unknown_future_state_empty_skips", meta: Meta{BodyState: "future_empty"}, hasSummaryOrBody: false, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.meta.IsMetadataOnly(tc.hasSummaryOrBody); got != tc.want {
				t.Fatalf("IsMetadataOnly(%v) = %v, want %v (meta=%+v)", tc.hasSummaryOrBody, got, tc.want, tc.meta)
			}
		})
	}
}

func TestMetaIsTerminalSkippedBodyState(t *testing.T) {
	terminal := []string{
		BodyStateDeniedPermission,
		BodyStateRestrictedL4,
		BodyStateUnsupportedType,
		BodyStateNotFound,
		BodyStateTooLarge,
	}
	for _, st := range terminal {
		if !(Meta{BodyState: st}).IsTerminalSkippedBodyState() {
			t.Errorf("expected %q to be terminal skipped body_state", st)
		}
	}
	nonTerminal := []string{"", BodyStateComplete, BodyStateTruncated, BodyStatePendingSync, BodyStateNoMinutes}
	for _, st := range nonTerminal {
		if (Meta{BodyState: st}).IsTerminalSkippedBodyState() {
			t.Errorf("expected %q NOT to be terminal skipped body_state", st)
		}
	}
}

func TestMetaIsStale(t *testing.T) {
	cases := []struct {
		name string
		meta Meta
		want bool
	}{
		{
			name: "source_updated_after_fetch_is_stale",
			meta: Meta{
				BodyFetchedAt:       "2026-12-10T08:00:00Z",
				BodySourceUpdatedAt: "2026-12-11T09:30:00Z",
			},
			want: true,
		},
		{
			name: "source_updated_before_fetch_not_stale",
			meta: Meta{
				BodyFetchedAt:       "2026-12-12T08:00:00Z",
				BodySourceUpdatedAt: "2026-12-11T09:30:00Z",
			},
			want: false,
		},
		{
			name: "equal_timestamps_not_stale",
			meta: Meta{
				BodyFetchedAt:       "2026-12-12T08:00:00Z",
				BodySourceUpdatedAt: "2026-12-12T08:00:00Z",
			},
			want: false,
		},
		{
			name: "fallback_to_modified_at_when_source_updated_empty",
			meta: Meta{
				BodyFetchedAt: "2026-12-10T08:00:00Z",
				ModifiedAt:    "2026-12-12T10:15:00Z",
			},
			want: true,
		},
		{
			name: "missing_fetched_at_not_stale",
			meta: Meta{BodySourceUpdatedAt: "2026-12-12T10:15:00Z"},
			want: false,
		},
		{
			name: "malformed_timestamp_not_stale",
			meta: Meta{BodyFetchedAt: "not-a-date", BodySourceUpdatedAt: "2026-12-12T10:15:00Z"},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.meta.IsStale(); got != tc.want {
				t.Fatalf("IsStale() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDecodeMetaCompletenessEnvelope(t *testing.T) {
	raw, err := json.Marshal(map[string]any{
		"id":                     "greenhouse-guide",
		"title":                  "Greenhouse Irrigation Manual",
		"body_state":             BodyStateTruncated,
		"body_bytes":             4096,
		"body_fetched_at":        "2026-12-10T06:00:00Z",
		"body_source_updated_at": "2026-12-11T07:00:00Z",
		"modified_at":            "2026-12-11T07:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	m := DecodeMeta(wire.KBDetail{ID: "greenhouse-guide", Meta: raw})
	if m.BodyState != BodyStateTruncated || m.BodyBytes != 4096 {
		t.Fatalf("unexpected completeness fields: %+v", m)
	}
	if m.IsMetadataOnly(true) {
		t.Fatalf("truncated doc should not be metadata-only")
	}
	if !m.IsStale() {
		t.Fatalf("expected stale doc when source_updated_at > fetched_at")
	}
}
