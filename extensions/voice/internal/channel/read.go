package channel

import (
	"context"
	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/transcript"
	"slices"
	"strings"
)

// ItemSource is one conversation's transcript, read a page at a time.
type ItemSource interface {
	// ItemsAfter is a page of the items after seq after (lazy images: the text is what counts). moreAfter: the page
	// was cut short, more follow after toSeq; toSeq: the last seq the page covers; history: the transcript generation
	// the page came from ("" when the source does not report one).
	ItemsAfter(ctx context.Context, after int) (items []proto.Item, moreAfter bool, toSeq int, history string, err error)
	// Full is item id whole: a long item comes in a page cut (FullSize says it was).
	Full(ctx context.Context, id string) (proto.Item, error)
}

// How much ReadTurn reads at most: pages of the transcript, and the items it keeps for a run that names no message
// (the answer is at the end).
const (
	readPagesMost = 100
	readKeepMost  = 1000
)

// ReadTurn is what the conversation answered after r's base: after its message when r names one (MsgIDs, Probe). It
// reads to the end of the transcript (a long turn has more lines than one page), keeping the items from that message
// on, or the last ones without one; the answer's long items are read whole. When a named run's message is not found
// after r.Base and the transcript reports a different history generation or a lower to_seq than r.Base (e.g., an
// active synthetic projection replaced by a shorter exported transcript), ReadTurn rescans from seq 0 while guarding
// against matching older turns. r is not changed. An error: a page could not be read (Last is then r.Base).
func ReadTurn(ctx context.Context, src ItemSource, r *Run) (Reading, error) {
	named := len(r.MsgIDs) > 0 || r.Probe != ""
	rd, firstTo, allFound, err := readTurnPass(ctx, src, r, r.Base, false)
	if err != nil || rd.Found || allFound || r.Base <= 0 || r.Head || !named {
		return rd, err
	}
	historyChanged := r.BaseHistory != "" && rd.History != "" && rd.History != r.BaseHistory
	shrunk := firstTo > 0 && firstTo < r.Base
	if !historyChanged && !shrunk {
		return rd, nil
	}
	rescanRd, _, _, rescanErr := readTurnPass(ctx, src, r, 0, true)
	if rescanErr != nil {
		return Reading{Last: r.Base}, rescanErr
	}
	return rescanRd, nil
}

func readTurnPass(ctx context.Context, src ItemSource, r *Run, startAfter int, rescan bool) (Reading, int, bool, error) {
	holds := func(it proto.Item) bool {
		if strings.Contains(it.Text, r.Probe) {
			return true
		}
		if it.FullSize == 0 {
			return false
		}
		// A long message (a forwarded chat) is cut in pages, maybe before what the user wrote.
		full, err := src.Full(ctx, it.ID)
		return err == nil && strings.Contains(full.Text, r.Probe)
	}
	named := len(r.MsgIDs) > 0 || r.Probe != ""
	var kept []proto.Item
	unrelated := false
	// A Head run's first message is the first thing after its base: everything from there on is kept, and its named
	// messages must be in too before it answers.
	found := !named || (!rescan && r.Head)
	after := startAfter
	firstTo := 0
	history := ""
	for page := 0; page < readPagesMost; page++ {
		items, more, to, h, err := src.ItemsAfter(ctx, after)
		if err != nil {
			return Reading{Last: r.Base}, firstTo, false, err
		}
		if page == 0 {
			firstTo = to
		}
		if h != "" {
			history = h
		}
		if !rescan && r.Held && !named {
			// Check every page before the retained-item window can trim away the user item. A wake earlier in the
			// backlog does not make a later ordinary user's answer this run's answer.
			unrelated = unrelated || UnrelatedHeldTurn(items)
		}
		switch {
		case !found:
			// Its first message starts what is kept; a later page holding another of its messages (folded) adds to
			// it, not starts it again.
			var i int
			var ok bool
			if rescan {
				i, ok = findRescan(r, items, holds)
			} else {
				i, ok = r.Find(items, holds)
			}
			if ok {
				kept, found = slices.Clone(items[i:]), true
			}
		case named || r.Head:
			kept = append(kept, items...)
		default:
			kept = append(kept, items...)
			if len(kept) > readKeepMost {
				kept = slices.Clone(kept[len(kept)-readKeepMost:])
			}
		}
		next := to
		if len(items) > 0 && items[len(items)-1].Seq > next {
			next = items[len(items)-1].Seq
		}
		if next > after {
			after = next
		} else if more {
			break
		}
		if !more {
			break
		}
	}
	if !r.Head && len(r.MsgIDs) == 1 {
		// A probe can match on a page before the runtime echoes the actual request on a later page.
		if i := slices.IndexFunc(kept, func(it proto.Item) bool { return it.ClientMsgID == r.MsgIDs[0] }); i > 0 {
			kept = kept[i:]
		}
	}
	allFound := found && allMsgIDsPresent(r.MsgIDs, kept)
	if !rescan && r.Head && named {
		later := *r
		later.Head = false
		if _, in := later.Find(kept, holds); !in {
			return Reading{Last: after, History: history, Rescanned: rescan}, firstTo, false, nil // a message folded in is not in the conversation yet
		}
	}
	if !rescan && r.Held && !named && unrelated {
		return Reading{Found: true, Last: after, History: history, Unrelated: true}, firstTo, true, nil
	}
	answer, tail, all, bounded := runAnswerTail(r, kept)
	if !found || !all {
		return Reading{Last: after, History: history, Rescanned: rescan}, firstTo, false, nil
	}
	if named && len(answer) == 0 && !slices.ContainsFunc(tail, func(it proto.Item) bool { return it.Role == "assistant" }) {
		// Its message is in, nothing after it yet: its turn has not answered (the session's status can come before its
		// lines, two messages one right after the other): as one still waiting. Unless the turn was stopped before it
		// said anything (#4505): only the "Interrupted" notice follows it, and the turn is over without words. Or a turn
		// that ended with a turn_duration only (#4895) or was followed by another request: it took its turn and is over.
		// Only once all of a folded run's messages are in (a later one's turn is still to come; one only queued behind
		// this wordless turn does not count, #4895), and not for an API error Claude Code is still retrying (the turn
		// goes on).
		why := Stopped(tail)
		lastTurn := tail
		if start := lastTurnStart(tail); start > 0 {
			lastTurn = tail[start:]
		}
		if (bounded || why != "" || hasTurnDuration(lastTurn)) && !retrying(lastTurn) && !tail[0].Queued {
			if _, _, all, _ := runAnswerTail(r, notQueued(kept)); all {
				return Reading{Found: true, Last: after, History: history, Rescanned: rescan, Stopped: why}, firstTo, true, nil
			}
		}
		return Reading{Last: after, History: history, Rescanned: rescan}, firstTo, allFound, nil
	}
	var out []string
	for _, it := range answer {
		text := it.Text
		if it.FullSize > 0 {
			if full, err := src.Full(ctx, it.ID); err == nil && full.Text != "" {
				text = full.Text
			}
		}
		out = append(out, TrimAnswer(text))
	}
	words := endsInWords(tail)
	return Reading{
		Answer:    strings.Join(out, "\n\n"),
		Found:     true,
		Last:      after,
		History:   history,
		Rescanned: rescan,
		Stopped:   Stopped(tail),
		Words:     words,
		Completed: words && lastTurnCompleted(tail),
	}, firstTo, true, nil
}

// findRescan locates a named run's message during a full rescan from seq 0 after a history change or seq shrink.
// Runs with MsgIDs match only by exact client_msg_id so older turns with the same text cannot false-match. Probe-only
// runs require items at or before r.Base to carry no client_msg_id and a timestamp at or after r.WaitFrom().
func findRescan(r *Run, items []proto.Item, holds func(proto.Item) bool) (int, bool) {
	if len(r.MsgIDs) > 0 {
		for i, it := range items {
			if it.ClientMsgID != "" && slices.Contains(r.MsgIDs, it.ClientMsgID) {
				return i, true
			}
		}
		return 0, false
	}
	if r.Probe == "" {
		return 0, false
	}
	waitFrom := r.WaitFrom()
	for i, it := range items {
		if it.Role != "user" || it.Kind != proto.KindText || it.ClientMsgID != "" {
			continue
		}
		if it.Seq <= r.Base && (waitFrom.IsZero() || it.TS.IsZero() || it.TS.Before(waitFrom)) {
			continue
		}
		if holds(it) {
			return i, true
		}
	}
	return 0, false
}

func allMsgIDsPresent(ids []string, items []proto.Item) bool {
	if len(ids) == 0 {
		return true
	}
	need := make(map[string]bool, len(ids))
	for _, id := range ids {
		need[id] = true
	}
	for _, it := range items {
		if it.ClientMsgID != "" {
			delete(need, it.ClientMsgID)
		}
	}
	return len(need) == 0
}

func isSupervisionTurnStart(it proto.Item) bool {
	return it.Role == "user" && it.Kind == proto.KindText && !it.Queued &&
		it.Source != nil && it.Source.Kind == proto.SourceSupervision
}

// isContinuationTurnStart reports whether it is a hub/manager continuation or wake for the current turn
// (transient error auto-continue, usage-limit continue, external/CI wake, or work-card answer) rather than
// a separate user or channel request.
func isContinuationTurnStart(it proto.Item) bool {
	if it.Role != "user" || it.Kind != proto.KindText || it.ToolUseID != "" {
		return false
	}
	if it.Source != nil && it.Source.Kind == proto.SourceAutoContinue {
		return true
	}
	if it.Injected != nil && it.Injected.Kind == proto.InjectedFollowup {
		switch it.Injected.State {
		case "wake", "limit_continue", "limit_fallback":
			return true
		}
	}
	if strings.HasPrefix(it.ClientMsgID, "model-retry:") ||
		strings.HasPrefix(it.ClientMsgID, "work-wake:") ||
		strings.HasPrefix(it.ClientMsgID, "work-answer:") {
		return true
	}
	return isCIWakeItem(it)
}

func isCIWakeItem(it proto.Item) bool {
	if !isCIWakeID(it.ClientMsgID) {
		return false
	}
	return strings.Contains(it.Text, "<persona-wake>") || strings.Contains(it.Text, "⏰（Persona 叫醒你") // i18n-ignore: match legacy wake marker
}

func isCIWakeID(id string) bool {
	hexPart, ok := strings.CutPrefix(id, "ci-")
	if !ok || len(hexPart) != 64 {
		return false
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// trimRunPart ends a run's transcript span before the next request. A standalone run can also be separated by an
// untagged user input unless the run is following continuation turns. Explicit manager continuations and wakes
// remain within the current span, while supervision turns and separate requests bound it. Folded parts retain the
// legacy handling of untagged inputs within a known part.
func trimRunPart(items []proto.Item, standalone bool) []proto.Item {
	for i := 1; i < len(items); i++ {
		it := items[i]
		if isSupervisionTurnStart(it) {
			return items[:i]
		}
		if isContinuationTurnStart(it) {
			continue
		}
		if it.ClientMsgID != "" {
			if it.ClientMsgID != items[0].ClientMsgID {
				return items[:i]
			}
			continue // another block of the same input
		}
		if standalone && isTurnInput(it) && (it.Seq == 0 || it.Seq != items[0].Seq) {
			return items[:i]
		}
	}
	return items
}

// runAnswerTail returns the answer and its final turn's span, whether all of r's messages are present, and whether
// a later request bounded the final span. The boundary also closes a turn that ended without words.
func runAnswerTail(r *Run, items []proto.Item) (answer, tail []proto.Item, all, bounded bool) {
	if len(r.MsgIDs) < 2 && !(r.Head && len(r.MsgIDs) == 1) {
		if r.Head {
			// It started the conversation without a client message ID. Its first input is at the head.
			if start := slices.IndexFunc(items, isTurnInput); start >= 0 {
				items = items[start:]
			}
		}
		if r.Head || len(r.MsgIDs) == 1 || r.Probe != "" {
			tail := trimRunPart(items, !r.FollowContinuations)
			return Answer(tail), tail, true, len(tail) < len(items)
		}
		return Answer(items), items, true, false
	}
	ours := map[string]bool{}
	for _, id := range r.MsgIDs {
		ours[id] = true
	}
	var parts [][]proto.Item
	seen, cur, ids := map[string]bool{}, "", false
	for _, it := range items {
		ids = ids || it.ClientMsgID != ""
		if ours[it.ClientMsgID] && it.ClientMsgID != cur || len(parts) == 0 {
			if ours[it.ClientMsgID] {
				cur, seen[it.ClientMsgID] = it.ClientMsgID, true
			}
			parts = append(parts, nil)
		}
		parts[len(parts)-1] = append(parts[len(parts)-1], it)
	}
	if !ids {
		tail := trimRunPart(items, false)
		return Answer(tail), tail, true, len(tail) < len(items)
	}
	if len(seen) < len(ours) {
		return nil, nil, false, false // one of its messages is not in the conversation yet
	}
	for i, p := range parts {
		tail = trimRunPart(p, false)
		bounded = len(tail) < len(p)
		if i < len(parts)-1 && !endsInWords(tail) {
			continue
		}
		answer = append(answer, Answer(tail)...)
	}
	return answer, tail, true, bounded
}

// UnrelatedHeldTurn reports whether items contain ordinary user input. A held run already answered its only channel
// message, so any such input after its base belongs to another turn, even when a background wake appears earlier.
// Background notices and tool results are not ordinary user input. Tool-result images carry the user role too;
// their ToolUseID distinguishes them from photos the owner sent.
func UnrelatedHeldTurn(items []proto.Item) bool {
	for _, it := range items {
		if it.Role == "user" && (it.Kind == proto.KindText || it.Kind == proto.KindImage && it.ToolUseID == "") {
			return true
		}
	}
	return false
}

// endsInWords: the last of items that says anything is the assistant's text (a turn that ended with its answer).
func endsInWords(items []proto.Item) bool {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		// The line a turn ends with (its duration) and a compaction say nothing of how it ended (as in Stopped).
		case it.Kind == proto.KindThinking, isTurnDuration(it), it.Kind == proto.KindText && strings.TrimSpace(it.Text) == "",
			it.Kind == proto.KindNotice && it.Task == nil && compaction(it):
			continue
		case it.Role == "assistant" && it.Kind == proto.KindText:
			return true
		}
		return false
	}
	return false
}

// retrying: the last notice in items is an API error Claude Code is still retrying (read on the whole text: Stopped
// clips it).
func retrying(items []proto.Item) bool {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Kind == proto.KindNotice && !compaction(items[i]) { // as Stopped skips them
			return strings.HasSuffix(strings.TrimSpace(items[i].Text), transcript.APIRetrying)
		}
	}
	return false
}

func isTurnDuration(it proto.Item) bool {
	return it.TurnDuration != nil || it.Kind == "turn_duration"
}

// hasTurnDuration: items has a whole-turn duration recorded (a turn that finished, words or not).
func hasTurnDuration(items []proto.Item) bool {
	return slices.ContainsFunc(items, isTurnDuration)
}

func isTurnInput(it proto.Item) bool {
	return it.Role == "user" && !it.Queued && it.ToolUseID == "" && (it.Kind == proto.KindText || it.Kind == proto.KindImage)
}

// lastTurnStart returns the index of the last user input item starting a turn in items, or -1 when items carry none.
func lastTurnStart(items []proto.Item) int {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if !isTurnInput(it) {
			continue
		}
		if it.Kind == proto.KindImage {
			if i > 0 && items[i-1].Seq == it.Seq && items[i-1].Role == "user" && items[i-1].Kind == proto.KindText {
				continue
			}
		}
		return i
	}
	return -1
}

// lastTurnCompleted reports whether the last answered turn in items has a closing turn_duration marker belonging to
// that turn. Durations from earlier turns or injected supervision turns do not count.
func lastTurnCompleted(items []proto.Item) bool {
	if !endsInWords(items) {
		return false
	}
	start := lastTurnStart(items)
	turn := items
	hasUser := false
	userID := ""
	if start >= 0 {
		if isSupervisionTurnStart(items[start]) {
			return false
		}
		hasUser = true
		userID = items[start].ID
		turn = items[start:]
	}
	lastText := -1
	for i := len(turn) - 1; i >= 0; i-- {
		if turn[i].Role == "assistant" && turn[i].Kind == proto.KindText && strings.TrimSpace(turn[i].Text) != "" {
			lastText = i
			break
		}
	}
	if lastText < 0 {
		return false
	}
	for i, it := range turn {
		if !isTurnDuration(it) {
			continue
		}
		if it.TurnDuration != nil && it.TurnDuration.UserItemID != "" {
			if hasUser {
				if userID != "" && it.TurnDuration.UserItemID == userID {
					return true
				}
				continue
			}
			if i > lastText {
				return true
			}
			continue
		}
		if i > lastText {
			return true
		}
	}
	return false
}

// notQueued is items without the messages queued mid-turn: where nothing was said, one of them may still get a turn
// of its own. Elsewhere a queued message counts as in (the agent took it in and answered it with the rest).
func notQueued(items []proto.Item) []proto.Item {
	return slices.DeleteFunc(slices.Clone(items), func(it proto.Item) bool { return it.Queued })
}
