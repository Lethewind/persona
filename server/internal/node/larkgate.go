package node

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/execpolicy"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/larkgate"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/secgate/cmdrules"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// The assistant's skills call HTTP APIs as the user through commands (`<command> METHOD PATH [BODY]`, the
// command gates the hub hands over: plugins' assistant.gate, docs/extensions/extensions.md "Assistant") and through lark-cli. Every Bash
// call of the assistant passes a PreToolUse hook that reads the command (docs/assistant/assistant.md):
//
//   - only gated calls (and a few output filters): each call goes by its gate's rules (the first match: allow, confirm
//     on the phone first with method, path and body on the card, or deny; none matching is confirmed); lark-cli's
//     by its own risk level (larkcligate.go). An owner's local, non-Inbox Full access (bypass)
//     conversation gets no cards at all (#25228): what would ask is let through, while deny rules, secret denials,
//     Inbox limits and requests the gate cannot bind still refuse. Non-Lark commands such as
//     rm, git and tee remain outside this gate. Local redirect targets do not change a call's classification.
//     Opaque execution requires confirmation when the
//     command text names the CLI (including paths or interpreter code), or an expansion supplies
//     a command name. A script file with no CLI name in the command text is outside this gate:
//     its contents may still invoke the CLI. This residual risk is accepted; we do not read scripts.
//     Explicit deny and space rules take priority.
//   - anything naming a gate's secret, a process's environ, curl / wget at a gate's API, or curl flags that would
//     print or redirect the credentials: denied.
//   - anything else: no decision; the usual permission flow applies, including its bypass mode.

// larkCall is one gated command's or lark-cli's invocation read off a Bash command.

// larkVerdict: what the gate makes of a whole Bash command.

// larkGate decides an assistant Bash call (see the top of the file); nil leaves it to the usual permission flow.
func (n *Node) larkGate(ctx context.Context, in hookInput, ix proto.Interaction) (any, error) {
	var a struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(in.ToolInput, &a) != nil || a.Command == "" {
		return nil, nil
	}
	out, err := n.larkCheckOutcome(ctx, string(in.SessionID), in.Cwd, a.Command, ix)
	if err != nil || out.decision == "" {
		return nil, err
	}
	if out.decision == "allow" && out.card.Kind != proto.LarkThroughCard {
		if guest, _, _, _, _ := n.guestSessionInfo(string(in.SessionID), in.Cwd); guest {
			return nil, nil
		}
	}
	return preToolDecision(out.decision, out.reason), nil
}

// larkCheckOutcome carries the full decision details from larkCheckOutcome for callers that apply edited text or
// distinguish detached pending waits, explicit user denials with notes, and configured rule denials.
type larkCheckOutcome struct {
	decision   string
	reason     string
	card       proto.LarkLetThrough
	editedText string
	editedFrom string
	pending    bool
	dismiss    bool
	approvalID string
	reasonCode string
	userDenied bool
	userNote   string
}

// larkCheck is the gate itself, for any agent: "allow" / "deny" with the reason to give the model, or "" when the
// command is not the gate's to decide (the usual permission flow). Writes are confirmed on the phone here, so a
// "deny" may carry the user's own words. Claude reaches it through the Bash PreToolUse hook (larkGate), Codex through
// the app-server's command approvals (assistant_codex_approve.go).
func (n *Node) larkCheck(ctx context.Context, session, cwd, command string, ix proto.Interaction) (string, string, error) {
	out, err := n.larkCheckOutcome(ctx, session, cwd, command, ix)
	return out.decision, out.reason, err
}

func (n *Node) larkCheckOutcome(ctx context.Context, session, cwd, command string, ix proto.Interaction) (larkCheckOutcome, error) {
	out, err := n.larkCheckOutcomeCore(ctx, session, cwd, command, ix)
	if err != nil || out.decision == "deny" || out.card.Kind == proto.LarkThroughCard {
		return out, err
	}
	mode, _ := n.modesOf(session)
	if tout, handled, terr := n.taintPivotOutcome(ctx, session, cwd, command, mode, ix); handled || terr != nil {
		return tout, terr
	}
	return out, nil
}

func (n *Node) larkCheckOutcomeCore(ctx context.Context, session, cwd, command string, ix proto.Interaction) (larkCheckOutcome, error) {
	// Cwd on the eventual card may be normalized to the conversation's display
	// directory. Keep the actual execution directory separately for the
	// manager's exact-call continuation fingerprint.
	ix.ExecutionCwd = cwd
	ix.OutwardWrite = false
	ix.MessagePreview = nil // only the node's own parse of this command may fill it
	snapshot := n.policySnapshot(ctx)
	cfg := snapshot.Config()
	if slices.ContainsFunc(cfg.Gates, func(g proto.CommandGate) bool { return g.Auth != nil }) {
		n.gates() // the proxy goes by this Node's config from now on (a resident node's next connection)
	}
	inSpace := n.gates().spaceSession(session) || identity.InSpace(cwd)
	remote := n.isRemoteRuntimeSession(session)
	guest, _, _, _, _ := n.guestSessionInfo(session, cwd)
	confirmWrites := inSpace || remote || guest || n.taintEnforcesSession(session)
	mode, _ := n.modesOf(session)
	bypassAssistant := !confirmWrites && mode == proto.ModeBypass && n.isAssistantSession(session)
	origin, launchCwd := n.assistantOriginCwd(session)
	access := larkgateport.AccessFor(mode, bypassAssistant, confirmWrites, origin == originInbox)
	bypass := access.Bypass()
	effectivePolicy := cfg.Policy
	if n.assistantLarkInvalid() {
		effectivePolicy = proto.CommandGatePolicy{}
	}
	// ownerLocalCustomRules clamps custom rules strictly to owner, local, non-space, non-remote, non-guest,
	// non-Inbox Assistant conversations while the node's gate config is valid.
	ownerLocalCustomRules := len(effectivePolicy.Rules) > 0 &&
		access.LocalNonInbox() &&
		!n.assistantLarkInvalid() && n.isAssistantSession(session)
	writeBoundary := n.writeBoundaryBash(ctx, snapshot, session, cwd, command)
	writeRestricted := writeBoundary.Action() == writeboundary.Confirm || writeBoundary.Action() == writeboundary.Deny
	downloadOpts := larkDownloadOpts{
		Remote:      remote,
		RelaxedPath: effectivePolicy.AllowLocalDownloadPaths && access.LocalNonInbox(),
		Cwd:         cwd,
		Home:        n.home,
		StateDirs:   []string{n.dir, identity.DataDir(n.home)},
		SecretCheck: n.inboxSecretPathDeniedIn,
	}
	// Only bypass reads file-driven read loops and notes through path variables as what they are (#15860): every
	// other mode keeps the usual reading and its cards.
	v := classifyLarkRelaxedWithPolicy(command, cfg.Gates, cwd, n.larkCLIRisk(cfg), n.larkTrustedPATH(cfg), bypass, downloadOpts)
	analysisCommand := v.AnalysisCommand
	if n.assistantLarkInvalid() && (len(v.Calls) > 0 || len(v.Unread) > 0 || v.Unknown || v.CliWrite) {
		return larkCheckOutcome{decision: "deny", reason: i18n.T(i18n.From(ctx), "node-larkgate.refresh_unavailable")}, nil
	}
	g, write, knownGateWrite := gateWriteDepth(cfg.Gates, analysisCommand, 0)
	// A local CLI query has no proxy backstop. In isolated sessions and
	// opaque pipelines retain the original unknown-command approval path.
	if (confirmWrites || origin == originInbox || v.Other || v.Unsure || v.Dynamic || v.Unparsed || v.Unknown) && slices.ContainsFunc(v.Calls, func(c larkCall) bool { return c.LocalQuery }) {
		v.Other, v.Unknown = true, true
	}
	// Custom allow rules are strictly a static safe allowlist: any dynamic/unknown/unparsed/unsure command,
	// untrusted executable-environment override (PATH/LD_*/DYLD_*), plan mode, or command touching a gated
	// connector is ineligible (skipped so later deny/confirm rules still run).
	allowEligible := mode != proto.ModePlan &&
		!v.Unknown && !v.Dynamic && !v.Unparsed && !v.Unsure && !v.ExecutableEnv &&
		!cmdrules.TouchesGatedConnector(cfg, v, command, analysisCommand, write)
	var (
		customRuleChecked bool
		customVerdict     cmdrules.Verdict
		customRuleOK      bool
	)
	evalCustomRule := func() (cmdrules.Verdict, bool) {
		if !ownerLocalCustomRules {
			return cmdrules.Verdict{}, false
		}
		if !customRuleChecked {
			customRuleChecked = true
			customVerdict, customRuleOK = cmdrules.Match(effectivePolicy.Rules, cmdrules.NewRequest(
				command,
				analysisCommand,
				cwd,
				n.home,
				"",
				mode,
				allowEligible,
				n.inboxSecretPathDeniedIn,
			))
		}
		return customVerdict, customRuleOK
	}
	customRuleTightens := func() bool {
		verdict, ok := evalCustomRule()
		return ok && (verdict.Action() == proto.CommandGateActionDeny || verdict.Action() == proto.CommandGateActionConfirm)
	}
	if !writeRestricted && !remote && v.Deny == "" && !v.Unparsed && !v.Unsure && len(v.Calls) == 0 && len(v.Unread) == 1 && !customRuleTightens() {
		g := cfg.Gates[v.Unread[0]]
		if gateUsagePipeline(command, cfg.Gates, g.Command) {
			if launchCwd == "" && bypass && n.state != nil {
				// A local runtime records its assistant directory in session state.
				st, _ := n.state.get(session)
				launchCwd = st.Cwd
			}
			if n.hasGateUsageWrapper(launchCwd, g) {
				return larkCheckOutcome{decision: "allow", reason: "读操作"}, nil
			}
		}
	}
	if origin == originInbox && inboxLarkOutbound(cfg, v, analysisCommand) {
		return larkCheckOutcome{decision: "deny", reason: inboxLarkRefusal}, nil
	}
	if v.Deny != "" {
		return larkCheckOutcome{decision: "deny", reason: v.Deny}, nil
	}
	// Prepared CLI-only scripts defer to actual argv checks. Keep any identified
	// explicit deny here; other shell-dependent validation belongs to execution.
	if !writeRestricted && n.larkCLIRuntimeSession(session) && larkCLIOnlyCommand(cfg, v, command) {
		for _, c := range v.Calls {
			if larkDecision(cfg, c) == "deny" {
				return larkCheckOutcome{decision: "deny", reason: i18n.T(i18n.From(ctx), "node-larkgate.runtime_denied")}, nil
			}
		}
		if verdict, ok := evalCustomRule(); ok && verdict.Action() != proto.CommandGateActionAllow {
			lang := i18n.From(ctx)
			if verdict.Action() == proto.CommandGateActionDeny {
				return larkCheckOutcome{
					decision:   "deny",
					reason:     cmdrules.FormatDenyReason(lang, verdict.Rule()),
					reasonCode: "custom_rule_denied",
				}, nil
			}
			return n.confirmCustomRule(ctx, snapshot, cfg, session, ix, v, command, analysisCommand, proto.CommandGate{}, false, false, confirmWrites, verdict.Rule())
		}
		return larkCheckOutcome{}, nil
	}
	// classified: every call read off the command and nothing else in it that the gate cannot follow.
	classified := !v.Unparsed && !v.Unknown && !v.Unsure
	canBypass := func(c larkCall) bool { return larkCallCanBypass(cfg.Gates, c) }
	for _, c := range v.Calls {
		decision := larkDecision(cfg, c)
		if decision == "deny" {
			return larkCheckOutcome{decision: "deny", reason: "这个操作按配置不允许（" + c.Method + " " + c.Path + "）。"}, nil
		}
		if decision == "allow" && c.DataInQuery && c.Gate >= 0 && c.Gate < len(cfg.Gates) && !(c.FileBody && cfg.Gates[c.Gate].Auth == nil) {
			// firstLark matched the data as a request body, but curl -G sends it in the query with an empty body. A
			// body-scoped allow therefore does not authorize the actual call, especially a direct non-Auth command.
			// For Auth-less @file calls, DecideSnapshot already skips body-scoped allows and only allows
			// body-independent rules with no earlier body restriction.
			if rule, ok := firstLark(cfg.Gates[c.Gate].Rules, c); ok && len(rule.Body) > 0 {
				return larkCheckOutcome{decision: "deny", reason: "-G/--get 会把 data 移到查询并留下空请求体，实际请求不再满足按请求体放行的规则。"}, nil
			}
		}
		// Only a rule-allowed call needs no query-bound grant. A confirmation-required GET needs one too, and a non-Auth
		// script has no proxy backstop. Writes in a space or remote runtime always need confirmation. Refuse every unknown query in those cases
		// rather than confirm different bytes.
		needsConfirmation := decision != "allow" || (confirmWrites && !larkCallRead(cfg.Gates, c))
		if c.QueryUnknown && needsConfirmation {
			return larkCheckOutcome{decision: "deny", reason: "查询要在执行时才能确定，无法绑定这次确认；请把查询直接写在路径或 --url-query 参数里。"}, nil
		}
		if reason := larkInvalidClientIDReason(c); reason != "" {
			return larkCheckOutcome{decision: "deny", reason: reason}, nil
		}
		classified = classified && canBypass(c)
	}
	safe := len(v.Calls) > 0 && classified
	boundary := slices.ContainsFunc(v.Calls, func(c larkCall) bool { return !canBypass(c) })
	// Command-family grants apply only to statically bound calls. A message send is an absolute
	// confirmation boundary: it is never covered by a family and never swept in by Full access.
	staticBound := !v.Unparsed && !v.Unknown && !v.Unsure
	hasUserMessageSend := larkCallsHaveUserMessageSend(v.Calls)
	// Global family grants are an owner-local assistant convenience: spaces, remote runtimes, guests
	// and Inbox conversations confirm every write and must not persist cross-session families.
	familyScope := n.isAssistantSession(session) && access.LocalNonInbox()
	// Level 1 proxy-write hard denials inside loops/scripts must always refuse before any custom rules.
	if v.Other {
		// A write through a gate whose credentials are at the proxy goes there only as a call read off the command and
		// let through here: in a command the gate cannot follow it would be refused after the phone said yes.
		for _, c := range v.Calls {
			if !c.CLI && c.Gate >= 0 && cfg.Gates[c.Gate].Auth != nil && !larkCallRead(cfg.Gates, c) {
				return larkCheckOutcome{decision: "deny", reason: "Proxy-authenticated writes must be standalone gated calls, outside loops, scripts and substitutions."}, nil
			}
		}
		for _, g := range cfg.Gates {
			if _, write := gateWrite([]proto.CommandGate{g}, analysisCommand); write && g.Auth != nil {
				return larkCheckOutcome{decision: "deny", reason: "写操作要单独一条 `" + g.Command + " METHOD PATH [BODY]` 发：不放进循环、脚本或 $(…) 里，输出可以接 jq / head / grep，" +
					"或者用 -o 写到 /tmp。这样手机上能逐条确认，确认过的才发得出去。"}, nil
			}
		}
	}
	if writeRestricted {
		if verdict, ok := evalCustomRule(); ok && verdict.Action() == proto.CommandGateActionDeny {
			return larkCheckOutcome{decision: "deny", reason: cmdrules.FormatDenyReason(i18n.From(ctx), verdict.Rule()),
				reasonCode: "custom_rule_denied"}, nil
		}
		// Connector policy still owns outward calls. Layer 1 may tighten the
		// request but its approval never grants connector authority.
		if len(v.Calls) > 0 || len(v.Unread) > 0 || v.CliWrite || v.Unknown {
			writeBoundary = writeBoundary.AsDenied()
		}
		res, _, err := n.resolveWriteBoundary(ctx, ix, writeBoundary)
		if res.Allow != nil && *res.Allow {
			return larkCheckOutcome{decision: "allow", reason: res.Message}, err
		}
		return larkCheckOutcome{decision: "deny", reason: res.Message, reasonCode: res.Reason}, err
	}
	// Level 2: operator-defined assistant.command_gate.rules (first applicable match wins), evaluated after
	// Level 0/1 hard security redlines and before Full access auto-approve and canRelaxNonGatedBypassScript.
	if verdict, ok := evalCustomRule(); ok {
		lang := i18n.From(ctx)
		switch verdict.Action() {
		case proto.CommandGateActionDeny:
			return larkCheckOutcome{
				decision:   "deny",
				reason:     cmdrules.FormatDenyReason(lang, verdict.Rule()),
				reasonCode: "custom_rule_denied",
			}, nil
		case proto.CommandGateActionConfirm:
			return n.confirmCustomRule(ctx, snapshot, cfg, session, ix, v, command, analysisCommand, g, write, knownGateWrite, confirmWrites, verdict.Rule())
		case proto.CommandGateActionAllow:
			if bypass {
				return larkCheckOutcome{}, nil
			}
			return larkCheckOutcome{
				decision: "allow",
				reason:   cmdrules.FormatAllowReason(lang, verdict.Rule()),
			}, nil
		}
	}
	if reason := larkgate.ScriptedQueryDenial(command, v, cfg, write, bypass || remote || guest || origin == originInbox, i18n.From(ctx)); reason != "" {
		return larkCheckOutcome{decision: "deny", reason: reason}, nil
	}
	// This exception is deliberately default-only. Check it before both the mixed-command and ordinary read paths:
	// plan and bypass retain their normal permission flow even when every filter is already known to classifyLark.
	if origin == originInbox && safe && len(v.Calls) == 1 && launchCwd != "" &&
		realPath(filepath.Clean(cwd)) == realPath(filepath.Clean(launchCwd)) &&
		larkDecision(cfg, v.Calls[0]) == "allow" && larkReadFormattingPipeline(command, cfg.Gates) {
		if mode == proto.ModeDefault {
			return larkCheckOutcome{decision: "allow", reason: "读操作"}, nil
		}
		return larkCheckOutcome{}, nil
	}
	if v.Other {
		// Classified reads and ordinary writes can be mixed with non-Lark commands in bypass.
		// Unknown CLI-related execution or an expanded command name must ask; ordinary
		// interpreter calls and argument substitutions without a CLI name stay outside this gate.
		// Proxy-authenticated writes above must remain standalone so their one-use grants cannot be lost.
		opaque := v.Unknown || !classified && larkCLIRe.MatchString(analysisCommand)
		needsApproval := write || boundary || v.CliWrite || opaque
		if needsApproval && !hasUserMessageSend && !v.SuspectOutbound &&
			directDynamicName(cfg, v, analysisCommand, write || boundary || confirmWrites || origin == originInbox ||
				(command != analysisCommand && (textMentionsGateOrCLI(cfg.Gates, command) || shellDisallowsDirectDynamic(command)))) &&
			n.directSession(session) {
			return larkCheckOutcome{}, nil
		}
		action, grant := access.Mixed(safe, needsApproval, hasUserMessageSend, v.SuspectOutbound)
		switch action {
		case proto.CommandGateActionAllow:
			n.observeCLIWrites(session, cfg.Gates, v.Calls)
			if grant {
				n.grantGateCalls(snapshot, cfg, session, v.Calls, proto.LarkLetThrough{Kind: proto.LarkThroughBypass})
				return larkCheckOutcome{decision: "allow", reason: "Full access allows this command."}, nil
			}
			return larkCheckOutcome{decision: "allow", reason: "Conversation permission mode allows these classified calls."}, nil
		case proto.CommandGateActionConfirm:
			if !v.SuspectOutbound && canRelaxNonGatedBypassScript(effectivePolicy, cfg, v, command, analysisCommand, bypass, origin, write, boundary) {
				return larkCheckOutcome{}, nil
			}
			ix.Kind = proto.IxPermission
			title := wholeCommandTitle(cfg.Gates, v, analysisCommand, g, write)
			if title != "" {
				ix.GatedCommand = summarizeGatedCommand(cfg.Gates, v, command)
				ix.ToolName, ix.Summary = title, gatedCommandFallback(i18n.From(ctx), ix.GatedCommand, command)
			} else {
				// Nothing in the command names a gate or lark-cli: an expansion names a command (`$A POST /api/…`),
				// which could be anything, the CLI included. Still asked, as the ordinary Bash card it is (#4890).
				ix.ToolName, ix.Summary = cmp.Or(ix.ToolName, "Bash"), prettyBody(command)
			}
			ix.WriteOperation = knownGateWrite || slices.ContainsFunc(v.Calls, larkKnownWrite)
			ix.OutwardWrite = wholeCommandOutwardWrite(cfg.Gates, v, write, title)
			ix.MessagePreview = n.larkMessagePreviewForVerdict(ctx, cfg, v)
			describeLarkDownloadApproval(&ix, cfg.Gates, v, command, write, i18n.From(ctx))
			if familyScope && !confirmWrites {
				ix.FamilyKeys = larkFamilyKeys(v.Calls, staticBound)
			}
			out, err := n.confirmLark(ctx, session, ix, nil, confirmWrites, cfg.OutboundVoiceGate == proto.OutboundVoiceGateModeStrict, title)
			if out.decision == "allow" {
				n.observeCLIWrites(session, cfg.Gates, v.Calls)
			}
			return out, err
		}
		if effectivePolicy.AllowInboxLocalReadOnlyBash &&
			access.InboxReadOnly() &&
			!n.assistantLarkInvalid() &&
			cuaBashVerdict(ctx, command) == "" &&
			opBashVerdict(command) == "" &&
			n.inboxLocalReadOnlyBash(command, cwd, launchCwd, cfg, v) {
			return larkCheckOutcome{decision: "allow", reason: "读操作"}, nil
		}
		return larkCheckOutcome{}, nil
	}
	// A conversation in a space or remote runtime has its writes confirmed each time: no rule's allow, no "Always allow for this session" (docs/assistant/health.md "Outbound").
	// Its space is the one its process was started in (assistantLarkEnv notes it, and the gate proxy goes by the same),
	// not the directory the hook says: that is where the model's last `cd` left it. A hook directory in a space
	// (the space's own or one inside it, identity.InSpace) counts too, so a mix-up can only ask more.
	// ask: the calls to confirm on the phone; covered: those "Always allow for this session" covers. Once let through
	// here, the gate proxy lets each go once (gateproxy.go).
	var ask, covered, bypassed []larkCall
	for _, c := range v.Calls {
		decision := larkDecision(cfg, c)
		if decision != "allow" && decision != "deny" && mode == proto.ModeBypass &&
			access.BypassConfirmation(c.CLI && classified && decision == "confirm", canBypass(c), larkCallUserMessageSend(c)) {
			bypassed = append(bypassed, c)
			continue
		}
		if decision == "allow" && confirmWrites && !larkCallRead(cfg.Gates, c) {
			decision = "confirm"
		}
		switch decision {
		case "deny":
			return larkCheckOutcome{decision: "deny", reason: "这个操作按配置不允许（" + c.Method + " " + c.Path + "）。"}, nil
		case "allow":
		default:
			if confirmWrites || c.IsCLIResourceDownload() || n.isAssistantSession(session) || larkCallHasVoiceHardBlocks(cfg, c) || !n.larkAlways(session, larkPattern(c)) {
				ask = append(ask, c)
			} else {
				covered = append(covered, c)
			}
		}
	}
	if len(ask) == 0 {
		n.grantGateCalls(snapshot, cfg, session, bypassed, proto.LarkLetThrough{Kind: proto.LarkThroughBypass})
		n.grantGateCalls(snapshot, cfg, session, covered, proto.LarkLetThrough{Kind: proto.LarkThroughAlways}) // "Always allow for this session" covers them
		if v.Unsure && !bypass {
			return larkCheckOutcome{}, nil // reads, but $(…) could run anything: the usual flow asks about the whole command
		}
		n.observeCLIWrites(session, cfg.Gates, v.Calls)
		if len(bypassed) > 0 {
			return larkCheckOutcome{decision: "allow", reason: "Conversation permission mode allows these classified calls."}, nil
		}
		return larkCheckOutcome{decision: "allow", reason: "读操作"}, nil
	}
	// Only a single fully classified send reaches this path, after all denials.
	if snapshot.Verified() && familyScope && !confirmWrites && mode != proto.ModePlan && ix.ContinueApprovalID == "" && larkPreviewVerdictEligible(v) && !v.SuspectOutbound && larkPreviewCallStatic(ask[0]) && !ask[0].CLI && hasUserMessageSend && !larkCallHasVoiceHardBlocks(cfg, ask[0]) {
		if proof, ok := n.matchBatch(ctx, snapshot.Generation(), session, cfg.Gates[ask[0].Gate], ask[0], false); ok {
			return larkCheckOutcome{decision: "allow", card: proof}, nil
		}
	}
	title := callTitle(cfg.Gates, ask[0])
	ix.Kind, ix.ToolName = proto.IxPermission, cmp.Or(title, "Bash")
	ix.GatedCommand = summarizeGatedCommand(cfg.Gates, v, command)
	lang := i18n.From(ctx)
	if ix.GatedCommand.Risk == proto.GatedCommandUnknown {
		ix.Summary = gatedCommandFallback(lang, ix.GatedCommand, command)
	} else {
		contexts := n.larkCardContexts(ctx, cfg, ask)
		ix.Summary = larkSummaryWithContext(cfg.Gates, ask, contexts, lang)
		if larkPreviewVerdictEligible(v) && len(ask) == 1 && ask[0].Gate == v.Calls[0].Gate && larkPreviewCallStatic(ask[0]) {
			ix.MessagePreview = larkMessagePreviewForCalls(cfg, ask, contexts)
		}
	}
	ix.WriteOperation = slices.ContainsFunc(ask, larkKnownWrite)
	remember := ask
	if confirmWrites || bypass || slices.ContainsFunc(ask, larkCall.IsCLIResourceDownload) ||
		slices.ContainsFunc(ask, func(c larkCall) bool { return larkCallHasVoiceHardBlocks(cfg, c) }) {
		// The download's destination is a flag, outside the route-based remembered scope; hard-blocked drafts never cache Always.
		remember = nil
	} else {
		// The outbound-message red line is absolute for every actor: such a call is confirmed on every use and can
		// never be persisted as a session "Always allow" key, even in default mode or for the documented --as bot
		// shortcut. The remembered key is route-only (larkPattern drops flags, so it carries no --as actor); keeping
		// a bot-send route key could otherwise be replayed by a later `--as user` call of the same shortcut. The
		// one-time execution grant still mints from ask below; only the remembered subset excludes every emit.
		remember = slices.DeleteFunc(slices.Clone(remember), larkCallOutboundMessage)
	}
	// The hub remembers these routes for assistant conversations and checks them again on every call.
	ix.AlwaysKeys = nil
	for _, c := range remember {
		if k := "lark:" + larkPattern(c); !slices.Contains(ix.AlwaysKeys, k) {
			ix.AlwaysKeys = append(ix.AlwaysKeys, k)
		}
	}
	// Coarse binary-plus-domain grants persist across conversations. The helper drops every message-send
	// call and returns nil for a card that mixes one in, so a family can never cover a send.
	if familyScope && !confirmWrites {
		ix.FamilyKeys = larkFamilyKeys(ask, staticBound)
	}
	ix.OutwardWrite = slices.ContainsFunc(ask, func(c larkCall) bool { return larkCallOutwardWrite(cfg.Gates, c) })
	describeLarkDownloadApproval(&ix, cfg.Gates, v, command, false, lang)
	out, err := n.confirmLark(ctx, session, ix, remember, confirmWrites, cfg.OutboundVoiceGate == proto.OutboundVoiceGateModeStrict, ix.ToolName)
	if out.decision == "allow" {
		// When the owner changed editable_text, never mint an unedited grant for the original body: the edit path
		// validates the replacement and mints only the single edited/rewrite grant, leaving zero TOCTOU window.
		// When a detached retry already carries the exact edited text (matched EditedFingerprint, carrying editedFrom),
		// pin the exact JSON body (including literal '$') and preserve EditedFrom without double-rewriting.
		if ix.EditableText == "" || out.editedText == "" || out.editedText == ix.EditableText {
			if ix.EditableText != "" && out.editedText != "" && out.editedText == ix.EditableText && out.editedFrom != "" &&
				len(ask) == 1 && !ask[0].CLI && ask[0].Gate >= 0 && ask[0].Gate < len(cfg.Gates) && cfg.Gates[ask[0].Gate].Auth != nil {
				if err := n.grantEdited(snapshot, cfg, session, ask[0], nil, out.card); err != nil {
					return larkCheckOutcome{decision: "deny", reason: err.Error()}, nil
				}
			} else {
				n.grantGateCalls(snapshot, cfg, session, ask, out.card)
			}
		}
		n.grantGateCalls(snapshot, cfg, session, bypassed, proto.LarkLetThrough{Kind: proto.LarkThroughBypass})
		n.grantGateCalls(snapshot, cfg, session, covered, proto.LarkLetThrough{Kind: proto.LarkThroughAlways})
		n.observeCLIWrites(session, cfg.Gates, v.Calls)
	}
	return out, err
}

// confirmCustomRule raises a confirmation card for a matched custom command_gate rule with action "confirm".
// When the command also contains parsed gated calls that require one-use proxy grants, it mints grants upon
// approval (respecting the editable_text guard so edited sends only mint their rewritten grant).
func (n *Node) confirmCustomRule(
	ctx context.Context, snapshot execpolicy.Snapshot,
	cfg proto.AssistantLark,
	session string,
	ix proto.Interaction,
	v larkVerdict,
	command, analysisCommand string,
	g proto.CommandGate,
	write, knownGateWrite, confirmWrites bool,
	rule proto.CommandGateRule,
) (larkCheckOutcome, error) {
	lang := i18n.From(ctx)
	ix.Kind = proto.IxPermission
	ix.AlwaysKeys = nil
	title := wholeCommandTitle(cfg.Gates, v, analysisCommand, g, write)
	if title == "" && len(v.Calls) > 0 {
		title = callTitle(cfg.Gates, v.Calls[0])
	}
	ix.ToolName = cmp.Or(title, cmp.Or(ix.ToolName, "Bash"))
	ix.Summary = cmdrules.FormatConfirmSummary(lang, rule, command)
	if title != "" {
		ix.GatedCommand = summarizeGatedCommand(cfg.Gates, v, command)
	}
	ix.WriteOperation = knownGateWrite || slices.ContainsFunc(v.Calls, larkKnownWrite)
	ix.OutwardWrite = wholeCommandOutwardWrite(cfg.Gates, v, write, title)
	ix.MessagePreview = n.larkMessagePreviewForVerdict(ctx, cfg, v)
	out, err := n.confirmLark(ctx, session, ix, nil, confirmWrites, cfg.OutboundVoiceGate == proto.OutboundVoiceGateModeStrict, title)
	if err != nil || out.decision != "allow" {
		return out, err
	}
	if len(v.Calls) > 0 && (ix.EditableText == "" || out.editedText == "" || out.editedText == ix.EditableText) {
		if ix.EditableText != "" && out.editedText != "" && out.editedText == ix.EditableText && out.editedFrom != "" &&
			len(v.Calls) == 1 && !v.Calls[0].CLI && v.Calls[0].Gate >= 0 && v.Calls[0].Gate < len(cfg.Gates) && cfg.Gates[v.Calls[0].Gate].Auth != nil {
			if err := n.grantEdited(snapshot, cfg, session, v.Calls[0], nil, out.card); err != nil {
				return larkCheckOutcome{decision: "deny", reason: err.Error()}, nil
			}
		} else {
			n.grantGateCalls(snapshot, cfg, session, v.Calls, out.card)
		}
	}
	n.observeCLIWrites(session, cfg.Gates, v.Calls)
	return out, nil
}

func (n *Node) observeCLIWrites(session string, gates []proto.CommandGate, calls []larkCall) {
	if n.larkCLIRuntimeSession(session) {
		return
	}
	for _, c := range calls {
		if c.CLI && !larkCallRead(gates, c) {
			larkgateport.ObserveLarkCLIWrite(c.Method, c.Path, c.Args, c.Body, n.logf)
		}
	}
}

// grantGateCalls lets calls larkCheck let through for session go once through the gate proxy: those of gates with
// Auth (lark-cli and the others carry their own credentials). through is how they were let through, which the proxy
// tells the manager once the API has taken one (the sent-as-user ledger).

// canRelaxNonGatedBypassScript implements the opt-in file-only relax_non_gated_bypass_scripts policy.
// It applies only to local, non-Inbox, non-space, non-remote, non-guest bypassPermissions assistant sessions
// (and never while the node's gate cache is invalidated, where effectivePolicy is zeroed).
// All four hard redlines remain strictly enforced: credential/config denials, outward writes and gate writes,
// explicit deny/confirm rules, and origin:inbox boundaries are never relaxed.
func canRelaxNonGatedBypassScript(
	policy proto.CommandGatePolicy,
	cfg proto.AssistantLark,
	v larkVerdict,
	rawCommand, analysisCommand string,
	bypass bool,
	origin string,
	gateWriteFound, boundary bool,
) bool {
	return larkgate.CanRelaxNonGatedBypassScript(policy, cfg, v, rawCommand, analysisCommand, bypass, origin, gateWriteFound, boundary)
}

func (n *Node) grantGateCalls(snapshot execpolicy.Snapshot, cfg proto.AssistantLark, session string, calls []larkCall, through proto.LarkLetThrough) {
	for _, c := range calls {
		if c.QueryUnknown {
			continue // rule-allowed calls need no grant; larkCheck refused every confirmation-required unknown query
		}
		if !c.CLI && c.Gate >= 0 && c.Gate < len(cfg.Gates) && cfg.Gates[c.Gate].Auth != nil {
			n.gates().issue(snapshot, cfg.Gates[c.Gate], session, c, through, time.Now())
		}
	}
}

// larkKnownWrite is display-routing metadata, not the execution gate's
// conservative "not known to be a read" classification. The rule lives with the
// engine in internal/larkgate (W10-1d2).
func larkKnownWrite(c larkCall) bool { return larkgate.LarkKnownWrite(c) }

var (
	larkCLIKnownWrites     = larkgate.LarkCLIKnownWrites
	gateLiteralWriteMethod = lazyre.New(`(?i)(POST|PUT|PATCH|DELETE)\b`)
)

// gateWrite: a gated command (or its script) called with a method that is not a read, anywhere in a command.
func gateWrite(gates []proto.CommandGate, command string) (proto.CommandGate, bool) {
	g, write, _ := gateWriteDepth(gates, command, 0)
	return g, write
}

func gateWriteDepth(gates []proto.CommandGate, command string, depth int) (proto.CommandGate, bool, bool) {
	return larkgate.GateWriteDepth(gates, command, depth)
}

// gateWriteRes caches gateWrite's regexp by its alternation of names: gates come from config, so there are few.
var gateWriteRes sync.Map // string -> *regexp.Regexp

// gateWriteRe matches one of names (an alternation of quoted names) called with a write method.
func gateWriteRe(names string) *regexp.Regexp { return larkgate.GateWriteRe(names) }

// callTitle is what the phone card names as the place a call acts on.
func callTitle(gates []proto.CommandGate, c larkCall) string { return larkgate.CallTitle(gates, c) }

// wholeCommandReads checks the calls the gate identified for outward-write routing. The card's display risk
// separately accounts for parts of the whole command the gate could not classify.
func wholeCommandReads(gates []proto.CommandGate, v larkVerdict, write bool) bool {
	return larkgate.WholeCommandReads(gates, v, write)
}

// wholeCommandTitle is what a whole-command card names as the place the command acts on, from what the command
// shows: the gate it writes through (g, write: gateWrite's), lark-cli named in it, or a gate call read off it. ""
// when it shows none of them: the card names no service then (#4890).
func wholeCommandTitle(gates []proto.CommandGate, v larkVerdict, command string, g proto.CommandGate, write bool) string {
	return larkgate.WholeCommandTitle(gates, v, command, g, write)
}

// confirmLark asks the phone after larkCheck has applied the permission mode and action classification.
// Always grants cover routes, not whole commands. title is what the card names as the place it acts on, for the
// reason a refusal gives the model ("" for a card that names none).
// When it allows, card is how: the card, with who answered it, or that "Always allow" covered it (the manager's
// answer says it kept one).
func (n *Node) confirmLark(ctx context.Context, session string, ix proto.Interaction, ask []larkCall, confirmWrites, voiceGateStrict bool, title string) (larkCheckOutcome, error) {
	if confirmWrites {
		ix.AlwaysKeys, ix.FamilyKeys = nil, nil
	}
	if ix.ID == "" { // a gated tool's card has none yet: the ledger names the card by it
		ix.ID = "ix_" + randHex(6)
	}
	ix.Detachable = n.state != nil && n.isAssistantSession(session)
	res, ok, err := n.ask(ctx, ix)
	if err != nil {
		return larkCheckOutcome{}, err
	}
	if ix.ContinueApprovalID != "" && res.ApprovalID != string(ix.ContinueApprovalID) {
		return larkCheckOutcome{decision: "deny", dismiss: true}, nil
	}
	if !ok || res.Allow == nil || !*res.Allow {
		dismissed := res.Dismiss || res.Cancel || res.Allow == nil || !ok
		msg := strings.TrimSpace(res.Message)
		if msg == "" {
			switch {
			case res.Pending:
				msg = approvalops.WaitingText + " The command was not executed."
			case dismissed:
				msg = "审批已取消或未完成，没有执行，请勿自动重试。"
			case title != "":
				msg = "用户没有同意这个" + title + "写操作，没有执行。"
			default:
				msg = "用户没有同意执行这条命令，没有执行。"
			}
		}
		out := larkCheckOutcome{
			decision:   "deny",
			reason:     msg,
			pending:    res.Pending,
			dismiss:    dismissed,
			approvalID: res.ApprovalID,
			reasonCode: res.Reason,
		}
		if ok && res.UserDenied() && !res.Pending {
			out.userDenied = true
			out.userNote = strings.TrimSpace(res.Message)
		}
		return out, nil
	}
	// Assistant conversations consult the hub on every call, including after revocation; hard confirm-writes and strict voice-lint hard-block boundaries never remember.
	hasVoiceHardBlocks := ix.HasVoiceLintHardBlocks() || (voiceGateStrict && ix.EditableText != "" && len(voicelint.LintMessage(ix.EditableText, voicelint.WithHardBlocksOnly()).HardBlocks) > 0)
	if res.Always && !confirmWrites && !hasVoiceHardBlocks && !n.isAssistantSession(session) {
		for _, c := range ask {
			n.rememberLarkAlways(session, larkPattern(c))
		}
	}
	approvalID := ix.ID
	if res.ApprovalID != "" {
		approvalID = res.ApprovalID
	}
	card := proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: approvalID, AnsweredBy: res.AnsweredBy}
	if res.Remembered { // the manager answered from an "Always allow" it kept: no card was answered for this one
		card = proto.LarkLetThrough{Kind: proto.LarkThroughAlways}
	}
	editedText := ""
	editedFrom := ""
	if ix.EditableText != "" && res.EditedText != "" && !res.Remembered {
		editedText = res.EditedText
		if res.EditedFrom != "" && res.EditedFrom != res.EditedText {
			editedFrom = res.EditedFrom
			card.EditedFrom = editedFrom
		}
		if res.EditReason.Valid() {
			card.EditReason = res.EditReason
		}
	}
	return larkCheckOutcome{
		decision:   "allow",
		reason:     "用户在手机上同意了",
		card:       card,
		editedText: editedText,
		editedFrom: editedFrom,
		approvalID: res.ApprovalID,
	}, nil
}

func larkCallHasVoiceHardBlocks(cfg proto.AssistantLark, c larkCall) bool {
	return larkgate.LarkCallHasVoiceHardBlocks(cfg, c)
}

func preToolDecision(decision, reason string) any {
	return map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": decision, "permissionDecisionReason": reason,
	}}
}

func (n *Node) larkAlways(session, pattern string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.larkAllowed[session+" "+pattern]
}

func (n *Node) rememberLarkAlways(session, pattern string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.larkAllowed == nil {
		n.larkAllowed = map[string]bool{}
	}
	n.larkAllowed[session+" "+pattern] = true
}

// assistantLark asks the hub for the assistant's Lark config (gate rules, lark-cli, plugins' command gates), at
// most once a minute (it may change). An ordinary refresh outage keeps the last good config; an explicit invalidation or
// transport replacement instead leaves deny-only metadata until pullAssistantLark commits a fresh response.
func (n *Node) assistantLark(ctx context.Context) proto.AssistantLark {
	cfg, _ := n.assistantLarkKnown(ctx)
	return cfg
}

// assistantLarkKnown is assistantLark, and whether that configuration is one fetched from the manager and still
// current: false for the empty one of a node that has fetched none yet and for one invalidated since. Both come from
// the same read of the cache, so a check made on them holds for the configuration it uses.
func (n *Node) assistantLarkKnown(ctx context.Context) (proto.AssistantLark, bool) {
	snap := n.policySnapshot(ctx)
	return snap.Config(), snap.Verified()
}

func (n *Node) policySnapshot(ctx context.Context) execpolicy.Snapshot {
	n.observeAssistantLarkTransport()
	snap := n.policy.Snapshot()
	if time.Since(snap.FetchedAt()) < time.Minute || n.peer == nil {
		return snap
	}
	return n.pullPolicy(ctx)
}

// pullAssistantLark commits a response only at the generation at which its call started. An invalidation during the
// call permits one controlled retry; a later generation change or a failed retry returns the current deny-only cache.
// Both attempts share one ten-second budget, so the retry cannot double the request latency bound.
func (n *Node) pullAssistantLark(ctx context.Context) proto.AssistantLark {
	return n.pullPolicy(ctx).Config()
}

func (n *Node) pullPolicy(ctx context.Context) execpolicy.Snapshot {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for attempt := 0; attempt < 2; attempt++ {
		before := n.policy.Snapshot()
		if n.peer == nil {
			return before
		}
		var cfg proto.AssistantLark
		err := n.peer.Call(ctx, "assistant.lark", struct{}{}, &cfg)
		n.observeAssistantLarkTransport()
		if err != nil {
			current := n.policy.Snapshot()
			if attempt == 0 && current.Generation() != before.Generation() {
				continue
			}
			n.logf("assistant: Feishu gate config from hub: %v", err)
			return current
		}
		relayGates(&cfg)
		snap, changed, ok := n.policy.Publish(before, cfg, time.Now())
		if !ok {
			if attempt == 0 {
				continue
			}
			return snap
		}
		policy, generation, _ := snap.Boundary()
		n.recordWriteBoundary(policy, snap.Sequence())
		if changed {
			go n.refreshRuntimeWriteProfiles(policy, generation)
		}
		return snap
	}
	panic("unreachable")
}

// gateRefreshInterval: how often gatePolicy asks the hub again when a gate's address is missing.
const gateRefreshInterval = 2 * time.Second

// gatePolicy is assistantLark for a request at a gate's address: when the config has no such gate, or its
// address is not in its environment yet (a gate added or re-configured on the hub after the process started), the hub is
// asked again at most every gateRefreshInterval instead of waiting out assistantLark's minute (#13540).
func (n *Node) gatePolicy(ctx context.Context, command string) execpolicy.Snapshot {
	snapshot := n.policySnapshot(ctx)
	cfg := snapshot.Config()
	missing := command == ""
	for i := range cfg.Gates {
		g := cfg.Gates[i]
		if g.Command != command {
			continue
		}
		missing = !g.Relay && g.Env[g.BaseEnv] == ""
		break
	}
	if !missing || n.peer == nil {
		return snapshot
	}
	// Both the last success and the last attempt throttle it, so an outage does not call the hub on every gate request.
	if !n.policy.BeginRefresh(time.Now(), gateRefreshInterval) {
		return snapshot
	}
	return n.pullPolicy(ctx)
}

// relayGates makes each relayed gate (proto.CommandGate.Relay, #12904) one the gate proxy stands in for: an Auth of
// its own (no header: the manager puts the credentials on the call), so that everything that holds a gate with Auth to
// the proxy (larkgate.go, larkgate_env.go, gateproxy.go) holds this one too. Its socket and token stay out of the
// assistant's process (larkgate_env.go).
func relayGates(cfg *proto.AssistantLark) {
	for i := range cfg.Gates {
		if g := &cfg.Gates[i]; g.Relay && g.BaseEnv != "" && g.Auth == nil {
			g.Auth = &proto.GateAuth{}
		}
	}
}
