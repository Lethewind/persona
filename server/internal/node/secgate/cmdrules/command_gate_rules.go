/*
================================================================================
MODULE CHARTER: Node Custom Command Gate Rule Engine
================================================================================
1. Responsibilities & Boundaries:
   - Compiles, caches, and evaluates operator-defined proto.CommandGateRule lists
     for local Bash commands inside package node.
   - Provides AST-first shell invocation and redirection extraction via
     mvdan.cc/sh/v3/syntax with asymmetric anti-bypass semantics:
       * Tightening rules (deny / confirm) use ANY-invocation and ANY-redirection
         semantics across pipelines, lists, loops, subshells, substitutions,
         redirections (<, >, >>, <>, >|, &>, &>>), and literal shell wrappers
         (sh -c / eval / env -S). Simple proven constant assignments (e.g.
         F=--force; git push "$F") are resolved for tightening rules; unresolved
         dynamic arguments, dynamic redirection targets, or unparseable syntax
         matching a tightening rule conservatively require confirmation instead
         of silently passing.
       * Relaxing rules (allow) are strictly a static safe allowlist across ALL
         matcher types (executable, prefix, path_glob, regex): they fail closed
         whenever the gate marks the command unknown/dynamic/unparsed/unsure,
         whenever the command touches a gated connector, whenever AST parsing
         fails or encounters dynamic executables/redirections/wrappers, or
         whenever any invocation or redirection falls outside the rule's
         allowlist. Ineligible allow rules are skipped so they never shadow
         subsequent deny or confirm rules.
   - Explicit non-responsibilities: does not manage manager.json I/O or RPC
     transport, never overrides Level 0/1 hard security redlines (cua/op gates,
     credentials, Space/Remote/Guest/Inbox isolation, connector_gate deny, or
     unbindable proxy writes), and never allows commands that touch a gated
     connector (lark-cli or configured command gates).

2. Extension Points:
   - Structured around commandGateRuleRequest, customRuleVerdict, and
     compiledCommandGateRules so a follow-up PR adding assistant.command_gate.mode
     (default | connectors_only | off) can plug cleanly into larkCheckOutcome
     without altering rule matching or cache invalidation semantics.

3. Legacy Compatibility:
   - Zero-overhead no-op when CommandGatePolicy.Rules is empty, preserving 100%
     existing larkCheckOutcome behavior for all conversations.
   - Reuses existing wrapper/shell parsing helpers (larkgate.UnwrapCommand, larkgate.ExecutionWord,
     larkgate.DynamicCommandName, larkgate.ShellScriptIndex, realPath) to stay consistent with
     larkgate classification.

4. Failure Modes & Security Invariants:
   - Defense-in-depth validation: if a rule list fails proto.CommandGatePolicy.Validate
     at compile time, evaluation fails closed and returns no match.
   - Plan-mode guard: action "allow" never matches when permissionMode is "plan",
     even if the rule leaves Modes empty.
   - Non-shadowing invariant: when an allow rule is ineligible (e.g. connector
     command, dynamic/unknown command, or plan mode), scanning continues so later
     deny/confirm rules still execute. A conservative confirm from an earlier
     tightening rule blocks any later allow rule while allowing a later exact
     deny to escalate.
   - Symlink-aware ancestor path resolution: resolves existing parent symlinks
     even when a target leaf file does not exist yet (e.g. `echo x > link/new`),
     closing TOCTOU/symlink bypasses for both tightening and allow rules.
   - Concurrency & memory safety: compiled regexes are cached behind a bounded
     RWMutex map keyed by SHA-256 fingerprint of the rule list, automatically
     refreshing on hot reload without unbounded growth.

5. Verification & Rollback:
   - Verified by command_gate_rules_test.go (unit, concurrency -race, AST ANY/ALL
     anti-bypass, redirections, constant-var & dynamic-arg prefix hardening,
     symlink ancestor resolution) and larkgate_custom_policy_test.go (Claude
     Code, Antigravity, Codex end-to-end gate paths).
   - Safe to roll back by clearing assistant.command_gate.rules in manager.json
     (5s poll or SIGHUP); cached entries are bypassed immediately on empty rules.
================================================================================
*/

// Package cmdrules compiles and evaluates operator-defined command-gate rule
// matrices for local shell commands. It is the pure rule engine extracted from
// the node root package: AST-first invocation/redirection extraction, asymmetric
// tighten-vs-allow matching, symlink-aware path resolution and fail-closed
// semantics. The node root supplies the surrounding Lark classification and a
// thin delegation shell; this package never imports internal/node.
//
//persona:layer library
package cmdrules

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/writeboundary"
	"mvdan.cc/sh/v3/syntax"
)

const (
	maxCompiledRuleCacheEntries = 64
	maxCustomRuleParseDepth     = 16
)

type commandGateRuleRequest struct {
	rawCommand      string
	analysisCommand string
	cwd             string
	home            string
	pathEnv         string
	permissionMode  string
	// allowEligible reports whether the surrounding gate permits any custom allow rule to apply:
	// non-plan mode, no unknown/dynamic/unparsed/unsure classification, and no gated connector touch.
	allowEligible bool
	// secretCheck optionally flags sensitive/credential paths (e.g. Node.inboxSecretPathDeniedIn).
	secretCheck func(rawPath, cwd string) bool
}

type customRuleVerdict struct {
	rule         proto.CommandGateRule
	action       proto.CommandGateAction
	conservative bool
}

type compiledCommandGateRule struct {
	rule            proto.CommandGateRule
	regex           *regexp.Regexp
	modes           map[string]bool
	execTargets     []string
	hasExecOrPrefix bool
	execWordRe      *regexp.Regexp
}

type compiledCommandGateRules struct {
	rules []compiledCommandGateRule
}

type commandGateRuleCache struct {
	mu      sync.RWMutex
	entries map[string]*compiledCommandGateRules
}

var sharedCommandGateRuleCache = &commandGateRuleCache{
	entries: make(map[string]*compiledCommandGateRules),
}

func (c *commandGateRuleCache) getOrCompile(rules []proto.CommandGateRule) (*compiledCommandGateRules, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	fp, err := commandGateRulesFingerprint(rules)
	if err != nil {
		return nil, err
	}
	c.mu.RLock()
	compiled := c.entries[fp]
	c.mu.RUnlock()
	if compiled != nil {
		return compiled, nil
	}
	compiled, err = compileCommandGateRules(rules)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.entries == nil || len(c.entries) >= maxCompiledRuleCacheEntries {
		c.entries = make(map[string]*compiledCommandGateRules, maxCompiledRuleCacheEntries)
	}
	if existing := c.entries[fp]; existing != nil {
		c.mu.Unlock()
		return existing, nil
	}
	c.entries[fp] = compiled
	c.mu.Unlock()
	return compiled, nil
}

func commandGateRulesFingerprint(rules []proto.CommandGateRule) (string, error) {
	raw, err := json.Marshal(rules)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func compileCommandGateRules(rules []proto.CommandGateRule) (*compiledCommandGateRules, error) {
	if err := (proto.CommandGatePolicy{Rules: rules}).Validate(); err != nil {
		return nil, err
	}
	out := make([]compiledCommandGateRule, 0, len(rules))
	for _, r := range rules {
		var execTargets []string
		if r.Executable != "" {
			execTargets = append(execTargets, r.Executable)
		}
		if len(r.Executables) > 0 {
			execTargets = append(execTargets, r.Executables...)
		}
		cr := compiledCommandGateRule{
			rule:            r.Clone(),
			execTargets:     execTargets,
			hasExecOrPrefix: len(execTargets) > 0 || len(r.Prefix) > 0,
		}
		if r.Regex != "" {
			re, err := regexp.Compile(r.Regex)
			if err != nil {
				return nil, err
			}
			cr.regex = re
		}
		if len(r.Modes) > 0 {
			cr.modes = make(map[string]bool, len(r.Modes))
			for _, m := range r.Modes {
				cr.modes[m] = true
			}
		}
		var basePatterns []string
		seenBase := make(map[string]bool)
		addBase := func(tok string) {
			if tok == "" {
				return
			}
			base := filepath.Base(tok)
			if base == "" || seenBase[base] {
				return
			}
			seenBase[base] = true
			basePatterns = append(basePatterns, regexp.QuoteMeta(base))
		}
		for _, tok := range execTargets {
			addBase(tok)
		}
		if len(r.Prefix) > 0 {
			addBase(r.Prefix[0])
		}
		if len(basePatterns) > 0 {
			cr.execWordRe = regexp.MustCompile(`(^|[\s;&|(` + "`" + `"'])(?:\S*/)?(?:` + strings.Join(basePatterns, "|") + `)($|[\s;&|)` + "`" + `"'])`)
		}
		out = append(out, cr)
	}
	return &compiledCommandGateRules{rules: out}, nil
}

type constShellVar struct {
	known bool
	value string
}

type customRuleInvocation struct {
	rawText string
	// Raw larkgate.ExecutionWord output (no variable substitution) — used for allow rules (fail-closed).
	words       []string
	dynamic     []bool
	dynamicExec bool
	// Constant-substituted words (proven top-level literal assignments) — used ONLY for tightening rules.
	tightWords        []string
	tightDynamic      []bool
	tightStaticPrefix []string
	tightDynamicExec  bool
	// Effective PATH for tightening bare-name symlink resolution (resolved from ambient PATH + inline/top-level PATH overrides).
	tightPathEnv     string
	tightPathDynamic bool
}

type customRuleRedir struct {
	writesFile   bool
	target       string
	dynamic      bool
	staticPrefix string
	// Tightening view (with proven constant variable substitution).
	tightTarget       string
	tightDynamic      bool
	tightStaticPrefix string
}

type customRuleASTSummary struct {
	astOK           bool
	calls           []customRuleInvocation
	redirs          []customRuleRedir
	hasDynamicExec  bool
	hasDynamicRedir bool
	hasOpaque       bool
	hasShellWrapper bool
	hasExecEnv      bool
}

func isCustomRuleExecEnvName(name string) bool {
	return name != "" && (larkgate.LarkExecutableEnv[name] || strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_"))
}

const pathStateVarKey = "\x00PATH"

func extractCustomRuleInvocations(command, ambientPath string) customRuleASTSummary {
	summary := customRuleASTSummary{astOK: true}
	initVars := map[string]constShellVar{
		pathStateVarKey: {known: true, value: ambientPath},
	}
	extractInvocationsRecursive(command, 0, initVars, &summary)
	return summary
}

func extractInvocationsRecursive(command string, depth int, inheritedVars map[string]constShellVar, out *customRuleASTSummary) {
	if depth > maxCustomRuleParseDepth {
		out.hasOpaque = true
		return
	}
	tree, err := shellcmd.ParseAST(command)
	if err != nil {
		out.astOK = false
		if tree == nil {
			return
		}
	}
	if tree == nil {
		return
	}
	vars := cloneConstVars(inheritedVars)
	walkStmtsWithVars(tree.Stmts, command, depth, vars, true, out)
}

func cloneConstVars(in map[string]constShellVar) map[string]constShellVar {
	out := make(map[string]constShellVar, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func walkStmtsWithVars(stmts []*syntax.Stmt, src string, depth int, vars map[string]constShellVar, topLevel bool, out *customRuleASTSummary) {
	for _, stmt := range stmts {
		walkStmtWithVars(stmt, src, depth, vars, topLevel, out)
	}
}

func walkStmtWithVars(stmt *syntax.Stmt, src string, depth int, vars map[string]constShellVar, topLevel bool, out *customRuleASTSummary) {
	if stmt == nil {
		return
	}
	for _, rd := range stmt.Redirs {
		recordRedir(rd, vars, out)
		// Also walk any command substitutions embedded inside redirection words (e.g. `echo x > $(rm -rf /)`).
		if rd != nil && rd.Word != nil {
			walkEmbeddedSubsts(rd.Word, src, depth, vars, out)
		}
	}
	if stmt.Cmd == nil {
		return
	}
	switch c := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		handleCallExpr(c, src, depth, vars, topLevel, out)
	case *syntax.BinaryCmd:
		if c.Op == syntax.AndStmt || c.Op == syntax.OrStmt {
			walkStmtWithVars(c.X, src, depth, vars, topLevel, out)
			// The right-hand side of && / || executes conditionally: walk it against a cloned
			// variable table without committing its assignments as certain constants, then taint
			// any variable modified on the right-hand side so later statements treat it as dynamic.
			rhsVars := cloneConstVars(vars)
			walkStmtWithVars(c.Y, src, depth, rhsVars, false, out)
			taintModifiedVars(c.Y, vars)
		} else {
			// Pipeline runs stages in subshells: snapshot vars so stage assignments do not leak.
			walkStmtWithVars(c.X, src, depth, cloneConstVars(vars), false, out)
			walkStmtWithVars(c.Y, src, depth, cloneConstVars(vars), false, out)
		}
	case *syntax.Block:
		walkStmtsWithVars(c.Stmts, src, depth, vars, topLevel, out)
	case *syntax.Subshell:
		walkStmtsWithVars(c.Stmts, src, depth, cloneConstVars(vars), false, out)
	case *syntax.TimeClause:
		walkStmtWithVars(c.Stmt, src, depth, vars, topLevel, out)
	case *syntax.CoprocClause:
		walkStmtWithVars(c.Stmt, src, depth, cloneConstVars(vars), false, out)
	case *syntax.ForClause:
		// Taint any variable written in the loop header or body before walking inside.
		taintModifiedVars(c, vars)
		inner := cloneConstVars(vars)
		if wl, ok := c.Loop.(*syntax.WordIter); ok {
			for _, w := range wl.Items {
				walkEmbeddedSubsts(w, src, depth, inner, out)
			}
		}
		walkStmtsWithVars(c.Do, src, depth, inner, false, out)
	case *syntax.WhileClause:
		taintModifiedVars(c, vars)
		inner := cloneConstVars(vars)
		walkStmtsWithVars(c.Cond, src, depth, inner, false, out)
		walkStmtsWithVars(c.Do, src, depth, inner, false, out)
	case *syntax.IfClause:
		taintModifiedVars(c, vars)
		for cur := c; cur != nil; cur = cur.Else {
			inner := cloneConstVars(vars)
			walkStmtsWithVars(cur.Cond, src, depth, inner, false, out)
			walkStmtsWithVars(cur.Then, src, depth, inner, false, out)
		}
	case *syntax.CaseClause:
		taintModifiedVars(c, vars)
		inner := cloneConstVars(vars)
		walkEmbeddedSubsts(c.Word, src, depth, inner, out)
		for _, item := range c.Items {
			walkStmtsWithVars(item.Stmts, src, depth, cloneConstVars(inner), false, out)
		}
	case *syntax.FuncDecl:
		taintModifiedVars(c, vars)
		walkStmtWithVars(c.Body, src, depth, cloneConstVars(vars), false, out)
	case *syntax.DeclClause:
		// Handle `export F=--force` or `local F=--force` at top-level.
		for _, a := range c.Args {
			if a.Name != nil && isCustomRuleExecEnvName(a.Name.Value) {
				out.hasExecEnv = true
			}
			if a.Value != nil {
				walkEmbeddedSubsts(a.Value, src, depth, vars, out)
			}
			applyVarAssignment(a, vars, topLevel)
		}
	default:
		// Any other compound node: walk embedded calls/redirs with tainted vars.
		taintModifiedVars(c, vars)
		walkFallbackNode(c, src, depth, cloneConstVars(vars), out)
	}
}

func taintModifiedVars(node syntax.Node, vars map[string]constShellVar) {
	syntax.Walk(node, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.Assign:
			if x.Name != nil && x.Name.Value != "" {
				vars[x.Name.Value] = constShellVar{known: false}
				if x.Name.Value == "PATH" {
					vars[pathStateVarKey] = constShellVar{known: false}
				}
			}
		case *syntax.WordIter:
			if x.Name != nil && x.Name.Value != "" {
				vars[x.Name.Value] = constShellVar{known: false}
				if x.Name.Value == "PATH" {
					vars[pathStateVarKey] = constShellVar{known: false}
				}
			}
		case *syntax.CallExpr:
			if len(x.Args) > 0 {
				w0, _ := larkgate.ExecutionWord(x.Args[0])
				base := filepath.Base(w0)
				if base == "read" || base == "unset" {
					for _, arg := range x.Args[1:] {
						name, dyn := larkgate.ExecutionWord(arg)
						if !dyn && name != "" && !strings.HasPrefix(name, "-") {
							vars[name] = constShellVar{known: false}
							if name == "PATH" {
								vars[pathStateVarKey] = constShellVar{known: false}
							}
						}
					}
				}
			}
		}
		return true
	})
}

func resolveWordForPath(word *syntax.Word, vars map[string]constShellVar) (string, bool) {
	pathVars := cloneConstVars(vars)
	if pv, ok := vars[pathStateVarKey]; ok {
		pathVars["PATH"] = pv
	}
	val, dyn, _ := resolveWordWithVars(word, pathVars)
	return val, dyn
}

func applyVarAssignment(a *syntax.Assign, vars map[string]constShellVar, topLevel bool) {
	if a == nil || a.Name == nil || a.Name.Value == "" {
		return
	}
	name := a.Name.Value
	if !topLevel || a.Append || a.Array != nil || a.Index != nil || a.Naked {
		vars[name] = constShellVar{known: false}
		if name == "PATH" {
			vars[pathStateVarKey] = constShellVar{known: false}
		}
		return
	}
	if a.Value == nil {
		vars[name] = constShellVar{known: true, value: ""}
		if name == "PATH" {
			vars[pathStateVarKey] = constShellVar{known: true, value: ""}
		}
		return
	}
	if name == "PATH" {
		val, dyn := resolveWordForPath(a.Value, vars)
		if dyn {
			vars[pathStateVarKey] = constShellVar{known: false}
		} else {
			vars[pathStateVarKey] = constShellVar{known: true, value: val}
		}
		return
	}
	val, dyn, _ := resolveWordWithVars(a.Value, vars)
	if dyn {
		vars[name] = constShellVar{known: false}
		return
	}
	vars[name] = constShellVar{known: true, value: val}
}

func walkFallbackNode(node syntax.Node, src string, depth int, vars map[string]constShellVar, out *customRuleASTSummary) {
	syntax.Walk(node, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.Stmt:
			for _, rd := range x.Redirs {
				recordRedir(rd, vars, out)
			}
		case *syntax.CallExpr:
			handleCallExpr(x, src, depth, vars, false, out)
			return false
		}
		return true
	})
}

func walkEmbeddedSubsts(word *syntax.Word, src string, depth int, vars map[string]constShellVar, out *customRuleASTSummary) {
	if word == nil {
		return
	}
	syntax.Walk(word, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.CmdSubst:
			walkStmtsWithVars(x.Stmts, src, depth, cloneConstVars(vars), false, out)
			return false
		case *syntax.ProcSubst:
			walkStmtsWithVars(x.Stmts, src, depth, cloneConstVars(vars), false, out)
			return false
		}
		return true
	})
}

func handleCallExpr(call *syntax.CallExpr, src string, depth int, vars map[string]constShellVar, topLevel bool, out *customRuleASTSummary) {
	// Always walk command/process substitutions inside assignment values and arguments,
	// and flag executable-loading environment overrides (PATH, LD_*, DYLD_*, etc.) for allow fail-closed.
	for _, a := range call.Assigns {
		if a.Name != nil && isCustomRuleExecEnvName(a.Name.Value) {
			out.hasExecEnv = true
		}
		if a.Value != nil {
			walkEmbeddedSubsts(a.Value, src, depth, vars, out)
		}
	}
	for _, w := range call.Args {
		walkEmbeddedSubsts(w, src, depth, vars, out)
	}
	// Pure variable assignment statement (e.g. `F=--force`).
	if len(call.Args) == 0 {
		for _, a := range call.Assigns {
			applyVarAssignment(a, vars, topLevel)
		}
		return
	}

	words := make([]string, len(call.Args))
	dyn := make([]bool, len(call.Args))
	tightWords := make([]string, len(call.Args))
	tightDyn := make([]bool, len(call.Args))
	tightPrefix := make([]string, len(call.Args))
	for i, word := range call.Args {
		words[i], dyn[i] = larkgate.ExecutionWord(word)
		tightWords[i], tightDyn[i], tightPrefix[i] = resolveWordWithVars(word, vars)
	}

	// Track `unset VAR` / `read VAR` at top-level so stale constants never survive.
	if topLevel && !dyn[0] {
		base0 := filepath.Base(words[0])
		if base0 == "unset" || base0 == "read" {
			for i := 1; i < len(words); i++ {
				if !dyn[i] && words[i] != "" && !strings.HasPrefix(words[i], "-") {
					vars[words[i]] = constShellVar{known: false}
					if words[i] == "PATH" {
						vars[pathStateVarKey] = constShellVar{known: false}
					}
				}
			}
		}
	}

	// Compute effective PATH for this invocation (starting from current shell PATH, then inline
	// call.Assigns, then wrapper assignments such as `env PATH=...`).
	callPath := vars[pathStateVarKey]
	for _, a := range call.Assigns {
		if a.Name == nil || a.Name.Value != "PATH" {
			continue
		}
		if a.Append || a.Array != nil || a.Index != nil || a.Naked {
			callPath = constShellVar{known: false}
			continue
		}
		if a.Value == nil {
			callPath = constShellVar{known: true, value: ""}
			continue
		}
		val, isDyn := resolveWordForPath(a.Value, vars)
		if isDyn {
			callPath = constShellVar{known: false}
		} else {
			callPath = constShellVar{known: true, value: val}
		}
	}

	// Inspect env -S / --split-string for embedded subcommands before larkgate.UnwrapCommand rejects -S.
	if envScript, envDyn, isEnvSplit := extractEnvSplitString(tightWords, tightDyn); isEnvSplit {
		out.hasShellWrapper = true
		if envDyn || envScript == "" {
			out.hasOpaque = true
		} else {
			childVars := cloneConstVars(vars)
			childVars[pathStateVarKey] = callPath
			extractInvocationsRecursive(envScript, depth+1, childVars, out)
		}
	}

	rawCallText := callSourceText(call, src, words)
	rest, parsed := larkgate.UnwrapCommand(words)
	offset := len(words) - len(rest)
	for _, w := range words[:offset] {
		if k, _, ok := strings.Cut(w, "="); ok && isCustomRuleExecEnvName(k) {
			out.hasExecEnv = true
		}
	}

	tightRest, tightParsed := larkgate.UnwrapCommand(tightWords)
	tightOffset := len(tightWords) - len(tightRest)
	// Also apply any wrapper PATH= assignment (e.g. `env PATH=/tmp/custom:$PATH del -f x`).
	for j := 0; j < tightOffset && j < len(call.Args); j++ {
		if k, _, ok := strings.Cut(words[j], "="); ok && k == "PATH" {
			resolvedArg, isDyn := resolveWordForPath(call.Args[j], vars)
			if isDyn {
				callPath = constShellVar{known: false}
			} else if _, pv, hasEq := strings.Cut(resolvedArg, "="); hasEq {
				callPath = constShellVar{known: true, value: pv}
			}
		}
	}

	if !parsed || !tightParsed {
		out.hasOpaque = true
		out.hasDynamicExec = true
		if len(words) > 0 || len(tightRest) > 0 {
			out.calls = append(out.calls, customRuleInvocation{
				rawText:           rawCallText,
				words:             words,
				dynamic:           dyn,
				dynamicExec:       true,
				tightWords:        tightRest,
				tightDynamic:      tightDyn[tightOffset:],
				tightStaticPrefix: tightPrefix[tightOffset:],
				tightDynamicExec:  len(tightRest) == 0 || tightDyn[tightOffset] || larkgate.DynamicCommandName(tightRest[0]),
				tightPathEnv:      callPath.value,
				tightPathDynamic:  !callPath.known,
			})
		}
		return
	}
	if len(rest) == 0 {
		return
	}

	execDyn := dyn[0] || larkgate.DynamicCommandName(words[0]) || dyn[offset] || larkgate.DynamicCommandName(rest[0])
	if execDyn {
		out.hasDynamicExec = true
	}
	tightExecDyn := len(tightRest) == 0 || tightDyn[tightOffset] || larkgate.DynamicCommandName(tightRest[0])
	// Keep raw (non-unwrapped) words for allow rules so command wrappers like sudo/env/xargs cannot
	// piggyback on an allow rule for the wrapped binary; keep unwrapped tightWords for tightening rules
	// so sudo/env/xargs cannot evade deny/confirm rules.
	out.calls = append(out.calls, customRuleInvocation{
		rawText:           rawCallText,
		words:             words,
		dynamic:           dyn,
		dynamicExec:       execDyn,
		tightWords:        tightRest,
		tightDynamic:      tightDyn[tightOffset:],
		tightStaticPrefix: tightPrefix[tightOffset:],
		tightDynamicExec:  tightExecDyn,
		tightPathEnv:      callPath.value,
		tightPathDynamic:  !callPath.known,
	})

	if len(tightRest) == 0 {
		return
	}
	base := filepath.Base(tightRest[0])
	if i := larkgate.ShellScriptIndex(tightRest); i >= 0 {
		out.hasShellWrapper = true
		if tightDyn[tightOffset+i] {
			out.hasOpaque = true
		} else {
			childVars := cloneConstVars(vars)
			childVars[pathStateVarKey] = callPath
			extractInvocationsRecursive(tightRest[i], depth+1, childVars, out)
		}
		return
	}
	if base == "eval" {
		out.hasShellWrapper = true
		childVars := cloneConstVars(vars)
		childVars[pathStateVarKey] = callPath
		// eval may mutate arbitrary variables in the current shell.
		for k := range vars {
			vars[k] = constShellVar{known: false}
		}
		if slices.Contains(tightDyn[tightOffset+1:], true) {
			out.hasOpaque = true
		} else if len(tightRest) > 1 {
			extractInvocationsRecursive(strings.Join(tightRest[1:], " "), depth+1, childVars, out)
		}
		return
	}
	if base == "source" || tightRest[0] == "." {
		for k := range vars {
			vars[k] = constShellVar{known: false}
		}
		out.hasOpaque = true
	}
}

func callSourceText(call *syntax.CallExpr, src string, words []string) string {
	if call != nil && len(call.Args) > 0 {
		start := int(call.Args[0].Pos().Offset())
		end := int(call.Args[len(call.Args)-1].End().Offset())
		if start >= 0 && end >= start && end <= len(src) {
			return strings.TrimSpace(src[start:end])
		}
	}
	return strings.Join(words, " ")
}

func isFileRedirectOp(op syntax.RedirOperator) bool {
	switch op {
	case syntax.RdrIn, syntax.RdrOut, syntax.AppOut, syntax.RdrInOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
		return true
	default:
		return false
	}
}

func recordRedir(rd *syntax.Redirect, vars map[string]constShellVar, out *customRuleASTSummary) {
	if rd == nil || rd.Word == nil || !isFileRedirectOp(rd.Op) {
		return
	}
	rawTarget, rawDyn, rawPrefix := resolveWordWithVars(rd.Word, nil)
	tightTarget, tightDyn, tightPrefix := resolveWordWithVars(rd.Word, vars)
	if rawDyn {
		out.hasDynamicRedir = true
	}
	out.redirs = append(out.redirs, customRuleRedir{
		writesFile:        shellcmd.WritesFile(rd.Op),
		target:            rawTarget,
		dynamic:           rawDyn,
		staticPrefix:      rawPrefix,
		tightTarget:       tightTarget,
		tightDynamic:      tightDyn,
		tightStaticPrefix: tightPrefix,
	})
}

func resolveWordWithVars(word *syntax.Word, vars map[string]constShellVar) (string, bool, string) {
	return shellcmd.DecodeWord(word, func(name string, _ bool) (string, bool) {
		v := vars[name]
		return v.value, v.known
	})
}

func extractEnvSplitString(words []string, dyn []bool) (string, bool, bool) {
	if len(words) < 2 || filepath.Base(words[0]) != "env" {
		return "", false, false
	}
	for i := 1; i < len(words); i++ {
		w := words[i]
		if w == "--" {
			return "", false, false
		}
		if w == "-S" || w == "--split-string" {
			if i+1 < len(words) {
				return words[i+1], dyn[i+1], true
			}
			return "", true, true
		}
		if strings.HasPrefix(w, "--split-string=") {
			return strings.TrimPrefix(w, "--split-string="), dyn[i], true
		}
		if strings.HasPrefix(w, "-S") && len(w) > 2 {
			return strings.TrimPrefix(w, "-S"), dyn[i], true
		}
	}
	return "", false, false
}

// matchCommandGateRules evaluates ordered custom rules against req and returns the effective verdict.
// Ineligible allow rules are skipped so they never shadow subsequent deny/confirm rules.
// If an earlier tightening rule matches conservatively (e.g. due to dynamic prefix arguments or dynamic
// redirection targets), it blocks any later allow rule while still letting a later exact deny escalate.
func matchCommandGateRules(rules []proto.CommandGateRule, req commandGateRuleRequest) (customRuleVerdict, bool) {
	if len(rules) == 0 {
		return customRuleVerdict{}, false
	}
	compiled, err := sharedCommandGateRuleCache.getOrCompile(rules)
	if err != nil || compiled == nil {
		return customRuleVerdict{}, false
	}
	ambientPath := req.pathEnv
	if ambientPath == "" {
		ambientPath = os.Getenv("PATH")
	}
	inv := extractCustomRuleInvocations(req.rawCommand, ambientPath)
	effectiveMode := req.permissionMode
	if effectiveMode == "" {
		effectiveMode = proto.ModeDefault
	}
	pathCache := make(map[bareExecLookupKey]string)
	var pendingConfirm *customRuleVerdict
	for i := range compiled.rules {
		cr := &compiled.rules[i]
		isAllow := cr.rule.Action == proto.CommandGateActionAllow
		// Never allow an ineligible allow rule to match or shadow later deny/confirm rules.
		if isAllow {
			if pendingConfirm != nil || !req.allowEligible || effectiveMode == proto.ModePlan {
				continue
			}
		}
		verdict, matched := cr.matchVerdict(req, effectiveMode, inv, pathCache)
		if !matched {
			continue
		}
		if !verdict.conservative {
			if pendingConfirm == nil || verdict.action == proto.CommandGateActionDeny {
				return verdict, true
			}
			// Earlier conservative confirm already tightened; exact confirm is equivalent, return earlier.
			return *pendingConfirm, true
		}
		if pendingConfirm == nil {
			vCopy := verdict
			pendingConfirm = &vCopy
		}
	}
	if pendingConfirm != nil {
		return *pendingConfirm, true
	}
	return customRuleVerdict{}, false
}

type criterionOutcome struct {
	matched      bool
	conservative bool
}

var (
	criterionNoMatch      = criterionOutcome{}
	criterionConservative = criterionOutcome{matched: true, conservative: true}
	criterionExact        = criterionOutcome{matched: true}
)

func combineCriteria(a, b criterionOutcome) criterionOutcome {
	if !a.matched || !b.matched {
		return criterionNoMatch
	}
	if a.conservative || b.conservative {
		return criterionConservative
	}
	return criterionExact
}

func (cr *compiledCommandGateRule) matchVerdict(req commandGateRuleRequest, effectiveMode string, inv customRuleASTSummary, pathCache map[bareExecLookupKey]string) (customRuleVerdict, bool) {
	isAllow := cr.rule.Action == proto.CommandGateActionAllow
	if len(cr.modes) > 0 && !cr.modes[effectiveMode] {
		return customRuleVerdict{}, false
	}
	if isAllow {
		if !cr.matchesAllow(req, effectiveMode, inv) {
			return customRuleVerdict{}, false
		}
		return customRuleVerdict{rule: cr.rule, action: proto.CommandGateActionAllow}, true
	}

	overall := criterionExact
	if cr.regex != nil {
		if !cr.regex.MatchString(req.rawCommand) && (req.analysisCommand == "" || !cr.regex.MatchString(req.analysisCommand)) {
			return customRuleVerdict{}, false
		}
	}
	if cr.hasExecOrPrefix {
		m := cr.matchTighteningExecAndPrefix(req, inv, pathCache)
		overall = combineCriteria(overall, m)
		if !overall.matched {
			return customRuleVerdict{}, false
		}
	}
	if cr.rule.PathGlob != "" {
		m := pathGlobMatchesTightening(cr.rule.PathGlob, req, inv)
		overall = combineCriteria(overall, m)
		if !overall.matched {
			return customRuleVerdict{}, false
		}
	}
	if overall.conservative {
		return customRuleVerdict{
			rule:         cr.rule,
			action:       proto.CommandGateActionConfirm,
			conservative: true,
		}, true
	}
	return customRuleVerdict{
		rule:   cr.rule,
		action: cr.rule.Action,
	}, true
}

// matchesAllow enforces uniform fail-closed static allowlist invariants across ALL matcher types.
func (cr *compiledCommandGateRule) matchesAllow(req commandGateRuleRequest, effectiveMode string, inv customRuleASTSummary) bool {
	if !req.allowEligible || effectiveMode == proto.ModePlan {
		return false
	}
	// Every allow rule requires a clean, completely static AST with no dynamic executables,
	// no opaque shell wrappers, no unresolved dynamic redirections, and no executable-env overrides.
	if !inv.astOK || inv.hasDynamicExec || inv.hasOpaque || inv.hasShellWrapper || inv.hasDynamicRedir || inv.hasExecEnv || len(inv.calls) == 0 {
		return false
	}
	// Static file write/append/read-write redirections (>, >>, >|, <>, &>, &>>) must never piggyback
	// on an allow rule unless path_glob explicitly constrains them, and sensitive/credential/system
	// redirection targets are always rejected. Harmless '<', fd duplications (2>&1), and /dev/null stay allowed.
	for _, rd := range inv.redirs {
		if rd.dynamic {
			return false
		}
		if isDevNullRedir(rd.target) {
			continue
		}
		resolved := shellcmd.ShellPath(rd.target, resolveExplicitFilePathWithHome(rd.target, req.cwd, req.home))
		if resolved == "" || isSensitiveAllowRedirTarget(rd.target, resolved, req) {
			return false
		}
		if rd.writesFile && cr.rule.PathGlob == "" {
			return false
		}
	}
	if cr.regex != nil {
		if !cr.regex.MatchString(req.rawCommand) {
			return false
		}
		for _, call := range inv.calls {
			if cr.hasExecOrPrefix {
				// When executable/prefix already constrains every invocation's command identity,
				// require the regex to match each individual invocation so compound commands cannot
				// smuggle unmatched subcommands.
				if !cr.regex.MatchString(call.rawText) && !cr.regex.MatchString(strings.Join(call.words, " ")) {
					return false
				}
			} else {
				// Without executable/prefix, match regex ONLY against each invocation's command head
				// (argv[0], or "interpreter scriptPath" for direct script execution with no inline-code
				// flags) so ordinary positional arguments (e.g. `other-command mycli` or `rm -rf mycli`)
				// and comments can never smuggle an unauthorized command.
				if !allowCommandHeadMatchesRegex(call, cr.regex) {
					return false
				}
			}
		}
	}
	if cr.hasExecOrPrefix {
		for _, call := range inv.calls {
			if !cr.invocationMatchesAllowExecAndPrefix(call, req.cwd) {
				return false
			}
		}
	}
	if cr.rule.PathGlob != "" {
		if !pathGlobMatchesAllow(cr.rule.PathGlob, req, inv) {
			return false
		}
	}
	return true
}

func (cr *compiledCommandGateRule) invocationMatchesAllowExecAndPrefix(call customRuleInvocation, cwd string) bool {
	if len(call.words) == 0 || call.dynamicExec {
		return false
	}
	if len(cr.execTargets) > 0 {
		matchedAny := false
		for _, want := range cr.execTargets {
			if executableTokenMatchesAllow(call.words[0], cwd, want) {
				matchedAny = true
				break
			}
		}
		if !matchedAny {
			return false
		}
	}
	if len(cr.rule.Prefix) > 0 {
		if len(call.words) < len(cr.rule.Prefix) {
			return false
		}
		if !executableTokenMatchesAllow(call.words[0], cwd, cr.rule.Prefix[0]) {
			return false
		}
		for i := 1; i < len(cr.rule.Prefix); i++ {
			if call.dynamic[i] || call.words[i] != cr.rule.Prefix[i] {
				return false
			}
		}
	}
	return true
}

func (cr *compiledCommandGateRule) matchTighteningExecAndPrefix(req commandGateRuleRequest, inv customRuleASTSummary, pathCache map[bareExecLookupKey]string) criterionOutcome {
	best := criterionNoMatch
	for _, call := range inv.calls {
		m := cr.invocationMatchesTighteningExecAndPrefix(call, req.cwd, pathCache)
		if m.matched && !m.conservative {
			return criterionExact
		}
		if m.conservative {
			best = criterionConservative
		}
	}
	if best.matched {
		return best
	}
	// If AST parsing failed, conservatively match when the raw command text names a restricted executable.
	if !inv.astOK && cr.execWordRe != nil {
		if cr.execWordRe.MatchString(req.rawCommand) || (req.analysisCommand != "" && cr.execWordRe.MatchString(req.analysisCommand)) {
			return criterionConservative
		}
	}
	return criterionNoMatch
}

func (cr *compiledCommandGateRule) invocationMatchesTighteningExecAndPrefix(call customRuleInvocation, cwd string, pathCache map[bareExecLookupKey]string) criterionOutcome {
	rule := cr.rule
	words := call.tightWords
	dyn := call.tightDynamic
	prefixes := call.tightStaticPrefix
	if len(words) == 0 {
		return criterionNoMatch
	}
	// Handle dynamic executable word (e.g. `"$GIT" push --force` or `"$CMD"`).
	if call.tightDynamicExec {
		targets := cr.execTargets
		if len(targets) == 0 && len(rule.Prefix) > 0 {
			targets = rule.Prefix[:1]
		}
		sp0 := prefixes[0]
		if sp0 != "" && len(targets) > 0 && !strings.Contains(sp0, "/") {
			// Tightening rules match executables by basename, so only rule out a dynamic executable
			// when a non-slashed static prefix provably contradicts every target basename.
			possible := false
			for _, wantExec := range targets {
				if strings.HasPrefix(filepath.Base(wantExec), sp0) {
					possible = true
					break
				}
			}
			if !possible {
				return criterionNoMatch
			}
		}
		if len(rule.Prefix) <= 1 || len(words) == 1 {
			return criterionConservative
		}
		// For multi-word prefix rules with a dynamic executable, conservatively confirm unless a static
		// argument word already contradicts the corresponding prefix word (and no earlier arg is dynamic).
		limit := min(len(words), len(rule.Prefix))
		for i := 1; i < limit; i++ {
			if dyn[i] {
				return criterionConservative
			}
			if words[i] != rule.Prefix[i] {
				return criterionNoMatch
			}
		}
		return criterionConservative
	}
	execMatched := true
	if len(cr.execTargets) > 0 {
		execMatched = false
		for _, want := range cr.execTargets {
			if executableTokenMatchesTightening(words[0], cwd, want, call.tightPathEnv, pathCache) {
				execMatched = true
				break
			}
		}
	}
	if len(rule.Prefix) > 0 && execMatched {
		execMatched = executableTokenMatchesTightening(words[0], cwd, rule.Prefix[0], call.tightPathEnv, pathCache)
	}
	if !execMatched {
		// If a bare command runs under a dynamically modified PATH that cannot be statically resolved,
		// conservatively require confirmation unless static prefix arguments already rule out this rule.
		if call.tightPathDynamic && !strings.Contains(words[0], "/") {
			for i := 1; i < len(rule.Prefix); i++ {
				if i >= len(words) {
					return criterionNoMatch
				}
				if !dyn[i] {
					if words[i] != rule.Prefix[i] {
						return criterionNoMatch
					}
					continue
				}
				sp := prefixes[i]
				if sp != "" && !strings.HasPrefix(rule.Prefix[i], sp) {
					return criterionNoMatch
				}
				return criterionConservative
			}
			return criterionConservative
		}
		return criterionNoMatch
	}
	if len(rule.Prefix) == 0 {
		return criterionExact
	}
	// Check prefix words 1..len(prefix)-1; a dynamic word in any prefix position that cannot be ruled out
	// triggers conservative confirmation rather than silently bypassing the tightening rule.
	for i := 1; i < len(rule.Prefix); i++ {
		if i >= len(words) {
			return criterionNoMatch
		}
		if !dyn[i] {
			if words[i] != rule.Prefix[i] {
				return criterionNoMatch
			}
			continue
		}
		// Dynamic word at position i: only rule out if a non-empty static prefix contradicts rule.Prefix[i]
		// AND there are no spaces/word-splitting hazards.
		sp := prefixes[i]
		if sp != "" && !strings.HasPrefix(rule.Prefix[i], sp) {
			return criterionNoMatch
		}
		return criterionConservative
	}
	return criterionExact
}

type bareExecLookupKey struct {
	name    string
	pathEnv string
	cwd     string
}

// resolveBareExecViaPath resolves a bare command name using pathEnv (falling back to os.Getenv("PATH")
// if empty) and follows symlinks via filepath.EvalSymlinks so symlink aliases on PATH (e.g. del -> /bin/rm)
// are caught by tightening rules. Results are memoized per evaluation in cache.
func resolveBareExecViaPath(name, pathEnv, cwd string, cache map[bareExecLookupKey]string) string {
	if name == "" || strings.Contains(name, "/") {
		return ""
	}
	key := bareExecLookupKey{name: name, pathEnv: pathEnv, cwd: cwd}
	if cache != nil {
		if resolved, ok := cache[key]; ok {
			return resolved
		}
	}
	var resolved string
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			dir = cwd
			if dir == "" {
				dir = "."
			}
		} else if !filepath.IsAbs(dir) && cwd != "" {
			dir = filepath.Join(cwd, dir)
		}
		cand := filepath.Join(dir, name)
		st, err := os.Stat(cand)
		if err != nil || st.IsDir() || st.Mode()&0o111 == 0 {
			continue
		}
		if real, err := filepath.EvalSymlinks(cand); err == nil && real != "" {
			resolved = filepath.Clean(real)
		} else {
			resolved = resolvePathThroughExistingAncestors(cand)
		}
		break
	}
	if cache != nil {
		cache[key] = resolved
	}
	return resolved
}

// executableTokenMatchesAllow compares argv0 against an allow rule's executable/prefix[0] strictly:
//   - A bare-name rule (no '/') matches ONLY a bare argv0 resolved via PATH (never ./mycli or /tmp/x/mycli).
//   - A path-qualified rule (contains '/') matches ONLY a path-qualified argv0 with an exact cleaned-path match.
func executableTokenMatchesAllow(argv0, cwd, want string) bool {
	if argv0 == "" || want == "" {
		return false
	}
	wantHasSlash := strings.Contains(want, "/")
	argvHasSlash := strings.Contains(argv0, "/")
	if !wantHasSlash {
		return !argvHasSlash && argv0 == want
	}
	if !argvHasSlash {
		return false
	}
	cleanWant := filepath.Clean(want)
	if filepath.Clean(argv0) == cleanWant {
		return true
	}
	if cwd != "" && !filepath.IsAbs(argv0) && filepath.IsAbs(cleanWant) {
		return filepath.Clean(filepath.Join(cwd, argv0)) == cleanWant
	}
	return false
}

// executableTokenMatchesTightening compares argv0 against a deny/confirm rule's executable/prefix[0]
// defensively so path-qualified rules (e.g. "/bin/rm") also catch normal PATH invocations ("rm",
// "/usr/bin/rm", "./rm") and symlink aliases (both path-qualified and bare names resolved via PATH).
func executableTokenMatchesTightening(argv0, cwd, want, pathEnv string, pathCache map[bareExecLookupKey]string) bool {
	if argv0 == "" || want == "" {
		return false
	}
	wantBase := filepath.Base(want)
	if filepath.Base(argv0) == wantBase {
		return true
	}
	cleanWant := filepath.Clean(want)
	if strings.Contains(want, "/") && strings.Contains(argv0, "/") {
		if filepath.Clean(argv0) == cleanWant {
			return true
		}
		if cwd != "" && !filepath.IsAbs(argv0) && filepath.IsAbs(cleanWant) {
			if filepath.Clean(filepath.Join(cwd, argv0)) == cleanWant {
				return true
			}
		}
	}
	var resolvedArgv string
	if strings.Contains(argv0, "/") {
		resolvedArgv = resolvePathThroughExistingAncestors(resolveExplicitFilePath(argv0, cwd))
	} else {
		resolvedArgv = resolveBareExecViaPath(argv0, pathEnv, cwd, pathCache)
	}
	if resolvedArgv != "" {
		if filepath.Base(resolvedArgv) == wantBase {
			return true
		}
		if strings.Contains(want, "/") {
			resolvedWant := resolvePathThroughExistingAncestors(cleanWant)
			if resolvedArgv == cleanWant || (resolvedWant != "" && resolvedArgv == resolvedWant) {
				return true
			}
		}
	}
	return false
}

var scriptInterpreters = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true,
	"node": true, "python": true, "python3": true, "perl": true, "ruby": true,
	"bun": true, "deno": true, "tsx": true, "ts-node": true,
}

// allowCommandHeadMatchesRegex checks whether an invocation's command head matches re:
// either argv[0] itself, or (for direct script execution like `node /opt/tools/mycli.js ...`
// with no flags before the script path) "argv[0] argv[1]".
func allowCommandHeadMatchesRegex(call customRuleInvocation, re *regexp.Regexp) bool {
	if len(call.words) == 0 || call.dynamicExec {
		return false
	}
	if re.MatchString(call.words[0]) {
		return true
	}
	if scriptInterpreters[filepath.Base(call.words[0])] && len(call.words) >= 2 &&
		!call.dynamic[1] && !strings.HasPrefix(call.words[1], "-") && call.words[1] != "" {
		head := call.words[0] + " " + call.words[1]
		if re.MatchString(head) {
			return true
		}
	}
	return false
}

func pathGlobMatchesAllow(pattern string, req commandGateRuleRequest, inv customRuleASTSummary) bool {
	// All file redirections (other than /dev/null) must stay strictly inside pattern and away from sensitive targets.
	for _, rd := range inv.redirs {
		if rd.dynamic {
			return false
		}
		if isDevNullRedir(rd.target) {
			continue
		}
		resolved := shellcmd.ShellPath(rd.target, resolveExplicitFilePathWithHome(rd.target, req.cwd, req.home))
		if resolved == "" || !strictPathMatchesGlob(pattern, resolved) || isSensitiveAllowRedirTarget(rd.target, resolved, req) {
			return false
		}
	}
	cwdInside := req.cwd != "" && strictPathMatchesGlob(pattern, req.cwd)
	for _, call := range inv.calls {
		// If cwd is outside pattern, every invocation must explicitly execute a path/script inside pattern.
		if !cwdInside {
			target := allowScriptPathOf(call, req.cwd)
			if target == "" || !strictPathMatchesGlob(pattern, target) {
				return false
			}
		}
		// Check executable path if it contains a slash.
		if len(call.words) > 0 && strings.Contains(call.words[0], "/") {
			execPath := resolveExplicitFilePath(call.words[0], req.cwd)
			if execPath == "" || !strictPathMatchesGlob(pattern, execPath) {
				return false
			}
		}
		// Check every argument (including bare non-option arguments resolved against cwd, so a bare
		// symlink like `/allowed/secret -> /prod/secret` in `cat secret` or `node script.js` cannot escape).
		for i := 1; i < len(call.words); i++ {
			if call.dynamic[i] {
				return false
			}
			w := call.words[i]
			if w == "" || strings.Contains(w, "://") {
				continue
			}
			if strings.HasPrefix(w, "-") {
				if _, after, ok := strings.Cut(w, "="); ok && after != "" && !strings.Contains(after, "://") {
					cand := resolveExplicitFilePath(after, req.cwd)
					if cand != "" && cand != "/dev/null" && !strictPathMatchesGlob(pattern, cand) {
						return false
					}
				}
				continue
			}
			cand := resolveExplicitFilePath(w, req.cwd)
			if cand == "" || cand == "/dev/null" {
				continue
			}
			if !strictPathMatchesGlob(pattern, cand) {
				return false
			}
		}
	}
	return true
}

func pathGlobMatchesTightening(pattern string, req commandGateRuleRequest, inv customRuleASTSummary) criterionOutcome {
	if req.cwd != "" && loosePathMatchesGlob(pattern, req.cwd) {
		return criterionExact
	}
	conservative := false
	// Inspect every file redirection target (literal, relative, symlinked, dangling symlink, or dynamic).
	for _, rd := range inv.redirs {
		if !rd.tightDynamic {
			if candidate := shellcmd.ShellPath(rd.tightTarget, resolveExplicitFilePath(rd.tightTarget, req.cwd)); candidate != "" && loosePathMatchesGlob(pattern, candidate) {
				return criterionExact
			}
			continue
		}
		// Dynamic redirection target: if static prefix itself already enters pattern (e.g. `/prod/"$FILE"`),
		// treat as exact match; otherwise conservatively require confirmation so `"$OUT"` never silently bypasses.
		if rd.tightStaticPrefix != "" {
			if prefCand := shellcmd.ShellPath(rd.tightStaticPrefix, resolveExplicitFilePath(rd.tightStaticPrefix, req.cwd)); prefCand != "" {
				if loosePathMatchesGlob(pattern, prefCand) || loosePathMatchesGlob(pattern, filepath.Join(prefCand, "__dynamic__")) {
					return criterionExact
				}
			}
		}
		conservative = true
	}
	for _, call := range inv.calls {
		for i, w := range call.tightWords {
			if !call.tightDynamic[i] {
				if candidate := resolvePathCandidate(w, req.cwd); candidate != "" && loosePathMatchesGlob(pattern, candidate) {
					return criterionExact
				}
				// Also check bare non-option filenames resolved against cwd when a symlink points into pattern.
				if i > 0 && w != "" && !strings.HasPrefix(w, "-") && !strings.Contains(w, "/") && !strings.Contains(w, "://") && req.cwd != "" {
					bare := filepath.Clean(filepath.Join(req.cwd, w))
					if loosePathMatchesGlob(pattern, bare) {
						return criterionExact
					}
				}
				continue
			}
			// Dynamic argument: check static prefix first, then decide if it can be provably excluded.
			sp := call.tightStaticPrefix[i]
			if sp != "" {
				if prefCand := resolvePathCandidate(sp, req.cwd); prefCand != "" {
					if loosePathMatchesGlob(pattern, prefCand) || loosePathMatchesGlob(pattern, filepath.Join(prefCand, "__dynamic__")) {
						return criterionExact
					}
				}
			}
			if dynamicArgMayEnterPathGlob(sp) {
				conservative = true
			}
		}
	}
	if !inv.astOK {
		for _, field := range strings.Fields(req.rawCommand) {
			trimmed := strings.Trim(field, `"'(),;<>`)
			if candidate := resolvePathCandidate(trimmed, req.cwd); candidate != "" && loosePathMatchesGlob(pattern, candidate) {
				return criterionExact
			}
		}
	}
	if conservative {
		return criterionConservative
	}
	return criterionNoMatch
}

// dynamicArgMayEnterPathGlob reports whether a dynamic argument with leading static prefix sp could
// expand to a path matching a tightening path_glob rule. Because an unresolved dynamic suffix can
// carry '..' traversal (e.g. `cat /tmp/"$FILE"` with FILE=../prod/secret) or name a symlink pointing
// into the protected glob, every non-option dynamic argument and every `--flag="$VAL"` argument
// conservatively returns true.
func dynamicArgMayEnterPathGlob(sp string) bool {
	if sp == "" {
		return true
	}
	if strings.HasPrefix(sp, "-") {
		_, after, hasEq := strings.Cut(sp, "=")
		if !hasEq {
			return false
		}
		return !strings.Contains(after, "://")
	}
	return !strings.Contains(sp, "://")
}

// resolveGlobPatternPrefix resolves symlinks in the leading static directory prefix
// of an absolute path_glob (before the first wildcard segment containing *, ?, or [),
// so symlinked system prefixes (such as macOS /var -> /private/var and /tmp -> /private/tmp)
// match resolved target paths without relaxing symlink-escape checks.
func resolveGlobPatternPrefix(pattern string) string {
	slash := strings.ReplaceAll(pattern, "\\", "/")
	absUnix := strings.HasPrefix(slash, "/")
	absWin := len(slash) >= 3 && ((slash[0] >= 'A' && slash[0] <= 'Z') || (slash[0] >= 'a' && slash[0] <= 'z')) && slash[1] == ':' && slash[2] == '/'
	if !absUnix && !absWin {
		return ""
	}
	parts := strings.Split(slash, "/")
	staticEnd := 1 // skip leading "" (Unix) or "C:" (Windows)
	for staticEnd < len(parts) {
		seg := parts[staticEnd]
		if seg == "" || seg == "." {
			staticEnd++
			continue
		}
		if seg == ".." || strings.ContainsAny(seg, "*?[") {
			break
		}
		staticEnd++
	}
	staticPrefix := strings.Join(parts[:staticEnd], "/")
	if staticPrefix == "" || staticPrefix == "/" || (absWin && len(staticPrefix) <= 2) {
		return ""
	}
	resolvedPrefix, ok := resolvePathWithDanglingSymlinks(filepath.FromSlash(staticPrefix))
	if !ok || resolvedPrefix == "" {
		return ""
	}
	resolvedSlash := strings.TrimRight(filepath.ToSlash(resolvedPrefix), "/")
	if resolvedSlash == "" {
		resolvedSlash = "/"
	}
	if staticEnd >= len(parts) {
		if resolvedSlash == slash {
			return ""
		}
		return resolvedSlash
	}
	suffix := strings.Join(parts[staticEnd:], "/")
	var combined string
	if resolvedSlash == "/" {
		combined = "/" + suffix
	} else {
		combined = resolvedSlash + "/" + suffix
	}
	if combined == slash {
		return ""
	}
	return combined
}

func strictPathMatchesGlob(pattern, target string) bool {
	clean := filepath.Clean(target)
	resolvedPat := resolveGlobPatternPrefix(pattern)
	if !proto.MatchCommandGatePathGlob(pattern, clean) &&
		(resolvedPat == "" || !proto.MatchCommandGatePathGlob(resolvedPat, clean)) {
		return false
	}
	resolved, ok := resolvePathWithDanglingSymlinks(clean)
	if !ok {
		return false
	}
	if resolved != "" && resolved != clean {
		if resolvedPat != "" {
			return proto.MatchCommandGatePathGlob(resolvedPat, resolved)
		}
		return proto.MatchCommandGatePathGlob(pattern, resolved)
	}
	return true
}

func loosePathMatchesGlob(pattern, target string) bool {
	clean := filepath.Clean(target)
	resolvedPat := resolveGlobPatternPrefix(pattern)
	if proto.MatchCommandGatePathGlob(pattern, clean) ||
		(resolvedPat != "" && proto.MatchCommandGatePathGlob(resolvedPat, clean)) {
		return true
	}
	resolved, ok := resolvePathWithDanglingSymlinks(clean)
	if !ok || resolved == "" || resolved == clean {
		return false
	}
	return proto.MatchCommandGatePathGlob(pattern, resolved) ||
		(resolvedPat != "" && proto.MatchCommandGatePathGlob(resolvedPat, resolved))
}

// resolvePathThroughExistingAncestors resolves symlinks even when the leaf file does not exist yet
// or is a dangling symlink (e.g. `/allowed/secret -> /prod/nonexistent`), bounded to 40 symlink hops.
func resolvePathThroughExistingAncestors(target string) string {
	resolved, ok := resolvePathWithDanglingSymlinks(target)
	if !ok {
		return ""
	}
	return resolved
}

// realPath resolves p through symlinks as far as it exists: its longest existing ancestor with
// the missing suffix restored, so two spellings of one place compare. It is the same pure
// resolution the node root's package-level realPath performs.
func realPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

func resolvePathWithDanglingSymlinks(target string) (string, bool) {
	return writeboundary.ResolveCommandGatePath(target, realPath)
}

func allowScriptPathOf(call customRuleInvocation, cwd string) string {
	if len(call.words) == 0 {
		return ""
	}
	if strings.Contains(call.words[0], "/") {
		return resolveExplicitFilePath(call.words[0], cwd)
	}
	if scriptInterpreters[filepath.Base(call.words[0])] && len(call.words) >= 2 &&
		!call.dynamic[1] && !strings.HasPrefix(call.words[1], "-") && call.words[1] != "" {
		return resolveExplicitFilePath(call.words[1], cwd)
	}
	return ""
}

func isDevNullRedir(rawTarget string) bool {
	if !shellcmd.IsDevNull(rawTarget) { // a POSIX path on every host (#32708)
		return false
	}
	resolved, ok := resolvePathWithDanglingSymlinks("/dev/null") // no volume (Windows): Git Bash's NUL, whatever \dev\null is
	return !filepath.IsAbs(rawTarget) || ok && (resolved == "" || resolved == "/dev/null")
}

func isSensitiveAllowRedirTarget(rawTarget, cleanTarget string, req commandGateRuleRequest) bool {
	resolved, ok := resolvePathWithDanglingSymlinks(cleanTarget)
	if !ok {
		return true
	}
	if okSens, _ := machinefile.ClassifySensitivePath(rawTarget, cleanTarget, resolved); okSens {
		return true
	}
	if isRestrictedAllowRedirSystemOrHomePath(cleanTarget, req.home) ||
		(resolved != "" && isRestrictedAllowRedirSystemOrHomePath(resolved, req.home)) {
		return true
	}
	if req.secretCheck != nil {
		if req.secretCheck(rawTarget, req.cwd) || req.secretCheck(cleanTarget, req.cwd) ||
			(resolved != "" && req.secretCheck(resolved, req.cwd)) {
			return true
		}
	}
	return false
}

func isRestrictedAllowRedirSystemOrHomePath(p, home string) bool {
	if p == "" {
		return false
	}
	slashed := filepath.ToSlash(filepath.Clean(p))
	for _, sysPrefix := range []string{"/etc", "/usr", "/bin", "/sbin", "/System", "/Library", "/proc", "/sys", "/dev", "/boot", "/root"} {
		if slashed == sysPrefix || strings.HasPrefix(slashed, sysPrefix+"/") {
			if slashed == "/dev/null" {
				return false
			}
			return true
		}
	}
	for _, marker := range []string{"/.lark-cli", "/.config/lark-cli", "/.persona", "/.claude", "/.gemini", "/.local/bin"} {
		if strings.HasSuffix(slashed, marker) || strings.Contains(slashed, marker+"/") {
			return true
		}
	}
	h := home
	if h == "" {
		h, _ = os.UserHomeDir()
	}
	if h != "" {
		cleanHome := filepath.ToSlash(filepath.Clean(h))
		if strings.HasPrefix(slashed, cleanHome+"/") {
			rel := strings.TrimPrefix(slashed, cleanHome+"/")
			if !strings.Contains(rel, "/") && strings.HasPrefix(rel, ".") {
				return true
			}
		}
	}
	return false
}

func resolveExplicitFilePathWithHome(word, cwd, home string) string {
	if word == "" || strings.Contains(word, "://") {
		return ""
	}
	if word == "~" || strings.HasPrefix(word, "~/") {
		h := home
		if h == "" {
			h, _ = os.UserHomeDir()
		}
		if h != "" {
			if word == "~" {
				word = h
			} else {
				word = filepath.Join(h, strings.TrimPrefix(word, "~/"))
			}
		}
	}
	return resolveExplicitFilePath(word, cwd)
}

func resolveExplicitFilePath(word, cwd string) string {
	if word == "" || strings.Contains(word, "://") {
		return ""
	}
	if filepath.IsAbs(word) {
		return filepath.Clean(word)
	}
	if cwd != "" {
		return filepath.Clean(filepath.Join(cwd, word))
	}
	return filepath.Clean(word)
}

func resolvePathCandidate(word, cwd string) string {
	if word == "" || !strings.Contains(word, "/") {
		return ""
	}
	if strings.Contains(word, "://") {
		return ""
	}
	if strings.HasPrefix(word, "-") {
		if _, after, ok := strings.Cut(word, "="); ok && strings.Contains(after, "/") {
			word = after
		} else {
			return ""
		}
	}
	if filepath.IsAbs(word) {
		return filepath.Clean(word)
	}
	if cwd != "" {
		return filepath.Clean(filepath.Join(cwd, word))
	}
	return filepath.Clean(word)
}

func commandTouchesGatedConnector(cfg proto.AssistantLark, v larkgate.LarkVerdict, rawCommand, analysisCommand string, gateWriteFound bool) bool {
	return len(v.Calls) > 0 ||
		len(v.Unread) > 0 ||
		v.CliWrite ||
		gateWriteFound ||
		v.NonCallMentionsGateOrCLI ||
		larkgate.TextMentionsGateOrCLI(cfg.Gates, rawCommand) ||
		larkgate.TextMentionsGateOrCLI(cfg.Gates, analysisCommand) ||
		larkgate.StrippedHeredocsMentionGateOrCLI(rawCommand, cfg.Gates)
}

func formatCustomRuleDenyReason(lang i18n.Lang, rule proto.CommandGateRule) string {
	if reason := strings.TrimSpace(rule.Reason); reason != "" {
		return reason
	}
	return i18n.T(lang, "node-larkgate.custom_rule_denied")
}

func formatCustomRuleAllowReason(lang i18n.Lang, rule proto.CommandGateRule) string {
	if reason := strings.TrimSpace(rule.Reason); reason != "" {
		return reason
	}
	return i18n.T(lang, "node-larkgate.custom_rule_allowed")
}

func formatCustomRuleConfirmSummary(lang i18n.Lang, rule proto.CommandGateRule, command string) string {
	header := strings.TrimSpace(rule.Reason)
	if header == "" {
		header = i18n.T(lang, "node-larkgate.custom_rule_confirm")
	}
	if name := strings.TrimSpace(rule.Name); name != "" {
		header = "[" + name + "] " + header
	}
	body := larkgate.PrettyBody(command)
	if body == "" {
		return header
	}
	return header + "\n" + body
}
