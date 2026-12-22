/*
================================================================================
MODULE CHARTER: Command Gate Policy Wire Validation & Value Semantics
================================================================================
1. Responsibilities & Boundaries:
   - Owns pure, side-effect-free validation, deep-cloning, equality comparison,
     zero-value detection, and POSIX path-glob matching for proto.CommandGatePolicy
     and proto.CommandGateRule.
   - Enforces fail-closed configuration invariants before any manager.json update
     is accepted into the assistant commandgate component or compiled on a node.
   - Explicit non-responsibilities: performs no filesystem I/O, no shell AST
     parsing, no network or RPC calls, and no user-facing i18n formatting.

2. Extension Points:
   - Designed to accommodate the upcoming unified command_gate mode field
     (e.g., default | connectors_only | off in a follow-up PR) by extending
     CommandGatePolicy.Validate, IsZero, Equal, and Clone in one cohesive place
     without breaking existing wire callers or legacy boolean flags.

3. Legacy Compatibility:
   - Preserves 100% wire compatibility with all existing boolean switches
     (allow_local_download_paths, relax_non_gated_bypass_scripts,
     allow_inbox_local_readonly_bash).
   - Implements IsZero() so AssistantLark.Policy (`json:"policy,omitzero"`)
     produces byte-for-byte identical "{}" payloads when no policy or an empty
     rules slice is configured, keeping rolling upgrades with older hubs/nodes
     transparent.

4. Failure Modes & Security Invariants:
   - Fail-closed validation rejects: more than 128 rules, invalid actions,
     empty-matcher rules (preventing accidental wildcard allow/deny), whitespace
     or shell/glob metacharacters in executable names, empty/oversized argv
     prefixes (>16 words), invalid path_glob syntax, oversized (>512 bytes) or
     invalid RE2 regular expressions, unknown permission modes, allow rules
     targeting "plan" mode, and allow rules targeting "lark-cli" (which must stay
     under connector_gate).
   - Deep-cloning prevents slice aliasing across concurrent reload and RPC reads.

5. Verification & Rollback:
   - Verified by gate_policy_test.go covering wire omitzero parity, validation
     boundary conditions, RE2 compilation, doublestar path_glob matching, and
     deep-clone/equality semantics.
   - Safe to roll back by clearing or removing assistant.command_gate.rules in
     manager.json; zero-value policy restores strict default behavior immediately.
================================================================================
*/

package proto

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	// MaxCommandGateRules bounds the number of custom command_gate rules to keep evaluation fast.
	MaxCommandGateRules = 128
	// MaxCommandGateRuleExecutables bounds the number of entries in CommandGateRule.Executables.
	MaxCommandGateRuleExecutables = 128
	// MaxCommandGateRulePrefixWords bounds the length of CommandGateRule.Prefix.
	MaxCommandGateRulePrefixWords = 16
	// MaxCommandGateRuleRegexBytes bounds the byte length of CommandGateRule.Regex.
	MaxCommandGateRuleRegexBytes = 512
	// MaxCommandGateRulePathGlobBytes bounds the byte length of CommandGateRule.PathGlob.
	MaxCommandGateRulePathGlobBytes = 512
	// MaxCommandGateRuleNameBytes bounds the byte length of CommandGateRule.Name.
	MaxCommandGateRuleNameBytes = 128
	// MaxCommandGateRuleReasonBytes bounds the byte length of CommandGateRule.Reason.
	MaxCommandGateRuleReasonBytes = 512
	// MaxCommandGateTrustedCLIs bounds the number of entries in CommandGatePolicy.TrustedCLIs.
	MaxCommandGateTrustedCLIs = 32
)

// IsZero reports whether p carries no enabled flags, no mode override, no trusted CLIs, and no custom rules.
// encoding/json's omitzero tag consults IsZero so both nil and empty slices omit "policy" on the wire.
func (p CommandGatePolicy) IsZero() bool {
	return p.Mode == "" &&
		!p.AllowLocalDownloadPaths &&
		!p.RelaxNonGatedBypassScripts &&
		!p.AllowInboxLocalReadOnlyBash &&
		!p.UnattendedFullAccess &&
		len(p.TrustedCLIs) == 0 &&
		len(p.Rules) == 0
}

// Equal reports whether p and other represent the same effective CommandGatePolicy.
// Nil and empty slices are treated as equivalent.
func (p CommandGatePolicy) Equal(other CommandGatePolicy) bool {
	if p.Mode != other.Mode ||
		p.AllowLocalDownloadPaths != other.AllowLocalDownloadPaths ||
		p.RelaxNonGatedBypassScripts != other.RelaxNonGatedBypassScripts ||
		p.AllowInboxLocalReadOnlyBash != other.AllowInboxLocalReadOnlyBash ||
		p.UnattendedFullAccess != other.UnattendedFullAccess ||
		!slices.Equal(p.TrustedCLIs, other.TrustedCLIs) ||
		len(p.Rules) != len(other.Rules) {
		return false
	}
	for i := range p.Rules {
		if !p.Rules[i].Equal(other.Rules[i]) {
			return false
		}
	}
	return true
}

// Clone returns a deep copy of p with independent slice backing arrays.
func (p CommandGatePolicy) Clone() CommandGatePolicy {
	out := p
	if len(p.TrustedCLIs) > 0 {
		out.TrustedCLIs = slices.Clone(p.TrustedCLIs)
	} else {
		out.TrustedCLIs = nil
	}
	if len(p.Rules) == 0 {
		out.Rules = nil
		return out
	}
	out.Rules = make([]CommandGateRule, len(p.Rules))
	for i := range p.Rules {
		out.Rules[i] = p.Rules[i].Clone()
	}
	return out
}

// TrustsCLI reports whether cli (matched by executable basename, case-insensitively) is explicitly trusted in p.
func (p CommandGatePolicy) TrustsCLI(cli string) bool {
	want := path.Base(strings.ReplaceAll(strings.TrimSpace(cli), "\\", "/"))
	if want == "" || want == "." || want == "/" {
		return false
	}
	for _, entry := range p.TrustedCLIs {
		got := path.Base(strings.ReplaceAll(strings.TrimSpace(entry), "\\", "/"))
		if strings.EqualFold(got, want) {
			return true
		}
	}
	return false
}

// Equal reports whether r and other represent the same CommandGateRule.
func (r CommandGateRule) Equal(other CommandGateRule) bool {
	return r.Name == other.Name &&
		r.Executable == other.Executable &&
		slices.Equal(r.Executables, other.Executables) &&
		slices.Equal(r.Prefix, other.Prefix) &&
		r.PathGlob == other.PathGlob &&
		r.Regex == other.Regex &&
		slices.Equal(r.Modes, other.Modes) &&
		r.Action == other.Action &&
		r.Reason == other.Reason
}

// Clone returns a deep copy of r with independent Executables, Prefix, and Modes slices.
func (r CommandGateRule) Clone() CommandGateRule {
	out := r
	if len(r.Executables) > 0 {
		out.Executables = slices.Clone(r.Executables)
	} else {
		out.Executables = nil
	}
	if len(r.Prefix) > 0 {
		out.Prefix = slices.Clone(r.Prefix)
	} else {
		out.Prefix = nil
	}
	if len(r.Modes) > 0 {
		out.Modes = slices.Clone(r.Modes)
	} else {
		out.Modes = nil
	}
	return out
}

// Validate checks p against fail-closed configuration invariants.
// An invalid policy must be rejected by config loaders so the last known valid policy stays in effect.
func (p CommandGatePolicy) Validate() error {
	if p.Mode != "" && !p.Mode.Valid() {
		return fmt.Errorf("mode %q must be one of default, connectors_only, off", p.Mode)
	}
	if len(p.TrustedCLIs) > MaxCommandGateTrustedCLIs {
		return fmt.Errorf("trusted_clis count %d exceeds maximum %d", len(p.TrustedCLIs), MaxCommandGateTrustedCLIs)
	}
	for i, cli := range p.TrustedCLIs {
		if err := validateRuleExecutable(cli); err != nil {
			return fmt.Errorf("trusted_clis[%d]: %w", i, err)
		}
	}
	if len(p.Rules) > MaxCommandGateRules {
		return fmt.Errorf("rules count %d exceeds maximum %d", len(p.Rules), MaxCommandGateRules)
	}
	for i, r := range p.Rules {
		if err := r.Validate(); err != nil {
			if r.Name != "" {
				return fmt.Errorf("rules[%d] (%q): %w", i, r.Name, err)
			}
			return fmt.Errorf("rules[%d]: %w", i, err)
		}
	}
	return nil
}

// Validate checks one CommandGateRule against fail-closed invariants.
func (r CommandGateRule) Validate() error {
	if !r.Action.Valid() {
		return fmt.Errorf("action %q must be one of allow, confirm, deny", r.Action)
	}
	if len(r.Name) > MaxCommandGateRuleNameBytes {
		return fmt.Errorf("name length %d exceeds maximum %d bytes", len(r.Name), MaxCommandGateRuleNameBytes)
	}
	if hasControlRune(r.Name) {
		return fmt.Errorf("name must not contain control characters")
	}
	if len(r.Reason) > MaxCommandGateRuleReasonBytes {
		return fmt.Errorf("reason length %d exceeds maximum %d bytes", len(r.Reason), MaxCommandGateRuleReasonBytes)
	}
	if hasControlRune(r.Reason) {
		return fmt.Errorf("reason must not contain control characters")
	}
	if r.Executable == "" && len(r.Executables) == 0 && len(r.Prefix) == 0 && r.PathGlob == "" && r.Regex == "" {
		return fmt.Errorf("rule must specify at least one of executable, executables, prefix, path_glob, or regex")
	}
	if r.Executable != "" {
		if err := validateRuleExecutable(r.Executable); err != nil {
			return fmt.Errorf("executable: %w", err)
		}
		if r.Action == CommandGateActionAllow && isReservedLarkCLIExecutable(r.Executable) {
			return fmt.Errorf("executable %q cannot use action allow in command_gate rules; use connector_gate instead", r.Executable)
		}
	}
	if len(r.Executables) > 0 {
		if len(r.Executables) > MaxCommandGateRuleExecutables {
			return fmt.Errorf("executables count %d exceeds maximum %d", len(r.Executables), MaxCommandGateRuleExecutables)
		}
		for idx, exec := range r.Executables {
			if err := validateRuleExecutable(exec); err != nil {
				return fmt.Errorf("executables[%d]: %w", idx, err)
			}
			if r.Action == CommandGateActionAllow && isReservedLarkCLIExecutable(exec) {
				return fmt.Errorf("executables[%d] %q cannot use action allow in command_gate rules; use connector_gate instead", idx, exec)
			}
		}
	}
	if len(r.Prefix) > 0 {
		if len(r.Prefix) > MaxCommandGateRulePrefixWords {
			return fmt.Errorf("prefix length %d exceeds maximum %d words", len(r.Prefix), MaxCommandGateRulePrefixWords)
		}
		for idx, w := range r.Prefix {
			if strings.TrimSpace(w) == "" {
				return fmt.Errorf("prefix[%d] must be non-empty", idx)
			}
			if hasControlRune(w) {
				return fmt.Errorf("prefix[%d] must not contain control characters", idx)
			}
		}
		if err := validateRuleExecutable(r.Prefix[0]); err != nil {
			return fmt.Errorf("prefix[0]: %w", err)
		}
		if r.Action == CommandGateActionAllow && isReservedLarkCLIExecutable(r.Prefix[0]) {
			return fmt.Errorf("prefix[0] %q cannot use action allow in command_gate rules; use connector_gate instead", r.Prefix[0])
		}
	}
	if r.PathGlob != "" {
		if err := ValidateCommandGatePathGlob(r.PathGlob); err != nil {
			return fmt.Errorf("path_glob: %w", err)
		}
	}
	if r.Regex != "" {
		if len(r.Regex) > MaxCommandGateRuleRegexBytes {
			return fmt.Errorf("regex length %d exceeds maximum %d bytes", len(r.Regex), MaxCommandGateRuleRegexBytes)
		}
		if _, err := regexp.Compile(r.Regex); err != nil {
			return fmt.Errorf("regex compile failed: %w", err)
		}
	}
	for idx, m := range r.Modes {
		if !slices.Contains(PermissionModes, m) {
			return fmt.Errorf("modes[%d] %q is not a recognized permission mode", idx, m)
		}
		if r.Action == CommandGateActionAllow && m == ModePlan {
			return fmt.Errorf("modes[%d] %q is not permitted with action allow", idx, m)
		}
	}
	return nil
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func hasSpaceRune(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func validateRuleExecutable(exec string) error {
	if exec == "" || strings.TrimSpace(exec) != exec || hasSpaceRune(exec) || hasControlRune(exec) {
		return fmt.Errorf("%q must not be empty or contain whitespace or control characters", exec)
	}
	if strings.ContainsAny(exec, "*?[]{}()$`|;&<>\"'\\") {
		return fmt.Errorf("%q must not contain wildcards or shell metacharacters", exec)
	}
	if strings.HasSuffix(exec, "/") {
		return fmt.Errorf("%q must not end with a slash", exec)
	}
	for _, seg := range strings.Split(exec, "/") {
		if seg == ".." {
			return fmt.Errorf("%q must not contain '..' segments", exec)
		}
	}
	base := path.Base(exec)
	if base == "" || base == "." || base == "/" {
		return fmt.Errorf("%q is not a valid executable name or path", exec)
	}
	return nil
}

func isReservedLarkCLIExecutable(exec string) bool {
	return strings.EqualFold(path.Base(strings.ReplaceAll(exec, "\\", "/")), "lark-cli")
}

// ValidateCommandGatePathGlob validates a POSIX slash-delimited path glob that supports standard path.Match
// wildcards (*, ?, [...]) within segments and "**" as a standalone multi-segment wildcard.
func ValidateCommandGatePathGlob(pattern string) error {
	if len(pattern) > MaxCommandGateRulePathGlobBytes {
		return fmt.Errorf("length %d exceeds maximum %d bytes", len(pattern), MaxCommandGateRulePathGlobBytes)
	}
	if strings.TrimSpace(pattern) == "" {
		return fmt.Errorf("must not be empty or whitespace")
	}
	if hasControlRune(pattern) {
		return fmt.Errorf("must not contain control characters")
	}
	normalized := strings.ReplaceAll(pattern, "\\", "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == "" || seg == "**" {
			continue
		}
		if strings.Contains(seg, "**") {
			return fmt.Errorf("double-star '**' must occupy an entire path segment in %q", pattern)
		}
		if _, err := path.Match(seg, ""); err != nil {
			return fmt.Errorf("invalid glob segment %q in %q: %w", seg, pattern, err)
		}
	}
	return nil
}

// MatchCommandGatePathGlob reports whether target matches a validated path_glob pattern.
// Both pattern and target are normalized to forward slashes before segment matching.
func MatchCommandGatePathGlob(pattern, target string) bool {
	if pattern == "" || target == "" {
		return false
	}
	if ValidateCommandGatePathGlob(pattern) != nil {
		return false
	}
	normPat := cleanGlobPattern(pattern)
	normTarget := path.Clean(strings.ReplaceAll(target, "\\", "/"))
	patAbs := strings.HasPrefix(normPat, "/")
	targetAbs := strings.HasPrefix(normTarget, "/")
	if patAbs != targetAbs {
		return false
	}
	patSegs := splitNonEmptySegments(normPat)
	targetSegs := splitNonEmptySegments(normTarget)
	return matchGlobSegments(patSegs, targetSegs)
}

func cleanGlobPattern(pattern string) string {
	s := strings.ReplaceAll(pattern, "\\", "/")
	abs := strings.HasPrefix(s, "/")
	raw := strings.Split(s, "/")
	out := make([]string, 0, len(raw))
	for _, seg := range raw {
		if seg == "" || seg == "." {
			continue
		}
		if seg == "**" && len(out) > 0 && out[len(out)-1] == "**" {
			continue
		}
		out = append(out, seg)
	}
	joined := strings.Join(out, "/")
	if abs {
		return "/" + joined
	}
	return joined
}

func splitNonEmptySegments(p string) []string {
	raw := strings.Split(p, "/")
	out := make([]string, 0, len(raw))
	for _, seg := range raw {
		if seg != "" && seg != "." {
			out = append(out, seg)
		}
	}
	return out
}

// matchGlobSegments matches glob segments with "**" support in O(len(pat)*len(target)) time via DP,
// preventing exponential backtracking on repeated "**" segments.
func matchGlobSegments(pat, target []string) bool {
	m, n := len(pat), len(target)
	dp := make([]bool, n+1)
	dp[0] = true
	for i := 0; i < m; i++ {
		next := make([]bool, n+1)
		if pat[i] == "**" {
			next[0] = dp[0]
			for j := 1; j <= n; j++ {
				next[j] = dp[j] || next[j-1]
			}
		} else {
			for j := 1; j <= n; j++ {
				if dp[j-1] {
					if ok, err := path.Match(pat[i], target[j-1]); err == nil && ok {
						next[j] = true
					}
				}
			}
		}
		dp = next
	}
	return dp[n]
}
