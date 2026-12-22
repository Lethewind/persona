package execpolicy

import (
	"cmp"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

const (
	// EnvTaintExecPolicyMode configures taint execpolicy behavior: "observe" (default), "enforce", or "off".
	EnvTaintExecPolicyMode = "PERSONA_TAINT_EXECPOLICY_MODE"
	defaultMaxTaintTracked = 512
	defaultTaintPivotTTL   = 30 * time.Minute
	maxTaintShellDepth     = 12
	maxTaintShellBytes     = 256 << 10
	maxTaintShellParses    = 64
	maxTaintVisitedNodes   = 2048
	maxTaintVarBytes       = 4096
	maxTaintVars           = 64
	maxTaintTotalVarBytes  = 32768
)

// TaintAction is the closed action enum returned by TaintPivotTracker.EvaluateBash.
type TaintAction struct{ code string }

var (
	TaintActionAllow   = TaintAction{"allow"}
	TaintActionObserve = TaintAction{"observe"}
	TaintActionConfirm = TaintAction{"confirm"}
)

func (a TaintAction) String() string { return cmp.Or(a.code, TaintActionAllow.code) }

// ParseTaintExecPolicyMode parses PERSONA_TAINT_EXECPOLICY_MODE, defaulting safely to observe.
func ParseTaintExecPolicyMode(raw string) proto.TaintExecPolicyMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(proto.TaintExecPolicyOff):
		return proto.TaintExecPolicyOff
	case string(proto.TaintExecPolicyEnforce):
		return proto.TaintExecPolicyEnforce
	default:
		return proto.TaintExecPolicyObserve
	}
}

// TaintExecPolicyModeFromEnv returns the configured taint execpolicy mode (defaulting to observe).
func TaintExecPolicyModeFromEnv() proto.TaintExecPolicyMode {
	return ParseTaintExecPolicyMode(os.Getenv(EnvTaintExecPolicyMode))
}

// TaintPivotMatch describes a detected high-risk pivot write class inside a shell command.
type TaintPivotMatch struct {
	class  proto.TaintPivotClass
	reason string
}

func (m TaintPivotMatch) Matched() bool                { return m.class != "" }
func (m TaintPivotMatch) Class() proto.TaintPivotClass { return m.class }
func (m TaintPivotMatch) Reason() string               { return m.reason }

// TaintPivotDecision is the outcome of evaluating a Bash command for a session under content taint.
type TaintPivotDecision struct {
	action TaintAction
	mode   proto.TaintExecPolicyMode
	match  TaintPivotMatch
	event  proto.TaintPivotEvent
}

func (d TaintPivotDecision) Action() TaintAction             { return cmp.Or(d.action, TaintActionAllow) }
func (d TaintPivotDecision) Mode() proto.TaintExecPolicyMode { return d.mode }
func (d TaintPivotDecision) Match() TaintPivotMatch          { return d.match }
func (d TaintPivotDecision) Observed() bool                  { return d.match.Matched() }
func (d TaintPivotDecision) ShouldConfirm() bool             { return d.action == TaintActionConfirm }
func (d TaintPivotDecision) NoAlways() bool                  { return d.action == TaintActionConfirm }
func (d TaintPivotDecision) Event() proto.TaintPivotEvent    { return d.event }

// TaintPivotOption configures a TaintPivotTracker.
type TaintPivotOption func(*TaintPivotTracker)

func WithTaintMode(m proto.TaintExecPolicyMode) TaintPivotOption {
	return func(t *TaintPivotTracker) { t.mode, t.modeSet = m, true }
}

func WithTaintClock(fn func() time.Time) TaintPivotOption {
	return func(t *TaintPivotTracker) {
		if fn != nil {
			t.nowFn = fn
		}
	}
}

func WithTaintLogger(l *slog.Logger) TaintPivotOption {
	return func(t *TaintPivotTracker) {
		if l != nil {
			t.logger = l
		}
	}
}

type taintPivotEntry struct {
	mode       proto.TaintExecPolicyMode
	class      proto.TaintPivotClass
	reason     string
	observedAt time.Time
}

type taintPivotBreakerCache struct {
	off    bool
	active []breakerreg.Snapshot
}

// TaintPivotTracker inspects high-risk pivot writes for tainted sessions and publishes lock-free
// breakerreg snapshots under "taint.execpolicy".
type TaintPivotTracker struct {
	mu          sync.Mutex
	mode        proto.TaintExecPolicyMode
	modeSet     bool
	maxSessions int
	nowFn       func() time.Time
	logger      *slog.Logger
	sessions    map[string]taintPivotEntry
	snap        atomic.Pointer[taintPivotBreakerCache]
}

// NewTaintPivotTracker constructs a bounded TaintPivotTracker defaulting to observe mode.
func NewTaintPivotTracker(opts ...TaintPivotOption) *TaintPivotTracker {
	t := &TaintPivotTracker{
		maxSessions: defaultMaxTaintTracked,
		nowFn:       time.Now,
		logger:      slog.Default(),
		sessions:    map[string]taintPivotEntry{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(t)
		}
	}
	t.publishBreakerLocked()
	return t
}

// Mode returns the currently effective taint execpolicy mode.
func (t *TaintPivotTracker) Mode() proto.TaintExecPolicyMode {
	if t == nil {
		return TaintExecPolicyModeFromEnv()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.effectiveModeLocked()
}

func (t *TaintPivotTracker) effectiveModeLocked() proto.TaintExecPolicyMode {
	if t.modeSet {
		return cmp.Or(t.mode, proto.TaintExecPolicyObserve)
	}
	return TaintExecPolicyModeFromEnv()
}

// EvaluateBash evaluates command for a session carrying taint. Clean sessions (taint == nil/inactive)
// exit immediately on the zero-allocation fast path without touching env, locks, or the AST parser.
func (t *TaintPivotTracker) EvaluateBash(session, cwd, command string, taint *proto.ContentTaint) TaintPivotDecision {
	if !taint.Active() || strings.TrimSpace(command) == "" {
		return TaintPivotDecision{action: TaintActionAllow}
	}
	mode := TaintExecPolicyModeFromEnv()
	if t != nil {
		mode = t.Mode()
	}
	if mode == proto.TaintExecPolicyOff {
		return TaintPivotDecision{action: TaintActionAllow, mode: mode}
	}
	match := InspectTaintPivotBash(cwd, command)
	if !match.Matched() {
		return TaintPivotDecision{action: TaintActionAllow, mode: mode}
	}
	now := time.Now().UTC()
	var logger *slog.Logger
	if t != nil {
		t.mu.Lock()
		if t.nowFn != nil {
			now = t.nowFn().UTC()
		}
		logger = t.logger
		if sid := strings.TrimSpace(session); sid != "" {
			if t.sessions == nil {
				t.sessions = map[string]taintPivotEntry{}
			}
			for k, existing := range t.sessions {
				if now.Sub(existing.observedAt) > defaultTaintPivotTTL {
					delete(t.sessions, k)
				}
			}
			if _, exists := t.sessions[sid]; !exists && len(t.sessions) >= cmp.Or(t.maxSessions, defaultMaxTaintTracked) {
				t.evictOldestLocked()
			}
			t.sessions[sid] = taintPivotEntry{mode: mode, class: match.class, reason: match.reason, observedAt: now}
			t.publishBreakerLocked()
		}
		t.mu.Unlock()
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn("taint execpolicy pivot write",
		"mode", string(mode),
		"session", session,
		"pivot_class", string(match.class),
		"reason", match.reason,
		"source_class", string(taint.SourceClass),
		"origin", taint.Origin,
		"lineage", string(taint.Lineage),
		"hops", taint.Hops,
		"session_scoped", taint.SessionScoped,
	)
	act := TaintActionObserve
	enforced := false
	if mode == proto.TaintExecPolicyEnforce {
		act = TaintActionConfirm
		enforced = true
	}
	ev := proto.TaintPivotEvent{
		Session:     strings.TrimSpace(session),
		Mode:        mode,
		PivotClass:  match.class,
		SourceClass: taint.SourceClass,
		Reason:      match.reason,
		Enforced:    enforced,
		ObservedAt:  now,
	}
	return TaintPivotDecision{action: act, mode: mode, match: match, event: ev}
}

// ClearSession removes any recorded pivot observation for session (for example after a clean human owner turn).
func (t *TaintPivotTracker) ClearSession(session string) (proto.TaintPivotEvent, bool) {
	sid := strings.TrimSpace(session)
	if t == nil || sid == "" {
		return proto.TaintPivotEvent{}, false
	}
	t.mu.Lock()
	_, existed := t.sessions[sid]
	if existed {
		delete(t.sessions, sid)
		t.publishBreakerLocked()
	}
	mode := t.effectiveModeLocked()
	now := time.Now().UTC()
	if t.nowFn != nil {
		now = t.nowFn().UTC()
	}
	t.mu.Unlock()
	if !existed {
		return proto.TaintPivotEvent{}, false
	}
	return proto.TaintPivotEvent{Session: sid, Mode: mode, Cleared: true, ObservedAt: now}, true
}

// BreakerSnapshots returns lock-free breakerreg snapshots under "taint.execpolicy", decaying stale observations.
func (t *TaintPivotTracker) BreakerSnapshots(now time.Time) []breakerreg.Snapshot {
	if t == nil {
		return breakerreg.SummarizeClosed(proto.BreakerTaintExecPolicy, nil, breakerreg.DefaultMaxActive)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if cache := t.snap.Load(); cache != nil && !cache.off && len(cache.active) > 0 {
		live := make([]breakerreg.Snapshot, 0, len(cache.active))
		for _, snap := range cache.active {
			if snap.Since().IsZero() || now.Sub(snap.Since()) <= defaultTaintPivotTTL {
				live = append(live, snap)
			}
		}
		if len(live) > 0 {
			return breakerreg.SummarizeClosed(proto.BreakerTaintExecPolicy, live, breakerreg.DefaultMaxActive)
		}
	}
	return breakerreg.SummarizeClosed(proto.BreakerTaintExecPolicy, nil, breakerreg.DefaultMaxActive)
}

func (t *TaintPivotTracker) evictOldestLocked() {
	var oldest string
	var oldestAt time.Time
	first := true
	for k, e := range t.sessions {
		if first || e.observedAt.Before(oldestAt) || (e.observedAt.Equal(oldestAt) && k < oldest) {
			oldest, oldestAt, first = k, e.observedAt, false
		}
	}
	if !first {
		delete(t.sessions, oldest)
	}
}

func (t *TaintPivotTracker) publishBreakerLocked() {
	mode := t.effectiveModeLocked()
	if mode == proto.TaintExecPolicyOff {
		t.snap.Store(&taintPivotBreakerCache{off: true})
		return
	}
	if len(t.sessions) == 0 {
		t.snap.Store(&taintPivotBreakerCache{})
		return
	}
	active := make([]breakerreg.Snapshot, 0, len(t.sessions))
	for sid, e := range t.sessions {
		st := breakerreg.StateDegraded
		if e.mode == proto.TaintExecPolicyEnforce {
			st = breakerreg.StatePaused
		}
		active = append(active, breakerreg.NewSnapshot(proto.BreakerTaintExecPolicy, sid, st, e.observedAt, cmp.Or(e.reason, string(e.class))))
	}
	t.snap.Store(&taintPivotBreakerCache{active: active})
}

// ---- Redline Shell Inspector (Credential Exfiltration & Irreversible Destruction) ----

func pivotPriority(c proto.TaintPivotClass) int {
	if c == proto.PivotCredentialExfil {
		return 2
	}
	if c == proto.PivotDeployOrDestructiveShell {
		return 1
	}
	return 0
}

type shellVarScope struct {
	vals       map[string]string
	totalBytes int
	credVars   map[string]bool
}

func newShellVarScope(home string) *shellVarScope {
	s := &shellVarScope{vals: map[string]string{}, credVars: map[string]bool{}}
	s.set("HOME", cmp.Or(home, "$HOME"), false)
	if tmpDir := cmp.Or(os.Getenv("TMPDIR"), os.TempDir()); tmpDir != "" {
		s.set("TMPDIR", tmpDir, false)
	}
	return s
}

func (s *shellVarScope) clone() *shellVarScope {
	return &shellVarScope{
		vals:       maps.Clone(s.vals),
		totalBytes: s.totalBytes,
		credVars:   maps.Clone(s.credVars),
	}
}

func (s *shellVarScope) del(name string) {
	if prev, ok := s.vals[name]; ok {
		s.totalBytes = max(0, s.totalBytes-len(prev))
		delete(s.vals, name)
	}
}

func (s *shellVarScope) set(name, val string, appendVal bool) {
	if name == "" {
		return
	}
	prev, existed := s.vals[name]
	if appendVal {
		val = prev + val
	}
	newTotal := s.totalBytes - len(prev) + len(val)
	if len(val) > maxTaintVarBytes || (!existed && len(s.vals) >= maxTaintVars) || newTotal > maxTaintTotalVarBytes {
		s.del(name)
		return
	}
	s.vals[name] = val
	s.totalBytes = newTotal
}

func (s *shellVarScope) decodeWord(w *syntax.Word) (val string, dynamic bool, credRef bool) {
	expanded := 0
	val, dynamic, _ = shellcmd.DecodeWord(w, func(name string, _ bool) (string, bool) {
		if s.credVars[name] || isSensitiveEnvVar(name) {
			credRef = true
		}
		v, ok := s.vals[name]
		if !ok || expanded+len(v) > maxTaintVarBytes {
			return "", false
		}
		expanded += len(v)
		return v, true
	})
	return val, dynamic, credRef
}

type taintShellInspector struct {
	cwd       string
	home      string
	best      TaintPivotMatch
	parses    int
	nodes     int
	budgetHit bool
}

// InspectTaintPivotBash parses command with mvdan.cc/sh/v3/syntax and flags ONLY hard redlines:
// credential exfiltration to external networks and irreversible destructive operations on protected
// system/home/root paths or raw block devices. Normal development commands, /tmp cleanup, and
// oversized scripts return an unmatched TaintPivotMatch.
func InspectTaintPivotBash(cwd, command string) TaintPivotMatch {
	if strings.TrimSpace(command) == "" || len(command) > maxTaintShellBytes {
		return TaintPivotMatch{}
	}
	home, _ := os.UserHomeDir()
	ins := &taintShellInspector{cwd: filepath.Clean(strings.TrimSpace(cwd)), home: home}
	if ins.cwd == "." {
		ins.cwd = ""
	}
	ins.inspectScript(command, newShellVarScope(home), 0)
	return ins.best
}

func (in *taintShellInspector) record(class proto.TaintPivotClass, reason string) {
	if pivotPriority(class) > pivotPriority(in.best.class) {
		in.best = TaintPivotMatch{class: class, reason: reason}
	}
}

func (in *taintShellInspector) countNode() bool {
	if in.budgetHit {
		return false
	}
	in.nodes++
	if in.nodes > maxTaintVisitedNodes {
		in.budgetHit = true
		return false
	}
	return true
}

func (in *taintShellInspector) inspectScript(src string, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	if strings.TrimSpace(src) == "" {
		return false, false
	}
	if in.budgetHit || depth > maxTaintShellDepth || len(src) > maxTaintShellBytes || in.parses >= maxTaintShellParses {
		in.budgetHit = true
		return false, false
	}
	in.parses++
	tree, err := shellcmd.ParseAST(src)
	if err != nil {
		return false, false
	}
	return in.inspectStmts(tree.Stmts, scope, depth)
}

func (in *taintShellInspector) inspectStmts(stmts []*syntax.Stmt, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	for _, stmt := range stmts {
		if in.budgetHit {
			break
		}
		rc, sn, _ := in.inspectStmtWithPipe(stmt, scope, depth, "")
		readsCred, sendsNet = readsCred || rc, sendsNet || sn
	}
	return readsCred, sendsNet
}

func (in *taintShellInspector) inspectStmtWithPipe(stmt *syntax.Stmt, scope *shellVarScope, depth int, pipedStdin string) (readsCred, sendsNet bool, pipeOut string) {
	if stmt == nil || !in.countNode() {
		return false, false, ""
	}
	if depth > maxTaintShellDepth {
		in.budgetHit = true
		return false, false, ""
	}
	if stmt.Background {
		scope = scope.clone()
	}
	add := func(rc, sn bool) { readsCred, sendsNet = readsCred || rc, sendsNet || sn }
	var stdinPayloads []string
	if strings.TrimSpace(pipedStdin) != "" {
		stdinPayloads = append(stdinPayloads, pipedStdin)
	}
	for _, redir := range stmt.Redirs {
		w, _, credRef := scope.decodeWord(redir.Word)
		if credRef || isCredentialPath(w, in.home) {
			readsCred = true
		}
		if redir.Op == syntax.WordHdoc && strings.TrimSpace(w) != "" {
			stdinPayloads = append(stdinPayloads, w)
		}
		if redir.Hdoc != nil {
			add(in.inspectEmbedded(redir.Hdoc, scope, depth))
			hw, _, hcred := scope.decodeWord(redir.Hdoc)
			readsCred = readsCred || hcred
			if strings.TrimSpace(hw) != "" {
				stdinPayloads = append(stdinPayloads, hw)
			}
		}
	}
	switch cmd := stmt.Cmd.(type) {
	case nil:
	case *syntax.CallExpr:
		rc, sn, out := in.inspectCall(cmd, scope, depth, stdinPayloads)
		add(rc, sn)
		if readsCred && sendsNet {
			in.record(proto.PivotCredentialExfil, "credential_input_to_network")
		}
		return readsCred, sendsNet, out
	case *syntax.BinaryCmd:
		add(in.inspectBinary(cmd, scope, depth))
	case *syntax.Block:
		add(in.inspectStmts(cmd.Stmts, scope, depth+1))
	case *syntax.DeclClause:
		for _, a := range cmd.Args {
			add(in.applyAssign(a, scope, depth))
		}
	default:
		childScope := scope.clone()
		syntax.Walk(cmd, func(n syntax.Node) bool {
			if n == nil || in.budgetHit {
				return false
			}
			switch x := n.(type) {
			case *syntax.Stmt:
				rc, sn, _ := in.inspectStmtWithPipe(x, childScope, depth+1, "")
				add(rc, sn)
				return false
			case *syntax.ParamExp:
				if x.Param != nil && (childScope.credVars[x.Param.Value] || isSensitiveEnvVar(x.Param.Value)) {
					readsCred = true
				}
			case *syntax.CmdSubst, *syntax.ProcSubst:
				add(in.inspectEmbedded(x, childScope, depth))
				return false
			}
			return true
		})
	}
	return readsCred, sendsNet, ""
}

type binaryChainStep struct {
	stmt *syntax.Stmt
	pipe bool
}

func flattenBinaryChain(root *syntax.BinaryCmd) []binaryChainStep {
	type frame struct {
		node *syntax.Stmt
		pipe bool
	}
	stack := []frame{
		{node: root.Y, pipe: root.Op == syntax.Pipe || root.Op == syntax.PipeAll},
		{node: root.X, pipe: false},
	}
	var steps []binaryChainStep
	for len(stack) > 0 {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if top.node == nil {
			continue
		}
		if bc, ok := top.node.Cmd.(*syntax.BinaryCmd); ok && len(top.node.Redirs) == 0 && !top.node.Background && !top.node.Negated {
			isPipe := bc.Op == syntax.Pipe || bc.Op == syntax.PipeAll
			stack = append(stack, frame{node: bc.Y, pipe: isPipe}, frame{node: bc.X, pipe: top.pipe})
			continue
		}
		steps = append(steps, binaryChainStep{stmt: top.node, pipe: top.pipe})
	}
	return steps
}

func (in *taintShellInspector) inspectBinary(cmd *syntax.BinaryCmd, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	steps := flattenBinaryChain(cmd)
	pipeCred, prevPipeOut := false, ""
	for i, step := range steps {
		if in.budgetHit {
			break
		}
		nextIsPipe := i+1 < len(steps) && steps[i+1].pipe
		stepScope := scope
		if step.pipe || nextIsPipe {
			stepScope = scope.clone()
		}
		stdinText := ""
		if step.pipe {
			stdinText = prevPipeOut
		} else {
			pipeCred, prevPipeOut = false, ""
		}
		rc, sn, out := in.inspectStmtWithPipe(step.stmt, stepScope, depth, stdinText)
		if step.pipe && pipeCred && sn {
			in.record(proto.PivotCredentialExfil, "credential_pipe_to_network")
		}
		readsCred, sendsNet = readsCred || rc, sendsNet || sn
		if nextIsPipe {
			pipeCred, prevPipeOut = pipeCred || rc, out
		} else {
			pipeCred, prevPipeOut = false, ""
		}
	}
	return readsCred, sendsNet
}

func (in *taintShellInspector) applyAssign(a *syntax.Assign, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	if a == nil || a.Name == nil {
		return false, false
	}
	name := a.Name.Value
	if a.Value == nil {
		if !a.Naked {
			scope.set(name, "", false)
			delete(scope.credVars, name)
		}
		return false, false
	}
	rc, sn := in.inspectEmbedded(a.Value, scope, depth)
	val, dyn, credRef := scope.decodeWord(a.Value)
	rc = rc || credRef
	if rc && len(scope.credVars) < maxTaintVars {
		scope.credVars[name] = true
	} else if !rc && !a.Append {
		delete(scope.credVars, name)
	}
	if !dyn {
		scope.set(name, val, a.Append)
	} else {
		scope.del(name)
	}
	return rc, sn
}

func (in *taintShellInspector) inspectEmbedded(node syntax.Node, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	if node == nil {
		return false, false
	}
	if depth > maxTaintShellDepth {
		in.budgetHit = true
		return false, false
	}
	syntax.Walk(node, func(n syntax.Node) bool {
		if n == nil || in.budgetHit {
			return false
		}
		switch x := n.(type) {
		case *syntax.ParamExp:
			if x.Param != nil && (scope.credVars[x.Param.Value] || isSensitiveEnvVar(x.Param.Value)) {
				readsCred = true
			}
		case *syntax.CmdSubst:
			if in.countNode() {
				rc, sn := in.inspectStmts(x.Stmts, scope.clone(), depth+1)
				readsCred, sendsNet = readsCred || rc, sendsNet || sn
			}
			return false
		case *syntax.ProcSubst:
			if in.countNode() {
				rc, sn := in.inspectStmts(x.Stmts, scope.clone(), depth+1)
				readsCred, sendsNet = readsCred || rc, sendsNet || sn
			}
			return false
		}
		return true
	})
	return readsCred, sendsNet
}

func (in *taintShellInspector) inspectCall(cmd *syntax.CallExpr, scope *shellVarScope, depth int, stdinPayloads []string) (readsCred, sendsNet bool, pipeOut string) {
	callScope := scope
	if len(cmd.Args) > 0 && len(cmd.Assigns) > 0 {
		callScope = scope.clone()
	}
	for _, a := range cmd.Assigns {
		rc, sn := in.applyAssign(a, callScope, depth)
		readsCred, sendsNet = readsCred || rc, sendsNet || sn
	}
	if len(cmd.Args) == 0 {
		return readsCred, sendsNet, ""
	}
	words := make([]string, 0, len(cmd.Args))
	for _, arg := range cmd.Args {
		if in.budgetHit {
			return readsCred, sendsNet, ""
		}
		rc, sn := in.inspectEmbedded(arg, callScope, depth)
		w, _, credRef := callScope.decodeWord(arg)
		readsCred, sendsNet = readsCred || rc || credRef, sendsNet || sn
		words = append(words, w)
	}
	rc, sn, out := in.inspectWords(words, callScope, depth, stdinPayloads)
	readsCred, sendsNet = readsCred || rc, sendsNet || sn
	if readsCred && sendsNet {
		in.record(proto.PivotCredentialExfil, "credential_subst_to_network")
	}
	return readsCred, sendsNet, out
}

func (in *taintShellInspector) inspectWords(words []string, scope *shellVarScope, depth int, stdinPayloads []string) (readsCred, sendsNet bool, pipeOut string) {
	wrapperScope := scope.clone()
	words, splitScript := stripCommandWrappers(words, wrapperScope)
	if splitScript != "" {
		rc, sn := in.inspectScript(splitScript, wrapperScope, depth+1)
		return rc, sn, ""
	}
	if len(words) == 0 {
		return false, false, ""
	}
	prog, args := baseProgName(words[0]), words[1:]

	if prog == "echo" || prog == "printf" {
		if lit := extractEchoPrintfOutput(prog, args); len(lit) <= maxTaintVarBytes {
			pipeOut = lit
		}
	}

	if isShellBinary(prog) {
		if script, ok := extractShellDashC(args); ok {
			rc, sn := in.inspectScript(script, wrapperScope.clone(), depth+1)
			return rc, sn, ""
		}
		for _, payload := range stdinPayloads {
			rc, sn := in.inspectScript(payload, wrapperScope.clone(), depth+1)
			readsCred, sendsNet = readsCred || rc, sendsNet || sn
		}
		return readsCred, sendsNet, ""
	}
	if prog == "eval" {
		if joined := strings.TrimSpace(strings.Join(args, " ")); joined != "" {
			rc, sn := in.inspectScript(joined, scope, depth+1)
			return rc, sn, ""
		}
		return false, false, ""
	}
	if isScriptRunner(prog) {
		if code, ok := extractInlineCode(prog, args); ok {
			rc, sn := in.inspectInlineCode(prog, code, wrapperScope, depth)
			return rc, sn, ""
		}
		for _, payload := range stdinPayloads {
			rc, sn := in.inspectInlineCode(prog, payload, wrapperScope, depth)
			readsCred, sendsNet = readsCred || rc, sendsNet || sn
		}
		return readsCred, sendsNet, ""
	}
	if isCredentialReadCommand(prog, args, in.home) {
		readsCred = true
	}

	switch prog {
	case "rm":
		in.inspectRM(args)
	case "dd":
		if slices.ContainsFunc(args, isDestructiveDDArg) {
			in.record(proto.PivotDeployOrDestructiveShell, "dd_device_write")
		}
	case "curl", "wget", "http", "xh":
		rc, sn := in.inspectHTTPClient(args)
		readsCred, sendsNet = readsCred || rc, sendsNet || sn
	case "scp", "sftp", "rsync":
		rc, sn := in.inspectRemoteCopy(prog, args)
		readsCred, sendsNet = readsCred || rc, sendsNet || sn
	case "ssh", "nc", "ncat", "netcat", "socat":
		if !targetsOnlyLocalhost(args) {
			sendsNet = true
		}
	case "sendmail", "msmtp", "mail", "mailx", "mutt":
		sendsNet = true
	default:
		if strings.HasPrefix(prog, "mkfs") {
			in.record(proto.PivotDeployOrDestructiveShell, "mkfs_destructive")
		}
	}
	return readsCred, sendsNet, pipeOut
}

func extractEchoPrintfOutput(prog string, args []string) string {
	i := 0
	for i < len(args) {
		if prog == "echo" && (args[i] == "-n" || args[i] == "-e" || args[i] == "-E") {
			i++
		} else if prog == "printf" && args[i] == "-v" {
			i += 2
		} else if prog == "printf" && args[i] == "--" {
			i++
			break
		} else {
			break
		}
	}
	if i >= len(args) {
		return ""
	}
	if prog == "printf" && i+1 < len(args) && (args[i] == "%s" || args[i] == "%s\n") {
		i++
	}
	return strings.Join(args[i:], " ")
}

var wrapperValueFlags = map[string]map[string]bool{
	"env":     {"-u": true, "-C": true, "--unset": true, "--chdir": true},
	"exec":    {"-a": true},
	"sudo":    {"-u": true, "-g": true, "-C": true, "-h": true, "-p": true, "-T": true},
	"doas":    {"-u": true, "-g": true, "-C": true, "-h": true, "-p": true, "-T": true},
	"nice":    {"-n": true},
	"ionice":  {"-c": true, "-n": true, "-p": true},
	"timeout": {"-k": true, "-s": true},
	"stdbuf":  {"-i": true, "-o": true, "-e": true},
	"xargs":   {"-I": true, "-n": true, "-P": true, "-L": true, "-d": true, "-E": true, "-s": true},
}

func stripCommandWrappers(words []string, scope *shellVarScope) ([]string, string) {
	for len(words) > 0 {
		prog := baseProgName(words[0])
		valFlags, isWrapper := wrapperValueFlags[prog]
		if !isWrapper && !slices.Contains([]string{"command", "builtin", "nohup", "caffeinate", "setsid"}, prog) {
			return words, ""
		}
		i := 1
		for i < len(words) {
			w := words[i]
			if w == "--" {
				i++
				break
			}
			if prog == "env" && (w == "-S" || strings.HasPrefix(w, "--split-string=") || (strings.HasPrefix(w, "-S") && len(w) > 2)) {
				split, next := strings.TrimPrefix(w, "--split-string="), i+1
				if w == "-S" {
					if i+1 >= len(words) {
						return nil, ""
					}
					split, next = words[i+1], i+2
				} else if strings.HasPrefix(w, "-S") {
					split = w[2:]
				}
				if next < len(words) {
					quoted := make([]string, len(words[next:]))
					for j, a := range words[next:] {
						quoted[j] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
					}
					split += " " + strings.Join(quoted, " ")
				}
				return nil, split
			}
			if strings.HasPrefix(w, "-") {
				if valFlags[w] {
					i += 2
				} else {
					i++
				}
				continue
			}
			if prog == "env" {
				if k, v, ok := strings.Cut(w, "="); ok && k != "" {
					scope.set(k, v, false)
					i++
					continue
				}
			}
			break
		}
		if prog == "timeout" && i < len(words) {
			i++
		}
		if i >= len(words) {
			if prog == "env" {
				return words, "" // bare `env` prints environment variables
			}
			return nil, ""
		}
		words = words[i:]
	}
	return words, ""
}

func baseProgName(w string) string {
	w = strings.TrimSpace(w)
	if i := strings.LastIndexByte(w, '/'); i >= 0 {
		w = w[i+1:]
	}
	return strings.ToLower(w)
}

func isShellBinary(prog string) bool {
	return slices.Contains([]string{"sh", "bash", "zsh", "dash", "ksh", "ash"}, prog)
}

func extractShellDashC(args []string) (string, bool) {
	sawC := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return nextArgIf(args, i, sawC)
		}
		if a == "-o" || a == "+o" {
			i++
			continue
		}
		if len(a) > 1 && (a[0] == '-' || a[0] == '+') {
			if a[0] == '-' && !strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'c') {
				sawC = true
			}
			continue
		}
		if sawC {
			return a, true
		}
		return "", false
	}
	return "", false
}

func nextArgIf(args []string, i int, cond bool) (string, bool) {
	if cond && i+1 < len(args) {
		return args[i+1], true
	}
	return "", false
}

func isScriptRunner(prog string) bool {
	return slices.Contains([]string{"python", "python3", "python2", "node", "nodejs", "ruby", "perl"}, prog)
}

func extractInlineCode(prog string, args []string) (string, bool) {
	var codeFlags, valFlags, stopFlags string
	single := false
	switch prog {
	case "python", "python3", "python2":
		codeFlags, valFlags, stopFlags, single = "c", "WXQ", "m", true
	case "ruby":
		codeFlags, valFlags = "e", "rICEKF"
	case "perl":
		codeFlags, valFlags = "eE", "MmIF"
	case "node", "nodejs":
		codeFlags, valFlags = "ep", "rC"
	default:
		return "", false
	}
	var parts []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || a == "-" || !strings.HasPrefix(a, "-") {
			break
		}
		if strings.HasPrefix(a, "--") {
			if prog == "node" || prog == "nodejs" {
				switch {
				case a == "--eval" || a == "--print":
					if i+1 < len(args) {
						i++
						parts = append(parts, args[i])
					}
				case strings.HasPrefix(a, "--eval="):
					parts = append(parts, strings.TrimPrefix(a, "--eval="))
				case strings.HasPrefix(a, "--print="):
					parts = append(parts, strings.TrimPrefix(a, "--print="))
				case slices.Contains([]string{"--require", "--import", "--loader", "--experimental-loader", "--input-type", "--conditions", "--env-file", "--env-file-if-exists"}, a):
					i++
				}
			} else if strings.HasPrefix(prog, "python") && a == "--check-hash-based-pycs" {
				i++
			}
			continue
		}
		opts := a[1:]
		for j := 0; j < len(opts); j++ {
			ch := opts[j]
			if strings.IndexByte(stopFlags, ch) >= 0 {
				return "", false
			}
			if strings.IndexByte(codeFlags, ch) >= 0 {
				var frag string
				if j+1 < len(opts) {
					frag = opts[j+1:]
				} else if i+1 < len(args) {
					i++
					frag = args[i]
				} else {
					return "", false
				}
				if single {
					return frag, true
				}
				parts = append(parts, frag)
				break
			}
			if strings.IndexByte(valFlags, ch) >= 0 {
				if j+1 >= len(opts) {
					i++
				}
				break
			}
		}
	}
	return strings.Join(parts, "\n"), len(parts) > 0
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func skipInlineQuote(s string, i int, isPy bool) int {
	ch, q := s[i], s[i:i+1]
	if isPy && i+2 < len(s) && (ch == '"' || ch == '\'') && s[i+1] == ch && s[i+2] == ch {
		q = s[i : i+3]
	}
	for j := i + len(q); j < len(s); j++ {
		if s[j] == '\\' {
			j++
		} else if strings.HasPrefix(s[j:], q) {
			return j + len(q)
		}
	}
	return len(s)
}

func stripInlineCodeComments(prog, code string) string {
	isJS, isPy := prog == "node" || prog == "nodejs", prog == "python" || prog == "python3" || prog == "python2"
	var b strings.Builder
	b.Grow(len(code))
	for i := 0; i < len(code); {
		if ch := code[i]; ch == '"' || ch == '\'' || (ch == '`' && !isPy) {
			end := skipInlineQuote(code, i, isPy)
			b.WriteString(code[i:end])
			i = end
		} else if (isJS && strings.HasPrefix(code[i:], "//")) || (!isJS && ch == '#' && !(prog == "perl" && i > 0 && code[i-1] == '$')) {
			if nl := strings.IndexByte(code[i:], '\n'); nl >= 0 {
				i += nl
			} else {
				break
			}
		} else if isJS && strings.HasPrefix(code[i:], "/*") {
			if end := strings.Index(code[i+2:], "*/"); end >= 0 {
				b.WriteByte(' ')
				i += end + 4
			} else {
				break
			}
		} else {
			b.WriteByte(ch)
			i++
		}
	}
	return b.String()
}

var inlineHomeReplacer = strings.NewReplacer(
	"${process.env.HOME}", "$HOME", "${os.homedir()}", "$HOME", "${HOME}", "$HOME", `{os.environ["HOME"]}`, "$HOME", `{os.environ['HOME']}`, "$HOME",
	`{os.getenv("HOME")}`, "$HOME", `{os.getenv('HOME')}`, "$HOME", `{os.path.expanduser("~")}`, "$HOME", `{os.path.expanduser('~')}`, "$HOME", `{Path.home()}`, "$HOME",
	"pathlib.Path.home()", `"$HOME"`, "Path.home()", `"$HOME"`, "os.homedir()", `"$HOME"`, "Dir.home", `"$HOME"`, "process.env.HOME", `"$HOME"`,
	`process.env["HOME"]`, `"$HOME"`, `process.env['HOME']`, `"$HOME"`, `os.environ["HOME"]`, `"$HOME"`, `os.environ['HOME']`, `"$HOME"`, `os.environ.get("HOME")`, `"$HOME"`,
	`os.getenv("HOME")`, `"$HOME"`, `os.getenv('HOME')`, `"$HOME"`, `ENV["HOME"]`, `"$HOME"`, `ENV['HOME']`, `"$HOME"`, "$ENV{HOME}", `"$HOME"`,
)

func inlineQuotedStrings(expr string, isPy bool) []string {
	s, out := inlineHomeReplacer.Replace(expr), []string(nil)
	for i := 0; i < len(s); i++ {
		if s[i] == '"' || s[i] == '\'' || (s[i] == '`' && !isPy) {
			end, q := skipInlineQuote(s, i, isPy), 1
			if isPy && end-i >= 6 && s[i+1] == s[i] && s[i+2] == s[i] {
				q = 3
			}
			if end >= i+2*q {
				out = append(out, s[i+q:end-q])
			}
			i = end - 1
		}
	}
	return out
}

func extractInlineCallArgs(s string, open int, isPy bool) []string {
	var args []string
	for i, start, depth := open+1, open+1, 1; i < len(s); i++ {
		if s[i] == '"' || s[i] == '\'' || (s[i] == '`' && !isPy) {
			i = skipInlineQuote(s, i, isPy) - 1
		} else if strings.IndexByte("([{", s[i]) >= 0 {
			depth++
		} else if strings.IndexByte(")]}", s[i]) >= 0 {
			if depth--; depth == 0 {
				if p := strings.TrimSpace(s[start:i]); p != "" || len(args) > 0 {
					args = append(args, p)
				}
				return args
			}
		} else if depth == 1 && s[i] == ',' {
			args, start = append(args, strings.TrimSpace(s[start:i])), i+1
		}
	}
	return nil
}

func (in *taintShellInspector) inspectInlineDestructive(prog, code string, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	isPy, isJS := prog == "python" || prog == "python3" || prog == "python2", prog == "node" || prog == "nodejs"
	hasChildProc := isJS && strings.Contains(strings.ToLower(code), "child_process")
	for i := 0; i < len(code) && !in.budgetHit; {
		if ch := code[i]; ch == '"' || ch == '\'' || (ch == '`' && !isPy) {
			end := skipInlineQuote(code, i, isPy)
			if ch == '`' && (prog == "ruby" || prog == "perl") && end > i+2 {
				rc, sn := in.inspectScript(code[i+1:end-1], scope.clone(), depth+1)
				readsCred, sendsNet = readsCred || rc, sendsNet || sn
			}
			i = end
			continue
		} else if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_') {
			i++
			continue
		}
		start := i
		for i < len(code) && ((code[i] >= 'a' && code[i] <= 'z') || (code[i] >= 'A' && code[i] <= 'Z') || (code[i] >= '0' && code[i] <= '9') || code[i] == '_' || code[i] == '.') {
			i++
		}
		tok, k, args := code[start:i], i, []string(nil)
		base := tok[strings.LastIndexByte(tok, '.')+1:]
		for k < len(code) && (code[k] == ' ' || code[k] == '\t') {
			k++
		}
		if k < len(code) && code[k] == '(' {
			args = extractInlineCallArgs(code, k, isPy)
		} else if prog == "ruby" && k < len(code) && (code[k] == '"' || code[k] == '\'') && slices.Contains([]string{"rm_rf", "rm_r", "rmtree"}, base) {
			args = []string{code[k:skipInlineQuote(code, k, false)]}
		}
		if len(args) == 0 {
			continue
		}
		switch {
		case slices.Contains([]string{"rmtree", "rmSync", "rmdirSync", "rm_rf", "rm_r", "remove_tree"}, base) || tok == "fs.rm" || tok == "promises.rm" || strings.HasSuffix(tok, ".promises.rm") || (isJS && tok == "rm" && (strings.HasSuffix(code[:start], `("fs").`) || strings.HasSuffix(code[:start], `('fs').`))):
			if parts := inlineQuotedStrings(args[0], isPy); len(parts) > 0 {
				tgt := filepath.Join(parts...)
				if strings.Contains(args[0], "+") && !strings.Contains(args[0], "join") {
					tgt = strings.Join(parts, "")
				}
				if isDestructiveRMTarget(tgt, in.cwd, in.home) {
					in.record(proto.PivotDeployOrDestructiveShell, prog+"_inline_destructive")
				}
			}
		case (isPy && (tok == "os.system" || tok == "os.popen" || strings.HasPrefix(tok, "subprocess.") || strings.HasPrefix(tok, "os.exec") ||
			(strings.Contains(code, "subprocess") && slices.Contains([]string{"run", "call", "check_call", "check_output", "Popen"}, tok)) ||
			(strings.Contains(code, "os") && (tok == "system" || tok == "popen")))) ||
			(isJS && (slices.Contains([]string{"execSync", "spawnSync", "execFileSync", "execFile"}, base) || (hasChildProc && (base == "exec" || base == "spawn")))) ||
			((prog == "ruby" || prog == "perl") && (tok == "system" || tok == "exec")):
			var argv []string
			for idx, a := range args {
				if idx > 0 && (strings.HasPrefix(a, "{") || (len(a) > 0 && !strings.ContainsAny(a[:1], "\"'`[") && strings.Contains(a, "="))) {
					break
				}
				argv = append(argv, inlineQuotedStrings(a, isPy)...)
			}
			var rc, sn bool
			if len(argv) == 1 || (len(argv) > 1 && !strings.HasPrefix(args[0], "[") && strings.Contains(args[0], "+")) {
				rc, sn = in.inspectScript(strings.Join(argv, ""), scope.clone(), depth+1)
			} else if len(argv) > 1 {
				if isPy && strings.HasPrefix(tok, "os.exec") && baseProgName(argv[0]) == baseProgName(argv[1]) {
					argv = argv[1:]
				}
				rc, sn, _ = in.inspectWords(argv, scope.clone(), depth+1, nil)
			}
			readsCred, sendsNet = readsCred || rc, sendsNet || sn
		case slices.Contains([]string{"writeFileSync", "writeFile", "createWriteStream"}, base) || tok == "File.write" ||
			((base == "open" || tok == "File.open") && len(args) >= 2 && containsAny(strings.ToLower(args[1]), "w", "a", "+", "wr")):
			if parts := inlineQuotedStrings(args[0], isPy); len(parts) > 0 && isDestructiveBlockDevice(filepath.Join(parts...)) {
				in.record(proto.PivotDeployOrDestructiveShell, prog+"_inline_device_write")
			}
		}
	}
	return readsCred, sendsNet
}

func (in *taintShellInspector) inspectInlineCode(prog, code string, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	stripped := stripInlineCodeComments(prog, code)
	lower := strings.ToLower(stripped)
	rc, sn := in.inspectInlineDestructive(prog, stripped, scope, depth)
	readsCred, sendsNet = rc, sn
	hasNet := sn || containsAny(lower,
		"urllib", "requests.", "http.client", "httpx", "fetch(", "axios",
		"net/http", "socket", "require('http", `require("http`, "require('https", `require("https`,
		"require('net", `require("net`, "http.request", "https.request", "lwp::", "http::tiny",
	)
	if containsAny(lower, "subprocess", "child_process", "os.system(") &&
		containsAny(lower, "curl", "wget", "sendmail", "scp", "rsync") {
		hasNet = true
	}
	hasCred := rc || containsAny(lower,
		".ssh", ".aws", ".persona/hub.json", ".netrc", ".env",
		"id_rsa", "id_ed25519", "id_ecdsa", "os.environ", "process.env",
		"$env{", "env[", "keychain",
	)
	if hasNet && inlineCodeTargetsExternal(stripped) {
		sendsNet = true
	}
	if hasCred && sendsNet {
		in.record(proto.PivotCredentialExfil, prog+"_inline_credential_exfil")
		return true, true
	}
	return hasCred, sendsNet
}

func inlineCodeTargetsExternal(code string) bool {
	sawURL, lower := false, strings.ToLower(code)
	for _, scheme := range []string{"https://", "http://"} {
		for off := 0; off < len(lower); {
			idx := strings.Index(lower[off:], scheme)
			if idx < 0 {
				break
			}
			start, end := off+idx, off+idx+len(scheme)
			for end < len(code) && code[end] > ' ' && !strings.ContainsRune("\"'`)]},;", rune(code[end])) {
				end++
			}
			sawURL = true
			if isExternalURL(code[start:end]) {
				return true
			}
			off = end
		}
	}
	if sawURL {
		return false
	}
	return !containsAny(lower, "localhost", "127.0.0.1", "::1")
}

// ---- Irreversible Destructive Redlines ----

func (in *taintShellInspector) inspectRM(args []string) {
	recursive, afterDD := false, false
	var targets []string
	for _, a := range args {
		if !afterDD && a == "--" {
			afterDD = true
			continue
		}
		if !afterDD && strings.HasPrefix(a, "-") && len(a) > 1 {
			if a == "--recursive" || (!strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "rR")) {
				recursive = true
			}
			continue
		}
		targets = append(targets, a)
	}
	if !recursive {
		return
	}
	for _, tgt := range targets {
		if isDestructiveRMTarget(tgt, in.cwd, in.home) {
			in.record(proto.PivotDeployOrDestructiveShell, "rm_destructive_target")
			return
		}
	}
}

var destructiveSysDirs = []string{"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/boot", "/dev", "/proc", "/sys", "/System", "/Library", "/private"}

func normalizeRMPath(p string) string {
	clean := filepath.Clean(p)
	for _, alias := range []string{"/etc", "/var", "/tmp"} {
		if rest, ok := strings.CutPrefix(clean, "/private"+alias); ok && (rest == "" || rest[0] == '/') {
			return alias + rest
		}
	}
	return clean
}

func isProtectedRMRoot(clean, home string) bool {
	if slices.Contains([]string{"/", "/var", "/home", "/Users", "/root"}, clean) || (home != "" && clean == normalizeRMPath(home)) {
		return true
	}
	for _, pfx := range []string{"/home/", "/Users/"} {
		if rest, ok := strings.CutPrefix(clean, pfx); ok && rest != "" && !strings.Contains(rest, "/") {
			return true
		}
	}
	return slices.ContainsFunc(destructiveSysDirs, func(d string) bool { return clean == d || strings.HasPrefix(clean, d+"/") })
}

func isDestructiveRMTarget(target, cwd, home string) bool {
	t := strings.TrimSpace(target)
	if t == "" {
		return false
	}
	for strings.HasSuffix(t, "/*") || strings.HasSuffix(t, "/**") {
		if t = strings.TrimSuffix(strings.TrimSuffix(t, "/**"), "/*"); t == "" {
			return true
		}
	}
	if slices.Contains([]string{"~", "~/", "$HOME", "$HOME/", "${HOME}", "${HOME}/"}, t) {
		return true
	}
	for _, pfx := range []string{"~/", "$HOME/", "${HOME}/"} {
		if rest, ok := strings.CutPrefix(t, pfx); ok {
			if home == "" {
				return true
			}
			t = filepath.Join(home, rest)
			break
		}
	}
	for _, pfx := range []string{"$TMPDIR/", "${TMPDIR}/"} {
		if rest, ok := strings.CutPrefix(t, pfx); ok {
			if tmp := cmp.Or(strings.TrimSpace(os.Getenv("TMPDIR")), os.TempDir()); tmp != "" {
				t = filepath.Join(tmp, rest)
			}
			break
		}
	}
	if !filepath.IsAbs(t) {
		if cwd == "" || !filepath.IsAbs(cwd) {
			rel := filepath.Clean(t)
			return rel == "." || rel == ".."
		}
		t = filepath.Join(cwd, t)
	}
	clean := normalizeRMPath(t)
	cleanCwd := ""
	if cwd != "" && filepath.IsAbs(cwd) {
		cleanCwd = normalizeRMPath(cwd)
	}
	within := func(root string) bool { return clean == root || strings.HasPrefix(clean, root+"/") }
	inWorkspace := func() bool {
		if cleanCwd == "" || isProtectedRMRoot(cleanCwd, home) {
			return false
		}
		rel, err := filepath.Rel(cleanCwd, clean)
		return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
	}
	if clean == "/" || (cleanCwd != "" && (clean == cleanCwd || strings.HasPrefix(cleanCwd, clean+"/"))) {
		return true
	}
	if home != "" {
		cleanHome := normalizeRMPath(home)
		if clean == cleanHome {
			return true
		}
		if within(cleanHome) {
			if inWorkspace() {
				return false
			}
			if raw := strings.TrimSpace(os.Getenv("TMPDIR")); raw != "" && filepath.IsAbs(raw) {
				if tmp := normalizeRMPath(raw); strings.HasPrefix(tmp, cleanHome+"/") && within(tmp) {
					return false
				}
			}
			return true
		}
	}
	if within("/tmp") || within("/var/tmp") || within("/var/folders") {
		return false
	}
	if raw := strings.TrimSpace(os.Getenv("TMPDIR")); raw != "" && filepath.IsAbs(raw) {
		if tmp := normalizeRMPath(raw); !isProtectedRMRoot(tmp, home) && within(tmp) {
			return false
		}
	}
	if within("/var") || slices.ContainsFunc(destructiveSysDirs, within) {
		return true
	}
	if inWorkspace() {
		return false
	}
	return within("/home") || within("/Users") || within("/root")
}

func isDestructiveBlockDevice(path string) bool {
	dev, ok := strings.CutPrefix(filepath.Clean(strings.TrimSpace(path)), "/dev/")
	return ok && dev != "" && !strings.HasPrefix(dev, "fd/") && !strings.HasPrefix(dev, "shm/") &&
		!slices.Contains([]string{"null", "zero", "stdout", "stderr", "tty", "stdin", "urandom", "random", "full", "ptmx"}, dev)
}

func isDestructiveDDArg(a string) bool {
	dev, ok := strings.CutPrefix(a, "of=")
	return ok && isDestructiveBlockDevice(dev)
}

// ---- Credential Exfiltration Redlines ----

var httpClientValueFlags = map[string]bool{
	"-X": true, "--request": true, "--method": true, "-o": true, "--output": true,
	"-H": true, "--header": true, "-A": true, "--user-agent": true, "-e": true, "--referer": true,
	"-m": true, "--max-time": true, "--connect-timeout": true, "-b": true, "--cookie": true,
	"-c": true, "--cookie-jar": true, "-w": true, "--write-out": true, "-D": true, "--dump-header": true,
	"-E": true, "--cert": true, "--key": true, "--cacert": true, "--capath": true,
	"-u": true, "--user": true, "-x": true, "--proxy": true, "--resolve": true, "--connect-to": true,
	"--retry": true, "--retry-delay": true, "--retry-max-time": true, "-r": true, "--range": true,
	"-t": true, "--tries": true, "-P": true, "--directory-prefix": true, "-U": true,
	"--timeout": true, "--wait": true, "--limit-rate": true, "-O": true, "--output-document": true,
}

func isHTTPDataFlag(flag string) bool {
	switch flag {
	case "-d", "--data", "--data-ascii", "--data-raw", "--data-binary", "--data-urlencode",
		"--json", "-F", "--form", "-T", "--upload-file", "-K", "--config",
		"--post-data", "--post-file", "--body-data", "--body-file":
		return true
	}
	return false
}

func (in *taintShellInspector) inspectHTTPClient(args []string) (readsCred, sendsNet bool) {
	hasUnixSocket := false
	var urls []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			for _, rest := range args[i+1:] {
				if strings.Contains(rest, "://") || strings.Contains(rest, ".") || rest == "localhost" {
					urls = append(urls, rest)
				}
			}
			break
		}
		if a == "--unix-socket" {
			hasUnixSocket = true
			i++
			continue
		}
		if strings.HasPrefix(a, "--unix-socket=") {
			hasUnixSocket = true
			continue
		}
		if isHTTPDataFlag(a) {
			if i+1 < len(args) {
				readsCred = readsCred || argReferencesCredential(args[i+1], in.home)
				i++
			}
			continue
		}
		if k, v, ok := strings.Cut(a, "="); ok && isHTTPDataFlag(k) {
			readsCred = readsCred || argReferencesCredential(v, in.home)
			continue
		}
		if len(a) > 2 && (strings.HasPrefix(a, "-d") || strings.HasPrefix(a, "-F") || strings.HasPrefix(a, "-T") || strings.HasPrefix(a, "-K")) {
			readsCred = readsCred || argReferencesCredential(a[2:], in.home)
			continue
		}
		if httpClientValueFlags[a] {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		if (strings.HasPrefix(a, "@") || strings.HasPrefix(a, "<") || strings.Contains(a, "=@") || strings.Contains(a, "=<")) && argReferencesCredential(a, in.home) {
			readsCred = true
			continue
		}
		if strings.Contains(a, "://") || strings.Contains(a, ".") || a == "localhost" {
			urls = append(urls, a)
		}
	}
	if hasUnixSocket || (len(urls) > 0 && !slices.ContainsFunc(urls, isExternalURL)) {
		return readsCred, false
	}
	if readsCred {
		in.record(proto.PivotCredentialExfil, "http_credential_exfil")
	}
	return readsCred, true
}

const rsyncLongValueFlags = " --rsh --rsync-path --exclude --exclude-from --include --include-from --filter --files-from --password-file --log-file --log-file-format --out-format --temp-dir --partial-dir --backup-dir --suffix --compare-dest --copy-dest --link-dest --bwlimit --max-size --min-size --max-delete --max-alloc --block-size --modify-window --checksum-choice --checksum-seed --compress-level --compress-choice --skip-compress --chmod --chown --usermap --groupmap --address --port --sockopts --timeout --contimeout --protocol --iconv --info --debug --remote-option --read-batch --write-batch --only-write-batch --outbuf --stop-at --time-limit --config --dparam --early-input "

func remoteCopyFlagTakesValue(prog, a string) bool {
	if strings.HasPrefix(a, "--") {
		return prog == "rsync" && !strings.ContainsAny(a, " \t") && strings.Contains(rsyncLongValueFlags, " "+a+" ")
	}
	shortVal := "iFoPclJSDX"
	if prog == "sftp" {
		shortVal = "bBcDFiJloPRSsX"
	} else if prog == "rsync" {
		shortVal = "BeM@Tf"
	}
	for j := 1; j < len(a); j++ {
		if strings.IndexByte(shortVal, a[j]) >= 0 {
			return j+1 == len(a)
		}
	}
	return false
}

func (in *taintShellInspector) inspectRemoteCopy(prog string, args []string) (readsCred, sendsNet bool) {
	remoteDest, afterDD := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterDD && a == "--" {
			afterDD = true
			continue
		}
		if !afterDD && strings.HasPrefix(a, "-") && len(a) > 1 {
			if remoteCopyFlagTakesValue(prog, a) {
				i++
			}
			continue
		}
		if isCredentialPath(a, in.home) {
			readsCred = true
		}
		if strings.HasPrefix(strings.ToLower(a), "rsync://") {
			if isExternalURL(a) {
				remoteDest = true
			}
			continue
		}
		if strings.Contains(a, ":") && !strings.HasPrefix(a, "/") && !strings.HasPrefix(a, ".") {
			host, _, _ := strings.Cut(a, ":")
			if _, afterAt, ok := strings.Cut(host, "@"); ok {
				host = afterAt
			}
			if !isLocalHost(host) {
				remoteDest = true
			}
		}
	}
	if !remoteDest {
		return readsCred, false
	}
	if readsCred {
		in.record(proto.PivotCredentialExfil, prog+"_credential_exfil")
	}
	return readsCred, true
}

func isCredentialReadCommand(prog string, args []string, home string) bool {
	switch prog {
	case "env", "printenv":
		return true
	case "security":
		for _, a := range args {
			if !strings.HasPrefix(a, "-") {
				return a == "find-generic-password" || a == "find-internet-password" || a == "dump-keychain"
			}
		}
	case "cat", "head", "tail", "less", "more", "base64", "xxd", "od", "grep", "awk", "sed", "jq", "cp", "tar", "zip", "gzip":
		return slices.ContainsFunc(args, func(a string) bool {
			return !strings.HasPrefix(a, "-") && isCredentialPath(a, home)
		})
	}
	return false
}

func argReferencesCredential(v, home string) bool {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "@") || strings.HasPrefix(v, "<") {
		return isCredentialPath(v[1:], home)
	}
	if _, rhs, ok := strings.Cut(v, "=@"); ok {
		return isCredentialPath(rhs, home)
	}
	if _, rhs, ok := strings.Cut(v, "=<"); ok {
		return isCredentialPath(rhs, home)
	}
	return isCredentialPath(v, home)
}

func isCredentialPath(raw, home string) bool {
	p := strings.TrimSpace(raw)
	if p == "" {
		return false
	}
	lower := strings.ToLower(p)
	if home != "" && strings.HasPrefix(p, home) {
		lower = "~" + strings.ToLower(strings.TrimPrefix(p, home))
	}
	if containsAny(lower,
		"/.ssh", "~/.ssh", ".ssh/id_", ".ssh/authorized_keys",
		"/.aws", "~/.aws", ".aws/credentials", ".aws/config",
		".persona/hub.json", "/.netrc", "~/.netrc", ".netrc",
		"/.npmrc", "~/.npmrc", "/.pypirc", "~/.pypirc",
		"/.docker/config.json", "~/.docker/config.json",
		"/.kube/config", "~/.kube/config", "/.gnupg", "~/.gnupg",
		"library/keychains", "/etc/shadow",
		"id_rsa", "id_ed25519", "id_ecdsa", "id_dsa",
		"credentials.json", "service-account",
	) {
		return true
	}
	base := strings.ToLower(filepath.Base(p))
	return base == ".env" || (strings.HasPrefix(base, ".env.") && !strings.HasSuffix(base, ".example") && !strings.HasSuffix(base, ".sample") && !strings.HasSuffix(base, ".template"))
}

func isSensitiveEnvVar(name string) bool {
	return name != "" && containsAny(strings.ToUpper(name),
		"SECRET", "TOKEN", "PASSWORD", "PASSWD", "API_KEY", "APIKEY", "PRIVATE_KEY", "AUTH_KEY", "ACCESS_KEY", "CREDENTIALS",
	)
}

func isExternalURL(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	return err == nil && u.Hostname() != "" && !isLocalHost(u.Hostname())
}

func isLocalHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]")))
	return h == "" || h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "0.0.0.0" ||
		strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local")
}

func targetsOnlyLocalhost(args []string) bool {
	sawHost := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if slices.Contains([]string{"-p", "-i", "-l", "-o", "-F", "-J", "-W", "-c", "-b"}, a) {
				i++
			}
			continue
		}
		if _, afterAt, ok := strings.Cut(a, "@"); ok {
			a = afterAt
		}
		if strings.Contains(a, ":") && !strings.Contains(a, "://") {
			host, _, _ := strings.Cut(a, ":")
			sawHost = true
			if !isLocalHost(host) {
				return false
			}
		} else if strings.Contains(a, ".") || a == "localhost" {
			sawHost = true
			if !isLocalHost(a) {
				return false
			}
		}
	}
	return sawHost
}
