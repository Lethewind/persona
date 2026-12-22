package transcript

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

// BackgroundRawScanLimit is the internal cap on raw items a background-folded turn page scans before it safely
// closes with a compressed summary. It is deliberately far above the output budget: dozens of compressed patrol
// rounds can hold thousands of raw tool rows, while the folded page must still return a handful of slots (#35466).
// It matches the Postgres ConversationItems hard limit of 10000.
const BackgroundRawScanLimit = 10000

// BackgroundFoldOptions controls FoldBackground. All inputs are in-memory only: the caller builds the active set
// from its live session tables (O(1) membership inside the fold) and performs no extra database scan. The fields are
// unexported with a constructor so this application options record adds no exported-field shape to the transcript
// root package's frozen record baseline.
type BackgroundFoldOptions struct {
	// activePendingToolUseIDs are tool-use ids whose owner-facing card is still waiting (live approvals, decisions
	// or plan starts). A background round touching any of them is never folded.
	activePendingToolUseIDs []string
	// activePlanIDs are task_plan receipt plan_ids whose plan is still open and awaiting the owner's Start. A
	// background round whose task_plan receipt names one is never folded.
	activePlanIDs []string
	// tailLive marks the page's newest round as an unfinished live turn. It is never folded.
	tailLive bool
	// pageTailTruncated marks a bounded page whose final loaded round may continue beyond the page. Its range is not
	// stable enough for timeline metadata or selected-class folding.
	pageTailTruncated bool
}

// NewBackgroundFoldOptions builds the fold options from the caller's live pending-id set and tail liveness.
func NewBackgroundFoldOptions(activePendingToolUseIDs []string, tailLive bool) BackgroundFoldOptions {
	return BackgroundFoldOptions{activePendingToolUseIDs: activePendingToolUseIDs, tailLive: tailLive}
}

// WithTailLive returns a copy with the tail-live flag set.
func (o BackgroundFoldOptions) WithTailLive(tailLive bool) BackgroundFoldOptions {
	o.tailLive = tailLive
	return o
}

// WithActivePlanIDs returns a copy carrying the open task-plan id set.
func (o BackgroundFoldOptions) WithActivePlanIDs(activePlanIDs []string) BackgroundFoldOptions {
	o.activePlanIDs = activePlanIDs
	return o
}

// WithPageTailTruncated returns a copy marking the loaded page's final round as potentially cut off at the tail.
func (o BackgroundFoldOptions) WithPageTailTruncated(truncated bool) BackgroundFoldOptions {
	o.pageTailTruncated = truncated
	return o
}

func (o BackgroundFoldOptions) pendingSet() map[string]bool {
	if len(o.activePendingToolUseIDs) == 0 {
		return nil
	}
	set := make(map[string]bool, len(o.activePendingToolUseIDs))
	for _, id := range o.activePendingToolUseIDs {
		if id != "" {
			set[id] = true
		}
	}
	return set
}

func (o BackgroundFoldOptions) planSet() map[string]bool {
	if len(o.activePlanIDs) == 0 {
		return nil
	}
	set := make(map[string]bool, len(o.activePlanIDs))
	for _, id := range o.activePlanIDs {
		if id != "" {
			set[id] = true
		}
	}
	return set
}

// PendingToolUseIDsFromInteractions projects the distinct non-empty tool-use ids of live fleet interactions into the
// O(1) active-boundary set FoldBackground needs. It is the pure extraction shared by the manager history components;
// callers supply the interactions from their own live tables, so the fold itself performs no scan.
func PendingToolUseIDsFromInteractions(interactions []proto.Interaction) []string {
	if len(interactions) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(interactions))
	var out []string
	for _, ix := range interactions {
		if ix.ToolUseID == "" || seen[ix.ToolUseID] {
			continue
		}
		seen[ix.ToolUseID] = true
		out = append(out, ix.ToolUseID)
	}
	return out
}

// FoldBackground compresses each foldable heterogeneous background round between real user turns into its own
// KindFold(scope="background", Rounds=1) placeholder. Real user prompts (IsPagePrompt), owner-quoted/owner-subscribed
// input and every fail-visible hard boundary stay in place and split runs. One anchor per round keeps the intervals
// between rounds available to timeline cards and section dividers; a round whose ordering evidence is incomplete stays
// raw rather than claiming a span it cannot prove. The function is pure: it never mutates its input. Existing KindFold
// items pass through untouched (a fold is already compressed).
func FoldBackground(items []proto.Item, opts BackgroundFoldOptions) []proto.Item {
	if len(items) == 0 {
		return nil
	}
	pending := opts.pendingSet()
	plans := opts.planSet()
	rounds := partitionBackgroundRounds(items)

	out := make([]proto.Item, 0, len(items))
	for _, r := range rounds {
		roundItems := items[r.start:r.end]
		if !r.foldable || r.kind == "" || (opts.tailLive && r.tail) || roundHasHardBoundary(roundItems, pending, plans) ||
			!backgroundRoundAnchorsValid(roundItems) {
			out = append(out, roundItems...)
			continue
		}
		out = append(out, backgroundFoldItem(roundItems, []backgroundRound{r}))
	}
	return out
}

// backgroundRoundAnchorsValid reports whether the round can publish exact ordering anchors. A missing start time or
// sequence, or an end before the start, would make the placeholder and its through-range ambiguous across pages and
// logical history segments. Such a round stays raw within the caller's existing bounded scan; no extra read is attempted.
func backgroundRoundAnchorsValid(round []proto.Item) bool {
	if len(round) == 0 {
		return false
	}
	first, last := round[0], round[len(round)-1]
	return !first.TS.IsZero() && first.Seq > 0 && last.Seq >= first.Seq
}

// backgroundRound is one turn-sized group of items. start/end index the input slice; tail marks the final group.
type backgroundRound struct {
	start, end int
	kind       proto.FoldBackgroundCategory
	foldable   bool
	tail       bool
}

// partitionBackgroundRounds splits items at turn-starting user inputs (the same boundaries SettledTurnMask uses)
// and classifies each group as a foldable background round or an ordinary/protected round. Leading items before the
// first boundary form a non-foldable fragment.
func partitionBackgroundRounds(items []proto.Item) []backgroundRound {
	var bounds []int
	for i := range items {
		if isBackgroundRoundStart(items[i]) {
			bounds = append(bounds, i)
		}
	}
	if len(bounds) == 0 {
		return []backgroundRound{{start: 0, end: len(items), foldable: false, tail: true}}
	}
	rounds := make([]backgroundRound, 0, len(bounds)+1)
	if bounds[0] > 0 {
		rounds = append(rounds, backgroundRound{start: 0, end: bounds[0], foldable: false})
	}
	for bi, start := range bounds {
		end := len(items)
		if bi+1 < len(bounds) {
			end = bounds[bi+1]
		}
		group := items[start:end]
		kind, foldable := classifyBackgroundRound(group)
		rounds = append(rounds, backgroundRound{
			start: start, end: end, kind: kind, foldable: foldable, tail: end == len(items),
		})
	}
	return rounds
}

// isBackgroundRoundStart reports whether it opens a new turn group: a real/automated user text or image input, a
// genuine owner message queued mid-turn, or a wake notice. Tool results (role user but ToolUseID set) stay inside their
// turn. A queued automated system injection is not an owner boundary and keeps the legacy absorption behaviour.
func isBackgroundRoundStart(it proto.Item) bool {
	if it.Wake {
		return true
	}
	if it.Role != "user" || it.ToolUseID != "" || it.Task != nil {
		return false
	}
	if it.Kind != proto.KindText && it.Kind != proto.KindImage {
		return false
	}
	if it.Queued {
		return isQueuedOwnerInput(it)
	}
	return true
}

// isQueuedOwnerInput reports a queued text/image row the owner typed while the agent worked, as opposed to an
// automated system injection delivered into the same queue. A user-level supervision injection or a structured
// background source that carries the owner's own quote/subscription is still an owner boundary; only a non-user
// injected automation marker or a plain non-owner background source disqualifies it. Owner signals are checked
// before the injection block so an owner-sourced row that also parses as an injection is never absorbed (#35970).
func isQueuedOwnerInput(it proto.Item) bool {
	in := it.Injected
	if in == nil {
		in = prompts.ParseInjected(it.Text)
	}
	// A level=user supervision injection is an owner-facing action even though it carries an injection block.
	if in != nil && in.Level == "user" {
		return true
	}
	src := prompts.ItemSource(it)
	// An owner quote/subscription is the owner's own boundary even when the row also carries an injection block.
	if src != nil && (src.OwnerQuoted || src.OwnerSubscribed) {
		return true
	}
	if in != nil {
		return false
	}
	if src != nil && isAutomatedBackgroundSourceKind(src.Kind) {
		return false
	}
	return true
}

func isAutomatedBackgroundSourceKind(kind string) bool {
	switch kind {
	case proto.SourceSupervision, proto.SourceConversation, proto.SourcePatrol, proto.SourceFollowup,
		proto.SourceScheduledTask, proto.SourceNotice, proto.SourceExtension:
		return true
	}
	return false
}

// classifyBackgroundRound returns the category and whether the round is eligible for background folding. Unknown
// provenance and owner-protected input fail closed (not foldable). A round built around settled approval/review calls
// is classified settled_approval only when the round has independently verified background provenance; the pairing
// never overrides an owner boundary or promotes a source-less ordinary prompt.
func classifyBackgroundRound(group []proto.Item) (proto.FoldBackgroundCategory, bool) {
	opening := backgroundOpeningInput(group)
	// Owner protection is absolute: no paired approval/review call may reclassify an owner-quoted/subscribed or
	// canonical owner-request opening as settled_approval.
	if opening != nil && openingIsOwnerProtected(opening) {
		return "", false
	}
	category, foldable := classifyBackgroundSource(group)
	if !foldable {
		// A wake-only group without a text opening may still be a settled approval/review run. The wake marker is
		// itself the independent background provenance; a plain source-less owner prompt never reaches this fallback.
		if opening == nil && roundOpensWithWake(group) {
			if cat, ok := settledApprovalCategory(group); ok {
				return cat, true
			}
		}
		return "", false
	}
	if cat, ok := settledApprovalCategory(group); ok {
		return cat, true
	}
	return category, true
}

// openingIsOwnerProtected reports the historical and structured owner boundaries: an explicit owner_quoted /
// owner_subscribed source, or a canonical owner-request relay block carrying the owner's own words even when the
// persisted source flags are absent.
func openingIsOwnerProtected(opening *proto.Item) bool {
	if src := prompts.ItemSource(*opening); src != nil && (src.OwnerQuoted || src.OwnerSubscribed) {
		return true
	}
	return prompts.ParseRelayQuoteID(opening.Text) != ""
}

// roundOpensWithWake reports whether the group's first item is a wake boundary (a background task/system wake).
func roundOpensWithWake(group []proto.Item) bool {
	return len(group) > 0 && group[0].Wake
}

// classifyBackgroundSource classifies the round from its opening input's provenance. It uses prompts.ItemSource so
// message-source metadata embedded in historical text is recovered, not only the structured Source field.
func classifyBackgroundSource(group []proto.Item) (proto.FoldBackgroundCategory, bool) {
	opening := backgroundOpeningInput(group)
	if opening == nil {
		return "", false
	}
	// Resolve the injection first. A level=user supervision action is owner-visible even when SourceFromInjected
	// synthesizes a background source (system/supervise -> supervision); the source-kind switch below must not
	// classify it foldable before this gate runs (#35970).
	in := opening.Injected
	if in == nil {
		in = prompts.ParseInjected(opening.Text)
	}
	if in != nil && in.Level == "user" {
		return "", false
	}
	if src := prompts.ItemSource(*opening); src != nil {
		if src.OwnerQuoted || src.OwnerSubscribed {
			return "", false
		}
		switch src.Kind {
		case proto.SourceSupervision:
			return proto.FoldCategorySupervision, true
		case proto.SourceConversation:
			return proto.FoldCategoryConversation, true
		case proto.SourcePatrol:
			return proto.FoldCategoryPatrol, true
		case proto.SourceFollowup:
			if prompts.ContinuesOwnWork(in) {
				return "", false
			}
			// A follow-up that continues the owner's own work (usage-limit reset, wake for what it waits on) is not
			// a background round. An untitled, unmarked follow-up may be the owner's reminder: fail closed.
			if strings.TrimSpace(src.Title) == "" && in == nil {
				return "", false
			}
			return proto.FoldCategoryPatrol, true
		case proto.SourceScheduledTask:
			return proto.FoldCategoryScheduledTask, true
		case proto.SourceNotice:
			// A task notice with needs/failed/interrupted state is owner-visible; only a completed done notice folds.
			if taskNoticeIsUnfinished(opening) {
				return "", false
			}
			return proto.FoldCategoryNotice, true
		}
	}
	// Provenance may be embedded in the text instead of the structured Source field.
	if in != nil {
		switch in.Kind {
		case proto.InjectedSystem:
			if in.State == "supervise" {
				return proto.FoldCategorySupervision, true
			}
		case proto.InjectedFollowup:
			if prompts.ContinuesOwnWork(in) {
				return "", false
			}
			return proto.FoldCategoryPatrol, true
		case proto.InjectedTaskNotice:
			if in.State == "done" {
				return proto.FoldCategoryNotice, true
			}
		case proto.InjectedExtensionEvent:
			if in.State == "info" {
				return proto.FoldCategoryExtension, true
			}
		}
	}
	return "", false
}

// taskNoticeIsUnfinished reports whether the opening carries a task_notice injection whose state is anything other
// than done (needs/failed/interrupted/empty). A plain notice without a task_notice marker is not gated here.
func taskNoticeIsUnfinished(opening *proto.Item) bool {
	in := opening.Injected
	if in == nil {
		in = prompts.ParseInjected(opening.Text)
	}
	if in == nil || in.Kind != proto.InjectedTaskNotice {
		return false
	}
	return in.State != "done"
}

// backgroundOpeningInput returns the group's opening user text/image item.
func backgroundOpeningInput(group []proto.Item) *proto.Item {
	for i := range group {
		it := &group[i]
		if isBackgroundRoundStart(*it) && it.Role == "user" && it.ToolUseID == "" &&
			(it.Kind == proto.KindText || it.Kind == proto.KindImage) {
			return it
		}
	}
	return nil
}

// settledApprovalCategory recognizes a round whose actionable tools are internal reviews or owner approval/decision
// cards that have already settled (a complete outcome in the same round exists). Live cards are excluded by the
// caller's pending set; unpaired, clipped, unknown or owner-facing outcomes fail closed.
func settledApprovalCategory(group []proto.Item) (proto.FoldBackgroundCategory, bool) {
	uses := map[string]proto.Item{}
	for _, it := range group {
		if it.Kind == proto.KindToolUse && it.ToolUseID != "" {
			uses[it.ToolUseID] = it
		}
	}
	sawApproval := false
	for _, use := range uses {
		name, _ := supervisionToolCall(use)
		switch name {
		case "task_review", "ask_user", "ask_escalate":
			sawApproval = true
		}
		if isApprovalToolName(use.ToolName) {
			sawApproval = true
		}
	}
	if !sawApproval {
		return "", false
	}
	for id, use := range uses {
		result := pairedResult(group, id)
		if result == nil {
			return "", false
		}
		name, input := supervisionToolCall(use)
		if ownerFacingToolOutcome(use, name, input, result) {
			return "", false
		}
	}
	return proto.FoldCategorySettledApproval, true
}

// isApprovalToolName recognizes generic permission/decision/plan tools across runtimes (MCP wrappers included).
func isApprovalToolName(name string) bool {
	canonical := compat.CanonicalMCPToolName(name)
	if inner, _, ok := compat.FoldInnerCall(name, nil); ok {
		canonical = inner
	}
	switch canonical {
	case "approval", "approve", "decision", "ask_decision", "ui_confirm", "request_plan", "plan_start":
		return true
	}
	return strings.Contains(canonical, "approval") || strings.Contains(canonical, "decision")
}

// roundHasHardBoundary implements the fail-visible hard boundaries that never fold. The detailed facts are shared
// with the timeline projection so a meta record can never claim movable for a round the fold keeps raw.
func roundHasHardBoundary(group []proto.Item, pending, plans map[string]bool) bool {
	return roundBoundaryFacts(group, pending, plans).Blocked()
}

// roundBoundaryFacts is the single source of round safety for both folding and timeline metadata. It preserves the
// historical first-boundary order while recording why the round is locked.
func roundBoundaryFacts(group []proto.Item, pending, plans map[string]bool) timelinewire.SafetyFacts {
	var facts timelinewire.SafetyFacts
	for _, it := range group {
		if it.Kind == proto.KindFold {
			// An already-compressed placeholder is an opaque barrier: never nest it or refold it.
			facts.Incomplete = true
			continue
		}
		if it.Kind == proto.KindToolUse && it.ToolUseID != "" && pairedResult(group, it.ToolUseID) == nil {
			facts.Incomplete = true
			continue
		}
	}
	silentFinishIdx := -1
	if CompletedSilentSupervisionRound(group) {
		silentFinishIdx = silentSupervisionFinishIndex(group, pairedToolUses(group))
	}
	for i, it := range group {
		if it.ModelRefusal != nil {
			facts.FailureOrAlert = true
			continue
		}
		if terminalInterruptOrAPIError(it) {
			if silentFinishIdx >= 0 && i > silentFinishIdx && silentFinishTailNoiseItem(it) {
				continue
			}
			facts.FailureOrAlert = true
			continue
		}
		if it.SupervisionUser || it.Fold != nil && it.Fold.SupervisionUser {
			facts.OwnerContent = true
			continue
		}
		if pending != nil && it.ToolUseID != "" && pending[it.ToolUseID] {
			facts.Pending = true
			continue
		}
		if it.Kind == proto.KindToolUse {
			if isUrgentCallTool(it.ToolName) {
				facts.FailureOrAlert = true
				continue
			}
			if toolInputCarriesOwnerQuote(it) {
				facts.OwnerContent = true
				continue
			}
			name, input := supervisionToolCall(it)
			result := pairedResult(group, it.ToolUseID)
			if name == "supervision_finish" {
				// The call's own arguments may already mark visibility=user.
				var args struct {
					Visibility string `json:"visibility"`
				}
				if json.Unmarshal(input, &args) == nil && args.Visibility == "user" {
					facts.OwnerContent = true
					continue
				}
				if result != nil && supervisionFinishVisibility(*result) == "user" {
					facts.OwnerContent = true
					continue
				}
			}
			if reason := ownerFacingToolLock(it, name, input, result); reason != "" {
				setLockReason(&facts, reason)
				continue
			}
			if foldToolBareName(it) == "task_plan" && openTaskPlanReceipt(group, it, plans) {
				facts.Pending = true
				continue
			}
		}
	}
	// Plan A (#36137): every non-user round without an active owner-action requirement is background activity,
	// including a substantive acceptance closeout or dispatch summary. A prose conclusion therefore never splits a
	// fold run; the genuine hard boundaries above (owner signals, live cards/plans, owner-facing tools, terminal
	// errors) are the only things that keep a round visible.
	return facts
}

// setLockReason records a precise wire reason in the fact set used by Decide.
func setLockReason(facts *timelinewire.SafetyFacts, reason timelinewire.TimelineLockReason) {
	switch reason {
	case timelinewire.TimelineLockReasonOwnerContent:
		facts.OwnerContent = true
	case timelinewire.TimelineLockReasonPending:
		facts.Pending = true
	case timelinewire.TimelineLockReasonFailureOrAlert:
		facts.FailureOrAlert = true
	case timelinewire.TimelineLockReasonUnconfirmed:
		facts.Unconfirmed = true
	default:
		facts.Incomplete = true
	}
}

// ownerFacingToolOutcome mirrors web roundSignal's owner-visible tool outcomes for the supervision tools. A successful
// explicit P1 notify_user without the owner's words is background news and stays foldable; an internal custody-chain
// ask_escalate ({"background":true}) is not owner-facing. Missing or incomplete receipts for reviews, questions,
// escalations, plans and approval/decision calls fail closed before the ordinary error-result skip (#37329).
func ownerFacingToolOutcome(use proto.Item, name string, input json.RawMessage, result *proto.Item) bool {
	return ownerFacingToolLock(use, name, input, result) != ""
}

// ownerFacingToolLock is ownerFacingToolOutcome with the precise reason the timeline projection exposes. A missing
// or clipped action receipt is incomplete evidence, not a successful settlement.
func ownerFacingToolLock(use proto.Item, name string, input json.RawMessage, result *proto.Item) timelinewire.TimelineLockReason {
	if requiresCompleteActionReceipt(use, name) && !completeActionReceipt(use, result) {
		return timelinewire.TimelineLockReasonUnknown
	}
	if result == nil || result.IsError {
		return ""
	}
	switch name {
	case "notify_user":
		if !backgroundNewsNotice(input) {
			return timelinewire.TimelineLockReasonPending
		}
	case "task_review":
		return taskReviewOwnerFacingReason(input, result)
	case "ask_escalate":
		if !internalAskEscalateResult(*result) {
			return timelinewire.TimelineLockReasonPending
		}
	}
	return ""
}

// requiresCompleteActionReceipt reports calls whose result must prove the owner action actually settled. Plain tool
// errors may be ordinary recoverable errors, but a missing, clipped or partially stored receipt cannot prove that.
func requiresCompleteActionReceipt(use proto.Item, name string) bool {
	if name == "" {
		name, _ = PersonaToolCall(use)
	}
	switch name {
	case "task_review", "ask_user", "ask_escalate", "task_plan":
		return true
	}
	if isApprovalToolName(use.ToolName) {
		return true
	}
	if inner, _, ok := compat.FoldInnerCall(use.ToolName, use.ToolInput); ok {
		return isApprovalToolName(inner)
	}
	return false
}

var clippedJSONField = []byte(`"` + inputClipMarker + `"`)

// completeActionReceipt requires a same-round result with no page/store truncation or clip marker on either side.
func completeActionReceipt(use proto.Item, result *proto.Item) bool {
	if result == nil || isIncompleteToolItem(use) || isIncompleteToolItem(*result) {
		return false
	}
	if bytes.Contains(use.ToolInput, clippedJSONField) || bytes.Contains([]byte(result.Text), clippedJSONField) {
		return false
	}
	return true
}

// backgroundNewsNotice reports the explicit P1 mute notice the client grades as background news: push_level=P1 and no
// owner_quote. The input is already the unwrapped inner tool arguments.
func backgroundNewsNotice(input json.RawMessage) bool {
	var args struct {
		PushLevel  string `json:"push_level"`
		OwnerQuote string `json:"owner_quote"`
	}
	if json.Unmarshal(input, &args) != nil {
		return false
	}
	return args.PushLevel == "P1" && strings.TrimSpace(args.OwnerQuote) == ""
}

// taskReviewIsOwnerFacing mirrors the client task_review rule under Plan A (#36137): only a verdict that genuinely
// asks the owner to decide or confirm stays visible — needs_user, an accepted verdict carrying user_check, or a
// parked/rework receipt the server converted into an owner decision. An autonomous accepted closeout (even with a
// prose conclusion and no background:true marker) is background activity and folds. Missing/truncated/non-JSON
// arguments and every unknown or future verdict fail closed rather than risking hiding an owner request (#37329).
func taskReviewIsOwnerFacing(input json.RawMessage, result *proto.Item) bool {
	return taskReviewOwnerFacingReason(input, result) != ""
}

// taskReviewOwnerFacingReason preserves the fail-closed verdict rule and distinguishes a known owner decision from
// an unrecognized or incomplete verdict.
func taskReviewOwnerFacingReason(input json.RawMessage, result *proto.Item) timelinewire.TimelineLockReason {
	var review struct {
		Verdict   string `json:"verdict"`
		UserCheck bool   `json:"user_check"`
	}
	// Missing, truncated or non-JSON arguments leave the verdict unknown; fail closed instead of folding it.
	if json.Unmarshal(input, &review) != nil {
		return timelinewire.TimelineLockReasonUnknown
	}
	switch review.Verdict {
	case "needs_user":
		return timelinewire.TimelineLockReasonPending
	case "accepted":
		// Autonomous acceptance (the routine Chinese closeout included) folds unless the call explicitly asks the
		// owner to confirm. The receipt's background marker is deliberately not required here: Plan A treats every
		// settled non-user round as foldable by default.
		if review.UserCheck {
			return timelinewire.TimelineLockReasonPending
		}
	case "parked", "rework":
		// The server may have converted a postponement/rework into an owner decision (a postponement consent ask,
		// a user-waiting receipt, or an owner_action JSON receipt). Those signals keep the round visible.
		if result != nil && taskReviewEscalatedToOwner(*result) {
			return timelinewire.TimelineLockReasonPending
		}
	default:
		// An empty, renamed or future verdict is not proven settled and owner-independent.
		return timelinewire.TimelineLockReasonUnknown
	}
	return ""
}

// openTaskPlanReceipt reports whether a task_plan call's paired receipt names a plan still in the active open set.
func openTaskPlanReceipt(group []proto.Item, use proto.Item, activePlans map[string]bool) bool {
	if len(activePlans) == 0 {
		return false
	}
	result := pairedResult(group, use.ToolUseID)
	if result == nil {
		return false
	}
	planID := taskPlanReceiptID(result)
	return planID != "" && activePlans[planID]
}

// planNeedsStartIDRe extracts the plan id from the production plain-text Start receipt
// ("Plan <id> needs the user's Start ..."), aligned with taskPlanNeedsStart and the web PLAN_NEEDS_START_RE.
var planNeedsStartIDRe = lazyre.New(`^Plan\s+([^\s]+)\s+needs the user's Start\b`)

// taskPlanReceiptID reads plan_id (falling back to id) from a task_plan receipt, tolerating timestamp headers and
// surrounding prose the same way the client receipt parser does. It also extracts the id from the plain-text Start
// receipt ("Plan <id> needs the user's Start ...") that production task_plan emits when the card is open.
func taskPlanReceiptID(result *proto.Item) string {
	if result == nil {
		return ""
	}
	raw := strings.TrimSpace(StripToolResultTimestampHeaders(result.Text))
	if m := planNeedsStartIDRe.FindStringSubmatch(raw); m != nil {
		return m[1]
	}
	var rec struct {
		PlanID string `json:"plan_id"`
		ID     string `json:"id"`
	}
	if json.Unmarshal(receiptObjectBytes(result.Text), &rec) != nil {
		return ""
	}
	if id := strings.TrimSpace(rec.PlanID); id != "" {
		return id
	}
	return strings.TrimSpace(rec.ID)
}

// receiptObjectBytes extracts the first balanced-looking JSON object from a receipt body (first { to last }), after
// stripping runtime timestamp headers. Returns the original bytes when no object spans are present.
func receiptObjectBytes(text string) []byte {
	trimmed := StripToolResultTimestampHeaders(text)
	start := strings.IndexByte(trimmed, '{')
	end := strings.LastIndexByte(trimmed, '}')
	if start < 0 || end <= start {
		return []byte(trimmed)
	}
	return []byte(trimmed[start : end+1])
}

// foldToolBareName returns the canonical Persona bare tool name for a call, reusing the shared PersonaToolCall
// normalization so dispatch envelopes, MCP-qualified names and historical dotted names (persona.<tool>,
// jarvis.<tool>) all resolve to the same bare name.
func foldToolBareName(use proto.Item) string {
	name, _ := PersonaToolCall(use)
	return name
}

func pairedResult(group []proto.Item, toolUseID string) *proto.Item {
	if toolUseID == "" {
		return nil
	}
	for i := range group {
		if group[i].Kind == proto.KindToolResult && group[i].ToolUseID == toolUseID {
			return &group[i]
		}
	}
	return nil
}

// terminalInterruptOrAPIError mirrors the web main-chat-fold terminalNotice rule: an interrupt marker, a terminal
// (non-retrying) API error notice, or a failed/cut-off assistant answer. Ordinary recoverable tool errors are not
// terminal.
func terminalInterruptOrAPIError(it proto.Item) bool {
	if it.Kind == proto.KindNotice && it.Text != "" && it.Task == nil && !it.Wake {
		text := strings.TrimRight(it.Text, " \t\r\n")
		if text == InterruptedNotice {
			return true
		}
		if strings.HasPrefix(text, APIErrorPrefix) && !strings.HasSuffix(text, "（正在重试）") { // i18n-ignore: transcript marker
			return true
		}
		if assistantwire.CutOff(text) {
			return true
		}
	}
	if it.Role == "assistant" && it.Kind == proto.KindText && !it.Narration {
		if it.IsError || assistantwire.CutOff(it.Text) {
			return true
		}
	}
	return false
}

func isUrgentCallTool(name string) bool {
	canonical := compat.CanonicalMCPToolName(name)
	if inner, _, ok := compat.FoldInnerCall(name, nil); ok {
		canonical = inner
	}
	return canonical == "urgent_call"
}

// toolInputCarriesOwnerQuote reports an explicit non-empty owner_quote in a call's arguments. A persona_call /
// persona_tool_call dispatch envelope carries the real arguments under "arguments", so unpack it with the same
// FoldInnerCall logic supervisionToolCall uses before inspecting owner_quote.
func toolInputCarriesOwnerQuote(use proto.Item) bool {
	raw := use.ToolInput
	if _, args, ok := compat.FoldInnerCall(use.ToolName, raw); ok {
		raw = args
	}
	if len(raw) == 0 || !strings.Contains(string(raw), "owner_quote") {
		return false
	}
	var in struct {
		OwnerQuote string `json:"owner_quote"`
	}
	return json.Unmarshal(raw, &in) == nil && strings.TrimSpace(in.OwnerQuote) != ""
}

// backgroundFoldItem builds the placeholder for one round. Callers only pass validated ordering anchors.
func backgroundFoldItem(run []proto.Item, rounds []backgroundRound) proto.Item {
	first, last := run[0], run[len(run)-1]
	fo := &proto.Fold{
		Items:      len(run),
		Scope:      proto.FoldScopeBackground,
		Rounds:     len(rounds),
		Until:      last.TS,
		ThroughSeq: last.Seq,
		ThroughID:  last.ID,
		Categories: backgroundCategories(rounds),
	}
	for _, it := range run {
		if it.TS.After(fo.Until) {
			fo.Until = it.TS
		}
	}
	return proto.Item{
		ID:   "fold:" + first.ID,
		Seq:  first.Seq,
		TS:   first.TS,
		Role: "assistant",
		Kind: proto.KindFold,
		Fold: fo,
	}
}

// backgroundCategories counts rounds by category in first-seen order.
func backgroundCategories(rounds []backgroundRound) []proto.FoldCategoryCount {
	var order []proto.FoldBackgroundCategory
	counts := map[proto.FoldBackgroundCategory]int{}
	for _, r := range rounds {
		if r.kind == "" {
			continue
		}
		if _, seen := counts[r.kind]; !seen {
			order = append(order, r.kind)
		}
		counts[r.kind]++
	}
	out := make([]proto.FoldCategoryCount, 0, len(order))
	for _, kind := range order {
		out = append(out, proto.FoldCategoryCount{Kind: kind, Count: counts[kind]})
	}
	return out
}

// TailRoundLive reports whether the page's final turn group lacks an explicit close marker and therefore may still
// be running. A completed turn carries turn_duration, a compaction or an interrupt close; absence is fail-visible.
func TailRoundLive(items []proto.Item) bool {
	if len(items) == 0 {
		return false
	}
	rounds := partitionBackgroundRounds(items)
	if len(rounds) == 0 {
		return false
	}
	last := rounds[len(rounds)-1]
	for _, it := range items[last.start:last.end] {
		switch {
		case it.Kind == "turn_duration":
			return false
		case it.Compact != nil:
			return false
		case it.Kind == proto.KindNotice && it.Text == InterruptedNotice:
			return false
		}
	}
	return true
}

// BackgroundRawMaxItems resolves the internal raw scan budget for a turns page. A manager forwarding a
// fold_background read supplies turnRawLimit (already capped by the caller); a direct fold_background caller gets
// BackgroundRawScanLimit; ordinary pages keep the legacy 2000-item bound.
func BackgroundRawMaxItems(turnRawLimit int, foldBackground bool) int {
	switch {
	case turnRawLimit > 0 && turnRawLimit <= BackgroundRawScanLimit:
		return turnRawLimit
	case foldBackground:
		return BackgroundRawScanLimit
	default:
		return 2000
	}
}

// requestFoldOptions is the small JSON shape FoldPageForRequest reads from the raw session.items params. It is the
// only wire-facing surface the node root needs for the two additive options, keeping the node root's call site to
// one line.
type requestFoldOptions struct {
	FoldBackground bool `json:"fold_background"`
	TurnRawLimit   int  `json:"turn_raw_limit"`
	Turns          int  `json:"turns"`
}

// FoldNodePage applies the optional background fold followed by the legacy in-turn work fold for one enriched node
// page. It is the single node call-site entry point for the composition order: background rounds fold first, then
// FoldWork runs on the surviving real turns. Background folding is only honored for turn-windowed requests
// (turns > 0); limit/after/range/strict reads bypass it by construction. pending is invoked only when the fold is
// requested, so ordinary pages pay no live-card ledger scan.
func FoldNodePage(f *File, page []proto.Item, rawParams json.RawMessage, foldWork bool, beforeSeq int, pending func() []string) []proto.Item {
	var q requestFoldOptions
	_ = json.Unmarshal(rawParams, &q)
	if q.FoldBackground && q.Turns > 0 {
		var ids []string
		if pending != nil {
			ids = pending()
		}
		page = FoldBackground(page, NewBackgroundFoldOptions(ids, TailRoundLive(page)))
	}
	if foldWork {
		return f.FoldPage(page, beforeSeq == 0)
	}
	return page
}

// TurnPageRawLimit resolves the bounded raw scan budget from the raw session.items params without adding fields to
// the node root's giant callParams record.
func TurnPageRawLimit(rawParams json.RawMessage) int {
	var q requestFoldOptions
	_ = json.Unmarshal(rawParams, &q)
	return BackgroundRawMaxItems(q.TurnRawLimit, q.FoldBackground)
}

// ScanBackgroundTurnWindow walks an ascending raw item slice backwards to find `turns` real page prompts, stopping
// after rawLimit raw items when the boundary is not reached. It returns the index of the first item to keep, the
// number of prompts found, and capped=true when the raw limit stopped the scan before collecting the turns. A zero
// rawLimit uses BackgroundRawScanLimit.
func ScanBackgroundTurnWindow(items []proto.Item, turns, rawLimit int) (start, seen int, capped bool) {
	if rawLimit <= 0 {
		rawLimit = BackgroundRawScanLimit
	}
	end := len(items)
	start = end
	for start > 0 && seen < turns && end-start < rawLimit {
		start--
		if IsPagePrompt(items[start]) {
			seen++
		}
	}
	for start > 0 && items[start].Seq == items[start-1].Seq { // never split a transcript line
		start--
	}
	capped = seen < turns && end-start >= rawLimit
	return start, seen, capped
}

// BackgroundTurnPage selects the bounded turn window and compresses its background rounds in one step. It is the
// shared entry point for durable/logical readers that already hold a raw ascending item slice.
func BackgroundTurnPage(items []proto.Item, turns, rawLimit int, opts BackgroundFoldOptions) (out []proto.Item, seenPrompts int, capped bool) {
	if turns <= 0 {
		return FoldBackground(items, opts), 0, false
	}
	start, seen, capped := ScanBackgroundTurnWindow(items, turns, rawLimit)
	return FoldBackground(items[start:], opts), seen, capped
}
