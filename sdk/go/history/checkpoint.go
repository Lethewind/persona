package history

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// History imports and the host checkpoint reader share these records on disk.
var (
	ErrHistoryNotApproved          = errors.New("history plan not approved")
	ErrHistoryReadChanged          = errors.New("history: page selection changed")
	ErrHistorySelectionUnavailable = errors.New("history selection unavailable")
	ErrReadOnly                    = errors.New("the knowledge base is read-only")
	ErrSelection                   = errors.New("selection")
	ErrDownloadAborted             = errors.New("history: the download was aborted")
)

const SearchIndexDir = ".search"

// History modes of a chat (Chat.HistoryMode, HistoryState.Mode).
const (
	HistoryFull       = "full"   // every message
	HistoryAnchorMode = "anchor" // windows around anchors (AnchorFilter), the gaps marked by an omission line
)

// States of a chat's import (HistoryState.State).
const (
	HistoryRunning = "running" // under way; a restart goes on from Cursor
	HistoryDone    = "done"    // reached the start of the conversation or the text retention
	// HistoryPaused: stopped by a temporary failure (pacing, a timeout, the source not ready) or by hand; goes on later.
	HistoryPaused = "paused"
	// HistoryError: a failure that will not pass by itself (the source refused, the login expired); not retried until
	// a person looks.
	HistoryError = "error"
	// HistoryUnreadable: the conversation cannot be read any more (left or dissolved: the source answers not found).
	// Permanent, skipped, and not a failure.
	HistoryUnreadable = "unreadable"
	// HistoryDeferred: the source can read the conversation but not the next range in its current read mode (for
	// example, a local-only mode and a gap that needs a remote read). The cursor and position state are kept and
	// the conversation is not done; it is tried again when the source's read mode changes or a person requeues it.
	HistoryDeferred = "deferred"
)

// HistoryChatID identifies the original conversation before filename normalization.
type HistoryChatID string

// HistoryState is how far a chat's import got, kept in history/state/<chat id>.json so a run goes on after a restart.
type HistoryState struct {
	// Connector and SourceID identify the original conversation even when two raw IDs normalize to the same filename.
	Connector string        `json:"connector,omitempty"`
	SourceID  HistoryChatID `json:"source_id,omitempty"`
	Source    string        `json:"source,omitempty"` // the chat's source, so forgetting it finds the file (ForgetSource)
	Mode      string        `json:"mode"`
	Cursor    string        `json:"cursor,omitempty"` // the source's position to read on from (backwards)
	// Read and Written: messages read from the source, and lines that went into the day files (Written counts only
	// what was new: a page read twice adds nothing).
	Read    int `json:"read"`
	Written int `json:"written"`
	// Deferred counts pages that answered deferred while reading this conversation. DeferredReason is the source's
	// stable code from the latest one, and DeferredFill the read mode then reported ("" if unknown).
	Deferred       int    `json:"deferred,omitempty"`
	DeferredReason string `json:"deferred_reason,omitempty"`
	DeferredFill   string `json:"deferred_fill,omitempty"`
	// Retry state belongs to this checkpoint. RetryLast is the previous estimate, Stalls counts
	// consecutive non-decreases, ZeroYieldRetries counts consecutive deferred retry answers with no
	// committed message output (bounding empty crawls even when RetryLast keeps decreasing), and
	// Retries bounds oscillation even across process restarts.
	RetryLast        int64     `json:"retry_last,omitempty"`
	Stalls           int       `json:"stalls,omitempty"`
	ZeroYieldRetries int       `json:"zero_yield_retries,omitempty"`
	Retries          int       `json:"retries,omitempty"`
	RetryAt          time.Time `json:"retry_at,omitzero"`
	State            string    `json:"state"`
	LastError        string    `json:"last_error,omitempty"`
	UpdatedAt        time.Time `json:"updated_at"`
	// Filter: an anchor import's filter between pages (AnchorFilter.State), so it resumes mid-window.
	Filter *AnchorFilterState `json:"filter,omitempty"`
	// Positions: an anchor import that reads windows by position around anchors a source's search found.
	Positions *PositionState `json:"positions,omitempty"`
	// Plan is what the read covers (the selection's ReadPlan, its days bounded by the source's back_days): the
	// narrowest plan it ran under, so a finished read is taken up again only when the selection asks for more.
	Plan *ReadPlan `json:"plan,omitempty"`
}

// PositionState is how far an anchor import by position got, for a source whose positions are consecutive numbers
// and that can search for the anchors: the chat's anchors,
// the positions read so far, the times of the messages at the windows' edges (to stamp the omission lines), and the
// calendar years the search found nothing in, which are read backwards through an AnchorFilter afterwards (with
// HistoryState.Cursor and Filter).
type PositionState struct {
	Anchors []PositionAnchor `json:"anchors,omitempty"`
	// Dropped: mention-only anchor positions excluded by selection rules (such as bot senders or @all mentions)
	// after reading their full messages, sorted and deduplicated so incremental anchor syncs never re-insert them.
	Dropped []int64 `json:"dropped,omitempty"`
	// Have: the position ranges read so far, merged ([least, most], inclusive).
	Have [][2]int64 `json:"have,omitempty"`
	// Edges: the time of the message at a window's edge, by its position.
	Edges map[int64]time.Time `json:"edges,omitempty"`
	// WindowsDone: every window is read and the gaps between them are marked.
	WindowsDone bool `json:"windows_done,omitempty"`
	// Fallback: the uncovered years still to read backwards, newest first; Year is the one the filter is in.
	Fallback []int `json:"fallback,omitempty"`
	Year     int   `json:"year,omitempty"`
	// Start: the time of the conversation's first message (position 0), once read; Probed: asked for once, so a
	// conversation that does not say is not asked again.
	Start  time.Time `json:"start,omitzero"`
	Probed bool      `json:"probed,omitempty"`
}

// PositionAnchor is one anchor of a chat: its position and time, and whether the owner sent it (the mine rule's
// context is read around it) or it only mentions the owner (only the message itself is kept).
type PositionAnchor struct {
	Pos  int64     `json:"pos"`
	At   time.Time `json:"at,omitzero"`
	Mine bool      `json:"mine,omitempty"`
	// MentionChecked records that the full message passed the mention exclusions.
	// A covered position alone cannot establish this for a later search hit.
	MentionChecked bool `json:"mention_checked,omitempty"`
}

// Finished: the import of the chat is over and is not taken up again by itself.
func (st HistoryState) Finished() bool {
	return st.State == HistoryDone || st.State == HistoryError || st.State == HistoryUnreadable
}

// AnchorFilterState is an AnchorFilter between pages (HistoryState.Filter).
type AnchorFilterState struct {
	// Ring: the messages newer than the one read last that are not kept (yet), newest first, at most the largest
	// span: they are kept if an anchor comes within that span.
	Ring []SourceMessage `json:"ring,omitempty"`
	// Older: how many more messages are kept on the older side of the last owner (mine-class) anchor. It is the
	// original single counter and stays JSON-compatible with state files written before the second anchor class.
	Older int `json:"older,omitempty"`
	// OlderMention: how many more messages are kept on the older side of the last mention-class anchor. It is an
	// independent counter so overlapping mine and mention windows never truncate each other; a message in both
	// remaining ranges is reported to both near callbacks.
	OlderMention int `json:"older_mention,omitempty"`
	// Omitted and OmittedAt: the messages of the current gap left out so far, and the time of the oldest of them.
	Omitted   int       `json:"omitted,omitempty"`
	OmittedAt time.Time `json:"omitted_at,omitzero"`
	// Windows: anchors' windows kept so far (merged ones count once); Kept: messages kept on their own (Keep). Read,
	// Dropped: messages pushed, and left out.
	Windows int `json:"windows,omitempty"`
	Kept    int `json:"kept,omitempty"`
	Read    int `json:"read,omitempty"`
	Dropped int `json:"dropped,omitempty"`
}

// Clean is the state without what must not be written to disk: senders' identity hints are raw and kept in memory
// only (SourceMessage), so buffered messages are kept without them.
func (st AnchorFilterState) Clean() AnchorFilterState {
	if len(st.Ring) == 0 {
		return st
	}
	st.Ring = slices.Clone(st.Ring)
	for i := range st.Ring {
		st.Ring[i].SenderHandles = nil
	}
	return st
}

// ReadPlan is what reading a chat needs (the history import's plan; daily ingestion reads what a connector sends).
type ReadPlan struct {
	// Read: some rule that can match one of its messages stores it. Not read: nothing of it is stored at all.
	Read bool `json:"read,omitempty"`
	// Whole: a plain message is stored (the chat's rule, or a per-item store), so the whole chat is read.
	Whole bool `json:"whole,omitempty"`
	// Personal: only what the personal rules keep is stored (Read without Whole): the owner's messages (Mine, with
	// MineContext on each side) and the ones that mention them (Mentions).
	Personal bool `json:"personal,omitempty"`
	Mine     bool `json:"mine,omitempty"`
	Mentions bool `json:"mentions,omitempty"`
	// Context is how many messages are read on each side of the owner's (the mine rule's context, with Mine).
	Context int `json:"context,omitempty"`
	// MentionContext is how many messages are read on each side of one that mentions the owner (the mentions rule's
	// context, with Mentions); zero means only the mentioned message itself.
	MentionContext int `json:"mention_context,omitempty"`
	// IgnoreBotSenders is the mentions rule's sender filter as the plan resolves it for the chat's source: true when
	// the effective mentions rule excludes bot/agent senders. It is part of the read fingerprint: turning the filter
	// off again (bot/agent mentions back in) grows the mention anchor set and its windows, so Wider reports it. Old
	// plans and history states omit the field and restore false (the historical behavior: every reported mention
	// counts); enabling the filter is a narrowing and never widens.
	IgnoreBotSenders bool `json:"ignore_bot_senders,omitempty"`
	// Days is how far back anything of it can be stored (the most days of the rules that can store its messages).
	Days int `json:"days,omitempty"`
}

// Wider says p reads something q does not: a chat q left unread, a whole chat q read only around the owner's
// messages, a kind of personal message q did not look for, more around the owner's or a mention anchor's messages,
// bot/agent mention senders q excluded, or further back.
func (p ReadPlan) Wider(q ReadPlan) bool {
	switch {
	case !p.Read:
		return false
	case !q.Read, p.Whole && !q.Whole:
		return true
	case q.Whole:
		return p.Days > q.Days
	}
	return p.Mine && !q.Mine ||
		p.Mentions && !q.Mentions ||
		p.Mine && p.Context > q.Context ||
		p.Mentions && p.MentionContext > q.MentionContext ||
		// q's plan ignored bot/agent senders and p reads them again: the mention anchor set grows. This
		// bit belongs to the mentions read only: a plan with Mentions=false (for example a chat read only
		// by the mine rule) never filtered mention senders, so toggling the flag there must not widen.
		// The reverse (p enables the filter and narrows) is not wider; the zero value on old records means
		// "no filter".
		p.Mentions && !p.IgnoreBotSenders && q.IgnoreBotSenders ||
		p.Days > q.Days
}

// TypeOmitted is the type of an omission line (OmissionLine) among the messages an anchor import writes.
const TypeOmitted = "PERSONA_OMITTED"

// omissionSender is the sender an omission line is written with: no one.
const omissionSender = "·"

// OmissionLine is the line that marks n messages an anchor import left out, stamped at time at so it sorts into the
// gap (AnchorFilter stamps it with the oldest message left out). For callers that build windows themselves, e.g. by
// position around anchors a source's search found.
func OmissionLine(at time.Time, n int) SourceMessage {
	return SourceMessage{Type: TypeOmitted, SenderName: omissionSender, At: at,
		Text: fmt.Sprintf("[……此处省略 %d 条]", n)} // i18n-ignore: archive data
}
