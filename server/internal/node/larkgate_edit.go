package node

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/hooks"
	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// larkGateWithEdit keeps the ordinary gate untouched for ineligible commands. An eligible Claude Code Lark
// send/reply gets editable_text; when the owner changes the text, larkCheckOutcome skips granting the original call,
// and applyLarkEdit classifies, validates, and grants only the rebuilt command once.
func (n *Node) larkGateWithEdit(ctx context.Context, in hookInput, ix proto.Interaction) (hooks.Decision, error) {
	var a struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(in.ToolInput, &a) != nil || a.Command == "" {
		return hooks.Decision{}, nil
	}
	cfg := n.assistantLark(ctx)
	call, span, original, ok := n.editableLarkCall(cfg, a.Command, in.Cwd)
	if !ok {
		return n.larkGate(ctx, in, a.Command, ix)
	}
	ix.EditableText = original
	out, err := n.larkCheckOutcomeWithMode(ctx, string(in.SessionID), in.Cwd, a.Command, ix, in.PermissionMode)
	if err != nil || out.decision == "" {
		return hooks.Decision{}, err
	}
	if out.decision == "allow" && out.card.Kind != proto.LarkThroughCard {
		if guest, _, _, _, _ := n.guests(nil).Resolve(string(in.SessionID), in.Cwd); guest {
			return hooks.Decision{}, nil
		}
	}
	if out.editedText == "" || out.editedText == original || out.decision != "allow" {
		return hooks.ParseDecision(out.decision, out.reason), nil
	}
	card := out.card
	if card.InteractionID == "" {
		card.InteractionID = ix.ID
	}
	updated, err := n.applyLarkEdit(ctx, cfg, string(in.SessionID), card, a.Command, in.Cwd, call, span, out.editedText)
	if err != nil {
		return hooks.Deny(err.Error()), nil
	}
	var input map[string]any
	if err := json.Unmarshal(in.ToolInput, &input); err != nil {
		return hooks.Deny("edited command input could not be read"), nil
	}
	input["command"] = larkgate.WrapEditedCommandWithErrorNotice(updated, out.editedText)
	rewritten, err := json.Marshal(input)
	if err != nil { // never the original in its place
		return hooks.Deny("edited command input could not be read"), nil
	}
	return hooks.AllowRewritten(out.reason, rewritten), nil
}

type larkBodySpan struct{ start, end int }

func (n *Node) editableLarkCall(cfg proto.AssistantLark, command, cwd string) (larkgate.LarkCall, larkBodySpan, string, bool) {
	c, start, end, original, ok := larkgate.EditableLarkCall(cfg, command, cwd, n.larkCLI().Risk(cfg), n.larkCLI().TrustedPATH(cfg))
	if !ok {
		return larkgate.LarkCall{}, larkBodySpan{}, "", false
	}
	return c, larkBodySpan{start: start, end: end}, original, true
}

func (n *Node) applyLarkEdit(ctx context.Context, oldCfg proto.AssistantLark, session string, card proto.LarkLetThrough, command, cwd string, old larkgate.LarkCall, span larkBodySpan, edited string) (string, error) {
	if old.Gate < 0 || old.Gate >= len(oldCfg.Gates) || oldCfg.Gates[old.Gate].Auth == nil {
		return "", fmt.Errorf("the original command has no authenticated gate")
	}
	oldFields, originalText, rewrittenBody, err := larkgate.BuildEditedLarkBody(old.Body, edited)
	if err != nil {
		return "", err
	}
	// Replace the one literal body word, never the route, query, mentions or another occurrence of the same text.
	// larkCheckOutcome skipped granting the original call once edited_text differed, so any failure leaves zero grants.
	updated, ok := larkgate.EditableSplice(command, old, span.start, span.end, string(rewrittenBody))
	if !ok {
		return "", fmt.Errorf("the edited command could not be rebuilt")
	}
	command = updated
	fresh := n.policySnapshot(ctx)
	freshCfg := fresh.Config()
	freshGate := execpolicy.EditedGateIndex(oldCfg.Gates[old.Gate], freshCfg.Gates)
	if freshGate < 0 {
		return "", fmt.Errorf("the edited command has no authenticated gate")
	}
	v := larkgate.ClassifyLarkWith(command, freshCfg.Gates, cwd, n.larkCLI().Risk(freshCfg), n.larkCLI().TrustedPATH(freshCfg))
	if v.Deny != "" || v.Other || v.Unparsed || v.Unknown || v.Unsure || len(v.Calls) != 1 {
		return "", fmt.Errorf("the edited command is no longer one standalone gated call")
	}
	c := v.Calls[0]
	if c.Gate != freshGate || c.Method != old.Method || c.Path != old.Path || c.Query != old.Query || c.CLI || c.RelFile {
		return "", fmt.Errorf("the edited command changed its tool, method, path or query")
	}
	if kind, _, _ := larkgate.LarkMessageTarget(c); larkgate.LarkDecision(freshCfg, c) == "deny" || kind == "" {
		return "", fmt.Errorf("the edited text is denied by the same gate")
	}
	if err := larkgate.VerifyEditedLarkBody(oldFields, c.Body, edited); err != nil {
		return "", err
	}
	through := card
	through.Kind = proto.LarkThroughCard
	through.EditedFrom = originalText
	if err := n.gates().IssueEdited(fresh, session, c, nil, through, time.Now()); err != nil {
		return "", err
	}
	return command, nil
}

// applyLarkProxyEdit validates the edited text and mints a one-use rewrite grant for a local assistant_environment
// runtime whose permission response cannot rewrite tool_input. larkCheckOutcome never minted an unedited grant when
// edited_text differed; when the runtime executes its unmodified original command, the gate proxy matches the original
// method, path, query and exact JSON body once and forwards the rewritten JSON body.
func (n *Node) applyLarkProxyEdit(ctx context.Context, oldCfg proto.AssistantLark, session string, card proto.LarkLetThrough, old larkgate.LarkCall, edited string) error {
	if old.Gate < 0 || old.Gate >= len(oldCfg.Gates) || oldCfg.Gates[old.Gate].Auth == nil {
		return fmt.Errorf("the original command has no authenticated gate")
	}
	oldFields, originalText, rewrittenBody, err := larkgate.BuildEditedLarkBody(old.Body, edited)
	if err != nil {
		return err
	}
	if err := larkgate.VerifyEditedLarkBody(oldFields, string(rewrittenBody), edited); err != nil {
		return err
	}
	fresh := n.policySnapshot(ctx)
	freshCfg := fresh.Config()
	freshGate := execpolicy.EditedGateIndex(oldCfg.Gates[old.Gate], freshCfg.Gates)
	if freshGate < 0 {
		return fmt.Errorf("the edited command has no authenticated gate")
	}
	editedCall := old
	editedCall.Gate = freshGate
	editedCall.Body = string(rewrittenBody)
	if kind, _, _ := larkgate.LarkMessageTarget(editedCall); larkgate.LarkDecision(freshCfg, editedCall) == "deny" || kind == "" {
		return fmt.Errorf("the edited text is denied by the same gate")
	}
	pinnedOriginal := old
	pinnedOriginal.Gate = freshGate
	through := card
	through.Kind = proto.LarkThroughCard
	through.EditedFrom = originalText
	return n.gates().IssueEdited(fresh, session, pinnedOriginal, rewrittenBody, through, time.Now())
}
