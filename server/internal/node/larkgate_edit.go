package node

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"mvdan.cc/sh/v3/syntax"

	"github.com/nwverse/persona/server/internal/node/execpolicy"
	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// larkGateWithEdit keeps the ordinary gate untouched for ineligible commands. An eligible Claude Code Lark
// send/reply gets editable_text; when the owner changes the text, larkCheckOutcome skips granting the original call,
// and applyLarkEdit classifies, validates, and grants only the rebuilt command once.
func (n *Node) larkGateWithEdit(ctx context.Context, in hookInput, ix proto.Interaction) (any, error) {
	var a struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(in.ToolInput, &a) != nil || a.Command == "" {
		return nil, nil
	}
	cfg := n.assistantLark(ctx)
	call, span, original, ok := n.editableLarkCall(cfg, a.Command, in.Cwd)
	if !ok {
		return n.larkGate(ctx, in, ix)
	}
	ix.EditableText = original
	out, err := n.larkCheckOutcomeWithMode(ctx, string(in.SessionID), in.Cwd, a.Command, ix, in.PermissionMode)
	if err != nil || out.decision == "" {
		return nil, err
	}
	if out.decision == "allow" && out.card.Kind != proto.LarkThroughCard {
		if guest, _, _, _, _ := n.guestSessionInfo(string(in.SessionID), in.Cwd); guest {
			return nil, nil
		}
	}
	if out.editedText == "" || out.editedText == original || out.decision != "allow" {
		return preToolDecision(out.decision, out.reason), nil
	}
	card := out.card
	if card.InteractionID == "" {
		card.InteractionID = ix.ID
	}
	updated, err := n.applyLarkEdit(ctx, cfg, string(in.SessionID), card, a.Command, in.Cwd, call, span, out.editedText)
	if err != nil {
		return preToolDecision("deny", err.Error()), nil
	}
	var input map[string]any
	if err := json.Unmarshal(in.ToolInput, &input); err != nil {
		return preToolDecision("deny", "edited command input could not be read"), nil
	}
	input["command"] = wrapEditedCommandWithErrorNotice(updated, out.editedText)
	hookOut := preToolDecision("allow", out.reason).(map[string]any)
	hookOut["hookSpecificOutput"].(map[string]any)["updatedInput"] = input
	return hookOut, nil
}

const (
	editedCommandWrapPrefix = larkgate.EditedCommandWrapPrefix
	editedCommandWrapMiddle = larkgate.EditedCommandWrapMiddle
	editedCommandWrapSuffix = larkgate.EditedCommandWrapSuffix
)

// wrapEditedCommandWithErrorNotice wraps an already-validated rewritten Bash command so that
// exit 0 leaves stdout/stderr completely unchanged, while any non-zero exit prints the owner's
// approved edited_text notice to stderr and preserves the exact exit code without exiting a
// persistent shell session.
func wrapEditedCommandWithErrorNotice(command, editedText string) string {
	return larkgate.WrapEditedCommandWithErrorNotice(command, editedText)
}

func shellSingleQuote(s string) string { return larkgate.ShellSingleQuote(s) }

type larkBodySpan struct{ start, end int }

func (n *Node) editableLarkCall(cfg proto.AssistantLark, command, cwd string) (larkCall, larkBodySpan, string, bool) {
	if !larkgate.LarkLoneGateCall(command, cfg.Gates) {
		return larkCall{}, larkBodySpan{}, "", false
	}
	v := larkgate.ClassifyLarkWith(command, cfg.Gates, cwd, n.larkCLIRisk(cfg), n.larkTrustedPATH(cfg))
	if v.Deny != "" || v.Other || v.Unparsed || v.Unknown || v.Unsure || len(v.Calls) != 1 {
		return larkCall{}, larkBodySpan{}, "", false
	}
	c := v.Calls[0]
	if c.CLI || c.Gate < 0 || c.Gate >= len(cfg.Gates) || cfg.Gates[c.Gate].Auth == nil || c.RelFile || c.FileBody || c.DataInQuery || c.QueryUnknown {
		return larkCall{}, larkBodySpan{}, "", false
	}
	if kind, _, _ := larkgate.LarkMessageTarget(c); kind == "" {
		return larkCall{}, larkBodySpan{}, "", false
	}
	_, original, ok := editableTextFields(c.Body)
	if !ok {
		return larkCall{}, larkBodySpan{}, "", false
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(tree.Stmts) != 1 {
		return larkCall{}, larkBodySpan{}, "", false
	}
	var spans []larkBodySpan
	syntax.Walk(tree.Stmts[0], func(node syntax.Node) bool {
		if w, ok := node.(*syntax.Word); ok {
			value, dynamic := executionWord(w)
			if !dynamic && value == c.Body {
				spans = append(spans, larkBodySpan{int(w.Pos().Offset()), int(w.End().Offset())})
			}
		}
		return true
	})
	if len(spans) != 1 {
		return larkCall{}, larkBodySpan{}, "", false
	}
	return c, spans[0], original, true
}

// editableTextFields accepts only a JSON object with one top-level text field. Every other field stays as raw JSON so
// mentions and ids are not reserialized or converted through float64. Duplicate keys are not an editable object.
func editableTextFields(body string) (map[string]json.RawMessage, string, bool) {
	return larkgate.EditableTextFields(body)
}

func (n *Node) applyLarkEdit(ctx context.Context, oldCfg proto.AssistantLark, session string, card proto.LarkLetThrough, command, cwd string, old larkCall, span larkBodySpan, edited string) (string, error) {
	if old.Gate < 0 || old.Gate >= len(oldCfg.Gates) || oldCfg.Gates[old.Gate].Auth == nil {
		return "", fmt.Errorf("the original command has no authenticated gate")
	}
	oldFields, originalText, rewrittenBody, err := buildEditedLarkBody(old.Body, edited)
	if err != nil {
		return "", err
	}
	// Replace the one literal body word, never the route, query, mentions or another occurrence of the same text.
	// larkCheckOutcome skipped granting the original call once edited_text differed, so any failure leaves zero grants.
	updated, ok := editableSplice(command, old, span, string(rewrittenBody))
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
	v := larkgate.ClassifyLarkWith(command, freshCfg.Gates, cwd, n.larkCLIRisk(freshCfg), n.larkTrustedPATH(freshCfg))
	if v.Deny != "" || v.Other || v.Unparsed || v.Unknown || v.Unsure || len(v.Calls) != 1 {
		return "", fmt.Errorf("the edited command is no longer one standalone gated call")
	}
	c := v.Calls[0]
	if c.Gate != freshGate || c.Method != old.Method || c.Path != old.Path || c.Query != old.Query || c.CLI || c.RelFile {
		return "", fmt.Errorf("the edited command changed its tool, method, path or query")
	}
	if kind, _, _ := larkgate.LarkMessageTarget(c); larkDecision(freshCfg, c) == "deny" || kind == "" {
		return "", fmt.Errorf("the edited text is denied by the same gate")
	}
	if err := verifyEditedLarkBody(oldFields, c.Body, edited); err != nil {
		return "", err
	}
	through := card
	through.Kind = proto.LarkThroughCard
	through.EditedFrom = originalText
	if err := n.grantEdited(fresh, freshCfg, session, c, nil, through); err != nil {
		return "", err
	}
	return command, nil
}

// applyLarkProxyEdit validates the edited text and mints a one-use rewrite grant for a local assistant_environment
// runtime whose permission response cannot rewrite tool_input. larkCheckOutcome never minted an unedited grant when
// edited_text differed; when the runtime executes its unmodified original command, gateProxy matches the original
// method, path, query and exact JSON body once and forwards the rewritten JSON body.
func (n *Node) applyLarkProxyEdit(ctx context.Context, oldCfg proto.AssistantLark, session string, card proto.LarkLetThrough, old larkCall, edited string) error {
	if old.Gate < 0 || old.Gate >= len(oldCfg.Gates) || oldCfg.Gates[old.Gate].Auth == nil {
		return fmt.Errorf("the original command has no authenticated gate")
	}
	oldFields, originalText, rewrittenBody, err := buildEditedLarkBody(old.Body, edited)
	if err != nil {
		return err
	}
	if err := verifyEditedLarkBody(oldFields, string(rewrittenBody), edited); err != nil {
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
	if kind, _, _ := larkgate.LarkMessageTarget(editedCall); larkDecision(freshCfg, editedCall) == "deny" || kind == "" {
		return fmt.Errorf("the edited text is denied by the same gate")
	}
	pinnedOriginal := old
	pinnedOriginal.Gate = freshGate
	through := card
	through.Kind = proto.LarkThroughCard
	through.EditedFrom = originalText
	return n.grantEdited(fresh, freshCfg, session, pinnedOriginal, rewrittenBody, through)
}

func buildEditedLarkBody(oldBody, edited string) (map[string]json.RawMessage, string, []byte, error) {
	return larkgate.BuildEditedLarkBody(oldBody, edited)
}

func verifyEditedLarkBody(oldFields map[string]json.RawMessage, newBody, edited string) error {
	return larkgate.VerifyEditedLarkBody(oldFields, newBody, edited)
}

func compactJSONEqual(a, b json.RawMessage) bool {
	return larkgate.CompactJSONEqual(a, b)
}

func editableSplice(command string, old larkCall, span larkBodySpan, body string) (string, bool) {
	return larkgate.EditableSplice(command, old, span.start, span.end, body)
}

// grantEdited always pins the exact JSON body, including when the edited text contains '$'. The ordinary grant path's
// dynamic-body wildcard is deliberately not used here.
func (n *Node) grantEdited(snapshot execpolicy.Snapshot, cfg proto.AssistantLark, session string, c larkCall, rewriteBody []byte, through proto.LarkLetThrough) error {
	if c.Gate < 0 || c.Gate >= len(cfg.Gates) || cfg.Gates[c.Gate].Auth == nil {
		return fmt.Errorf("the edited command has no authenticated gate")
	}
	body, ok := decodeGateJSON([]byte(c.Body))
	if !ok {
		return fmt.Errorf("edited body is not unambiguous JSON")
	}
	target := approvedTarget(cfg.Gates[c.Gate], session, c)
	if !n.gates().grants.Issue(snapshot, target, matchGateBody(body), rewriteBody, through, time.Now()) {
		return fmt.Errorf("unverified policy for edited command")
	}
	return nil
}
