package taskapp

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	findingDropQuestionPrefix     = "Drop investigation finding "
	findingBulkDropQuestionPrefix = "Drop investigation findings "
	// FindingOwnerDecisionPrefix, followed by the decision's own ID, is the source the manager
	// writes only on a finding-drop decision a verified owner made.
	FindingOwnerDecisionPrefix = "owner-finding-drop:"
	// maxFindingDropIDs is the most findings one investigation report records.
	maxFindingDropIDs = 30
)

// FindingsTakeoverEligible reports whether main-chat findings takeover may be evaluated
// for a task with the given origin and recorded supervisor.
func FindingsTakeoverEligible(callerIsMain, hasOrigin bool, supervisor, main string, isBackground, isLeaderRef bool) bool {
	return callerIsMain && hasOrigin && supervisor != "" && supervisor != main && !isBackground && !isLeaderRef
}

// FindingsTakeoverStoreUnavailable checks manager-level archive, outside-direction, deletion,
// and non-supervising origin facts. A store read error fails closed (decided=true, allowed=false).
func FindingsTakeoverStoreUnavailable(archiveStoreErr, archivedInBook, outsideDirection, deleted, inboxOrigin, asideOrigin bool) (decided, allowed bool) {
	if archiveStoreErr {
		return true, false
	}
	if archivedInBook || outsideDirection || deleted || inboxOrigin || asideOrigin {
		return true, true
	}
	return false, false
}

// FindingsTakeoverSessionUnavailable decides main-chat findings takeover from node session and
// inventory observations. Live sessions, offline or unreadable machines, incomplete inventories,
// and active direction leaders absent without archive/deletion proof stay fail-closed.
func FindingsTakeoverSessionUnavailable(sessionListed, sessionLive, archivedRow, machineOnline, inventoryReadOK, listedInInventory, inventoryRowLive, isActiveLeader, inventoryReady bool) bool {
	if sessionListed {
		return !sessionLive
	}
	if archivedRow {
		return true
	}
	if !machineOnline || !inventoryReadOK {
		return false
	}
	if listedInInventory {
		return !inventoryRowLive
	}
	if isActiveLeader {
		return false
	}
	return inventoryReady
}

// ListedSideStatus returns "gone" when a listed session is deleted or no longer an assistant
// conversation, "archived" when it is archived, or "" when it appears live.
func ListedSideStatus(c proto.Session) string {
	if c.IsDeleted() || !c.Assistant {
		return "gone"
	}
	if c.Archived {
		return "archived"
	}
	return ""
}

// LogicalSegmentRuntime resolves a logical segment's runtime name from its explicit route,
// falling back to legacy launcher or engine hints when no route was stored.
func LogicalSegmentRuntime(routeRuntime, launcher, engine string) string {
	if routeRuntime != "" {
		return routeRuntime
	}
	if launcher == "agy" || strings.HasPrefix(launcher, "agy-") || engine == "agy" {
		return "agy"
	}
	return ""
}

// ResolveLogicalTakeoverTarget inspects a logical conversation lookup for main-chat findings
// takeover. Deleted logical conversations allow takeover; store errors and in-flight switches fail
// closed; active segments return their physical machine, segment session ID, and runtime so
// callers can check zero-turn protection and physical inventory readiness on the right host.
func ResolveLogicalTakeoverTarget(lc *db.LogicalConversation, lcErr error, machine, sup string) (decided, allowed, checkZeroTurn bool, invMachine, invID, invRuntime string) {
	invMachine, invID = machine, sup
	if errors.Is(lcErr, db.ErrConversationDeleted) || (lcErr == nil && lc != nil && lc.Deleted) {
		return true, true, false, invMachine, invID, ""
	}
	if lcErr != nil {
		return true, false, false, invMachine, invID, ""
	}
	if lc == nil {
		return false, false, false, invMachine, invID, ""
	}
	if lc.Switch != nil && lc.Switch.Phase != "active" {
		return true, false, false, invMachine, invID, ""
	}
	if seg, hasActive := lc.Active(); hasActive {
		invMachine = cmp.Or(seg.MachineID, machine)
		invID = cmp.Or(seg.SessionID, sup)
		invRuntime = LogicalSegmentRuntime(lc.Route(seg.ID).Runtime, seg.Launcher, seg.Engine)
		return false, false, true, invMachine, invID, invRuntime
	}
	return false, false, false, invMachine, invID, ""
}

// SideRuntimeInventoryReady reports whether list contains real (non-placeholder) local assistant
// sessions complete enough to prove that absent conversation id (or explicit runtime) is gone.
// File-backed Claude conversations are listed independently from the Antigravity runtime, so
// seeing only Claude assistant sessions cannot prove an agy conversation is gone while zero real
// agy assistant sessions are listed. Synthetic LogicalPlaceholder rows and remote-projected rows
// never prove the local node's physical inventory is ready.
func SideRuntimeInventoryReady(id, runtime string, list []proto.Session) bool {
	if runtime == "agy" || strings.HasPrefix(id, "agy-") {
		for _, c := range list {
			if c.LogicalPlaceholder || !c.Assistant || c.ExecutionMachineID() != "" {
				continue
			}
			if c.Agent == "agy" || strings.HasPrefix(c.SessionID, "agy-") {
				return true
			}
		}
		return false
	}
	for _, c := range list {
		if !c.LogicalPlaceholder && c.Assistant && c.ExecutionMachineID() == "" {
			return true
		}
	}
	return false
}

// FindingsTakeoverInventoryCheck inspects a machine's session list for sup (and optional active
// logical segment invID / invRuntime), skipping live-looking LogicalPlaceholder rows so only real
// physical sessions count toward liveness and runtime inventory readiness.
func FindingsTakeoverInventoryCheck(sup, invID, invRuntime string, list []proto.Session) (listed, rowLive, ready bool) {
	ready = SideRuntimeInventoryReady(invID, invRuntime, list)
	for _, c := range list {
		if c.SessionID != sup && (invID == "" || c.SessionID != invID) {
			continue
		}
		status := ListedSideStatus(c)
		if c.LogicalPlaceholder {
			if status != "" {
				return true, false, ready
			}
			continue
		}
		return true, status == "", ready
	}
	return false, false, ready
}

// ValidInvestigationFindingID reports whether id is a valid 1-48 ASCII identifier for a finding.
func ValidInvestigationFindingID(id string) bool {
	return id != "" && len(id) <= 48 && !strings.ContainsFunc(id, func(c rune) bool {
		return !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '-' || c == '_')
	})
}

// FindingDropID extracts the finding identifier from an owner drop question.
func FindingDropID(question string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(question), findingDropQuestionPrefix)
	if !ok || !strings.HasSuffix(rest, "?") {
		return "", false
	}
	id := strings.TrimSuffix(rest, "?")
	return id, ValidInvestigationFindingID(id)
}

// FindingDropIDs extracts the findings an owner drop question names: one finding
// ("Drop investigation finding <id>?") or an explicit list ("Drop investigation findings <id>, <id>?").
// Every listed ID must be valid and appear once. No word stands for "all": a finding the
// question does not name, including one reported later, stays protected.
func FindingDropIDs(question string) ([]string, bool) {
	question = strings.TrimSpace(question)
	if id, ok := FindingDropID(question); ok {
		return []string{id}, true
	}
	rest, ok := strings.CutPrefix(question, findingBulkDropQuestionPrefix)
	if !ok || !strings.HasSuffix(rest, "?") {
		return nil, false
	}
	parts := strings.Split(strings.TrimSuffix(rest, "?"), ",")
	if len(parts) > maxFindingDropIDs {
		return nil, false
	}
	ids := make([]string, 0, len(parts))
	for _, part := range parts {
		id := strings.TrimSpace(part)
		if !ValidInvestigationFindingID(id) || slices.Contains(ids, id) {
			return nil, false
		}
		ids = append(ids, id)
	}
	return ids, true
}

// FindingDropNames recognizes a finding-drop question and names its findings for display.
func FindingDropNames(question string) (string, bool) {
	ids, ok := FindingDropIDs(question)
	return strings.Join(ids, ", "), ok
}

// OwnerFindingDrop reports whether d is decision dropID, still in force, in which a verified
// owner chose Drop with a reason for a question naming finding after it was reported at
// reportedAt. One owner answer on a list covers each finding it names and no other.
func OwnerFindingDrop(d db.TodoDecisionRow, dropID, finding string, reportedAt time.Time) bool {
	ids, ok := FindingDropIDs(d.Question)
	return ok && slices.Contains(ids, finding) && d.ID == dropID && d.SupersededBy == "" &&
		d.Source == db.DecisionManual && d.SourceMessage == FindingOwnerDecisionPrefix+d.ID &&
		d.SourceMachine == "" && d.SourceSession == "" && d.Choice == "Drop" &&
		strings.TrimSpace(d.Reason) != "" && !d.CreatedAt.Before(reportedAt.Truncate(time.Microsecond))
}

// FindingTextBinding accepts an explicit finding reference, not an arbitrary substring.
// A title must repeat the next action; a note may place it after Completes: or Finding:.
func FindingTextBinding(text, next string) bool {
	if SameCriterion(strings.TrimSpace(text), next) {
		return true
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		lower := strings.ToLower(line)
		for _, prefix := range []string{"completes:", "finding:"} {
			if strings.HasPrefix(lower, prefix) && SameCriterion(strings.TrimSpace(line[len(prefix):]), next) {
				return true
			}
		}
	}
	return false
}

// FindingDoneWhenHas reports whether doneWhen contains a criterion matching next.
func FindingDoneWhenHas(doneWhen []string, next string) bool {
	return slices.ContainsFunc(doneWhen, func(criterion string) bool { return SameCriterion(criterion, next) })
}

// FindingCriteriaSupervisorMet reports whether every criterion is marked met with supervisor evidence.
func FindingCriteriaSupervisorMet(criteria []db.TodoCriterion) bool {
	if len(criteria) == 0 {
		return false
	}
	for _, criterion := range criteria {
		if criterion.State != "met" || strings.TrimSpace(criterion.Evidence) == "" ||
			!strings.HasPrefix(criterion.By, "supervisor:") {
			return false
		}
	}
	return true
}

// FindingActionMet reports whether criteria contains a supervisor-verified met entry for next.
func FindingActionMet(criteria []db.TodoCriterion, next string) bool {
	return slices.ContainsFunc(criteria, func(c db.TodoCriterion) bool {
		return SameCriterion(c.Criterion, next) && c.State == "met" && strings.TrimSpace(c.Evidence) != "" &&
			strings.HasPrefix(c.By, "supervisor:")
	})
}

// ReviewChecksHaveEvidence reports whether at least one review check is met with non-empty evidence.
func ReviewChecksHaveEvidence(checks []assistantwire.ReviewCheck) bool {
	return slices.ContainsFunc(checks, func(c assistantwire.ReviewCheck) bool {
		return c.Met && strings.TrimSpace(c.Evidence) != ""
	})
}

// OrphanCoversAgent reports whether an orphan record key covers machineID/sessionID.
func OrphanCoversAgent(orphanKey, machineID, sessionID string) bool {
	body, ok := strings.CutPrefix(orphanKey, "orphaned:")
	if !ok {
		return false
	}
	idsPart, _, ok := strings.Cut(body, "@")
	if !ok || idsPart == "" {
		return false
	}
	want := machineID + "/" + sessionID
	for id := range strings.SplitSeq(idsPart, ",") {
		if id == want {
			return true
		}
	}
	return false
}

// CleanFindingDisposition normalizes and validates a finding's disposition fields, returning
// the cleaned values and whether an explicit disposition was supplied.
func CleanFindingDisposition(id, followUp string, followUps []string, waitTarget, done, drop, needsUser string) (string, []string, string, string, string, string, bool, error) {
	followUp = strings.TrimSpace(followUp)
	waitTarget = textfmt.Clip(textfmt.OneLine(waitTarget), 200)
	cleaned := make([]string, 0, len(followUps))
	seen := map[string]bool{}
	for _, item := range followUps {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if seen[item] {
			return "", nil, "", "", "", "", false, fmt.Errorf("finding %q repeats follow_up_todo_ids entry %q", id, item)
		}
		seen[item] = true
		cleaned = append(cleaned, item)
	}
	done = textfmt.Clip(textfmt.OneLine(done), 600)
	drop = strings.TrimSpace(drop)
	needsUser = strings.TrimSpace(needsUser)
	if followUp != "" && len(cleaned) > 0 {
		return "", nil, "", "", "", "", false, fmt.Errorf("finding %q must use follow_up_todo_id or follow_up_todo_ids, not both", id)
	}
	count := 0
	for _, value := range []string{waitTarget, done, drop, needsUser} {
		if value != "" {
			count++
		}
	}
	if len(cleaned) > 0 || followUp != "" {
		count++
	}
	if count > 1 {
		return "", nil, "", "", "", "", false, fmt.Errorf("give only one disposition for finding %q", id)
	}
	return followUp, cleaned, waitTarget, done, drop, needsUser, count == 1, nil
}

// DecodeReportedFinding accepts alternate action names only at report ingress.
// The ledger and the tool schema always use next.
func DecodeReportedFinding(raw json.RawMessage, seen map[string]bool) (string, string, string, string, error) {
	var f struct {
		ID         string `json:"id"`
		Summary    string `json:"summary"`
		Next       string `json:"next"`
		Source     string `json:"source"`
		NextStep   string `json:"next_step"`
		NextAction string `json:"next_action"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return "", "", "", "", fmt.Errorf("findings require id, summary, next and source: %w", err)
	}
	for _, alias := range []string{f.NextStep, f.NextAction} {
		if alias == "" {
			continue
		}
		if f.Next != "" && strings.TrimSpace(f.Next) != strings.TrimSpace(alias) {
			return "", "", "", "", fmt.Errorf("finding %q has conflicting next actions. Send only findings[].next", f.ID)
		}
		f.Next = alias
	}
	return CleanInvestigationFinding(f.ID, f.Summary, f.Next, f.Source, seen)
}

// CleanInvestigationFinding normalizes and validates one reported investigation finding.
func CleanInvestigationFinding(id, summary, next, source string, seen map[string]bool) (string, string, string, string, error) {
	id = strings.TrimSpace(id)
	summary = textfmt.Clip(textfmt.OneLine(summary), 200)
	next = textfmt.OneLine(next)
	source = textfmt.Clip(textfmt.OneLine(source), 600)
	if !ValidInvestigationFindingID(id) {
		return "", "", "", "", fmt.Errorf("a finding id must be 1–48 ASCII letters, digits, hyphens or underscores")
	}
	if seen[id] || summary == "" || next == "" || textfmt.Clip(next, 200) != next || source == "" {
		return "", "", "", "", fmt.Errorf("finding %q needs a unique id, summary, next (the action, up to 200 characters), and source", id)
	}
	seen[id] = true
	return id, summary, next, source, nil
}
