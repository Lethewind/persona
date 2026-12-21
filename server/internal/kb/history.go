package kb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// Imported history: a chat's messages from before the live archive began, read backwards from a chat source and
// written into the day files where they belong (docs/assistant/knowledge.md "History import"). It is archive only: the
// lines are searchable, but they add nothing to Pending (no compression, tagging or project links), never move the
// live archive's Cursor or LastAt, and reach no inbox or reminder. What drives an import (which chats, how fast,
// when to stop) is the assistant's; this file is how its pages are written and how far it got is kept.

const (
	HistoryFull       = kbwire.HistoryFull
	HistoryAnchor     = kbwire.HistoryAnchor
	HistoryRunning    = kbwire.HistoryRunning
	HistoryDone       = kbwire.HistoryDone
	HistoryPaused     = kbwire.HistoryPaused
	HistoryError      = kbwire.HistoryError
	HistoryUnreadable = kbwire.HistoryUnreadable
	HistoryDeferred   = kbwire.HistoryDeferred
)

type HistoryState = kbwire.HistoryState
type PositionState = kbwire.PositionState
type PositionAnchor = kbwire.PositionAnchor
type AnchorFilterState = kbwire.AnchorFilterState

// SearchIndexed says the knowledge base keeps a persistent search index (#1273, search_index.go). Without one,
// search reads every archived line, which is too slow once millions of imported lines are in: the history import
// does not start a source that needs the index (kb.history.sources.<id>.needs_search_index, true by default) until
// the archive has one (Store.SearchIndexReady).
const SearchIndexed = true

// historyStateDir holds the import states: under history/, a top-level directory that is no entity kind, so lists,
// search and pruning never see it (searchable).
func (s *Store) historyStateDir() string { return filepath.Join(s.Dir, "history", "state") }

func (s *Store) historyStatePath(chatID string) string {
	return filepath.Join(s.historyStateDir(), SafeID(chatID)+".json")
}

// HistoryState reads a chat's import state; false when there is none. A file that does not read is an error, not
// "none": the import would start over and read the whole chat again.
func (s *Store) HistoryState(chatID string) (HistoryState, bool, error) {
	var st HistoryState
	ok, err := readJSON(s.historyStatePath(chatID), &st)
	if err != nil {
		return HistoryState{}, false, fmt.Errorf("history state of %s: %w", chatID, err)
	}
	return st, ok, nil
}

// PutHistoryState writes a chat's import state (atomically: a temporary file renamed over it). st.Source is required:
// forgetting a source tells its files from those of a source whose name starts the same by it (forgetHistory).
func (s *Store) PutHistoryState(chatID string, st HistoryState) error {
	if s.readOnly {
		return ErrReadOnly
	}
	if st.Source == "" {
		return fmt.Errorf("history state of %s: no source", chatID)
	}
	if st.UpdatedAt.IsZero() {
		st.UpdatedAt = time.Now().UTC()
	}
	if st.Filter != nil {
		f := st.Filter.Clean()
		st.Filter = &f
	}
	return writeJSON(s.historyStatePath(chatID), st)
}

// forgetHistory removes the import states of a source's chats (ForgetSource): the files named like one of its chats
// that say they are its. A file named so that does not read, or names no source, cannot be told from one of a source
// whose name starts the same ("a" and "a-b") and goes too: its import starts over, which only rereads what is there.
func (s *Store) forgetHistory(source string) error {
	entries, err := os.ReadDir(s.historyStateDir())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	prefix := SafeID(source) + "-"
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		var st HistoryState
		p := filepath.Join(s.historyStateDir(), name)
		if ok, err := readJSON(p, &st); ok && err == nil && st.Source != "" && st.Source != source { // another source's
			continue
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// ErrDownloadAborted is what a HistoryWrite's Download returns (or wraps) to abort the whole write: nothing of the
// batch is written, so its caller can read the same messages again later and download their images then, instead of
// leaving placeholders that a later read could not replace (a line with its image differs from one without).
var ErrDownloadAborted = kbwire.ErrDownloadAborted

// HistoryWrite is how WriteHistory writes one batch.
type HistoryWrite struct {
	Mode string // HistoryFull or HistoryAnchor, recorded as the chat's HistoryMode ("": left as it is)
	// Download saves an image (nil: none are). Only images are downloaded, and only within the message's attachment
	// days (the selection's decision, else Engine.AttachmentDaysFor); other attachments become a placeholder naming
	// their kind.
	Download DownloadFunc
	// Chat is the chat's facts for the selection (nil: its source, id and kind as the chat has them, no flags). A
	// chat already filed with a kind the selection does not decide about (ChatFacts.Selected) keeps that kind, as
	// daily ingestion goes by it: everything is written, for text_days.
	Chat *ChatFacts
	// Selection is the selection document this batch is judged by. The history import passes its per-source history
	// view (Selection.HistoryView), whose Messages may be the source's independent History[source].Messages rules;
	// nil: the engine's current selection (daily rules), as before. The retention ledger records the rules this
	// selection decides, so a history-specific rule set never leaks into daily ingestion's decisions.
	Selection *Selection
	// NearMine says a message is within the mine rule's context of one of the owner's (the caller reads the windows
	// around them; nil: none is).
	NearMine func(SourceMessage) bool
	// NearMention says a message is within the mentions rule's context of one that mentions the owner (the caller
	// reads the windows around mention anchors; nil: none is).
	NearMention func(SourceMessage) bool
}

const TypeOmitted = kbwire.TypeOmitted
const omissionSender = "·"

func OmissionLine(at time.Time, n int) SourceMessage { return kbwire.OmissionLine(at, n) }

// WriteHistory writes imported messages of a chat into its day files (MergeMessages), returning how many lines were
// new. msgs may come in any order and may repeat what is there (duplicates are dropped). With a selection
// (Engine.Selection, or opt.Selection for a history run's per-source view) only what it stores is written
// (Selection.Evaluate, with opt.NearMine and opt.NearMention for the personal rules' context), each line recorded
// with its rule in the chat's retention ledger; a message past its rule's days (without
// a selection: the text retention) is skipped. Omission lines have the chat's usual rule. c names the chat: by ID,
// or by Source and SourceID, with Kind and Name used when the chat is new. The chat is read again under chatMu and
// only Messages, Mine, People, HistoryMode and Rule change: never Pending, Cursor or LastAt, which the live archive
// and compression go by. c gets the chat as written.
func (e *Engine) WriteHistory(ctx context.Context, c *Chat, msgs []SourceMessage, opt HistoryWrite) (added int, err error) {
	if e.Store.ReadOnly() {
		return 0, ErrReadOnly
	}
	id := c.ID
	if id == "" {
		if c.Source == "" || c.SourceID == "" {
			return 0, errors.New("history: the chat has no id")
		}
		id = ChatID(c.Source, c.SourceID)
	}
	if len(msgs) == 0 {
		return 0, nil
	}
	// Whether the chat can be written at all, before anything is downloaded into its directory.
	source := c.Source
	facts := ChatFacts{ID: c.SourceID, Kind: c.Kind}
	// storedOutside: a chat already filed with a kind the selection does not decide about (mail, an issue…) keeps
	// what daily ingestion wrote for text_days, as the stored kind is the durable contract.
	storedOutside := false
	if stored, ok := e.Store.Chat(id); ok {
		source = stored.Source
		facts.ID, facts.Kind = stored.SourceID, stored.Kind
		storedOutside = stored.Kind != "" && !ChatFacts{Kind: stored.Kind}.Selected()
	} else if source == "" {
		return 0, fmt.Errorf("history: %s is a new chat without its source", id)
	}
	probe := &Chat{ID: id, Source: source}
	sel, ret := e.selection(), e.Retention()
	if opt.Selection != nil {
		sel = opt.Selection // the history run's per-source view: its own MessageRules when configured
	}
	facts.Source = source
	switch {
	case opt.Chat != nil && opt.Chat.ChatDomain:
		// The history driver's facts are the unified chat-domain view (unknown/empty kinds normalized to group by
		// ChatFacts.EffectiveKind). They govern even when the chat record was first filed under a raw kind the daily
		// path did not normalize; the driver only lists chat-history sources.
		facts = *opt.Chat
		facts.Source = source
	case opt.Chat != nil && !storedOutside:
		facts = *opt.Chat
		facts.Source = source
	}
	selecting := sel != nil && facts.Selected()
	usual := ""
	if selecting {
		if !sel.ReadChat(ret, facts).Read {
			return 0, nil
		}
		usual = sel.UsualRule(ret, facts)
	}
	decide := func(m SourceMessage) Decision {
		switch {
		case !selecting:
			return Decision{Store: true, Days: or(e.TextDays, 365), AttachmentDays: e.AttachmentDaysFor(source)}
		case m.Type == TypeOmitted:
			text, att := sel.LineDays(ret, source, facts.ID, usual)
			return Decision{Store: true, Rule: usual, Days: text, AttachmentDays: att}
		}
		mf := MessageFactsOf(m)
		mf.NearMine = opt.NearMine != nil && opt.NearMine(m)
		mf.NearMention = opt.NearMention != nil && opt.NearMention(m)
		return sel.Evaluate(ret, facts, mf)
	}
	var aborted error
	download := opt.Download
	if download != nil {
		download = func(ctx context.Context, ref, dst string) error {
			if aborted != nil {
				return aborted
			}
			err := opt.Download(ctx, ref, dst)
			if errors.Is(err, ErrDownloadAborted) || errors.Is(err, ErrHistoryNotApproved) || errors.Is(err, kbwire.ErrHistoryReadChanged) {
				aborted = err
			}
			return err
		}
	}
	type keptHistory struct {
		m SourceMessage
		l Line
	}
	var lines []ingestLine
	var kept []keptHistory
	for _, m := range msgs {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if aborted != nil {
			return 0, aborted
		}
		d := decide(m)
		if !d.Store || m.At.Before(e.CutoffFor(d.Days)) {
			continue
		}
		var l Line
		if m.Type == TypeOmitted {
			l = Line{At: m.At, Sender: omissionSender, Text: strings.TrimSpace(m.Text)}
		} else {
			l = e.buildLine(ctx, download, probe, m, true, d.AttachmentDays)
			kept = append(kept, keptHistory{m: m, l: l})
		}
		if l.Text != "" {
			lines = append(lines, ingestLine{Line: l, rule: d.Rule})
		}
	}
	if aborted != nil {
		return 0, aborted
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].At.Before(lines[j].At) })

	syncIndex := false
	defer func() {
		if syncIndex {
			e.Store.syncIndexIfExists()
		}
	}()
	e.Store.chatMu.Lock()
	defer e.Store.chatMu.Unlock()
	if err := e.Store.recoverIngest(id); err != nil {
		return 0, err
	}
	cur, ok := e.Store.Chat(id)
	if !ok {
		if len(lines) == 0 {
			return 0, nil // nothing to keep: no empty chat
		}
		if c.Source == "" {
			return 0, fmt.Errorf("history: %s is a new chat without its source", id)
		}
		cur = &Chat{ID: id, Source: c.Source, SourceID: c.SourceID, Connector: c.Connector, Kind: c.Kind, Name: c.Name, Created: time.Now().UTC()}
	}
	// An existing archive owns this path. A normalized ID alone cannot establish
	// that a differently named conversation or another connector owns its contents.
	if c.SourceID != "" && (cur.SourceID != c.SourceID || cur.Source != c.Source ||
		c.Connector != "" && cur.Connector != "" && cur.Connector != c.Connector) {
		return 0, errors.New("history: archived conversation identity changed")
	}
	if added, err = e.Store.mergeMessages(cur, lines, selecting, usual); err != nil {
		return added, err
	}
	allowRefAdd := !selecting || sel.EffectiveMessageRule(facts.Source, RuleMine).On
	for _, k := range kept {
		m := k.m
		e.notePerson(cur, cur.Source, m)
		cur.Mine = cur.Mine || m.Mine
		if allowRefAdd && m.ID != "" && k.l.Text != "" {
			if keys := ownerReactionKeys(m); len(keys) > 0 {
				ref := reactionRefFromLine(m.ID, m.At, k.l.Sender, k.l.Text, keys)
				if nextRefs, changed := upsertChatReactionRef(cur.ReactionRefs, ref); changed {
					cur.ReactionRefs = nextRefs
					syncIndex = true
				}
			}
		}
	}
	cur.Messages += added
	if opt.Mode != "" {
		cur.HistoryMode = opt.Mode
	}
	if selecting {
		cur.Rule = usual
	}
	if err := e.Store.PutChat(cur); err != nil {
		return added, err
	}
	updated := cur.LastAt
	if updated.IsZero() && len(lines) > 0 { // only history so far: the newest line it has
		updated = lines[len(lines)-1].At
	}
	e.index(KindChat, cur.ID, cur.Name, cur.Tagging, cur.OneLine, updated)
	*c = *cur
	return added, nil
}
