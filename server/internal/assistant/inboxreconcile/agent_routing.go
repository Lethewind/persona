package inboxreconcile

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	maxAgentTierRunes    = 64
	dayLayout            = "2006-01-02"
	defaultInboxResumeBy = "Follow-up instruction confirmed in Inbox"
)

// ValidateAgentSuggestion validates agent-specific suggestion fields (session, tier, model, readonly)
// against kind. Only kind "agent" may set tier, model, or readonly, and continuing an existing
// session cannot carry new-Agent launch parameters (preventing false readonly/model claims).
func ValidateAgentSuggestion(kind, session, tier, model string, readonly bool) (normTier, normModel string, err error) {
	normTier = strings.TrimSpace(tier)
	normModel = strings.TrimSpace(model)
	session = strings.TrimSpace(session)
	hasRouting := normTier != "" || normModel != "" || readonly

	if kind != "agent" {
		if hasRouting {
			return "", "", errors.New("tier, model, and readonly go with kind agent only")
		}
		return "", "", nil
	}
	if session != "" {
		if hasRouting {
			return "", "", errors.New("tier, model, and readonly apply only when starting a new Agent: omit session to start a new Agent with those settings, or omit them to continue the existing Agent")
		}
		return "", "", nil
	}
	if normTier != "" {
		if utf8.RuneCountInString(normTier) > maxAgentTierRunes || hasControlOrWhitespace(normTier) {
			return "", "", fmt.Errorf("tier %q must be a single preset name without whitespace or control characters (at most %d characters)", normTier, maxAgentTierRunes)
		}
	}
	if normModel != "" && !proto.ValidModelID(normModel) {
		return "", "", fmt.Errorf("model %q is not a valid model identifier", normModel)
	}
	return normTier, normModel, nil
}

// CheckSuggestCore validates core inbox_suggest fields (kind, text, outcome, session, machine, due, changes,
// mentions, reported, tier, model, readonly) and returns normalized values.
func CheckSuggestCore(kind, text, outcome, machine, session, item, due, recap, tier, model string,
	handback, readonly, hasFollow, hasTaskLink, hasChanges, hasMentions bool,
	hasReported bool, reportedText, reportedBy string, validateTaskLink func() error, placeholder func(string) string) (
	normKind, normText, normOutcome, normMachine, normSession, normDue, normTier, normModel, normRepText, normRepBy string, err error) {
	normKind, normText, normOutcome = strings.TrimSpace(kind), strings.TrimSpace(text), strings.TrimSpace(outcome)
	normMachine, normSession, normDue = strings.TrimSpace(machine), strings.TrimSpace(session), strings.TrimSpace(due)
	normTier, normModel, err = ValidateAgentSuggestion(normKind, normSession, tier, model, readonly)
	if err != nil {
		return
	}
	if normKind != "" && hasFollow {
		err = errors.New("give either kind (reply, agent, handoff, conclusion or todo) or follow, not both: follow says this turn only waits on the other side")
		return
	}
	if hasReported {
		normRepText = textfmt.Clip(textfmt.OneLine(strings.TrimSpace(reportedText)), 120)
		normRepBy = strings.TrimSpace(reportedBy)
		if normRepText == "" {
			err = errors.New("reported.text is required: say one thing that was actually done")
			return
		}
		switch normRepBy {
		case "":
			normRepBy = "assistant"
		case "agent", "assistant":
		default:
			err = fmt.Errorf("reported.by %q: one of agent, assistant", normRepBy)
			return
		}
	}
	if hasTaskLink && validateTaskLink != nil {
		if err = validateTaskLink(); err != nil {
			return
		}
	}
	switch normKind {
	case "":
		if strings.TrimSpace(recap) == "" && !hasReported && !hasTaskLink && !hasFollow {
			err = errors.New("give kind (reply, agent, handoff, conclusion or todo) with text, at least recap, a reported step, follow, or task_link")
			return
		}
		if normSession != "" {
			err = errors.New("session goes with kind handoff or agent only")
			return
		}
		return
	case "reply", "agent", "handoff", "conclusion", "todo":
	default:
		err = fmt.Errorf("kind %q: one of reply, agent, handoff, conclusion, todo", normKind)
		return
	}
	if normText == "" {
		err = errors.New("text is required")
		return
	}
	if normKind == "reply" && !handback && placeholder != nil {
		if p := placeholder(normText); p != "" {
			err = fmt.Errorf("the reply leaves %s to fill in, and it goes out as it is: leave out what you could not find (say so in note) and submit again", p)
			return
		}
	}
	if normKind == "handoff" {
		if strings.TrimSpace(item) != "" {
			err = errors.New("a handoff is suggested by the conversation that processes the item, not one it was handed to")
			return
		}
		if normMachine == "" || normSession == "" {
			err = errors.New("handoff requires both machine and session: choose an eligible conversation listed in the prompt, or fall back to reply/agent")
			return
		}
	} else if normKind != "agent" && normSession != "" {
		err = errors.New("session goes with kind handoff or agent only")
		return
	}
	if normKind == "todo" {
		if err = CheckSuggestedDue(normDue); err != nil {
			return
		}
	} else if normDue != "" {
		err = errors.New("due goes with a to-do only")
		return
	}
	if normKind != "reply" && hasChanges {
		err = errors.New("changes go with a reply only")
		return
	}
	if normKind != "reply" && hasMentions {
		err = errors.New("mentions go with a reply only")
		return
	}
	if normKind == "conclusion" {
		switch normOutcome {
		case "":
			normOutcome = "fyi"
		case "fyi", "done":
		default:
			err = fmt.Errorf("outcome %q: fyi or done", normOutcome)
			return
		}
	}
	if normKind == "reply" && normText != "" {
		observeSuggestDraftLive(normKind, normText)
	}
	return
}

// CheckSuggestedDue validates a to-do suggestion's optional due string (YYYY-MM-DD or RFC 3339).
func CheckSuggestedDue(due string) error {
	if due == "" {
		return nil
	}
	if _, err := time.Parse(dayLayout, due); err == nil {
		return nil
	}
	if _, err := time.Parse(time.RFC3339, due); err == nil {
		return nil
	}
	return errors.New("due is a day (2006-01-02, all day) or a moment (RFC 3339 with its offset), or leave it out")
}

// PlanOfDue converts a validated suggestion due string into a db.TodoEdit due update.
func PlanOfDue(due string) db.TodoEdit {
	var e db.TodoEdit
	if due == "" {
		return e
	}
	e.SetDue = true
	if d, err := time.Parse(dayLayout, due); err == nil {
		e.DueDate = &d
	} else if at, err := time.Parse(time.RFC3339, due); err == nil {
		u := at.UTC()
		e.DueAt = &u
	}
	return e
}

// ChainAgentTarget identifies an Agent session previously linked on an Inbox item's ChainAgent history.
type ChainAgentTarget struct {
	machineID string
	sessionID string
	title     string
}

// NewChainAgentTarget constructs a ChainAgentTarget with trimmed fields.
func NewChainAgentTarget(machineID, sessionID, title string) ChainAgentTarget {
	return ChainAgentTarget{
		machineID: strings.TrimSpace(machineID),
		sessionID: strings.TrimSpace(sessionID),
		title:     strings.TrimSpace(title),
	}
}

func (t ChainAgentTarget) MachineID() string { return t.machineID }
func (t ChainAgentTarget) SessionID() string { return t.sessionID }
func (t ChainAgentTarget) Title() string     { return t.title }

// CollectChainAgents extracts distinct linked Agent sessions from an Inbox item's chain in chronological
// order (retaining the newest non-empty title per (machine, session)).
func CollectChainAgents[T any](chain []T, extract func(T) (machine, session, text string, ok bool)) []ChainAgentTarget {
	var out []ChainAgentTarget
	idx := map[[2]string]int{}
	for _, e := range chain {
		m, s, text, ok := extract(e)
		m, s = strings.TrimSpace(m), strings.TrimSpace(s)
		if !ok || m == "" || s == "" {
			continue
		}
		title := ExtractAgentTitle(text, "")
		key := [2]string{m, s}
		if pos, seen := idx[key]; seen {
			if title != "" {
				out[pos].title = title
			}
			continue
		}
		idx[key] = len(out)
		out = append(out, ChainAgentTarget{machineID: m, sessionID: s, title: title})
	}
	return out
}

// ExtractAgentTitle returns the preferred display title for a linked Agent session: liveTitle when
// available, otherwise the prompt/title portion stripped from a chain entry's localized prefix.
func ExtractAgentTitle(chainText, liveTitle string) string {
	if t := strings.TrimSpace(liveTitle); t != "" {
		return clipRunes(oneLineText(t), 40)
	}
	s := strings.TrimSpace(chainText)
	if s == "" {
		return ""
	}
	for _, prefix := range []string{
		"Started a sub-session:",
		"Sent follow-up to existing Agent:",
		"开了子会话：",              // i18n-ignore: stored localized chain prefix matched when extracting title
		"已向原 Agent 发送后续指令：",   // i18n-ignore: stored localized chain prefix matched when extracting title
		"サブセッションを開始：",         // i18n-ignore: stored localized chain prefix matched when extracting title
		"既存の Agent に続行指示を送信：", // i18n-ignore: stored localized chain prefix matched when extracting title
	} {
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			s = strings.TrimSpace(rest)
			break
		}
	}
	for _, quoted := range [][2]string{
		{"Handed to Agent “", "”"},
		{"交给了 Agent「", "」"},   // i18n-ignore: stored localized chain wrapper matched when extracting title
		{"Agent「", "」に渡しました"}, // i18n-ignore: stored localized chain wrapper matched when extracting title
	} {
		if rest, ok := strings.CutPrefix(s, quoted[0]); ok {
			if inner, ok := strings.CutSuffix(rest, quoted[1]); ok {
				s = strings.TrimSpace(inner)
				break
			}
		}
	}
	return clipRunes(oneLineText(s), 40)
}

func oneLineText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// MatchChainAgent enforces that (rawMachine, rawSession) belongs to this Inbox item's own ChainAgent history.
// When rawMachine is empty, an unambiguous session match in candidates resolves its machine automatically.
func MatchChainAgent(candidates []ChainAgentTarget, rawMachine, resolvedMachine, rawSession string, sameMachine func(a, b string) bool) (ChainAgentTarget, error) {
	rawMachine = strings.TrimSpace(rawMachine)
	resolvedMachine = strings.TrimSpace(resolvedMachine)
	rawSession = strings.TrimSpace(rawSession)
	if rawSession == "" {
		return ChainAgentTarget{}, errors.New("session is required to continue an existing Agent")
	}
	if len(candidates) == 0 {
		return ChainAgentTarget{}, errors.New("this inbox item has no linked Agent to continue: omit session to start a new Agent")
	}
	if rawMachine != "" {
		if resolvedMachine == "" {
			return ChainAgentTarget{}, fmt.Errorf("machine %q is not known on this manager: choose an Agent already linked to this inbox item, or omit session to start a new Agent", rawMachine)
		}
		for i := len(candidates) - 1; i >= 0; i-- {
			c := candidates[i]
			if c.sessionID == rawSession && (c.machineID == resolvedMachine || (sameMachine != nil && sameMachine(c.machineID, resolvedMachine))) {
				return c, nil
			}
		}
		return ChainAgentTarget{}, fmt.Errorf("session %s on %s is not an Agent linked to this inbox item: only an Agent from this item's handling chain may be continued, or omit session to start a new Agent", rawSession, resolvedMachine)
	}
	var matched ChainAgentTarget
	matches := 0
	for _, c := range candidates {
		if c.sessionID != rawSession {
			continue
		}
		if matches == 0 {
			matched = c
			matches = 1
			continue
		}
		if matched.machineID != c.machineID && (sameMachine == nil || !sameMachine(matched.machineID, c.machineID)) {
			matches++
		}
	}
	if matches == 1 {
		return matched, nil
	}
	if matches > 1 {
		return ChainAgentTarget{}, fmt.Errorf("session %s matches linked Agents on multiple machines: pass machine as well, or omit session to start a new Agent", rawSession)
	}
	return ChainAgentTarget{}, fmt.Errorf("session %s is not an Agent linked to this inbox item: only an Agent from this item's handling chain may be continued, or omit session to start a new Agent", rawSession)
}

// CheckReusableAgentSession validates that a linked ChainAgent session is still alive or resumable
// and safe to receive follow-up instructions via agent_send.
func CheckReusableAgentSession(machine, session string, deleted, found, reachable bool, sess proto.Session, selfSid string, stopped bool) error {
	if session == "" {
		return errors.New("session is required to continue an existing Agent")
	}
	if selfSid != "" && session == selfSid {
		return errors.New("cannot target the item's own processing conversation as a coding Agent: omit session to start a new Agent")
	}
	if deleted {
		return fmt.Errorf("Agent session %s on %s has been deleted: omit session to start a new Agent instead", session, machine)
	}
	if !reachable {
		return fmt.Errorf("machine %s is currently unreachable so Agent session %s cannot be continued: retry later or omit session to start a new Agent on an online machine", machine, session)
	}
	if !found || sess.IsDeleted() {
		return fmt.Errorf("Agent session %s on %s no longer exists: omit session to start a new Agent instead", session, machine)
	}
	if sess.Assistant {
		return fmt.Errorf("session %s on %s is an assistant conversation, not a coding Agent: use kind handoff or omit session to start a new Agent", session, machine)
	}
	if sess.HiddenByDirectory() {
		return fmt.Errorf("Agent session %s on %s is hidden by directory settings and cannot be continued: omit session to start a new Agent", session, machine)
	}
	if sess.SourceKind != "" && (sess.Capabilities == nil || !sess.Capabilities.Send) && !stopped {
		return fmt.Errorf("Agent session %s on %s is read-only and cannot accept follow-up instructions: omit session to start a new Agent", session, machine)
	}
	if stopped {
		cause := proto.StopUnknown
		if sess.Capabilities != nil {
			cause = sess.Capabilities.StopCause
		}
		if (sess.Capabilities == nil && !sess.Archived) || (sess.Archived && !cause.AllowsSupervisorResume()) || !cause.SupervisorMayResume() {
			return fmt.Errorf("Agent session %s on %s is stopped (%s) and cannot be resumed automatically: omit session to start a new Agent instead", session, machine, cmp.Or(string(cause), "unknown"))
		}
	}
	return nil
}

// BuildAgentStartArgs encodes the controlled JSON arguments passed to agent_start when confirming
// a new-Agent Inbox suggestion. It never emits permission_mode; readonly maps strictly to capability="readonly".
func BuildAgentStartArgs(machine, cwd, prompt, tier, model string, readonly bool) json.RawMessage {
	payload := map[string]any{
		"machine": machine,
		"cwd":     cwd,
		"prompt":  prompt,
	}
	if t := strings.TrimSpace(tier); t != "" {
		payload["tier"] = t
	}
	if m := strings.TrimSpace(model); m != "" {
		payload["model"] = m
	}
	if readonly {
		payload["capability"] = "readonly"
	}
	raw, _ := json.Marshal(payload)
	return raw
}

// BuildAgentSendArgs encodes the JSON arguments passed to agent_send when continuing an existing
// linked Agent from an Inbox suggestion. Resume is always enabled so a stopped resumable Agent
// recovers seamlessly while a running Agent ignores resume.
func BuildAgentSendArgs(machine, sessionID, text, resumeWhy string) json.RawMessage {
	payload := map[string]any{
		"machine":    machine,
		"session_id": sessionID,
		"text":       text,
		"resume":     true,
		"resume_why": cmp.Or(strings.TrimSpace(resumeWhy), defaultInboxResumeBy),
	}
	raw, _ := json.Marshal(payload)
	return raw
}

// ResolveAgentConfirmOverrides applies optional owner overrides from POST /api/v1/inbox/{id}/suggestion
// when confirming a kind="agent" suggestion.
func ResolveAgentConfirmOverrides(hasSession, suggestedReadonly bool, startNewOverride, readonlyOverride *bool) (continueSession, effectiveReadonly bool) {
	continueSession = hasSession && !(startNewOverride != nil && *startNewOverride)
	if continueSession {
		return true, false
	}
	effectiveReadonly = suggestedReadonly
	if readonlyOverride != nil {
		effectiveReadonly = *readonlyOverride
	}
	return false, effectiveReadonly
}

// MaxTurnFloor returns the later non-zero UTC timestamp between preSendUpdatedAt and priorStopTurnAt,
// used as a continued ChainAgent entry's TurnAt floor so premature sweeps never misfire a prior round's stop.
func MaxTurnFloor(preSendUpdatedAt time.Time, priorStopTurnAt *time.Time) *time.Time {
	var best time.Time
	if !preSendUpdatedAt.IsZero() {
		best = preSendUpdatedAt.UTC()
	}
	if priorStopTurnAt != nil && !priorStopTurnAt.IsZero() {
		t := priorStopTurnAt.UTC()
		if best.IsZero() || t.After(best) {
			best = t
		}
	}
	if best.IsZero() {
		return nil
	}
	return &best
}

// ResolveReusableAgentTarget matches a ChainAgent reuse target, verifies it is live and sendable,
// and returns the resolved target plus its display title.
func ResolveReusableAgentTarget(
	chain []ChainAgentTarget, rawMachine, rawSession, selfSid string,
	resolveMachine func(string) string,
	sameMachine func(string, string) bool,
	isDeleted func(string, string) bool,
	getSession func(string, string) (proto.Session, bool, bool),
	isStopped func(proto.Session) bool,
	ownTitle func(proto.Session) string,
) (ChainAgentTarget, string, error) {
	resolvedMachine := ""
	if rawMachine != "" {
		resolvedMachine = resolveMachine(rawMachine)
	}
	target, err := MatchChainAgent(chain, rawMachine, resolvedMachine, rawSession, sameMachine)
	if err != nil {
		return ChainAgentTarget{}, "", err
	}
	deleted := isDeleted(target.MachineID(), target.SessionID())
	var sess proto.Session
	var found, reachable bool
	if !deleted {
		sess, found, reachable = getSession(target.MachineID(), target.SessionID())
	}
	if err := CheckReusableAgentSession(target.MachineID(), target.SessionID(), deleted, found, reachable, sess, selfSid, isStopped(sess)); err != nil {
		return ChainAgentTarget{}, "", err
	}
	return target, ExtractAgentTitle(target.Title(), ownTitle(sess)), nil
}

// PrepareAgentContinueDispatch re-verifies same-item ownership, deletion ledger, and live session
// availability before building the agent_send payload and TurnAt floor for a confirmed continuation.
func PrepareAgentContinueDispatch(
	machine, session, text string,
	linked, deleted, found, reachable bool,
	sess proto.Session, priorStopTurnAt *time.Time,
) (*time.Time, json.RawMessage, error) {
	if !linked {
		return nil, nil, &rpc.Error{Code: "agent_target_unavailable",
			Message: "this inbox item no longer links that Agent session", Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
	}
	if deleted {
		return nil, nil, db.ErrConversationDeleted
	}
	if reachable && (!found || sess.IsDeleted()) {
		return nil, nil, &rpc.Error{Code: "agent_target_unavailable",
			Message: fmt.Sprintf("Agent session %s on %s is no longer available", session, machine), Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
	}
	return MaxTurnFloor(sess.UpdatedAt, priorStopTurnAt), BuildAgentSendArgs(machine, session, text, ""), nil
}

// AgentConfirmFailKey returns the localized chain failure key for a failed Agent start or continuation.
func AgentConfirmFailKey(continued bool) string {
	if continued {
		return "assistant-inbox_chain.failed_agent_continue"
	}
	return "assistant-inbox_chain.failed_agent"
}

// SuggestionChainText formats the localized handling-chain entry for a newly saved non-conclusion suggestion.
func SuggestionChainText(l i18n.Lang, kind string, handback, handoffMain bool, handoffTitle, agentSessionID, agentTargetTitle string) string {
	switch {
	case handback:
		return i18n.T(l, "assistant-inbox_chain.suggested_handback")
	case kind == "handoff":
		if handoffMain {
			return i18n.T(l, "assistant-inbox_chain.suggested_handoff_main")
		}
		if title := textfmt.Clip(textfmt.OneLine(handoffTitle), 40); title != "" {
			return i18n.T(l, "assistant-inbox_chain.suggested_handoff", i18n.Args{"title": title})
		}
		return i18n.T(l, "assistant-inbox_chain.suggested_handoff_generic")
	case kind == "agent":
		if agentSessionID != "" {
			if title := textfmt.Clip(textfmt.OneLine(agentTargetTitle), 40); title != "" {
				return i18n.T(l, "assistant-inbox_chain.suggested_agent_continue_named", i18n.Args{"title": title})
			}
			return i18n.T(l, "assistant-inbox_chain.suggested_agent_continue")
		}
		return i18n.T(l, "assistant-inbox_chain.suggested_agent")
	case kind == "todo":
		return i18n.T(l, "assistant-inbox_chain.suggested_todo")
	default:
		return i18n.T(l, "assistant-inbox_chain.suggested_reply")
	}
}

// TodoFromItem computes the clipped title and notes for a to-do created from an Inbox item.
func TodoFromItem(title, itemTitle, summary, preview, openURL string, titleMax int) (string, string) {
	title = cmp.Or(strings.TrimSpace(title), strings.TrimSpace(itemTitle))
	notes := cmp.Or(strings.TrimSpace(summary), strings.TrimSpace(preview))
	if openURL != "" {
		notes += "\n\n" + openURL
	}
	if r := []rune(title); len(r) > titleMax {
		title = string(r[:titleMax])
	}
	return title, notes
}

// ListedHandoffs returns a listed copy of hand-offs with internal op/suggestion metadata cleared.
func ListedHandoffs(hs []assistantwire.InboxHandoff) []assistantwire.InboxHandoff {
	if len(hs) == 0 {
		return nil
	}
	out := slices.Clone(hs)
	for i := range out {
		out[i].Op = ""
		out[i].PendingSuggestion, out[i].SourceOf = false, ""
	}
	return out
}

// HandoffTo returns the latest hand-off matching session sid, or nil.
func HandoffTo(hs []assistantwire.InboxHandoff, sid string) *assistantwire.InboxHandoff {
	for i := len(hs) - 1; i >= 0 && sid != ""; i-- {
		if hs[i].SessionID == sid {
			return &hs[i]
		}
	}
	return nil
}

// HandoffByOp returns the hand-off created by request op, or nil.
func HandoffByOp(hs []assistantwire.InboxHandoff, op string) *assistantwire.InboxHandoff {
	for i := range hs {
		if hs[i].Op == op {
			return &hs[i]
		}
	}
	return nil
}

// ConfirmedChainText returns the localized chain label for a confirmed suggestion.
func ConfirmedChainText(l i18n.Lang, edited bool) string {
	if edited {
		return i18n.T(l, "assistant-inbox_chain.confirmed_edited")
	}
	return i18n.T(l, "assistant-inbox_chain.confirmed")
}

// RememberRejectedDraft updates the latest rejected draft and deduplicated history list.
func RememberRejectedDraft(latest string, history []string, text string) (string, []string) {
	if text == "" {
		return latest, history
	}
	if !slices.Contains(history, text) {
		history = append(history, text)
	}
	return text, history
}

// MainHandoffTarget returns the main conversation SessionRef when both machine and main session ID are present.
func MainHandoffTarget(machine, mainID string) assistantwire.SessionRef {
	if mainID == "" || machine == "" {
		return assistantwire.SessionRef{}
	}
	return assistantwire.SessionRef{MachineID: machine, SessionID: mainID}
}

// ReusePendingTarget resolves an existing target conversation when a hand-off request asks to reuse pending work
// for the current reply target source.
func ReusePendingTarget(hasSuggest bool, suggestSource, currentSource string, suggestConv *assistantwire.SessionRef,
	hasAgent bool, agentMachine, agentSession string, handoffs []assistantwire.InboxHandoff) (assistantwire.SessionRef, bool) {
	if hasSuggest && suggestSource == currentSource {
		if suggestConv != nil {
			return *suggestConv, true
		}
		if hasAgent {
			return assistantwire.SessionRef{MachineID: agentMachine, SessionID: agentSession}, true
		}
		return assistantwire.SessionRef{}, true
	}
	for i := len(handoffs) - 1; i >= 0; i-- {
		h := handoffs[i]
		if h.PendingSuggestion && h.SourceOf == currentSource {
			return assistantwire.SessionRef{MachineID: h.MachineID, SessionID: h.SessionID}, true
		}
	}
	return assistantwire.SessionRef{}, false
}

// AppendHandoff appends h and retains at most maxLen most recent hand-offs.
func AppendHandoff(hs []assistantwire.InboxHandoff, h assistantwire.InboxHandoff, maxLen int) []assistantwire.InboxHandoff {
	hs = append(hs, h)
	if len(hs) > maxLen {
		return slices.Clone(hs[len(hs)-maxLen:])
	}
	return hs
}

// ResolveHandedItem checks whether conversation sid can write back to inbox item id via its own processing session
// or a recorded hand-off, returning the hand-off SessionRef (nil for own agent) or a refusal message.
func ResolveHandedItem(id string, exists, open, isOwnAgent bool, handoff *assistantwire.InboxHandoff) (*assistantwire.SessionRef, string) {
	switch {
	case !exists:
		return nil, fmt.Sprintf("there is no inbox item %q (it may have been cleaned up): answer in the chat instead", id)
	case isOwnAgent:
		return nil, ""
	case handoff == nil:
		return nil, fmt.Sprintf("inbox item %q was not handed to this conversation: only a conversation it was handed to can write back to it", id)
	case !open:
		return nil, fmt.Sprintf("the user already filed inbox item %q, so nothing was changed: answer in the chat instead", id)
	default:
		return &assistantwire.SessionRef{MachineID: handoff.MachineID, SessionID: handoff.SessionID}, ""
	}
}

// AgentConfirmText returns the localized chain label for a started or continued Agent confirmation.
func AgentConfirmText(l i18n.Lang, continued bool, text string) string {
	key := "assistant-inbox_chain.agent"
	if continued {
		key = "assistant-inbox_chain.agent_continued"
	}
	return i18n.T(l, key, i18n.Args{"title": textfmt.Clip(textfmt.OneLine(text), 40)})
}

// IsDuplicateReported reports whether the latest reported chain entry already carries text.
func IsDuplicateReported[T any](chain []T, extract func(T) (isReported bool, detail string), text string) bool {
	for i := len(chain) - 1; i >= 0; i-- {
		if ok, detail := extract(chain[i]); ok {
			return detail == text
		}
	}
	return false
}

// LatestTurnAt returns a copy of the latest non-nil TurnAt among chain entries matching match.
func LatestTurnAt[T any](chain []T, match func(T) (*time.Time, bool)) *time.Time {
	for i := len(chain) - 1; i >= 0; i-- {
		if t, ok := match(chain[i]); ok && t != nil {
			cp := *t
			return &cp
		}
	}
	return nil
}

// ValidateSuggestionAction validates the action/text fields on POST /api/v1/inbox/{id}/suggestion,
// returning an i18n error key when invalid or "" when valid.
func ValidateSuggestionAction(action string, text *string) string {
	switch action {
	case "confirm", "reject":
		return ""
	case "instruct":
		if text == nil || strings.TrimSpace(*text) == "" {
			return "inbox-errors.text_required"
		}
		return ""
	default:
		return "inbox-errors.suggestion_action"
	}
}

// NormalizeSuggestionSendErr maps well-known local sentinel errors into structured rpc.Error values
// for suggestion send error rendering.
func NormalizeSuggestionSendErr(err, errDeleted, errNoDevice error) error {
	switch {
	case errors.Is(err, errDeleted):
		return &rpc.Error{Code: "conversation_deleted", Message: err.Error(), Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
	case errors.Is(err, errNoDevice):
		return &rpc.Error{Code: assistantwire.CodeNoDevice, Message: err.Error(), Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}
	default:
		return err
	}
}

// MergeSortedFailed merges failed map keys into existing without duplicates and sorts the result.
func MergeSortedFailed(existing []string, failed map[string]bool) []string {
	for id := range failed {
		if !slices.Contains(existing, id) {
			existing = append(existing, id)
		}
	}
	slices.Sort(existing)
	return existing
}

// SelectNewestLiveOrigins chooses the newest non-deleted session reference per origin ref.
func SelectNewestLiveOrigins[C any, R any](
	cands []C,
	refOf func(C) string,
	atOf func(C) time.Time,
	deleted func(C) bool,
	build func(C) R,
) map[string]R {
	out, at := map[string]R{}, map[string]time.Time{}
	for _, c := range cands {
		if deleted(c) {
			continue
		}
		ref, ts := refOf(c), atOf(c)
		if at[ref].IsZero() || ts.After(at[ref]) {
			out[ref], at[ref] = build(c), ts
		}
	}
	return out
}

// ClassifySuggestionRouteError maps known suggestion API sentinel errors to HTTP status, wire code,
// localized key, and whether the response carries a structured retryable/delivered/item payload.
func ClassifySuggestionRouteError(
	err, errNotFound, errStale, errDone, errInvalidSender, errSenderChanged, errAnswerOnly, errTodoSection, errMailTarget, errReplyPolicy error,
	isSuggestionErr bool,
) (status int, code, key string, withItem, structured bool) {
	switch {
	case errors.Is(err, errNotFound):
		return 404, "", "", false, false
	case errors.Is(err, errStale):
		return 409, "suggestion_stale", "assistant-inbox.suggestion_stale", true, false
	case errors.Is(err, errDone):
		return 409, "inbox_item_done", "assistant-inbox.item_done", false, true
	case errors.Is(err, errInvalidSender):
		return 400, "invalid_sender_selection", "assistant-outbound.invalid_sender_selection", true, true
	case errors.Is(err, errSenderChanged):
		return 409, "outbound_sender_changed", "assistant-outbound.scope_changed", true, true
	case errors.Is(err, errAnswerOnly):
		return 403, "", "", false, false
	case errors.Is(err, errTodoSection):
		return 400, "", "", false, false
	case errors.Is(err, errMailTarget):
		return 409, "mail_reply_target_changed", "assistant-inbox.mail_target_changed", true, true
	case isSuggestionErr:
		return 409, "handoff_target_unavailable", "", true, true
	case errors.Is(err, errReplyPolicy):
		return 409, assistantwire.CodeInboxReplyPolicyBlocked, "assistant-inbox.reply_policy_blocked", true, true
	default:
		return classifyDeterministicWorkspaceError(err)
	}
}

// DispatchAgentConfirm executes the continue (agent_send) vs new-start (agent_start) RPC dispatch
// after authorization has passed.
func DispatchAgentConfirm(
	continueSession bool,
	machine, cwd, session, launchPrompt, tier, model string,
	readonly, linked bool,
	priorStopTurnAt *time.Time,
	isDeleted func(machine, session string) bool,
	probeSession func(machine, session string) (proto.Session, bool, bool),
	sendContinue func(args json.RawMessage) error,
	sendStart func(args json.RawMessage) error,
) (continued bool, outMachine, outSession string, turnFloor *time.Time, err error) {
	if continueSession {
		deleted := linked && isDeleted(machine, session)
		var sess proto.Session
		var found, reachable bool
		if linked && !deleted {
			sess, found, reachable = probeSession(machine, session)
		}
		var args json.RawMessage
		if turnFloor, args, err = PrepareAgentContinueDispatch(machine, session, launchPrompt, linked, deleted, found, reachable, sess, priorStopTurnAt); err != nil {
			return true, machine, session, nil, err
		}
		return true, machine, session, turnFloor, sendContinue(args)
	}
	args := BuildAgentStartArgs(machine, cwd, launchPrompt, tier, model, readonly)
	return false, machine, "", nil, sendStart(args)
}

// ReplayDeferredNotes replays deferred source notes in order via caller hooks, clearing deferred markers.
func ReplayDeferredNotes[N any](
	pending []N,
	isDeferred func(*N) bool,
	clearDeferred func(*N),
	handle func(N, *bool),
) {
	progressChecked := false
	for i := range pending {
		if !isDeferred(&pending[i]) {
			continue
		}
		handle(pending[i], &progressChecked)
		clearDeferred(&pending[i])
	}
}

// ReplaceableReplyDraft reports whether a suggestion is a replaceable reply draft.
func ReplaceableReplyDraft(hasSuggestion bool, kind, suggestReplyKind string, handback, pubPending, pubFailed, hasBlockingAttempt bool) bool {
	return hasSuggestion && kind == suggestReplyKind && !handback && !pubPending && !pubFailed && !hasBlockingAttempt
}

// ConversationActivelyHandles reports whether an item's handling/agent state indicates active twin ownership.
func ConversationActivelyHandles(hasHandling bool, handlingState, looking, agent, waiting string, hasAgent bool, agentState, queued, running string, wake, hasDeferred, wakeSlot, savingRetry bool) bool {
	if hasHandling && (handlingState == looking || handlingState == agent || handlingState == waiting) {
		return true
	}
	if hasAgent {
		if !hasHandling && (agentState == queued || agentState == running) {
			return true
		}
		return wake || hasDeferred || wakeSlot || savingRetry
	}
	return false
}

// FirstNonBlank returns the first non-empty trimmed string from texts.
func FirstNonBlank(texts ...string) string {
	for _, t := range texts {
		if t = strings.TrimSpace(t); t != "" {
			return t
		}
	}
	return ""
}

// MirrorAgentState computes the legacy InboxAgent.State and Error mirror for a non-drafted handling state.
func MirrorAgentState(handlingState, currentAgentState, errText, looking, agent, failed, queued, running, agentFailed, skipped string) (string, string) {
	switch handlingState {
	case looking, agent:
		if currentAgentState != queued {
			return running, ""
		}
		return currentAgentState, ""
	case failed:
		return agentFailed, errText
	default:
		return skipped, ""
	}
}

// ResolveCachedOrStored splits ids into cached hits vs missing IDs, fetches raw rows for missing IDs,
// and applies decode+record cleanly (used for inbox card history lookups).
func ResolveCachedOrStored[T any](
	ids []string,
	lookupLive func(id string) (T, bool),
	record func(T),
	fetchRaw func(missing []string) ([][]byte, error),
	decode func(raw []byte) (string, T, bool),
) error {
	var missing []string
	for _, id := range ids {
		if it, ok := lookupLive(id); ok {
			record(it)
		} else {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	rows, err := fetchRaw(missing)
	if err != nil {
		return err
	}
	for _, raw := range rows {
		id, it, ok := decode(raw)
		if !ok {
			continue
		}
		if live, ok := lookupLive(id); ok {
			record(live)
		} else {
			record(it)
		}
	}
	return nil
}

// MatchJudgedTask validates the model's chosen task ID against tasks, evidence, PR delivery, and routing confidence:
// an item about pull requests prs goes only to a task delivering one of them.
func MatchJudgedTask[T any](
	tasks []T,
	idOf func(T) string,
	chosenID, evidence, confidence, eventQuote, eventText string,
	prs []string,
	routing bool,
	minQuoteRunes int,
	evidenceOK func(T, string) bool,
	prDelivers func(taskID, pr string) bool,
	onNoEvidence func(taskID string),
) (taskID, conf string, high bool, err error) {
	chosenID = strings.TrimSpace(chosenID)
	for _, t := range tasks {
		id := idOf(t)
		if id != chosenID {
			continue
		}
		if !evidenceOK(t, evidence) {
			onNoEvidence(id)
			return "", "", false, nil
		}
		if len(prs) > 0 && !slices.ContainsFunc(prs, func(pr string) bool { return prDelivers(id, pr) }) {
			return "", "", false, nil
		}
		high = routing && confidence == "high" && len([]rune(eventQuote)) >= minQuoteRunes && strings.Contains(eventText, eventQuote)
		return id, confidence, high, nil
	}
	return "", "", false, nil
}

// BuildInboxPromptItem projects an inbox item's source-neutral metadata, content coverage,
// and structured alert fields onto prompts.InboxItem.
func BuildInboxPromptItem(
	language, kind, source, described, contextText string,
	mailDirect bool,
	conn *assistantwire.InboxConnector,
	doc *assistantwire.InboxDoc,
	lark *assistantwire.InboxLark,
	moment *assistantwire.InboxMoment,
) prompts.InboxItem {
	p := prompts.InboxItem{Language: language, Kind: kind, MailDirect: mailDirect, Context: contextText}
	if conn != nil {
		p.Source, p.Described = source, described
		cov, reason := cardpolicy.EffectiveContextCoverage(conn, contextText)
		p.ContentCoverage, p.ContentCoverageReason = string(cov), reason
		if o := conn.Oncall; o != nil {
			p.AlertSeverity, p.AlertTicketRef, p.AlertAssigned = string(o.Severity), o.TicketRef, o.Assigned
		}
	}
	if doc != nil {
		p.DocNotice = doc.Notice
	}
	if lark != nil {
		p.AtMe, p.AtAll = lark.AtMe, lark.AtAll
	}
	if moment != nil {
		p.MomentNotice = moment.Notice
	}
	return p
}

// OwnerReplyInstruction collects verified user-authored reply instructions for an inbox item:
// the active unconsumed instruction (item field or latest ChainInstructed before Confirmed/Rejected)
// and, when suggesting from a Draft Agent handoff session (fromMachine/fromSession non-empty),
// the user-supplied Draft Agent instruction recorded on its matching ChainHandling entry.
func OwnerReplyInstruction[E any](
	chain []E,
	replyInstruction string,
	fromMachine, fromSession string,
	inspect func(E) (kind, via, detail, linkType, linkMachine, linkSession string),
) string {
	var parts []string
	if s := strings.TrimSpace(replyInstruction); s != "" {
		parts = append(parts, s)
	}
	seenDecision := false
	foundInstructed := false
	foundDraftAgent := fromSession == ""
	for i := len(chain) - 1; i >= 0; i-- {
		kind, via, detail, linkType, lm, ls := inspect(chain[i])
		if !seenDecision && !foundInstructed {
			switch kind {
			case "confirmed", "rejected":
				seenDecision = true
			case "instructed":
				if s := strings.TrimSpace(detail); s != "" {
					parts = append(parts, s)
				}
				foundInstructed = true
			}
		}
		if !foundDraftAgent && kind == "handling" && via == "user" && linkType == "session" && lm == fromMachine && ls == fromSession {
			if s := strings.TrimSpace(detail); s != "" {
				parts = append(parts, s)
			}
			foundDraftAgent = true
		}
		if (seenDecision || foundInstructed) && foundDraftAgent {
			break
		}
	}
	return strings.Join(parts, "\n")
}

// ProcessingPrompt freezes the item and source at the start of preparation.
// Reuse and fallback render separate copies of the same snapshot.
func ProcessingPrompt(turn string, snapshot prompts.InboxAgent, source *proto.MessageSource) func(kbc *prompts.KBContext, richCtx *prompts.InboxAgentRichContext, allowKBContext bool, targets []prompts.InboxHandoffTarget, agents []prompts.InboxLinkedAgent, style ownerstyle.Guidance, suggested []prompts.InboxSuggestedTask, reused bool, prevTitle string) string {
	return func(kbc *prompts.KBContext, richCtx *prompts.InboxAgentRichContext, allowKBContext bool, targets []prompts.InboxHandoffTarget, agents []prompts.InboxLinkedAgent, style ownerstyle.Guidance, suggested []prompts.InboxSuggestedTask, reused bool, prevTitle string) string {
		promptAgent := snapshot
		if allowKBContext {
			if len(style.Samples) > 0 {
				promptAgent.OwnerStyleSamples = style.Samples
				promptAgent.OwnerStyleTag = ownerstyle.NewTag(style.Samples, style.Profile)
			}
			if style.Profile != "" {
				promptAgent.OwnerStyleProfile = style.Profile
				promptAgent.OwnerStyleProfileTag = ownerstyle.NewProfileTag(promptAgent.OwnerStyleTag, style.Samples, style.Profile)
			}
			promptAgent.RichContext = richCtx
		}
		promptAgent.KB, promptAgent.ToneCard = kbc, style.Card
		promptAgent.HandoffTargets = targets
		promptAgent.LinkedAgents = agents
		promptAgent.SuggestedTasks = suggested
		promptAgent.ReusedFromChat, promptAgent.PreviousTitle = reused, prevTitle
		return FormatProcessingPrompt(turn, prompts.RenderInboxAgent(promptAgent), source)
	}
}
