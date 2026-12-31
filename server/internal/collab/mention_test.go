package collab

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/collabwire"
)

// An answer in Chinese or Japanese puts its punctuation right after the id, with no space. i18n-ignore: model output.
func TestAHandoffBesideFullWidthPunctuationWakesTheNextMember(t *testing.T) {
	for _, tc := range []struct {
		text  string
		hands bool
	}{
		{"@verifier, please check", true},
		{"@verifier，请核对", true},           // i18n-ignore
		{"@verifier：请核对", true},           // i18n-ignore
		{"已完成。@verifier 请核对", true},       // i18n-ignore
		{"確認しました。@verifier、お願いします", true}, // i18n-ignore
		{"@verifier（复核）请核对", true},        // i18n-ignore
		{"**@verifier**（复核）", true},       // i18n-ignore
		{"**@verifier** please check", true},
		{"**@verifier**：请核对", true},                     // i18n-ignore
		{"The address is ops@verifier，not mine", false}, // i18n-ignore
		{"@verifier2，请核对", false},                       // i18n-ignore
		{"(@verifier has read it)", false},
		{"（@verifier 已看过）", false}, // i18n-ignore
		{"「@verifier」是成员", false},  // i18n-ignore
		{"write `@verifier` to hand on", false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			eng := NewEngine(NewMemoryStore())
			group := newRelayGroup(t, eng)
			post, err := eng.PostMessage(t.Context(), collabwire.PostMessageRequest{GroupID: group, SenderID: "owner", Text: "@codex go"})
			if err != nil {
				t.Fatal(err)
			}
			res, err := eng.SubmitTurn(t.Context(), collabwire.SubmitTurnRequest{Permit: *post.Run.ActiveTurn, Text: tc.text})
			if err != nil {
				t.Fatal(err)
			}
			next := res.Run.ActiveTurn
			if handed := next != nil && next.SpeakerID == "verifier"; handed != tc.hands {
				t.Fatalf("handed on = %v, want %v: status=%s reason=%s next=%+v", handed, tc.hands, res.Run.Status, res.Run.StopReason, next)
			}
		})
	}
}

func TestMentionsKeepTheirOrderAndWholeNamesWin(t *testing.T) {
	members := []collabwire.GroupMember{
		{ParticipantID: "a", DisplayName: "Ann"},
		{ParticipantID: "b", DisplayName: "审核"},     // i18n-ignore
		{ParticipantID: "c", DisplayName: "审核，二组"},  // i18n-ignore
		{ParticipantID: "d", DisplayName: "审核（夜班）"}, // i18n-ignore
	}
	for text, want := range map[string][]collabwire.ParticipantID{
		"@b，@a then @c": {"b", "a", "c"}, // i18n-ignore
		"@a，@a @a":      {"a"},           // i18n-ignore
		"@ann：go":       {"a"},           // i18n-ignore
		"@审核，二组 please": {"c"},           // i18n-ignore
		"@审核，please":    {"b"},           // i18n-ignore
		"@a！@b？@c；":     {"a", "b", "c"}, // i18n-ignore
		"（见 @a）@b":      {"a"},           // i18n-ignore
		"（见 @a）请核对":     {"a"},           // i18n-ignore
		"**@审核（夜班）**":   {"d"},           // i18n-ignore
		"「请 @a」是例句":     nil,             // i18n-ignore
		"@d（夜班） @a":     {"d", "a"},      // i18n-ignore
		"@审核（夜班）":       {"d"},           // i18n-ignore
		"@审核（早班）":       {"b"},           // i18n-ignore
		"@，@。 @ ** @**": nil,             // i18n-ignore
	} {
		if got := resolveMentions(text, nil, members); !slices.Equal(got, want) {
			t.Errorf("resolveMentions(%q) = %v, want %v", text, got, want)
		}
	}
}
