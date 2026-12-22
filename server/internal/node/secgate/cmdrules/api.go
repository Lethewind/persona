package cmdrules

import (
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// Request is the evaluation input for operator-defined command-gate rules. It is the
// exported shape of the internal commandGateRuleRequest; the node root builds it from the
// surrounding Lark classification and its inbox secret-path guard. Its fields stay
// unexported: a new library package starts with no exported-field records, and callers
// construct it through NewRequest.
type Request struct {
	rawCommand      string
	analysisCommand string
	cwd             string
	home            string
	// pathEnv overrides the ambient PATH used to resolve bare executables. Empty means the
	// process PATH is read.
	pathEnv        string
	permissionMode string
	// allowEligible reports whether the surrounding gate permits any custom allow rule to
	// apply: non-plan mode, no unknown/dynamic/unparsed/unsure classification, and no gated
	// connector touch.
	allowEligible bool
	// secretCheck optionally flags sensitive/credential paths (the node root supplies its
	// inbox secret-path decision).
	secretCheck func(rawPath, cwd string) bool
}

// NewRequest builds a Request from the node gate's extracted inputs.
func NewRequest(rawCommand, analysisCommand, cwd, home, pathEnv, permissionMode string, allowEligible bool, secretCheck func(rawPath, cwd string) bool) Request {
	return Request{
		rawCommand:      rawCommand,
		analysisCommand: analysisCommand,
		cwd:             cwd,
		home:            home,
		pathEnv:         pathEnv,
		permissionMode:  permissionMode,
		allowEligible:   allowEligible,
		secretCheck:     secretCheck,
	}
}

// Verdict is a matched rule together with the action and the conservative (uncertain) flag
// that drives confirm-vs-deny escalation. Fields are unexported; read them through the
// accessors so the package adds no exported-field record.
type Verdict struct {
	rule         proto.CommandGateRule
	action       proto.CommandGateAction
	conservative bool
}

// Rule returns the matched rule.
func (v Verdict) Rule() proto.CommandGateRule { return v.rule }

// Action returns the rule's action.
func (v Verdict) Action() proto.CommandGateAction { return v.action }

// Conservative reports the conservative confirm escalation.
func (v Verdict) Conservative() bool { return v.conservative }

// Match evaluates the compiled rule matrix against req and returns the first effective
// verdict under the non-shadowing / fail-closed precedence documented in the package
// charter. The boolean reports whether any rule matched.
func Match(rules []proto.CommandGateRule, req Request) (Verdict, bool) {
	v, ok := matchCommandGateRules(rules, commandGateRuleRequest{
		rawCommand:      req.rawCommand,
		analysisCommand: req.analysisCommand,
		cwd:             req.cwd,
		home:            req.home,
		pathEnv:         req.pathEnv,
		permissionMode:  req.permissionMode,
		allowEligible:   req.allowEligible,
		secretCheck:     req.secretCheck,
	})
	return Verdict{rule: v.rule, action: v.action, conservative: v.conservative}, ok
}

// TouchesGatedConnector reports whether a parsed Lark verdict, the command text or a found
// write touches a gated connector/CLI, which makes custom allow rules ineligible.
func TouchesGatedConnector(cfg proto.AssistantLark, v larkgate.LarkVerdict, rawCommand, analysisCommand string, gateWriteFound bool) bool {
	return commandTouchesGatedConnector(cfg, v, rawCommand, analysisCommand, gateWriteFound)
}

// IsExecEnvName reports whether name is an executable-environment override that can
// redirect which binary runs (the managed executable env map plus LD_*/DYLD_*).
func IsExecEnvName(name string) bool {
	return isCustomRuleExecEnvName(name)
}

// ResolveBareExec resolves a bare command name against pathEnv (falling back to the process
// PATH) without memoization, matching the node launcher's single-shot lookup.
func ResolveBareExec(name, pathEnv, cwd string) string {
	return resolveBareExecViaPath(name, pathEnv, cwd, nil)
}

// FormatDenyReason renders the operator-facing deny reason for a matched rule.
func FormatDenyReason(lang i18n.Lang, rule proto.CommandGateRule) string {
	return formatCustomRuleDenyReason(lang, rule)
}

// FormatAllowReason renders the operator-facing allow reason for a matched rule.
func FormatAllowReason(lang i18n.Lang, rule proto.CommandGateRule) string {
	return formatCustomRuleAllowReason(lang, rule)
}

// FormatConfirmSummary renders the confirmation card summary for a matched rule.
func FormatConfirmSummary(lang i18n.Lang, rule proto.CommandGateRule, command string) string {
	return formatCustomRuleConfirmSummary(lang, rule, command)
}
