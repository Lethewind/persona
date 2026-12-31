package taskapp

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	findingDropQuestionPrefix     = "Drop investigation finding "
	findingBulkDropQuestionPrefix = "Drop investigation findings "
	// FindingOwnerDecisionPrefix, followed by the decision's own ID, is the source the manager
	// writes only on a finding-drop decision a verified owner made.
	FindingOwnerDecisionPrefix = "owner-finding-drop:"
	// OwnerCancelIntentPrefix, followed by "<id>:scope:<sha256>" (and optional ":key:<sha256>"),
	// is the server-minted provenance marker written only when one of the owner's signed-in full
	// devices explicitly issues an owner_cancel_intent decision on a received investigation follow-up.
	OwnerCancelIntentPrefix = "owner-cancel-intent:"
	// DefaultOwnerCancelIntentQuestion and DefaultOwnerCancelIntentChoice are language-neutral
	// stable audit tokens recorded when a full device issues owner_cancel_intent without custom text.
	DefaultOwnerCancelIntentQuestion = "owner_cancel_intent"
	DefaultOwnerCancelIntentChoice   = "cancel_follow_up"
	ownerCancelIntentScopeMarker     = ":scope:"
	ownerCancelIntentKeyMarker       = ":key:"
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
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	if !ValidFindingDropIDs(parts) {
		return nil, false
	}
	return parts, true
}

// ValidFindingDropIDs checks an exact, non-empty option scope without normalizing IDs.
func ValidFindingDropIDs(ids []string) bool {
	if len(ids) == 0 || len(ids) > maxFindingDropIDs {
		return false
	}
	for i, id := range ids {
		if !ValidInvestigationFindingID(id) || slices.Contains(ids[:i], id) {
			return false
		}
	}
	return true
}

// FindingDropNames recognizes a finding-drop question and names its findings for display.
func FindingDropNames(question string) (string, bool) {
	ids, ok := FindingDropIDs(question)
	return strings.Join(ids, ", "), ok
}

func FindingDropScope(options []assistantwire.TodoDecisionOption) []string {
	var scope []string
	for _, option := range options {
		scope = append(scope, option.DropsFindings...)
	}
	return scope
}

func FindingNotice(lang i18n.Lang, question string, options []assistantwire.TodoDecisionOption, row db.TodoDecisionRow, grantedDrop bool) string {
	key := "assistant-reports.finding_drop_to_supervisor"
	ids := row.DropsFindings
	if !grantedDrop {
		key = "assistant-reports.finding_keep_to_supervisor"
		ids = FindingDropScope(options)
	}
	finding, _ := FindingDropNames(question)
	if len(ids) > 0 {
		finding = strings.Join(ids, ", ")
	}
	return i18n.T(lang, key, i18n.Args{"finding": finding, "decision": row.ID, "option": textfmt.Clip(textfmt.OneLine(row.Choice), 600)})
}

// OwnerFindingDrop reports whether d is decision dropID, still in force, in which a verified
// owner dropped this finding after it was reported. Only legacy rows use the question
// and English label. Never widen a stored scope by parsing the display text.
func OwnerFindingDrop(d db.TodoDecisionRow, dropID, finding string, reportedAt time.Time) bool {
	ids := d.DropsFindings
	if ids == nil {
		if d.Choice != "Drop" {
			return false
		}
		ids, _ = FindingDropIDs(d.Question)
	}
	return ValidFindingDropIDs(ids) && slices.Contains(ids, finding) && d.ID == dropID && d.SupersededBy == "" &&
		d.Source == db.DecisionManual && d.SourceMessage == FindingOwnerDecisionPrefix+d.ID &&
		d.SourceMachine == "" && d.SourceSession == "" && strings.TrimSpace(d.Choice) != "" &&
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

func criterionFreshForCycle(c db.TodoCriterion, reopenedAt, resumedAt *time.Time) bool {
	if c.ReturnPending {
		return false
	}
	if reopenedAt != nil && (c.At == nil || c.At.Before(*reopenedAt)) {
		return false
	}
	if resumedAt != nil && (c.At == nil || c.At.Before(*resumedAt)) {
		return false
	}
	return true
}

// FindingCriteriaSupervisorMet reports whether every criterion is marked met with supervisor evidence.
func FindingCriteriaSupervisorMet(criteria []db.TodoCriterion) bool {
	return FindingCriteriaSupervisorMetSince(criteria, nil, nil)
}

// FindingCriteriaSupervisorMetSince reports whether every criterion is marked met with supervisor evidence
// that is fresh for the current reopen/resume cycle.
func FindingCriteriaSupervisorMetSince(criteria []db.TodoCriterion, reopenedAt, resumedAt *time.Time) bool {
	if len(criteria) == 0 {
		return false
	}
	for _, criterion := range criteria {
		if criterion.State != "met" || strings.TrimSpace(criterion.Evidence) == "" ||
			!strings.HasPrefix(criterion.By, "supervisor:") || !criterionFreshForCycle(criterion, reopenedAt, resumedAt) {
			return false
		}
	}
	return true
}

// FindingActionMet reports whether criteria contains a supervisor-verified met entry for next.
func FindingActionMet(criteria []db.TodoCriterion, next string) bool {
	return FindingActionMetSince(criteria, next, nil, nil)
}

// FindingActionMetSince reports whether criteria contains a supervisor-verified met entry for next
// that is fresh for the current reopen/resume cycle.
func FindingActionMetSince(criteria []db.TodoCriterion, next string, reopenedAt, resumedAt *time.Time) bool {
	return slices.ContainsFunc(criteria, func(c db.TodoCriterion) bool {
		return SameCriterion(c.Criterion, next) && c.State == "met" && strings.TrimSpace(c.Evidence) != "" &&
			strings.HasPrefix(c.By, "supervisor:") && criterionFreshForCycle(c, reopenedAt, resumedAt)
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
		return "", "", "", "", fmt.Errorf(`a finding id must be 1–48 ASCII letters, digits, hyphens or underscores (e.g. "finding-1"); expected {"id":"finding-1","summary":"...","next":"...","source":"..."}`)
	}
	var problems []string
	if seen[id] {
		problems = append(problems, "duplicate id")
	}
	if summary == "" {
		problems = append(problems, "missing summary")
	}
	if next == "" {
		problems = append(problems, "missing next")
	} else if textfmt.Clip(next, 200) != next {
		problems = append(problems, "next exceeds 200 characters")
	}
	if source == "" {
		problems = append(problems, "missing source")
	}
	if len(problems) > 0 {
		return "", "", "", "", fmt.Errorf(`finding %q (%s) needs a unique id, summary, next (the action, up to 200 characters), and source; expected {"id":"finding-1","summary":"...","next":"...","source":"..."}`, id, strings.Join(problems, ", "))
	}
	seen[id] = true
	return id, summary, next, source, nil
}

// OwnerCancellationCard reports whether d is a verified card-backed owner decision
// (either carrying agent machine/session provenance or a valid agentless ask receipt).
func OwnerCancellationCard(d db.TodoDecisionRow, askPrefix, timeLayout string) bool {
	if d.Source != db.DecisionCard || d.SourceMessage == "" {
		return false
	}
	if d.SourceMachine != "" || d.SourceSession != "" {
		return d.SourceMachine != "" && d.SourceSession != ""
	}
	askRound, askOK := strings.CutPrefix(d.AskID, askPrefix)
	messageRound, messageOK := strings.CutPrefix(d.SourceMessage, askPrefix)
	if !askOK || !messageOK || askRound == "" || messageRound == "" {
		return false
	}
	askedAt, err := time.Parse(timeLayout, askRound)
	if err != nil {
		return false
	}
	messageAt, err := time.Parse(timeLayout, messageRound)
	if err != nil {
		return false
	}
	// Ask IDs are canonical UTC while card source messages preserve the round's original formatting. Compare the
	// instants so equivalent offsets and fractional-second spellings identify the same server-generated ask.
	return askedAt.Equal(messageAt)
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func parseOwnerCancelIntentRecord(d db.TodoDecisionRow) (scopeHash, keyHash string, ok bool) {
	if d.ID == "" ||
		d.Source != db.DecisionManual ||
		d.SourceMachine != "" ||
		d.SourceSession != "" ||
		d.AskID != "" ||
		len(d.DropsFindings) != 0 ||
		d.GrantsExecute ||
		strings.TrimSpace(d.Question) == "" ||
		strings.TrimSpace(d.Choice) == "" {
		return "", "", false
	}
	rest, found := strings.CutPrefix(d.SourceMessage, OwnerCancelIntentPrefix+d.ID+ownerCancelIntentScopeMarker)
	if !found {
		return "", "", false
	}
	if isLowerHex64(rest) {
		return rest, "", true
	}
	if len(rest) == 64+len(ownerCancelIntentKeyMarker)+64 &&
		rest[64:64+len(ownerCancelIntentKeyMarker)] == ownerCancelIntentKeyMarker {
		scope := rest[:64]
		key := rest[64+len(ownerCancelIntentKeyMarker):]
		if isLowerHex64(scope) && isLowerHex64(key) {
			return scope, key, true
		}
	}
	return "", "", false
}

// HasOwnerCancelIntentPrefix reports whether d claims the server-reserved
// owner-cancel-intent provenance namespace. Any record carrying this prefix that
// fails strict parsing or scope verification must fail closed and never fall back
// to an ordinary manual or ask-based cancellation branch.
func HasOwnerCancelIntentPrefix(d db.TodoDecisionRow) bool {
	return strings.HasPrefix(strings.TrimSpace(d.SourceMessage), OwnerCancelIntentPrefix)
}

// OwnerCancelIntentDecision reports whether d is an active, server-minted, scope-bound
// direct owner-cancel intent decision issued from one of the owner's signed-in full devices.
func OwnerCancelIntentDecision(d db.TodoDecisionRow) bool {
	if d.SupersededBy != "" {
		return false
	}
	_, _, ok := parseOwnerCancelIntentRecord(d)
	return ok
}

// LatestOwnerDecisionID returns the ID of the most recent active owner-authored decision in rows.
func LatestOwnerDecisionID(rows []db.TodoDecisionRow) string {
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].SupersededBy != "" {
			continue
		}
		if rows[i].Source == db.DecisionManual || rows[i].Source == db.DecisionCard || rows[i].Source == db.DecisionThread {
			return rows[i].ID
		}
	}
	return ""
}

// OwnerAbandonedDecisionActive reports whether recorded abandonment decision d still matches
// a current, non-superseded decision in rows after reportedAt and any reopen timestamp.
// Ordinary newer non-superseding decisions do not revoke an already-recorded card or
// owner_cancel_intent abandonment credential; only reopen, explicit supersession, or source
// change invalidates it.
func OwnerAbandonedDecisionActive(d db.TodoDecisionRow, rows []db.TodoDecisionRow, reportedAt time.Time, reopenedAt *time.Time) bool {
	if d.ID == "" || d.CreatedAt.Before(reportedAt.Truncate(time.Microsecond)) {
		return false
	}
	if reopenedAt != nil && d.CreatedAt.Before(reopenedAt.Truncate(time.Microsecond)) {
		return false
	}
	if HasOwnerCancelIntentPrefix(d) && !OwnerCancelIntentDecision(d) {
		return false
	}
	if d.Source == db.DecisionManual && d.SourceMachine != "" && d.SourceSession != "" && LatestOwnerDecisionID(rows) != d.ID {
		return false
	}
	d.CreatedAt = d.CreatedAt.UTC()
	return slices.ContainsFunc(rows, func(current db.TodoDecisionRow) bool {
		current.CreatedAt = current.CreatedAt.UTC()
		return reflect.DeepEqual(current, d) && current.SupersededBy == ""
	})
}

// DeletedOwnerAbandonmentValid reports whether an archived abandonment marker matches the
// recorded owner decision snapshot after the cancelled follow-up was deleted.
func DeletedOwnerAbandonmentValid(d db.TodoDecisionRow, deletedDecisionID string, reportedAt time.Time) bool {
	if HasOwnerCancelIntentPrefix(d) && !OwnerCancelIntentDecision(d) {
		return false
	}
	return deletedDecisionID != "" && d.ID == deletedDecisionID && d.SupersededBy == "" &&
		strings.TrimSpace(d.Choice) != "" && !d.CreatedAt.Before(reportedAt.Truncate(time.Microsecond))
}

// UpdateDeletedOwnerAbandonment updates (*deleted)[childID] in place for one source finding
// before deleting a cancelled follow-up (mark=true) or rolling back that marker (mark=false).
// Findings already covered without abandonment skip cleanly unless a recorded abandonment is
// present; findings relying on abandonment fail closed on read errors or inactive decisions.
func UpdateDeletedOwnerAbandonment(
	deleted *map[string]string,
	childID string,
	mark bool,
	d db.TodoDecisionRow,
	reportedAt time.Time,
	reopenedAt *time.Time,
	covered bool,
	loadDecisions func() ([]db.TodoDecisionRow, error),
) (bool, error) {
	if !mark {
		if _, ok := (*deleted)[childID]; !ok {
			return false, nil
		}
		delete(*deleted, childID)
		return true, nil
	}
	if covered && d.ID == "" {
		return false, nil
	}
	if d.ID == "" {
		return false, errors.New("missing recorded owner abandonment for follow-up")
	}
	rows, err := loadDecisions()
	if err != nil {
		return false, err
	}
	if !OwnerAbandonedDecisionActive(d, rows, reportedAt, reopenedAt) {
		if covered {
			return false, nil
		}
		return false, errors.New("owner abandonment is no longer active for follow-up")
	}
	if (*deleted)[childID] == d.ID {
		return false, nil
	}
	if *deleted == nil {
		*deleted = map[string]string{}
	}
	(*deleted)[childID] = d.ID
	return true, nil
}

// FindOwnerCancellationDecision selects decision id from rows when it is a current,
// non-superseded owner answer on todoID after createdAt and reopenedAt.
func FindOwnerCancellationDecision(
	rows []db.TodoDecisionRow, todoID, id, askPrefix, timeLayout string,
	createdAt time.Time, reopenedAt *time.Time,
	verifiedChat, verifiedAsk func(db.TodoDecisionRow) bool,
) (db.TodoDecisionRow, bool) {
	for _, d := range rows {
		d.CreatedAt = d.CreatedAt.UTC()
		if d.ID != id || d.TodoID != todoID || d.SupersededBy != "" || strings.TrimSpace(d.Choice) == "" ||
			d.CreatedAt.Before(createdAt.Truncate(time.Microsecond)) || reopenedAt != nil && d.CreatedAt.Before(reopenedAt.Truncate(time.Microsecond)) {
			continue
		}
		if HasOwnerCancelIntentPrefix(d) {
			if OwnerCancelIntentDecision(d) && LatestOwnerDecisionID(rows) == d.ID {
				return d, true
			}
			continue
		}
		if OwnerCancellationCard(d, askPrefix, timeLayout) {
			if LatestOwnerDecisionID(rows) == d.ID {
				return d, true
			}
			continue
		}
		if d.Source == db.DecisionManual && d.SourceMachine != "" && d.SourceSession != "" {
			if LatestOwnerDecisionID(rows) == d.ID && verifiedChat != nil && verifiedChat(d) {
				return d, true
			}
			continue
		}
		if d.Source != db.DecisionManual || d.SourceMachine != "" || d.SourceSession != "" {
			continue
		}
		if strings.HasPrefix(d.SourceMessage, "inline-answer:") || verifiedAsk != nil && verifiedAsk(d) {
			return d, true
		}
	}
	return db.TodoDecisionRow{}, false
}

// FormatCloseoutBoundCriteria coalesces newly bound closeout criteria into a single feed summary
// so closing a finding batch emits at most one timeline entry instead of one per criterion.
func FormatCloseoutBoundCriteria(notes []string) string {
	var cleaned []string
	for _, note := range notes {
		if s := textfmt.OneLine(note); s != "" {
			cleaned = append(cleaned, s)
		}
	}
	if len(cleaned) == 0 {
		return ""
	}
	if len(cleaned) == 1 {
		return textfmt.Clip(cleaned[0], 600)
	}
	return textfmt.Clip(fmt.Sprintf("(%d) %s", len(cleaned), strings.Join(cleaned, "; ")), 600)
}
