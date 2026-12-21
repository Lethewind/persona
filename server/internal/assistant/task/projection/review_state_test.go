package projection

import (
	"strings"
	"testing"
)

func TestReviewStateOfSaysWhoReviewsAndWhatBlocksAcceptance(t *testing.T) {
	for _, tc := range []struct {
		name           string
		here, newRound bool
		want, inNext   string
	}{
		{name: "reviewable", here: true, want: `{"supervisor":"conv-a","here":true}`},
		{name: "elsewhere", want: `{"supervisor":"conv-a","here":false,"next":`, inNext: "conversation_send"},
		{name: "new round", here: true, newRound: true, want: `{"supervisor":"conv-a","here":true,"accepted_blocked_by":["new_round_pending"],"next":`, inNext: "judged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := string(ReviewStateOf("conv-a", tc.here, tc.newRound))
			if !strings.HasPrefix(got, tc.want) || tc.inNext != "" && !strings.Contains(got, tc.inNext) {
				t.Fatalf("ReviewStateOf = %s, want prefix %s and %q", got, tc.want, tc.inNext)
			}
		})
	}
}
