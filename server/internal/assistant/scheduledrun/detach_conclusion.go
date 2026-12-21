package scheduledrun

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// ConclusionRelayMax bounds the conclusion excerpt sent to Main Chat.
	ConclusionRelayMax = 1200
	// ConclusionSummaryMax bounds the clipped conclusion persisted on ScheduleRun.Summary.
	ConclusionSummaryMax = 600
	// ConclusionRelayKeep bounds how many relayed run IDs are remembered against duplicate relays.
	ConclusionRelayKeep = 512
	// CardRoutineDone is the notice source carried by a finished routine's Main Chat conclusion.
	CardRoutineDone = "routine_done"
	// CardScheduleFailed is the notice source carried by a failed routine's Main Chat conclusion.
	CardScheduleFailed = "schedule_failed"
	// DispatchPushEvery freezes every-run push mode explicitly so persisted runs distinguish it from missing legacy "".
	DispatchPushEvery = "every"
)

// IsConclusionTool reports whether tool is a scheduled-run conclusion relay source (routine_done or schedule_failed).
func IsConclusionTool(tool string) bool {
	return tool == CardRoutineDone || tool == CardScheduleFailed
}

// ConclusionBook remembers runs whose conclusion was already relayed or omitted, oldest first.
type ConclusionBook struct {
	mu    sync.Mutex
	sent  map[string]struct{}
	order []string
}

// Seen reports whether run id was already recorded by First without adding it.
func (b *ConclusionBook) Seen(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.sent[id]
	return ok
}

// Forget releases a prior First reservation (e.g., when conclusion delivery failed and must retry).
func (b *ConclusionBook) Forget(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, seen := b.sent[id]; !seen {
		return
	}
	delete(b.sent, id)
	for i, existing := range b.order {
		if existing == id {
			b.order = append(b.order[:i], b.order[i+1:]...)
			break
		}
	}
}

// First records run id and reports whether it was not recorded yet.
func (b *ConclusionBook) First(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, seen := b.sent[id]; seen {
		return false
	}
	if b.sent == nil {
		b.sent = map[string]struct{}{}
	}
	b.sent[id] = struct{}{}
	b.order = append(b.order, id)
	if len(b.order) > ConclusionRelayKeep {
		delete(b.sent, b.order[0])
		b.order = b.order[1:]
	}
	return true
}

// FreezePushMode returns an explicit non-empty dispatch-time push mode ("asked" or "every") so persisted
// snapshots distinguish every-run delivery from missing legacy fields ("").
func FreezePushMode(push string) string {
	if push == assistantwire.PushAsked {
		return assistantwire.PushAsked
	}
	return DispatchPushEvery
}

// ClipConclusionSummary trims and clips a verified conclusion to ConclusionSummaryMax runes.
func ClipConclusionSummary(raw string) string {
	return textfmt.Clip(strings.TrimSpace(raw), ConclusionSummaryMax)
}

// RecordConsumedConclusions prunes entries older than cutoff, records onceIDs at now, and caps size to ConclusionRelayKeep.
func RecordConsumedConclusions(cur map[string]time.Time, onceIDs []string, now, cutoff time.Time) map[string]time.Time {
	out := make(map[string]time.Time, len(cur)+len(onceIDs))
	for k, at := range cur {
		if k != "" && !at.Before(cutoff) {
			out[k] = at.UTC()
		}
	}
	for _, id := range onceIDs {
		if id != "" {
			out[id] = now.UTC()
		}
	}
	if len(out) > ConclusionRelayKeep {
		type entry struct {
			id string
			at time.Time
		}
		entries := make([]entry, 0, len(out))
		for id, at := range out {
			entries = append(entries, entry{id, at})
		}
		slices.SortFunc(entries, func(a, b entry) int {
			if !a.at.Equal(b.at) {
				if a.at.Before(b.at) {
					return -1
				}
				return 1
			}
			return strings.Compare(a.id, b.id)
		})
		for _, e := range entries[:len(entries)-ConclusionRelayKeep] {
			delete(out, e.id)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// IsConsumedConclusion reports whether onceID is durably recorded as consumed and not older than cutoff.
func IsConsumedConclusion(cur map[string]time.Time, onceID string, cutoff time.Time) bool {
	if onceID == "" {
		return false
	}
	at, ok := cur[onceID]
	return ok && !at.Before(cutoff)
}

// RetryBounded runs step up to attempts times with capped exponential backoff until it returns true or ctx ends.
func RetryBounded(ctx context.Context, initial, maxDelay time.Duration, attempts int, step func() bool) bool {
	delay := initial
	for range attempts {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		delay = min(delay*2, maxDelay)
		if step() {
			return true
		}
	}
	return false
}

// HasDetachedConclusionVeto reports any signal in items that requires failing open to the Main Chat relay
// instead of omitting the conclusion copy: API/tool errors, owner-facing alert/review/escalation attempts,
// refusals, interrupts, inbox_post, foreign wakes, or subsequent user inputs.
func HasDetachedConclusionVeto(
	items []proto.Item,
	hasAPIError bool,
	personaTool func(proto.Item) string,
	launchedIn func([]proto.Item, *proto.TaskNote) bool,
	isToolResultMedia func(proto.Item) bool,
) bool {
	if hasAPIError || transcript.HasUserVisibleAction(items) || transcript.HasOwnerAlertAttempt(items) {
		return true
	}
	for idx, it := range items {
		if it.SupervisionUser || it.Fold != nil && (it.Fold.SupervisionUser || it.Fold.OwnerAlert.IsAlert()) {
			return true
		}
		if it.ModelRefusal != nil {
			return true
		}
		if it.Role == "assistant" && !it.Narration && it.IsError {
			return true
		}
		if it.Kind == proto.KindNotice && (it.IsError || it.Text == transcript.InterruptedNotice) {
			return true
		}
		if it.Kind == proto.KindToolResult && it.IsError {
			return true
		}
		if it.Kind == proto.KindToolUse && personaTool(it) == "inbox_post" {
			return true
		}
		if idx > 0 {
			if it.Wake && !launchedIn(items[1:idx], it.Task) {
				return true
			}
			if it.Role == "user" && (it.ClientMsgID != "" || it.Kind == proto.KindText || (it.Kind == proto.KindImage && !isToolResultMedia(it))) {
				return true
			}
		}
	}
	return false
}

// VerifiedConclusionText returns the terminal substantive assistant reply of items. Returns "" when the turn
// ended on tool work, thinking, folding, narration, wake, refusal, error, or a placeholder so preliminary prose
// preceding a tool-only ending is never mistaken for the run's conclusion.
func VerifiedConclusionText(items []proto.Item, turnDurationKind string, isToolResultMedia func(proto.Item) bool) string {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Kind == proto.KindToolResult || it.Kind == turnDurationKind {
			continue
		}
		if it.Kind == proto.KindImage && isToolResultMedia(it) {
			continue
		}
		if it.Role == "assistant" && it.Kind == proto.KindText {
			if it.Narration || it.IsError || it.ModelRefusal != nil || it.CodexHeartbeatQuiet ||
				strings.TrimSpace(it.Text) == "" || (it.FullSize == 0 && transcript.ReplyPlaceholder(it.Text)) {
				return ""
			}
			return it.Text
		}
		return ""
	}
	return ""
}

// ConclusionText returns the last assistant text in items when ok, else lastText.
func ConclusionText(items []proto.Item, ok bool, lastText string) string {
	if ok {
		for i := len(items) - 1; i >= 0; i-- {
			if it := items[i]; it.Role == "assistant" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" {
				return it.Text
			}
		}
	}
	return lastText
}

// SessionFresh verifies that a scheduled run's session has not advanced or become non-quiet since snapshot sess.
func SessionFresh(sess, cur proto.Session, curOK bool, quietFn func(proto.Session) bool) bool {
	if !quietFn(sess) {
		return false
	}
	if sess.Rev != 0 || !sess.UpdatedAt.IsZero() {
		return curOK && cur.Status == sess.Status && cur.Rev == sess.Rev && cur.UpdatedAt.Equal(sess.UpdatedAt) && quietFn(cur)
	}
	if curOK && (cur.Status != "" || cur.State != "" || cur.PendingInteractions > 0 || cur.AwaitsReply || cur.TurnError != "") {
		return quietFn(cur)
	}
	return true
}

// DetachedEval holds the strict verification result for a settled scheduled run's conclusion (unexported fields).
type DetachedEval struct {
	items                                 []proto.Item
	itemsOK, turnFresh, runMatched        bool
	turnVerified, isAskedOnly, isBriefing bool
	isManual, targetsMain, eligible       bool
	verifiedConclusion, clippedSummary    string
}

func (e DetachedEval) Eligible() bool   { return e.eligible }
func (e DetachedEval) Clipped() string  { return e.clippedSummary }
func (e DetachedEval) Verified() string { return e.verifiedConclusion }
func (e DetachedEval) ShouldOmit(summaryPersisted bool) bool {
	return ShouldOmitRoutineConclusion(true, false, e.isAskedOnly, e.isBriefing, e.isManual, e.targetsMain, !e.turnVerified || e.verifiedConclusion == "", summaryPersisted)
}
func (e DetachedEval) FallbackBody() string {
	return FallbackConclusionBody(e.items, e.itemsOK, e.turnFresh, e.runMatched, e.turnVerified, e.verifiedConclusion)
}

// EvaluateDetachedConclusion verifies turn freshness, run provenance, vetoes, and eligibility for detached omission.
func EvaluateDetachedConclusion(
	items []proto.Item, itemsOK, turnFresh, runMatched, hasVeto bool,
	isAskedOnly, isBriefing, isManual, targetsMain bool,
	turnDurationKind string, isToolResultMedia func(proto.Item) bool,
) DetachedEval {
	ev := DetachedEval{
		items: items, itemsOK: itemsOK, turnFresh: turnFresh, runMatched: runMatched,
		turnVerified: turnFresh && runMatched && !hasVeto,
		isAskedOnly:  isAskedOnly, isBriefing: isBriefing, isManual: isManual, targetsMain: targetsMain,
	}
	if ev.turnVerified {
		ev.verifiedConclusion = VerifiedConclusionText(items, turnDurationKind, isToolResultMedia)
		ev.clippedSummary = ClipConclusionSummary(ev.verifiedConclusion)
	}
	ev.eligible = !isManual && isAskedOnly && !isBriefing && !targetsMain && ev.turnVerified && ev.clippedSummary != ""
	return ev
}

// HasNonRunUserInput reports whether items lack a clean non-queued opening input or contain any
// subsequent user text, client message, or non-tool-result image (e.g. a queued owner question or merged turn).
func HasNonRunUserInput(items []proto.Item, isToolResultMedia func(proto.Item) bool) bool {
	if len(items) == 0 || items[0].Role != "user" || items[0].Kind != proto.KindText ||
		items[0].Queued || items[0].From != "" || items[0].ClientMsgID != "" {
		return true
	}
	for _, it := range items[1:] {
		if it.Role == "user" && (it.ClientMsgID != "" || it.Kind == proto.KindText || (it.Kind == proto.KindImage && !isToolResultMedia(it))) {
			return true
		}
	}
	return false
}

// ExclusiveRunProvenance verifies items belong exclusively to run (no queued/merged user inputs in items[1:]),
// matching either the explicit ScheduleRunID or, on older nodes omitting ScheduleRunID, the run's unique state key.
func ExclusiveRunProvenance(
	items []proto.Item,
	runID, stateKey string,
	matchesRun func([]proto.Item) bool,
	isToolResultMedia func(proto.Item) bool,
) bool {
	if HasNonRunUserInput(items, isToolResultMedia) || !matchesRun(items) {
		return false
	}
	src := prompts.ItemSource(items[0])
	if src == nil || (src.Kind != proto.SourcePatrol && src.Kind != proto.SourceFollowup) {
		return false
	}
	if src.ScheduleRunID != "" {
		return src.ScheduleRunID == runID
	}
	return stateKey != ""
}

// FallbackConclusionBody chooses the safe conclusion body when detached omission fails open to Main Chat.
// It requires positive exclusive run provenance and freshness before copying prose from the matched turn itself,
// and never falls back to session LastText (which can belong to an earlier turn after tool-only completion).
// Otherwise it returns "" so FormatConclusionRelay falls back to the localized empty-result notice and link.
func FallbackConclusionBody(
	items []proto.Item,
	itemsOK, turnFresh, runMatched, turnVerified bool,
	verifiedConclusion string,
) string {
	switch {
	case turnVerified && verifiedConclusion != "":
		return verifiedConclusion
	case turnFresh && runMatched:
		return ConclusionText(items, itemsOK, "")
	default:
		return ""
	}
}

// SplitLastTurn splits items at the last non-queued user prompt.
func sameCoalescedUserEntry(prev, cur proto.Item) bool {
	if prev.Role != "user" || prev.Kind == proto.KindToolResult {
		return false
	}
	if cur.Seq > 0 && prev.Seq == cur.Seq {
		return true
	}
	if p, _, ok := strings.Cut(cur.ID, "#"); ok && p != "" {
		if q, _, ok2 := strings.Cut(prev.ID, "#"); ok2 && q == p {
			return true
		}
	}
	return false
}

// SplitLastTurn splits items at the last non-queued user prompt, preserving earlier coalesced blocks of the same
// transcript entry so mixed owner+automated entries cannot lose owner provenance (B01).
func SplitLastTurn(items []proto.Item) (earlier, last []proto.Item) {
	for i := len(items) - 1; i > 0; i-- {
		if it := items[i]; it.Role == "user" && it.Kind == proto.KindText && !it.Queued && strings.TrimSpace(it.Text) != "" {
			for i > 0 && sameCoalescedUserEntry(items[i-1], items[i]) {
				i--
			}
			return items[:i], items[i:]
		}
	}
	return nil, items
}

// TaskReplyItem returns the last non-empty assistant text item in items, or the zero item.
func TaskReplyItem(items []proto.Item) proto.Item {
	for i := len(items) - 1; i >= 0; i-- {
		if it := items[i]; it.Kind == proto.KindText && it.Role == "assistant" && strings.TrimSpace(it.Text) != "" {
			return it
		}
	}
	return proto.Item{}
}

// TurnReplyText preserves indentation in Persona Markdown reports and appends ellipsis when clipped.
func TurnReplyText(text string, clipped bool) string {
	if !strings.Contains(text, "### Persona ") {
		return strings.TrimSpace(text)
	}
	if clipped {
		if _, ok := textfmt.FinalWorkReport(text); ok {
			return text + "\n…"
		}
	}
	return text
}

// TurnExchange extracts the first user ask and final assistant reply of items.
func TurnExchange(items []proto.Item) (ask, answer string) {
	for _, it := range items {
		if it.Kind == proto.KindText && it.Role == "user" && strings.TrimSpace(it.Text) != "" {
			ask = strings.TrimSpace(it.Text)
			break
		}
	}
	reply := TaskReplyItem(items)
	return ask, TurnReplyText(reply.Text, reply.FullSize > 0)
}

// QuietRunSession reports whether sess finished normally with no pending owner attention.
func QuietRunSession(sess proto.Session) bool {
	return sess.Status == proto.StatusDone && sess.State != proto.StateNeedsYou && sess.PendingInteractions == 0 &&
		!sess.AwaitsReply && assistantwire.NormalFinish(sess)
}

// PersonaTool reads the canonical bare tool name from a recorded direct, dotted, or folded Persona call.
func PersonaTool(use proto.Item) string {
	name, _ := transcript.PersonaToolCall(use)
	return name
}

func isScheduledPromptItem(it proto.Item) bool {
	if it.Role != "user" || it.Kind != proto.KindText {
		return false
	}
	src := prompts.ItemSource(it)
	return src != nil && (src.Kind == proto.SourcePatrol || src.Kind == proto.SourceFollowup)
}

func sameTranscriptEntry(prev, cur proto.Item) bool {
	if cur.Seq > 0 && prev.Seq == cur.Seq {
		return true
	}
	if p, _, ok := strings.Cut(cur.ID, "#"); ok && p != "" {
		if q, _, ok2 := strings.Cut(prev.ID, "#"); ok2 && q == p {
			return true
		}
	}
	return false
}

func isAutomatedInputItem(it proto.Item) bool {
	if it.Role != "user" || it.Kind != proto.KindText || it.ClientMsgID != "" || it.SupervisionUser {
		return false
	}
	in := it.Injected
	if in == nil {
		in = prompts.ParseInjected(it.Text)
	}
	if (in != nil && in.Level == "user") || prompts.ContinuesOwnWork(in) {
		return false
	}
	// Legacy quoted-reply envelopes carry owner provenance even when OwnerQuoted is absent (R9-05).
	if prompts.ParseRelayQuoteID(it.Text) != "" {
		return false
	}
	if it.From != "" {
		return true
	}
	src := prompts.ItemSource(it)
	if src == nil || src.OwnerQuoted || src.OwnerSubscribed {
		return false
	}
	return true
}

// QuietRoundSlice locates the latest scheduled prompt in items belonging to label's round with no human input,
// validating coalesced transcript entries (whether queued or non-queued) and legacy quote envelopes (R9-05).
func QuietRoundSlice(items []proto.Item, at time.Time, roundEarly time.Duration, label string, matchPrompt func(proto.Item, string) bool) ([]proto.Item, int, bool) {
	start := -1
	for i := len(items) - 1; i >= 0; i-- {
		if isScheduledPromptItem(items[i]) {
			start = i
			break
		}
	}
	if start < 0 {
		return nil, -1, false
	}
	prompt := items[start]
	promptSrc := prompts.ItemSource(prompt)
	if !matchPrompt(prompt, label) || prompt.ClientMsgID != "" || prompt.SupervisionUser ||
		prompts.ParseRelayQuoteID(prompt.Text) != "" || (promptSrc != nil && promptSrc.OwnerQuoted) ||
		prompt.TS.IsZero() || prompt.TS.Before(at.Add(-roundEarly)) {
		return nil, -1, false
	}
	turnStart := start
	for turnStart > 0 && sameTranscriptEntry(items[turnStart-1], prompt) {
		turnStart--
	}
	if prompt.Queued {
		anchor := turnStart
		turnStart = 0
		for i := anchor - 1; i >= 0; i-- {
			if it := items[i]; it.Role == "user" && it.Kind == proto.KindText && !it.Queued && strings.TrimSpace(it.Text) != "" {
				turnStart = i
				for turnStart > 0 && sameTranscriptEntry(items[turnStart-1], it) {
					turnStart--
				}
				break
			}
		}
	}
	for _, it := range items[turnStart:start] {
		if it.Role == "user" && it.Kind != proto.KindToolResult && !schedulewatch.IsToolResultMedia(it) && !isAutomatedInputItem(it) {
			return nil, -1, false
		}
	}
	for _, it := range items[start+1:] {
		if it.Role == "user" && it.Kind != proto.KindToolResult && !schedulewatch.IsToolResultMedia(it) && !isAutomatedInputItem(it) {
			return nil, -1, false
		}
	}
	return items[turnStart:], start - turnStart, true
}

var quietRunReports = []string{"notify_user", "ask_user", "inbox_post"}

// QuietRunItems verifies a scheduled round called schedule_run_quiet with a strict receipt and no
// user-facing reports, owner alert attempts, unrecovered tool/fold errors, API errors, ambiguous pairings,
// contradictory quiet calls, or new turns/errors after the quiet receipt.
func QuietRunItems(items []proto.Item, roundAt time.Time, roundEarly time.Duration, label, quietTool string, matchPrompt func(proto.Item, string) bool) bool {
	turn, promptIdx, ok := QuietRoundSlice(items, roundAt, roundEarly, label, matchPrompt)
	if !ok {
		return false
	}
	if transcript.HasUserVisibleAction(turn) || transcript.HasOwnerAlertAttempt(turn) || transcript.HasUnrecoveredToolError(turn) {
		return false
	}
	paired, ambiguous := transcript.PairedToolResults(turn)
	resIdxByPtr := make(map[*proto.Item]int, len(turn))
	for i := range turn {
		resIdxByPtr[&turn[i]] = i
	}
	quietIdx := -1
	for idx, it := range turn {
		if it.SupervisionUser || it.ModelRefusal != nil {
			return false
		}
		if it.Fold != nil && (it.Fold.SupervisionUser || it.Fold.OwnerAlert.IsAlert() ||
			it.Fold.UnrecoveredError.IsUnrecovered() || (it.Fold.UnrecoveredError == proto.FoldErrorUnknown && it.Fold.Errors > 0)) {
			return false
		}
		if it.Role == "assistant" && it.Kind == proto.KindText && !it.Narration && (it.IsError || assistantwire.CutOff(it.Text)) {
			return false
		}
		if it.Kind == proto.KindNotice && (it.IsError || it.Text == transcript.InterruptedNotice || strings.HasPrefix(it.Text, transcript.APIErrorPrefix)) {
			return false
		}
		if it.Kind != proto.KindToolUse {
			continue
		}
		incomplete := (it.Stored != nil && !it.Stored.Complete) || it.FullSize > 0
		if compat.IsFoldMetaTool(it.ToolName) {
			if incomplete || bytes.Contains(it.ToolInput, []byte(`"zz_persona_clipped"`)) {
				return false
			}
			if _, _, ok := compat.FoldInnerCall(it.ToolName, it.ToolInput); !ok {
				return false
			}
		}
		name := PersonaTool(it)
		if slices.Contains(quietRunReports, name) {
			return false
		}
		if name != quietTool {
			continue
		}
		// Every schedule_run_quiet call in the turn must be unambiguous, complete, after promptIdx, and strictly valid (B07).
		if idx <= promptIdx || incomplete || ambiguous[idx] {
			return false
		}
		res := paired[idx]
		if res == nil || res.IsError ||
			!transcript.ParseStrictQuietJSON(strings.TrimSpace(transcript.StripToolResultTimestampHeaders(res.Text))) {
			return false
		}
		rIdx, ok := resIdxByPtr[res]
		if !ok {
			return false
		}
		quietIdx = rIdx
	}
	if quietIdx < 0 {
		return false
	}
	for _, it := range turn[quietIdx+1:] {
		if it.Role == "user" && it.Kind == proto.KindText && !it.Queued && strings.TrimSpace(it.Text) != "" {
			return false
		}
		if it.Kind == proto.KindToolResult && it.IsError {
			return false
		}
	}
	return true
}

// FormatConclusionRelay builds the localized title, source kind, and message text for a Main Chat conclusion relay.
func FormatConclusionRelay(
	lang i18n.Lang,
	name, taskID, runID, failure, rawConclusion, machine, sessionID, webLink, cardFailed string,
) (title, src, text string) {
	title = i18n.T(lang, "assistant-schedule.conclusion_failed", i18n.Args{"name": name})
	body, src := failure, cardFailed
	if failure == "" {
		title, src = i18n.T(lang, "assistant-schedule.conclusion_done", i18n.Args{"name": name}), CardRoutineDone
		body = rawConclusion
	}
	body = textfmt.Clip(strings.TrimSpace(body), ConclusionRelayMax)
	if body == "" {
		body = i18n.T(lang, "assistant-schedule.conclusion_empty")
	}
	link := i18n.T(lang, "assistant-schedule.conclusion_not_started")
	if sessionID != "" {
		link = cmp.Or(webLink, machine+"/"+sessionID)
	}
	text = i18n.T(lang, "assistant-schedule.conclusion_text",
		i18n.Args{"title": title, "task": taskID, "run": runID, "body": body, "link": link})
	return title, src, text
}

// MergeJSONObject replays only the JSON fields changed from base to target onto fresh so concurrent writers
// modifying disjoint fields preserve both changes.
func MergeJSONObject[T any](base, target, fresh T) T {
	bRaw, err := json.Marshal(base)
	if err != nil {
		return target
	}
	tRaw, err := json.Marshal(target)
	if err != nil {
		return target
	}
	fRaw, err := json.Marshal(fresh)
	if err != nil {
		return target
	}
	var baseMap, targetMap, freshMap map[string]json.RawMessage
	if json.Unmarshal(bRaw, &baseMap) != nil || json.Unmarshal(tRaw, &targetMap) != nil || json.Unmarshal(fRaw, &freshMap) != nil {
		return target
	}
	if freshMap == nil {
		freshMap = map[string]json.RawMessage{}
	}
	for k, bv := range baseMap {
		tv, ok := targetMap[k]
		if !ok {
			delete(freshMap, k)
		} else if !bytes.Equal(bv, tv) {
			freshMap[k] = tv
		}
	}
	for k, tv := range targetMap {
		if _, existed := baseMap[k]; !existed {
			freshMap[k] = tv
		}
	}
	mergedRaw, err := json.Marshal(freshMap)
	if err != nil {
		return target
	}
	var out T
	if json.Unmarshal(mergedRaw, &out) != nil {
		return target
	}
	return out
}

// CheckPush reports whether p is a valid scheduled-task push value ("" or "asked").
func CheckPush(p string) error {
	switch p {
	case "", assistantwire.PushAsked:
		return nil
	}
	return i18n.Err("assistant-schedule.bad_push", i18n.Args{"push": strconv.Quote(p)})
}

// PushArg parses a scheduling tool's push argument ("", "every", or "asked").
func PushArg(a string) (string, error) {
	switch a {
	case "", DispatchPushEvery:
		return "", nil
	case assistantwire.PushAsked:
		return assistantwire.PushAsked, nil
	}
	return "", fmt.Errorf("push %q: use \"every\" (each run's answer is pushed) or \"asked\" (only what the run pushes with notify_user)", a)
}

// PushIn extracts and validates the push field from a raw JSON object map.
func PushIn(raw map[string]json.RawMessage) (push string, has bool, err error) {
	v, ok := raw["push"]
	if !ok {
		return "", false, nil
	}
	if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		return "", true, i18n.Err("assistant-schedule.push_null")
	}
	if err := json.Unmarshal(v, &push); err != nil {
		return "", true, i18n.Err("assistant-schedule.push_not_string", i18n.Args{"error": err.Error()})
	}
	return push, true, CheckPush(push)
}

// AskedScheduledSource reports whether source is a scheduled patrol or follow-up with push="asked".
func AskedScheduledSource(source *proto.MessageSource) bool {
	return source != nil && (source.Kind == proto.SourcePatrol || source.Kind == proto.SourceFollowup) && source.Push == assistantwire.PushAsked
}

// PushText formats a human-readable description of a scheduled task's push policy.
func PushText(pageID string, pushesOnlyAsked bool, sessionID string) string {
	if pageID != "" {
		return "never pushes; refreshes dashboard " + pageID + " in its own conversation"
	}
	if pushesOnlyAsked && sessionID != "" {
		return "pushes only what a run sends with notify_user (nothing new: no push); it runs in the conversation it came from"
	}
	if pushesOnlyAsked {
		return "pushes only what a run sends with notify_user (nothing new: no push); it runs in its own conversation"
	}
	return "each run's answer is pushed to the user"
}

// LaunchedIn reports whether note's background task was launched by a tool call among items.
func LaunchedIn(items []proto.Item, note *proto.TaskNote) bool {
	if note == nil {
		return false
	}
	for _, it := range items {
		switch {
		case note.ToolUseID != "":
			if (it.Kind == proto.KindToolUse || it.Kind == proto.KindToolResult) && it.ToolUseID == note.ToolUseID {
				return true
			}
		case note.TaskID != "":
			if it.Kind == proto.KindToolResult && transcript.LaunchedBackgroundID(it.Text) == note.TaskID {
				return true
			}
		}
	}
	return false
}

// MarshalCanonicalJSON marshals v as JSON, returning nil on error.
func MarshalCanonicalJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

// SettingJSONEqual reports whether a and b marshal to identical JSON bytes.
func SettingJSONEqual(a, b any) bool {
	return bytes.Equal(MarshalCanonicalJSON(a), MarshalCanonicalJSON(b))
}

// CloneViaJSON returns a deep copy of v via JSON round-trip.
func CloneViaJSON[T any](v T) T {
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return v
	}
	return out
}

// MergeMapDelta applies keys added, modified, or deleted from base to target onto fresh.
func MergeMapDelta[V any](base, target, fresh map[string]V) map[string]V {
	if len(base) == 0 && len(target) == 0 && len(fresh) == 0 {
		return nil
	}
	out := maps.Clone(fresh)
	if out == nil {
		out = map[string]V{}
	}
	for k := range base {
		if _, ok := target[k]; !ok {
			delete(out, k)
		}
	}
	for k, tv := range target {
		bv, existed := base[k]
		if !existed || !SettingJSONEqual(bv, tv) {
			out[k] = CloneViaJSON(tv)
		}
	}
	return out
}

// TurnWithoutOutput reports whether a readable turn produced neither reply text nor tool/image output,
// and whether it carries an interrupted notice.
func TurnWithoutOutput(items []proto.Item) (none, stopped bool) {
	if len(items) == 0 {
		return false, false
	}
	for _, it := range items {
		if it.Kind == proto.KindNotice && it.Text == transcript.InterruptedNotice {
			stopped = true
		}
		if it.Role != "assistant" {
			continue
		}
		switch it.Kind {
		case proto.KindToolUse, proto.KindImage:
			return false, stopped
		case proto.KindText:
			if strings.TrimSpace(it.Text) != "" {
				return false, stopped
			}
		}
	}
	return true, stopped
}

// QuietTurnItems reports whether a turn's items belong strictly to an asked scheduled input with an answer and
// without absorbed user inputs or foreign wakes.
func QuietTurnItems(items []proto.Item, turnDurationKind string, launchedIn func([]proto.Item, *proto.TaskNote) bool) bool {
	start := -1
	for i := len(items) - 1; i >= 0; i-- {
		if it := items[i]; it.Role == "user" && it.Kind == proto.KindText && !it.Queued && !it.Wake && strings.TrimSpace(it.Text) != "" {
			start = i
			break
		}
	}
	if start < 0 || !AskedScheduledSource(prompts.ItemSource(items[start])) {
		return false
	}
	answered, worked := false, false
	for i := start + 1; i < len(items); i++ {
		it := items[i]
		switch {
		case it.Wake:
			if !launchedIn(items[start+1:i], it.Task) {
				return false
			}
		case it.Role == "user" && it.Queued && (it.Kind == proto.KindImage || it.Kind == proto.KindText && strings.TrimSpace(it.Text) != ""):
			if !AskedScheduledSource(prompts.ItemSource(it)) {
				return false
			}
		case it.Role == "assistant" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "":
			answered = true
		case it.Role == "assistant" && it.Kind == proto.KindToolUse:
			worked = true
		case it.Kind == turnDurationKind && worked:
			answered = true
		}
	}
	return answered
}

// FetchQuietBackgroundItems pages backward up to 3 pages when strictMain needs earlier history to determine
// whether a trailing quiet reply belongs to a routine background round. Stops and returns hasMore=true if an
// earlier page belongs to a different history generation or is partial/fallback (B08, R9-07).
func FetchQuietBackgroundItems(items []proto.Item, hasMore bool, pageHistory string, strictMain bool, fetch func(beforeSeq int) ([]proto.Item, bool, string, bool, error)) ([]proto.Item, bool) {
	for pages := 0; strictMain && hasMore && len(items) > 0 && pages < 3 && transcript.NeedsEarlierHistoryForQuietCheck(items); pages++ {
		if items[0].Seq <= 0 {
			break
		}
		earlier, more, hist, degraded, err := fetch(items[0].Seq)
		if err != nil || degraded || len(earlier) == 0 || (pageHistory != "" && hist != "" && hist != pageHistory) {
			break
		}
		items = append(earlier, items...)
		hasMore = more
	}
	return items, hasMore
}

// QuietReplyBoundToSession checks that the fetched transcript's evaluated completed background round is bound
// to the settled session snapshot (matching reply text and not advancing past UpdatedAt) so an independently
// refreshed node transcript carrying a newer routine relay cannot suppress an already-settled owner completion
// push (R9-07, Carbon P1-1). When !strictMain (default-off), it returns true to preserve exact merge-base parity.
func QuietReplyBoundToSession(sess proto.Session, items []proto.Item, strictMain bool) bool {
	if !strictMain {
		return true
	}
	if len(items) == 0 {
		return false
	}
	roundStart, roundEnd, evalEnd, ok := transcript.QuietBackgroundEvalWindow(items, true)
	if !ok {
		return false
	}
	hasRoundTS := false
	for _, it := range items[roundStart:evalEnd] {
		if !it.TS.IsZero() {
			hasRoundTS = true
			if !sess.UpdatedAt.IsZero() && it.TS.After(sess.UpdatedAt.Add(2*time.Second)) {
				return false
			}
		}
	}
	roundGot := ""
	for i := evalEnd - 1; i >= roundEnd; i-- {
		it := items[i]
		if it.Role != "assistant" || it.Narration {
			continue
		}
		if it.Kind == proto.KindText {
			if t := strings.TrimSpace(it.Text); t != "" {
				roundGot = t
				break
			}
		} else if it.Kind == proto.KindThinking && it.FullSize == 0 && transcript.ReplyPlaceholder(it.Text) {
			if t := strings.TrimSpace(it.Text); t != "" {
				roundGot = t
				break
			}
		}
	}
	want := strings.TrimSpace(sess.LastText)
	if want == "" {
		return roundGot == "" || transcript.ReplyPlaceholder(roundGot)
	}
	if roundGot != "" {
		if matchesLastText(want, roundGot) {
			return true
		}
		if !transcript.ReplyPlaceholder(roundGot) {
			return false
		}
	}
	// Silent tool-only (or folded-placeholder) background round in a session whose LastText still carries an
	// earlier speaking turn: bind via that earlier reply plus strict timestamp progression past it, or non-zero
	// round timestamp when no earlier speaking turn is present in the fetched window.
	for i := roundStart - 1; i >= 0; i-- {
		it := items[i]
		if it.Role == "assistant" && !it.Narration && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" {
			return matchesLastText(want, it.Text) &&
				!sess.UpdatedAt.IsZero() && !it.TS.IsZero() && sess.UpdatedAt.After(it.TS)
		}
	}
	return !sess.UpdatedAt.IsZero() && hasRoundTS
}

func matchesLastText(want, got string) bool {
	want = strings.TrimSpace(want)
	got = strings.TrimSpace(got)
	if want == "" || got == "" {
		return false
	}
	stripEllipsis := func(s string) string {
		return strings.TrimRight(strings.TrimSuffix(strings.TrimSuffix(s, "…"), "..."), " \t\r\n")
	}
	matchPrefix := func(w, g string) bool {
		p := stripEllipsis(w)
		if p == "" {
			return false
		}
		return strings.HasPrefix(g, p) || strings.HasPrefix(w, g)
	}
	if matchPrefix(want, got) {
		return true
	}
	collapseSpace := func(s string) string {
		var b strings.Builder
		space := false
		for _, r := range s {
			if unicode.IsSpace(r) {
				space = b.Len() > 0
				continue
			}
			if space {
				b.WriteByte(' ')
				space = false
			}
			b.WriteRune(r)
		}
		return b.String()
	}
	nw := collapseSpace(wire.AssistantCardText(want))
	ng := collapseSpace(wire.AssistantCardText(got))
	if nw == "" || ng == "" {
		return false
	}
	return matchPrefix(nw, ng)
}

// CollectConclusionOnceIDs returns every non-empty conclusion relay OnceID (routine_done or schedule_failed) in items.
func CollectConclusionOnceIDs[T any](items []T, toolOf, onceOf func(T) string) []string {
	var out []string
	for _, m := range items {
		if IsConclusionTool(toolOf(m)) {
			if once := onceOf(m); once != "" {
				out = append(out, once)
			}
		}
	}
	return out
}

// MarkConsumedConclusionRuns marks each conclusion relay's run ID (routine_done or schedule_failed) via mark
// and returns the OnceIDs whose durable marker persistence failed (Carbon P2-1).
func MarkConsumedConclusionRuns[T any](items []T, toolOf, onceOf func(T) string, mark func(runID string) bool) []string {
	var failed []string
	for _, m := range items {
		tool := toolOf(m)
		if !IsConclusionTool(tool) {
			continue
		}
		once := onceOf(m)
		if runID, ok := strings.CutPrefix(once, tool+":conclusion:"); ok && runID != "" {
			if mark == nil || !mark(runID) {
				failed = append(failed, once)
			}
		}
	}
	return failed
}

// ExcludeFailedConclusions drops conclusion relay entries whose OnceID appears in failedOnce and reports whether
// any entry was removed.
func ExcludeFailedConclusions[T any](items []T, failedOnce []string, toolOf, onceOf func(T) string) ([]T, bool) {
	failedSet := make(map[string]bool, len(failedOnce))
	for _, id := range failedOnce {
		failedSet[id] = true
	}
	keep := make([]T, 0, len(items))
	for _, m := range items {
		if !(IsConclusionTool(toolOf(m)) && failedSet[onceOf(m)]) {
			keep = append(keep, m)
		}
	}
	return keep, len(keep) < len(items)
}

// NextMonotonicTime returns now.UTC(), or maxPrev.UTC()+1ns when now is not strictly after maxPrev, so serialized
// first-publication timestamps never land behind an already-seen concurrent run (B10).
func NextMonotonicTime(now, maxPrev time.Time) time.Time {
	pub := now.UTC()
	if !maxPrev.IsZero() && !pub.After(maxPrev.UTC()) {
		pub = maxPrev.UTC().Add(time.Nanosecond)
	}
	return pub
}

// QuietReplyMatchesSession verifies the live session still matches the settled completion being judged so an
// intervening routine relay cannot suppress an earlier owner push (B08, Carbon P1-1). When !strictMain (default-off),
// it returns true to preserve exact merge-base parity.
func QuietReplyMatchesSession(sess proto.Session, strictMain bool, fetch func() (proto.Session, bool)) bool {
	if !strictMain {
		return true
	}
	cur, curOK := fetch()
	if !curOK || cur.Status != sess.Status {
		return false
	}
	if sess.Rev != 0 && cur.Rev != sess.Rev {
		return false
	}
	if !sess.UpdatedAt.IsZero() && !cur.UpdatedAt.Equal(sess.UpdatedAt) {
		return false
	}
	return true
}

// PruneConsumedConclusions strips any conclusion relay entries (routine_done or schedule_failed) already recorded
// in consumed from later[conv] (or all conversations when conv == "") and returns their positive row IDs (M04, Carbon P2-1).
func PruneConsumedConclusions[T any](later map[string][]T, conv string, consumed map[string]time.Time, cutoff time.Time, toolOf, onceOf func(T) string, idOf func(T) int64) []int64 {
	if len(later) == 0 || len(consumed) == 0 {
		return nil
	}
	var ids []int64
	pruneOne := func(k string) {
		q := later[k]
		if len(q) == 0 {
			return
		}
		var keep []T
		for _, m := range q {
			if IsConclusionTool(toolOf(m)) && IsConsumedConclusion(consumed, onceOf(m), cutoff) {
				if id := idOf(m); id > 0 {
					ids = append(ids, id)
				}
				continue
			}
			keep = append(keep, m)
		}
		if len(keep) == 0 {
			delete(later, k)
		} else if len(keep) != len(q) {
			later[k] = keep
		}
	}
	if conv != "" {
		pruneOne(conv)
	} else {
		for k := range later {
			pruneOne(k)
		}
	}
	return ids
}
