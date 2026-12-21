package bgmatch_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/transcript/bgmatch"
)

func TestParseEligible(t *testing.T) {
	bigNotif := []byte(`{"type":"user","message":{"content":"<task-notification><task-id>bg1</task-id><status>completed</status>` +
		strings.Repeat("x", bgmatch.MaxParseLine) + `</task-notification>"}}`)
	bigOtherMarker := []byte(`{"type":"api-request-shape","x":"` + strings.Repeat("y", bgmatch.MaxParseLine) + `run_in_background"}`)
	smallNotif := []byte(`<task-notification><task-id>bg1</task-id><status>completed</status></task-notification>`)

	cases := []struct {
		name      string
		line      []byte
		markerHit bool
		pending   bool
		wantElig  bool
	}{
		{name: "no marker no pending", line: []byte("plain"), wantElig: false},
		{name: "small marker line", line: smallNotif, markerHit: true, wantElig: true},
		{name: "small pending line", line: []byte("call_1"), pending: true, wantElig: true},
		{name: "oversized terminal notification", line: bigNotif, markerHit: true, wantElig: true},
		{name: "oversized non-notification marker stays gated", line: bigOtherMarker, markerHit: true, wantElig: false},
		{name: "oversized pending-only stays gated", line: make([]byte, bgmatch.MaxParseLine+1), pending: true, wantElig: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := bgmatch.ParseEligible(tc.line, tc.markerHit, tc.pending); got != tc.wantElig {
				t.Fatalf("ParseEligible = %v, want %v (len=%d)", got, tc.wantElig, len(tc.line))
			}
		})
	}
}

func TestOversizedNotificationRecordType(t *testing.T) {
	for _, size := range []int{96 << 10, 600 << 10} {
		history := `"history":[{"type":"user","content":"<task-notification>` + strings.Repeat("x", size) + `</task-notification>"}]`
		for _, kind := range []string{"api-request-blob", "api-request-shape", "api-request", "tools-used"} {
			field := `"type" : "` + kind + `"`
			for _, row := range []string{"{" + field + "," + history + "}", "{" + history + "," + field + "}"} {
				if bgmatch.ParseEligible([]byte(row), true, true) {
					t.Errorf("admitted %s with %d bytes of history", kind, size)
				}
			}
		}
		for _, kind := range []string{"user", "attachment", "queue-operation"} {
			row := `{"nested":{"type":"api-request-blob"},"content":"<task-notification><result>\"api-request-blob\"` +
				strings.Repeat("x", size) + `</result></task-notification>","type":"` + kind + `"}`
			if !bgmatch.ParseEligible([]byte(row), true, false) {
				t.Errorf("rejected %s with a %d-byte result", kind, size)
			}
		}
	}
}
