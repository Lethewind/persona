package inboxreconcile

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
)

// SelectInboxReplyPreview picks the bounded single-line reply preview matching (wantFamily, target, replyTo)
// from open, non-excluded items, breaking ties deterministically by UpdatedAt descending then ID ascending.
func SelectInboxReplyPreview[T any](
	items map[string]T,
	wantFamily, target, replyTo string,
	inspect func(T) (id string, open bool, itemFamily string, excluded bool, source, larkFeed, connThread, last, larkReplyTo, summary, ctxText string, updatedAt time.Time),
	messageTarget func(source, thread string) (string, bool),
) string {
	if target == "" || replyTo == "" {
		return ""
	}
	var (
		bestPreview string
		bestAt      time.Time
		bestID      string
		found       bool
	)
	for _, it := range items {
		id, open, itemFamily, excluded, source, larkFeed, connThread, last, larkReplyTo, summary, ctxText, updatedAt := inspect(it)
		if !open || itemFamily != wantFamily || excluded {
			continue
		}
		threadTarget, _ := messageTarget(source, connThread)
		sameTarget := (larkFeed != "" && strings.TrimSpace(larkFeed) == target) ||
			(connThread != "" && threadTarget == target)
		if !sameTarget {
			continue
		}
		if strings.TrimSpace(last) != replyTo && strings.TrimSpace(larkReplyTo) != replyTo {
			continue
		}
		preview := outboundtext.SanitizeDisplay(summary, outboundtext.MaxReplyPreviewRunes)
		if preview == "" {
			if ctxLines := strings.Split(strings.TrimSpace(ctxText), "\n"); len(ctxLines) > 0 {
				preview = outboundtext.SanitizeDisplay(ctxLines[len(ctxLines)-1], outboundtext.MaxReplyPreviewRunes)
			}
		}
		if preview == "" {
			continue
		}
		if !found || updatedAt.After(bestAt) || (updatedAt.Equal(bestAt) && id < bestID) {
			bestPreview, bestAt, bestID, found = preview, updatedAt, id, true
		}
	}
	return bestPreview
}

// ResolveOwnerStyleTargetFields extracts the owner-style conversation coordinates for one Inbox item.
func ResolveOwnerStyleTargetFields(
	source, itemKind, accountName string,
	hasLark bool, larkFeedID, larkSenderID string, larkIsGroup, larkIsTopic bool,
	hasMail bool, mailAccountID, mailFromEmail string,
	hasConnector bool, connThread string, connTags []connector.Tag,
	migratedConnectorID string,
	messageTarget func(source, thread string) (string, bool),
	larkChatFeed func(string) (string, bool),
	unambiguousSender func([]connector.Tag) string,
) (src, conv, contactID, account string, isDirect, isBot, isGroup, isTopic, isMail bool) {
	switch {
	case hasLark && strings.TrimSpace(larkFeedID) != "":
		src = strings.TrimSpace(source)
		if src == "" {
			src = "lark"
		}
		conv = strings.TrimSpace(larkFeedID)
		isGroup, isTopic = larkIsGroup, larkIsTopic
		if itemKind == "bot" {
			isDirect, isBot = true, true
		} else if !larkIsGroup {
			isDirect = true
			contactID = strings.TrimSpace(larkSenderID)
		}
		return
	case hasMail && strings.TrimSpace(mailAccountID) != "" && strings.TrimSpace(mailFromEmail) != "":
		email := strings.ToLower(strings.TrimSpace(mailFromEmail))
		return "mail", strings.TrimSpace(mailAccountID) + "-" + email, email, accountName, true, false, false, false, true
	case hasConnector:
		src = strings.TrimSpace(source)
		threadTarget, targetKnown := messageTarget(src, connThread)
		if targetKnown {
			conv = threadTarget
		} else if src == migratedConnectorID {
			if feed, ok := larkChatFeed(connThread); ok {
				conv = feed
			}
		}
		if conv == "" && !targetKnown {
			for _, tag := range connTags {
				if tag.Key == connector.TagChat && strings.TrimSpace(tag.Value) != "" {
					conv = strings.TrimSpace(tag.Value)
					break
				}
			}
		}
		if conv == "" && !targetKnown {
			conv = strings.TrimSpace(connThread)
		}
		isGroup = itemKind == "group" || itemKind == "mention"
		if itemKind == "bot" {
			isDirect, isBot = true, true
		} else if itemKind == "dm" {
			isDirect = true
			contactID = unambiguousSender(connTags)
		}
		return
	default:
		return
	}
}

// OwnerStyleItemMatchesConversation reports whether an Inbox item matches a target conversation
// or contact by chat ID, direct sender ID, mail address, connector tags, or KB chat source ID.
func OwnerStyleItemMatchesConversation(
	source, itemKind, itemFamily, wantFamily, contactID string,
	targetIDs map[string]bool,
	hasLark bool, larkFeedID, larkSenderID string, larkIsGroup bool,
	hasMail bool, mailAccountID, mailFromEmail string,
	hasConnector bool, connThread string, connTags []connector.Tag,
	chatSources [][2]string,
	messageTarget func(source, thread string) (string, bool),
	larkChatFeed func(string) (string, bool),
	unambiguousSender func([]connector.Tag) string,
) bool {
	if wantFamily != "" && itemFamily != "" && itemFamily != wantFamily {
		return false
	}
	contactID = strings.TrimSpace(contactID)
	matchesDirectID := func(id string, foldCase bool) bool {
		id = strings.TrimSpace(id)
		if id == "" {
			return false
		}
		if foldCase {
			low := strings.ToLower(id)
			if targetIDs[low] || targetIDs[id] {
				return true
			}
			return contactID != "" && strings.EqualFold(contactID, id)
		}
		return targetIDs[id] || (contactID != "" && contactID == id)
	}
	if hasLark {
		if targetIDs[strings.TrimSpace(larkFeedID)] {
			return true
		}
		if !larkIsGroup && itemKind != "bot" && matchesDirectID(larkSenderID, false) {
			return true
		}
	}
	if hasMail {
		if email := strings.ToLower(strings.TrimSpace(mailFromEmail)); email != "" {
			if mailAccountID != "" && targetIDs[strings.TrimSpace(mailAccountID)+"-"+email] {
				return true
			}
			if matchesDirectID(email, true) {
				return true
			}
		}
	}
	if hasConnector {
		if t, known := messageTarget(source, connThread); known && t != "" && targetIDs[t] {
			return true
		}
		if feed, ok := larkChatFeed(connThread); ok && targetIDs[feed] {
			return true
		}
		if targetIDs[strings.TrimSpace(connThread)] {
			return true
		}
		for _, tag := range connTags {
			if tag.Key == connector.TagChat && targetIDs[strings.TrimSpace(tag.Value)] {
				return true
			}
		}
		if itemKind == "dm" {
			if sender := unambiguousSender(connTags); sender != "" && matchesDirectID(sender, itemFamily == "mail") {
				return true
			}
		}
	}
	for _, cs := range chatSources {
		if hasConnector && connThread != "" && connThread == cs[0] && source == cs[1] {
			return true
		}
	}
	return false
}

// WalkInboxMergeComponent traverses the bidirectional merge/visibility component starting from seed,
// returning true as soon as visit reports an excluded node.
func WalkInboxMergeComponent[T comparable](
	seed T,
	zero T,
	visited map[string]bool,
	idOf func(T) string,
	visit func(T) (excluded bool, neighborIDs []string),
	lookup func(string) T,
) bool {
	if seed == zero {
		return false
	}
	queue := []T{seed}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == zero {
			continue
		}
		id := idOf(cur)
		if visited[id] {
			continue
		}
		visited[id] = true
		excluded, neighbors := visit(cur)
		if excluded {
			return true
		}
		for _, nid := range neighbors {
			if nid == "" || visited[nid] {
				continue
			}
			if next := lookup(nid); next != zero && !visited[idOf(next)] {
				queue = append(queue, next)
			}
		}
	}
	return false
}

// KeepBoundedAttempts appends item and evicts the oldest droppable entries above limit,
// always preserving protected items and the last unresolved proof per operation.
func KeepBoundedAttempts[T comparable](
	attempts []T,
	added T,
	limit int,
	isNil func(T) bool,
	isProtected func(T) bool,
	isUnresolved func(T) bool,
	sameOp func(a, b T) bool,
) []T {
	attempts = append(attempts, added)
	for len(attempts) > limit {
		i := slices.IndexFunc(attempts, func(v T) bool {
			if isNil(v) {
				return true
			}
			if v == added || isProtected(v) {
				return false
			}
			if !isUnresolved(v) {
				return true
			}
			return slices.ContainsFunc(attempts, func(other T) bool {
				return other != v && !isNil(other) && isUnresolved(other) && sameOp(v, other)
			})
		})
		if i < 0 {
			break
		}
		attempts = slices.Delete(attempts, i, i+1)
	}
	return attempts
}

// RestoreMatchingEntries replaces entries in previous with the live matching pointer from current
// when equal reports identical persisted state (preserving process-local active pointers across rollback).
func RestoreMatchingEntries[T any](previous, current []T, isNil func(T) bool, equal func(old, live T) bool) []T {
	for i, old := range previous {
		if isNil(old) {
			continue
		}
		for _, live := range current {
			if isNil(live) {
				continue
			}
			if equal(old, live) {
				previous[i] = live
				break
			}
		}
	}
	return previous
}

// ComputeFallbackFloorTier calculates the effective rule-tier floor for a fallback group append.
// Returns (floor, true) only when floor strictly raises currentTier.
func ComputeFallbackFloorTier(
	currentTier, noiseTier, thingFloor string,
	owned, handled, dmJoined, dmAssigned, ruleFloorDefault bool,
	ruleFloor string,
	fallbackTier func() string,
	higher func(a, b string) string,
) (string, bool) {
	if currentTier == noiseTier || owned || handled {
		return "", false
	}
	floor := thingFloor
	if dmJoined {
		joinedFloor := ruleFloor
		if ruleFloorDefault || joinedFloor == "" {
			joinedFloor = higher(joinedFloor, fallbackTier())
		}
		if dmAssigned {
			if floor == "" {
				floor = fallbackTier()
			}
			floor = higher(floor, joinedFloor)
		} else {
			floor = joinedFloor
		}
	} else if floor == "" {
		floor = fallbackTier()
	}
	if higher(currentTier, floor) != currentTier {
		return floor, true
	}
	return "", false
}

// SelectGroupEventCandidates filters, sorts (newest first), and caps open and recent done group events.
func SelectGroupEventCandidates[T any](
	items map[string]T,
	query string,
	cutoff time.Time,
	noiseTier, dmKind string,
	doneCountMax, openMax, doneMax int,
	inspect func(T) (eligible bool, doneAt *time.Time, tier, kind string, count int, searchText string),
	newer func(a, b T) bool,
) []T {
	q := strings.ToLower(strings.TrimSpace(query))
	var open, done []T
	for _, it := range items {
		eligible, doneAt, tier, kind, count, searchText := inspect(it)
		if !eligible {
			continue
		}
		isOpen := doneAt == nil
		if !isOpen && (doneAt.Before(cutoff) || tier == noiseTier || (kind != dmKind && count >= doneCountMax)) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(searchText), q) {
			continue
		}
		if isOpen {
			open = append(open, it)
		} else {
			done = append(done, it)
		}
	}
	sort.Slice(open, func(i, j int) bool { return newer(open[i], open[j]) })
	sort.Slice(done, func(i, j int) bool { return newer(done[i], done[j]) })
	out := make([]T, 0, min(len(open), openMax)+min(len(done), doneMax))
	out = append(out, open[:min(len(open), openMax)]...)
	out = append(out, done[:min(len(done), doneMax)]...)
	return out
}

// PickDMFallbackTarget picks the newest eligible direct-chat candidate within cutoff for DM fallback joining.
func PickDMFallbackTarget[T comparable](
	candidateIDs []string,
	zero T,
	thingIsDM bool,
	cutoff time.Time,
	lookup func(string) (it T, sameConv, isDM bool, updatedAt time.Time),
	newer func(a, b T) bool,
) (T, bool) {
	direct := thingIsDM
	var target T
	for _, id := range candidateIDs {
		it, sameConv, isDM, updatedAt := lookup(id)
		if it == zero || !sameConv {
			continue
		}
		if isDM {
			direct = true
		}
		if updatedAt.Before(cutoff) {
			continue
		}
		if target == zero || newer(it, target) {
			target = it
		}
	}
	return target, direct && target != zero
}

// HasMatchingBotItem reports whether any bot-kind item matches the target conversation or contact.
func HasMatchingBotItem[T any](
	items map[string]T,
	wantFamily, contactID string,
	targetIDs map[string]bool,
	inspect func(T) (isBot bool, matchesConv bool, larkDirect bool, larkSender string, hasConn bool, connFamily string, connSender string),
) bool {
	for _, it := range items {
		isBot, matchesConv, larkDirect, larkSender, hasConn, connFamily, connSender := inspect(it)
		if !isBot {
			continue
		}
		if matchesConv {
			return true
		}
		if wantFamily == "lark" && larkDirect {
			if s := strings.TrimSpace(larkSender); s != "" && (targetIDs[s] || (contactID != "" && s == contactID)) {
				return true
			}
		}
		if hasConn && (wantFamily == "" || connFamily == wantFamily) {
			if s := strings.TrimSpace(connSender); s != "" && (targetIDs[s] || (contactID != "" && s == contactID)) {
				return true
			}
		}
	}
	return false
}

// PartitionGroupBatches splits connector things into non-group items and group batches.
func PartitionGroupBatches(things []connector.InboxThing) (rest, batches []connector.InboxThing) {
	rest = things[:0:0]
	for _, t := range things {
		if t.Group == nil {
			rest = append(rest, t)
		} else {
			batches = append(batches, t)
		}
	}
	return rest, batches
}

// EventRuleTier returns the connector rule tier for a written group event: extra's rule_tier, else its tier.
func EventRuleTier(t connector.InboxThing) string {
	if t.Extra != nil && connector.Tier(t.Extra.RuleTier).Known() {
		return t.Extra.RuleTier
	}
	if t.Tier.Known() {
		return string(t.Tier)
	}
	return ""
}

// FallbackEventTier resolves the fallback tier for a new group event when no explicit rule tier was provided.
func FallbackEventTier(t connector.InboxThing, ruleTier, defaultTier string) string {
	if tier := EventRuleTier(t); tier != "" {
		return tier
	}
	if ruleTier != "" {
		return ruleTier
	}
	return defaultTier
}

// AdmitDeferredNoteTransition executes the handling and wake state transition for one replayed
// deferred inbox note in the exact order established by admitInboxSourceWake.
func AdmitDeferredNoteTransition(
	noteName, handlingState, backState, stateLooking, stateWaiting, stateAgent, stateDone string,
	hasHandling, hasSuggestion, currentAgentStop, matchesFollowTask, isTaskProgress bool,
	wake func(),
	setHandling func(string),
	setBack func(string),
	preserveStartedAt func(func()),
	onTaskProgress func(),
	onTaskDone func(),
) {
	switch noteName {
	case prompts.NoteAgentStopped:
		if !currentAgentStop {
			return
		}
		if hasHandling {
			switch handlingState {
			case stateAgent:
				if backState == stateAgent {
					setBack("")
				}
				setHandling(stateLooking)
			case stateWaiting:
				setBack(stateWaiting)
				setHandling(stateLooking)
			}
		}
		wake()
	case prompts.NoteSelfReplied:
		if hasHandling && handlingState == stateAgent {
			restoreWaiting := backState == stateWaiting
			preserveStartedAt(func() {
				wake()
				if restoreWaiting {
					setBack(stateWaiting)
				}
			})
			return
		}
		if !hasSuggestion {
			setHandling(stateWaiting)
		}
		wake()
		setHandling(stateLooking)
	case prompts.NoteSelfRead:
		wake()
		setHandling(stateLooking)
	case prompts.NoteTaskEvent:
		wake()
		if matchesFollowTask {
			if isTaskProgress {
				onTaskProgress()
			} else {
				onTaskDone()
				setBack(stateDone)
			}
		}
		setHandling(stateLooking)
	default:
		wake()
	}
}

// EscalationSkipped reports whether an open, non-excluded inbox item must be skipped during escalation.
func EscalationSkipped(
	trusted bool, kind, itemLast string,
	hasAgent bool,
	agentOf, agentSessionID string,
	agentSavingRetry, agentHasStartedAt, agentWake, agentHasReadyPending bool,
	looking bool,
	twinNever, twinFirst, policyBlocked, policyPending, policyAllowed bool,
	handlesNewMessages, tiered, handled, tierAction, autoEscalate bool,
	updatedAfterSince bool,
) bool {
	if trusted && kind == "bot_handoff" {
		return true
	}
	if hasAgent && IsUnstartedLooking(true, looking, agentSessionID, agentOf, itemLast, agentHasStartedAt, agentWake, agentHasReadyPending, agentSavingRetry) &&
		(twinNever || policyBlocked || policyPending) {
		return true
	}
	if !handlesNewMessages && (!tiered || twinNever || !handled && !tierAction && !twinFirst) || !autoEscalate {
		return true
	}
	if !policyAllowed {
		return true
	}
	return (!hasAgent || agentOf == "" && !agentHasStartedAt && agentSessionID == "") && !updatedAfterSince
}
