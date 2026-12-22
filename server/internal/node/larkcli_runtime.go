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
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// larkCLIRuntimeSession records a prepared argv shim, not a credential sandbox.
func (n *Node) larkCLIRuntimeSession(session string) bool {
	gp := n.gateProxyIfInit()
	if gp == nil || session == "" {
		return false
	}
	gp.mu.Lock()
	defer gp.mu.Unlock()
	for _, key := range gp.keys {
		if key.command == "lark-cli" && key.session == session {
			return true
		}
	}
	return false
}

func larkCLIOnlyCommand(cfg proto.AssistantLark, v larkVerdict, command string) bool {
	if !larkCLIRe.MatchString(command) || len(v.Unread) > 0 {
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
	if req.Guest || n.awaitStateLoaded(ctx) != nil || n.guestCaller(c) || n.closedRuntimeWorkerCaller(c) ||
		len(req.Input) > 1<<20 || json.Unmarshal(req.Input, &in) != nil || !filepath.IsAbs(in.Cwd) {
		return refuse("node-larkgate.runtime_denied")
	}
	if guest, _, _, _, _ := n.guestSessionInfo(req.SessionID, in.Cwd); guest {
		return refuse("node-larkgate.runtime_denied")
	}
	snap := n.policySnapshot(ctx)
	cfg, gen, valid := snap.Config(), snap.Generation(), snap.Verified()
	if !valid || cfg.CLI == nil || larkGateRules() == nil || ctx.Err() != nil {
		return refuse("node-larkgate.readonly_unavailable")
	}
	bin := n.larkCLIBinIn(ctx, cfg.CLI)
	if _, err := exec.LookPath(bin); !filepath.IsAbs(bin) || err != nil {
		return refuse("node-larkgate.readonly_unavailable")
	}
	if reason := proveLarkCLIReadOnlyArgs(cfg, in.Args, n.larkCLIRiskIn(ctx, cfg, true), false, true); reason != "" {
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
		larkGateRules() == nil || ctx.Err() != nil {
		return nodeproto.CLIApproval{}
	}
	return nodeproto.CLIApproval{Allow: true, Bin: bin, Prefix: larkCLIProfile(cfg.CLI)}
}

// serveLarkCLIApproval uses the lease's session and latched space/remote context.
// Cwd can make restrictions stricter, never clear them. Execution stays in the shim.
func (n *Node) serveLarkCLIApproval(w http.ResponseWriter, r *http.Request, key gateKey, rest string) {
	if r.Method != http.MethodPost || rest != "" || key.session == "" {
		http.Error(w, "invalid CLI approval request", http.StatusBadRequest)
		return
	}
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
	c, reason, known := parseLarkCLIArgs(in.Args, n.larkCLIRisk(cfg), key.remote || n.isRemoteRuntimeSession(key.session), true)
	if reason != "" {
		reply.Reason = reason
		return
	}
	if reason := larkInvalidClientIDReason(c); reason != "" {
		reply.Reason = reason
		return
	}
	command := "lark-cli " + shellJoinCLI(in.Args)
	origin, _ := n.assistantOriginCwd(key.session)
	if origin == originInbox && (!known || inboxLarkOutbound(cfg, larkVerdict{Calls: []larkCall{c}}, command)) {
		reply.Reason = inboxLarkRefusal
		return
	}
	decision := "confirm"
	if known {
		decision = larkDecision(cfg, c)
	}
	if decision == "deny" {
		reply.Reason = i18n.T(i18n.From(r.Context()), "node-larkgate.runtime_denied")
		return
	}
	confirmWrites := key.space || key.remote || n.isRemoteRuntimeSession(key.session) || identity.InSpace(in.Cwd)
	mode, _ := n.modesOf(key.session)
	guest, _, _, _, _ := n.guestSessionInfo(key.session, in.Cwd)
	bypass := !confirmWrites && mode == proto.ModeBypass && origin != originInbox && !guest
	if confirmWrites && (!known || !larkCallRead(cfg.Gates, c)) {
		decision = "confirm"
	}
	if bypass && origin != originInbox && decision != "allow" && !larkCallUserMessageSend(c) {
		decision = "allow" // Full access means no approval cards (#25228); deny rules and Inbox limits refused above
	}
	if decision != "allow" && n.isAssistantSession(key.session) && !n.isDispatchReadonly(key.session) && !n.taintEnforcesSession(key.session) &&
		larkgateport.AllowsLarkCLIApproval(cfg.Policy, mode, guest, key.remote || n.isRemoteRuntimeSession(key.session), origin == originInbox, larkCallUserMessageSend(c), known && larkCallRead(cfg.Gates, c)) {
		decision = "allow"
	}
	if decision != "allow" {
		lang := i18n.From(r.Context())
		v := larkVerdict{Calls: []larkCall{c}, Unknown: !known}
		ix := proto.Interaction{SessionID: key.session, Cwd: in.Cwd, ExecutionCwd: in.Cwd, Kind: proto.IxPermission, ToolName: callTitle(cfg.Gates, c), CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC()}
		ix.ToolInput, _ = json.Marshal(map[string]any{"command": command})
		ix.GatedCommand = summarizeGatedCommand(cfg.Gates, v, command)
		contexts := n.larkCardContexts(r.Context(), cfg, []larkCall{c})
		ix.Summary = larkSummaryWithContext(cfg.Gates, []larkCall{c}, contexts, lang)
		if known {
			ix.MessagePreview = larkMessagePreviewForCalls(cfg, []larkCall{c}, contexts)
		}
		ix.WriteOperation = larkKnownWrite(c)
		ix.OutwardWrite = !known || larkCallOutwardWrite(cfg.Gates, c)
		describeLarkDownloadApproval(&ix, cfg.Gates, v, command, false, lang)
		// Every outbound emit (including the documented --as bot shortcut) is excluded from a route-only session
		// Always key: larkPattern carries no --as actor, so a remembered bot route must not later cover --as user.
		// Guests never persist either scope.
		if known && !confirmWrites && !bypass && !guest && !c.IsCLIResourceDownload() && !larkCallOutboundMessage(c) {
			ix.AlwaysKeys = []string{"lark:" + larkPattern(c)}
		}
		// Global command-family grants apply to owner-local assistant calls; the helper withholds the
		// key for any message send, so a family never covers this card's send boundary.
		if known && !confirmWrites && !guest && origin != originInbox && n.isAssistantSession(key.session) {
			ix.FamilyKeys = larkFamilyKeys([]larkCall{c}, true)
		}
		out, err := n.confirmLark(r.Context(), key.session, ix, nil, confirmWrites, cfg.OutboundVoiceGate == proto.OutboundVoiceGateModeStrict, ix.ToolName)
		if err != nil || out.decision != "allow" {
			reply.Reason = out.reason
			return
		}
	}
	reply.Bin = n.larkCLIBin(cfg.CLI)
	reply.Prefix = larkCLIProfile(cfg.CLI)
	reply.Allow = reply.Bin != "" && r.Context().Err() == nil
	if reply.Allow && !larkCallRead(cfg.Gates, c) {
		larkgateport.ObserveLarkCLIWrite(c.Method, c.Path, in.Args, c.Body, n.logf)
	}
}

func shellJoinCLI(args []string) string { return larkgateport.ShellJoinCLI(args, shellQuote) }
