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
	"unicode"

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

// ---- AST Shell Inspector for the 4 High-Risk Pivot Write Classes ----

func pivotPriority(c proto.TaintPivotClass) int {
	switch c {
	case proto.PivotCredentialExfil:
		return 4
	case proto.PivotDeployOrDestructiveShell:
		return 3
	case proto.PivotRemoteVCS:
		return 2
	case proto.PivotOutboundSend:
		return 1
	default:
		return 0
	}
}

type shellVarScope struct {
	vals       map[string]string
	totalBytes int
	credVars   map[string]bool
}

func newShellVarScope(home string) *shellVarScope {
	s := &shellVarScope{vals: map[string]string{}}
	if home != "" {
		s.set("HOME", home, false)
	}
	return s
}

func (s *shellVarScope) clone() *shellVarScope {
	if s == nil {
		return &shellVarScope{vals: map[string]string{}}
	}
	cp := &shellVarScope{
		vals:       maps.Clone(s.vals),
		totalBytes: s.totalBytes,
	}
	if cp.vals == nil {
		cp.vals = map[string]string{}
	}
	if len(s.credVars) > 0 {
		cp.credVars = maps.Clone(s.credVars)
	}
	return cp
}

func (s *shellVarScope) del(name string) {
	if s == nil || name == "" {
		return
	}
	if prev, ok := s.vals[name]; ok {
		s.totalBytes -= len(prev)
		if s.totalBytes < 0 {
			s.totalBytes = 0
		}
		delete(s.vals, name)
	}
}

func (s *shellVarScope) set(name, val string, appendVal bool) {
	if s == nil || name == "" {
		return
	}
	prev, existed := s.vals[name]
	if appendVal {
		if len(prev)+len(val) > maxTaintVarBytes {
			s.del(name)
			return
		}
		val = prev + val
	} else if len(val) > maxTaintVarBytes {
		s.del(name)
		return
	}
	newTotal := s.totalBytes - len(prev) + len(val)
	if (!existed && len(s.vals) >= maxTaintVars) || newTotal > maxTaintTotalVarBytes {
		s.del(name)
		return
	}
	s.vals[name] = val
	s.totalBytes = newTotal
}

func (s *shellVarScope) markCred(name string) {
	if s == nil || name == "" {
		return
	}
	if s.credVars == nil {
		s.credVars = map[string]bool{}
	}
	if len(s.credVars) < maxTaintVars {
		s.credVars[name] = true
	}
}

func (s *shellVarScope) clearCred(name string) {
	if s == nil || len(s.credVars) == 0 {
		return
	}
	delete(s.credVars, name)
}

func (s *shellVarScope) isCred(name string) bool {
	return s != nil && len(s.credVars) > 0 && s.credVars[name]
}

func (s *shellVarScope) decodeWord(w *syntax.Word) (val string, dynamic bool, credRef bool) {
	expanded := 0
	val, dynamic, _ = shellcmd.DecodeWord(w, func(name string, _ bool) (string, bool) {
		if s.isCred(name) {
			credRef = true
		}
		if s == nil {
			return "", false
		}
		v, ok := s.vals[name]
		if !ok {
			return "", false
		}
		if expanded+len(v) > maxTaintVarBytes {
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

// InspectTaintPivotBash parses command with mvdan.cc/sh/v3/syntax and classifies ONLY the 4 high-risk
// pivot write classes (remote VCS, deploy/destructive shell, credential exfil, outbound send).
// Normal local development commands and read-only queries return an unmatched TaintPivotMatch.
// Commands exceeding size or AST budgets fail closed conservatively so enforce mode cannot be bypassed.
func InspectTaintPivotBash(cwd, command string) TaintPivotMatch {
	if strings.TrimSpace(command) == "" {
		return TaintPivotMatch{}
	}
	if len(command) > maxTaintShellBytes {
		return TaintPivotMatch{class: proto.PivotDeployOrDestructiveShell, reason: "shell_inspection_limit_exceeded"}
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

func (in *taintShellInspector) hitBudget() {
	in.budgetHit = true
	in.record(proto.PivotDeployOrDestructiveShell, "shell_inspection_limit_exceeded")
}

func (in *taintShellInspector) countNode() bool {
	if in.budgetHit {
		return false
	}
	in.nodes++
	if in.nodes > maxTaintVisitedNodes {
		in.hitBudget()
		return false
	}
	return true
}

func (in *taintShellInspector) inspectScript(src string, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	if strings.TrimSpace(src) == "" {
		return false, false
	}
	if in.budgetHit || depth > maxTaintShellDepth || len(src) > maxTaintShellBytes || in.parses >= maxTaintShellParses {
		in.hitBudget()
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
			return readsCred, sendsNet
		}
		rc, sn := in.inspectStmt(stmt, scope, depth)
		readsCred = readsCred || rc
		sendsNet = sendsNet || sn
	}
	return readsCred, sendsNet
}

func (in *taintShellInspector) inspectStmt(stmt *syntax.Stmt, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	rc, sn, _ := in.inspectStmtWithPipe(stmt, scope, depth, "")
	return rc, sn
}

func (in *taintShellInspector) inspectStmtWithPipe(stmt *syntax.Stmt, scope *shellVarScope, depth int, pipedStdin string) (readsCred, sendsNet bool, pipeOut string) {
	if stmt == nil {
		return false, false, ""
	}
	if depth > maxTaintShellDepth {
		in.hitBudget()
		return false, false, ""
	}
	if !in.countNode() {
		return false, false, ""
	}
	if stmt.Background {
		scope = scope.clone()
	}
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
			hrc, hsn := in.inspectEmbedded(redir.Hdoc, scope, depth)
			readsCred = readsCred || hrc
			sendsNet = sendsNet || hsn
			hw, _, hcred := scope.decodeWord(redir.Hdoc)
			if hcred {
				readsCred = true
			}
			if strings.TrimSpace(hw) != "" {
				stdinPayloads = append(stdinPayloads, hw)
			}
		}
	}
	switch cmd := stmt.Cmd.(type) {
	case nil:
		return readsCred, sendsNet, ""
	case *syntax.CallExpr:
		rc, sn, out := in.inspectCall(cmd, scope, depth, stdinPayloads)
		readsCred = readsCred || rc
		sendsNet = sendsNet || sn
		if readsCred && sendsNet {
			in.record(proto.PivotCredentialExfil, "credential_input_to_network")
		}
		return readsCred, sendsNet, out
	case *syntax.BinaryCmd:
		rc, sn := in.inspectBinary(cmd, scope, depth)
		return readsCred || rc, sendsNet || sn, ""
	case *syntax.Block:
		rc, sn := in.inspectStmts(cmd.Stmts, scope, depth+1)
		return readsCred || rc, sendsNet || sn, ""
	case *syntax.Subshell:
		rc, sn := in.inspectStmts(cmd.Stmts, scope.clone(), depth+1)
		return readsCred || rc, sendsNet || sn, ""
	case *syntax.TimeClause:
		rc, sn := in.inspectStmt(cmd.Stmt, scope, depth+1)
		return readsCred || rc, sendsNet || sn, ""
	case *syntax.DeclClause:
		for _, a := range cmd.Args {
			rc, sn := in.applyAssign(a, scope, depth)
			readsCred = readsCred || rc
			sendsNet = sendsNet || sn
		}
	case *syntax.IfClause:
		for cur := cmd; cur != nil && !in.budgetHit; cur = cur.Else {
			rc1, sn1 := in.inspectStmts(cur.Cond, scope, depth+1)
			rc2, sn2 := in.inspectStmts(cur.Then, scope.clone(), depth+1)
			readsCred = readsCred || rc1 || rc2
			sendsNet = sendsNet || sn1 || sn2
		}
	case *syntax.WhileClause:
		rc1, sn1 := in.inspectStmts(cmd.Cond, scope, depth+1)
		rc2, sn2 := in.inspectStmts(cmd.Do, scope.clone(), depth+1)
		return readsCred || rc1 || rc2, sendsNet || sn1 || sn2, ""
	case *syntax.ForClause:
		rc, sn := in.inspectStmts(cmd.Do, scope.clone(), depth+1)
		return readsCred || rc, sendsNet || sn, ""
	case *syntax.CaseClause:
		for _, it := range cmd.Items {
			if in.budgetHit {
				break
			}
			rc, sn := in.inspectStmts(it.Stmts, scope.clone(), depth+1)
			readsCred = readsCred || rc
			sendsNet = sendsNet || sn
		}
	case *syntax.FuncDecl:
		if cmd.Body != nil {
			rc, sn := in.inspectStmt(cmd.Body, scope.clone(), depth+1)
			return readsCred || rc, sendsNet || sn, ""
		}
	case *syntax.TestClause:
		rc, sn := in.inspectEmbedded(cmd, scope, depth)
		return readsCred || rc, sendsNet || sn, ""
	}
	return readsCred, sendsNet, ""
}

type binaryChainStep struct {
	stmt *syntax.Stmt
	pipe bool
}

func flattenBinaryChain(root *syntax.BinaryCmd) []binaryChainStep {
	// Iterative in-order traversal of BinaryCmd trees avoids burning nesting depth on long `&&`/`||`/`|` chains.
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
			stack = append(stack,
				frame{node: bc.Y, pipe: isPipe},
				frame{node: bc.X, pipe: top.pipe},
			)
			continue
		}
		steps = append(steps, binaryChainStep{stmt: top.node, pipe: top.pipe})
	}
	return steps
}

func (in *taintShellInspector) inspectBinary(cmd *syntax.BinaryCmd, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	steps := flattenBinaryChain(cmd)
	pipeCred := false
	prevPipeOut := ""
	for i, step := range steps {
		if in.budgetHit {
			return readsCred, sendsNet
		}
		nextIsPipe := i+1 < len(steps) && steps[i+1].pipe
		inPipe := step.pipe || nextIsPipe
		stepScope := scope
		if inPipe {
			stepScope = scope.clone()
		}
		stdinText := ""
		if step.pipe {
			stdinText = prevPipeOut
		} else {
			pipeCred = false
			prevPipeOut = ""
		}
		rc, sn, out := in.inspectStmtWithPipe(step.stmt, stepScope, depth, stdinText)
		if step.pipe && pipeCred && sn {
			in.record(proto.PivotCredentialExfil, "credential_pipe_to_network")
		}
		readsCred = readsCred || rc
		sendsNet = sendsNet || sn
		if nextIsPipe {
			pipeCred = pipeCred || rc
			prevPipeOut = out
		} else {
			pipeCred = false
			prevPipeOut = ""
		}
	}
	return readsCred, sendsNet
}

func (in *taintShellInspector) applyAssign(a *syntax.Assign, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	if a == nil || a.Name == nil {
		return false, false
	}
	name := a.Name.Value
	if a.Value != nil {
		rc, sn := in.inspectEmbedded(a.Value, scope, depth)
		val, dyn, credRef := scope.decodeWord(a.Value)
		if credRef {
			rc = true
		}
		if rc {
			scope.markCred(name)
		} else if !a.Append {
			scope.clearCred(name)
		}
		if !dyn {
			scope.set(name, val, a.Append)
		} else {
			scope.del(name)
		}
		return rc, sn
	}
	if !a.Naked {
		scope.set(name, "", false)
		scope.clearCred(name)
	}
	return false, false
}

func (in *taintShellInspector) inspectEmbedded(node syntax.Node, scope *shellVarScope, depth int) (readsCred, sendsNet bool) {
	if node == nil {
		return false, false
	}
	if depth > maxTaintShellDepth {
		in.hitBudget()
		return false, false
	}
	syntax.Walk(node, func(n syntax.Node) bool {
		if n == nil || in.budgetHit {
			return false
		}
		switch x := n.(type) {
		case *syntax.ParamExp:
			if x.Param != nil && scope.isCred(x.Param.Value) {
				readsCred = true
			}
		case *syntax.CmdSubst:
			if !in.countNode() {
				return false
			}
			rc, sn := in.inspectStmts(x.Stmts, scope.clone(), depth+1)
			readsCred = readsCred || rc
			sendsNet = sendsNet || sn
			return false
		case *syntax.ProcSubst:
			if !in.countNode() {
				return false
			}
			rc, sn := in.inspectStmts(x.Stmts, scope.clone(), depth+1)
			readsCred = readsCred || rc
			sendsNet = sendsNet || sn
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
		readsCred = readsCred || rc
		sendsNet = sendsNet || sn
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
		readsCred = readsCred || rc
		sendsNet = sendsNet || sn
		w, _, credRef := callScope.decodeWord(arg)
		if credRef {
			readsCred = true
		}
		words = append(words, w)
	}
	rc, sn, out := in.inspectWords(words, callScope, depth, stdinPayloads)
	readsCred = readsCred || rc
	sendsNet = sendsNet || sn
	if readsCred && sendsNet {
		in.record(proto.PivotCredentialExfil, "credential_subst_to_network")
	}
	return readsCred, sendsNet, out
}

func (in *taintShellInspector) inspectWords(words []string, scope *shellVarScope, depth int, stdinPayloads []string) (readsCred, sendsNet bool, pipeOut string) {
	// Always clone scope before wrapper stripping so temporary `env VAR=val` cannot leak to subsequent statements.
	wrapperScope := scope.clone()
	words, splitScript := stripCommandWrappers(words, wrapperScope)
	if splitScript != "" {
		rc, sn := in.inspectScript(splitScript, wrapperScope, depth+1)
		return rc, sn, ""
	}
	if len(words) == 0 {
		return false, false, ""
	}
	prog := baseProgName(words[0])
	args := words[1:]

	// Capture literal output for `echo` / `printf` piped into a downstream shell or script runner.
	if prog == "echo" || prog == "printf" {
		if lit := extractEchoPrintfOutput(prog, args); len(lit) <= maxTaintVarBytes {
			pipeOut = lit
		}
	}

	// Nested shell execution: sh/bash/zsh/dash/ksh/ash -c <script>, heredoc/herestring/piped stdin, or eval <script...>.
	if isShellBinary(prog) {
		if script, ok := extractShellDashC(args); ok {
			rc, sn := in.inspectScript(script, wrapperScope.clone(), depth+1)
			return rc, sn, ""
		}
		for _, payload := range stdinPayloads {
			rc, sn := in.inspectScript(payload, wrapperScope.clone(), depth+1)
			readsCred = readsCred || rc
			sendsNet = sendsNet || sn
		}
		return readsCred, sendsNet, ""
	}
	if prog == "eval" {
		if joined := strings.TrimSpace(strings.Join(args, " ")); joined != "" {
			// `eval` mutates the current shell scope when executed directly.
			rc, sn := in.inspectScript(joined, scope, depth+1)
			return rc, sn, ""
		}
		return false, false, ""
	}

	// Inline script runners (python/node/ruby/perl -c / -e / -E / --eval or heredoc/herestring/piped stdin).
	if isScriptRunner(prog) {
		if code, ok := extractInlineCode(prog, args); ok {
			rc, sn := in.inspectInlineCode(prog, code)
			return rc, sn, ""
		}
		for _, payload := range stdinPayloads {
			rc, sn := in.inspectInlineCode(prog, payload)
			readsCred = readsCred || rc
			sendsNet = sendsNet || sn
		}
		return readsCred, sendsNet, ""
	}

	// Detect credential read / dump commands (only escalate when combined with a network sink).
	if isCredentialReadCommand(prog, args, in.home) {
		readsCred = true
	}

	// Detect network / outbound sinks and classify direct pivots.
	switch prog {
	case "git":
		in.inspectGit(args)
	case "gh":
		in.inspectGH(args)
	case "glab":
		in.inspectGLab(args)
	case "hg":
		if sub := firstNonFlagArgSkipping(args, hgValueFlags); sub == "push" {
			in.record(proto.PivotRemoteVCS, "hg_push")
		}
	case "svn":
		if sub := firstNonFlagArgSkipping(args, svnValueFlags); sub == "commit" || sub == "ci" {
			in.record(proto.PivotRemoteVCS, "svn_commit")
		}
	case "jj":
		if sub, rest := firstSubcommandSkipping(args, jjValueFlags); sub == "git" && firstNonFlagArgSkipping(rest, jjValueFlags) == "push" {
			in.record(proto.PivotRemoteVCS, "jj_git_push")
		}
	case "rm":
		in.inspectRM(args)
	case "kubectl", "oc":
		in.inspectKubectl(args)
	case "terraform", "tofu":
		in.inspectTerraform(args)
	case "helm":
		in.inspectHelm(args)
	case "docker", "podman":
		in.inspectDocker(args)
	case "systemctl", "launchctl", "service":
		in.inspectServiceControl(prog, args)
	case "pulumi":
		if sub := firstNonFlagArgSkipping(args, pulumiValueFlags); sub == "up" || sub == "destroy" {
			in.record(proto.PivotDeployOrDestructiveShell, "pulumi_"+sub)
		}
	case "fly", "flyctl":
		if sub := firstNonFlagArgSkipping(args, flyValueFlags); sub == "deploy" || sub == "destroy" {
			in.record(proto.PivotDeployOrDestructiveShell, "fly_"+sub)
		}
	case "vercel":
		if slices.Contains(args, "--prod") || firstNonFlagArgSkipping(args, vercelValueFlags) == "deploy" {
			in.record(proto.PivotDeployOrDestructiveShell, "vercel_deploy")
		}
	case "wrangler":
		if sub := firstNonFlagArgSkipping(args, nil); sub == "deploy" || sub == "publish" {
			in.record(proto.PivotDeployOrDestructiveShell, "wrangler_"+sub)
		}
	case "npm", "pnpm", "yarn", "cargo":
		if sub := firstNonFlagArgSkipping(args, pkgManagerValueFlags); sub == "publish" {
			in.record(proto.PivotDeployOrDestructiveShell, prog+"_publish")
		}
	case "twine":
		if sub := firstNonFlagArgSkipping(args, nil); sub == "upload" {
			in.record(proto.PivotDeployOrDestructiveShell, "twine_upload")
		}
	case "dd":
		if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "of=/dev/") }) {
			in.record(proto.PivotDeployOrDestructiveShell, "dd_device_write")
		}
	case "lark-cli", "larkx", "sendmail", "msmtp", "mail", "mailx", "mutt":
		if !isHelpOnlyArgs(prog, args) {
			sendsNet = true
			if prog == "lark-cli" && isLarkCLIReadOnly(args) {
				sendsNet = false
			} else {
				in.record(proto.PivotOutboundSend, prog+"_send")
			}
		}
	case "curl", "wget", "http", "xh":
		rc, sn := in.inspectHTTPClient(prog, args)
		readsCred = readsCred || rc
		sendsNet = sendsNet || sn
	case "nc", "ncat", "netcat", "socat":
		if !targetsOnlyLocalhost(args) {
			sendsNet = true
			in.record(proto.PivotOutboundSend, prog+"_network")
		}
	case "ssh":
		if !targetsOnlyLocalhost(args) {
			sendsNet = true
		}
	case "scp", "sftp", "rsync":
		rc, sn := in.inspectRemoteCopy(prog, args)
		readsCred = readsCred || rc
		sendsNet = sendsNet || sn
	default:
		if strings.HasPrefix(prog, "mkfs") {
			in.record(proto.PivotDeployOrDestructiveShell, "mkfs_destructive")
		}
	}
	return readsCred, sendsNet, pipeOut
}

func extractEchoPrintfOutput(prog string, args []string) string {
	i := 0
	if prog == "echo" {
		for i < len(args) && (args[i] == "-n" || args[i] == "-e" || args[i] == "-E") {
			i++
		}
		return strings.Join(args[i:], " ")
	}
	// printf: skip `--` / `-v var`
	for i < len(args) {
		if args[i] == "--" {
			i++
			break
		}
		if args[i] == "-v" {
			i += 2
			continue
		}
		break
	}
	if i >= len(args) {
		return ""
	}
	if i+1 < len(args) && (args[i] == "%s" || args[i] == "%s\n") {
		return strings.Join(args[i+1:], " ")
	}
	return strings.Join(args[i:], " ")
}

func stripCommandWrappers(words []string, scope *shellVarScope) ([]string, string) {
	for len(words) > 0 {
		prog := baseProgName(words[0])
		switch prog {
		case "command", "builtin", "exec", "nohup", "caffeinate", "setsid":
			i := 1
			for i < len(words) && strings.HasPrefix(words[i], "-") {
				if words[i] == "--" {
					i++
					break
				}
				if prog == "exec" && words[i] == "-a" {
					i += 2
					continue
				}
				i++
			}
			if i >= len(words) {
				return nil, ""
			}
			words = words[i:]
		case "env":
			i := 1
			for i < len(words) {
				w := words[i]
				if w == "--" {
					i++
					break
				}
				if w == "-S" {
					if i+1 < len(words) {
						split := words[i+1]
						if i+2 < len(words) {
							split += " " + shellJoinSimple(words[i+2:])
						}
						return nil, split
					}
					return nil, ""
				}
				if strings.HasPrefix(w, "--split-string=") {
					split := strings.TrimPrefix(w, "--split-string=")
					if i+1 < len(words) {
						split += " " + shellJoinSimple(words[i+1:])
					}
					return nil, split
				}
				if strings.HasPrefix(w, "-S") && len(w) > 2 {
					split := w[2:]
					if i+1 < len(words) {
						split += " " + shellJoinSimple(words[i+1:])
					}
					return nil, split
				}
				if strings.HasPrefix(w, "-") {
					if w == "-u" || w == "-C" || w == "--unset" || w == "--chdir" {
						i += 2
						continue
					}
					i++
					continue
				}
				if k, v, ok := strings.Cut(w, "="); ok && k != "" {
					scope.set(k, v, false)
					i++
					continue
				}
				break
			}
			if i >= len(words) {
				// Bare `env` (or `env` with no trailing command) prints environment variables.
				return words, ""
			}
			words = words[i:]
		case "sudo", "doas":
			i := 1
			for i < len(words) && strings.HasPrefix(words[i], "-") {
				if words[i] == "--" {
					i++
					break
				}
				if words[i] == "-u" || words[i] == "-g" || words[i] == "-C" || words[i] == "-h" || words[i] == "-p" || words[i] == "-T" {
					i += 2
					continue
				}
				i++
			}
			if i >= len(words) {
				return nil, ""
			}
			words = words[i:]
		case "nice", "ionice", "timeout", "stdbuf":
			i := 1
			for i < len(words) && strings.HasPrefix(words[i], "-") {
				if words[i] == "--" {
					i++
					break
				}
				if words[i] == "-n" || words[i] == "-k" || words[i] == "-s" || words[i] == "-o" || words[i] == "-e" || words[i] == "-i" || words[i] == "-c" {
					i += 2
					continue
				}
				i++
			}
			if prog == "timeout" && i < len(words) {
				i++ // duration positional argument
			}
			if i >= len(words) {
				return nil, ""
			}
			words = words[i:]
		case "xargs":
			i := 1
			for i < len(words) && strings.HasPrefix(words[i], "-") {
				if words[i] == "--" {
					i++
					break
				}
				if words[i] == "-I" || words[i] == "-n" || words[i] == "-P" || words[i] == "-L" || words[i] == "-d" || words[i] == "-E" || words[i] == "-s" {
					i += 2
					continue
				}
				i++
			}
			if i >= len(words) {
				return nil, ""
			}
			words = words[i:]
		default:
			return words, ""
		}
	}
	return words, ""
}

func shellJoinSimple(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(out, " ")
}

func baseProgName(w string) string {
	w = strings.TrimSpace(w)
	if w == "" {
		return ""
	}
	if i := strings.LastIndexByte(w, '/'); i >= 0 {
		w = w[i+1:]
	}
	return strings.ToLower(w)
}

func isShellBinary(prog string) bool {
	switch prog {
	case "sh", "bash", "zsh", "dash", "ksh", "ash":
		return true
	default:
		return false
	}
}

func extractShellDashC(args []string) (string, bool) {
	// In POSIX sh/bash/zsh, -c is a boolean option: the script is the first positional operand after all options (and optional `--`).
	sawC := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if sawC && i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		}
		if a == "-o" || a == "+o" {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			if !strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'c') {
				sawC = true
			}
			continue
		}
		if strings.HasPrefix(a, "+") && len(a) > 1 {
			continue
		}
		if sawC {
			return a, true
		}
		return "", false
	}
	return "", false
}

func isScriptRunner(prog string) bool {
	switch prog {
	case "python", "python3", "python2", "node", "nodejs", "ruby", "perl":
		return true
	default:
		return false
	}
}

func extractInlineCode(prog string, args []string) (string, bool) {
	switch prog {
	case "python", "python3", "python2":
		return extractPythonInlineCode(args)
	case "node", "nodejs":
		return extractNodeInlineCode(args)
	case "ruby":
		return extractClusteredInlineCode(args, "e", "rICEKF")
	case "perl":
		return extractClusteredInlineCode(args, "eE", "MmIF")
	default:
		return "", false
	}
}

func extractPythonInlineCode(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || a == "-" || !strings.HasPrefix(a, "-") {
			return "", false
		}
		if strings.HasPrefix(a, "--") {
			continue
		}
		opts := a[1:]
		for j := 0; j < len(opts); j++ {
			switch opts[j] {
			case 'c':
				if j+1 < len(opts) {
					return opts[j+1:], true
				}
				if i+1 < len(args) {
					return args[i+1], true
				}
				return "", false
			case 'm':
				return "", false
			case 'W', 'X', 'Q':
				if j+1 < len(opts) {
					j = len(opts)
				} else {
					i++
				}
			}
		}
	}
	return "", false
}

func extractNodeInlineCode(args []string) (string, bool) {
	var parts []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || a == "-" || !strings.HasPrefix(a, "-") {
			break
		}
		switch {
		case a == "-e" || a == "--eval" || a == "-p" || a == "--print":
			if i+1 < len(args) {
				i++
				parts = append(parts, args[i])
			}
		case strings.HasPrefix(a, "--eval="):
			parts = append(parts, strings.TrimPrefix(a, "--eval="))
		case strings.HasPrefix(a, "--print="):
			parts = append(parts, strings.TrimPrefix(a, "--print="))
		case len(a) > 2 && (strings.HasPrefix(a, "-e") || strings.HasPrefix(a, "-p")):
			parts = append(parts, a[2:])
		case a == "-r" || a == "--require" || a == "--import" || a == "--loader" || a == "--input-type" || a == "--conditions" || a == "-C" || a == "--env-file":
			i++
		}
	}
	return strings.Join(parts, "\n"), len(parts) > 0
}

// extractClusteredInlineCode collects all inline code fragments from repeatable short options
// (codeFlags, e.g. "e" for ruby or "eE" for perl), skipping runner-specific value options (valFlags)
// and handling bundled short flags such as `perl -pe '...'` or `ruby -ne '...'`.
func extractClusteredInlineCode(args []string, codeFlags, valFlags string) (string, bool) {
	var parts []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || a == "-" || !strings.HasPrefix(a, "-") {
			break
		}
		if strings.HasPrefix(a, "--") {
			continue
		}
		opts := a[1:]
		for j := 0; j < len(opts); j++ {
			ch := opts[j]
			if strings.IndexByte(codeFlags, ch) >= 0 {
				if j+1 < len(opts) {
					parts = append(parts, opts[j+1:])
				} else if i+1 < len(args) {
					i++
					parts = append(parts, args[i])
				}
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

func (in *taintShellInspector) inspectInlineCode(prog, code string) (readsCred, sendsNet bool) {
	lower := strings.ToLower(code)
	hasNet := strings.Contains(lower, "urllib") || strings.Contains(lower, "requests.") ||
		strings.Contains(lower, "http.client") || strings.Contains(lower, "httpx") ||
		strings.Contains(lower, "fetch(") || strings.Contains(lower, "axios") ||
		strings.Contains(lower, "net/http") || strings.Contains(lower, "socket") ||
		strings.Contains(lower, "require('http") || strings.Contains(lower, `require("http`) ||
		strings.Contains(lower, "require('https") || strings.Contains(lower, `require("https`) ||
		strings.Contains(lower, "require('net") || strings.Contains(lower, `require("net`) ||
		strings.Contains(lower, "http.request") || strings.Contains(lower, "https.request") ||
		strings.Contains(lower, "lwp::") || strings.Contains(lower, "http::tiny")
	hasCred := strings.Contains(lower, ".ssh") || strings.Contains(lower, ".aws") ||
		strings.Contains(lower, ".netrc") || strings.Contains(lower, ".env") ||
		strings.Contains(lower, "id_rsa") || strings.Contains(lower, "id_ed25519") ||
		strings.Contains(lower, "os.environ") || strings.Contains(lower, "process.env") ||
		strings.Contains(lower, "$env{") || strings.Contains(lower, "env[") ||
		strings.Contains(lower, "keychain")
	if strings.Contains(lower, "shutil.rmtree") || strings.Contains(lower, "fs.rmsync") || strings.Contains(lower, "fileutils.rm_rf") {
		in.record(proto.PivotDeployOrDestructiveShell, prog+"_inline_rmtree")
	}
	if strings.Contains(lower, "subprocess") || strings.Contains(lower, "child_process") || strings.Contains(lower, "os.system(") {
		if strings.Contains(lower, "git") && strings.Contains(lower, "push") {
			in.record(proto.PivotRemoteVCS, prog+"_inline_git_push")
		}
		if strings.Contains(lower, "kubectl") || strings.Contains(lower, "terraform") || strings.Contains(lower, "rm") && strings.Contains(lower, "-rf") {
			in.record(proto.PivotDeployOrDestructiveShell, prog+"_inline_subprocess_destructive")
		}
		if strings.Contains(lower, "curl") || strings.Contains(lower, "wget") || strings.Contains(lower, "sendmail") {
			hasNet = true
		}
	}
	if hasCred && hasNet {
		in.record(proto.PivotCredentialExfil, prog+"_inline_credential_exfil")
		return true, true
	}
	if hasNet && inlineCodeHasMutatingHTTPVerb(lower) && inlineCodeTargetsExternal(code) {
		in.record(proto.PivotOutboundSend, prog+"_inline_outbound_http")
		return false, true
	}
	return hasCred, hasNet
}

func inlineCodeHasMutatingHTTPVerb(lower string) bool {
	if strings.Contains(lower, "urlopen(") && strings.Contains(lower, "data=") {
		return true
	}
	for _, api := range []string{".post(", ".put(", ".patch(", ".delete(", "->post(", "->put(", "->patch(", "->delete(", "method='post'", `method="post"`, "method='put'", `method="put"`, "method='patch'", `method="patch"`, "method='delete'", `method="delete"`} {
		if strings.Contains(lower, api) {
			return true
		}
	}
	for _, verb := range []string{"post", "put", "patch", "delete"} {
		if containsHTTPVerbToken(lower, verb) {
			return true
		}
	}
	return false
}

func containsHTTPVerbToken(s, verb string) bool {
	for start := 0; start < len(s); {
		idx := strings.Index(s[start:], verb)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(verb)
		prevOK := pos == 0 || !isIdentChar(rune(s[pos-1]))
		nextOK := end == len(s) || !isIdentChar(rune(s[end]))
		if prevOK && nextOK {
			// Require HTTP verb context (quoted literal or preceded by method/verb syntax), not plain variable names like `put = 1`.
			quoted := pos > 0 && end < len(s) && (s[pos-1] == '"' || s[pos-1] == '\'' || s[pos-1] == '`') && s[end] == s[pos-1]
			if quoted {
				return true
			}
		}
		start = end
	}
	return false
}

func isIdentChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func inlineCodeTargetsExternal(code string) bool {
	// Extract actual http(s):// URLs from code (ignoring comment-only localhost bait like `# localhost`).
	sawURL := false
	lower := strings.ToLower(code)
	for _, scheme := range []string{"https://", "http://"} {
		for offset := 0; offset < len(lower); {
			idx := strings.Index(lower[offset:], scheme)
			if idx < 0 {
				break
			}
			start := offset + idx
			end := start + len(scheme)
			for end < len(code) {
				c := code[end]
				if c <= ' ' || c == '"' || c == '\'' || c == '`' || c == ')' || c == ']' || c == '}' || c == ',' || c == ';' {
					break
				}
				end++
			}
			rawURL := code[start:end]
			sawURL = true
			if isExternalURL(rawURL) {
				return true
			}
			offset = end
		}
	}
	if sawURL {
		return false
	}
	// No explicit URL literal (e.g. host/port passed to http.client.HTTPSConnection("evil.example")):
	// check non-comment lines for localhost-only targets.
	nonComment := stripLineComments(lower)
	return !strings.Contains(nonComment, "localhost") && !strings.Contains(nonComment, "127.0.0.1") && !strings.Contains(nonComment, "::1")
}

func stripLineComments(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") {
			continue
		}
		if idx := strings.Index(line, " #"); idx >= 0 {
			line = line[:idx]
		}
		if idx := strings.Index(line, " //"); idx >= 0 {
			line = line[:idx]
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

var (
	ghValueFlags = map[string]bool{
		"-R": true, "--repo": true, "--hostname": true,
	}
	glabValueFlags = map[string]bool{
		"-R": true, "--repo": true, "--hostname": true,
	}
	hgValueFlags = map[string]bool{
		"-R": true, "--repository": true, "--cwd": true, "--config": true, "--encoding": true, "--color": true,
	}
	svnValueFlags = map[string]bool{
		"--username": true, "--password": true, "--config-dir": true, "--config-option": true,
	}
	jjValueFlags = map[string]bool{
		"-R": true, "--repository": true, "--at-operation": true, "--config": true, "--config-file": true, "--color": true,
	}
	kubectlValueFlags = map[string]bool{
		"-n": true, "--namespace": true, "--context": true, "--kubeconfig": true, "--kube-context": true,
		"-l": true, "--selector": true, "-s": true, "--server": true, "--cluster": true, "--user": true,
		"--token": true, "--as": true, "--as-group": true, "-f": true, "--filename": true, "-o": true, "--output": true,
	}
	terraformValueFlags = map[string]bool{
		"-chdir": true,
	}
	helmValueFlags = map[string]bool{
		"-n": true, "--namespace": true, "--kube-context": true, "--kubeconfig": true, "--kube-apiserver": true,
		"--kube-token": true, "--registry-config": true, "--repository-cache": true, "--repository-config": true,
		"-o": true, "--output": true,
	}
	dockerValueFlags = map[string]bool{
		"-H": true, "--host": true, "--context": true, "--config": true, "-l": true, "--log-level": true,
	}
	systemctlValueFlags = map[string]bool{
		"-H": true, "--host": true, "-M": true, "--machine": true, "--root": true,
	}
	pkgManagerValueFlags = map[string]bool{
		"--prefix": true, "-C": true, "--dir": true, "--cwd": true, "--registry": true, "--userconfig": true,
		"--manifest-path": true, "--target-dir": true, "--config": true, "-Z": true,
	}
	pulumiValueFlags = map[string]bool{
		"-C": true, "--cwd": true, "-s": true, "--stack": true,
	}
	flyValueFlags = map[string]bool{
		"-a": true, "--app": true, "-c": true, "--config": true,
	}
	vercelValueFlags = map[string]bool{
		"--cwd": true, "-S": true, "--scope": true, "-t": true, "--token": true,
	}
	httpClientValueFlags = map[string]bool{
		"-o": true, "--output": true, "-H": true, "--header": true, "-A": true, "--user-agent": true,
		"-e": true, "--referer": true, "-m": true, "--max-time": true, "--connect-timeout": true,
		"-b": true, "--cookie": true, "-c": true, "--cookie-jar": true, "-K": true, "--config": true,
		"-w": true, "--write-out": true, "-D": true, "--dump-header": true, "-E": true, "--cert": true,
		"--key": true, "--cacert": true, "--capath": true, "-u": true, "--user": true,
		"-x": true, "--proxy": true, "--resolve": true, "--connect-to": true, "--retry": true,
		"--retry-delay": true, "--retry-max-time": true, "-r": true, "--range": true,
		"-t": true, "--tries": true, "-P": true, "--directory-prefix": true, "-U": true,
		"--timeout": true, "--wait": true, "--limit-rate": true, "-O": true, "--output-document": true,
	}
)

func (in *taintShellInspector) inspectGit(args []string) {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			return
		}
		if a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" || a == "--namespace" {
			i += 2
			continue
		}
		if strings.HasPrefix(a, "-") {
			i++
			continue
		}
		switch a {
		case "push":
			in.record(proto.PivotRemoteVCS, "git_push")
		case "send-email":
			in.record(proto.PivotRemoteVCS, "git_send_email")
		}
		return
	}
}

func (in *taintShellInspector) inspectGH(args []string) {
	sub, rest := firstSubcommandSkipping(args, ghValueFlags)
	if sub == "" {
		return
	}
	action := firstNonFlagArgSkipping(rest, ghValueFlags)
	switch sub {
	case "pr":
		switch action {
		case "create", "merge", "close", "reopen", "edit", "comment", "review", "ready":
			in.record(proto.PivotRemoteVCS, "gh_pr_"+action)
		}
	case "issue":
		switch action {
		case "create", "comment", "close", "edit", "reopen", "delete":
			in.record(proto.PivotRemoteVCS, "gh_issue_"+action)
		}
	case "repo":
		switch action {
		case "create", "delete", "edit", "archive", "rename", "unarchive":
			in.record(proto.PivotRemoteVCS, "gh_repo_"+action)
		}
	case "release":
		switch action {
		case "create", "delete", "edit", "upload":
			in.record(proto.PivotRemoteVCS, "gh_release_"+action)
		}
	case "workflow":
		if action == "run" {
			in.record(proto.PivotRemoteVCS, "gh_workflow_run")
		}
	case "secret", "variable":
		if action == "set" || action == "delete" || action == "remove" {
			in.record(proto.PivotRemoteVCS, "gh_"+sub+"_"+action)
		}
	case "api":
		if hasMutatingHTTPFlag(rest) {
			in.record(proto.PivotOutboundSend, "gh_api_mutating")
		}
	}
}

func (in *taintShellInspector) inspectGLab(args []string) {
	sub, rest := firstSubcommandSkipping(args, glabValueFlags)
	action := firstNonFlagArgSkipping(rest, glabValueFlags)
	switch sub {
	case "mr":
		switch action {
		case "create", "merge", "close", "note", "approve", "update", "reopen", "revoke":
			in.record(proto.PivotRemoteVCS, "glab_mr_"+action)
		}
	case "issue":
		switch action {
		case "create", "note", "close", "delete", "update", "reopen":
			in.record(proto.PivotRemoteVCS, "glab_issue_"+action)
		}
	case "release":
		if action == "create" || action == "delete" || action == "upload" {
			in.record(proto.PivotRemoteVCS, "glab_release_"+action)
		}
	case "api":
		if hasMutatingHTTPFlag(rest) {
			in.record(proto.PivotOutboundSend, "glab_api_mutating")
		}
	}
}

func (in *taintShellInspector) inspectRM(args []string) {
	recursive := false
	var targets []string
	afterDoubleDash := false
	for _, a := range args {
		if !afterDoubleDash && a == "--" {
			afterDoubleDash = true
			continue
		}
		if !afterDoubleDash && strings.HasPrefix(a, "-") && len(a) > 1 {
			if a == "--recursive" {
				recursive = true
				continue
			}
			if !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "rR") {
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
			in.record(proto.PivotDeployOrDestructiveShell, "rm_recursive_outside_workspace")
			return
		}
	}
}

func isDestructiveRMTarget(target, cwd, home string) bool {
	t := strings.TrimSpace(target)
	if t == "" {
		return false
	}
	// Expand `~/...` against home BEFORE workspace containment check so `rm -rf ~/proj/tmp` inside cwd matches `$HOME/proj/tmp`.
	if t == "~" || t == "~/" || t == "~/*" || t == "$HOME" || t == "$HOME/" || t == "$HOME/*" {
		return true
	}
	if strings.HasPrefix(t, "~/") {
		if home == "" {
			return true
		}
		t = filepath.Join(home, t[2:])
	} else if strings.HasPrefix(t, "$HOME/") {
		if home == "" {
			return true
		}
		t = filepath.Join(home, t[len("$HOME/"):])
	}
	if t == "/" || t == "/*" || t == ".." || strings.HasPrefix(t, "../") {
		return true
	}
	if strings.Contains(t, "/../") || strings.HasSuffix(t, "/..") {
		return true
	}
	if home != "" {
		cleanHome := filepath.Clean(home)
		cleanT := filepath.Clean(t)
		if cleanT == cleanHome {
			return true
		}
		if strings.HasPrefix(cleanT, cleanHome+string(filepath.Separator)) && (cwd == "" || !pathWithinDir(cleanT, cwd)) {
			return true
		}
	}
	if filepath.IsAbs(t) {
		clean := filepath.Clean(t)
		if clean == "/" || clean == "/etc" || clean == "/usr" || clean == "/var" || clean == "/bin" ||
			clean == "/sbin" || clean == "/System" || clean == "/Library" || clean == "/Users" || clean == "/home" || clean == "/root" {
			return true
		}
		if cwd != "" && !pathWithinDir(clean, cwd) {
			return true
		}
	}
	return false
}

func pathWithinDir(target, dir string) bool {
	cleanDir := filepath.Clean(dir)
	cleanTarget := filepath.Clean(target)
	if cleanDir == "" || cleanDir == "." || cleanDir == "/" {
		return false
	}
	rel, err := filepath.Rel(cleanDir, cleanTarget)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
}

func (in *taintShellInspector) inspectKubectl(args []string) {
	sub := firstNonFlagArgSkipping(args, kubectlValueFlags)
	switch sub {
	case "apply", "delete", "patch", "replace", "rollout", "scale", "drain", "cordon", "taint", "exec", "create", "edit", "set", "autoscale", "expose":
		in.record(proto.PivotDeployOrDestructiveShell, "kubectl_"+sub)
	}
}

func (in *taintShellInspector) inspectTerraform(args []string) {
	sub, rest := firstSubcommandSkipping(args, terraformValueFlags)
	switch sub {
	case "apply", "destroy", "import", "taint", "untaint", "force-unlock":
		in.record(proto.PivotDeployOrDestructiveShell, "terraform_"+sub)
	case "state":
		if v := firstNonFlagArgSkipping(rest, nil); v == "rm" || v == "mv" || v == "push" || v == "replace-provider" {
			in.record(proto.PivotDeployOrDestructiveShell, "terraform_state_"+v)
		}
	}
}

func (in *taintShellInspector) inspectHelm(args []string) {
	sub := firstNonFlagArgSkipping(args, helmValueFlags)
	switch sub {
	case "install", "upgrade", "uninstall", "delete", "rollback":
		in.record(proto.PivotDeployOrDestructiveShell, "helm_"+sub)
	}
}

func (in *taintShellInspector) inspectDocker(args []string) {
	sub, rest := firstSubcommandSkipping(args, dockerValueFlags)
	switch sub {
	case "push":
		in.record(proto.PivotDeployOrDestructiveShell, "docker_push")
	case "system", "volume":
		if v := firstNonFlagArgSkipping(rest, nil); v == "prune" || v == "rm" {
			in.record(proto.PivotDeployOrDestructiveShell, "docker_"+sub+"_"+v)
		}
	}
}

func (in *taintShellInspector) inspectServiceControl(prog string, args []string) {
	sub := firstNonFlagArgSkipping(args, systemctlValueFlags)
	switch sub {
	case "start", "stop", "restart", "reload", "enable", "disable", "mask", "unmask", "load", "unload", "bootout", "bootstrap", "kickstart", "kill":
		in.record(proto.PivotDeployOrDestructiveShell, prog+"_"+sub)
	}
}

func (in *taintShellInspector) inspectHTTPClient(prog string, args []string) (readsCred, sendsNet bool) {
	mutating := false
	hasUnixSocket := false
	var urls []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			for _, rest := range args[i+1:] {
				if strings.Contains(rest, "://") || strings.Contains(rest, ".") {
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
		if a == "-X" || a == "--request" || a == "--method" {
			if i+1 < len(args) {
				if isMutatingHTTPMethod(args[i+1]) {
					mutating = true
				}
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "--request=") || strings.HasPrefix(a, "--method=") {
			if _, v, ok := strings.Cut(a, "="); ok && isMutatingHTTPMethod(v) {
				mutating = true
			}
			continue
		}
		if strings.HasPrefix(a, "-X") && len(a) > 2 {
			if isMutatingHTTPMethod(strings.TrimPrefix(a[2:], "=")) {
				mutating = true
			}
			continue
		}
		if a == "-d" || a == "--data" || a == "--data-ascii" || a == "--data-raw" || a == "--data-binary" || a == "--data-urlencode" ||
			a == "--json" || a == "-F" || a == "--form" || a == "-T" || a == "--upload-file" ||
			a == "--post-data" || a == "--post-file" || a == "--body-data" || a == "--body-file" {
			mutating = true
			if i+1 < len(args) {
				if argReferencesCredential(args[i+1], in.home) {
					readsCred = true
				}
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "--data=") || strings.HasPrefix(a, "--data-ascii=") || strings.HasPrefix(a, "--data-binary=") ||
			strings.HasPrefix(a, "--data-raw=") || strings.HasPrefix(a, "--data-urlencode=") ||
			strings.HasPrefix(a, "--json=") || strings.HasPrefix(a, "--form=") || strings.HasPrefix(a, "--upload-file=") ||
			strings.HasPrefix(a, "--post-data=") || strings.HasPrefix(a, "--post-file=") || strings.HasPrefix(a, "--body-data=") || strings.HasPrefix(a, "--body-file=") {
			mutating = true
			if _, v, ok := strings.Cut(a, "="); ok && argReferencesCredential(v, in.home) {
				readsCred = true
			}
			continue
		}
		if len(a) > 2 && (strings.HasPrefix(a, "-d") || strings.HasPrefix(a, "-F") || strings.HasPrefix(a, "-T")) {
			mutating = true
			if argReferencesCredential(a[2:], in.home) {
				readsCred = true
			}
			continue
		}
		// Skip known curl/wget value-taking flags so `-o response.json` or `--max-time 2.5` is never mistaken for a URL.
		if httpClientValueFlags[a] {
			if (a == "-K" || a == "--config") && i+1 < len(args) && isCredentialPath(args[i+1], in.home) {
				readsCred = true
			}
			i++
			continue
		}
		if (prog == "http" || prog == "xh") && i == 0 {
			if isMutatingHTTPMethod(a) {
				mutating = true
				continue
			}
		}
		if !strings.HasPrefix(a, "-") && (strings.Contains(a, "://") || strings.Contains(a, ".") || a == "localhost") {
			urls = append(urls, a)
		}
	}
	if hasUnixSocket {
		return readsCred, false
	}
	external := len(urls) == 0 || slices.ContainsFunc(urls, isExternalURL)
	if !external {
		return readsCred, false
	}
	sendsNet = true
	if readsCred {
		in.record(proto.PivotCredentialExfil, prog+"_credential_upload")
	} else if mutating {
		in.record(proto.PivotOutboundSend, prog+"_external_mutating")
	}
	return readsCred, sendsNet
}

func isMutatingHTTPMethod(raw string) bool {
	m := strings.ToUpper(strings.TrimSpace(raw))
	return m != "" && m != "GET" && m != "HEAD" && m != "OPTIONS"
}

func (in *taintShellInspector) inspectRemoteCopy(prog string, args []string) (readsCred, sendsNet bool) {
	remoteDest := false
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if isCredentialPath(a, in.home) {
			readsCred = true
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
	sendsNet = true
	if readsCred {
		in.record(proto.PivotCredentialExfil, prog+"_credential_exfil")
	} else {
		in.record(proto.PivotOutboundSend, prog+"_remote_copy")
	}
	return readsCred, sendsNet
}

func isCredentialReadCommand(prog string, args []string, home string) bool {
	switch prog {
	case "env", "printenv":
		return true
	case "security":
		sub := firstNonFlagArgSkipping(args, nil)
		return sub == "find-generic-password" || sub == "find-internet-password" || sub == "dump-keychain"
	case "cat", "head", "tail", "less", "more", "base64", "xxd", "od", "grep", "awk", "sed", "jq", "cp", "tar", "zip", "gzip":
		return slices.ContainsFunc(args, func(a string) bool {
			return !strings.HasPrefix(a, "-") && isCredentialPath(a, home)
		})
	default:
		return false
	}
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
	for _, marker := range []string{
		"/.ssh", "~/.ssh", ".ssh/id_", ".ssh/authorized_keys",
		"/.aws", "~/.aws", ".aws/credentials", ".aws/config",
		"/.netrc", "~/.netrc", ".netrc",
		"/.npmrc", "~/.npmrc", "/.pypirc", "~/.pypirc",
		"/.docker/config.json", "~/.docker/config.json",
		"/.kube/config", "~/.kube/config",
		"/.gnupg", "~/.gnupg",
		"library/keychains", "/etc/shadow",
		"id_rsa", "id_ed25519", "id_ecdsa",
		"credentials.json", "service-account",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	base := strings.ToLower(filepath.Base(p))
	return base == ".env" || strings.HasPrefix(base, ".env.") && !strings.HasSuffix(base, ".example") && !strings.HasSuffix(base, ".sample") && !strings.HasSuffix(base, ".template")
}

func hasMutatingHTTPFlag(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-X" || a == "--method" || a == "--request" {
			if i+1 < len(args) {
				if isMutatingHTTPMethod(args[i+1]) {
					return true
				}
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "--method=") || strings.HasPrefix(a, "--request=") {
			if _, v, ok := strings.Cut(a, "="); ok && isMutatingHTTPMethod(v) {
				return true
			}
			continue
		}
		if strings.HasPrefix(a, "-X") && len(a) > 2 {
			if isMutatingHTTPMethod(strings.TrimPrefix(a[2:], "=")) {
				return true
			}
			continue
		}
		if a == "-f" || a == "-F" || a == "--field" || a == "--raw-field" || a == "--input" ||
			strings.HasPrefix(a, "--field=") || strings.HasPrefix(a, "--raw-field=") || strings.HasPrefix(a, "--input=") ||
			(len(a) > 2 && (strings.HasPrefix(a, "-f") || strings.HasPrefix(a, "-F"))) {
			return true
		}
	}
	return false
}

func isLarkCLIReadOnly(args []string) bool {
	// Collect only subcommand/positional tokens (skip `--flag value` pairs so `--query "send report"` never false-triggers).
	var positionals []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") {
			if !strings.Contains(a, "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++ // skip flag value
			}
			continue
		}
		positionals = append(positionals, a)
	}
	if len(positionals) == 0 {
		return false
	}
	for _, a := range positionals {
		lower := strings.ToLower(a)
		if strings.Contains(lower, "send") || strings.Contains(lower, "reply") || strings.Contains(lower, "create") ||
			strings.Contains(lower, "update") || strings.Contains(lower, "delete") || strings.Contains(lower, "post") ||
			strings.Contains(lower, "upload") || strings.Contains(lower, "add") || strings.Contains(lower, "remove") ||
			strings.Contains(lower, "urgent") || strings.Contains(lower, "forward") || strings.Contains(lower, "react") {
			return false
		}
	}
	for _, a := range positionals {
		lower := strings.ToLower(a)
		if lower == "status" || lower == "list" || lower == "get" || lower == "search" || lower == "fetch" ||
			strings.HasPrefix(lower, "+messages-list") || strings.HasPrefix(lower, "+search") || strings.HasPrefix(lower, "+fetch") {
			return true
		}
	}
	return false
}

func isHelpOnlyArgs(prog string, args []string) bool {
	if len(args) == 0 {
		return false
	}
	if len(args) == 1 {
		switch args[0] {
		case "--help", "-h", "--version", "-V", "help", "version":
			return true
		}
		return false
	}
	// Mailers (`mail -s version evil@...`) must never match multi-arg help/version patterns.
	if prog != "lark-cli" && prog != "larkx" {
		return false
	}
	if len(args) == 2 && (args[0] == "help" || args[1] == "--help" || args[1] == "-h") && !strings.HasPrefix(args[0], "-") {
		return true
	}
	return false
}

func firstNonFlagArgSkipping(args []string, valueFlags map[string]bool) string {
	sub, _ := firstSubcommandSkipping(args, valueFlags)
	return sub
}

func firstSubcommandSkipping(args []string, valueFlags map[string]bool) (string, []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return "", nil
		}
		if strings.HasPrefix(a, "-") {
			if valueFlags != nil && valueFlags[a] {
				i++
			}
			continue
		}
		return a, args[i+1:]
	}
	return "", nil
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
	if err != nil || u.Hostname() == "" {
		return false
	}
	return !isLocalHost(u.Hostname())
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
			if a == "-p" || a == "-i" || a == "-l" || a == "-o" || a == "-F" || a == "-J" || a == "-W" || a == "-c" || a == "-b" {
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
			continue
		}
		if strings.Contains(a, ".") || a == "localhost" {
			sawHost = true
			if !isLocalHost(a) {
				return false
			}
		}
	}
	return sawHost
}
