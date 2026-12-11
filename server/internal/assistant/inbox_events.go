package assistant

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxage"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Inbox events, phase 1 (docs/assistant/inbox.md "Events and handling chain"): an item is an event. Besides what it always had it
// keeps its handling chain (chain: the key calls in time order, recorded by the program where they happen; the sole exception is
// reported, a processing conversation's unverified statement that it or an Agent did something, drawn as "assistant says"), whether
// it is urgent, the manager's recap, the processing conversation bound to it (handling),
// at most one suggestion, and the items it is related to across atoms. Its section (status) is computed from those.

// Item statuses (InboxItem.Status, listed for open items only).
const (
	StatusAction  = "action"  // "Needs you"
	StatusWorking = "working" // "In progress"
	StatusFYI     = "fyi"     // "FYI"
	StatusNoise   = "noise"   // "Folded"
)

// Chain entry kinds (InboxChainEntry.Kind).
const (
	ChainReceived    = "received"
	ChainMerged      = "merged" // rows merged by hand, or split again (inbox_merge.go)
	ChainTriaged     = "triaged"
	ChainHandling    = "handling"
	ChainSent        = "sent"
	ChainAgent       = "agent"
	ChainConfirmed   = "confirmed"
	ChainRejected    = "rejected"
	ChainInstructed  = "instructed"
	ChainSelfReplied = "self_replied"
	ChainFailed      = "failed"
	ChainConcluded   = "concluded"
	ChainDone        = "done" // filed (by the user, read elsewhere, the manager): not in the contract's table, drawn generically
	// Following up (docs/assistant/inbox.md "Following up"): drawn from text with a generic icon by apps from before.
	ChainReopened     = "reopened"      // new messages reopened a handled event
	ChainWaiting      = "waiting"       // the processing conversation waits on the other side, until a time to look again
	ChainCheck        = "check"         // it was looked at again when that time came
	ChainAgentStopped = "agent_stopped" // an Agent started for it stopped, with its last words
	ChainReported     = "reported"      // a step the assistant or an Agent says it took, which the program did not see
)

// Where a chain entry's step happened (InboxChainEntry.Via): a source's id (the item's Source, or another source's),
// or one of these. Absent on entries from before: the apps go by the kind.
const (
	ViaAgent     = "agent"     // an Agent session
	ViaAssistant = "assistant" // the manager or its processing conversation
	ViaUser      = "user"      // the user, in Persona
)

// DoneByMuted is a done chain entry's By value for filing by a mute. It is not a done_by value: muted items keep done_by "read".
const DoneByMuted = "muted"

const (
	chainMax         = 50  // entries kept, the newest
	chainMessagesMax = 10  // messages a received entry carries
	chainMessageText = 200 // characters of one
	recapMax         = 600
)

// Link types of a chain entry.
const (
	LinkSource  = "source"
	LinkSession = "session"
	LinkItem    = "item"
	LinkTodo    = "todo" // a to-do the row was turned into (inbox_todo.go, #6480)
)

// InboxChainEntry is one key call on an event.
type InboxChainEntry struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
	// TurnAt is the node's session activity time (the transcript's last activity), written only on agent_stopped.
	// At stays hub-side and nondecreasing for display; the once-per-stop check compares only TurnAt with the node's time.
	TurnAt   *time.Time          `json:"turn_at,omitempty"`
	Kind     string              `json:"kind"`
	Text     string              `json:"text"`
	Edited   bool                `json:"edited,omitempty"`
	Detail   string              `json:"detail,omitempty"`
	Count    int                 `json:"count,omitempty"`
	Sender   string              `json:"sender,omitempty"`
	Messages []InboxChainMessage `json:"messages,omitempty"`
	Link     *InboxChainLink     `json:"link,omitempty"`
	Via      string              `json:"via,omitempty"`
	// By is how a done entry filed the item, as a value rather than words: a done_by, or "muted" (filed by a mute,
	// whose done_by is read). The state key tells done_muted from done_read by it.
	By string `json:"by,omitempty"`
}

// InboxChainMessage is one message of a received batch.
type InboxChainMessage struct {
	Sender string     `json:"sender,omitempty"`
	Text   string     `json:"text"`
	At     *time.Time `json:"at,omitempty"`
}

// InboxChainLink is where tapping an entry goes.
type InboxChainLink struct {
	Type      string `json:"type"`
	Position  string `json:"position,omitempty"`
	UID       uint32 `json:"uid,omitempty"`
	URL       string `json:"url,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	ID        string `json:"id,omitempty"`
}

// InboxRelated is another item related to this one across atoms (another chat, another source): listed so the apps
// jump to it; each goes its own way.
type InboxRelated struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Source string `json:"source"`
}

// chainAdd appends an entry stamped with the next id, keeping the newest chainMax. An item from before chains (none
// yet, but messages and a tier) gets its two synthesized entries first, so they don't vanish. The item changed, so
// GET /api/v1/inbox encodes it again (inbox_list_memo.go): many changes put an entry here and make a call before they
// save, or never save (a reply kept open). Under b.mu.
func (b *inboxBook) chainAdd(it *InboxItem, e InboxChainEntry) {
	delete(b.listMemo.kept, it.ID)
	if len(it.Chain) == 0 && e.Kind != ChainReceived {
		it.Chain = synthesizedChain(b.userLang(), it)
		it.ChainSeq = len(it.Chain)
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	it.ChainSeq++
	e.ID = "c" + strconv.Itoa(it.ChainSeq)
	it.Chain = append(it.Chain, e)
	if n := len(it.Chain); n > chainMax {
		start := n - chainMax
		instruction := -1
	scan:
		for i := n - 1; i >= 0; i-- {
			switch it.Chain[i].Kind {
			case ChainConfirmed, ChainRejected:
				break scan // a later owner decision consumed every earlier instruction
			case ChainInstructed:
				instruction = i
				break scan
			}
		}
		if instruction >= 0 && instruction < start {
			// Reported progress must not evict the owner instruction that a still-current replacement relies on. Keep that
			// one older entry plus the newest entries; a later owner decision or instruction makes it ordinary history again.
			kept := make([]InboxChainEntry, 0, chainMax)
			kept = append(kept, it.Chain[instruction])
			kept = append(kept, it.Chain[n-chainMax+1:]...)
			it.Chain = kept
		} else {
			it.Chain = slices.Clone(it.Chain[start:])
		}
	}
}

// synthesizedChain is what an item from before chains shows: received and triaged, from its fields.
func synthesizedChain(l i18n.Lang, it *InboxItem) []InboxChainEntry {
	if it.Count == 0 && it.Last == "" {
		return nil
	}
	recv := InboxChainEntry{ID: "c1", At: it.StartedAt.UTC(), Kind: ChainReceived, Count: max(it.Count, 1), Sender: it.Sender,
		Link: firstLink(it), Via: it.Source}
	recv.Text = receivedText(l, it, recv.Count, recv.Sender)
	out := []InboxChainEntry{recv}
	if it.Tier != "" {
		at := it.UpdatedAt.UTC()
		if at.Before(recv.At) {
			at = recv.At
		}
		t := triagedEntry(l, it)
		t.ID, t.At = "c2", at
		out = append(out, t)
	}
	return out
}

// listedChain is the chain as listed: an item from before chains gets its synthesized entries (loadInbox gives
// them in the user's language; one made since always has a received entry). A conclusion has no link (it expands
// inline): one stored with the conversation's link before is listed without it.
func listedChain(it *InboxItem) []InboxChainEntry {
	if len(it.Chain) == 0 {
		return synthesizedChain(i18n.Default, it)
	}
	out := slices.Clone(it.Chain)
	for i := range out {
		out[i].TurnAt = nil // node-side dedup bookkeeping, never sent to the apps
		if out[i].Kind == ChainConcluded {
			out[i].Link = nil
		}
	}
	return out
}

func tierWord(l i18n.Lang, tier string) string {
	switch tier {
	case TierFYI, TierNoise:
		return i18n.T(l, "assistant-inbox_chain.tier_"+tier)
	}
	return i18n.T(l, "assistant-inbox_chain.tier_action")
}

func triagedEntry(l i18n.Lang, it *InboxItem) InboxChainEntry {
	tier := tierWord(l, it.Tier)
	key := inboxautoagent.TriagedChainKey(it.Tier, it.Urgent, it.ResponseTier)
	e := InboxChainEntry{Kind: ChainTriaged, Text: i18n.T(l, key, i18n.Args{"tier": tier}), Detail: tier, Via: ViaAssistant}
	if r := strings.TrimSpace(it.Reason); r != "" {
		e.Detail = i18n.T(l, "assistant-inbox_chain.triaged_detail", i18n.Args{"tier": tier, "reason": r})
	}
	return e
}

// noteTriaged records that the item was sorted at its current content. A re-triage that lands on the same tier (and
// urgency) adds nothing: the chain holds key calls, not every pass. Under b.mu.
func (b *inboxBook) noteTriaged(it *InboxItem) {
	for i := len(it.Chain) - 1; i >= 0; i-- {
		e := it.Chain[i]
		if e.Kind == ChainTriaged {
			if e.Text == triagedEntry(b.userLang(), it).Text {
				return
			}
			break
		}
	}
	b.chainAdd(it, triagedEntry(b.userLang(), it))
}

func receivedText(l i18n.Lang, it *InboxItem, count int, sender string) string {
	key := "assistant-inbox_chain.received"
	if it.Mail != nil {
		key = "assistant-inbox_chain.received_mail"
	}
	if sender != "" {
		key += "_from"
	}
	return i18n.T(l, key, i18n.Args{"count": count, "sender": sender})
}

// firstLink is where the item's first message is in its source.
func firstLink(it *InboxItem) *InboxChainLink {
	switch {
	case it.Lark != nil && it.Lark.StartPosition != "":
		return &InboxChainLink{Type: LinkSource, Position: it.Lark.StartPosition}
	case it.Mail != nil && len(it.Mail.UIDs) > 0:
		return &InboxChainLink{Type: LinkSource, UID: it.Mail.UIDs[0]}
	}
	return sourceLink(it)
}

// sourceLink is the item's own source page, at its URL when it has one.
func sourceLink(it *InboxItem) *InboxChainLink {
	l := &InboxChainLink{Type: LinkSource}
	switch {
	case it.Connector != nil && it.Connector.URL != "":
		l.URL = it.Connector.URL
	case it.Doc != nil && it.Doc.URL != "":
		l.URL = it.Doc.URL
	}
	return l
}

// inboxSeen is what an item held before a collection moved it: received entries say what came in since.
type inboxSeen struct {
	last  string
	count int
	uids  []uint32
}

func seenOf(it *InboxItem) inboxSeen {
	s := inboxSeen{last: it.Last, count: it.Count}
	if it.Mail != nil {
		s.uids = slices.Clone(it.Mail.UIDs)
	}
	return s
}

// noteReceived records the batch that just came into the item (its Last moved from prev's). A batch immediately after
// another received batch merges into that entry: its count and messages join the earlier ones, its time becomes the
// entry's, and the entry keeps the first batch's id and link. messages, when the caller has them (mail), are the
// batch's; else they are read from the item. Under b.mu.
func (b *inboxBook) noteReceived(it *InboxItem, prev inboxSeen, messages []InboxChainMessage, sourceEvent ...string) {
	// Only this message's event (captureExternalInbox, below) carries the full text; later ones match on the preview.
	defer func() { it.lastText, it.lastTextOf = "", "" }()
	if it.Last == prev.last && prev.last != "" {
		return
	}
	// followMerged consumes this per-round fact before the next collection. Unlike a timestamp comparison with the
	// survivor, it proves that this member itself advanced even when its source event is older than the survivor's.
	it.receivedInCollection = true
	b.captureExternalInbox(it, sourceEvent)
	fresh := prev.last == "" && len(it.Chain) == 0
	n := it.Count - prev.count
	if fresh {
		n = it.Count
	}
	n = max(n, 1)
	e := InboxChainEntry{Kind: ChainReceived, Count: n, Sender: it.Sender, At: it.UpdatedAt.UTC(), Via: it.Source}
	if e.At.IsZero() || e.At.After(time.Now().Add(time.Minute)) {
		e.At = time.Now().UTC()
	}
	if len(it.Chain) > 0 && e.At.Before(it.Chain[len(it.Chain)-1].At) {
		e.At = it.Chain[len(it.Chain)-1].At
	}
	e.Text = receivedText(b.userLang(), it, n, e.Sender)
	switch {
	case it.Lark != nil:
		e.Link = &InboxChainLink{Type: LinkSource, Position: batchStart(it, prev, n, fresh)}
	case it.Mail != nil:
		e.Link = &InboxChainLink{Type: LinkSource}
		for _, uid := range it.Mail.UIDs {
			if !slices.Contains(prev.uids, uid) {
				e.Link.UID = uid
				break
			}
		}
		if e.Link.UID == 0 && len(it.Mail.UIDs) > 0 {
			e.Link.UID = it.Mail.UIDs[len(it.Mail.UIDs)-1]
		}
	default:
		e.Link = sourceLink(it)
	}
	if messages == nil {
		messages = contextMessages(it.Context, n)
	}
	if len(messages) == 0 && strings.TrimSpace(it.Preview) != "" && n == 1 {
		messages = []InboxChainMessage{{Sender: it.Sender, Text: clip(oneLine(it.Preview), chainMessageText)}}
	}
	if len(messages) > chainMessagesMax {
		messages = messages[len(messages)-chainMessagesMax:]
	}
	e.Messages = messages
	if len(it.Chain) > 0 {
		last := &it.Chain[len(it.Chain)-1]
		if last.Kind == ChainReceived {
			delete(b.listMemo.kept, it.ID)
			last.Count += e.Count
			last.At = e.At
			if last.Sender != e.Sender {
				last.Sender = ""
			}
			last.Text = receivedText(b.userLang(), it, last.Count, last.Sender)
			last.Via = e.Via
			last.Messages = append(slices.Clone(last.Messages), e.Messages...)
			if len(last.Messages) > chainMessagesMax {
				last.Messages = last.Messages[len(last.Messages)-chainMessagesMax:]
			}
			return
		}
	}
	b.chainAdd(it, e)
}

func batchStart(it *InboxItem, prev inboxSeen, n int, fresh bool) string {
	return inboxview.LarkBatchStart(it.Lark.StartPosition, it.Last, prev.last, n, fresh)
}

func contextMessages(context string, n int) []InboxChainMessage {
	pairs := inboxview.ParseContextMessages(context, n, chainMessageText)
	if len(pairs) == 0 {
		return nil
	}
	out := make([]InboxChainMessage, len(pairs))
	for i, p := range pairs {
		out[i] = InboxChainMessage{Sender: p[0], Text: p[1]}
	}
	return out
}

// file files an item (done_by by) and records it on the chain. Under b.mu.
func (b *inboxBook) file(it *InboxItem, at time.Time, by string) {
	it.done(at, by)
	key := ""
	switch by {
	case "user":
		key = "done_user"
	case "dismissed":
		key = "done_dismissed"
	case inboxage.Reason:
		key = NowDoneAgedOut
	case "read":
		key = "done_read"
	case doneByManager:
		key = "done_manager"
	case "superseded":
		key = NowDoneSuperseded
	}
	if key != "" {
		b.chainAdd(it, InboxChainEntry{Kind: ChainDone, At: at.UTC(), Text: i18n.T(b.userLang(), "assistant-inbox_chain."+key), By: by})
	}
}

// doneByManager is done_by for an item the manager concluded needs nothing.
const doneByManager = "manager"

// hasChainEventAt checks which event produced a recorded timestamp.
func (it *InboxItem) hasChainEventAt(kind string, at time.Time) bool {
	return slices.ContainsFunc(it.Chain, func(e InboxChainEntry) bool {
		return e.Kind == kind && e.At.Equal(at)
	})
}

// noteSelfReplied records that the user answered in the source itself, not through Persona. Under b.mu.
func (b *inboxBook) noteSelfReplied(it *InboxItem, at time.Time) {
	b.chainAdd(it, InboxChainEntry{Kind: ChainSelfReplied, At: at.UTC(),
		Text: i18n.T(b.userLang(), "assistant-inbox_chain.self_replied", i18n.Args{"source": b.sourceName(it.Source)}), Link: &InboxChainLink{Type: LinkSource}})
}

// noteSent records a message Persona sent for the item. Under b.mu.
func (b *inboxBook) noteSent(it *InboxItem, at time.Time) {
	key := "sent_reply"
	switch {
	case it.Lark != nil:
		key = "sent_lark"
	case it.Mail != nil:
		key = "sent_mail"
	case it.Doc != nil, it.Moment != nil, it.Connector != nil:
		key = "sent_comment"
	}
	b.chainAdd(it, InboxChainEntry{Kind: ChainSent, At: at.UTC(), Text: i18n.T(b.userLang(), "assistant-inbox_chain."+key), Link: sentLink(it)})
	it.HandedDrafts, it.HandedCards = nil, nil // a draft handed the composer is the next send's at most, never a later one's (#28305)
}

// sentLink is where a sent message is: Feishu's at the end of the chat (where a reply lands), else the source.
func sentLink(it *InboxItem) *InboxChainLink {
	if it.Mail != nil && len(it.Mail.UIDs) > 0 {
		return &InboxChainLink{Type: LinkSource, UID: it.Mail.UIDs[len(it.Mail.UIDs)-1]}
	}
	if it.Lark != nil && it.Last != "" {
		return &InboxChainLink{Type: LinkSource, Position: it.Last}
	}
	return sourceLink(it)
}

// noteHandling records that a processing conversation took the item. Under b.mu.
func (b *inboxBook) noteHandling(it *InboxItem, machineID, sessionID string, reused ...bool) {
	for _, e := range it.Chain { // one entry per conversation
		if e.Kind == ChainHandling && e.Link != nil && e.Link.SessionID == sessionID {
			return
		}
	}
	key := "assistant-inbox_chain.handling"
	if len(reused) > 0 && reused[0] {
		key = "assistant-inbox_chain.handling_reused"
	}
	b.chainAdd(it, InboxChainEntry{Kind: ChainHandling, Text: i18n.T(b.userLang(), key),
		Link: &InboxChainLink{Type: LinkSession, MachineID: machineID, SessionID: sessionID}})
}

// atomOf is the item's atom: the source's stable key of the thing (a chat, a mail thread, a PR), with its source.
func atomOf(it *InboxItem) string {
	switch {
	case it.Group != nil:
		return it.Group.Connector + "\x00" + it.Group.Thread
	case it.Connector != nil:
		return it.Source + "\x00" + it.Connector.Thread
	case it.Mail != nil:
		return "mail\x00" + it.Mail.folderKey() + "\x00" + it.Mail.Thread
	}
	return it.Source + "\x00" + migratedThread(it)
}

// relate records that a and c are related across atoms (each lists the other); same-atom pairs are not. Under b.mu.
func relate(a, c *InboxItem) bool {
	if a == nil || c == nil || a == c || atomOf(a) == atomOf(c) {
		return false
	}
	add := func(x, y *InboxItem) bool {
		for _, r := range x.Related {
			if r.ID == y.ID {
				return false
			}
		}
		if len(x.Related) >= 10 {
			return false
		}
		x.Related = append(x.Related, InboxRelated{ID: y.ID, Title: y.Title, Source: y.Source})
		return true
	}
	one, two := add(a, c), add(c, a)
	return one || two
}

// status is the section of an open item ("" for a done one): a suggestion to act on, a failure, or something urgent
// the manager is still preparing is "Needs you"; the manager or its agent working, or a confirmed action waiting for the
// other side, is "In progress"; else the tier's.
func (it *InboxItem) status() string {
	if !it.open() {
		return ""
	}
	if it.Tier == TierNoise {
		return StatusNoise
	}
	if s := it.Suggestion; s != nil && s.Kind != SuggestConclusion {
		return StatusAction
	}
	if h := it.Handling; h != nil && it.Suggestion == nil {
		switch h.State {
		case HandlingLooking, HandlingAgent:
			if it.Urgent {
				return StatusAction
			}
			return StatusWorking
		case HandlingWaiting:
			return StatusWorking
		case HandlingFailed:
			return StatusAction
		}
	}
	if it.Tier == TierFYI {
		return StatusFYI
	}
	return StatusAction
}

// handled protects active work and pending decisions when filing or applying rules.
func (it *InboxItem) handled() bool { return it.Suggestion != nil || it.handlingActive() }

func (it *InboxItem) handlingActive() bool {
	h := it.Handling
	return h != nil && (h.State == HandlingLooking || h.State == HandlingAgent || h.State == HandlingWaiting)
}

// handlesNewMessages requires a processing owner. A pending suggestion alone can only wait for the user.
func (it *InboxItem) handlesNewMessages() bool {
	a := it.Agent
	if a != nil && a.SessionID == "" && a.State == AgentDrafted && it.Handling != nil && it.Handling.State == HandlingLooking {
		return false // an older reply mirror took over the queue before it had a session
	}
	return it.handlingActive() || a != nil && a.SessionID != "" &&
		(it.Suggestion != nil || it.Handling == nil && (a.State == AgentRunning || a.State == AgentDrafted))
}
