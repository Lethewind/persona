package kb

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Ingest durably archives a source's messages. Nonempty IDs are scoped by the
// exact source and chat, and first-write-wins: replay or an edited body with the
// same ID never adds another line. Live replays can still supply missing document
// links. Missing IDs retain legacy append behavior. Old Markdown has no recoverable
// IDs, so only messages ingested with receipts are replay-safe.
//
// With a selection (Engine.Selection), every message goes through it first (Selection.Evaluate): only what it
// stores is written, with its rule's days, and the mine rule's context is kept per chat between batches
// (select_context.go). A chat outside the selection (Selected false) is archived as before.
func (e *Engine) Ingest(ctx context.Context, src Source, sc SourceChat, msgs []SourceMessage) (int, error) {
	if e.Store.ReadOnly() {
		return 0, ErrReadOnly
	}
	syncIndex := false
	defer func() {
		if syncIndex {
			e.Store.syncIndexIfExists()
		}
	}()
	// Reserve live ingestion through attachment preparation too: a replay must
	// not overwrite the first version's files. History and compression can still
	// run while a connector downloads, so reread their metadata before commit.
	e.Store.ingestMu.Lock()
	defer e.Store.ingestMu.Unlock()
	// After every other deferred unlock (chatMu below), still under ingestMu: gateway lines a fuller sync message
	// supersedes go once that message is written (align_loose.go).
	defer e.settleSuperseded(ChatID(src.Name(), sc.ID))
	cut := e.textCutoff()
	e.Store.chatMu.Lock()
	c, exists, r, err := e.Store.ingestState(src.Name(), sc, cut)
	e.Store.chatMu.Unlock()
	if err != nil {
		return 0, err
	}
	if err := attributeChat(c, src); err != nil {
		return 0, err
	}
	sel, ret, facts := e.selection(), e.Retention(), ChatFactsOf(src.Name(), sc)
	// A chat-domain source (a connector declaring chat history, or a built-in chat module) gets the unified
	// unknown-kind rule: an empty/unknown kind normalizes to group instead of bypassing the selection. Non-chat
	// sources (mail, issues, subscriptions) do not implement ChatDomainSource and keep their domain kinds outside.
	if cd, ok := src.(ChatDomainSource); ok && cd.ChatDomain() {
		facts.ChatDomain = true
	}
	selecting := sel != nil && facts.Selected()
	unchanged := func() (int, error) {
		if exists {
			// The source can report a new URL or state without adding a message.
			if err := e.recordChatSource(c.ID, sc); err != nil {
				return 0, err
			}
			e.index(KindChat, c.ID, c.Name, c.Tagging, c.OneLine, c.LastAt)
		}
		return 0, nil
	}
	span := 0
	var win mineWindow
	replayCut := cut
	if selecting {
		plan := sel.ReadChat(ret, facts)
		if !plan.Read {
			return unchanged()
		}
		replayCut = e.CutoffFor(plan.Days)
		if span = sel.MineContext(facts.Source); span > 0 {
			if win, err = e.Store.mineWindow(c.ID, src.Name(), sc.ID); err != nil {
				return 0, err
			}
		}
	}
	type pick struct {
		m    SourceMessage
		d    Decision
		late bool // stored with a later message of the owner's: older than lines written before it
	}
	var picks []pick
	// A stored line already passed selection, possibly only through its neighbours. A receipt
	// without a line is an alignment and still needs a local selection decision.
	replayDocs := make(map[string]time.Time)
	collectReplayDocs := func(text string, at time.Time) {
		for _, u := range messageDocLinks(text) {
			if at.After(replayDocs[u]) {
				replayDocs[u] = at
			}
		}
	}
	collectAlignedDocs := func(m SourceMessage) {
		if !strings.Contains(m.Text, "://") {
			return
		}
		if selecting {
			d := sel.Evaluate(ret, facts, MessageFactsOf(m))
			if !d.Store || m.At.Before(e.CutoffFor(d.Days)) {
				return
			}
		} else if m.At.Before(cut) {
			return
		}
		collectReplayDocs(m.Text, m.At)
	}
	// An alignment-only batch for a new chat leaves no chat or receipts. Do no item
	// lookups in that case. A mixed batch can use the new chat once it commits.
	noteReplayDocs := func() {
		for u, at := range replayDocs {
			e.noteDoc(u, c, at)
		}
	}
	var windowReplays []SourceMessage
	// dups: messages another source already archived (Engine.Align), by ID: received, never written.
	var dups map[string]time.Time
	// repairs: already-received larksync messages arriving with a resolved SenderName to backfill pre-#15486 "?:" lines.
	var repairs []SourceMessage
	// reactionUpdates: already-archived messages arriving with updated emoji reactions to refresh their continuation line in place.
	var reactionUpdates []SourceMessage
	for _, m := range msgs {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if at, seen := r.IDs[m.ID]; m.ID != "" && seen {
			if _, stored := r.Lines[m.ID]; !stored {
				collectAlignedDocs(m)
			} else if !at.Before(replayCut) && strings.Contains(m.Text, "://") {
				collectReplayDocs(m.Text, at)
			}
			if exists && syncSource(src) && !m.Mine && strings.TrimSpace(m.SenderName) != "" {
				if lr, hasLine := r.Lines[m.ID]; hasLine && !lr.Mine && lr.Hash != "" {
					repairs = append(repairs, m)
				}
			}
			if exists && (m.ReactionsUpdated || len(m.Reactions) > 0) {
				if lr, hasLine := r.Lines[m.ID]; hasLine && lr.Hash != "" {
					reactionUpdates = append(reactionUpdates, m)
				}
			}
			continue
		}
		if e.Align != nil && e.Align(src, sc, m) {
			collectAlignedDocs(m)
			if m.ID != "" {
				if dups == nil {
					dups = map[string]time.Time{}
				}
				dups[m.ID] = m.At
			}
			continue
		}
		if selecting && span > 0 {
			if idx, wm, ok := win.lookup(m.ID); ok {
				if wm.Stored && strings.Contains(m.Text, "://") {
					// The first copy still has to pass its pick's retention cutoff.
					windowReplays = append(windowReplays, m)
				}
				if wm.Stored || !(m.ReactionsUpdated || len(m.Reactions) > 0) {
					continue
				}
				merged := mergeWindowReactionMessage(wm.M, m)
				if d := sel.Evaluate(ret, facts, MessageFactsOf(merged)); d.Store {
					picks = append(picks, pick{m: merged, d: d, late: true})
					win.Before[idx] = windowMessage{Stored: true, M: SourceMessage{ID: merged.ID, At: merged.At}}
				}
				continue
			}
		}
		if m.ReactionsUpdated {
			// Out-of-band reaction refresh for a message not already archived or staged in mineWindow:
			// never backfill unarchived history on another user's reaction, and never perturb the
			// live chronological mineWindow; only promote when the owner placed a reaction.
			if !hasOwnerReaction(m) {
				continue
			}
			if !selecting {
				if !m.At.Before(cut) {
					picks = append(picks, pick{
						m:    m,
						d:    Decision{Store: true, Days: or(e.TextDays, 365), AttachmentDays: e.AttachmentDaysFor(src.Name())},
						late: !c.LastAt.IsZero() && m.At.Before(c.LastAt),
					})
				}
				continue
			}
			if d := sel.Evaluate(ret, facts, MessageFactsOf(m)); d.Store {
				picks = append(picks, pick{m: m, d: d, late: !c.LastAt.IsZero() && m.At.Before(c.LastAt)})
			}
			continue
		}
		if !selecting {
			if !m.At.Before(cut) {
				picks = append(picks, pick{m: m, d: Decision{Store: true, Days: or(e.TextDays, 365), AttachmentDays: e.AttachmentDaysFor(src.Name())}})
			}
			continue
		}
		mf := MessageFactsOf(m)
		switch {
		case m.Mine && span > 0:
			for _, b := range win.Before {
				if b.Stored {
					continue
				}
				bf := MessageFactsOf(b.M)
				bf.NearMine = true
				if d := sel.Evaluate(ret, facts, bf); d.Store {
					picks = append(picks, pick{m: b.M, d: d, late: true})
				}
			}
			win.Before, win.After = nil, span
		case win.After > 0:
			mf.NearMine = true
			win.After--
		}
		d := sel.Evaluate(ret, facts, mf)
		if d.Store {
			picks = append(picks, pick{m: m, d: d, late: !c.LastAt.IsZero() && m.At.Before(c.LastAt)})
		}
		if span > 0 {
			win.push(m, d.Store, span)
		}
	}
	saveWindow := func() error {
		if span == 0 {
			return nil
		}
		return e.Store.putMineWindow(c.ID, win)
	}
	var lines []ingestLine
	var kept []SourceMessage
	for _, p := range picks {
		m := p.m
		if m.At.Before(e.CutoffFor(p.d.Days)) {
			continue
		}
		if at, seen := r.IDs[m.ID]; m.ID != "" && seen {
			collectReplayDocs(m.Text, at)
			continue
		}
		l := e.buildLine(ctx, src.Download, c, m, false, p.d.AttachmentDays)
		if l.Text == "" {
			continue
		}
		lines = append(lines, ingestLine{Line: l, rule: p.d.Rule, late: p.late})
		if m.ID != "" {
			r.IDs[m.ID] = m.At
		}
		kept = append(kept, m)
	}
	for _, m := range windowReplays {
		if at, stored := r.IDs[m.ID]; stored {
			collectReplayDocs(m.Text, at)
		}
	}
	needChatNameFill := exists && syncSource(src) && sc.Name != "" && c.Name == ""
	if len(repairs) > 0 || needChatNameFill {
		if err := e.repairLarkSyncSenders(src, sc, cut, repairs); err != nil {
			return 0, err
		}
		if needChatNameFill {
			c.Name = sc.Name
		}
	}
	allowRefAdd := !selecting || sel.EffectiveMessageRule(facts.Source, RuleMine).On
	if len(reactionUpdates) > 0 {
		refsUpdated, err := e.updateMessageReactions(src, sc, cut, reactionUpdates, allowRefAdd)
		if err != nil {
			return 0, err
		}
		syncIndex = syncIndex || refsUpdated
	}
	if len(lines) == 0 {
		if err := saveWindow(); err != nil {
			return 0, err
		}
		if len(dups) > 0 && exists {
			if err := e.receiveOnly(src, sc, cut, dups); err != nil {
				return 0, err
			}
		}
		if exists {
			noteReplayDocs()
		}
		// A chat not stored yet keeps no receipts for its duplicates: an empty chat would list beside the one that
		// has the messages. They are asked about again when they come again.
		return unchanged()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	committed := false
	defer func() {
		if committed {
			noteReplayDocs()
		}
	}()
	e.Store.chatMu.Lock()
	defer e.Store.chatMu.Unlock()
	c, _, r, err = e.Store.ingestState(src.Name(), sc, cut)
	if err != nil {
		return 0, err
	}
	if err := attributeChat(c, src); err != nil {
		return 0, err
	}
	entries := messageReceiptEntries{IDs: dups}
	for i, m := range kept {
		if m.ID != "" {
			if entries.IDs == nil {
				entries.IDs = map[string]time.Time{}
			}
			if entries.Lines == nil {
				entries.Lines = map[string]messageReceiptLine{}
			}
			entries.IDs[m.ID] = m.At
			entries.Lines[m.ID] = messageReceiptLine{Hash: receiptLineHash(lines[i].Line), Mine: m.Mine}
			if allowRefAdd {
				if keys := ownerReactionKeys(m); len(keys) > 0 {
					ref := reactionRefFromLine(m.ID, m.At, lines[i].Line.Sender, lines[i].Line.Text, keys)
					if nextRefs, changed := upsertChatReactionRef(c.ReactionRefs, ref); changed {
						c.ReactionRefs = nextRefs
						syncIndex = true
					}
				}
			}
		}
		e.notePerson(c, src.Name(), m)
		c.Mine = c.Mine || m.Mine
		if m.At.After(c.LastAt) {
			c.LastAt = m.At
		}
		// A new ID can arrive in a minute already summarized or refused. Reopen
		// that minute instead of letting the old watermark hide its pending line.
		if !c.CoveredUntil.IsZero() && m.At.Before(c.CoveredUntil) {
			c.CoveredUntil = m.At.Truncate(time.Minute)
		}
	}
	c.Messages += len(lines)
	c.Pending += len(lines)
	stateChanged, _ := noteChatSource(c, sc, time.Now())
	usual := ""
	if selecting {
		usual = sel.UsualRule(ret, facts)
		c.Rule = usual
	}
	if err := e.Store.commitIngest(c, lines, archiveDelta[messageReceiptEntries]{Gen: r.Gen, Entries: entries}, selecting, usual); err != nil {
		return 0, err
	}
	committed = true
	if stateChanged {
		e.chatStateChanged(c)
	}
	// After the commit: a window saved before it would say messages are stored that a failed commit never wrote.
	if err := saveWindow(); err != nil {
		e.logf("selection context of %s: %v", c.ID, err)
	}
	e.index(KindChat, c.ID, c.Name, c.Tagging, c.OneLine, c.LastAt)
	return len(lines), nil
}

// mergeWindowReactionMessage combines a previously staged unarchived mineWindow message with a
// later reaction-bearing re-emission, preserving the staged body/sender metadata when omitted.
func mergeWindowReactionMessage(base, incoming SourceMessage) SourceMessage {
	merged := base
	merged.Reactions = incoming.Reactions
	merged.ReactionsUpdated = incoming.ReactionsUpdated
	if incoming.SenderID != "" {
		merged.SenderID = incoming.SenderID
	}
	if incoming.SenderName != "" {
		merged.SenderName = incoming.SenderName
	}
	if incoming.SenderType != "" {
		merged.SenderType = incoming.SenderType
	}
	if incoming.Type != "" {
		merged.Type = incoming.Type
	}
	if incoming.Text != "" {
		merged.Text = incoming.Text
	}
	if !incoming.At.IsZero() {
		merged.At = incoming.At
	}
	if len(incoming.Media) > 0 {
		merged.Media = incoming.Media
	}
	if len(incoming.SenderHandles) > 0 {
		merged.SenderHandles = incoming.SenderHandles
	}
	merged.Mine = merged.Mine || incoming.Mine
	merged.Mentioned = merged.Mentioned || incoming.Mentioned
	merged.MentionedAll = merged.MentionedAll || incoming.MentionedAll
	return merged
}

// receiveOnly records the IDs of dups (messages another source already archived) in a stored chat's receipts without
// writing a line, so they are not aligned again. The caller holds ingestMu.
func (e *Engine) receiveOnly(src Source, sc SourceChat, cut time.Time, dups map[string]time.Time) error {
	e.Store.chatMu.Lock()
	defer e.Store.chatMu.Unlock()
	c, exists, r, err := e.Store.ingestState(src.Name(), sc, cut)
	if err != nil || !exists {
		return err
	}
	if err := attributeChat(c, src); err != nil {
		return err
	}
	return e.Store.commitIngest(c, nil, archiveDelta[messageReceiptEntries]{
		Gen: r.Gen, Entries: messageReceiptEntries{IDs: dups},
	}, false, "")
}

// Defined in the contract package kbwire (docs/server/architecture.md "Contract packages"); the old names stay.
type (
	Detail    = kbwire.Detail
	MomentRef = kbwire.MomentRef
	Update    = kbwire.Update
	// Provenance and Evidence: attribution.go.
	Provenance = kbwire.Provenance
	Evidence   = kbwire.Evidence
)

var ErrNotFound = kbwire.ErrNotFound

// Get reads one entity. recentChars bounds a chat's latest messages in bytes, a recording's transcript in characters
// (0: none).
func (e *Engine) Get(kind, id string, recentChars int) (*Detail, error) {
	if kind == KindRecording {
		id, _ = RecordingID(id) // the phone's UUID in any case
	}
	d := &Detail{Kind: kind, ID: SafeID(id)}
	var meta string
	switch kind {
	case KindChat, KindPerson, KindProject, KindRecording, KindTopic:
		meta = e.Store.path(kind, id, "meta.json")
		d.Path = e.Store.path(kind, id)
		if kind != KindProject {
			d.Summary = e.Store.Summary(kind, id)
		}
	case KindDoc, KindMeeting, KindEvent:
		meta = filepath.Join(e.Store.Dir, kind, SafeID(id)+".json")
		d.Path = meta
	default:
		return nil, fmt.Errorf("unknown kind %q", kind)
	}
	var recording map[string][]byte
	var meeting *Meeting
	var hub HubTranscript
	var speakerTurns *SpeakerTurnsFile
	var raw []byte
	var err error
	var project *Project
	if kind == KindRecording {
		// Its files with its meeting.json, the hub's transcript and speaker turns, read together: detail.segments is
		// the transcript of record (with speaker labels when a timeline exists), detail.meta has the transcription.
		recording, meeting, hub, speakerTurns, err = e.Store.recordSnapshotWithSpeakers(id)
		raw = recording["meta.json"]
		if err == nil && raw == nil {
			err = ErrNotFound
		}
	} else if kind == KindProject {
		project, err = e.projectDetail(d)
		raw = d.Meta
	} else {
		raw, err = os.ReadFile(meta)
	}
	if err != nil {
		return nil, ErrNotFound
	}
	raw = withoutReplayMetadata(raw)
	if kind == KindChat || kind == KindPerson {
		raw = sanitizeMetaCommunicationStyle(omitStyleDreamMetadata(raw))
	}
	d.Meta = raw
	if kind == KindDoc {
		var docMeta struct {
			Summary string `json:"summary"`
		}
		if json.Unmarshal(raw, &docMeta) == nil && docMeta.Summary != "" {
			d.Summary = docMeta.Summary
		}
	}
	if kind == KindRecording {
		d.Meta = metaWithNameSource(metaWithMeeting(raw, meeting))
	}
	if project != nil {
		d.Sources = e.projectSources(project, e.projectSourceLookup())
		for _, x := range project.Moments {
			if m, ok := e.Store.MomentPost(x.ID); ok {
				f := momentForPrompt(m, x.Note, 200, e.Store.Zone())
				d.Moments = append(d.Moments, MomentRef{ID: m.ID, Author: f.Author, Text: f.Text, At: m.At, Comments: m.CommentCount, Note: x.Note})
			}
		}
	}
	if kind == KindRecording {
		d.Segments = nonNilSegments(recordOf(recording, meeting, hub))
		var recMeta Recording
		hasRecMeta := json.Unmarshal(recording["meta.json"], &recMeta) == nil
		if hasRecMeta && recMeta.ID == "" {
			recMeta.ID = recordingwire.ID(id)
		}
		var minutesRaw []byte
		if raw, err := os.ReadFile(e.Store.path(kind, id, "minutes.json")); err == nil && json.Valid(raw) {
			minutesRaw = raw
			if hasRecMeta {
				raw = minutesWithSpan(raw, &recMeta, e.Store.Zone())
			}
			d.Minutes = raw
		}
		if meeting != nil && meeting.Speakers != nil {
			var recPtr *Recording
			if hasRecMeta {
				recPtr = &recMeta
			}
			d.Speakers, d.Segments = e.speakerDetail(recPtr, meeting, hub, speakerTurns, d.Segments, minutesRaw)
		}
		d.Meta, d.Recap = e.dayDetail(id, d.Meta)
		if d.Summary == "" && d.Recap != nil {
			// A trimmed day recording keeps its recap, not summary.md: its summary is the recap's.
			var rc struct {
				Summary string `json:"summary"`
			}
			if json.Unmarshal(d.Recap, &rc) == nil && rc.Summary != "" {
				d.Summary = rc.Summary + "\n"
			}
		}
		if recentChars > 0 {
			raw := recording["transcript.md"]
			if hasRecMeta && recMeta.DateOnly() != "" && len(raw) > 0 {
				// Older transcript headers projected UTC midnight into the archive zone.
				raw = []byte(e.Store.renderTranscript(&recMeta, d.Segments))
			}
			d.Recent = clip(string(raw), recentChars)
		}
		if e.recordings == nil { // without the recording module: what waits for it is said, never rewritten
			if r, ok := e.Store.Recording(id); ok {
				d.Paused = e.recordingPaused(r)
			}
		}
	}
	if kind == KindChat && recentChars > 0 {
		d.Recent = e.Store.Since(id, time.Now().AddDate(0, 0, -7), recentChars)
	}
	if kind == KindTopic {
		d.Points = e.Store.TopicPoints(id)
		// The fingerprint is of what this answer shows, so edits made from it are checked against it (topic_organize.go).
		var t Topic
		if json.Unmarshal(d.Meta, &t) == nil {
			d.Fingerprint = organizeFingerprint(&t, d.Points)
		}
		if b := e.TopicBatches(d.ID); len(b) > 0 {
			d.Organizing = b
		}
	}
	if kind == KindPerson {
		if all := e.Store.profiles(SafeID(id)); len(all) > 0 {
			d.Profiles = all
		}
	}
	var refs struct {
		Projects []string            `json:"projects"`
		Chats    []string            `json:"chats"`
		People   []string            `json:"people"`
		Items    []string            `json:"items"` // projects: "docs/<id>", "meetings/<id>", "events/<id>"
		Where    string              `json:"where"` // docs / meetings / events: the chat they came from
		Excluded map[string][]string `json:"excluded"`
	}
	_ = json.Unmarshal(raw, &refs)
	if refs.Where != "" {
		refs.Chats = append(refs.Chats, refs.Where) // entries() drops it when it is not a chat ("calendar")
	}
	d.Links = append(e.entries(refs.Projects, refs.Chats, refs.People), e.itemEntries(refs.Items)...)
	if x := refs.Excluded; len(x) > 0 {
		d.Removed = append(e.entries(x["projects"], x["chats"], x["people"]), e.itemEntries(x["items"])...)
	}
	return d, nil
}

// itemEntries names "kind/id" references to docs, meetings and events, newest first, at most 30 of each kind.
func (e *Engine) itemEntries(refs []string) []Entry {
	by := map[string][]Entry{}
	for _, r := range refs {
		kind, id, ok := strings.Cut(r, "/")
		if !ok {
			continue
		}
		if kind == KindRecording {
			if r, ok := e.Store.Recording(id); ok {
				by[kind] = append(by[kind], e.recordingEntryOf(r))
			}
			continue
		}
		if it, ok := e.Store.Item(kind, id); ok && it.Title != "" {
			by[kind] = append(by[kind], itemEntry(kind, it))
		}
	}
	var out []Entry
	for _, k := range []string{KindDoc, KindMeeting, KindEvent, KindRecording} {
		list := by[k]
		sort.SliceStable(list, func(i, j int) bool { return list[i].Updated.After(list[j].Updated) })
		out = append(out, list[:min(len(list), 30)]...)
	}
	return out
}

// KindTags is the most used tags among entries (one kind's list), most used first.
func KindTags(list []Entry, n int) []string {
	count := map[string]int{}
	for _, en := range list {
		for _, t := range en.Tags {
			count[t]++
		}
	}
	return rankedTags(count, n)
}

func rankedTags(count map[string]int, n int) []string {
	tags := make([]string, 0, len(count))
	for t := range count {
		tags = append(tags, t)
	}
	sort.Slice(tags, func(i, j int) bool {
		if count[tags[i]] != count[tags[j]] {
			return count[tags[i]] > count[tags[j]]
		}
		return tags[i] < tags[j]
	})
	return tags[:min(len(tags), n)]
}

func tagUpdate(u Update, t *Tagging) {
	if u.Importance != "" || u.Relevance != nil {
		if u.Lock == nil || *u.Lock {
			t.Locked = true
		}
	}
	if importanceRe.MatchString(u.Importance) {
		t.Importance = u.Importance
	}
	if u.Relevance != nil && *u.Relevance >= 0 && *u.Relevance <= 100 {
		t.Relevance = *u.Relevance
	}
	if u.Tags != nil {
		t.Tags = u.Tags
	}
}

// projectUpdate keeps fields that the project branch can apply, for locking and attribution too.
func (e *Engine) projectUpdate(u Update, keyed bool) Update {
	if u.Kind != "short" && u.Kind != "long" {
		u.Kind = ""
	}
	if u.Status != "active" && u.Status != "paused" && u.Status != "done" && u.Status != "ignored" {
		u.Status = ""
	}
	if !importanceRe.MatchString(u.Importance) {
		u.Importance = ""
	}
	if u.Relevance != nil && (*u.Relevance < 0 || *u.Relevance > 100) {
		u.Relevance = nil
	}
	u.Projects, u.RemoveProjects = nil, nil
	if keyed {
		return u
	}
	var chats []string
	for _, id := range u.Chats {
		if _, ok := e.Store.Chat(id); ok {
			chats = append(chats, id)
		}
	}
	u.Chats = chats
	return u
}

// Apply changes one entity as the user (the app, the assistant); for projects it creates the project when it does
// not exist (id = name or slug). Locked fields it touches become the user's: an extension's provenance on them goes.
// The links it removes stay out of automatic writes (exclude.go); a removal locks its lists as lock says.
func (e *Engine) Apply(kind, id string, u Update) (string, error) {
	return e.ApplyUser(kind, id, UserUpdate{Update: u})
}

func (e *Engine) applyUserFields(kind, id string, uu UserUpdate) (string, error) {
	if err := validateEntityInit(kind, id, uu); err != nil {
		return "", err
	}
	if uu.Refresh && kind != KindProject {
		return "", errors.New("refresh applies to projects")
	}
	uu = stripAllow(kind, uu)
	u := stripUnsupported(kind, uu.Update) // what the kind does not use is neither applied nor locked (Unsupported says it)
	if err := checkProfile(u.Profile); err != nil {
		return "", err
	}
	profile := u.Profile
	u.Profile = nil
	var tree treeEdit
	if kind == KindProject {
		if !uu.replayPrimaryApplied {
			if err := e.projectSourceUpdate(id, &uu); err != nil {
				return "", err
			}
			var err error
			if tree, err = e.projectTreeUpdate(id, uu); err != nil {
				return "", err
			}
		}
		u = e.projectUpdate(u, uu.OpID != "")
	} else if kind == KindTopic {
		uu.Milestones, uu.Milestone = nil, nil // a topic's parent is checked and written with the topic (topic_tree.go)
	} else {
		uu.Parent, uu.Milestones, uu.Milestone = nil, nil, nil
	}
	if kind == KindPerson && uu.createsEntity() && !uu.replayPrimaryApplied {
		if u.Status != "" && u.Status != "active" && u.Status != "ignored" && u.Status != "self" {
			return "", fmt.Errorf("unknown person status %q", u.Status)
		}
		if err := e.ensureUserPerson(id, uu); err != nil {
			return "", err
		}
		u.Name = oneLine(uu.Name)
	}
	uu.Update = u
	if uu.OpID != "" {
		uu.replayTree = tree
		uu.Profile = profile
	}
	out, err := e.apply(kind, id, uu, userEdit(uu), UserWriter)
	if err == nil && u.MergeInto == "" {
		if uu.OpID == "" {
			err = e.claim(kind, out, u, "", nil, nil)
		} else {
			err = e.claimUserReplay(kind, out, u, uu.OpID)
		}
	}
	if err == nil && kind == KindProject && uu.OpID == "" {
		err = e.writeTree(out, tree)
	}
	if err == nil && profile != nil && uu.OpID == "" {
		_, err = e.putProfile(out, UserWriter, profile)
	} else if err == nil && kind == KindPerson {
		err = e.writePersonSummary(out)
	}
	return out, err
}

// putProfile replaces writer's profile of person pid and writes the person's summary.md again; it answers the profile
// it replaced (nil for none).
func (e *Engine) putProfile(pid, writer string, p *PersonProfile) (*PersonProfile, error) {
	before, err := e.Store.putProfile(pid, writer, p, time.Now())
	if err != nil {
		return before, err
	}
	return before, e.writePersonSummary(pid)
}

func (e *Engine) apply(kind, id string, uu UserUpdate, le linkEdit, writer string) (string, error) {
	u := uu.Update
	now := time.Now().UTC()
	replay := replayMetadataEdit{opID: uu.OpID, step: replayPrimary, receipt: uu.replayReceipt}
	linkReplay := replayMetadataEdit{opID: uu.OpID, step: replayLink}
	keyed := uu.OpID != ""
	if keyed {
		replay.ownedFields = UpdateFields(u)
	}
	switch kind {
	case KindProject:
		if u.MergeInto != "" {
			from, into := e.Store.Project(id)
			if !into {
				from = e.FindProject(id)
			}
			to, ok := e.Store.Project(u.MergeInto)
			if !ok {
				to = e.FindProject(u.MergeInto)
			}
			if from == nil || to == nil {
				return "", ErrNotFound
			}
			if err := e.mergeProjects(to.Slug, from.Slug, "手动合并", true, writer == UserWriter && !uu.NotOwner); err != nil {
				return "", err
			}
			return to.Slug, nil
		}
		p, err := e.projectForUpdate(id, uu, now)
		if err != nil {
			return "", err
		}
		if uu.ProjectMode != nil {
			p.Mode = *uu.ProjectMode
			if p.Mode == "full" {
				p.Mode = ""
			}
		}
		if uu.SourceURLs != nil {
			p.SourceURLs = uu.SourceURLs
		}
		if u.Name != "" {
			p.Name = u.Name
		}
		if u.Kind == "short" || u.Kind == "long" {
			p.Kind = u.Kind
		}
		if u.Status == "active" || u.Status == "paused" || u.Status == "done" || u.Status == "ignored" {
			p.Status = u.Status
		}
		if u.Goal != "" {
			p.Goal = oneLine(u.Goal)
		}
		if u.MyRole != "" {
			p.MyRole = oneLine(u.MyRole)
		}
		if u.Note != "" {
			p.Note = oneLine(u.Note)
		}
		tagUpdate(u, &p.Tagging)
		applySensitiveCategories(uu.SensitiveCategories, &p.Tagging)
		protectUpdate(u, &p.Tagging, le)
		p.Aliases = addUnique(p.Aliases, u.Aliases...)
		p.Dirs = addUnique(p.Dirs, u.Dirs...)
		if !keyed {
			p.People = addUnique(p.People, u.People...)
			le.linked(&p.Tagging, "people", u.People...)
		}
		for _, pid := range u.People {
			person, _, err := e.Store.updatePerson(pid, true, nil, func(person *Person) bool {
				person.Projects = addUnique(person.Projects, p.Slug)
				if u.Lock == nil || *u.Lock {
					person.LockedFields = addUnique(person.LockedFields, "projects")
				}
				le.linked(&person.Tagging, "projects", p.Slug)
				return true
			}, linkReplay)
			if err != nil {
				return "", err
			}
			if keyed && person != nil && slices.Contains(person.Projects, p.Slug) {
				p.People = addUnique(p.People, person.ID)
				le.linked(&p.Tagging, "people", person.ID)
			}
		}
		for _, cid := range u.Chats {
			c, ok, err := e.Store.editChatAs(cid, true, func(c *Chat) {
				c.Projects = addUnique(c.Projects, p.Slug)
				if le.user { // an extension's link does not lift what the user held
					c.HeldOffProjects = false
				}
				if u.Lock == nil || *u.Lock {
					c.LockedFields = addUnique(c.LockedFields, "projects")
				}
				le.linked(&c.Tagging, "projects", p.Slug)
			}, linkReplay)
			if err != nil {
				return "", err
			}
			if ok && (!keyed || slices.Contains(c.Projects, p.Slug)) {
				p.Chats = addUnique(p.Chats, c.ID)
				le.linked(&p.Tagging, "chats", c.ID)
				p.People = addUnique(p.People, taggingKept(&p.Tagging, "people", c.People)...) // not the people the user took off it
			}
		}
		if u.Log != "" && !uu.replayPrimaryApplied {
			src := u.Source
			if src == "" {
				src = "Persona"
			}
			if err := e.Store.appendProjectLog(p.Slug, now, src, u.Log, uu.OpID); err != nil {
				return "", err
			}
			if u.Summary == "" {
				p.markDirty()
			}
		}
		if uu.Refresh {
			// Asked for by the owner or the assistant: the next round rewrites the summary, past the cooldown (pacing.go).
			p.askRewrite()
		}
		p.Aliases = removeStrings(p.Aliases, u.RemoveAliases)
		if keyed {
			if uu.hasTreeEdit() {
				tree := treeFields{Parent: p.Parent, Milestones: p.Milestones, LockedFields: p.LockedFields}
				uu.replayTree.apply(&tree)
				p.Parent, p.Milestones, p.LockedFields = tree.Parent, tree.Milestones, tree.LockedFields
			}
			if err := e.unlink(KindProject, p.Slug, u, le); err != nil {
				return "", err
			}
			if uu.replayPrimaryApplied {
				return p.Slug, nil
			}
		}
		removedPeople, err := e.removalTargets(le, KindPerson, "projects", p.Slug, u.RemovePeople)
		if err != nil {
			return "", err
		}
		removedChats, err := e.removalTargets(le, KindChat, "projects", p.Slug, u.RemoveChats)
		if err != nil {
			return "", err
		}
		p.People = removeStrings(p.People, removedPeople.ids)
		p.Chats = removeStrings(p.Chats, removedChats.ids)
		le.removed(&p.Tagging, "people", removedPeople.existing...)
		le.removed(&p.Tagging, "chats", removedChats.existing...)
		le.allowed(&p.Tagging, "people", "chats")
		p.Updated = now
		if u.Summary != "" {
			if writer == UserWriter {
				p.SummaryOrigin = OriginHuman
			} else {
				p.SummaryOrigin = OriginAgent
			}
		}
		replay.summary = u.Summary
		if err := e.Store.putEntity(KindProject, p.Slug, p, &p.Tagging, true, replay); err != nil {
			return "", err
		}
		if !keyed && u.Summary != "" {
			if err := e.Store.putSummary(KindProject, p.Slug, u.Summary, true, writer); err != nil {
				return "", err
			}
		}
		if !keyed {
			if err := e.unlink(KindProject, p.Slug, u, le); err != nil {
				return "", err
			}
		}
		e.index(KindProject, p.Slug, p.Name, p.Tagging, p.OneLine, p.Updated)
		return p.Slug, nil
	case KindChat:
		var linked []*Project
		if !keyed {
			for _, slug := range u.Projects {
				if pr, ok := e.Store.Project(slug); ok {
					linked = append(linked, pr)
				}
			}
		}
		writeLinks := func(chatID string) error {
			updateProject := func(pr *Project) error {
				pr.Chats = addUnique(pr.Chats, chatID)
				if u.Lock == nil || *u.Lock {
					pr.LockedFields = addUnique(pr.LockedFields, "chats")
				}
				le.linked(&pr.Tagging, "chats", chatID)
				return e.Store.putEntity(KindProject, pr.Slug, pr, &pr.Tagging, true, linkReplay)
			}
			if keyed {
				return e.Store.updateLinkedProjects(u.Projects, true, func(pr *Project) error {
					if err := updateProject(pr); err != nil {
						return err
					}
					if slices.Contains(pr.Chats, chatID) {
						linked = append(linked, pr)
					}
					return nil
				})
			}
			for _, pr := range linked {
				if err := updateProject(pr); err != nil {
					return err
				}
			}
			return nil
		}
		if keyed {
			chat, found, err := e.Store.ChatStrict(id)
			if err != nil {
				return "", err
			}
			if !found {
				return "", ErrNotFound
			}
			if err := writeLinks(chat.ID); err != nil {
				return "", err
			}
			if err := e.unlink(KindChat, chat.ID, u, le); err != nil {
				return "", err
			}
			if uu.replayPrimaryApplied {
				return chat.ID, nil
			}
		}
		removedPeople, err := e.removalTargets(le, KindPerson, "chats", id, u.RemovePeople)
		if err != nil {
			return "", err
		}
		removedProjects, err := e.removalTargets(le, KindProject, "chats", id, u.RemoveProjects)
		if err != nil {
			return "", err
		}
		replay.summary = u.Summary
		// The chat is read again under chatMu and only the user's fields change: what an ingest wrote meanwhile stays.
		c, ok, err := e.Store.editChatAs(id, true, func(c *Chat) {
			tagUpdate(u, &c.Tagging)
			applySensitiveCategories(uu.SensitiveCategories, &c.Tagging)
			protectUpdate(u, &c.Tagging, le)
			if u.Name != "" {
				c.Name = u.Name
			}
			if u.CommunicationStyle != nil {
				c.CommunicationStyle = SanitizeCommunicationStyle(*u.CommunicationStyle)
			}
			if u.Summary != "" {
				if writer == UserWriter {
					c.SummaryOrigin = OriginHuman
				} else {
					c.SummaryOrigin = OriginAgent
				}
			}
			for _, pr := range linked {
				c.Projects = addUnique(c.Projects, pr.Slug)
				le.linked(&c.Tagging, "projects", pr.Slug)
			}
			if le.user && (len(linked) > 0 || len(le.allow["projects"]) > 0) { // the user's own link, not an extension's
				c.HeldOffProjects = false
			}
			c.People = removeStrings(c.People, removedPeople.ids)
			c.Projects = removeStrings(c.Projects, removedProjects.ids)
			if le.user && le.lockLists && len(removedProjects.ids) > 0 && len(c.Projects) == 0 {
				c.HeldOffProjects = true // took off every project and held the list: compression links it to none
			}
			le.removed(&c.Tagging, "people", removedPeople.existing...)
			le.removed(&c.Tagging, "projects", removedProjects.existing...)
			le.allowed(&c.Tagging, "people", "projects")
		}, replay)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", ErrNotFound
		}
		if !keyed {
			if err := writeLinks(c.ID); err != nil {
				return "", err
			}
			if u.Summary != "" {
				if err := e.Store.putSummary(KindChat, c.ID, u.Summary, true); err != nil {
					return "", err
				}
			}
			if err := e.unlink(KindChat, c.ID, u, le); err != nil {
				return "", err
			}
		}
		e.index(KindChat, c.ID, c.Name, c.Tagging, c.OneLine, c.LastAt)
		return c.ID, nil
	case KindPerson:
		if u.Status != "" && u.Status != "active" && u.Status != "ignored" && u.Status != "self" {
			return "", fmt.Errorf("unknown person status %q", u.Status)
		}
		p, ok, err := e.Store.personForUpdate(id, keyed)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", ErrNotFound
		}
		var linked []string
		if err := e.Store.updateLinkedProjects(u.Projects, keyed, func(pr *Project) error {
			pr.People = addUnique(pr.People, p.ID)
			if u.Lock == nil || *u.Lock {
				pr.LockedFields = addUnique(pr.LockedFields, "people")
			}
			le.linked(&pr.Tagging, "people", p.ID)
			if err := e.Store.putEntity(KindProject, pr.Slug, pr, &pr.Tagging, true, linkReplay); err != nil {
				return err
			}
			if !keyed || slices.Contains(pr.People, p.ID) {
				linked = append(linked, pr.Slug)
			}
			return nil
		}); err != nil {
			return "", err
		}
		var linkedChats []string
		for _, cid := range u.Chats {
			chat, found, err := e.Store.editChatAs(cid, true, func(c *Chat) {
				c.People = addUnique(c.People, p.ID)
				if u.Lock == nil || *u.Lock {
					c.LockedFields = addUnique(c.LockedFields, "people")
				}
				le.linked(&c.Tagging, "people", p.ID)
			}, linkReplay)
			if err != nil {
				return "", err
			}
			if found && (!keyed || slices.Contains(chat.People, p.ID)) {
				linkedChats = append(linkedChats, chat.ID)
			}
		}
		if keyed {
			if uu.Profile != nil {
				profileReplay := replayMetadataEdit{opID: uu.OpID, step: replayProfile}
				if _, err := e.Store.putProfile(id, UserWriter, uu.Profile, now, profileReplay); err != nil {
					return "", err
				}
			}
			if err := e.unlink(KindPerson, p.ID, u, le); err != nil {
				return "", err
			}
			if uu.replayPrimaryApplied {
				return p.ID, nil
			}
		}
		removedChats, err := e.removalTargets(le, KindChat, "people", p.ID, u.RemoveChats)
		if err != nil {
			return "", err
		}
		removedProjects, err := e.removalTargets(le, KindProject, "people", p.ID, u.RemoveProjects)
		if err != nil {
			return "", err
		}
		// Changed on the person as read again under personMu: what the pipeline linked meanwhile stays.
		p, _, err = e.Store.updatePerson(id, true, nil, func(p *Person) bool {
			tagUpdate(u, &p.Tagging)
			applySensitiveCategories(uu.SensitiveCategories, &p.Tagging)
			protectUpdate(u, &p.Tagging, le)
			if uu.createsEntity() && u.Name != "" {
				p.Name = u.Name
			}
			if u.Note != "" {
				p.Note = oneLine(u.Note)
			}
			if u.CommunicationStyle != nil {
				p.CommunicationStyle = SanitizeCommunicationStyle(*u.CommunicationStyle)
			}
			if u.Status != "" {
				p.Status = u.Status
			}
			p.Projects = addUnique(p.Projects, linked...)
			le.linked(&p.Tagging, "projects", linked...)
			p.Chats = addUnique(p.Chats, linkedChats...)
			le.linked(&p.Tagging, "chats", linkedChats...)
			p.Chats = removeStrings(p.Chats, removedChats.ids)
			p.Projects = removeStrings(p.Projects, removedProjects.ids)
			le.removed(&p.Tagging, "chats", removedChats.existing...)
			le.removed(&p.Tagging, "projects", removedProjects.existing...)
			le.allowed(&p.Tagging, "chats", "projects")
			return true
		}, replay)
		if err != nil {
			return "", err
		}
		if p == nil {
			return "", ErrNotFound // forgotten meanwhile
		}
		if !keyed {
			if err := e.unlink(KindPerson, p.ID, u, le); err != nil {
				return "", err
			}
		}
		e.index(KindPerson, p.ID, p.Name, p.Tagging, p.Note, p.LastSeen)
		return p.ID, nil
	case KindDoc, KindMeeting, KindEvent:
		it, ok, err := e.Store.itemForUpdate(kind, id, keyed)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", ErrNotFound
		}
		tagUpdate(u, &it.Tagging)
		applySensitiveItem(uu.SensitiveCategories, it)
		protectUpdate(u, &it.Tagging, le)
		if u.Note != "" {
			it.Note = oneLine(u.Note)
		}
		if err := e.Store.updateLinkedProjects(u.Projects, keyed, func(pr *Project) error {
			ref := kind + "/" + SafeID(it.ID)
			pr.Items = addUnique(pr.Items, ref)
			if u.Lock == nil || *u.Lock {
				pr.LockedFields = addUnique(pr.LockedFields, "items")
			}
			le.linked(&pr.Tagging, "items", ref)
			if err := e.Store.putEntity(KindProject, pr.Slug, pr, &pr.Tagging, true, linkReplay); err != nil {
				return err
			}
			if !keyed || slices.Contains(pr.Items, ref) {
				it.Projects = addUnique(it.Projects, pr.Slug)
				le.linked(&it.Tagging, "projects", pr.Slug)
			}
			return nil
		}); err != nil {
			return "", err
		}
		if keyed {
			if err := e.unlink(kind, it.ID, u, le); err != nil || uu.replayPrimaryApplied {
				return it.ID, err
			}
		}
		removedProjects, err := e.removalTargets(le, KindProject, "items", kind+"/"+SafeID(it.ID), u.RemoveProjects)
		if err != nil {
			return "", err
		}
		it.Projects = removeStrings(it.Projects, removedProjects.ids)
		le.removed(&it.Tagging, "projects", removedProjects.existing...)
		le.allowed(&it.Tagging, "projects")
		if err := e.putUserItem(kind, it.ID, it, &it.Tagging, u, le, replay); err != nil {
			return "", err
		}
		e.index(kind, it.ID, it.Title, it.Tagging, it.Note, it.At)
		return it.ID, nil
	case KindTopic:
		if uu.replayPrimaryApplied {
			return id, nil
		}
		if writer == UserWriter {
			e.Store.noteUserTopicEdit(e.now()) // a pass that rearranges topics waits while the user is at it (TopicEditedByUserAt)
		}
		// The curation owns the points (topics.go); by hand the name, the one line, aliases, tags and pinned facts,
		// which the merge reads and never overwrites.
		if u.Summary != "" {
			return "", errors.New("a topic's summary is written from its points: correct it with pinned facts")
		}
		e.Store.topicMu.Lock()
		defer e.Store.topicMu.Unlock()
		t, ok := e.Store.Topic(id)
		if !ok {
			if !uu.createsEntity() {
				return "", ErrNotFound
			}
			t = &Topic{Slug: id, Name: id, Created: now, Updated: now}
		}
		if uu.Parent != nil { // the user's word: checked against the topics as they are now, then locked
			parent, err := e.Store.topicParent(t.Slug, *uu.Parent)
			if err != nil {
				return "", err
			}
			t.Parent = parent
			t.LockedFields = addUnique(t.LockedFields, "parent")
			slices.Sort(t.LockedFields)
			delete(t.Provenance, "parent") // the user takes over an organizing extension's hold (topic_organize.go)
		}
		tagUpdate(u, &t.Tagging)
		applySensitiveCategories(uu.SensitiveCategories, &t.Tagging)
		protectUpdate(u, &t.Tagging, le)
		if u.Name != "" {
			t.Name = oneLine(u.Name)
		}
		if u.Note != "" {
			t.Note = oneLine(u.Note)
		}
		t.Aliases = removeStrings(addUnique(t.Aliases, u.Aliases...), u.RemoveAliases)
		if keyed && (u.Name != "" || u.Note != "") {
			f, err := e.Store.topicFile(t.Slug)
			if err != nil {
				return "", err
			}
			replay.summary = topicSummary(t, f.Points)
		}
		if err := e.Store.putEntity(KindTopic, t.Slug, t, &t.Tagging, true, replay); err != nil {
			return "", err
		}
		if !keyed && (u.Name != "" || u.Note != "") {
			f, err := e.Store.topicFile(t.Slug)
			if err != nil {
				return "", err
			}
			if err := e.Store.writeTopicSummary(t, f.Points); err != nil {
				return "", err
			}
		}
		e.index(KindTopic, t.Slug, t.Name, t.Tagging, t.Note, t.Updated)
		return t.Slug, nil
	case KindRecording:
		id, _ = RecordingID(id)
		// The phone owns the content (PutRecording); by hand only the tags, the pinned facts and the projects.
		e.Store.recMu.Lock()
		defer e.Store.recMu.Unlock()
		r, ok := e.Store.Recording(id)
		if !ok {
			return "", ErrNotFound
		}
		if !uu.replayPrimaryApplied && uu.ExpectedPinned != nil && r.Pinned != *uu.ExpectedPinned {
			return "", ErrConflict
		}
		tagUpdate(u, &r.Tagging)
		applySensitiveCategories(uu.SensitiveCategories, &r.Tagging)
		protectUpdate(u, &r.Tagging, le)
		if err := e.Store.updateLinkedProjects(u.Projects, keyed, func(pr *Project) error {
			ref := kind + "/" + string(r.ID)
			pr.Items = addUnique(pr.Items, ref)
			if u.Lock == nil || *u.Lock {
				pr.LockedFields = addUnique(pr.LockedFields, "items")
			}
			le.linked(&pr.Tagging, "items", ref)
			if err := e.Store.putEntity(KindProject, pr.Slug, pr, &pr.Tagging, true, linkReplay); err != nil {
				return err
			}
			if !keyed || slices.Contains(pr.Items, ref) {
				r.Projects = addUnique(r.Projects, pr.Slug)
				le.linked(&r.Tagging, "projects", pr.Slug)
			}
			return nil
		}); err != nil {
			return "", err
		}
		if keyed {
			if err := e.unlink(kind, string(r.ID), u, le); err != nil || uu.replayPrimaryApplied {
				return string(r.ID), err
			}
		}
		removedProjects, err := e.removalTargets(le, KindProject, "items", kind+"/"+string(r.ID), u.RemoveProjects)
		if err != nil {
			return "", err
		}
		r.Projects = removeStrings(r.Projects, removedProjects.ids)
		le.removed(&r.Tagging, "projects", removedProjects.existing...)
		le.allowed(&r.Tagging, "projects")
		if err := e.putUserItem(kind, string(r.ID), r, &r.Tagging, u, le, replay); err != nil {
			return "", err
		}
		e.index(kind, string(r.ID), r.Name, r.Tagging, r.OneLine, r.StartedAt)
		return string(r.ID), nil
	}
	return "", fmt.Errorf("unknown kind %q", kind)
}

func (e *Engine) putUserItem(kind, id string, value any, tagging *Tagging, update Update, links linkEdit, replay replayMetadataEdit) error {
	if err := e.Store.putEntity(kind, id, value, tagging, true, replay); err != nil {
		return err
	}
	if replay.opID == "" {
		return e.unlink(kind, id, update, links)
	}
	return nil
}

func (e *Engine) projectForUpdate(id string, update UserUpdate, now time.Time) (*Project, error) {
	name := cmp.Or(update.Name, id)
	if target := update.projectTarget; target != nil {
		project, ok, err := e.Store.ProjectStrict(target.Slug)
		if err != nil {
			return nil, err
		}
		if ok {
			if project.Slug != target.Slug {
				return nil, ErrReplayCorruptReceipt
			}
			return project, nil
		}
		if target.MustExist {
			return nil, ErrNotFound
		}
		return &Project{Slug: target.Slug, Name: name, Kind: "short", Status: "active", Created: now}, nil
	}
	if project, ok := e.Store.Project(id); ok {
		return project, nil
	}
	if project := e.FindProject(id); project != nil {
		return project, nil
	}
	slug := Slug(name)
	if slug == "" {
		return nil, errors.New("a project needs a name")
	}
	return &Project{Slug: slug, Name: name, Kind: "short", Status: "active", Created: now}, nil
}

// ProjectsForDir returns the projects whose code directories contain dir on machine (Agents working there).
func (e *Engine) ProjectsForDir(machine, dir string) []*Project {
	var out []*Project
	for _, p := range e.Store.Projects() {
		if !p.Live() {
			continue
		}
		for _, d := range p.Dirs {
			m, path, ok := strings.Cut(d, ":")
			if !ok {
				m, path = "", d
			}
			if (m == "" || m == machine) && (dir == path || strings.HasPrefix(dir, strings.TrimRight(path, "/")+"/")) {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// entries names and ranks linked entities (at most 30 chats and 30 people).
func (e *Engine) entries(projects, chats, people []string) []Entry {
	var out []Entry
	catalog := e.projectSourceLookup()
	for _, slug := range projects {
		if p, ok := e.Store.Project(slug); ok && p.Live() {
			out = append(out, e.projectEntry(p, catalog))
		}
	}
	var cs, ps []Entry
	for _, id := range chats {
		if c, ok := e.Store.Chat(id); ok {
			en := Entry{Kind: KindChat, ID: c.ID, Name: c.Name, OneLine: c.OneLine, Importance: c.Importance,
				Relevance: c.Relevance, Tags: c.Tags, Updated: c.LastAt, Extra: c.Kind}
			sens, cat := SensitivityOfTagging(c.Tagging)
			applyEntrySensitivity(&en, sens, cat)
			cs = append(cs, en)
		}
	}
	for _, id := range people {
		if p, ok := e.Store.Person(id); ok && p.Status != "ignored" && p.Status != "self" {
			en := Entry{Kind: KindPerson, ID: p.ID, Name: p.Name, OneLine: p.Note, Importance: p.Importance,
				Relevance: p.Relevance, Tags: p.Tags, Updated: p.LastSeen}
			sens, cat := SensitivityOfTagging(p.Tagging)
			applyEntrySensitivity(&en, sens, cat)
			ps = append(ps, en)
		}
	}
	Rank(cs)
	Rank(ps)
	return append(append(out, cs[:min(len(cs), 30)]...), ps[:min(len(ps), 30)]...)
}
