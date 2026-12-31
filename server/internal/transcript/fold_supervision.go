package transcript

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const agyRFC3339Pattern = `\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`

var agyToolResultHeaderRe = lazyre.New(`^(?:Created At: ` + agyRFC3339Pattern + `\r?\nCompleted At: ` + agyRFC3339Pattern + `(?:\r?\n|$))+`)

// legacyStandaloneChainEscalateRe matches pre-JSON escalateChainAskLocked results persisted in
// historical transcripts (exact single-line format with a non-empty target conversation ID).
var legacyStandaloneChainEscalateRe = lazyre.New(`^The card went one level up its custody chain, to [^\s.]+\.$`)

// legacySpaceChainEscalateRe matches pre-JSON climbTaskAsks tool results persisted in
// historical transcripts (exact fixed format with non-empty task and target IDs).
var legacySpaceChainEscalateRe = lazyre.New(`^[1-9]\d* card\(s\) of task [^\s,]+ went one level up, to [^\s,]+, with your reason; the owner is not asked\. Tell the main conversation how it ends with conversation_send when that matters\.$`)

// StripToolResultTimestampHeaders removes one or more leading Antigravity
// Created At / Completed At RFC3339 wrapper header pairs (and an immediately
// following Output: line when preceded by those headers) while leaving ordinary
// text untouched.
func StripToolResultTimestampHeaders(text string) string {
	if !strings.HasPrefix(text, "Created At: ") {
		return text
	}
	loc := agyToolResultHeaderRe.FindStringIndex(text)
	if loc == nil {
		return text
	}
	rest := text[loc[1]:]
	if strings.HasPrefix(rest, "Output:\n") {
		return rest[len("Output:\n"):]
	}
	if strings.HasPrefix(rest, "Output:\r\n") {
		return rest[len("Output:\r\n"):]
	}
	return rest
}

// HasUserVisibleAction reports a successful Persona tool action that already answered
// or reached the owner directly, as it would be recognized in a folded work row.
func HasUserVisibleAction(items []proto.Item) bool {
	uses := pairedToolUses(items)
	return supervisionUserAction(items, uses)
}

// PairedToolResults pairs each KindToolUse at index i with its own originating KindToolResult
// chronologically without letting a reused ToolUseID borrow another call's receipt.
// Overlapping calls reusing an open ToolUseID or duplicate receipts for the same call are marked
// ambiguous and left unpaired so strict checks fail visible.
func PairedToolResults(items []proto.Item) (paired map[int]*proto.Item, ambiguous map[int]bool) {
	paired = make(map[int]*proto.Item)
	ambiguous = make(map[int]bool)
	open := make(map[string]int)
	ambiguousOpen := make(map[string]bool)
	lastClosed := make(map[string]int)
	for i := range items {
		it := items[i]
		if it.ToolUseID == "" {
			continue
		}
		switch it.Kind {
		case proto.KindToolUse:
			if ambiguousOpen[it.ToolUseID] {
				ambiguous[i] = true
			} else if prevOpen, exists := open[it.ToolUseID]; exists {
				ambiguous[prevOpen] = true
				ambiguous[i] = true
				ambiguousOpen[it.ToolUseID] = true
				delete(open, it.ToolUseID)
				delete(lastClosed, it.ToolUseID)
			} else {
				open[it.ToolUseID] = i
				delete(lastClosed, it.ToolUseID)
			}
		case proto.KindToolResult:
			if ambiguousOpen[it.ToolUseID] {
				continue
			}
			if useIdx, ok := open[it.ToolUseID]; ok {
				paired[useIdx] = &items[i]
				delete(open, it.ToolUseID)
				lastClosed[it.ToolUseID] = useIdx
			} else if prevUseIdx, ok := lastClosed[it.ToolUseID]; ok {
				delete(paired, prevUseIdx)
				ambiguous[prevUseIdx] = true
			}
		}
	}
	return paired, ambiguous
}

// HasOwnerAlertAttempt reports whether items contain any attempted owner-facing alert, question, review,
// escalation, or user-visible finish call, even when its tool result failed or is missing, including attempts
// preserved inside a server-side work fold. Internal-only custody climbs (ask_escalate with an internal receipt)
// and internal accepted task_review receipts (background: true without user_check) are allowed only when paired
// with a non-error receipt proving internal handling.
func HasOwnerAlertAttempt(items []proto.Item) bool {
	paired, ambiguous := PairedToolResults(items)
	return hasOwnerAlertAttemptInRange(items, 0, len(items), paired, ambiguous, toolUseIndex(items))
}

func legacyFoldMayHideOwnerAlert(f *proto.Fold) bool {
	if f == nil {
		return false
	}
	// Legacy nodes omitted owner_alert and cap tool_names at FoldToolNamesMax (10).
	// Fail visible when tool inventory is missing/possibly truncated, contains a dispatcher tool
	// (persona_call), or contains any potentially owner-facing tool.
	if f.Tools > 0 && len(f.ToolNames) == 0 || len(f.ToolNames) >= proto.FoldToolNamesMax {
		return true
	}
	for _, raw := range f.ToolNames {
		if compat.IsFoldMetaTool(raw) {
			return true
		}
		switch PersonaToolName(raw) {
		case "notify_user", "ask_user", "urgent_call", "ask_escalate", "task_review", "supervision_finish", "task_plan", "persona_call", "persona_tool_call":
			return true
		}
	}
	return false
}

// taskPlanNeedsStart reports whether a task_plan tool result asked the owner to tap Start on a plan card.
func taskPlanNeedsStart(res proto.Item) bool {
	raw := strings.TrimSpace(StripToolResultTimestampHeaders(res.Text))
	if raw == "" {
		return false
	}
	if strings.HasPrefix(raw, "Plan ") && strings.Contains(raw, " needs the user's Start") {
		return true
	}
	if strings.HasPrefix(raw, "{") {
		var obj struct {
			NeedsStart bool   `json:"needs_start"`
			State      string `json:"state"`
		}
		if json.Unmarshal([]byte(raw), &obj) == nil && (obj.NeedsStart || obj.State == "open") {
			return true
		}
	}
	return false
}

// taskReviewEscalatedToOwner reports whether a task_review receipt shows the server converted the call
// (e.g. internal postponement consent on verdict="parked" or capped/ladder rework converted to needs_user) into
// an owner-facing decision. Legacy rework-ladder receipts ("started on the next model candidate") are also kept
// inline because pre-fix TopOwner handoffs emitted the same string (R9-03).
func taskReviewEscalatedToOwner(res proto.Item) bool {
	raw := strings.TrimSpace(StripToolResultTimestampHeaders(res.Text))
	if raw == "" {
		return false
	}
	if strings.Contains(raw, "The owner was asked whether to postpone it") ||
		strings.Contains(raw, "waits for the user") ||
		strings.Contains(raw, "started on the next model candidate") {
		return true
	}
	if strings.HasPrefix(raw, "{") {
		var obj struct {
			Verdict     string `json:"verdict"`
			NeedsUser   bool   `json:"needs_user"`
			OwnerAction bool   `json:"owner_action"`
		}
		if json.Unmarshal([]byte(raw), &obj) == nil && (obj.NeedsUser || obj.OwnerAction || obj.Verdict == "needs_user") {
			return true
		}
	}
	return false
}

// parseInternalReviewJSON enforces strict whole-object JSON matching Web strictInternalReview:
// rejects duplicate keys, non-object JSON, trailing tokens, missing background:true, or any non-empty/non-string error.
func parseInternalReviewJSON(body string) bool {
	dec := json.NewDecoder(strings.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return false
	}
	seen := make(map[string]bool)
	backgroundOK := false
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := keyTok.(string)
		if !ok || seen[key] {
			return false
		}
		seen[key] = true
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return false
		}
		switch key {
		case "background":
			var b bool
			if json.Unmarshal(raw, &b) != nil || !b {
				return false
			}
			backgroundOK = true
		case "error":
			trimmed := bytes.TrimSpace(raw)
			var s string
			if len(trimmed) == 0 || trimmed[0] != '"' || json.Unmarshal(trimmed, &s) != nil || strings.TrimSpace(s) != "" {
				return false
			}
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return false
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false
	}
	return backgroundOK
}

func isPotentialOwnerToolName(name string) bool {
	switch name {
	case "notify_user", "ask_user", "urgent_call", "ask_escalate", "task_review", "supervision_finish", "task_plan", "persona_call", "persona_tool_call":
		return true
	}
	return false
}

func isIncompleteToolItem(it proto.Item) bool {
	return (it.Stored != nil && !it.Stored.Complete) || it.FullSize > 0
}

// toolUseIndex indexes tool_use calls across the full page, -1 for an ambiguous reused id, so a tool_result folded
// separately from its earlier tool_use (e.g. a notice separating task_review from its escalated receipt) preserves
// owner-alert evidence (B05).
func toolUseIndex(items []proto.Item) map[string]int {
	useIdxByID := make(map[string]int)
	for i := range items {
		if items[i].Kind == proto.KindToolUse && items[i].ToolUseID != "" {
			if _, dup := useIdxByID[items[i].ToolUseID]; !dup {
				useIdxByID[items[i].ToolUseID] = i
			} else {
				useIdxByID[items[i].ToolUseID] = -1 // ambiguous reuse
			}
		}
	}
	return useIdxByID
}

// hasOwnerAlertAttemptInRange is HasOwnerAlertAttempt for items[start:end], with the pairing (PairedToolResults) and
// the calls (toolUseIndex) of all of items.
func hasOwnerAlertAttemptInRange(items []proto.Item, start, end int, paired map[int]*proto.Item, ambiguous map[int]bool, useIdxByID map[string]int) bool {
	for idx := start; idx < end; idx++ {
		it := items[idx]
		if it.Fold != nil {
			if it.Fold.OwnerAlert.IsAlert() {
				return true
			}
			if it.Fold.OwnerAlert == proto.FoldOwnerAlertUnknown && legacyFoldMayHideOwnerAlert(it.Fold) {
				return true
			}
		}
		if it.Kind == proto.KindToolResult {
			// Scope generic JSON receipt fields (such as {"state":"open"}) to their originating Persona tools so
			// ordinary Bash/Read output cannot veto quiet runs or background detachment (R9-16).
			uIdx, hasUse := useIdxByID[it.ToolUseID]
			if hasUse {
				if uIdx < 0 {
					return true
				}
				u := items[uIdx]
				rawName := PersonaToolName(u.ToolName)
				innerName, _ := PersonaToolCall(u)
				if !it.IsError {
					if innerName == "task_review" && taskReviewEscalatedToOwner(it) {
						return true
					}
					if innerName == "task_plan" && taskPlanNeedsStart(it) {
						return true
					}
				}
				if (uIdx < start || uIdx >= end) && (compat.IsFoldMetaTool(u.ToolName) || isPotentialOwnerToolName(rawName) || isPotentialOwnerToolName(innerName)) {
					return true
				}
			} else if !it.IsError {
				// Unpaired tool_result (e.g. truncated page): check only unmistakable tool-specific text phrases.
				raw := strings.TrimSpace(StripToolResultTimestampHeaders(it.Text))
				if strings.Contains(raw, "The owner was asked whether to postpone it") ||
					strings.Contains(raw, "waits for the user") ||
					strings.Contains(raw, "started on the next model candidate") ||
					(strings.HasPrefix(raw, "Plan ") && strings.Contains(raw, " needs the user's Start")) {
					return true
				}
			}
			continue
		}
		if it.Kind != proto.KindToolUse {
			continue
		}
		incomplete := isIncompleteToolItem(it)
		// Unresolved, clipped, or incomplete Persona dispatch envelopes cannot prove the inner tool was non-owner.
		if compat.IsFoldMetaTool(it.ToolName) {
			if incomplete || bytes.Contains(it.ToolInput, []byte(`"zz_persona_clipped"`)) {
				return true
			}
			if _, _, ok := compat.FoldInnerCall(it.ToolName, it.ToolInput); !ok {
				return true
			}
		}
		name, input := PersonaToolCall(it)
		if ambiguous[idx] {
			return true
		}
		if incomplete && (isPotentialOwnerToolName(name) || name == "schedule_run_quiet") {
			return true
		}
		res := paired[idx]
		switch name {
		case "notify_user", "ask_user", "urgent_call":
			return true
		case "task_plan":
			if res == nil || (!res.IsError && taskPlanNeedsStart(*res)) {
				return true
			}
		case "ask_escalate":
			if res == nil || res.IsError || !internalAskEscalateResult(*res) {
				return true
			}
		case "supervision_finish":
			if bytes.Contains(input, []byte(`"zz_persona_clipped"`)) {
				return true
			}
			var args struct {
				Visibility string `json:"visibility"`
			}
			if json.Unmarshal(input, &args) == nil && args.Visibility == "user" {
				return true
			}
			if res != nil && !res.IsError && supervisionFinishVisibility(*res) == "user" {
				return true
			}
		case "interaction_answer":
			if res != nil && !res.IsError && supervisionFinishVisibility(*res) == "user" {
				return true
			}
		case "task_review":
			trimmed := bytes.TrimSpace(input)
			if len(trimmed) == 0 || trimmed[0] != '{' || bytes.Contains(trimmed, []byte(`"zz_persona_clipped"`)) {
				return true
			}
			if res != nil && !res.IsError && taskReviewEscalatedToOwner(*res) {
				return true
			}
			var review struct {
				Verdict   string `json:"verdict"`
				UserCheck bool   `json:"user_check"`
			}
			if json.Unmarshal(trimmed, &review) != nil {
				return true
			}
			if review.Verdict == "needs_user" {
				return true
			}
			if review.Verdict == "accepted" {
				if review.UserCheck || res == nil || res.IsError {
					return true
				}
				if !parseInternalReviewJSON(strings.TrimSpace(StripToolResultTimestampHeaders(res.Text))) {
					return true
				}
			} else if review.Verdict == "parked" || review.Verdict == "rework" {
				// Parked/rework reviews can be server-converted into owner decisions; require an explicit paired
				// non-error, complete receipt proving no owner escalation occurred (B05).
				if res == nil || res.IsError || isIncompleteToolItem(*res) {
					return true
				}
			}
		}
	}
	return false
}

func pairedToolUses(items []proto.Item) map[string]proto.Item {
	uses := make(map[string]proto.Item)
	for _, it := range items {
		if it.Kind == proto.KindToolUse {
			uses[it.ToolUseID] = it
		}
	}
	return uses
}

// CompletedSilentSupervisionRound reports the narrow disposition that may retire
// a main-conversation round into Background activity. The input must be a
// supervision message, a paired finish result must have succeeded with
// visibility=silent, and no explicit promotion may appear anywhere in the round.
// Tool names, arguments, timestamps and an unpaired result prove nothing by themselves.
func CompletedSilentSupervisionRound(items []proto.Item) bool {
	if len(items) == 0 {
		return false
	}
	source := supervisionRoundSource(supervisionRoundOpeningInput(items))
	if source == nil {
		source = prompts.ItemSource(items[0])
	}
	if source == nil || source.Kind != proto.SourceSupervision {
		return false
	}
	uses := pairedToolUses(items)
	if promotedSupervisionRound(items, uses) {
		return false
	}
	if silentSupervisionRoundHasToolError(items) {
		return false
	}
	if silentSupervisionRoundHasInvalidReceipt(items, uses) {
		return false
	}
	return silentSupervisionFinishIndex(items, uses) >= 0
}

// silentSupervisionRoundHasToolError reports any failed tool result in the round.
// A round with a tool failure is not a clean silent completion, so its trailing
// errors must stay visible instead of being folded as empty-generation noise.
func silentSupervisionRoundHasToolError(items []proto.Item) bool {
	for _, it := range items {
		if it.Kind == proto.KindToolResult && it.IsError && it.ToolUseID != "" {
			return true
		}
	}
	return false
}

// silentSupervisionRoundHasInvalidReceipt reports a noop/downgraded
// supervision_finish or atomic interaction_answer finish receipt in the round.
// Such a receipt is not a clean silent completion even if a later valid receipt is also present.
func silentSupervisionRoundHasInvalidReceipt(items []proto.Item, uses map[string]proto.Item) bool {
	for _, it := range items {
		if it.Kind != proto.KindToolResult || it.IsError || it.ToolUseID == "" {
			continue
		}
		use, ok := uses[it.ToolUseID]
		if !ok {
			continue
		}
		name, _ := supervisionToolCall(use)
		if !isSupervisionFinishTool(supervisionToolName(name)) {
			continue
		}
		_, noop, downgraded, ok := supervisionFinishReceipt(it)
		if ok && (noop || downgraded) {
			return true
		}
	}
	return false
}

// silentSupervisionFinishIndex returns the index of the last paired successful
// supervision_finish(visibility="silent") tool result in items, or -1 if none
// occurred, if an InterruptedNotice preceded it, or if subsequent tool work
// resumed after the receipt without another valid silent finish.
func silentSupervisionFinishIndex(items []proto.Item, uses map[string]proto.Item) int {
	silentIdx := -1
	for i, it := range items {
		if it.Kind == proto.KindNotice && it.Text == InterruptedNotice {
			if silentIdx < 0 {
				return -1
			}
			continue
		}
		if it.Kind == proto.KindToolUse {
			silentIdx = -1
			continue
		}
		if it.Kind != proto.KindToolResult {
			continue
		}
		if !it.IsError && it.ToolUseID != "" {
			if use, ok := uses[it.ToolUseID]; ok {
				name, _ := supervisionToolCall(use)
				if silentSupervisionFinish(name, it) {
					silentIdx = i
					continue
				}
			}
		}
		silentIdx = -1
	}
	return silentIdx
}

func silentFinishTailNoiseText(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return true
	}
	lower := strings.ToLower(trimmed)
	lower = strings.TrimSpace(strings.TrimPrefix(lower, "api error:"))
	if strings.Contains(lower, "response encountered a generation error") {
		return true
	}
	return lower == "no response returned. please try again." || lower == "no response returned."
}

func silentFinishTailNoiseItem(it proto.Item) bool {
	if it.Kind == proto.KindNotice && it.Task == nil && !it.Wake {
		return silentFinishTailNoiseText(it.Text)
	}
	if it.Role == "assistant" && it.Kind == proto.KindText && !it.Narration {
		return silentFinishTailNoiseText(it.Text)
	}
	return false
}

func promotedSupervisionRound(items []proto.Item, uses map[string]proto.Item) bool {
	if supervisionUserAction(items, uses) || HasOwnerAlertAttempt(items) {
		return true
	}
	for _, it := range items {
		if it.SupervisionUser || it.Fold != nil && it.Fold.SupervisionUser {
			return true
		}
		in := it.Injected
		if in == nil {
			in = prompts.ParseInjected(it.Text)
		}
		if in != nil && in.State == "supervise" && in.Level == "user" {
			return true
		}
	}
	return false
}

var supervisionTools = []string{"notify_user", "ask_user", "urgent_call", "supervision_finish", "interaction_answer", "task_review", "ask_escalate", "message_react"}

func isSupervisionFinishTool(name string) bool {
	return name == "supervision_finish" || name == "interaction_answer"
}

// ToolUseMayAffectSupervision reports whether a call can affect a supervision
// round's visibility, including a dispatcher call with an incomplete stored item.
func ToolUseMayAffectSupervision(use proto.Item) bool {
	if use.Stored != nil && !use.Stored.Complete && compat.IsFoldMetaTool(use.ToolName) {
		return true
	}
	name, _ := supervisionToolCall(use)
	return slices.Contains(supervisionTools, name)
}

// PersonaToolName normalizes a Persona MCP, plugin, dotted (`persona.<tool>`), or bare tool name
// to its canonical bare name, returning "" for tools belonging to non-Persona servers.
func PersonaToolName(name string) string {
	name = compat.CanonicalMCPToolName(name)
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		i := strings.LastIndex(rest, "__")
		if i <= 0 || !compat.IsMCPServer(strings.TrimPrefix(rest[:i], "plugin_")) {
			return ""
		}
		tool := rest[i+2:]
		if tool == "" {
			return ""
		}
		return compat.Tool(tool)
	}
	if strings.HasPrefix(name, "mcp_") {
		return ""
	}
	if server, tool, ok := strings.Cut(name, "."); ok {
		if tool == "" || !compat.IsMCPServer(strings.TrimPrefix(server, "plugin_")) {
			return ""
		}
		return compat.Tool(tool)
	}
	if name == "" {
		return ""
	}
	return compat.Tool(name)
}

// PersonaToolCall resolves a direct or folded Persona tool invocation to its canonical bare tool name and input.
func PersonaToolCall(use proto.Item) (string, json.RawMessage) {
	if name, input, ok := compat.FoldInnerCall(use.ToolName, use.ToolInput); ok {
		return PersonaToolName(name), input
	}
	return PersonaToolName(use.ToolName), use.ToolInput
}

func supervisionToolCall(use proto.Item) (string, json.RawMessage) {
	if name, input, ok := compat.FoldInnerCall(use.ToolName, use.ToolInput); ok {
		bare := PersonaToolName(name)
		if slices.Contains(supervisionTools, bare) {
			return bare, input
		}
		return "", nil
	}
	return supervisionToolName(use.ToolName), use.ToolInput
}

func supervisionToolName(name string) string {
	bare := PersonaToolName(name)
	if bare == "" || !slices.Contains(supervisionTools, bare) {
		return "" // A similarly named tool on another MCP server is not Persona's user action.
	}
	return bare
}

func supervisionFinishReceipt(result proto.Item) (visibility string, noop, downgraded bool, ok bool) {
	var receipt struct {
		Visibility string `json:"visibility"`
		Noop       bool   `json:"noop"`
		Downgraded bool   `json:"downgraded"`
	}
	if json.Unmarshal([]byte(StripToolResultTimestampHeaders(result.Text)), &receipt) != nil {
		return "", false, false, false
	}
	return receipt.Visibility, receipt.Noop, receipt.Downgraded, true
}

func supervisionFinishVisibility(result proto.Item) string {
	visibility, _, _, ok := supervisionFinishReceipt(result)
	if !ok {
		return ""
	}
	return visibility
}

func silentSupervisionFinish(toolName string, result proto.Item) bool {
	if result.IsError || !isSupervisionFinishTool(toolName) {
		return false
	}
	visibility, noop, downgraded, ok := supervisionFinishReceipt(result)
	return ok && visibility == "silent" && !noop && !downgraded
}

// internalAskEscalateResult reports whether a successful ask_escalate tool result stayed
// inside an internal custody chain (either standalone chain climb or space-chain task climb)
// without contacting the owner. New results carry a strict structured JSON object with
// {"background":true} (and optional string "message", rejecting any extra/error/duplicate keys
// or trailing tokens); historical plain-text custody-chain results remain recognized only when
// matching the exact full legacy format. Any unrecognized, mixed, or owner-bound result returns
// false (fail-closed, staying user-visible).
func internalAskEscalateResult(result proto.Item) bool {
	raw := StripToolResultTimestampHeaders(result.Text)
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return parseInternalAskEscalateJSON(trimmed)
	}
	return legacyStandaloneChainEscalateRe.MatchString(raw) || legacySpaceChainEscalateRe.MatchString(raw)
}

func parseInternalAskEscalateJSON(body string) bool {
	dec := json.NewDecoder(strings.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return false
	}
	seen := make(map[string]bool, 2)
	backgroundOK := false
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := keyTok.(string)
		if !ok || seen[key] {
			return false
		}
		seen[key] = true
		valTok, err := dec.Token()
		if err != nil {
			return false
		}
		switch key {
		case "background":
			b, ok := valTok.(bool)
			if !ok || !b {
				return false
			}
			backgroundOK = true
		case "message":
			if _, ok := valTok.(string); !ok {
				return false
			}
		default:
			return false
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return false
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false
	}
	return backgroundOK
}

// supervisionUserAction keeps successful explicit user actions visible even when
// their tool calls and results are replaced by a server-side work fold.
func supervisionUserAction(run []proto.Item, uses map[string]proto.Item) bool {
	return hasSuccessfulUserAction(run, uses, visibleReview)
}

func hasSuccessfulUserAction(run []proto.Item, uses map[string]proto.Item, reviewAction func(reviewActionInput, proto.Item) bool) bool {
	for _, result := range run {
		if result.Kind != proto.KindToolResult || result.IsError {
			continue
		}
		use, ok := uses[result.ToolUseID]
		if !ok {
			continue
		}
		name, input := supervisionToolCall(use)
		switch name {
		case "notify_user", "ask_user", "urgent_call":
			return true
		case "ask_escalate":
			// Escalating up an internal custody chain stays internal; escalating to the owner is user-visible.
			if !internalAskEscalateResult(result) {
				return true
			}
		case "supervision_finish", "interaction_answer":
			if supervisionFinishVisibility(result) == "user" {
				return true
			}
		case "task_review":
			var review reviewActionInput
			if json.Unmarshal(input, &review) == nil && reviewAction(review, result) {
				return true
			}
		}
	}
	return false
}

type reviewActionInput struct {
	Verdict   string `json:"verdict"`
	UserCheck bool   `json:"user_check"`
}

func visibleReview(review reviewActionInput, result proto.Item) bool {
	if review.Verdict == "accepted" && !review.UserCheck {
		return !parseInternalReviewJSON(strings.TrimSpace(StripToolResultTimestampHeaders(result.Text)))
	}
	return review.Verdict == "accepted" || review.Verdict == "needs_user"
}
