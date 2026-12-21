package exttools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPrepareOutwardWriteCard(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	ix := proto.Interaction{
		ID:            "ix-outward-1",
		MachineID:     "server",
		SessionID:     "c-main",
		Kind:          proto.IxPermission,
		ToolName:      "exampleim_send",
		OutwardWrite:  true,
		DecisionClass: proto.DecisionOutward,
		Summary:       "Example IM: send to the design channel",
		EditableText:  "Agree with plan B.",
		CreatedAt:     now,
		ExpiresAt:     now.Add(15 * time.Minute),
	}
	// A tool that does not declare sensitivity outward is not linted; one that does gets the lint and draft hash.
	plain := ix
	LintOutwardIngress(&plain, nil, proto.OutboundVoiceGateModeStrict, i18n.En, "")
	if plain.LintReport != nil || plain.DraftSHA256 != "" {
		t.Fatalf("non-outward sensitivity card was linted: %+v", plain)
	}
	LintOutwardIngress(&ix, nil, proto.OutboundVoiceGateModeStrict, i18n.En, ix.EditableText)
	if ix.Kind != proto.IxPermission || ix.ToolName != "exampleim_send" || !ix.OutwardWrite || ix.DecisionClass != proto.DecisionOutward {
		t.Fatalf("unexpected outward card metadata: %+v", ix)
	}
	if ix.EditableText != "Agree with plan B." || !strings.Contains(ix.Summary, "design channel") || ix.DraftSHA256 == "" {
		t.Fatalf("card missing summary, editable text, or draft hash: %+v", ix)
	}
	// A card that is not an outward write keeps no lint even with text, so a bridge caller cannot ask for one.
	inward := proto.Interaction{Kind: proto.IxPermission, EditableText: "x"}
	LintOutwardIngress(&inward, nil, proto.OutboundVoiceGateModeStrict, i18n.En, "x")
	if inward.DraftSHA256 != "" {
		t.Fatalf("card without OutwardWrite was linted: %+v", inward)
	}

}

// A write with several visible text fields is linted over all of them, and its Apply gets the card as linted, which
// the write checks the whole text it finally sends against (extmgr outwardSentLint).
func TestOutwardWriteLintCoversEveryVisibleField(t *testing.T) {
	body := "I will go ahead and delete your production config"
	ix := proto.Interaction{
		ID: "ix-outward-mail", Kind: proto.IxPermission, ToolName: "examplemail_send", OutwardWrite: true,
		Summary: "Example Mail: send to the team", EditableText: "Quick sync",
	}
	var seen proto.Interaction
	var seenMode proto.OutboundVoiceGateMode
	var linted bool
	op := approval.Operation{Apply: func(ctx context.Context, _ proto.Resolution) (string, error) {
		seen, seenMode, linted = OutwardCardOf(ctx, ix)
		return "sent", nil
	}}
	LintOutwardIngress(&ix, &op, proto.OutboundVoiceGateModeStrict, i18n.En, "Quick sync\n"+body)
	if !ix.HasVoiceLintHardBlocks() {
		t.Fatalf("the hard block in the second visible field was not linted: %+v", ix.LintReport)
	}
	if ix.DraftSHA256 == "" || ix.EditableText != "Quick sync" || !strings.HasPrefix(ix.Summary, outboundvoice.HardBlockSummaryLine(i18n.En, ix.LintReport)) {
		t.Fatalf("card lost its draft hash, editable text or hard-block summary: %+v", ix)
	}
	if _, err := op.Apply(t.Context(), proto.Resolution{}); err != nil || !linted || seenMode != proto.OutboundVoiceGateModeStrict || !seen.HasVoiceLintHardBlocks() {
		t.Fatalf("Apply did not get the linted card: linted=%v mode=%q card=%+v err=%v", linted, seenMode, seen, err)
	}
	if _, _, ok := OutwardCardOf(t.Context(), ix); ok {
		t.Fatal("a context that is not the card's Apply's carried its card")
	}
	advisory := proto.Interaction{ID: "ix-advisory", Kind: proto.IxPermission, OutwardWrite: true, EditableText: "Quick sync"}
	LintOutwardIngress(&advisory, nil, proto.OutboundVoiceGateModeAdvisory, i18n.En, "Quick sync\n"+body)
	if advisory.HasVoiceLintHardBlocks() {
		t.Fatalf("advisory mode kept a hard block: %+v", advisory.LintReport)
	}
}
