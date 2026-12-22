package actionbatchgate

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/actionbatch"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

// InspectableJSONObject reports whether data decodes cleanly to a JSON object.
func InspectableJSONObject(data []byte) bool {
	v, ok := actionbatch.DecodeJSON(data)
	if !ok {
		return false
	}
	_, isObj := v.(map[string]any)
	return isObj
}

// BuildTaintPivotCard configures ix as an explicit one-shot (no-Always) owner confirmation card for a
// high-risk pivot write attempted from a session tainted by external content.
func BuildTaintPivotCard(ix proto.Interaction, command string, dec execpolicy.TaintPivotDecision, taint *proto.ContentTaint) proto.Interaction {
	ix.Kind = proto.IxPermission
	ix.ToolName = cmp.Or(ix.ToolName, "Bash")
	ix.AlwaysKeys = nil
	ix.FamilyKeys = nil
	ix.WriteOperation = true
	ix.OutwardWrite = true
	src := "external content"
	if taint.Active() {
		src = string(taint.SourceClass)
		if taint.Origin != "" {
			src += " (" + taint.Origin + ")"
		}
	}
	ix.Summary = fmt.Sprintf("Tainted session (%s) requested %s pivot: %s", src, dec.Match().Class(), strings.TrimSpace(command))
	return ix
}

// TaintPivotDenyReason formats the refusal returned to the model when a tainted pivot write is denied.
func TaintPivotDenyReason(dec execpolicy.TaintPivotDecision, userMsg string) string {
	if msg := strings.TrimSpace(userMsg); msg != "" {
		return msg
	}
	return fmt.Sprintf("Blocked %s write in tainted session (%s): explicit owner approval required.", dec.Match().Class(), cmp.Or(dec.Match().Reason(), string(dec.Match().Class())))
}

// EvaluateTaintPivot runs taint-pivot bash enforcement and returns the gate decision tuple.
func EvaluateTaintPivot(
	ctx context.Context,
	eval *execpolicy.TaintPivotTracker,
	taint *proto.ContentTaint,
	canonSID, cwd, command, permMode string,
	detachable, hasPeer bool,
	ix proto.Interaction,
	genID func() string,
	notify func(proto.TaintPivotEvent),
	ask func(context.Context, proto.Interaction) (proto.Resolution, bool, error),
) (decision, reason string, card proto.LarkLetThrough, pending, handled bool, err error) {
	if !taint.Active() {
		return "", "", proto.LarkLetThrough{}, false, false, nil
	}
	dec := eval.EvaluateBash(canonSID, cwd, command, taint)
	if !dec.Observed() {
		return "", "", proto.LarkLetThrough{}, false, false, nil
	}
	if notify != nil {
		notify(dec.Event())
	}
	if !dec.ShouldConfirm() {
		return "", "", proto.LarkLetThrough{}, false, false, nil
	}
	pm := strings.TrimSpace(permMode)
	if strings.EqualFold(pm, proto.ModePlan) || strings.EqualFold(pm, "dontAsk") || !hasPeer {
		return "deny", TaintPivotDenyReason(dec, ""), proto.LarkLetThrough{}, false, true, nil
	}
	if ix.ID == "" {
		ix.ID = genID()
	}
	ix.ExecutionCwd = cmp.Or(ix.ExecutionCwd, cwd)
	ix.Detachable = detachable
	res, ok, err := ask(ctx, BuildTaintPivotCard(ix, command, dec, taint))
	if err != nil {
		return "", "", proto.LarkLetThrough{}, false, true, err
	}
	if !ok || res.Allow == nil || !*res.Allow {
		return "deny", TaintPivotDenyReason(dec, res.Message), proto.LarkLetThrough{}, res.Pending, true, nil
	}
	return "allow", "", proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: cmp.Or(res.ApprovalID, ix.ID), AnsweredBy: res.AnsweredBy}, false, true, nil
}
