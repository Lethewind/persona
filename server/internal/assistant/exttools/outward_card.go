package exttools

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
)

// An outward extension write is a contributes.mcp_tools write whose manifest declares audience human_external: its
// text reaches people outside the owner's own space. The extension manager (internal/extmgr) puts its card up with the
// text the owner may edit (EditableText) and the OwnerOnly operation; the helpers below are the card's lint and the
// card as the owner saw it, which the write's Apply checks the text it sends against (extmgr outwardSentLint).

// LintOutwardIngress lints an outward extension write card on the extensions' prepared-card bridge, after
// ScrubIngress has dropped whatever lint the card carried in. text is everything the write sends to people (every
// visible text field of the call, not only the one the owner may edit), "" when the tool does not declare sensitivity
// outward. The card gets the lint report the owner's gate mode asks for over all of that text, a hard block's summary
// line, and the draft hash of the text the owner may edit, so a hard block anywhere in the write needs their
// acknowledgement. op's Apply then runs with that card (OutwardCardOf), so the write checks the text it finally sends
// against it.
func LintOutwardIngress(ix *proto.Interaction, op *approval.Operation, mode proto.OutboundVoiceGateMode, lang i18n.Lang, text string) {
	if ix == nil || !ix.OutwardWrite || ix.Kind != proto.IxPermission || strings.TrimSpace(text) == "" {
		return
	}
	ix.LintReport, _, _ = outboundvoice.LintMessageSend(mode, text, "", string(connectorwire.OutboundIdentityUser), nil, nil)
	if strings.TrimSpace(ix.EditableText) != "" {
		ix.DraftSHA256 = voicelint.DraftSHA256(ix.EditableText)
	}
	if ix.HasVoiceLintHardBlocks() {
		ix.Summary = outboundvoice.PrependHardBlockSummary(lang, ix.Summary, ix.LintReport)
	}
	if op != nil && op.Apply != nil {
		card, apply := outwardCard{ix: *ix, mode: mode}, op.Apply
		op.Apply = func(ctx context.Context, res proto.Resolution) (string, error) {
			return apply(context.WithValue(ctx, outwardCardKey{}, card), res)
		}
	}
}

// outwardCardKey carries an outward write's linted card into its Apply (LintOutwardIngress).
type outwardCardKey struct{}

type outwardCard struct {
	ix   proto.Interaction
	mode proto.OutboundVoiceGateMode
}

// OutwardCardOf is the card of an outward write as the owner saw it, linted by LintOutwardIngress, and the gate mode
// it was linted in, when ctx is that card's Apply's; else ix as given, "" and false.
func OutwardCardOf(ctx context.Context, ix proto.Interaction) (proto.Interaction, proto.OutboundVoiceGateMode, bool) {
	c, ok := ctx.Value(outwardCardKey{}).(outwardCard)
	if !ok || c.ix.ID != ix.ID {
		return ix, "", false
	}
	return c.ix, c.mode, true
}
