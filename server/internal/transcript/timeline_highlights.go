package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type coldHighlightStructure struct {
	events []highlightEvent
}

// highlightEvent captures only the compact structural metadata needed to classify deterministic
// turn highlights (needs_you, starred, substantive decision cards) without retaining message bodies.
type highlightEvent struct {
	id        string
	seq       int
	role      string
	kind      string
	toolUseID string
	isError   bool
	queued    bool
	wake      bool

	isUserBlock     bool
	userPresent     bool
	ignore          bool
	otherExchange   bool
	origin          string
	supervisionUser bool

	isSupervisionSource    bool
	isSupervisionUserLevel bool
	decisionTool           string
	isDecisionUnanswered   bool
	isDecisionJSON         bool
	isAskUserOwnerAnswered bool
	supervisionTool        string
	taskReviewVerdict      string
	taskReviewUserCheck    bool
	taskReviewBackground   bool
	supervisionFinishVis   string
}

var highlightDecisionTools = map[string]bool{
	"AskUserQuestion": true,
	"ExitPlanMode":    true,
	"ask_user":        true,
}

// HighlightToolNames includes dispatchers whose nested calls can affect a turn.
// A durable reader can prefilter by suffix before resolving namespaces and arguments.
func HighlightToolNames() []string {
	names := append(slices.Clone(supervisionTools), compat.FoldCallTool, compat.FoldCallAlias)
	for name := range highlightDecisionTools {
		names = append(names, name)
	}
	return names
}

// UserInputPositionsWithHighlights classifies turns from full items with deterministic marks
// (needs_you, starred, substantive decision cards) and non-user origins.
// pendingToolUseIDs and starredItemIDs are supplied per request so caches remain stateless.
func UserInputPositionsWithHighlights(items []proto.Item, metaOnly bool, pendingToolUseIDs, starredItemIDs []string) []proto.UserInputPosition {
	events := make([]highlightEvent, 0, len(items))
	for _, it := range items {
		events = append(events, extractHighlightEvent(it))
	}
	out := classifyHighlightEvents(events, pendingToolUseIDs, starredItemIDs)
	if metaOnly || len(out) == 0 {
		return out
	}
	refs := make([]proto.UserInputRef, len(out))
	for i, pos := range out {
		refs[i] = pos.Ref()
	}
	previews := UserInputPreviewsForWithHighlights(items, refs)
	byRef := make(map[proto.UserInputRef]proto.UserInputPosition, len(previews))
	for _, p := range previews {
		byRef[p.Ref()] = p
	}
	for i := range out {
		if p, ok := byRef[out[i].Ref()]; ok {
			out[i].Preview = p.Preview
			out[i].Answer = p.Answer
			out[i].Attachments = p.Attachments
		}
	}
	return out
}

// UserInputPreviewsForWithHighlights projects excerpts for explicitly requested positions, including
// visible non-user turns that appeared in a highlights=1 index.
func UserInputPreviewsForWithHighlights(items []proto.Item, positions []proto.UserInputRef) []proto.UserInputPosition {
	if len(positions) == 0 {
		return []proto.UserInputPosition{}
	}
	selected := make(map[proto.UserInputRef]bool, len(positions))
	for _, pos := range positions {
		selected[pos] = true
	}
	order := inputGroups(items, func(pos proto.UserInputRef) bool { return selected[pos] })
	out := make([]proto.UserInputPosition, 0, len(positions))
	end := len(items)
	for i := len(order) - 1; i >= 0; i-- {
		g := &order[i]
		ref := g.position.Ref()
		switch {
		case g.present && !g.excluded:
			if selected[ref] {
				g.position.Answer = inputIndexAnswer(items[g.start+1 : end])
				if g.hasBody {
					g.position.Attachments = 0
				}
				out = append(out, g.position)
			}
			end = g.start
		case g.otherExchange:
			if selected[ref] {
				g.position.Preview = nonUserTurnPreview(items[g.start])
				g.position.Answer = inputIndexAnswer(items[g.start+1 : end])
				out = append(out, g.position)
			}
			end = g.start
		}
	}
	slices.Reverse(out)
	return out
}

func nonUserTurnPreview(it proto.Item) string {
	if source := prompts.ItemSource(it); source != nil {
		if title := strings.TrimSpace(source.Title); title != "" {
			return inputIndexPreview(title)
		}
	}
	in := it.Injected
	if in == nil && it.Kind == proto.KindText && it.ClientMsgID == "" && it.From == "" {
		in = prompts.ParseInjected(it.Text)
	}
	if in != nil {
		if title := strings.TrimSpace(in.Title); title != "" {
			return inputIndexPreview(title)
		}
	}
	if it.Botmux != nil {
		if text := strings.TrimSpace(it.Botmux.Text); text != "" {
			return inputIndexPreview(text)
		}
	}
	body, _ := inputIndexText(it.Text)
	body, _ = inputIndexBody(body)
	return inputIndexPreview(body)
}

// CompactUserInputsWithHighlights returns the compact index plus deterministic turn highlights,
// scanning any cold prefix into a dedicated lightweight structure without loading old bodies into the page cache.
func (f *File) CompactUserInputsWithHighlights(ctx context.Context, before int, pendingToolUseIDs, starredItemIDs []string) (proto.UserInputIndex, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.ensureColdHighlightStructure(ctx); err != nil {
		return proto.UserInputIndex{}, err
	}
	warm := f.items[:f.before(before)]
	var events []highlightEvent
	if f.coldHighlights != nil {
		events = make([]highlightEvent, 0, len(f.coldHighlights.events)+len(warm))
		for _, ev := range f.coldHighlights.events {
			if ev.seq > f.base || (before > 0 && ev.seq >= before) {
				break
			}
			if !f.tree.hidden[uuidOf(ev.id)] {
				events = append(events, ev)
			}
		}
	} else {
		events = make([]highlightEvent, 0, len(warm))
	}
	for _, it := range warm {
		events = append(events, extractHighlightEvent(it))
	}
	positions := classifyHighlightEvents(events, pendingToolUseIDs, starredItemIDs)
	return proto.UserInputIndex{Total: len(positions), Inputs: positions, History: f.history()}, nil
}

// UserInputsWithHighlights reads complete history (including cold windows) and returns full excerpts plus highlights.
func (f *File) UserInputsWithHighlights(ctx context.Context, before int, pendingToolUseIDs, starredItemIDs []string) (proto.UserInputIndex, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.base > 0 {
		if err := ctx.Err(); err != nil {
			return proto.UserInputIndex{}, err
		}
		if f.loadOlder() == 0 {
			return proto.UserInputIndex{}, errors.New("user input history is incomplete")
		}
	}
	if err := ctx.Err(); err != nil {
		return proto.UserInputIndex{}, err
	}
	positions := UserInputPositionsWithHighlights(f.items[:f.before(before)], false, pendingToolUseIDs, starredItemIDs)
	return proto.UserInputIndex{Total: len(positions), Inputs: positions, History: f.history()}, nil
}

// ensureColdHighlightStructure installs the highlight events of the cold prefix (lines 1..f.base) once on demand when
// highlights=1 is requested. It keeps only compact per-item highlight events and never fills the transcript page cache.
// The scan runs outside f.mu and survives a cancelled request (cold_scan.go). Callers hold f.mu; it is released while
// the scan runs.
func (f *File) ensureColdHighlightStructure(ctx context.Context) error {
	return f.ensureColdStructure(ctx, coldScanHighlights)
}

// navigationHighlightLine parses lines that can affect turn classification or branch topology while
// skipping non-item housekeeping records (progress, snapshots, summaries).
func navigationHighlightLine(seq int, line []byte, meta *Meta) []proto.Item {
	if len(bytes.TrimSpace(line)) == 0 {
		return nil
	}
	if meta.Codex {
		return ParseLine(seq, line, meta)
	}
	var h struct {
		Type        string `json:"type"`
		Subtype     string `json:"subtype"`
		UUID        string `json:"uuid"`
		ParentUUID  string `json:"parentUuid"`
		IsSidechain bool   `json:"isSidechain"`
	}
	if unmarshalLine(line, &h) != nil {
		return nil
	}
	switch h.Type {
	case "user", "assistant", "system", "attachment":
		return ParseLine(seq, line, meta)
	default:
		if h.UUID != "" {
			meta.tree = treeLine{uuid: h.UUID, parent: h.ParentUUID, sidechain: h.IsSidechain}
		}
		return nil
	}
}

func extractHighlightEvent(it proto.Item) highlightEvent {
	ev := highlightEvent{
		id:              it.ID,
		seq:             it.Seq,
		role:            it.Role,
		kind:            it.Kind,
		toolUseID:       it.ToolUseID,
		isError:         it.IsError,
		queued:          it.Queued,
		wake:            it.Wake,
		supervisionUser: it.SupervisionUser || (it.Fold != nil && it.Fold.SupervisionUser),
	}

	source := prompts.ItemSource(it)
	in := it.Injected
	if in == nil && (source == nil || source.Kind == proto.SourceFollowup) && it.ClientMsgID == "" &&
		it.Kind == proto.KindText && it.From == "" {
		in = prompts.ParseInjected(it.Text)
	}
	if source != nil && source.Kind == proto.SourceSupervision {
		ev.isSupervisionSource = true
	}
	if in != nil && in.State == "supervise" && in.Level == "user" {
		ev.isSupervisionUserLevel = true
	}

	if it.Role == "user" && (it.Kind == proto.KindText || it.Kind == proto.KindImage) && it.ToolUseID == "" {
		ev.isUserBlock = true
		ev.ignore, ev.otherExchange = inputIndexOrigin(it)
		isLoop := false
		if it.Kind == proto.KindImage {
			ev.userPresent = true
		} else if !ev.ignore {
			body, present := inputIndexText(it.Text)
			if strings.Contains(body, "/loop") {
				body, _ = inputIndexBody(body)
			}
			if strings.HasPrefix(body, "/loop") {
				ev.ignore = true
				ev.otherExchange = ev.otherExchange || !it.Queued
				isLoop = true
			} else {
				ev.userPresent = present
			}
		}
		if ev.ignore {
			ev.origin = turnOriginOf(it, source, in, isLoop)
		}
	}

	switch it.Kind {
	case proto.KindToolUse:
		extractToolUseHighlight(&ev, it)
	case proto.KindToolResult:
		extractToolResultHighlight(&ev, it)
	}
	return ev
}

func extractToolUseHighlight(ev *highlightEvent, it proto.Item) {
	name, input := supervisionToolCall(it)
	ev.supervisionTool = name
	canon := compat.CanonicalMCPToolName(it.ToolName)
	base := bareToolName(canon)
	if name == "ask_user" {
		ev.decisionTool = name
	} else if highlightDecisionTools[canon] || (isPersonaMCPTool(canon) && highlightDecisionTools[base]) {
		ev.decisionTool = base
	}
	if ev.supervisionTool == "task_review" {
		var review struct {
			Verdict   string `json:"verdict"`
			UserCheck bool   `json:"user_check"`
		}
		if json.Unmarshal(input, &review) == nil {
			ev.taskReviewVerdict = review.Verdict
			ev.taskReviewUserCheck = review.UserCheck
		}
	}
}

func extractToolResultHighlight(ev *highlightEvent, it proto.Item) {
	if it.IsError {
		ev.isDecisionUnanswered = true
		return
	}
	cleaned := strings.TrimSpace(StripToolResultTimestampHeaders(it.Text))
	if cleaned == "" {
		ev.isDecisionUnanswered = true
		return
	}
	if strings.HasPrefix(cleaned, "{") {
		var obj struct {
			Visibility  string `json:"visibility"`
			Background  bool   `json:"background"`
			Dismiss     bool   `json:"dismiss"`
			Reason      string `json:"reason"`
			Status      string `json:"status"`
			Cancel      bool   `json:"cancel"`
			Cancelled   bool   `json:"cancelled"`
			Pending     bool   `json:"pending"`
			Remembered  bool   `json:"remembered"`
			AnsweredBy  string `json:"answered_by"`
			By          string `json:"by"`
			AutoStarted bool   `json:"auto_started"`
			Defaulted   bool   `json:"defaulted"`
			Action      string `json:"action"`
		}
		if json.Unmarshal([]byte(cleaned), &obj) == nil {
			ev.isDecisionJSON = true
			ev.supervisionFinishVis = obj.Visibility
			ev.taskReviewBackground = obj.Background
			if obj.Dismiss || obj.Cancel || obj.Cancelled || obj.Pending || obj.Remembered ||
				obj.AutoStarted || obj.Defaulted ||
				strings.TrimSpace(obj.AnsweredBy) != "" || strings.TrimSpace(obj.By) != "" ||
				isUnansweredDismissReason(obj.Reason) || isUnansweredDismissReason(obj.Status) ||
				strings.EqualFold(strings.TrimSpace(obj.Action), "cancel") {
				ev.isDecisionUnanswered = true
			}
			return
		}
	}
	lower := strings.ToLower(cleaned)
	if strings.HasPrefix(lower, "the user answered:") {
		ev.isAskUserOwnerAnswered = true
		return
	}
	if isNonOwnerOrUnansweredDecisionText(lower) {
		ev.isDecisionUnanswered = true
	}
}

// OwnerAnsweredDecisionTool names the decision-card tool when its result records
// an answer from the owner. An error, other answer source, or dismissal returns "".
func OwnerAnsweredDecisionTool(use, result proto.Item) string {
	if result.IsError {
		return ""
	}
	var useEv, resEv highlightEvent
	extractToolUseHighlight(&useEv, use)
	if useEv.decisionTool == "" {
		return ""
	}
	extractToolResultHighlight(&resEv, result)
	if isOwnerAnsweredDecisionResult(useEv, resEv) {
		return useEv.decisionTool
	}
	return ""
}

func isOwnerAnsweredDecisionResult(use, res highlightEvent) bool {
	if res.isDecisionUnanswered {
		return false
	}
	if use.decisionTool == "ask_user" && !res.isDecisionJSON {
		return res.isAskUserOwnerAnswered
	}
	return true
}

func isNonOwnerOrUnansweredDecisionText(lower string) bool {
	for _, needle := range []string{
		"the designated supervisor answered",
		"the assistant answered your questions",
		"answered by the assistant",
		"answered_by_assistant",
		"助手按我的规则先替我答了",             // i18n-ignore: matches agents/answer.md assistant-answered header
		"アシスタントが私のルールに従って先に回答しました", // i18n-ignore: matches agents/answer.md assistant-answered header
		"taken by default",
		"nobody answered by the deadline",
		"answered_by_default",
		"automatic start",
		"for dispatch without asking",
		"withdrawn",
		"expired without",
		"cleared before answer",
		"closed this question without answering",
		"was cancelled",
		"was canceled",
		"did not answer",
		"did not pick an option",
		"nobody answered",
		"分钟内没有人回答",        // i18n-ignore: matches agents/question_timed_out.md (zh-Hans), a question timeout's answer
		"分以内に誰も回答しませんでした", // i18n-ignore: matches agents/question_timed_out.md (ja), a question timeout's answer
		"did not wait for the answer",
		"no longer holds this turn",
		"ended without a supervisor answer",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func isUnansweredDismissReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case proto.DismissedWithdrawn, proto.DismissedCleared, proto.DismissedExpired, proto.DismissedInChat,
		"cancelled", "canceled", "dismissed", "pending", "open", "defaulted", "auto_started":
		return true
	}
	return false
}

func isPersonaMCPTool(canon string) bool {
	return strings.HasPrefix(canon, "mcp__persona__") || strings.HasPrefix(canon, "mcp__persona_")
}

func bareToolName(canon string) string {
	if i := strings.LastIndex(canon, "__"); i >= 0 {
		return canon[i+2:]
	}
	return canon
}

func turnOriginOf(it proto.Item, source *proto.MessageSource, in *proto.Injected, isLoop bool) string {
	if isLoop {
		return proto.OriginScheduledTask
	}
	if source != nil {
		switch source.Kind {
		case proto.SourceSupervision:
			return proto.OriginSupervision
		case proto.SourcePatrol, proto.SourceFollowup, proto.SourceScheduledTask:
			return proto.OriginScheduledTask
		case proto.SourceConversation, proto.SourceSideConversation:
			return proto.OriginConversation
		case proto.SourceExtension:
			return proto.OriginExtension
		case proto.SourceNotice, proto.SourceMeeting:
			return proto.OriginSystem
		}
	}
	if in != nil {
		switch {
		case in.State == "supervise":
			return proto.OriginSupervision
		case in.Kind == "followup":
			return proto.OriginScheduledTask
		case in.Kind == "extension_event":
			return proto.OriginExtension
		case in.Kind == "task_notice", in.Kind == "system":
			return proto.OriginSystem
		}
	}
	if it.From != "" {
		return proto.OriginConversation
	}
	if it.Botmux != nil && (it.Botmux.Kind == proto.BotmuxTrigger || it.Botmux.SenderType == proto.BotmuxSenderBot) {
		return proto.OriginExtension
	}
	return proto.OriginSystem
}

type highlightGroup struct {
	position      proto.UserInputPosition
	start         int
	present       bool
	excluded      bool
	otherExchange bool
	origin        string
}

func classifyHighlightEvents(events []highlightEvent, pendingToolUseIDs, starredItemIDs []string) []proto.UserInputPosition {
	if len(events) == 0 {
		return []proto.UserInputPosition{}
	}
	pendingSet := make(map[string]bool, len(pendingToolUseIDs))
	for _, id := range pendingToolUseIDs {
		if id != "" {
			pendingSet[id] = true
		}
	}
	starredSet := make(map[string]bool, len(starredItemIDs))
	for _, id := range starredItemIDs {
		if id != "" {
			starredSet[id] = true
		}
	}

	byStem := map[string]int{}
	var order []highlightGroup
	for i, ev := range events {
		if !ev.isUserBlock {
			continue
		}
		stem := inputStem(ev.id)
		at, found := byStem[stem]
		if !found {
			at = len(order)
			byStem[stem] = at
			order = append(order, highlightGroup{
				start:    i,
				position: proto.UserInputPosition{ID: ev.id, Seq: ev.seq},
			})
		}
		g := &order[at]
		g.excluded = g.excluded || ev.ignore
		g.otherExchange = g.otherExchange || ev.otherExchange
		g.present = g.present || ev.userPresent
		if g.origin == "" && ev.origin != "" {
			g.origin = ev.origin
		}
	}

	out := make([]proto.UserInputPosition, 0, len(order))
	end := len(events)
	for i := len(order) - 1; i >= 0; i-- {
		g := &order[i]
		genuine := g.present && !g.excluded
		nonUser := g.excluded && g.otherExchange
		if !genuine && !nonUser {
			continue
		}
		turnEnd := end
		for k := g.start + 1; k < end; k++ {
			if events[k].wake {
				turnEnd = k
				break
			}
		}
		turn := events[g.start:turnEnd]
		origin := ""
		if nonUser {
			origin = g.origin
			if origin == "" {
				origin = proto.OriginSystem
			}
		}
		marks, include := evaluateTurnHighlights(turn, origin, pendingSet, starredSet)
		if genuine || include {
			pos := g.position
			if len(marks) > 0 {
				pos.Marks = marks
			}
			if nonUser {
				pos.Origin = origin
			}
			out = append(out, pos)
		}
		end = g.start
	}
	slices.Reverse(out)
	return out
}

func evaluateTurnHighlights(turn []highlightEvent, origin string, pendingSet, starredSet map[string]bool) (marks []string, includeNonUser bool) {
	uses := make(map[string]highlightEvent)
	results := make(map[string]highlightEvent)
	for _, ev := range turn {
		if ev.kind == proto.KindToolUse && ev.toolUseID != "" {
			uses[ev.toolUseID] = ev
		} else if ev.kind == proto.KindToolResult && ev.toolUseID != "" {
			results[ev.toolUseID] = ev
		}
	}

	var (
		hasNeedsYou  bool
		hasStarred   bool
		hasDecision  bool
		promoted     bool
		silentFinish bool
	)

	for _, ev := range turn {
		if len(starredSet) > 0 && starredSet[ev.id] {
			hasStarred = true
		}
		if ev.kind == proto.KindToolUse && ev.toolUseID != "" && pendingSet[ev.toolUseID] {
			hasNeedsYou = true
		}
		if ev.supervisionUser || ev.isSupervisionUserLevel {
			promoted = true
		}
	}

	for id, use := range uses {
		res, hasRes := results[id]
		if !hasRes || res.isError {
			continue
		}
		if use.decisionTool != "" && isOwnerAnsweredDecisionResult(use, res) {
			hasDecision = true
		}
		switch use.supervisionTool {
		case "notify_user", "ask_user", "urgent_call":
			promoted = true
		case "supervision_finish":
			switch res.supervisionFinishVis {
			case "user":
				promoted = true
			case "silent":
				silentFinish = true
			}
		case "task_review":
			internalAccepted := use.taskReviewVerdict == "accepted" && !use.taskReviewUserCheck && res.taskReviewBackground
			if !internalAccepted && (use.taskReviewVerdict == "accepted" || use.taskReviewVerdict == "needs_user") {
				promoted = true
			}
		}
	}

	var raw []string
	if hasNeedsYou {
		raw = append(raw, proto.MarkNeedsYou)
	}
	if hasStarred {
		raw = append(raw, proto.MarkStarred)
	}
	if hasDecision {
		raw = append(raw, proto.MarkDecision)
	}
	marks = proto.MergeHighlightMarks(nil, raw...)

	if origin == "" {
		return marks, true
	}
	// Non-user turn visibility gate: exclude silently folded supervision rounds and turns with no highlight marks.
	completedSilent := len(turn) > 0 && turn[0].isSupervisionSource && !promoted && silentFinish
	if completedSilent || len(marks) == 0 {
		return nil, false
	}
	if origin == proto.OriginSupervision {
		includeNonUser = promoted || hasNeedsYou || hasStarred
		if !includeNonUser {
			return nil, false
		}
		return marks, true
	}
	includeNonUser = hasNeedsYou || hasStarred || hasDecision
	if !includeNonUser {
		return nil, false
	}
	return marks, true
}

// CompactHighlightIndex accumulates compact highlight events from disjoint, time-ordered
// pages in either chronological or reverse-chronological order (such as backward before_seq
// pagination on legacy runtimes). It discards message bodies, images, and tool outputs
// immediately upon Add and classifies turns with the exact same rules as
// UserInputPositionsWithHighlights.
type CompactHighlightIndex struct {
	pendingIDs        []string
	starredIDs        []string
	pendingSet        map[string]bool
	starredSet        map[string]bool
	events            []highlightEvent
	pruned            map[int]bool
	relevantToolUses  map[string]bool
	irrelevantToolUse map[string]bool
	orphanResults     map[string][]int
}

// NewCompactHighlightIndex initializes a streaming highlight accumulator for meta_only=1&highlights=1.
func NewCompactHighlightIndex(pendingToolUseIDs, starredItemIDs []string) *CompactHighlightIndex {
	c := &CompactHighlightIndex{
		pendingIDs:        slices.Clone(pendingToolUseIDs),
		starredIDs:        slices.Clone(starredItemIDs),
		relevantToolUses:  make(map[string]bool),
		irrelevantToolUse: make(map[string]bool),
	}
	if len(pendingToolUseIDs) > 0 {
		c.pendingSet = make(map[string]bool, len(pendingToolUseIDs))
		for _, id := range pendingToolUseIDs {
			if id != "" {
				c.pendingSet[id] = true
			}
		}
	}
	if len(starredItemIDs) > 0 {
		c.starredSet = make(map[string]bool, len(starredItemIDs))
		for _, id := range starredItemIDs {
			if id != "" {
				c.starredSet[id] = true
			}
		}
	}
	return c
}

func (c *CompactHighlightIndex) pruneIndex(idx int) {
	ev := c.events[idx]
	starred := len(c.starredSet) > 0 && c.starredSet[ev.id]
	if starred || ev.wake || ev.supervisionUser || ev.isSupervisionUserLevel {
		c.events[idx] = highlightEvent{
			id:                     ev.id,
			seq:                    ev.seq,
			wake:                   ev.wake,
			supervisionUser:        ev.supervisionUser,
			isSupervisionUserLevel: ev.isSupervisionUserLevel,
		}
		return
	}
	c.events[idx] = highlightEvent{}
	if c.pruned == nil {
		c.pruned = make(map[int]bool)
	}
	c.pruned[idx] = true
}

func isRelevantHighlightTool(ev highlightEvent) bool {
	return ev.decisionTool != "" || slices.Contains(supervisionTools, ev.supervisionTool)
}

// Add ingests one page of items (in ascending Seq order) and immediately extracts compact
// highlight events without retaining item bodies or tool outputs.
func (c *CompactHighlightIndex) Add(items []proto.Item) {
	if len(items) == 0 {
		return
	}
	if c.relevantToolUses == nil {
		c.relevantToolUses = make(map[string]bool)
	}
	if c.irrelevantToolUse == nil {
		c.irrelevantToolUse = make(map[string]bool)
	}
	for _, it := range items {
		if it.Kind != proto.KindToolUse || it.ToolUseID == "" {
			continue
		}
		var useEv highlightEvent
		extractToolUseHighlight(&useEv, it)
		if isRelevantHighlightTool(useEv) {
			c.relevantToolUses[it.ToolUseID] = true
			delete(c.irrelevantToolUse, it.ToolUseID)
			delete(c.orphanResults, it.ToolUseID)
		} else if !c.relevantToolUses[it.ToolUseID] {
			c.irrelevantToolUse[it.ToolUseID] = true
			if idxs, ok := c.orphanResults[it.ToolUseID]; ok {
				for _, idx := range idxs {
					c.pruneIndex(idx)
				}
				delete(c.orphanResults, it.ToolUseID)
			}
		}
	}

	for _, it := range items {
		starred := len(c.starredSet) > 0 && c.starredSet[it.ID]
		// Skip parsing text for tool results whose tool_use is already known irrelevant.
		if it.Kind == proto.KindToolResult && it.ToolUseID != "" && c.irrelevantToolUse[it.ToolUseID] {
			supUser := it.SupervisionUser || (it.Fold != nil && it.Fold.SupervisionUser)
			supUserLevel := it.Injected != nil && it.Injected.State == "supervise" && it.Injected.Level == "user"
			if starred || it.Wake || supUser || supUserLevel {
				c.events = append(c.events, highlightEvent{
					id:                     it.ID,
					seq:                    it.Seq,
					wake:                   it.Wake,
					supervisionUser:        supUser,
					isSupervisionUserLevel: supUserLevel,
				})
			}
			continue
		}
		ev := extractHighlightEvent(it)
		promoted := ev.supervisionUser || ev.isSupervisionUserLevel
		if ev.isUserBlock {
			c.events = append(c.events, ev)
			continue
		}
		switch ev.kind {
		case proto.KindToolUse:
			pending := ev.toolUseID != "" && len(c.pendingSet) > 0 && c.pendingSet[ev.toolUseID]
			if isRelevantHighlightTool(ev) || pending {
				c.events = append(c.events, ev)
			} else if starred || ev.wake || promoted {
				c.events = append(c.events, highlightEvent{
					id:                     ev.id,
					seq:                    ev.seq,
					wake:                   ev.wake,
					supervisionUser:        ev.supervisionUser,
					isSupervisionUserLevel: ev.isSupervisionUserLevel,
				})
			}
		case proto.KindToolResult:
			if ev.toolUseID != "" && !c.irrelevantToolUse[ev.toolUseID] {
				idx := len(c.events)
				c.events = append(c.events, ev)
				if !c.relevantToolUses[ev.toolUseID] {
					if c.orphanResults == nil {
						c.orphanResults = make(map[string][]int)
					}
					c.orphanResults[ev.toolUseID] = append(c.orphanResults[ev.toolUseID], idx)
				}
			} else if starred || ev.wake || promoted {
				c.events = append(c.events, highlightEvent{
					id:                     ev.id,
					seq:                    ev.seq,
					wake:                   ev.wake,
					supervisionUser:        ev.supervisionUser,
					isSupervisionUserLevel: ev.isSupervisionUserLevel,
				})
			}
		default:
			if starred || ev.wake || promoted {
				c.events = append(c.events, highlightEvent{
					id:                     ev.id,
					seq:                    ev.seq,
					wake:                   ev.wake,
					supervisionUser:        ev.supervisionUser,
					isSupervisionUserLevel: ev.isSupervisionUserLevel,
				})
			}
		}
	}
}

// EventCount returns the number of currently retained compact highlight events (excluding pruned tombstones).
func (c *CompactHighlightIndex) EventCount() int {
	return len(c.events) - len(c.pruned)
}

// Index finalizes any unresolved orphan tool results, orders all retained events stably by Seq,
// and computes the exact UserInputIndex with deterministic highlight marks.
func (c *CompactHighlightIndex) Index(history string) proto.UserInputIndex {
	for id, idxs := range c.orphanResults {
		for _, idx := range idxs {
			c.pruneIndex(idx)
		}
		delete(c.orphanResults, id)
	}
	events := make([]highlightEvent, 0, len(c.events)-len(c.pruned))
	for i, ev := range c.events {
		if !c.pruned[i] {
			events = append(events, ev)
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].seq < events[j].seq })
	positions := classifyHighlightEvents(events, c.pendingIDs, c.starredIDs)
	if positions == nil {
		positions = []proto.UserInputPosition{}
	}
	return proto.UserInputIndex{Total: len(positions), Inputs: positions, History: history}
}
