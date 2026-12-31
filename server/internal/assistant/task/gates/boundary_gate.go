package gates

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ValidatePlanBoundary validates a task's optional BoundaryConstraints and monotonically
// merges any active parent constraints so delegated child tasks can only tighten boundaries.
func ValidatePlanBoundary(bc, parent *proto.BoundaryConstraints) (*proto.BoundaryConstraints, error) {
	norm, err := bc.Normalize()
	if err != nil {
		return nil, err
	}
	if !parent.Active() {
		return norm, nil
	}
	parentNorm, err := parent.Normalize()
	if err != nil {
		return nil, err
	}
	merged := proto.MergeBoundaryConstraints(parentNorm, norm)
	return merged.Normalize()
}

// EvaluateHubTool deterministically enforces BoundaryConstraints for a hub-mediated MCP tool call.
// It returns (true, reason) when the call must be refused fail-closed.
func EvaluateHubTool(bc *proto.BoundaryConstraints, name string, args json.RawMessage, isConnector, known, readOnly bool) (bool, string) {
	return EvaluateHubToolWithContext(bc, "", "", name, args, isConnector, known, readOnly)
}

// EvaluateHubToolWithHome enforces BoundaryConstraints for a hub-mediated MCP tool call,
// using callerHome to resolve ~/ paths when checking writable_roots.
func EvaluateHubToolWithHome(bc *proto.BoundaryConstraints, callerHome, name string, args json.RawMessage, isConnector, known, readOnly bool) (bool, string) {
	return EvaluateHubToolWithContext(bc, callerHome, "", name, args, isConnector, known, readOnly)
}

// EvaluateHubToolWithContext enforces BoundaryConstraints for a hub-mediated MCP tool call,
// using callerHome to resolve ~/ paths and sessionCwd to resolve relative writable_roots.
func EvaluateHubToolWithContext(bc *proto.BoundaryConstraints, callerHome, sessionCwd, name string, args json.RawMessage, isConnector, known, readOnly bool) (bool, string) {
	if !bc.Active() {
		return false, ""
	}
	norm, err := bc.Normalize()
	if err != nil {
		return true, fmt.Sprintf("Blocked by task boundary_constraints (invalid_boundary): %v", err)
	}
	if !norm.Active() {
		return false, ""
	}

	candidates := hubToolCandidates(name)
	for _, cand := range candidates {
		for _, denied := range norm.DeniedTools {
			if cand == denied || strings.ReplaceAll(cand, "-", "_") == strings.ReplaceAll(denied, "-", "_") {
				return true, fmt.Sprintf("Blocked by task boundary_constraints (denied_tool): tool %q is listed in denied_tools", cand)
			}
		}
	}

	if norm.NoOutwardSend {
		if isConnector && (!known || !readOnly) {
			return true, fmt.Sprintf("Blocked by task boundary_constraints (no_outward_send): outward connector tool %q is forbidden", name)
		}
		for _, cand := range candidates {
			if isHubOutwardSendTool(cand, known, readOnly) {
				return true, fmt.Sprintf("Blocked by task boundary_constraints (no_outward_send): outward tool %q is forbidden", cand)
			}
		}
	}

	if norm.NoFileWrites {
		for _, cand := range candidates {
			if isHubFileWriteTool(cand) {
				return true, fmt.Sprintf("Blocked by task boundary_constraints (no_file_writes): write tool %q is forbidden", cand)
			}
		}
	} else if len(norm.WritableRoots) > 0 {
		for _, cand := range candidates {
			if isHubFileWriteTool(cand) {
				if denied, reason := checkHubWritableRoots(cand, args, callerHome, sessionCwd, norm.WritableRoots); denied {
					return true, reason
				}
			}
		}
	}

	if norm.NoGitPushMerge {
		for _, cand := range candidates {
			if isHubGitPushMergeTool(cand) {
				return true, fmt.Sprintf("Blocked by task boundary_constraints (no_git_push_merge): git push/merge tool %q is forbidden", cand)
			}
		}
	}

	return false, ""
}

func checkHubWritableRoots(tool string, args json.RawMessage, callerHome, sessionCwd string, roots []string) (bool, string) {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(tool)), "-", "_")
	if norm != "file_transfer" {
		return true, fmt.Sprintf("Blocked by task boundary_constraints (writable_roots): hub write tool %q target cannot be proven inside writable_roots", tool)
	}
	var a struct {
		Direction string `json:"direction"`
		Dest      string `json:"dest"`
	}
	if len(args) == 0 || json.Unmarshal(args, &a) != nil {
		return true, "Blocked by task boundary_constraints (writable_roots): malformed file_transfer arguments refused fail-closed"
	}
	dir := strings.ToLower(strings.TrimSpace(a.Direction))
	switch dir {
	case "list":
		return false, ""
	case "send":
		return true, "Blocked by task boundary_constraints (writable_roots): file_transfer send writes to a remote machine outside local writable_roots"
	case "fetch":
		dest := strings.TrimSpace(a.Dest)
		if dest == "" {
			return true, "Blocked by task boundary_constraints (writable_roots): file_transfer fetch requires an explicit dest inside writable_roots"
		}
		if !hubDestWithinWritableRoots(dest, callerHome, sessionCwd, roots) {
			return true, fmt.Sprintf("Blocked by task boundary_constraints (writable_roots): file_transfer dest %q is outside writable_roots", dest)
		}
		return false, ""
	default:
		return true, fmt.Sprintf("Blocked by task boundary_constraints (writable_roots): file_transfer direction %q refused fail-closed", dir)
	}
}

func hubDestWithinWritableRoots(dest, callerHome, sessionCwd string, roots []string) bool {
	resolvedDest, ok := normalizeHubPath(dest, callerHome, true)
	if !ok {
		return false
	}
	for _, root := range roots {
		resolvedRoot, ok := normalizeHubRoot(root, callerHome, sessionCwd)
		if !ok {
			continue
		}
		if hubPathWithinRoot(resolvedDest, resolvedRoot) {
			return true
		}
	}
	return false
}

func normalizeHubRoot(raw, home, sessionCwd string) (string, bool) {
	p := strings.TrimSpace(raw)
	if p == "" || strings.ContainsRune(p, 0) {
		return "", false
	}
	if strings.Contains(p, "\\") {
		p = strings.ReplaceAll(p, "\\", "/")
	}
	if strings.HasPrefix(p, "/") || isWinDriveSlash(p) || p == "~" || strings.HasPrefix(p, "~/") {
		return normalizeHubPath(p, home, false)
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == ".." {
			return "", false
		}
	}
	base, ok := normalizeHubPath(sessionCwd, "", true)
	if !ok {
		return "", false
	}
	if p == "." {
		return base, true
	}
	joined := strings.TrimRight(base, "/") + "/" + strings.TrimPrefix(p, "./")
	if isWinDriveSlash(joined) {
		return strings.ToLower(joined[:2]) + path.Clean("/"+joined[2:]), true
	}
	return path.Clean(joined), true
}

func normalizeHubPath(raw, home string, rejectDotDot bool) (string, bool) {
	p := strings.TrimSpace(raw)
	if p == "" || strings.ContainsRune(p, 0) {
		return "", false
	}
	if strings.Contains(p, "\\") {
		p = strings.ReplaceAll(p, "\\", "/")
	}
	if rejectDotDot {
		for seg := range strings.SplitSeq(p, "/") {
			if seg == ".." {
				return "", false
			}
		}
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		h := strings.TrimSpace(strings.ReplaceAll(home, "\\", "/"))
		if h == "" || (!strings.HasPrefix(h, "/") && !isWinDriveSlash(h)) {
			return "", false
		}
		if p == "~" {
			p = h
		} else {
			p = strings.TrimRight(h, "/") + "/" + strings.TrimPrefix(p, "~/")
		}
	}
	if strings.HasPrefix(p, "/") {
		return path.Clean(p), true
	}
	if isWinDriveSlash(p) {
		drive := strings.ToLower(p[:2])
		rest := path.Clean("/" + p[2:])
		return drive + rest, true
	}
	return "", false
}

func isWinDriveSlash(p string) bool {
	return len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' && p[2] == '/'
}

func hubPathWithinRoot(target, root string) bool {
	if isWinDriveSlash(root) || isWinDriveSlash(target) {
		if !isWinDriveSlash(root) || !isWinDriveSlash(target) {
			return false
		}
		target = strings.ToLower(target)
		root = strings.ToLower(root)
		if target == root {
			return true
		}
		if strings.HasSuffix(root, "/") {
			return strings.HasPrefix(target, root)
		}
		return strings.HasPrefix(target, root+"/")
	}
	if target == root {
		return true
	}
	if root == "/" {
		return strings.HasPrefix(target, "/")
	}
	return strings.HasPrefix(target, root+"/")
}

func hubToolCandidates(name string) []string {
	raw := strings.ToLower(strings.TrimSpace(name))
	if raw == "" {
		return nil
	}
	out := []string{raw}
	if id := strings.ToLower(strings.TrimSpace(compat.MCPToolIdentity(name))); id != "" && !slices.Contains(out, id) {
		out = append(out, id)
	}
	if rest, ok := strings.CutPrefix(raw, "mcp__"); ok {
		if _, after, ok := strings.Cut(rest, "__"); ok && after != "" && !slices.Contains(out, after) {
			out = append(out, after)
		}
	}
	return out
}

func isHubOutwardSendTool(name string, known, readOnly bool) bool {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	switch norm {
	case "mail_send", "imessage_send", "channel_reply", "larkx_reply", "a2a_send",
		"phone_notify", "notify_user", "outbound_doc_prepare",
		"lark_send", "lark_send_message", "lark_reply", "lark_post",
		"github_pr_create", "github_pr_comment", "github_pr_review", "github_pr_merge",
		"github_issue_create", "github_issue_comment", "github_merge_pr":
		return true
	}
	if known && !readOnly {
		for _, suffix := range []string{"_send", "_send_message", "_reply", "_post", "_comment", "_publish", "_email", "_notify", "_dm"} {
			if strings.HasSuffix(norm, suffix) {
				return true
			}
		}
	}
	return false
}

func isHubFileWriteTool(name string) bool {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	switch norm {
	case "file_transfer", "browser_fetch_download", "kb_write", "kb_create", "kb_edit", "kb_delete", "note_write", "artifact_write":
		return true
	}
	return false
}

func isHubGitPushMergeTool(name string) bool {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	switch norm {
	case "git_push", "git_merge", "github_pr_merge", "github_merge_pr", "github_merge_pull_request", "pr_merge":
		return true
	}
	return false
}

// ValidOwnerStep reports whether step is an allowed owner_step value for task_plan.
func ValidOwnerStep(step string) bool {
	switch step {
	case "", "money", "outward", "irreversible":
		return true
	}
	return false
}

// OwnerStartRequired reports whether step requires the owner's Start even on an automatic release.
// Only empty and outward steps may release without it; money, irreversible and unknown non-empty steps fail closed.
func OwnerStartRequired(step string) bool {
	switch strings.ToLower(strings.TrimSpace(step)) {
	case "", "outward":
		return false
	default:
		return true
	}
}

// OwnerStartError returns the owner-start refusal for step unless the owner already started it.
func OwnerStartError(step string, ownerStarted bool) error {
	if ownerStarted || !OwnerStartRequired(step) {
		return nil
	}
	return i18n.Err("assistant-tasks.irreversible_plan_owner_start")
}

// PickOwnerStep gives the most restrictive owner step across a batch of tasks:
// irreversible, then money, then unknown non-empty steps over outward.
func PickOwnerStep(n int, stepAt func(int) string) string {
	step, rank := "", 0
	for i := range n {
		cur := strings.ToLower(strings.TrimSpace(stepAt(i)))
		next := 0
		switch cur {
		case "":
			continue
		case "outward":
			next = 1
		case "irreversible":
			next = 4
		case "money":
			next = 3
		default:
			next = 2
		}
		if next > rank {
			rank, step = next, cur
		}
	}
	return step
}

// PlanCardSource maps an owner_step to the card ledger source key for a plan waiting on Start.
func PlanCardSource(step string) string {
	switch step {
	case "money":
		return "plan_money"
	case "outward":
		return "plan_outward"
	case "irreversible":
		return "plan_irreversible"
	}
	return "plan_waiting"
}

// ResolveSessionBoundary combines persisted launch constraints with any task-brief constraints
// into the strictest active boundary constraint set for a session.
func ResolveSessionBoundary(launchBC, briefBC *proto.BoundaryConstraints) *proto.BoundaryConstraints {
	return proto.MergeBoundaryConstraints(launchBC, briefBC)
}

// RefuseHubTool evaluates boundary constraints against a hub MCP call and returns the error
// text and true when the tool call must be blocked.
func RefuseHubTool(bc *proto.BoundaryConstraints, callerHome, sessionCwd, name string, args json.RawMessage, isConnector, known, readOnly bool) (string, bool) {
	if !bc.Active() {
		return "", false
	}
	denied, reason := EvaluateHubToolWithContext(bc, callerHome, sessionCwd, name, args, isConnector, known, readOnly)
	return reason, denied
}

// CheckNodeBoundarySupport refuses constrained dispatch fail-closed when the target node does
// not announce nodeproto.BoundaryConstraints support.
func CheckNodeBoundarySupport(machineID, machineName string, supported bool) error {
	if supported {
		return nil
	}
	label := cmp.Or(strings.TrimSpace(machineName), strings.TrimSpace(machineID), "target")
	return &rpc.Error{
		Code: proto.CodeNodeOutdated,
		Message: fmt.Sprintf("machine %q does not announce boundary_constraints enforcement (%s); update the node before dispatching constrained tasks",
			label, nodeproto.BoundaryConstraints),
	}
}

// BoundaryConstraintsFromParams extracts any active BoundaryConstraints carried in a session.start params map.
func BoundaryConstraintsFromParams(params map[string]any) *proto.BoundaryConstraints {
	if params == nil {
		return nil
	}
	switch v := params[proto.ParamBoundaryConstraints].(type) {
	case *proto.BoundaryConstraints:
		if v.Active() {
			return v
		}
	case proto.BoundaryConstraints:
		if v.Active() {
			return &v
		}
	}
	return nil
}

// FindOpenSuccessor walks a continuation graph in breadth-first sorted order and returns the first
// descendant id for which isOpen returns true. An empty id names no to-do, so nothing continues it.
func FindOpenSuccessor(id string, childrenOf func(string) []string, isOpen func(string) bool) (string, bool) {
	if id == "" {
		return "", false
	}
	seen := map[string]bool{id: true}
	next := []string{id}
	for len(next) > 0 {
		var found []string
		for _, cur := range next {
			for _, child := range childrenOf(cur) {
				if !seen[child] && !slices.Contains(found, child) {
					found = append(found, child)
				}
			}
		}
		slices.Sort(found)
		next = nil
		for _, child := range found {
			seen[child] = true
			if isOpen(child) {
				return child, true
			}
			next = append(next, child)
		}
	}
	return "", false
}

// PlanAwaitsOwnerStart evaluates whether a leader/main-orchestrated plan's active tasks
// still require explicit owner Start confirmation.
func PlanAwaitsOwnerStart(orchestrates, confirmOutbound bool, total int, skippedOrCovered, alreadyOwned, taskHasGate func(int) bool, stepAt func(int) string) bool {
	if total == 0 {
		return true
	}
	active := make([]int, 0, total)
	for i := range total {
		if skippedOrCovered(i) {
			continue
		}
		if alreadyOwned(i) {
			return false
		}
		active = append(active, i)
	}
	if len(active) == 0 {
		return false
	}
	if !orchestrates || confirmOutbound {
		return true
	}
	for _, idx := range active {
		if taskHasGate(idx) {
			return true
		}
	}
	return PickOwnerStep(len(active), func(i int) string { return stepAt(active[i]) }) != ""
}

// IrreversibleEditChanged reports whether a Start edit attempted to change any protected field
// of an irreversible task plan, including its brief or structured boundary constraints.
func IrreversibleEditChanged(
	sameCore, sameWorkspace bool,
	beforeGoal, editGoal string,
	beforeDone, editDone []string,
	beforeBounds, editBounds []string,
	beforeBC, editBC *proto.BoundaryConstraints,
) bool {
	goal := strings.TrimSpace(editGoal)
	return !sameCore || !sameWorkspace ||
		(goal != "" && goal != beforeGoal) ||
		(editDone != nil && !slices.Equal(beforeDone, editDone)) ||
		(editBounds != nil && !slices.Equal(beforeBounds, editBounds)) ||
		(editBC != nil && !beforeBC.Equal(editBC))
}

// ErrContinued formats the refusal when a continuation targets a to-do that already has an open successor.
func ErrContinued(prev, succID, succTitle string) error {
	return fmt.Errorf("continues: %s is already carried on by to-do %s (%q), which is still open. Do not open a second "+
		"to-do for the same work: plan the task with todo_id %s (it runs on that to-do), or send its agent what is new "+
		"(agent_send)", prev, succID, succTitle, succID)
}

// ErrContinuationScopeChanged formats the refusal when a continuation's brief scope changed before Start.
func ErrContinuationScopeChanged(todoID string) error {
	return fmt.Errorf("the scope of %s changed or is unavailable; read its brief and plan the continuation again", todoID)
}

// CheckContinuationScopeChange verifies a continuation brief has not drifted before Start.
func CheckContinuationScopeChange(hasCurrent, hasBrief bool, currentID, briefID string, currentRev, briefRev time.Time, todoID string) error {
	if !hasCurrent && !hasBrief {
		return nil
	}
	if !hasCurrent || !hasBrief || currentID != briefID || !currentRev.Equal(briefRev) {
		return ErrContinuationScopeChanged(todoID)
	}
	return nil
}

// ValidateOwnerHandoffRequest validates owner handoff request fields before taking a continuation lock.
func ValidateOwnerHandoffRequest(rerun, regenerate, deferMissing bool, tier, launcher, prompt, expectedSession, operationID string) (int, string, error) {
	if rerun && (tier == "" || launcher != "" || prompt != "" || regenerate || deferMissing) {
		return http.StatusBadRequest, "invalid_rerun", i18n.Err("assistant-machine_handoff.rerun_options")
	}
	if launcher == "" && tier == "" && expectedSession == "" {
		return http.StatusBadRequest, "invalid_request", errors.New("launcher or tier is required")
	}
	if len(operationID) > 128 {
		return http.StatusBadRequest, "invalid_operation_id", errors.New("operation_id must be at most 128 characters")
	}
	return 0, "", nil
}

// ClassifyHandoffLaunchError maps a launch resolution refusal into its HTTP handoff status and error code.
func ClassifyHandoffLaunchError(err error) (int, string) {
	if re, ok := errors.AsType[*rpc.Error](err); ok && re.Code == "readonly_unsupported" {
		return http.StatusConflict, "readonly_unsupported"
	}
	if lr, ok := errors.AsType[*assistantwire.LaunchRefusalError](err); ok && (lr.Code == assistantwire.LaunchFailEffortUnsupported || lr.Code == assistantwire.LaunchFailSpeedUnsupported || lr.Code == assistantwire.LaunchFailInvalid) {
		return http.StatusBadRequest, "unsupported_launch_modes"
	}
	return http.StatusConflict, "launcher_unavailable"
}

// ClassifyHandoffDelivery maps a continuation launch outcome to its persisted handoff delivery status.
func ClassifyHandoffDelivery(err error, status int, session string, accepted, rejected, unknown string) (string, string) {
	if err == nil {
		return accepted, ""
	}
	if status == http.StatusAccepted || session != "" {
		return unknown, err.Error()
	}
	return rejected, err.Error()
}

// EffectiveModelWindow computes the tightest positive context window across catalog, provider model,
// and managed launcher ceilings.
func EffectiveModelWindow(baseWindow, managedMax, managedCompact, providerCount int, providerAt func(int) (string, int), model string) int {
	window := baseWindow
	for i := range providerCount {
		id, cw := providerAt(i)
		if id == model && cw > 0 {
			window = cw
			break
		}
	}
	for _, capWin := range []int{managedMax, managedCompact} {
		if capWin > 0 && (window <= 0 || capWin < window) {
			window = capWin
		}
	}
	return window
}

// UniqueOriginalPlanPrompt returns the unique non-empty original prompt for targetID across a
// started plan's tasks, or "" when absent or ambiguous.
func UniqueOriginalPlanPrompt(n int, at func(int) (continues, reuseTodo, todoID, reservedID, prompt string), targetID string) string {
	var original string
	for i := range n {
		cont, reuse, tid, resID, prompt := at(i)
		if cont == "" && reuse == "" && (tid == targetID || resID == targetID) && strings.TrimSpace(prompt) != "" {
			if original != "" {
				return ""
			}
			original = prompt
		}
	}
	return original
}

// PickUniqueFirstAgent returns the index of the unique earliest linked valid agent, or (-1, false)
// when none exist or two tie for earliest link time.
func PickUniqueFirstAgent(n int, at func(int) (machine, session, startErr string, linkedAt time.Time)) (int, bool) {
	best, ambiguous := -1, false
	var bestAt time.Time
	for i := range n {
		m, s, startErr, linkedAt := at(i)
		if m == "" || s == "" || startErr != "" || linkedAt.IsZero() {
			continue
		}
		switch {
		case best < 0 || linkedAt.Before(bestAt):
			best, bestAt, ambiguous = i, linkedAt, false
		case linkedAt.Equal(bestAt):
			ambiguous = true
		}
	}
	if best < 0 || ambiguous {
		return -1, false
	}
	return best, true
}

// MatchArchivedRerunPrompt accepts original only when it exactly matches the to-do's notes or
// an untruncated complete owner request.
func MatchArchivedRerunPrompt(original, todoNotes string, hasOwnerRequest, reqTruncated, reqPart bool, reqMsgID, reqConv, reqText string) string {
	text := strings.TrimSpace(original)
	if text == "" {
		return ""
	}
	if text == strings.TrimSpace(todoNotes) {
		return original
	}
	if hasOwnerRequest && !reqTruncated && !reqPart && reqMsgID != "" && reqConv != "" && text == strings.TrimSpace(reqText) {
		return original
	}
	return ""
}
