package node

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func larkCLIOnlyCommand(cfg proto.AssistantLark, v larkgate.LarkVerdict, command string) bool {
	if !larkgate.LarkCLIRe.MatchString(command) || len(v.Unread) > 0 {
		return false
	}
	for _, c := range v.Calls {
		if !c.CLI {
			return false
		}
	}
	for _, g := range cfg.Gates {
		if strings.Contains(command, g.Command) {
			return false
		}
	}
	return true
}

// handleLarkCLIReadonlyCheck has no session authority and never asks for approval.
func (n *Node) handleLarkCLIReadonlyCheck(ctx context.Context, c net.Conn, req sockRequest) nodeproto.CLIApproval {
	refuse := func(key string) nodeproto.CLIApproval {
		return nodeproto.CLIApproval{Reason: i18n.T(i18n.Resolve(req.Locale).Or(i18n.Default), key)}
	}
	var in nodeproto.CLIInvocation
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		if pid, err := hookPeerPID(c); err != nil || pid <= 0 {
			return refuse("node-larkgate.runtime_denied")
		}
	}
	if req.Guest || !n.localOwner(ctx, c) ||
		len(req.Input) > 1<<20 || json.Unmarshal(req.Input, &in) != nil || !filepath.IsAbs(in.Cwd) {
		return refuse("node-larkgate.runtime_denied")
	}
	if guest, _, _, _, _ := n.guests(nil).Resolve(req.SessionID, in.Cwd); guest {
		return refuse("node-larkgate.runtime_denied")
	}
	snap := n.policySnapshot(ctx)
	cfg, gen, valid := snap.Config(), snap.Generation(), snap.Verified()
	if !valid || cfg.CLI == nil || larkgate.LarkGateRules() == nil || ctx.Err() != nil {
		return refuse("node-larkgate.readonly_unavailable")
	}
	bin := n.larkCLI().BinIn(ctx, cfg.CLI)
	if _, err := exec.LookPath(bin); !filepath.IsAbs(bin) || err != nil {
		return refuse("node-larkgate.readonly_unavailable")
	}
	if reason := larkgate.ProveLarkCLIReadOnlyArgs(cfg, in.Args, n.larkCLI().RiskIn(ctx, cfg, true), false, true); reason != "" {
		return refuse(reason)
	}
	reply := n.larkCLIReadonlyReply(ctx, cfg, gen, bin)
	if !reply.Allow {
		return refuse("node-larkgate.readonly_unavailable")
	}
	return reply
}

// Resolution and risk probes can outlive a policy refresh.
func (n *Node) larkCLIReadonlyReply(ctx context.Context, cfg proto.AssistantLark, gen uint64, bin string) nodeproto.CLIApproval {
	n.observeAssistantLarkTransport()
	snap := n.policy.Snapshot()
	if !snap.Verified() || snap.Generation() != gen ||
		larkgate.LarkGateRules() == nil || ctx.Err() != nil {
		return nodeproto.CLIApproval{}
	}
	return nodeproto.CLIApproval{Allow: true, Bin: bin, Prefix: larkgate.LarkCLIProfile(cfg.CLI)}
}

// ApproveLarkCLI uses the lease's session and latched space/remote context.
// Cwd can make restrictions stricter, never clear them. Execution stays in the shim.
func (h gateHost) ApproveLarkCLI(w http.ResponseWriter, r *http.Request, session string, space, remote bool) {
	n := h.n
	var in nodeproto.CLIInvocation
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if decoder.Decode(&in) != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid CLI arguments", http.StatusBadRequest)
		return
	}
	cfg := n.assistantLark(r.Context())
	reply := nodeproto.CLIApproval{}
	defer func() { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(reply) }()
	if n.assistantLarkInvalid() || cfg.CLI == nil || len(in.Args) == 0 {
		return
	}
	c, reason, known := larkgate.ParseLarkCLIArgs(in.Args, n.larkCLI().Risk(cfg), remote || n.isRemoteRuntimeSession(session), true)
	if reason != "" {
		reply.Reason = reason
		return
	}
	if reason := larkgate.LarkInvalidClientIDReason(c); reason != "" {
		reply.Reason = reason
		return
	}
	command := "lark-cli " + larkgateport.ShellJoinCLI(in.Args, shellQuote)
	origin, _ := n.assistantOriginCwd(session)
	if origin == originInbox && (!known || inboxLarkOutbound(cfg, larkgate.LarkVerdict{Calls: []larkgate.LarkCall{c}}, command)) {
		reply.Reason = inboxLarkRefusal
		return
	}
	decision := "confirm"
	if known {
		decision = larkgate.LarkDecision(cfg, c)
	}
	if decision == "deny" {
		reply.Reason = i18n.T(i18n.From(r.Context()), "node-larkgate.runtime_denied")
		return
	}
	// Pre-exec shim boundary: checks inherited X-Persona-Outbound-Action-ID for wrapper-spawned lark-cli doc writes.
	if reason, deny := n.docWriteRedirect(r.Context(), session, in.Cwd, command, larkgateport.NormalizeOutboundActionID(r.Header.Get("X-Persona-Outbound-Action-ID"))); deny {
		reply.Reason = reason
		return
	}
	confirmWrites := space || remote || n.isRemoteRuntimeSession(session) || identity.InSpace(in.Cwd)
	mode, _ := n.modesOf(session)
	guest, _, _, _, _ := n.guests(nil).Resolve(session, in.Cwd)
	bypass := !confirmWrites && mode == proto.ModeBypass && origin != originInbox && !guest
	if confirmWrites && (!known || !larkgate.LarkCallRead(cfg.Gates, c)) {
		decision = "confirm"
	}
	if bypass && origin != originInbox && decision != "allow" && !larkgate.LarkCallUserMessageSend(c) {
		decision = "allow" // Full access means no approval cards (#25228); deny rules and Inbox limits refused above
	}
	if decision != "allow" && n.isAssistantSession(session) && !n.isDispatchReadonly(session) && !n.taintEnforcesSession(session) &&
		larkgateport.AllowsLarkCLIApproval(cfg.Policy, mode, guest, remote || n.isRemoteRuntimeSession(session), origin == originInbox, larkgate.LarkCallUserMessageSend(c), known && larkgate.LarkCallRead(cfg.Gates, c)) {
		decision = "allow"
	}
	if decision != "allow" {
		lang := i18n.From(r.Context())
		v := larkgate.LarkVerdict{Calls: []larkgate.LarkCall{c}, Unknown: !known}
		ix := proto.Interaction{SessionID: session, Cwd: in.Cwd, ExecutionCwd: in.Cwd, Kind: proto.IxPermission, ToolName: larkgate.CallTitle(cfg.Gates, c), CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC()}
		ix.ToolInput, _ = json.Marshal(map[string]any{"command": command})
		ix.GatedCommand = larkgate.SummarizeGatedCommand(cfg.Gates, v, command)
		contexts := larkgate.LarkCardContexts(r.Context(), n, cfg, []larkgate.LarkCall{c})
		ix.Summary = larkgate.LarkSummaryWithContext(cfg.Gates, []larkgate.LarkCall{c}, contexts, lang)
		if known {
			ix.MessagePreview = larkgate.LarkMessagePreviewForCalls(cfg, []larkgate.LarkCall{c}, contexts)
		}
		ix.WriteOperation = larkgate.LarkKnownWrite(c)
		ix.OutwardWrite = !known || larkgate.LarkCallOutwardWrite(cfg.Gates, c)
		larkgate.EnforceOutboundPreviewReviewFloor(&ix)
		larkgate.DescribeLarkDownloadApproval(&ix, cfg.Gates, v, command, false, lang)
		// Every outbound emit (including the documented --as bot shortcut) is excluded from a route-only session
		// Always key: LarkPattern carries no --as actor, so a remembered bot route must not later cover --as user.
		// Guests never persist either scope.
		if known && !confirmWrites && !bypass && !guest && !c.IsCLIResourceDownload() && !larkgate.LarkCallOutboundMessage(c) {
			ix.AlwaysKeys = []string{"lark:" + larkgate.LarkPattern(c)}
		}
		// Global command-family grants apply to owner-local assistant calls; the helper withholds the
		// key for any message send, so a family never covers this card's send boundary.
		if known && !confirmWrites && !guest && origin != originInbox && n.isAssistantSession(session) {
			ix.FamilyKeys = larkgate.LarkFamilyKeys([]larkgate.LarkCall{c}, true)
		}
		out, err := n.confirmLark(r.Context(), session, ix, nil, confirmWrites, cfg.OutboundVoiceGate == proto.OutboundVoiceGateModeStrict, ix.ToolName)
		if err != nil || out.decision != "allow" {
			reply.Reason = out.reason
			return
		}
	}
	reply.Bin = n.larkCLI().Bin(cfg.CLI)
	reply.Prefix = larkgate.LarkCLIProfile(cfg.CLI)
	reply.Allow = reply.Bin != "" && r.Context().Err() == nil
	if reply.Allow && !larkgate.LarkCallRead(cfg.Gates, c) {
		larkgateport.ObserveLarkCLIWrite(c.Method, c.Path, in.Args, c.Body, n.logf)
	}
}
