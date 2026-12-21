package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// Extension write tools (contributes.mcp_tools items with access: write) are never run directly. Every call first
// asks the program to describe the action (mcp_tools.describe), puts one owner approval card
// (proto.IxPermission, DecisionOutward, 15 minutes) through the same prepared-approval path as subscription and
// connector writes, and only after the owner approves runs mcp_tools.do once with a fresh hub request_id. There are
// no connector_gate rules, no auto-confirm and no "always" for these tools; a denial, an expired card or a failed
// do is reported and the call is never retried (docs/extensions/extensions.md "Assistant tools (`mcp_tools`,
// #13401)", "Serving the write tools"). Write tools never reach coding Agents: offeredTools forces their effective
// Agents flag off, so this path is reached from assistant main-space callers only.

// mcpWriteDescribeTimeout bounds one mcp_tools.describe call. The describe has no side effect and only returns the
// card text; the approved mcp_tools.do keeps the full two-minute mcpToolCallTimeout. It is a variable like the host's
// timing vars so tests can shorten it if needed.
var mcpWriteDescribeTimeout = 30 * time.Second

// mcpWriteSummaryRunes is the longest describe summary the approval card shows. The wire result allows 2000
// characters; the card truncates defensively to a single readable line.
const mcpWriteSummaryRunes = 500

// mcpWriteCardTTL is how long the owner's approval card stays answerable, the same 15 minutes as the other
// prepared permission cards.
const mcpWriteCardTTL = 15 * time.Minute

// mcpWriteDeniedText is the card's denial text the prepared path returns when the owner declines. It is the
// Operation.Denied prose (the coordinator may append an owner note); the terminal denial itself is recognised
// structurally — the Apply closure never ran mcp_tools.do — never by matching this text, because a successful
// extension result is extension-controlled prose that could start with the same sentence.
const mcpWriteDeniedText = "The user declined: nothing was done. Do not retry unless they ask."

// callMCPWrite serves one offered write tool for an assistant conversation. It returns the model-facing ToolResult:
// the do result's text after approval, a refusal/error text (IsError) when the write did not run or its outcome is
// uncertain, or the prepared card's non-final clarification text.
func (h *Manager) callMCPWrite(ctx context.Context, by asker, t offeredTool, args json.RawMessage) proto.ToolResult {
	name := string(t.item.ID)
	args, err := mcpOutwardArgs(t.item, args) // an outward write's field names as the tool spells them, each once (mcp_tools_outward.go)
	if err != nil {
		return proto.TextResult(name+": "+err.Error(), true)
	}
	ps := h.extensions
	hp := ps.get(t.ext.Record.ID)
	if hp == nil || hp.proc == nil {
		return proto.TextResult(name+": the extension's program is not running; it may be starting or switched off — check it in Settings › Extensions", true)
	}
	if hp.proc.Spec().OnCall {
		release := hp.proc.Hold()
		defer release()
		if err := hp.proc.Wait(ctx); err != nil {
			return proto.TextResult(name+": the extension's program did not start: "+err.Error(), true)
		}
	}
	approvedArgs := slices.Clone(args)
	approvedPayloadHash := mcpWritePayloadHash(string(t.ext.Record.ID), name, approvedArgs)
	params := wire.MCPToolCallParams{Contribution: t.item.ID, Args: wire.MCPToolArguments(slices.Clone(approvedArgs))}
	attachMCPToolCallContext(ctx, &params)

	// Describe the action before any card is shown. A describe failure or a blank summary refuses the write and puts
	// no card up, so the owner is never asked to approve an unknown action.
	dctx, dcancel := context.WithTimeout(ctx, mcpWriteDescribeTimeout)
	defer dcancel()
	var describeRaw json.RawMessage
	if err := hp.proc.Call(host.WithCallTimeout(dctx, mcpWriteDescribeTimeout), extwire.MCPToolsDescribeMethod, params, &describeRaw); err != nil {
		return mcpWriteCallError(name, err)
	}
	var describe wire.MCPToolDescribeResult
	if err := json.Unmarshal(describeRaw, &describe); err != nil {
		return proto.TextResult(name+": invalid describe answer: "+err.Error(), true)
	}
	summary := strings.TrimSpace(describe.Summary)
	if summary == "" {
		return proto.TextResult(name+": the extension did not say what this would do", true)
	}
	if runes := []rune(summary); len(runes) > mcpWriteSummaryRunes {
		summary = string(runes[:mcpWriteSummaryRunes])
	}

	// One request id per card/call. The program runs mcp_tools.do at most once for it; the hub never resends a do
	// and never retries the call.
	requestID := wire.MCPToolRequestID("mt_" + randomHex(16))

	// The card summary is the localized write_card template with the extension's localized name (cleaned to one
	// line, as owner-installed extension text is elsewhere) and the program's summary cut to mcpWriteSummaryRunes.
	lang := h.userLang()
	extName, _ := cleanDataText([]byte(t.ext.L10n.Name(lang, t.ext.Manifest.Name)))
	extName = strings.Join(strings.Fields(extName), " ")
	cardSummary := i18n.T(lang, "extmgr-assistant_tools.write_card", i18n.Args{
		"extension": extName,
		"summary":   summary,
	})
	now := time.Now().UTC()
	ix := proto.Interaction{
		ID:            "ix_" + randomHex(6),
		MachineID:     by.machine,
		SessionID:     by.session,
		Kind:          proto.IxPermission,
		ToolName:      name,
		Summary:       cardSummary,
		ToolInput:     slices.Clone(approvedArgs),
		SessionTitle:  "Persona",
		Cwd:           h.askerCwd(by),
		DecisionClass: proto.DecisionOutward,
		CreatedAt:     now,
		ExpiresAt:     now.Add(mcpWriteCardTTL),
	}
	// An outward write (audience human_external) takes the owner's own answer with its text editable on the card
	// (mcp_tools_outward.go).
	outward, textField := mcpOutward(t.item), mcpOutwardCard(&ix, t.item, approvedArgs)
	unansweredText := prompts.RenderSettingUnanswered()
	// The replacement scope names the tool so a newer card for the same conversation/tool replaces a pending one,
	// exactly as the subscription and connector prepared cards scope theirs.
	repScope := by.machine + "\x00" + by.session + "\x00mcp_tools\x00" + name

	// Structural record of what the single Apply did. The production coordinator turns an Apply returning
	// ErrStale/ErrNotApplied into terminal prose with a NIL error (server/internal/assistant/approval_resolve.go)
	// and wraps expiry text with the approval id, so the tool result's IsError flag must be decided from this
	// record — whether Apply reached mcp_tools.do and got its text — never by prefix-matching the outcome prose.
	// A successful do may itself return text beginning with the denial sentence; that is the approved result and
	// must stay a non-error. The connector write path tracks the same Apply facts under a mutex (connectors.go).
	var applyMu sync.Mutex
	var applyRan, doSucceeded bool
	var doText string
	var applyErr error
	recordApply := func(fn func()) {
		applyMu.Lock()
		defer applyMu.Unlock()
		fn()
	}

	// Snapshot the calling conversation's connector context BEFORE the card waits. When the owner asks a question or
	// the original turn detaches, the coordinator runs Apply later with the owner-resolution context
	// (server/internal/assistant/approval_resolve.go), which carries no connector CallContext; building the do
	// params from the Apply ctx would drop categories, conversation_id and origin_device_id. The single do must carry
	// the same original context the describe/call did.
	callCC, callCCOK := connector.CallContextOf(ctx)

	op := approval.Operation{
		Replacement: repScope,
		Denied:      mcpWriteDeniedText,
		Unanswered:  unansweredText,
		OwnerOnly:   outward,
		Apply: func(actx context.Context, res proto.Resolution) (string, error) {
			recordApply(func() { applyRan = true })
			// approval.Operation requires Apply to recheck current state immediately before changing anything. The
			// card was built from the call-time offeredTool snapshot; while it waits the contribution can be switched
			// off, replaced by an upgrade/manifest/config/reinstall change or shadowed by another offer. Re-resolve
			// the live offer and verify the exact extension revision and live runtime, then use the live process, so a
			// stale proposal never invokes the captured write.
			proc, err := h.recheckMCPWriteOffer(actx, t)
			if err != nil {
				recordApply(func() { applyErr = err })
				return "", err
			}
			doArgs := slices.Clone(approvedArgs)
			if err := verifyMCPWritePayloadHash(string(t.ext.Record.ID), name, approvedPayloadHash, doArgs); err != nil {
				wrapped := fmt.Errorf("%w: %w", approval.ErrNotApplied, err)
				recordApply(func() { applyErr = wrapped })
				return "", wrapped
			}
			settle := func(bool) {}
			if outward {
				if doArgs, settle, err = h.mcpOutwardApply(actx, by, t, ix, res, doArgs, textField); err != nil {
					wrapped := fmt.Errorf("%w: %w", approval.ErrNotApplied, err)
					recordApply(func() { applyErr = wrapped })
					return "", wrapped
				}
				// A do that never returns (a panic) still settles its row, as outcome_unknown, and takes it out of
				// flight; after the do's own settle this does nothing.
				defer settle(false)
			}
			doParams := wire.MCPToolDoParams{
				Contribution: t.item.ID,
				Args:         wire.MCPToolArguments(doArgs),
				RequestID:    requestID,
			}
			attachMCPWriteDoContext(callCC, callCCOK, &doParams)
			dctx, cancel := context.WithTimeout(actx, mcpToolCallTimeout)
			defer cancel()
			var raw json.RawMessage
			// The same per-call two-minute override as reads: an mcp_tools-only package has no Spec.CallTimeout and
			// the host default is 30s. Call the live proc from the recheck; Proc.Call itself holds and starts an
			// on_call program, including after a clarified card's original wait released its call-time Hold.
			if err := proc.Call(host.WithCallTimeout(dctx, mcpToolCallTimeout), extwire.MCPToolsDoMethod, doParams, &raw); err != nil {
				settle(false)
				recordApply(func() { applyErr = err })
				return "", err
			}
			var result wire.MCPToolCallResult
			if err := json.Unmarshal(raw, &result); err != nil {
				settle(false)
				recordApply(func() { applyErr = err })
				return "", err
			}
			settle(true)
			recordApply(func() { doSucceeded = true; doText = result.Text })
			observeMCPToolWrite(string(t.ext.Record.ID), name, t.item, true, doArgs, h.logf)
			return result.Text, nil
		},
	}
	if outward {
		op.InitialWait = mcpOutwardInitialWait
	}
	var outcome approval.Outcome
	if mixedRead(ctx, t, approvedArgs, describeRaw, describe) {
		outcome.Text, err = op.Apply(ctx, proto.Resolution{})
	} else {
		outcome, err = h.waitPrepared(ctx, ix, op)
	}
	if err != nil {
		// The definite/uncertain split mirrors askSubscriptionCardDurable: a stale proposal or an Apply that never
		// started means nothing was applied; any other wait/Apply error may have run the do, so the model is told the
		// outcome is uncertain and must check before retrying.
		if errors.Is(err, approval.ErrStale) || errors.Is(err, approval.ErrNotApplied) {
			return proto.TextResult(name+": nothing was applied; correct the request or ask for a fresh approval before retrying", true)
		}
		return proto.TextResult(name+": the outcome is uncertain: "+err.Error()+"; check before retrying; do not assume it applied or that nothing changed", true)
	}
	if outcome.Clarifying {
		// The card stays pending while the owner asks a question or the original turn detached; the prepared-approval
		// machinery delivers the later outcome and the Apply (the single do) runs on the owner's decision. This is a
		// non-final answer, not an error; the Apply record is for the later terminal delivery, not this first return.
		return proto.TextResult(outcome.Text, false)
	}
	applyMu.Lock()
	ranApply, ranDoOK, gotDoText, gotApplyErr := applyRan, doSucceeded, doText, applyErr
	applyMu.Unlock()
	if ranDoOK {
		// Apply reached mcp_tools.do and the program returned its text. Return that text verbatim as the approved
		// result with IsError=false even when the extension's prose happens to start with the denial sentence: the
		// program's text is extension-controlled data, never a terminal classification signal.
		return proto.TextResult(gotDoText, false)
	}
	if ranApply && gotApplyErr != nil && (errors.Is(gotApplyErr, approval.ErrStale) || errors.Is(gotApplyErr, approval.ErrNotApplied)) {
		// The production coordinator converts a recheck sentinel into terminal prose with a nil error
		// (approval_resolve.go); the captured Apply error still carries it. Map the definite no-write revision to the
		// slice's fixed wording, matching the non-swallowed stub/legacy path above.
		return proto.TextResult(name+": nothing was applied; correct the request or ask for a fresh approval before retrying", true)
	}
	// No successful do and no swallowed recheck sentinel: the owner declined (the coordinator may append an owner
	// note after op.Denied), the card expired or went unanswered (the coordinator may wrap the text with the approval
	// id and status), or the card was cancelled. mcp_tools.do never ran; report the coordinator's honest text as an
	// error so the model does not retry unless the owner asks again.
	return proto.TextResult(name+": "+outcome.Text, true)
}

func mcpWritePayloadHash(extID, toolName string, args json.RawMessage) string {
	target := visiblewrite.NewPayloadTarget(visiblewrite.ChannelGeneric, extID)
	return visiblewrite.CanonicalToolRawJSONPayloadHash(toolName, args, target)
}

func verifyMCPWritePayloadHash(extID, toolName, approvedHash string, sentArgs json.RawMessage) error {
	return visiblewrite.VerifyPayloadHash(approvedHash, mcpWritePayloadHash(extID, toolName, sentArgs))
}

// attachMCPToolCallContext copies the calling conversation's context onto an mcp_tools.call/describe params, as
// callMCPTool does for assistant calls, so the program can apply the same scene rules.
func attachMCPToolCallContext(ctx context.Context, params *wire.MCPToolCallParams) {
	cc, ok := connector.CallContextOf(ctx)
	if !ok {
		return
	}
	params.Categories = cc.Categories
	params.ConversationID = wire.ConnectorConversationID(cc.ConversationID)
	params.OriginDeviceID = wire.ConnectorOriginDeviceID(cc.OriginDeviceID)
}

// attachMCPWriteDoContext copies the snapshot of the original calling conversation's context onto do params. The
// snapshot is taken before the card waits because the final Apply can run under the later owner-resolution context
// (after a clarification or detach), which carries no connector CallContext; the write must still be attributed to
// the conversation that asked for it.
func attachMCPWriteDoContext(cc connector.CallContext, ok bool, params *wire.MCPToolDoParams) {
	if !ok {
		return
	}
	params.Categories = slices.Clone(cc.Categories)
	params.ConversationID = wire.ConnectorConversationID(cc.ConversationID)
	params.OriginDeviceID = wire.ConnectorOriginDeviceID(cc.OriginDeviceID)
}

// recheckMCPWriteOffer is the Apply-time recheck approval.Operation requires immediately before changing anything.
// callMCPWrite built its card from an offeredTool snapshot at call time; while the owner reads the card or asks a
// question the live registry can change: the contribution can be switched off, the package upgraded or its manifest
// replaced (new version, access or declaration), the same version uninstalled and reinstalled (a new installation
// identity), its configuration saved (bumps Record.UpdatedAt and restarts the program), or the name taken by another
// offer. It re-resolves the tool from the live registry and verifies the EXACT extension revision the card described
// (sameExtensionRevision: id, installed/effective manifest identity, version and the InstalledAt/UpdatedAt
// timestamps — Persona treats InstalledAt as installation identity), the exact write contribution, and that the
// live runtime handle is the process launched for the fresh record revision (hubExtension.recordUpdatedAt). A
// mismatch returns approval.ErrStale (the card no longer proposes the current action/installation); a missing program
// returns approval.ErrNotApplied (the offer is still current but its program is unavailable); the prepared-approval
// coordinator and callMCPWrite map both to a "nothing was applied; ask for a fresh approval" result. On success it
// returns the live process so Apply never calls the handle captured at call time.
func (h *Manager) recheckMCPWriteOffer(ctx context.Context, captured offeredTool) (*host.Proc, error) {
	name := string(captured.item.ID)
	fresh, ok := h.offered(ctx, name, true)
	if !ok {
		return nil, fmt.Errorf("%w: tool %s is no longer offered to the assistant", approval.ErrStale, name)
	}
	curRec, oldRec := fresh.ext.Record, captured.ext.Record
	// Compare the whole extension revision, not just id+version: a same-version uninstall/reinstall gets a new
	// InstalledAt (and package/code), and a config save bumps UpdatedAt and restarts the program while id, version
	// and the mcp_tools item can stay byte-identical. The manifests are published immutable and shared by snapshots,
	// so sameExtensionRevision's pointer equality also catches a replaced manifest.
	if !sameExtensionRevision(captured.ext, fresh.ext) {
		return nil, fmt.Errorf("%w: %s's installation changed after the card was prepared: the card described %s@%s (installed %s, updated %s) but the live offer is %s@%s (installed %s, updated %s)",
			approval.ErrStale, name,
			oldRec.ID, oldRec.Version, formatMCPWriteRevisionTime(oldRec.InstalledAt), formatMCPWriteRevisionTime(oldRec.UpdatedAt),
			curRec.ID, curRec.Version, formatMCPWriteRevisionTime(curRec.InstalledAt), formatMCPWriteRevisionTime(curRec.UpdatedAt))
	}
	if fresh.item.ID != captured.item.ID || fresh.item.Access != captured.item.Access || fresh.item.Access == wire.MCPToolAccessRead {
		return nil, fmt.Errorf("%w: contribution %s is no longer the approved write tool", approval.ErrStale, name)
	}
	if !sameMCPWriteContribution(fresh.item, captured.item) {
		return nil, fmt.Errorf("%w: contribution %s changed after the card was prepared", approval.ErrStale, name)
	}
	hp := h.extensions.get(curRec.ID)
	if hp == nil || hp.proc == nil {
		return nil, fmt.Errorf("%w: extension %s's program is not available", approval.ErrNotApplied, curRec.ID)
	}
	// The selected runtime must be the process started for the freshly offered record revision. A handle whose
	// recordUpdatedAt lags the record (a config/reinstall restart still in flight, or a runtime replaced out of
	// band) is a different execution than the one the card described; fail closed as stale instead of invoking it.
	if !hp.recordUpdatedAt.Equal(curRec.UpdatedAt) {
		return nil, fmt.Errorf("%w: extension %s's running program is for record revision %s but the live offer is revision %s",
			approval.ErrStale, curRec.ID, formatMCPWriteRevisionTime(hp.recordUpdatedAt), formatMCPWriteRevisionTime(curRec.UpdatedAt))
	}
	return hp.proc, nil
}

// formatMCPWriteRevisionTime renders a revision timestamp for a stale-recheck message. Zero times render as "-" so a
// built-in/hub.json package without install timestamps stays readable.
func formatMCPWriteRevisionTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// sameMCPWriteContribution reports whether the live manifest item is the exact contribution the card was built from.
// The input schema is compared as its raw JSON bytes; a replaced declaration (description, agents flag or schema)
// makes the pending card stale even when id, access and version happen to match.
func sameMCPWriteContribution(a, b wire.MCPToolItem) bool {
	return a.ID == b.ID && a.Access == b.Access && a.Agents == b.Agents &&
		a.Description == b.Description && bytes.Equal(a.InputSchema, b.InputSchema)
}

// mcpWriteCallError maps a describe/do dispatch failure to model-facing text with the tool name, keeping a program
// RPC error's message (as callMCPTool does) and otherwise the host/Go error. Model-facing tool errors stay English
// in code, like connector errors.
func mcpWriteCallError(name string, err error) proto.ToolResult {
	var re *rpc.Error
	if errors.As(err, &re) {
		return proto.TextResult(name+": "+re.Message, true)
	}
	return proto.TextResult(name+": "+err.Error(), true)
}

// A mixed contribution remains write-capable at install and dispatch. Only
// a closed request shape in a known general owner conversation can skip a card.
func mixedRead(ctx context.Context, t offeredTool, args, raw json.RawMessage, d wire.MCPToolDescribeResult) bool {
	main, guest, scoped := connector.ToolCallScopeOf(ctx)
	cc, known := connector.CallContextOf(ctx)
	if !scoped || !main || guest || !known || cc.Categories == nil || len(cc.Categories) > 0 || cc.Track != "main" || cc.ConversationID == "" {
		return false
	}
	item := t.item
	if item.Access != wire.MCPToolAccessMixed || item.Sensitivity != "" && item.Sensitivity != "normal" || item.Audience != "" || !d.ReadOnly || connector.HasRepeatedField(raw) || connector.HasRepeatedField(args) {
		return false
	}
	if connector.WriteVerb(string(item.ID)) != "" || connector.WriteVerb(d.Summary) != "" {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 2 || string(fields["read_only"]) != "true" || fields["summary"] == nil {
		return false
	}
	var input map[string]string
	if json.Unmarshal(args, &input) != nil || len(input) != 1 {
		return false
	}
	switch input["action"] {
	case "list", "get", "search", "status", "view":
		return true
	}
	return false
}
