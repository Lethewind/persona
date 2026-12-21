package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/reviewgate"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// Bound the historical wake search and page reads within the delivery timeout.
	ownerResultWakeSearchLimit   = 32
	ownerResultWakeMaxCandidates = 4
	ownerResultRoundMaxPages     = 4  // Up to 2,000 items in one supervision round.
	ownerResultFallbackMaxPages  = 16 // Older history without durable coverage.
)

type ownerResultWakeSearchStore interface {
	ConversationItemsContaining(ctx context.Context, machine, session, history string, after, through int, needle []byte, limit int) ([]logwire.Item, error)
}

var errOwnerResultNeedsReview = errors.New("bare accepted refused: the owner needs this task's result; use accepted with user_check: true to show the result, or needs_user if the owner has a decision to make")

// ownerResultDelivery is bound to the Agent work and conversation checked before the review. For a
// same-turn delivery, notice must be committed with the closure. A promotion alone can leave an empty turn.
type ownerResultDelivery struct {
	task     Todo
	work     time.Time
	after    time.Time
	agents   []turnLook
	archived map[SessionRef]ownerResultArchivedProof
	replyID  string
	notice   *FeedItem
}

// ownerResultArchivedProof is a settled session that has left the live
// inventory. row is synthetic settlement evidence, never a live observation;
// end comes from its independently read persisted turn.
type ownerResultArchivedProof struct {
	row proto.Session
	end turnClose
}

// ownerResultRelayTurn correlates the delivered wake with the turn that raised its review.
// A digest about multiple tasks can still deliver each explicitly in a review notice.
func (s *Service) ownerResultRelayTurn(ctx context.Context, to string, msg relayMsg) proto.TaskResultTurnID {
	signals, _ := decodeDigestSignals(msg.Signals)
	if len(signals) != 1 || signals[0].Kind != sigReview || !turnSignalKind(signals[0]) {
		return ""
	}
	g := signals[0]
	t, ok := s.todoNow(g.Todo)
	if !ok || t.Origin != to || t.PlanID == "" || t.DoneAt != nil {
		return ""
	}
	turn, ok := s.turnOf(ctx, t.ID)
	if !ok || turn.State != turnDone || !turn.Signal.matches(g) || !s.taskWorkCurrent(t.ID, turn.Work) {
		return ""
	}
	return proto.TaskResultTurnID(receiptID(t.ID, turn))
}

// checkOwnerResultBeforeAccept separates delivery of an investigation from requests for owner action.
// Group Inbox links and existing owner gates take precedence over audience.
func (s *Service) checkOwnerResultBeforeAccept(ctx context.Context, self string, t Todo, in conclusionInput) (*ownerResultDelivery, error) {
	// A selected option in the current review is an owner action. An expired, superseded or previous
	// decision does not establish that the owner settled the current result.
	if r := triageLatestReview(t.Supervision); r != nil && r.Verdict == reviewNeedsUser {
		if a, ok := s.askCopy(t.ID); ok && decideAsk(&a) && a.OutsideID == "" && !a.ByDefault &&
			!a.Superseded && !a.AcceptedAt.IsZero() && !a.AskedAt.Before(r.At) && !acceptAskStale(&a, t) &&
			(a.OptionTaken || a.Chosen == "" && a.Response == "" && a.AgentReply == nil) {
			return nil, nil
		}
	}
	group, err := s.inboxItemIsGroup(ctx, t.InboxItem)
	if err != nil {
		return nil, err
	}
	if group {
		return nil, errOwnerResultNeedsReview
	}
	if t.PlanID == "" {
		return nil, nil
	}
	p, i, err := s.currentPlanAssignment(ctx, t)
	if errors.Is(err, errTaskNotInPlan) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read task assignment before accepting: %w", err)
	}
	if !p.Tasks[i].Readonly || (!p.Tasks[i].UserRequested && !p.Tasks[i].OwnerDelivery && t.Audience != db.AudienceHuman) {
		return nil, nil
	}
	if state := t.Supervision.state(t); state == reviewUserCheck || state == reviewNeedsUser {
		return nil, errOwnerResultNeedsReview
	}
	if t.Audience == db.AudienceAutonomous {
		return nil, nil
	}
	space, inSpace := s.selfSpace(ctx, self)
	origin, assigned, human := self == t.Origin, supervisorOf(t) == self, t.Audience == db.AudienceHuman
	var originSpace string
	var active, known bool
	if !origin && assigned && !human && inSpace && space != "" && t.Origin != "" {
		seat, ok := s.activeSupervisor(ctx, self)
		active = ok && seat.IsSpace() && seat.Space == space
		if active {
			originSpace, known = s.conversationSpace(ctx, t.Origin)
		}
	}
	if reviewgate.CanCloseSpaceGovernedReadonlyResult(space, inSpace, origin, active, assigned,
		originSpace, known, p.Tasks[i].Readonly, human, in.Reason, in.Note) {
		return nil, nil
	}
	delivery := s.ownerResultDelivery(ctx, self, t, in)
	if delivery == nil {
		return nil, fmt.Errorf("%w. A read-only result can also close after a visible reply following the latest result in the original conversation, or with the result in reason or note in an open owner or supervision turn there", errOwnerResultNeedsReview)
	}
	return delivery, nil
}

func (s *Service) ownerResultDelivery(ctx context.Context, self string, t Todo, in conclusionInput) *ownerResultDelivery {
	if t.Origin == "" || s.isLeaderRef(t.Origin) || s.isBackground(ctx, s.supervisionHoldKey(ctx, t.Origin)) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	delivery := &ownerResultDelivery{task: t, work: s.taskStretch(t)}
	if heard, _ := s.turnStartHeard(t.ID); heard && !s.ownerResultCompactTail(ctx, t) {
		// A later start invalidates the stopped row unless it only compacted the judged turn.
		return nil
	}
	turn, _ := s.turnOf(ctx, t.ID)
	agents, gone, archived, ok := s.ownerResultAgents(ctx, t, turn)
	if !ok || !taskAgentsSettledCurrent(t, s.proveStoppedAgents(ctx, t, currentTaskAgents(agents, gone)), gone) {
		return nil
	}
	delivery.archived = archived
	var resultTurnEnd time.Time
	for _, agent := range currentTaskAgents(agents, gone) {
		proof, isArchived := archived[SessionRef{MachineID: agent.MachineID, SessionID: agent.SessionID}]
		if s.devs != nil && !isArchived {
			// The final guard reads the same raw inventory, without the app's state decorations.
			raw, ok := s.nodeSession(agent.MachineID, agent.SessionID)
			if !ok || raw.Starting || raw.Status == proto.StatusWorking || raw.Rev != agent.Rev ||
				raw.Rev == 0 && !raw.UpdatedAt.Equal(agent.UpdatedAt) {
				return nil
			}
			delivery.agents = append(delivery.agents, lookOf(raw))
		}
		end := proof.end
		if !isArchived {
			end = s.ownerResultAgentEnd(ctx, t.ID, agent, turn)
		}
		if end.At.IsZero() {
			return nil
		}
		if turn.State == turnDone && turn.of(agent, end) {
			resultTurnEnd = end.At
		}
		delivery.after = maxTime(delivery.after, end.At)
	}
	if t.ReopenedAt != nil {
		delivery.after = maxTime(delivery.after, *t.ReopenedAt)
	}
	machine := s.conversationMachine(ctx, t.Origin, "")
	var resultTurn proto.TaskResultTurnID
	if !resultTurnEnd.IsZero() && resultTurnEnd.Equal(delivery.after) && s.taskWorkCurrent(t.ID, turn.Work) {
		resultTurn = proto.TaskResultTurnID(receiptID(t.ID, turn))
	}
	replyID, supervising := s.ownerResultHistory(ctx, machine, t.Origin, delivery.after, resultTurn)
	if replyID != "" {
		delivery.replyID = replyID
		return delivery
	}
	caller, _ := ctx.Value(toolCallerKey{}).(toolCaller)
	result := cmp.Or(strings.TrimSpace(in.Reason), in.Note)
	if self != t.Origin || caller.machine != "" && !s.sameMachine(machine, caller.machine) || !supervising || result == "" {
		return nil
	}
	delivery.notice = s.ownerResultNotice(ctx, t, result)
	return delivery
}

// ownerResultAgents adds only those missing rows whose archived completion can
// be proven independently. Supersession stays fixed to the actual live inventory:
// a synthetic archived row must never hide an older live worker that still runs.
func (s *Service) ownerResultAgents(ctx context.Context, t Todo, turn taskTurn) (
	agents []proto.Session, gone map[[2]string]bool, archived map[SessionRef]ownerResultArchivedProof, ok bool,
) {
	agents = s.taskAgents(ctx, t)
	gone = supersededAgents(t, agents)
	for _, link := range t.Agents {
		key := [2]string{link.MachineID, link.SessionID}
		if !link.active() || gone[key] {
			continue
		}
		listed := slices.ContainsFunc(agents, func(row proto.Session) bool {
			return row.MachineID == link.MachineID && sessionNamesID(row, link.SessionID)
		})
		if listed {
			continue
		}
		proof, proved := s.ownerResultArchivedAgent(ctx, t, link, turn)
		if !proved {
			return nil, nil, nil, false
		}
		if archived == nil {
			archived = make(map[SessionRef]ownerResultArchivedProof)
		}
		ref := SessionRef{MachineID: link.MachineID, SessionID: link.SessionID}
		archived[ref] = proof
		agents = append(agents, proof.row)
	}
	return agents, gone, archived, true
}

// ownerResultArchivedAgent proves a missing live row without treating absence
// itself as completion. The machine's current connection must have listed its
// sessions, a fresh node probe must still omit the session, no interaction may
// wait for it, and its persisted last turn must close through the same proof
// required of a listed session (or an exact unnamed turnDone receipt).
func (s *Service) ownerResultArchivedAgent(ctx context.Context, t Todo, link TodoAgent, turn taskTurn) (ownerResultArchivedProof, bool) {
	if s.logicalHistory().PhysicalDevices() == nil || !s.logicalHistory().PhysicalSessionMissing(ctx, link.MachineID, link.SessionID) ||
		s.ownerResultArchivedInteractionPending(link.MachineID, link.SessionID) {
		return ownerResultArchivedProof{}, false
	}
	row := proto.Session{MachineID: link.MachineID, SessionID: link.SessionID, Agent: link.Agent, Status: proto.StatusDone}
	if turn.State == turnDone && turn.Machine == link.MachineID && turn.Session == link.SessionID {
		row.Rev, row.UpdatedAt = turn.Rev, turn.Seen
	}
	end := s.ownerResultAgentEnd(ctx, t.ID, row, turn)
	if end.At.IsZero() {
		return ownerResultArchivedProof{}, false
	}
	return ownerResultArchivedProof{row: row, end: end}, true
}

// ownerResultArchivedInteractionPending reads only the manager's in-memory
// pending inventory. It is safe at both the initial proof and the DB transaction's
// final guard; an unknown or archived row must not make an open card disappear.
func (s *Service) ownerResultArchivedInteractionPending(machine, session string) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if p.ix.MachineID == machine && p.ix.SessionID == session {
			return true
		}
	}
	return false
}

func (s *Service) ownerResultAgentEnd(ctx context.Context, todo string, agent proto.Session, turn taskTurn) turnClose {
	var page historyPage
	meta := &historyPageMeta{}
	if agent.Starting || s.call(withHistoryPageMeta(ctx, meta), agent.MachineID, DeviceSessionItems, map[string]any{
		"session_id": agent.SessionID, "turns": 1, "lazy_images": true,
	}, &page) != nil || !ownerResultPageUsable(page, meta, false) {
		return turnClose{}
	}
	_, items := splitLastTurn(page.Items)
	if end, closed := turnEndForSession(agent, items); closed {
		return end
	}
	// Older runtimes may omit a turn end. Use only the manager's receipt for this exact stopped row.
	if turn.State == turnDone && turn.Machine == agent.MachineID && turn.Session == agent.SessionID &&
		turn.Key == "" && turn.Open != "" && turn.Open == turnOpen(items) && !taskTurnAwaitingAnswer(items) &&
		turn.Rev == agent.Rev && turn.Seen.Equal(agent.UpdatedAt) && !turn.At.IsZero() && s.taskWorkCurrent(todo, turn.Work) {
		return turnClose{At: maxTime(turn.Seen, turn.At)}
	}
	return turnClose{}
}

// ownerResultHistory uses the conversation's persisted history, including retired logical segments. Never
// use unread or last-text summaries here, which can outlive a reply or include folded work.
//
// It first scans the recent tail (up to conversationAttentionScan pages) to classify any open
// supervision round and catch recent replies without extra work. When the task's result wake is older
// than that 32-turn tail, it locates the wake in durable history (across active and retired frozen
// segments) and verifies only that round's forward window through the same DeviceSessionItems
// integrity and safety checks, falling back to a bounded backward scan only when durable coverage is
// unavailable or incomplete.
func (s *Service) ownerResultHistory(ctx context.Context, machine, conversation string, after time.Time, turn proto.TaskResultTurnID) (replyID string, supervising bool) {
	var items []proto.Item
	var history string
	before := 0
	hasMore := false
	tailClean := true
	cutoff := false
	for range conversationAttentionScan {
		params := map[string]any{"session_id": conversation, "turns": 8, "lazy_images": true}
		if before > 0 {
			params["before_seq"] = before
		}
		var page struct {
			historyPage
			MoreBefore bool `json:"more_before"`
		}
		meta := &historyPageMeta{}
		if err := s.call(withHistoryPageMeta(ctx, meta), machine, DeviceSessionItems, params, &page); err != nil ||
			!ownerResultPageUsable(page.historyPage, meta, true) || len(page.Items) == 0 {
			tailClean = false
			break
		}
		if before > 0 && page.History != history {
			tailClean = false
			break
		}
		history = page.History
		first := page.Items[0].Seq
		if before > 0 && page.Items[len(page.Items)-1].Seq >= before {
			tailClean = false
			break // an older node may ignore before_seq
		}
		items = append(page.Items, items...)
		replyID, supervising = transcript.AssistantReplyDelivery(items, after, conversation, turn)
		more := first > 1 && (page.MoreBefore || page.More || page.HasMore != nil && *page.HasMore)
		hasMore = more
		before = first
		if replyID != "" || !more {
			break
		}
		hasRound := supervision.HasSupervisionRoundInput(items)
		if turn == "" && (supervising || hasRound) {
			break
		}
		if hasRound && supervision.OwnerResultPagePredates(page.Items, after) {
			cutoff = true
			break
		}
	}
	if replyID != "" || !tailClean || !hasMore || before <= 1 || turn == "" || cutoff || ctx.Err() != nil {
		return replyID, supervising
	}
	var durableComplete, aborted bool
	if replyID, durableComplete, aborted = s.ownerResultDurableWakeReply(ctx, machine, conversation, history, before, after, turn); replyID != "" || aborted || durableComplete || ctx.Err() != nil {
		return replyID, supervising
	}
	carry := supervision.OwnerResultPrefixBeforeFirstInput(items)
	for range ownerResultFallbackMaxPages {
		if ctx.Err() != nil {
			break
		}
		params := map[string]any{"session_id": conversation, "turns": 8, "lazy_images": true, "before_seq": before}
		var page struct {
			historyPage
			MoreBefore bool `json:"more_before"`
		}
		meta := &historyPageMeta{}
		if err := s.call(withHistoryPageMeta(ctx, meta), machine, DeviceSessionItems, params, &page); err != nil ||
			!ownerResultPageUsable(page.historyPage, meta, true) || len(page.Items) == 0 {
			break
		}
		if page.History != history {
			break
		}
		first := page.Items[0].Seq
		if page.Items[len(page.Items)-1].Seq >= before {
			break // an older node may ignore before_seq
		}
		window := page.Items
		if len(carry) > 0 {
			window = make([]proto.Item, 0, len(page.Items)+len(carry))
			window = append(window, page.Items...)
			window = append(window, carry...)
		}
		if id, _ := transcript.AssistantReplyDelivery(window, after, conversation, turn); id != "" {
			return id, supervising
		}
		more := first > 1 && (page.MoreBefore || page.More || page.HasMore != nil && *page.HasMore)
		if !more {
			break
		}
		if supervision.HasSupervisionRoundInput(page.Items) && supervision.OwnerResultPagePredates(page.Items, after) {
			break
		}
		carry = supervision.OwnerResultPrefixBeforeFirstInput(window)
		before = first
	}
	return "", supervising
}

type ownerResultDurableTarget struct {
	machine   string
	session   string
	history   string
	offset    int
	frozenEnd *int
	retired   bool
	through   int
}

func (s *Service) ownerResultDurableWakeReply(ctx context.Context, machine, conversation, history string, before int, after time.Time, turn proto.TaskResultTurnID) (replyID string, durableComplete, aborted bool) {
	if history == "" || !supervision.OwnerResultNeedleSafe(string(turn)) {
		return "", false, false
	}
	var histStore conversationHistoryStore
	var targets []ownerResultDurableTarget
	isLogical := false
	if logicalStore, ok := s.store().(logicalhistory.LogicalConversationStore); ok {
		c, err := s.physicalLogicalConversation(ctx, logicalStore, machine, conversation)
		if err != nil {
			return "", false, false
		}
		if c != nil {
			isLogical = true
			if c.Deleted || c.MachineID != machine || c.SessionID != conversation || c.History != history {
				return "", false, true
			}
			histStore = s.historyDB(context.WithValue(ctx, logicalSourceKey{}, true))
			segs := visibleSegments(c)
			for i := len(segs) - 1; i >= 0; i-- {
				seg := segs[i]
				if seg.Offset >= before || seg.FrozenEnd != nil && *seg.FrozenEnd == 0 {
					continue
				}
				physThrough := before - 1 - seg.Offset
				if seg.FrozenEnd != nil && *seg.FrozenEnd < physThrough {
					physThrough = *seg.FrozenEnd
				}
				if physThrough <= 0 {
					continue
				}
				targets = append(targets, ownerResultDurableTarget{
					machine:   seg.MachineID,
					session:   seg.SessionID,
					history:   seg.SourceHistory,
					offset:    seg.Offset,
					frozenEnd: seg.FrozenEnd,
					retired:   seg.State == "retired" && seg.FrozenEnd != nil && seg.SourceHistory != "",
					through:   physThrough,
				})
			}
		}
	}
	if !isLogical {
		histStore = s.historyDB(ctx)
		if before > 1 {
			targets = []ownerResultDurableTarget{{
				machine: machine,
				session: conversation,
				history: history,
				through: before - 1,
			}}
		}
	}
	searchStore, ok := histStore.(ownerResultWakeSearchStore)
	if !ok || len(targets) == 0 {
		return "", false, false
	}

	durableComplete = true
	checkedCandidates := 0
	needle := []byte(turn)
	for _, target := range targets {
		if ctx.Err() != nil {
			return "", false, false
		}
		readCtx, cancel := s.historyDurableRead(ctx)
		h, err := histStore.ConversationHistory(readCtx, target.machine, target.session)
		cancel()
		if err != nil || h == nil || h.History == "" || !s.ownerResultDurableTargetReady(ctx, target, h) {
			durableComplete = false
			continue
		}
		readCtx, cancel = s.historyDurableRead(ctx)
		matches, err := searchStore.ConversationItemsContaining(readCtx, target.machine, target.session, h.History, 0, target.through, needle, ownerResultWakeSearchLimit)
		cancel()
		if err != nil {
			durableComplete = false
			continue
		}
		if len(matches) >= ownerResultWakeSearchLimit {
			durableComplete = false
		}
		seenSeq := make(map[int]bool)
		for _, row := range matches {
			if ctx.Err() != nil {
				return "", false, false
			}
			if !ownerResultMatchesWakeItem(row.Item, conversation, after, turn) || seenSeq[row.Item.Seq] {
				continue
			}
			seenSeq[row.Item.Seq] = true
			checkedCandidates++
			if checkedCandidates > ownerResultWakeMaxCandidates {
				durableComplete = false
				break
			}
			logicalWakeSeq := target.offset + row.Item.Seq
			segEnd := 0
			if target.frozenEnd != nil {
				segEnd = target.offset + *target.frozenEnd
			}
			id, integrityOK := s.ownerResultRoundReply(ctx, machine, conversation, history, logicalWakeSeq, segEnd, after, turn)
			if !integrityOK {
				return "", false, true
			}
			if id != "" {
				return id, true, false
			}
		}
	}
	return "", durableComplete, false
}

func (s *Service) ownerResultDurableTargetReady(ctx context.Context, target ownerResultDurableTarget, h *db.ConversationHistory) bool {
	if target.retired {
		return h.History == target.history && logread.Covers(h.Coverage, 0, *target.frozenEnd)
	}
	if s.historyMachineOffline(ctx, target.machine) {
		return false
	}
	if target.history != "" && h.History != target.history {
		return false
	}
	if h.TailSeq == nil || !logread.Covers(h.Coverage, 0, *h.TailSeq) {
		return false
	}
	if c, ok := s.historySession(ctx, target.machine, target.session); ok {
		if c.Rev <= 0 || h.Revision != c.Rev || s.historyDirty(searchKey{target.machine, target.session}) {
			return false
		}
	}
	return true
}

func (s *Service) ownerResultRoundReply(ctx context.Context, machine, conversation, history string, wakeSeq, segEnd int, after time.Time, turn proto.TaskResultTurnID) (replyID string, integrityOK bool) {
	var accumulated []proto.Item
	cursor := wakeSeq - 1
	wakeIdx := -1
	roundComplete := false

	for pageNum := range ownerResultRoundMaxPages {
		params := map[string]any{
			"session_id":  conversation,
			"lazy_images": true,
		}
		useBoundedSeg := segEnd > 0 && cursor < segEnd
		if useBoundedSeg {
			params["from_seq"] = cursor + 1
			params["through_seq"] = segEnd
		} else {
			params["after_seq"] = cursor
		}
		var page historyPage
		meta := &historyPageMeta{}
		if err := s.call(withHistoryPageMeta(ctx, meta), machine, DeviceSessionItems, params, &page); err != nil {
			return "", false
		}
		if page.History != history || !ownerResultPageIntegrityOK(page, meta) {
			return "", false
		}
		if len(page.Items) > 0 {
			if pageNum > 0 && page.Items[0].Seq <= cursor {
				return "", false
			}
			prevLen := len(accumulated)
			accumulated = append(accumulated, page.Items...)
			if wakeIdx < 0 {
				for i := prevLen; i < len(accumulated); i++ {
					if accumulated[i].Seq > wakeSeq {
						break
					}
					if accumulated[i].Seq == wakeSeq &&
						slices.ContainsFunc(transcript.SupervisionRoundOpeningInput(accumulated, i), func(part proto.Item) bool {
							return ownerResultMatchesWakeItem(part, conversation, after, turn)
						}) {
						wakeIdx = i
						break
					}
				}
				if wakeIdx < 0 {
					return "", true
				}
			}
			scanFrom := max(prevLen, wakeIdx+1)
			for i := scanFrom; i < len(accumulated); i++ {
				if transcript.IsSupervisionRoundInput(accumulated, i) {
					accumulated = accumulated[:i]
					roundComplete = true
					break
				}
			}
			if roundComplete {
				break
			}
		} else if pageNum == 0 {
			return "", true
		}
		nextCursor := cursor
		if page.ToSeq != nil && *page.ToSeq > nextCursor {
			nextCursor = *page.ToSeq
		}
		if len(page.Items) > 0 && page.Items[len(page.Items)-1].Seq > nextCursor {
			nextCursor = page.Items[len(page.Items)-1].Seq
		}
		if useBoundedSeg {
			if page.More {
				if nextCursor <= cursor {
					return "", false
				}
				cursor = nextCursor
				continue
			}
			cursor = max(nextCursor, segEnd)
			continue
		}
		if !page.MoreAfter {
			roundComplete = wakeIdx >= 0
			break
		}
		if nextCursor <= cursor {
			return "", false
		}
		cursor = nextCursor
	}
	if wakeIdx < 0 || !roundComplete {
		return "", true
	}
	roundItems := accumulated[wakeIdx:]
	if !supervision.OwnerResultItemsSafe(roundItems, true) {
		return "", true
	}
	replyID, _ = transcript.AssistantReplyDelivery(roundItems, after, conversation, turn)
	return replyID, true
}

func ownerResultMatchesWakeItem(it proto.Item, conversation string, after time.Time, turn proto.TaskResultTurnID) bool {
	if it.Role != "user" || it.ToolUseID != "" || !(it.Kind == proto.KindText || it.Wake) {
		return false
	}
	if it.Queued || !it.TS.After(after) {
		return false
	}
	source := prompts.ItemSource(it)
	return source != nil && source.Kind == proto.SourceSupervision &&
		source.TaskResultTurnID == turn && source.ConversationID == conversation
}

// ownerResultPageIntegrityOK verifies page-level coverage and freshness: real coverage gaps,
// offline/fallback snapshots, and external partial responses stay fail-closed.
func ownerResultPageIntegrityOK(page historyPage, meta *historyPageMeta) bool {
	if page.Fallback {
		return false
	}
	return !page.Partial || meta != nil && meta.observed && !meta.coveragePartial && meta.payloadIncomplete
}

// ownerResultPageUsable checks payload safety independently of page coverage: truncated
// items can affect reply, round, or turn-boundary classification even when Partial is false.
func ownerResultPageUsable(page historyPage, meta *historyPageMeta, checkSupervisionTools bool) bool {
	return ownerResultPageIntegrityOK(page, meta) && supervision.OwnerResultItemsSafe(page.Items, checkSupervisionTools)
}

func (d *ownerResultDelivery) messageID() string {
	if d == nil {
		return ""
	}
	if d.notice != nil {
		return d.notice.ID
	}
	return d.replyID
}

// current rechecks the proof at the review transaction's final guard without making any RPC or DB calls.
func (d *ownerResultDelivery) current(s *Service, t Todo) bool {
	if d == nil || t.DoneAt != nil {
		return true
	}
	if d.messageID() == "" || t.ID != d.task.ID || t.Origin != d.task.Origin || t.PlanID != d.task.PlanID || t.InboxItem != d.task.InboxItem ||
		!sameOptionalTime(t.ReopenedAt, d.task.ReopenedAt) || !slices.EqualFunc(t.Agents, d.task.Agents, sameOwnerResultAgent) || !s.taskWorkCurrent(t.ID, d.work) {
		return false
	}
	if (t.Supervision == nil) != (d.task.Supervision == nil) || t.Supervision != nil && t.Supervision.Round != d.task.Supervision.Round {
		return false
	}
	if state := t.Supervision.state(t); state == reviewUserCheck || state == reviewNeedsUser {
		return false
	}
	for _, observed := range d.agents {
		current, ok := s.logicalHistory().NodeSessionNoDB(observed.Machine, observed.Session)
		if !ok || current.Starting || lookOf(current) != observed {
			return false
		}
	}
	for _, proof := range d.archived {
		// No RPC or DB read is allowed here. The current connection must still
		// have a known list that omits the archived session; any reappearance,
		// disconnect, reconnection grace or newly pending interaction refuses.
		if proof.end.At.IsZero() ||
			!logicalhistory.PhysicalSessionUnlisted(s.logicalHistory().PhysicalDevices(), proof.row.MachineID, proof.row.SessionID) ||
			s.ownerResultArchivedInteractionPending(proof.row.MachineID, proof.row.SessionID) {
			return false
		}
	}
	return true
}

func sameOwnerResultAgent(a, b TodoAgent) bool {
	return a.MachineID == b.MachineID && a.SessionID == b.SessionID && a.LinkedAt.Equal(b.LinkedAt) &&
		sameOptionalTime(a.ReleasedAt, b.ReleasedAt) && sameOptionalTime(a.DismissedAt, b.DismissedAt)
}
