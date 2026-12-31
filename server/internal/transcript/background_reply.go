package transcript

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReplyPlaceholder reports a known whole-reply stand-in emitted by a runtime.
func ReplyPlaceholder(text string) bool {
	switch strings.TrimRight(strings.ToLower(strings.TrimSpace(text)), ".。!！ ") {
	case "no response requested", "(no content)", "no content", "[no content]":
		return true
	}
	return false
}

// FoldBackgroundPlaceholders displays a background turn's placeholder as folded work. Keep the item ID so
// a previously loaded reply is replaced by the projection. The native transcript is still the source of truth.
func (f *File) FoldBackgroundPlaceholders(items []proto.Item) []proto.Item {
	return f.FoldBackgroundPlaceholdersWith(items, nil)
}

// FoldBackgroundPlaceholdersWith is FoldBackgroundPlaceholders with an optional echo tagger applied to
// preceding transcript items read from f so echo-matched ClientMsgID and Source identity are preserved
// on coalesced lines during both full-page and incremental reply-only reads.
func (f *File) FoldBackgroundPlaceholdersWith(items []proto.Item, tag func([]proto.Item) []proto.Item) []proto.Item {
	var out []proto.Item
	for i, item := range items {
		if item.Seq <= 0 || item.Role != "assistant" || item.Kind != proto.KindText || item.Narration ||
			item.FullSize != 0 || !ReplyPlaceholder(item.Text) {
			continue
		}
		// An incremental watch or a page can start inside the round. Read the actual preceding input.
		before, _, _ := f.PageTurns(item.Seq, 1, 2000)
		if tag != nil {
			before = tag(before)
		}
		before = overlayEchoIdentity(before, items[:i])
		start, end, background := lastBackgroundInputGroup(before)
		fold := background
		if !fold && start >= 0 {
			fold = foregroundPlaceholderFoldable(before[start:end], before[end:])
		}
		// A foreground synthetic sentinel from a turn the owner has already superseded
		// is an interrupted turn, not the current answer. Check past the supplied page
		// because watches and pages can start inside an old round. Background rounds
		// keep their existing fold behavior.
		if !background && item.RuntimePlaceholder && placeholderSuperseded(f, item, items[i+1:]) {
			if out == nil {
				out = slices.Clone(items)
			}
			out[i].Kind = proto.KindNotice
			out[i].Text = InterruptedNotice
			continue
		}
		if fold {
			if out == nil {
				out = slices.Clone(items)
			}
			out[i].Kind = proto.KindThinking
		}
	}
	if out == nil {
		return items
	}
	return out
}

// foregroundPlaceholderFoldable decides whether a placeholder on a direct owner input turn is the
// synthetic sentinel left after real work rather than a bare, intentionally visible reply. Background
// rounds are handled separately by the caller. Provenance-backed or owner-protected inputs (a quoted
// relay, a subscribed notice card) keep their exact reply behavior, and a wake is an automated round.
func foregroundPlaceholderFoldable(opening, turn []proto.Item) bool {
	if slices.ContainsFunc(opening, func(it proto.Item) bool { return it.Wake }) {
		return false
	}
	if source, _ := backgroundGroupSource(opening); source != nil {
		return false
	}
	return foregroundTurnHasWork(turn)
}

// foregroundTurnHasWork reports whether the turn already produced substantive work or interaction
// before its terminal placeholder: tool calls and results, images, thoughts, folds, declarative views,
// question replies or real non-placeholder words. A bare input answered only by the sentinel has none.
func foregroundTurnHasWork(turn []proto.Item) bool {
	for _, it := range turn {
		switch it.Kind {
		case proto.KindToolUse, proto.KindToolResult, proto.KindThinking, proto.KindFold, proto.KindImage:
			return true
		}
		if len(it.ToolViews) > 0 || len(it.QuestionReplies) > 0 {
			return true
		}
		if it.Role == "assistant" && it.Kind == proto.KindText &&
			strings.TrimSpace(it.Text) != "" && !ReplyPlaceholder(it.Text) {
			return true
		}
	}
	return false
}

// placeholderSuperseded reports whether a later real user input supersedes an interrupted foreground turn. The page or
// watch batch may end before that boundary, so the transcript after the placeholder is read when needed. Persona's
// own answer-again continuation belongs to the same recovery turn and must not end it early.
func placeholderSuperseded(f *File, placeholder proto.Item, supplied []proto.Item) bool {
	for _, it := range supplied {
		if isLaterTurnInput(it) {
			return true
		}
	}
	if f == nil {
		return false
	}
	afterSeq := placeholder.Seq
	for {
		items, more, _ := f.After(afterSeq, 500)
		for _, it := range items {
			if isLaterTurnInput(it) {
				return true
			}
		}
		if !more || len(items) == 0 {
			return false
		}
		afterSeq = items[len(items)-1].Seq
	}
}

func isLaterTurnInput(it proto.Item) bool {
	if it.Role != "user" || it.ToolUseID != "" || it.Withdrawn ||
		(it.Kind != proto.KindText && it.Kind != proto.KindImage) || it.Wake {
		return false
	}
	if IsAutoResumeContinuationID(it.ClientMsgID) {
		return false
	}
	in := it.Injected
	if in == nil {
		in = prompts.ParseInjected(it.Text)
	}
	if in != nil {
		return in.Level == "user" && in.State != "answer_again"
	}
	src := prompts.ItemSource(it)
	if src != nil {
		if src.OwnerQuoted || src.OwnerSubscribed {
			return true
		}
		return !isAutomatedBackgroundSourceKind(src.Kind) && it.From != ""
	}
	if it.Queued {
		return isQueuedOwnerInput(it)
	}
	return true
}

func overlayEchoIdentity(before, tagged []proto.Item) []proto.Item {
	if len(before) == 0 || len(tagged) == 0 {
		return before
	}
	var byID map[string]proto.Item
	for _, it := range tagged {
		if it.ID == "" || (it.ClientMsgID == "" && it.Source == nil) {
			continue
		}
		if byID == nil {
			byID = make(map[string]proto.Item)
		}
		byID[it.ID] = it
	}
	if len(byID) == 0 {
		return before
	}
	var out []proto.Item
	for i, it := range before {
		src, ok := byID[it.ID]
		if !ok {
			continue
		}
		changed := false
		if it.ClientMsgID == "" && src.ClientMsgID != "" {
			it.ClientMsgID = src.ClientMsgID
			changed = true
		}
		if it.Source == nil && src.Source != nil {
			it.Source = src.Source
			changed = true
		}
		if changed {
			if out == nil {
				out = slices.Clone(before)
			}
			out[i] = it
		}
	}
	if out == nil {
		return before
	}
	return out
}

func trailingInputUnanswered(opening, after []proto.Item) bool {
	for _, it := range after {
		if it.TurnDuration != nil && it.TurnDuration.UserItemID != "" && !supervisionRoundMatchesUserItemID(opening, it.TurnDuration.UserItemID) {
			continue
		}
		return false
	}
	return true
}

// BackgroundReplyMissing checks the latest verified background input and its final text. A projected placeholder
// can already be folded as thinking, which carries the same words. A normal answer overrides earlier work.
func BackgroundReplyMissing(items []proto.Item) bool {
	return backgroundReplyMissing(items, false, false)
}

// NeedsEarlierHistoryForQuietCheck reports whether items contain only preliminary/unanswered strict background
// inputs with no completed exchange yet, meaning a truncated transcript page needs earlier history before
// deciding whether to silence a finished push.
func NeedsEarlierHistoryForQuietCheck(items []proto.Item) bool {
	curItems, curStart, curEnd, bg := quietBackgroundInput(items, true)
	if !bg {
		return false
	}
	for !relayOutcomeIn(curItems[curStart:curEnd], curItems[curEnd:]) {
		if curStart == 0 {
			return true
		}
		prevItems, prevStart, prevEnd, prevBg := quietBackgroundInput(curItems[:curStart], true)
		if !prevBg {
			return false
		}
		curItems, curStart, curEnd = prevItems, prevStart, prevEnd
	}
	return false
}

func backgroundReplyMissing(items []proto.Item, hasMore, strict bool) bool {
	items, start, end, background := quietBackgroundInput(items, strict)
	if !background {
		return false
	}
	if strict {
		// Walk backward across all trailing unanswered or preliminary-only inputs (including preliminary
		// thinking or narration) until reaching a completed exchange or the start of history.
		// If the page is truncated (hasMore) before any completed exchange is found, fail visible.
		curItems, curStart, curEnd := items, start, end
		for !relayOutcomeIn(curItems[curStart:curEnd], curItems[curEnd:]) {
			if curStart == 0 {
				if hasMore {
					return false
				}
				break
			}
			prevItems, prevStart, prevEnd, prevBackground := quietBackgroundInput(curItems[:curStart], true)
			if !prevBackground {
				return false
			}
			curItems, curStart, curEnd = prevItems, prevStart, prevEnd
		}
		items, start, end = curItems, curStart, curEnd
	} else if trailingInputUnanswered(items[start:end], items[end:]) {
		if previous, _, previousBackground := lastBackgroundInputGroup(items[:start]); previous >= 0 && !previousBackground {
			// A trailing input with no output yet belongs to the next turn. It must not silence the completed
			// non-background exchange above it; an earlier background turn keeps the missing-reply behavior.
			return false
		}
	}
	for i := len(items) - 1; i >= end; i-- {
		item := items[i]
		if item.Role != "assistant" || item.Narration {
			continue
		}
		if item.Kind == proto.KindText && strings.TrimSpace(item.Text) != "" {
			return item.FullSize == 0 && ReplyPlaceholder(item.Text)
		}
		if item.Kind == proto.KindThinking && item.FullSize == 0 && ReplyPlaceholder(item.Text) {
			return true
		}
	}
	return true // a known background run with no written answer
}

// RoutineConversationReply identifies a completed relay with a substantive answer and no explicit owner action.
// A missing, interrupted or unrecognizable answer cannot authorize silencing another runtime's finished alert.
func RoutineConversationReply(items []proto.Item) bool {
	return routineConversationReply(items, false)
}

func routineConversationReply(items []proto.Item, strict bool) bool {
	items, start, end, background := quietBackgroundInput(items, strict)
	if !background {
		return false
	}
	source, _ := backgroundGroupSource(items[start:end])
	if source == nil || source.Kind != proto.SourceConversation {
		return false
	}
	reply := items[end:]
	for i := len(reply) - 1; i >= 0; i-- {
		it := reply[i]
		if it.IsError || it.Wake || it.Kind == proto.KindToolUse || it.Kind == proto.KindThinking || it.Kind == proto.KindFold {
			return false
		}
		if it.Role == "assistant" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" {
			return !it.Narration && !it.CodexHeartbeatQuiet && (it.FullSize > 0 || !ReplyPlaceholder(it.Text))
		}
	}
	return false
}

// QuietBackgroundReply reports whether a finished push should be silenced for a main-chat background turn.
// When strict is true (assistant.main_background_to_notifications), the opening input and turn must satisfy
// StrictMainBackgroundCategory, including vetoing any attempted owner-facing alert/review/escalation call
// even when its tool result failed or was folded.
func QuietBackgroundReply(items []proto.Item, knownFinish, foldRelay, strict bool) bool {
	return QuietBackgroundReplyWithHistory(items, false, knownFinish, foldRelay, strict)
}

// QuietBackgroundReplyWithHistory extends QuietBackgroundReply with pagination awareness so a truncated
// transcript page containing only trailing preliminary background inputs never silences an earlier owner turn.
func QuietBackgroundReplyWithHistory(items []proto.Item, hasMore, knownFinish, foldRelay, strict bool) bool {
	return knownFinish && backgroundReplyMissing(items, hasMore, strict) || foldRelay && routineConversationReply(items, strict)
}

func canonicalToolKey(it proto.Item) string {
	name, _ := PersonaToolCall(it)
	if name != "" {
		return strings.ToLower(strings.TrimSpace(name))
	}
	return strings.ToLower(strings.TrimSpace(it.ToolName))
}

// canonicalToolOpKey uniquely identifies a concrete tool operation (normalized tool name + canonical JSON input)
// so only a later clean retry of the exact same operation can mark a failed call recovered (R9-04).
// Incomplete, clipped, empty, or non-JSON inputs return "" and fail closed (never recoverable).
func canonicalToolOpKey(it proto.Item) string {
	if it.Kind != proto.KindToolUse || isIncompleteToolItem(it) || bytes.Contains(it.ToolInput, []byte(`"zz_persona_clipped"`)) {
		return ""
	}
	name := canonicalToolKey(it)
	if name == "" {
		return ""
	}
	_, input := PersonaToolCall(it)
	trimmed := bytes.TrimSpace(input)
	if len(trimmed) == 0 {
		return ""
	}
	var parsed any
	if json.Unmarshal(trimmed, &parsed) != nil {
		return ""
	}
	canon, err := json.Marshal(parsed)
	if err != nil {
		return ""
	}
	return name + "\x00" + string(canon)
}

func isErrorRecoveryRoundBoundary(it proto.Item) bool {
	return it.Wake ||
		(it.Role == "user" && it.ToolUseID == "" && it.Kind != proto.KindToolResult) ||
		(it.Kind == proto.KindNotice && it.ModelSwitch != "") ||
		it.Compact != nil ||
		it.Kind == proto.KindRecap
}

// HasUnrecoveredToolError reports whether items end with an unrecovered failed tool result or a server work fold
// carrying unrecovered tool errors. Only a subsequent clean invocation of the SAME tool operation (name + canonical
// input) clears a failed call's state; unrelated commands or tools never erase a failure (B06, R9-04).
func HasUnrecoveredToolError(items []proto.Item) bool {
	useKey := make(map[string]string)
	useIdx := make(map[string]int)
	failed := make(map[string]int)
	for i, it := range items {
		switch {
		case it.Kind == proto.KindToolUse && it.ToolUseID != "":
			useKey[it.ToolUseID] = canonicalToolOpKey(it)
			useIdx[it.ToolUseID] = i
		case it.Kind == proto.KindToolResult:
			key := useKey[it.ToolUseID]
			if it.IsError {
				failed[key] = i
			} else if key != "" {
				if errIdx, had := failed[key]; had && useIdx[it.ToolUseID] > errIdx {
					delete(failed, key)
				}
			}
		case it.Fold != nil:
			if it.Fold.UnrecoveredError.IsUnrecovered() || (it.Fold.UnrecoveredError == proto.FoldErrorUnknown && it.Fold.Errors > 0) {
				failed[""] = i
			}
		}
	}
	return len(failed) > 0
}

// StrictMainBackgroundCategory returns the detached background category for a main-chat round under strict
// fail-open rules (assistant.main_background_to_notifications), or "" when the round must stay inline/visible.
// Every constituent user input in opening must independently qualify; any owner provenance, owner-facing alert/
// review/escalation attempt (even if failed or folded), terminal/unrecovered tool error, refusal, owner
// continuation, wake, or unknown source returns "".
func StrictMainBackgroundCategory(opening, turn []proto.Item) string {
	if len(opening) == 0 || len(turn) == 0 {
		return ""
	}
	if HasUserVisibleAction(turn) || HasOwnerAlertAttempt(turn) || HasUnrecoveredToolError(turn) {
		return ""
	}
	for _, it := range turn {
		if it.SupervisionUser || it.Fold != nil && (it.Fold.SupervisionUser || it.Fold.OwnerAlert.IsAlert()) {
			return ""
		}
		if it.Wake || it.ModelRefusal != nil {
			return ""
		}
		if it.Kind == proto.KindNotice && (it.IsError || it.Text == InterruptedNotice || strings.HasPrefix(it.Text, APIErrorPrefix)) {
			return ""
		}
		if it.Role == "assistant" && it.Kind == proto.KindText && !it.Narration && (it.IsError || assistantwire.CutOff(it.Text)) {
			return ""
		}
	}
	quietRun := quietScheduledRunInTurn(turn)
	var category string
	textCount := 0
	for _, it := range opening {
		if it.Queued || it.Wake || it.From != "" || isIncompleteToolItem(it) {
			return ""
		}
		if it.Kind == proto.KindImage {
			if it.ClientMsgID != "" {
				return ""
			}
			continue
		}
		if it.Kind == proto.KindToolResult {
			continue
		}
		if it.Kind != proto.KindText {
			return ""
		}
		textCount++
		cat := strictCategoryForInput(it, quietRun)
		if cat == "" {
			return ""
		}
		if category == "" {
			category = cat
		}
	}
	if textCount == 0 {
		return ""
	}
	return category
}

func strictCategoryForInput(it proto.Item, quietRun bool) string {
	in := it.Injected
	if in == nil {
		in = prompts.ParseInjected(it.Text)
	}
	if in != nil && in.Level == "user" {
		return ""
	}
	if prompts.ContinuesOwnWork(in) {
		return ""
	}
	if prompts.ParseRelayQuoteID(it.Text) != "" {
		return ""
	}
	src := prompts.ItemSource(it)
	if it.ClientMsgID != "" && !recognizedAutomatedClientMsgID(it.ClientMsgID, src) {
		return ""
	}
	if src != nil && (src.OwnerSubscribed || src.OwnerQuoted) {
		return ""
	}
	if in != nil && in.Kind == proto.InjectedTaskNotice {
		if in.State == "done" {
			return "notice"
		}
		return ""
	}
	if in != nil && in.Kind == proto.InjectedExtensionEvent {
		if in.State == "info" {
			return "extension"
		}
		return ""
	}
	if src != nil {
		switch src.Kind {
		case proto.SourceSupervision:
			return "supervision"
		case proto.SourceConversation:
			return "conversation"
		case proto.SourcePatrol:
			if src.Push == assistantwire.PushAsked || quietRun {
				return "patrol"
			}
			return ""
		case proto.SourceFollowup:
			if strings.TrimSpace(src.Title) != "" && (src.Push == assistantwire.PushAsked || quietRun) {
				return "patrol"
			}
			return ""
		case proto.SourceScheduledTask:
			return "scheduled_task"
		default:
			return ""
		}
	}
	if in != nil && in.State == "supervise" {
		return "supervision"
	}
	return ""
}

func recognizedAutomatedClientMsgID(id string, src *proto.MessageSource) bool {
	if src == nil {
		return false
	}
	if strings.HasPrefix(id, "persona-a2a-") {
		return src.Kind == proto.SourceConversation
	}
	if strings.HasPrefix(id, "segment-once:relay-") {
		return src.Kind == proto.SourceSupervision || src.Kind == proto.SourceNotice
	}
	return false
}

func quietScheduledRunInTurn(turn []proto.Item) bool {
	paired, ambiguous := PairedToolResults(turn)
	sawValid := false
	for idx, it := range turn {
		if it.Kind != proto.KindToolUse {
			continue
		}
		incomplete := isIncompleteToolItem(it)
		if compat.IsFoldMetaTool(it.ToolName) {
			if incomplete || bytes.Contains(it.ToolInput, []byte(`"zz_persona_clipped"`)) {
				return false
			}
			if _, _, ok := compat.FoldInnerCall(it.ToolName, it.ToolInput); !ok {
				return false
			}
		}
		name, _ := PersonaToolCall(it)
		if name != "schedule_run_quiet" {
			continue
		}
		if it.ToolUseID == "" || incomplete || ambiguous[idx] {
			return false
		}
		res := paired[idx]
		if res == nil || res.IsError || !ParseStrictQuietJSON(strings.TrimSpace(StripToolResultTimestampHeaders(res.Text))) {
			return false
		}
		sawValid = true
	}
	return sawValid
}

// ParseStrictQuietJSON requires a single whole JSON object with no duplicate top-level keys,
// quiet:true, and no contradictory error/ok/status fields.
func ParseStrictQuietJSON(body string) bool {
	dec := json.NewDecoder(strings.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return false
	}
	seen := make(map[string]bool)
	quietOK := false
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
		case "quiet":
			var b bool
			if json.Unmarshal(raw, &b) != nil || !b {
				return false
			}
			quietOK = true
		case "error":
			trimmed := strings.TrimSpace(string(raw))
			var msg string
			if !strings.HasPrefix(trimmed, `"`) || json.Unmarshal(raw, &msg) != nil || strings.TrimSpace(msg) != "" {
				return false
			}
		case "ok":
			var b bool
			if json.Unmarshal(raw, &b) != nil || !b {
				return false
			}
		case "status":
			trimmed := strings.TrimSpace(string(raw))
			var status string
			if !strings.HasPrefix(trimmed, `"`) || json.Unmarshal(raw, &status) != nil {
				return false
			}
			switch strings.ToLower(strings.TrimSpace(status)) {
			case "ok", "quiet":
			default:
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
	return quietOK
}

// QuietBackgroundEvalWindow returns the slice bounds [roundStart:evalEnd] (with opening [roundStart:roundEnd])
// of the completed background round evaluated after stripping trailing unanswered preliminary background relays.
func QuietBackgroundEvalWindow(items []proto.Item, strict bool) (roundStart, roundEnd, evalEnd int, ok bool) {
	eval, start, end, background := quietBackgroundInput(items, strict)
	if !background || start < 0 || end < start || end > len(eval) {
		return -1, -1, 0, false
	}
	return start, end, len(eval), true
}

// A new relay can arrive between a completion and its delayed push. Skip its preliminary work until it has
// an outcome. Only a background round without a failure or an explicit action for the owner may go quiet.
func quietBackgroundInput(items []proto.Item, strict bool) ([]proto.Item, int, int, bool) {
	for {
		start, end, background := lastBackgroundInputGroupWithMode(items, strict)
		if !background {
			return items, start, end, false
		}
		turn := items[start:]
		opening := items[start:end]
		if strict {
			if StrictMainBackgroundCategory(opening, turn) == "" {
				return items, start, end, false
			}
		} else {
			for _, it := range turn {
				promoted := it.SupervisionUser || it.Fold != nil && it.Fold.SupervisionUser
				failedNotice := it.Kind == proto.KindNotice && (it.IsError || it.Text == InterruptedNotice || strings.HasPrefix(it.Text, APIErrorPrefix))
				failedAnswer := it.Role == "assistant" && it.Kind == proto.KindText && !it.Narration && (it.IsError || assistantwire.CutOff(it.Text))
				if promoted || failedNotice || failedAnswer || it.ModelRefusal != nil {
					return items, start, end, false
				}
			}
			if HasUserVisibleAction(turn) {
				return items, start, end, false
			}
		}
		source, _ := backgroundGroupSource(opening)
		if start == 0 || source == nil || source.Kind != proto.SourceConversation || relayOutcomeIn(opening, items[end:]) {
			return items, start, end, background
		}
		items = items[:start]
	}
}

// The runtime can acknowledge completion before it supplies the text. A duration for the previous input
// can arrive late and cannot establish that the new relay finished.
func relayOutcomeIn(opening, after []proto.Item) bool {
	for _, it := range after {
		if it.TurnDuration != nil && it.TurnDuration.UserItemID != "" && supervisionRoundMatchesUserItemID(opening, it.TurnDuration.UserItemID) {
			return true
		}
		if it.Role == "assistant" && !it.Narration && !it.CodexHeartbeatQuiet && (it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" ||
			it.Kind == proto.KindThinking && it.FullSize == 0 && ReplyPlaceholder(it.Text)) {
			return true
		}
	}
	return false
}

func backgroundGroupSource(group []proto.Item) (*proto.MessageSource, *proto.Item) {
	for i := range group {
		if group[i].Kind != proto.KindText {
			continue
		}
		if src := prompts.ItemSource(group[i]); src != nil {
			return src, &group[i]
		}
	}
	return nil, nil
}

func isBackgroundInputGroup(group []proto.Item) bool {
	for _, it := range group {
		if it.ClientMsgID != "" || it.Queued || it.Wake {
			return false
		}
	}
	source, item := backgroundGroupSource(group)
	if source == nil || source.OwnerQuoted || source.Kind == proto.SourceNotice && source.OwnerSubscribed {
		return false
	}
	switch source.Kind {
	case proto.SourceSupervision, proto.SourcePatrol, proto.SourceScheduledTask, proto.SourceConversation, proto.SourceNotice:
		return true
	case proto.SourceFollowup:
		// A scheduled follow-up has its own title. A wake or usage-limit continuation can be the owner's turn.
		in := item.Injected
		if in == nil {
			in = prompts.ParseInjected(item.Text)
		}
		return strings.TrimSpace(source.Title) != "" && !prompts.ContinuesOwnWork(in)
	}
	return false
}

// lastBackgroundInputGroup returns the [start, end) slice of the last user input group or wake and reports
// whether it is a background input. Tool results are part of the input's turn.
func lastBackgroundInputGroup(items []proto.Item) (int, int, bool) {
	return lastBackgroundInputGroupWithMode(items, false)
}

func lastBackgroundInputGroupWithMode(items []proto.Item, strict bool) (int, int, bool) {
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if item.Wake {
			return i, i + 1, false
		}
		if item.Role != "user" || item.ToolUseID != "" {
			continue
		}
		if item.Kind != proto.KindText && item.Kind != proto.KindImage {
			continue
		}
		baseStart := i
		for baseStart > 0 && sameSupervisionInputBase(items[baseStart-1], items[baseStart]) {
			baseStart--
		}
		start, end := i, i+1
		for pos := baseStart; pos <= i; {
			next := supervisionRoundOpeningEnd(items, pos)
			if next <= pos {
				break
			}
			if i < next {
				start, end = pos, next
				break
			}
			pos = next
		}
		if strict {
			entryStart := i
			for entryStart > 0 && sameCoalescedInputEntry(items[entryStart-1], items[entryStart]) {
				entryStart--
			}
			entryEnd := i + 1
			for entryEnd < len(items) && sameCoalescedInputEntry(items[entryEnd-1], items[entryEnd]) {
				entryEnd++
			}
			// If a queued input or absorbed continuation sits in the same coalesced entry, or if an earlier
			// unanswered owner input precedes this turn without a substantive answer, fail visible.
			if StrictMainBackgroundCategory(items[entryStart:entryEnd], items[entryStart:]) == "" {
				return entryStart, entryEnd, false
			}
			return entryStart, entryEnd, true
		}
		return start, end, isBackgroundInputGroup(items[start:end])
	}
	return -1, -1, false
}

// sameCoalescedInputEntry groups consecutive user blocks sharing the same transcript entry
// (same settled ID prefix before '#', or same positive Seq when neither carries '#'), including
// intervening KindToolResult blocks (Carbon P1-2, R9-01), regardless of differing ClientMsgID or Source,
// so a coalesced owner+tool_result+relay entry is never split and misclassified as background-only.
func sameCoalescedInputEntry(prev, cur proto.Item) bool {
	isEntryItem := func(it proto.Item) bool {
		return isSupervisionInputItem(it) || (it.Role == "user" && it.Kind == proto.KindToolResult)
	}
	if !isEntryItem(prev) || !isEntryItem(cur) {
		return false
	}
	pp, cp := settledInputPrefix(prev.ID), settledInputPrefix(cur.ID)
	if pp != "" || cp != "" {
		return pp != "" && pp == cp && cur.ID != prev.ID
	}
	return cur.Seq > 0 && cur.Seq == prev.Seq
}
