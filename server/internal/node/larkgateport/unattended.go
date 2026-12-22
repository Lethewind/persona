package larkgateport

import "github.com/nwverse/persona/server/internal/proto"

// UnattendedCheck holds the verified post-redline state of a command gate check.
type UnattendedCheck struct {
	policy             proto.CommandGatePolicy
	mode               string
	guest              bool
	remote             bool
	inbox              bool
	invalidConfig      bool
	assistant          bool
	hasUserMessageSend bool
	suspectOutbound    bool
	write              bool
	boundary           bool
	hasUnread          bool
	allCallsCLI        bool
	mentionsLarkCLI    bool
}

// NewUnattendedCheck constructs an immutable post-redline check input.
func NewUnattendedCheck(policy proto.CommandGatePolicy, mode string, guest, remote, inbox, invalidConfig, assistant, hasUserMessageSend, suspectOutbound, write, boundary, hasUnread, allCallsCLI, mentionsLarkCLI bool) UnattendedCheck {
	return UnattendedCheck{
		policy: policy, mode: mode, guest: guest, remote: remote, inbox: inbox,
		invalidConfig: invalidConfig, assistant: assistant, hasUserMessageSend: hasUserMessageSend,
		suspectOutbound: suspectOutbound, write: write, boundary: boundary, hasUnread: hasUnread,
		allCallsCLI: allCallsCLI, mentionsLarkCLI: mentionsLarkCLI,
	}
}

// ResolveHookBypassMode promotes an unset headless local assistant session to bypass
// when the PreToolUse hook itself reports bypassPermissions.
func ResolveHookBypassMode(nodeMode, hookMode string, explicitNodeMode, dispatchReadonly, guest, inbox, assistant bool) string {
	if hookMode == proto.ModeBypass && nodeMode != proto.ModeBypass && nodeMode != proto.ModePlan &&
		!explicitNodeMode && !dispatchReadonly && !guest && !inbox && assistant {
		return proto.ModeBypass
	}
	return nodeMode
}

// EvaluateUnattended evaluates explicit operator opt-in policies (mode="off",
// unattended_full_access, or trusted_clis) strictly after all redlines.
// allow reports whether the policy permits the command; grantCalls reports whether
// proxy-auth gate grants should be issued (true for full unattended, false for CLI-only trust).
func EvaluateUnattended(in UnattendedCheck) (allow, grantCalls bool, reason string) {
	if in.guest || in.remote || in.inbox || in.mode == proto.ModePlan || in.invalidConfig || !in.assistant {
		return false, false, ""
	}
	if in.policy.Mode == proto.CommandGateModeOff || (in.policy.UnattendedFullAccess && in.mode == proto.ModeBypass) {
		return true, true, "Command gate unattended policy allows this command."
	}
	if in.mode == proto.ModeBypass && in.policy.TrustsCLI("lark-cli") &&
		!in.hasUserMessageSend && !in.suspectOutbound && !in.write && !in.boundary && !in.hasUnread &&
		in.allCallsCLI && in.mentionsLarkCLI {
		return true, false, "Trusted CLI policy allows this lark-cli command in Full access."
	}
	return false, false, ""
}

// AllowsLarkCLIApproval reports whether the lark-cli runtime approval endpoint should
// allow an invocation under an explicit operator opt-in policy.
func AllowsLarkCLIApproval(policy proto.CommandGatePolicy, mode string, guest, remote, inbox, userMessageSend, verifiedRead bool) bool {
	if guest || remote || inbox || mode == proto.ModePlan {
		return false
	}
	if policy.Mode == proto.CommandGateModeOff || (policy.UnattendedFullAccess && mode == proto.ModeBypass) {
		return true
	}
	return mode == proto.ModeBypass && policy.TrustsCLI("lark-cli") && verifiedRead && !userMessageSend
}
