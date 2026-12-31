package transcript

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Claude Code's transcript is a tree: every line has a uuid and a parentUuid. A conversation is mostly one chain, but
// going back to an earlier message (/rewind, editing a sent message with ↑) writes the next message as a second child
// of the line before the one it replaces. The file is only ever appended to, so the turns that were gone back over
// stay in it, and a reader that takes the lines in order shows both. Claude itself continues from the last line
// written.
//
// What is followed here is the narrowest thing that identifies this: two of the user's own messages hanging from the
// same parent, the earlier one having been answered (an assistant line grew from it). That one, and everything that
// grew from it, is an abandoned branch and is left out of the items (the later one may itself be abandoned by a
// third). An earlier message nothing answered is not one: pressing Esc on a message that has no reply yet and sending
// it again (or another) writes the same two siblings, and there is nothing that was gone back over — hiding it cut the
// interrupted turn from the chat (#3036). Claude took that message back: it stays, marked withdrawn (withdrawn.go,
// #24231). Other forks are ordinary — parallel tool results, an attachment beside a reply, a hook's line — and a
// compaction starts a new chain (parentUuid null) on purpose, so the walk back from the last line, which is what a
// resume does, would lose them: it is not used.
//
// A rewind done in the terminal writes nothing either, and the next line Claude writes need not be a message: after a
// while away it writes a recap (system away_summary) hanging from where the user went back to, and that may be all the
// file says for hours. So a system line is taken for going back too, more narrowly: it has to hang beside one of the
// user's messages that was answered and whose turn ended (a turn_duration line grew from it). A system line written
// with the parent it had before a message came in (a recap worked out while the user typed) then leaves a turn still
// going alone. Across the recorded transcripts (about 19.7k, 2026-11-06) a system line beside an answered message
// turned up once, and that was a rewind; beside a message nothing answered it turned up too (#3036's case: kept).
// The message the user sent next in that transcript hung from the recap, not from where they went back to: without
// the system line, the rewind would not have been seen even then.
//
// Clients hold items they were already sent. A branch is abandoned when the next message or system line is written (or
// when the node itself rewound, File.Rewound), so the history token (Span.History) carries how many abandoned branches the file has:
// it changes then, and a client that sees it change starts over (docs/protocol/protocol.md "Continuity of items"), as it does for a
// file that was rewritten. The token is a function of the file, so it is the same across node restarts, and for a big
// file opened by its end once the file was read whole (branch_record.go).

// treeLine is what parseLine saw of a line's place in the tree.
type treeLine struct {
	seq          int
	uuid, parent string
	sidechain    bool
	assistant    bool // the line is the assistant's (a reply, a tool call): the message it grew from was answered
	user         bool // any non-meta user line (including compact summary, usable as --resume-session-at anchor)
	system       bool // a system line (a recap, a turn's duration, a notice)
	turnEnd      bool
	compact      bool // compact_boundary system line
	turnStart    bool // an image-only or task-notification skipped prompt opened a model turn
	ts           time.Time
	raw          []byte
	// said / saidAt: the agent's words on this line (Meta.LastText / LastTextAt as it set them); spoke says it wrote
	// text at all (said is "" for botmux's sentinel alone).
	said   string
	saidAt time.Time
	spoke  bool
}

// treeRec is a line with a uuid, as the tree keeps it: prompt says it is one of the user's own messages, reply that it
// is the assistant's, system that it is a system line and turnEnd a turn_duration one. Only Tail keeps raw for
// visible-record replay; hasOutcome is false for a structural-only skipped tool result or compact summary.
// round: it is a supervision message sent as a round of the background supervisor (prompts.IsSuperviseRound, #7315).
type treeRec struct {
	seq          int // the line's number in the file (0: Tail's, which does not know it)
	uuid, parent string
	prompt       bool
	reply        bool
	user         bool
	system       bool
	turnEnd      bool
	compact      bool
	turnStart    bool
	wake         bool
	raw          []byte
	errorLine    string
	hasOutcome   bool
	round        bool
	preview      string
	itemID       string
	ts           time.Time
}

// branchTree tracks the lines read so far (file order) and which of them lie on abandoned branches.
type branchTree struct {
	recs    []treeRec
	replies map[string]bool     // lines that are the assistant's
	users   map[string]bool     // non-meta user lines (including compact summary)
	prompts map[string]bool     // user prompt lines
	compact map[string]bool     // compact_boundary lines
	rounds  map[string]bool     // the background supervisor's rounds (treeRec.round)
	ends    map[string]bool     // turn_duration lines
	kids    map[string][]string // parent → the lines hanging from it
	last    map[string]string   // parent → the latest message of the user's hanging from it
	hidden  map[string]bool     // lines on abandoned branches
	roots   map[string]bool     // where each abandoned branch starts
	manual  map[string]bool     // roots set by File.Rewound / RewoundAt / RewoundFrom: they survive a rebuild
	// cuts: manual root → the last line File.RewoundFrom left out with it (rewind_point.go); openTo is the line
	// that ends the cut the lines being added are in, "" outside one.
	cuts   map[string]string
	openTo string
	up     map[string]string // line → its parent
	// marked: the lines under a manual root when it was set (the root too). Read again (a rebuild), they are the turn
	// that was gone back over, not Claude going on from it: only a line not among them takes the root back. It survives
	// a rebuild with manual.
	marked map[string]bool
	// revoked: manual roots Claude went on from (a message or a reply of its written under them after they were set,
	// not one of marked): they were not gone back over after all. The File reads itself again without them (RefreshSpan).
	revoked []string
	// systems: system lines (a recap, a notice, an API error); withdrawn: messages Claude Code took back before
	// answering them (withdrawn.go); told: the ones the node told the file of (File.Withdraw), which survive a
	// rebuild; flips: lines whose mark changed since their items were last flagged.
	systems   map[string]bool
	withdrawn map[string]bool
	told      map[string]bool
	flips     []string
	lastRoot  string         // the latest message of the user's with no parent
	index     map[string]int // line → where it is in recs
}

func (t *branchTree) init() {
	if t.kids == nil {
		t.kids, t.last, t.hidden, t.roots = map[string][]string{}, map[string]string{}, map[string]bool{}, map[string]bool{}
		t.replies, t.users, t.prompts, t.compact = map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
		t.ends, t.up, t.rounds = map[string]bool{}, map[string]string{}, map[string]bool{}
		t.systems, t.index = map[string]bool{}, map[string]int{}
	}
}

// add takes the next line. drop says it hangs from an abandoned branch (its items are not shown); newly lists the
// lines it made abandoned (the earlier message of the user's with the same parent, and what grew from it). A message
// abandons that one when it was answered; a system line when it was answered and its turn ended.
func (t *branchTree) add(r treeRec) (drop bool, newly []string) {
	t.init()
	t.recs = append(t.recs, r)
	if _, ok := t.index[r.uuid]; !ok {
		t.index[r.uuid] = len(t.recs) - 1
	}
	t.kids[r.parent] = append(t.kids[r.parent], r.uuid)
	if _, ok := t.up[r.uuid]; !ok {
		t.up[r.uuid] = r.parent
	}
	if r.reply {
		t.replies[r.uuid] = true
	}
	if r.user {
		t.users[r.uuid] = true
	}
	if r.prompt {
		t.prompts[r.uuid] = true
	}
	if r.compact {
		t.compact[r.uuid] = true
	}
	if r.turnEnd {
		t.ends[r.uuid] = true
	}
	if r.round {
		t.rounds[r.uuid] = true
	}
	if r.system {
		t.systems[r.uuid] = true
	}
	// A cut is entered at its first line, once: a resume copies lines, and a copy of that line further on is no second cut. One
	// whose last line was read before it (a copy again) is that first line and what grew from it.
	if last, ok := t.cuts[r.uuid]; ok && t.manual[r.uuid] && t.openTo == "" && t.index[r.uuid] == len(t.recs)-1 {
		if at, read := t.index[last]; !read || at == len(t.recs)-1 {
			t.openTo = last
		}
	}
	if t.openTo != "" { // read again (a rebuild): every line of a cut stays out, whatever it hangs from
		if r.uuid == t.openTo {
			t.openTo = ""
		}
		t.marked[r.uuid], t.hidden[r.uuid] = true, true
		if t.manual[r.uuid] {
			t.roots[r.uuid] = true
		}
		return true, nil
	}
	if t.hidden[r.uuid] {
		return true, nil // a line repeated in the file (a resume copies lines)
	}
	t.goesOnFrom(r) // a withdrawn message Claude went on from after all is not withdrawn
	if r.prompt && t.told[r.uuid] {
		t.withdraw(r.uuid) // read again (a rebuild): it stays withdrawn until something grows from it
	}
	if r.parent != "" && t.hidden[r.parent] {
		if root := t.manualRootOf(r.parent); root != "" && (r.prompt || r.reply) && !t.marked[r.uuid] {
			t.revoked = append(t.revoked, root)
		}
		t.hidden[r.uuid] = true
		return true, nil
	}
	if t.manual[r.uuid] { // read again (a rebuild): it stays rewound
		t.roots[r.uuid] = true
		t.hidden[r.uuid] = true
		return true, nil
	}
	if r.prompt && r.parent == "" {
		// A conversation's first message has no parent, and so has the one sent again after it was taken back (and
		// every message after that, measured on 2.1.337): one with nothing under it and a later one beside it at the
		// root was withdrawn (withdrawn.go). Nothing else is worked out for the root: a compaction starts a chain there.
		if prev := t.lastRoot; prev != "" && prev != r.uuid && !t.hidden[prev] && t.takenBack(prev) {
			t.withdraw(prev)
		}
		t.lastRoot = r.uuid
	}
	if !(r.prompt || r.system) || r.parent == "" {
		return false, nil
	}
	prev := t.last[r.parent]
	if prev == "" && r.prompt {
		// Headless --resume-session-at <assistant_uuid> attaches the new prompt directly under the assistant
		// reply while the earlier prompt hung under a turn_duration/hook metadata line below that same reply.
		prev = t.earlierPromptUnder(r.parent, r.uuid)
	}
	if r.prompt {
		t.last[r.parent] = r.uuid
	}
	if prev == "" || prev == r.uuid || t.hidden[prev] {
		return false, nil
	}
	if r.round || t.rounds[prev] {
		// The background supervisor's rounds all resume at the end of its first turn (#7315): each hangs from that line
		// beside the ones before it on purpose, and none was gone back over. Neither a round nor what comes beside one
		// (a later round, a recap written there) takes the one before for abandoned.
		return false, nil
	}
	if r.prompt && t.takenBack(prev) {
		// The earlier message had nothing under it when this one was written beside it: Claude took it back before
		// answering it (withdrawn.go, #24231). It stays, marked; nothing was gone back over.
		t.withdraw(prev)
		return false, nil
	}
	if answered, ended := t.answered(prev); !answered || !r.prompt && !ended {
		return false, nil
	}
	t.roots[prev] = true
	return false, t.hideFrom(prev)
}

// earlierPromptUnder finds the latest non-hidden user prompt descending from parent strictly through non-message
// metadata lines (such as turn_duration or hook attachments), excluding excludeUUID.
func (t *branchTree) earlierPromptUnder(parent, excludeUUID string) string {
	var found string
	seen := map[string]bool{parent: true, excludeUUID: true}
	queue := append([]string(nil), t.kids[parent]...)
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		if seen[u] || t.hidden[u] {
			continue
		}
		seen[u] = true
		if t.prompts[u] {
			found = u
			continue
		}
		// Never cross a conversation reply, user line, or compaction boundary.
		if t.replies[u] || t.users[u] || t.compact[u] {
			continue
		}
		queue = append(queue, t.kids[u]...)
	}
	return found
}

// manualRootOf is the manual root an abandoned line lies under, "" when it lies under another.
// The walk stops round a cycle (a corrupt file) with Brent's cycle check, matching goesOnFrom.
func (t *branchTree) manualRootOf(uuid string) string {
	if !t.hidden[uuid] {
		return ""
	}
	if t.manual[uuid] {
		return uuid
	}
	tortoise, power, lam := uuid, 1, 1
	for u, ok := t.up[uuid]; ok && t.hidden[u] && u != tortoise; u, ok = t.up[u] {
		if t.manual[u] {
			return u
		}
		if lam == power {
			tortoise, power, lam = u, power*2, 0
		}
		lam++
	}
	return ""
}

// under says a line grew from another (or is it).
func (t *branchTree) under(uuid, root string) bool {
	seen := map[string]bool{}
	for u := uuid; u != "" && !seen[u]; u = t.up[u] {
		if u == root {
			return true
		}
		seen[u] = true
	}
	return false
}

// answered says an assistant line grew from a line (or from what grew from it): there is a turn that would be gone back
// over; ended that a turn_duration line did too. It looks at the lines read so far, which for a line already there is
// everything its branch wrote.
func (t *branchTree) answered(uuid string) (answered, ended bool) {
	seen := map[string]bool{}
	for todo := []string{uuid}; len(todo) > 0; {
		u := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[u] {
			continue
		}
		seen[u] = true
		answered, ended = answered || t.replies[u], ended || t.ends[u]
		if answered && ended {
			break
		}
		todo = append(todo, t.kids[u]...)
	}
	return answered, ended
}

// hideFrom marks a line and everything that grew from it abandoned; it returns the ones that were not yet.
func (t *branchTree) hideFrom(uuid string) []string {
	var out []string
	for todo := []string{uuid}; len(todo) > 0; {
		u := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if t.hidden[u] {
			continue
		}
		t.hidden[u] = true
		out = append(out, u)
		todo = append(todo, t.kids[u]...)
	}
	return out
}

// prepend adds lines that come before the ones read so far (a window earlier in the file) and works the whole tree
// out again, which a branch across the two parts needs. It returns the lines that are newly abandoned.
func (t *branchTree) prepend(older []treeRec) []string {
	if len(older) == 0 {
		return nil
	}
	was := t.hidden
	recs := append(append([]treeRec(nil), older...), t.recs...)
	*t = t.kept()
	t.endCuts(recs)
	for _, r := range recs {
		t.add(r)
	}
	for u := range t.manual {
		if _, ok := t.kids[u]; ok || t.hasRec(u) {
			t.roots[u] = true
			t.hideFrom(u)
		}
	}
	t.openTo = ""
	t.settleCuts()
	var newly []string
	for u := range t.hidden {
		if !was[u] {
			newly = append(newly, u)
		}
	}
	return newly
}

// kept is a new tree with what survives a rebuild: the roots the node set, and the lines that were under them then.
func (t *branchTree) kept() branchTree {
	return branchTree{manual: t.manual, marked: t.marked, told: t.told, cuts: t.cuts}
}

// keptCopy is kept with maps of its own, for a tree built away from this one's lock (cold_scan.go): building it
// changes told.
func (t *branchTree) keptCopy() branchTree {
	if t == nil {
		return branchTree{}
	}
	return branchTree{manual: maps.Clone(t.manual), marked: maps.Clone(t.marked), told: maps.Clone(t.told), cuts: maps.Clone(t.cuts)}
}

// sameKept says t keeps what k kept: nothing set a root, marked a line or told of a withdrawn message since.
func (t *branchTree) sameKept(k branchTree) bool {
	if t == nil {
		return len(k.manual) == 0 && len(k.marked) == 0 && len(k.told) == 0
	}
	return maps.Equal(t.manual, k.manual) && maps.Equal(t.marked, k.marked) && maps.Equal(t.told, k.told) && maps.Equal(t.cuts, k.cuts)
}

// subtree is a line and everything that grew from it, abandoned or not.
func (t *branchTree) subtree(uuid string) []string {
	var out []string
	seen := map[string]bool{}
	for todo := []string{uuid}; len(todo) > 0; {
		u := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
		todo = append(todo, t.kids[u]...)
	}
	return out
}

func (t *branchTree) hasRec(uuid string) bool {
	for _, r := range t.recs {
		if r.uuid == uuid {
			return true
		}
	}
	return false
}

// uuidOf is the transcript line an item id belongs to ("<uuid>#<n>"; a line without a uuid is "line<seq>#<n>").
func uuidOf(id string) string {
	if i := strings.LastIndexByte(id, '#'); i > 0 {
		return id[:i]
	}
	return id
}

// isMessage says the items of a line are one of the user's own messages: typed or sent, not a tool result, a
// notification a background task woke the agent with, or another agent's report.
func isMessage(items []proto.Item) bool {
	for _, it := range items {
		if it.Role == "user" && it.Kind == proto.KindText && !it.Queued && !it.Wake && it.From == "" {
			return true
		}
	}
	return false
}

// withoutLines drops the items of lines in gone.
func withoutLines(items []proto.Item, gone map[string]bool) []proto.Item {
	if len(gone) == 0 || len(items) == 0 {
		return items
	}
	out := items[:0:0]
	for _, it := range items {
		if !gone[uuidOf(it.ID)] {
			out = append(out, it)
		}
	}
	return out
}

func setOf(uuids []string) map[string]bool {
	m := make(map[string]bool, len(uuids))
	for _, u := range uuids {
		m[u] = true
	}
	return m
}

// trackLine puts a line just parsed into the tree. drop says it is on an abandoned branch: its items must not be
// kept. changed reports whether the line hid an earlier branch or flipped any withdrawal flag.
// When it abandons an earlier branch, that branch's items are taken out of *kept and *sent (either may be nil).
func trackLine(t *branchTree, meta *Meta, items []proto.Item, kept, sent *[]proto.Item) (drop, changed bool) {
	tl := meta.tree
	meta.tree = treeLine{}
	if tl.uuid == "" || tl.sidechain || meta.Sidechain || meta.Codex {
		return false, false
	}
	drop, newly := t.add(tl.rec(items))
	if len(newly) > 0 {
		changed = true
		gone := setOf(newly)
		if kept != nil {
			*kept = withoutLines(*kept, gone)
		}
		if sent != nil {
			*sent = withoutLines(*sent, gone)
		}
	}
	// A message marked or unmarked withdrawn (withdrawn.go): its items, kept and in this batch, and the line's own.
	if len(t.flips) > 0 {
		changed = true
		var k, s []proto.Item
		if kept != nil {
			k = *kept
		}
		if sent != nil {
			s = *sent
		}
		t.drainFlips(k, s, items)
	}
	if !drop && t.withdrawn[tl.uuid] {
		for i := range items {
			items[i].Withdrawn = true
		}
	}
	return drop, changed
}

// hasEphemeralState reports whether t carries terminal-only manual rewind or
// withdrawal hints that are not encoded in the JSONL file and must not be
// persisted into the shared per-path items index.
func (t *branchTree) hasEphemeralState() bool {
	return t != nil && (len(t.manual) > 0 || len(t.told) > 0)
}

// primaryPromptItemID returns the item ID of the primary visible user text block on a parsed line,
// skipping leading stripped or context-only blocks (such as <persona-context> snapshots, selected-skill
// instructions, or images) when a visible user text block follows.
func primaryPromptItemID(items []proto.Item) string {
	var fallback string
	for _, it := range items {
		if userMessage(it) {
			if fallback == "" {
				fallback = it.ID
			}
			if strings.TrimSpace(StripInjected(it.Text)) != "" {
				return it.ID
			}
		}
	}
	if fallback != "" {
		return fallback
	}
	if len(items) > 0 {
		return items[0].ID
	}
	return ""
}

func (tl treeLine) rec(items []proto.Item) treeRec {
	prompt := isMessage(items)
	var preview string
	if prompt {
		for _, it := range items {
			if userMessage(it) {
				if clean := strings.TrimSpace(StripInjected(it.Text)); clean != "" {
					preview = clipRunes(clean, 160)
					break
				}
			}
		}
	}
	return treeRec{
		seq:     tl.seq,
		uuid:    tl.uuid,
		parent:  tl.parent,
		prompt:  prompt,
		reply:   tl.assistant,
		user:    tl.user,
		system:  tl.system,
		turnEnd: tl.turnEnd,
		compact: tl.compact,
		round:   prompt && isSuperviseRound(items),
		preview: preview,
		itemID:  primaryPromptItemID(items),
		ts:      tl.ts,
	}
}

func clipRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return strings.Clone(s)
	}
	return string(runes[:maxRunes])
}

// isSuperviseRound says the items of a message are a supervision message sent as a round of the background supervisor
// (prompts.SuperviseRoundMarker): a round, not a rewind (branchTree.add).
func isSuperviseRound(items []proto.Item) bool {
	for _, it := range items {
		if it.Role == "user" && it.Kind == proto.KindText && prompts.IsSuperviseRound(it.Text) {
			return true
		}
	}
	return false
}

// Tail follows the tree over lines read one at a time with ParseLine outside a File (the node's quick read of a
// transcript's end), so that the agent's last words it ends up with are not ones on an abandoned branch: a turn gone back
// over that ended in an API error would otherwise stay the session's last words, and its error the session's.
type Tail struct {
	tree          branchTree
	words         []treeLine      // the lines that said something, in order
	gone          map[string]bool // Rewound's lines still left out
	rewound       []string        // Rewound's lines as it was told them
	modelFallback *proto.ModelRefusal
	revoked       bool
}

// PriorModelFallback supplies the session's fallback from before the quick tail. Settle starts visible-record replay
// from it, not from meta after records on an abandoned branch may have cleared or replaced it.
func (t *Tail) PriorModelFallback(fallback *proto.ModelRefusal) { t.modelFallback = fallback }

// Rewound tells the tail about lines the node itself rewound over (File.RewoundLines): Claude writes nothing for that,
// so they and what grows from them are left out too. All of them, not only where the branch starts: that may be
// before the tail.
func (t *Tail) Rewound(uuids []string) {
	if len(uuids) > 0 {
		t.gone, t.rewound = setOf(uuids), uuids
	}
}

// Revoked says some of the lines Rewound named were not gone back over after all: Claude went on from that turn. rest is
// the ones still left out (another turn the node took for rewound), which the caller keeps instead.
func (t *Tail) Revoked() (rest []string, revoked bool) {
	if !t.revoked {
		return nil, false
	}
	for _, u := range t.rewound {
		if t.gone[u] {
			rest = append(rest, u)
		}
	}
	return rest, true
}

// Line is told about the line ParseLine just read into meta, with the items it returned.
func (t *Tail) Line(meta *Meta, items []proto.Item) { t.line(meta, items, true) }

func (t *Tail) line(meta *Meta, items []proto.Item, recordOutcome bool, skippedStart ...bool) {
	tl := meta.tree
	meta.tree = treeLine{}
	if tl.spoke {
		t.words = append(t.words, tl)
	}
	if tl.uuid == "" || tl.sidechain || meta.Sidechain || meta.Codex {
		return
	}
	rec := tl.rec(items)
	rec.raw = tl.raw
	// A parsed record is replayable. A skipped large prompt is replayable too (its quick-tail transition is real),
	// while a skipped tool result or compact summary is tree shape only.
	rec.hasOutcome = recordOutcome || rec.prompt || len(skippedStart) > 0 && skippedStart[0]
	rec.turnStart = len(skippedStart) > 0 && skippedStart[0] && !rec.prompt
	if len(skippedStart) > 1 {
		rec.wake = skippedStart[1]
	}
	if meta.TurnError != "" {
		rec.errorLine = meta.turnErrorLine
	}
	if (rec.prompt || rec.reply) && t.gone[rec.parent] && !t.gone[rec.uuid] {
		// Claude went on from a line Rewound named: that rewind was not one (File.RewoundAt). The lines of its turn, as
		// far back as the tail goes, stop being left out (another turn's stay out), and the tree is worked out again.
		top := rec.parent
		for seen := map[string]bool{top: true}; ; {
			u, ok := t.tree.up[top]
			if !ok || !t.gone[u] || seen[u] {
				break
			}
			seen[u], top = true, u
		}
		for _, u := range t.tree.subtree(top) {
			delete(t.gone, u)
		}
		t.revoked = true
		recs := t.tree.recs
		t.tree = branchTree{}
		for _, r := range recs {
			t.take(r)
		}
	}
	t.take(rec)
}

// take puts a line into the tree, leaving it out with what grows from it when Rewound named it.
func (t *Tail) take(rec treeRec) {
	t.tree.add(rec)
	if t.gone[rec.uuid] && !t.tree.hidden[rec.uuid] {
		t.tree.roots[rec.uuid] = true
		t.tree.hideFrom(rec.uuid)
	}
}

func skippedTurnStart(e map[string]json.RawMessage) (start, wake bool) {
	if rawString(e["type"]) != "user" || string(e["isCompactSummary"]) == "true" || string(e["isMeta"]) == "true" {
		return false, false
	}
	var message struct {
		Content json.RawMessage `json:"content"`
	}
	_ = json.Unmarshal(e["message"], &message)
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(message.Content, &blocks) == nil {
		for _, b := range blocks {
			if rawString(b["type"]) == "tool_result" {
				return false, false
			}
		}
	}
	start = true
	wake = bytes.Contains(message.Content, []byte("<task-notification>")) || bytes.Contains(e["content"], []byte("<task-notification>"))
	return start, wake
}

// Skipped is told about a line the caller left unparsed for its size (a prompt with an image or a long paste, a big
// tool result). The line still takes its place in the tree: without it a turn whose prompt is one is not found gone
// back over, and one with a big tool result in it is hidden only up to there (the chain breaks at the line). What makes
// it big is not read into the copy that is parsed: an image's data, a tool result's content, the tool's own record of
// it. meta is not touched.
func (t *Tail) Skipped(line []byte) {
	var e map[string]json.RawMessage
	if json.Unmarshal(line, &e) != nil {
		return
	}
	start, wake := skippedTurnStart(e)
	delete(e, "toolUseResult")
	if raw, ok := e["message"]; ok {
		var msg map[string]json.RawMessage
		if json.Unmarshal(raw, &msg) != nil {
			return
		}
		var blocks []map[string]json.RawMessage
		if json.Unmarshal(msg["content"], &blocks) == nil {
			for _, b := range blocks {
				delete(b, "source")
				var typ string
				if json.Unmarshal(b["type"], &typ) == nil && typ == "tool_result" {
					delete(b, "content")
				}
			}
			msg["content"], _ = json.Marshal(blocks)
		}
		e["message"], _ = json.Marshal(msg)
	}
	small, err := json.Marshal(e)
	if err != nil {
		return
	}
	var m Meta
	t.line(&m, parseLine(0, small, &m), false, start, wake)
}

// Settle puts into meta the agent's last words on the lines still in the conversation, when words on an abandoned
// branch were among them (meta is left as it is otherwise). It says whether it changed them; LastText is "" then when
// no words in the lines read are left. A turn error said on such a branch goes too: the conversation that is left did
// not fail there, and nothing older comes back (the user went back to start over). Replaying only the visible raw
// records likewise keeps turn success, open/closed/local state, and automatic resume on the current branch.
func (t *Tail) Settle(meta *Meta) bool {
	if meta.turnErrorLine != "" && t.tree.hidden[meta.turnErrorLine] {
		meta.clearTurnError()
	}
	wordsDropped, outcomeDropped := false, false
	for _, w := range t.words {
		if t.tree.hidden[w.uuid] {
			wordsDropped = true
			break
		}
	}
	for _, rec := range t.tree.recs {
		if t.tree.hidden[rec.uuid] && rec.hasOutcome && len(rec.raw) > 0 {
			outcomeDropped = true
			break
		}
	}
	if !wordsDropped && !outcomeDropped {
		return false
	}
	// Replay the raw records that remain visible, not the parser state that an abandoned turn left behind. ParseLine
	// supplies the real prompt/wake/local/close and error transitions, including idempotent starts and resume state.
	// The pre-tail fallback is replay's initial state; meta may instead describe an abandoned branch's last reply.
	replay := Meta{ModelFallback: t.modelFallback}
	for _, rec := range t.tree.recs {
		if t.tree.hidden[rec.uuid] || !rec.hasOutcome || len(rec.raw) == 0 || rec.errorLine != "" && t.tree.hidden[rec.errorLine] {
			continue
		}
		ParseLine(0, rec.raw, &replay)
		if rec.turnStart {
			replay.ClaudeTurnStarted(rec.wake)
			replay.TurnOpen, replay.TurnClosed = true, false
			replay.LastTurnWake = rec.wake
		}
	}
	meta.TurnOpen, meta.TurnClosed = replay.TurnOpen, replay.TurnClosed
	meta.turnEndedAt, meta.turnEndSeq, meta.turnEndLine = replay.turnEndedAt, replay.turnEndSeq, replay.turnEndLine
	meta.localTurn, meta.beforeLocal = replay.localTurn, replay.beforeLocal
	meta.LastTurnWake, meta.ModelFallback, meta.QuietEnd = replay.LastTurnWake, replay.ModelFallback, replay.QuietEnd
	meta.turnWorked, meta.turnProgress, meta.turnSucceeded = replay.turnWorked, replay.turnProgress, replay.turnSucceeded
	meta.turnRefused = replay.turnRefused
	meta.turnErrorCounted, meta.upstreamStreakReset = replay.turnErrorCounted, replay.upstreamStreakReset
	meta.UpstreamErrorStreak, meta.upstreamErrorLines = replay.UpstreamErrorStreak, replay.upstreamErrorLines
	meta.TurnError, meta.TurnErrorKind, meta.TurnErrorCode = replay.TurnError, replay.TurnErrorKind, replay.TurnErrorCode
	meta.TurnErrorResetsAt, meta.TurnErrorResumes, meta.TurnErrorAfterWork = replay.TurnErrorResetsAt, replay.TurnErrorResumes, replay.TurnErrorAfterWork
	meta.turnErrorLine, meta.resumesSaid = replay.turnErrorLine, replay.resumesSaid
	if wordsDropped {
		meta.LastText, meta.LastTextAt = "", time.Time{}
		for _, w := range t.words {
			if t.tree.hidden[w.uuid] {
				continue
			}
			if w.said != "" {
				meta.LastText = w.said
			}
			meta.LastTextAt = w.saidAt
		}
	}
	return true
}

// squash drops every space: the words of a message, as the user typed them.
func squash(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// Rewound is told by the node that the session was rewound in its terminal to before a message of the user's: the
// occurrence-th one with these words counting from the end. Claude writes nothing for that until the next message, so
// from now on that message and everything after it is left out here too. It says whether it found the message, and
// where the transcript stands (the token has changed: clients start over).
func (f *File) Rewound(prompt string, occurrence int) (Span, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	want := squash(prompt)
	if f.tree == nil || want == "" || occurrence < 1 {
		return Span{}, false
	}
	seen := 0
	for i := len(f.items) - 1; i >= 0; i-- {
		it := f.items[i]
		if !userMessage(it) || squash(it.Text) != want {
			continue
		}
		if seen++; seen < occurrence {
			continue
		}
		return f.rewoundAt(uuidOf(it.ID))
	}
	return Span{}, false
}

// RewoundAt is Rewound for the message on the line uuid: the node saw on the terminal that Claude was rewound to before
// it (node/terminalrewind.go, #5396). False when the file does not have it or it is left out already. Taken back by
// itself when Claude goes on from that message's turn after all (branchTree.add).
func (f *File) RewoundAt(uuid string) (Span, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tree == nil || uuid == "" || f.tree.hidden[uuid] {
		return Span{}, false
	}
	for !f.tree.hasRec(uuid) && f.base > 0 {
		if f.loadOlder() == 0 {
			break
		}
	}
	return f.rewoundAt(uuid)
}

func (f *File) rewoundAt(uuid string) (Span, bool) {
	if !f.tree.hasRec(uuid) {
		return Span{}, false
	}
	if f.tree.manual == nil {
		f.tree.manual, f.tree.marked = map[string]bool{}, map[string]bool{}
	}
	f.tree.manual[uuid], f.tree.roots[uuid] = true, true
	for _, u := range f.tree.subtree(uuid) {
		f.tree.marked[u] = true
	}
	f.items = withoutLines(f.items, setOf(f.tree.hideFrom(uuid)))
	return Span{History: f.history(), From: f.lines, To: f.lines}, true
}

// userMessage says an item is one of the user's own messages (isMessage).
func userMessage(it proto.Item) bool {
	return it.Role == "user" && it.Kind == proto.KindText && !it.Queued && !it.Wake && it.From == ""
}

// LastPrompt is the user's last message in the conversation shown, when a rewind in the terminal to before it is what
// the file would look like: it was answered and its turn ended, and every line written since grew from it (a rewind
// writes nothing). Before is the message before it, First that there is none.
type LastPrompt struct {
	UUID, Text, Before string
	First              bool
}

// LastPrompt: see the type. False when the last message is not such a one.
func (f *File) LastPrompt() (LastPrompt, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tree == nil || len(f.tree.recs) == 0 {
		return LastPrompt{}, false
	}
	// The last message, then the one before it, parsing back (a big file is read from its end) when the lines parsed
	// do not have them.
	before := func(end int) int {
		for i := end - 1; i >= 0; i-- {
			if userMessage(f.items[i]) {
				return i
			}
		}
		return -1
	}
	var p LastPrompt
	i := before(len(f.items))
	for ; i < 0; i = before(len(f.items)) {
		if f.loadOlder() == 0 {
			return LastPrompt{}, false
		}
	}
	p.UUID, p.Text = uuidOf(f.items[i].ID), f.items[i].Text
	for {
		if j := before(i); j >= 0 {
			p.Before = f.items[j].Text
			break
		}
		if f.base == 0 {
			p.First = true
			break
		}
		if f.loadOlder() == 0 {
			return LastPrompt{}, false
		}
		i = -1
		for k, it := range f.items {
			if uuidOf(it.ID) == p.UUID {
				i = k
				break
			}
		}
		if i < 0 {
			return LastPrompt{}, false
		}
	}
	if p.UUID == "" || (!p.First && p.Before == "") || f.tree.hidden[p.UUID] {
		return LastPrompt{}, false
	}
	if answered, ended := f.tree.answered(p.UUID); !answered || !ended {
		return LastPrompt{}, false
	}
	last := f.tree.recs[len(f.tree.recs)-1].uuid
	if !f.tree.under(last, p.UUID) {
		return LastPrompt{}, false
	}
	return p, true
}

// RewoundLines lists the lines on the branches Rewound left out (where each starts and everything that grew from it),
// for a reader that sees only part of the file (Tail.Rewound).
func (f *File) RewoundLines() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tree == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for u := range f.tree.manual {
		for _, v := range f.tree.cutLines(u) {
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out
}

// branchToken is the part of the history token that says how many abandoned branches the file has.
func (f *File) branchToken() string {
	if f.tree == nil {
		return ""
	}
	token := ""
	roots := len(f.tree.roots)
	if f.wasReset() {
		roots++
	}
	for from := range f.tree.cuts {
		if !f.tree.roots[from] {
			roots++ // its lines are not read yet: the token does not move when they are
		}
	}
	if roots > 0 {
		token = fmt.Sprintf(".r%d", roots)
	}
	return token + f.tree.withdrawnToken()
}

// MaxBranchItems bounds a single exported historical branch subtree (#18238).
const MaxBranchItems = 2000

// BranchPoints returns read-only summaries of every abandoned branch root currently recorded in f's tree,
// ordered in file appearance order (oldest first). Supervision rounds (#7315) and unanswered siblings (#3036)
// are never roots and therefore never appear here.
func (f *File) BranchPoints() []proto.BranchPoint {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tree == nil || len(f.tree.roots) == 0 {
		return nil
	}
	out := make([]proto.BranchPoint, 0, len(f.tree.roots))
	for _, r := range f.tree.recs {
		if !f.tree.roots[r.uuid] {
			continue
		}
		anchor := f.tree.conversationAnchor(r.uuid)
		superseded := f.tree.activeSiblingPrompt(r.parent, anchor, r.uuid)
		replacedID := r.itemID
		if replacedID == "" {
			replacedID = r.uuid + "#0"
		}
		out = append(out, proto.BranchPoint{
			RootUUID:       proto.LineUUID(r.uuid),
			AnchorUUID:     proto.LineUUID(anchor),
			SupersededUUID: proto.LineUUID(superseded),
			ReplacedItemID: proto.ItemID(replacedID),
			Preview:        r.preview,
			ItemCount:      len(f.tree.cutLines(r.uuid)),
			Manual:         f.tree.manual[r.uuid],
			CreatedAt:      r.ts.UTC(),
		})
	}
	return out
}

// conversationAnchor walks upward from uuid skipping non-message metadata lines (turn_duration, hooks) to find
// the nearest conversation line (assistant reply, user/compact summary, or compact_boundary) that serves as a
// valid --resume-session-at anchor. Returns "" when uuid has no predecessor anchor (first user message).
func (t *branchTree) conversationAnchor(uuid string) string {
	seen := map[string]bool{uuid: true}
	compactFallback := ""
	for u := t.up[uuid]; u != "" && !seen[u]; u = t.up[u] {
		seen[u] = true
		if t.replies[u] || t.users[u] {
			return u
		}
		if t.compact[u] && compactFallback == "" {
			compactFallback = u
		}
	}
	return compactFallback
}

// activeSiblingPrompt finds the active (non-hidden) user prompt that superseded an abandoned branch hanging under
// directParent or conversationAnchor. Returns "" if no replacement prompt exists yet (pure rewind).
func (t *branchTree) activeSiblingPrompt(directParent, anchor, rootUUID string) string {
	check := func(parent string) string {
		if parent == "" {
			return ""
		}
		if last := t.last[parent]; last != "" && last != rootUUID && !t.hidden[last] && !t.rounds[last] {
			return last
		}
		for _, k := range t.kids[parent] {
			if k != rootUUID && !t.hidden[k] && t.prompts[k] && !t.rounds[k] {
				return k
			}
		}
		return ""
	}
	if s := check(directParent); s != "" {
		return s
	}
	if anchor != "" && anchor != directParent {
		return check(anchor)
	}
	return ""
}

// BranchSubtree reads and parses the items belonging to the abandoned subtree rooted at rootUUID from f.Path.
// When foldWork is true, intermediate tool calls are collapsed with FoldWork (Super Rule 2). At most MaxBranchItems
// items are returned; when exceeded, head and tail halves are kept and partial is true.
func (f *File) BranchSubtree(rootUUID string, foldWork bool) (items []proto.Item, partial bool, err error) {
	f.mu.Lock()
	if f.tree == nil || rootUUID == "" || f.meta.Codex || f.meta.Sidechain {
		f.mu.Unlock()
		return nil, false, fmt.Errorf("branch %s not found", rootUUID)
	}
	if f.base > 0 && f.coldInputs == nil && f.coldHighlights == nil {
		for f.base > 0 {
			if f.loadOlder() == 0 {
				break
			}
		}
	}
	if !f.tree.roots[rootUUID] {
		f.mu.Unlock()
		return nil, false, fmt.Errorf("branch %s not found", rootUUID)
	}
	want := setOf(f.tree.cutLines(rootUUID))
	withdrawn := maps.Clone(f.tree.withdrawn)
	path := f.Path
	sidechain := f.meta.Sidechain
	codex := f.meta.Codex
	f.mu.Unlock()

	fh, err := openTranscript(path)
	if err != nil {
		return nil, false, err
	}
	defer fh.Close()

	var all []proto.Item
	meta := Meta{Sidechain: sidechain, Codex: codex}
	r := bufio.NewReaderSize(fh, 64<<10)
	seq := 0
	for {
		line, readErr := r.ReadBytes('\n')
		if len(line) > 0 {
			seq++
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				parsed := ParseLine(seq, trimmed, &meta)
				tl := meta.tree
				meta.tree = treeLine{}
				if tl.uuid != "" && !tl.sidechain && want[tl.uuid] {
					for _, it := range parsed {
						kept, _ := light(it, false)
						if withdrawn[tl.uuid] {
							kept.Withdrawn = true
						}
						all = append(all, kept)
					}
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, false, readErr
		}
	}
	if foldWork {
		all = f.FoldPage(all, false)
	}
	if len(all) > MaxBranchItems {
		half := MaxBranchItems / 2
		bounded := make([]proto.Item, 0, MaxBranchItems)
		bounded = append(bounded, all[:half]...)
		bounded = append(bounded, all[len(all)-half:]...)
		return bounded, true, nil
	}
	return all, false, nil
}

// RewindPlan is the resolved Claude headless assistant rewind target and anchor (#18238).
type RewindPlan struct {
	targetUUID    string
	targetItemID  string
	prompt        string
	anchorUUID    string
	firstMessage  bool
	beforeCompact bool
	nonUser       bool
	found         bool
	history       string
	// Set by PlanRewindPoint only (rewind_point.go).
	lastUUID string     // the last line cut
	tail     []tailLine // every line cut
	turns    int        // how many turns start in what is cut
	// supervision and relayed count those of the turns a delivered message started: task supervision, and a message relayed
	// from another conversation. They are not sent again.
	supervision, relayed int
	moved                bool // the cut starts earlier than the point asked for
	midTurn              bool // it starts inside a turn, whose beginning stays
	authored             bool // the point is one of the owner's own messages: prompt is its words
	keepCut              bool // the file alone will not tell a later reader what was cut
}

func (p RewindPlan) TargetUUID() string   { return p.targetUUID }
func (p RewindPlan) TargetItemID() string { return p.targetItemID }
func (p RewindPlan) Prompt() string       { return p.prompt }
func (p RewindPlan) AnchorUUID() string   { return p.anchorUUID }
func (p RewindPlan) FirstMessage() bool   { return p.firstMessage }
func (p RewindPlan) BeforeCompact() bool  { return p.beforeCompact }
func (p RewindPlan) NonUser() bool        { return p.nonUser }
func (p RewindPlan) Found() bool          { return p.found }
func (p RewindPlan) History() string      { return p.history }

// Cut is the first and the last line a plan of PlanRewindPoint leaves out; keep says that has to be remembered, since a
// later reader of the file alone would not leave out the same.
func (p RewindPlan) Cut() (from, last string, keep bool) { return p.targetUUID, p.lastUUID, p.keepCut }

// Moved says the cut starts earlier than the point asked for; MidTurn that it starts inside a turn whose beginning stays.
func (p RewindPlan) Moved() bool    { return p.moved }
func (p RewindPlan) MidTurn() bool  { return p.midTurn }
func (p RewindPlan) Authored() bool { return p.authored }
func (p RewindPlan) Turns() int     { return p.turns }

// authoredUserLine reports whether items on one transcript line constitute an editable/rewindable authored user turn.
func authoredUserLine(items []proto.Item) (raw string, authored bool, imageOnly bool) {
	hasText := false
	hasImage := false
	for _, it := range items {
		if it.Role != "user" || it.Queued || it.Wake || it.From != "" || it.Injected != nil || it.Source != nil {
			return "", false, false
		}
		switch it.Kind {
		case proto.KindText:
			if prompts.IsSuperviseRound(it.Text) {
				return "", false, false
			}
			if it.ClientMsgID == "" && prompts.ParseInjected(it.Text) != nil {
				return "", false, false
			}
			if raw != "" && it.Text != "" {
				raw += "\n"
			}
			raw += it.Text
			hasText = true
		case proto.KindImage:
			if it.ToolUseID != "" {
				return "", false, false
			}
			hasImage = true
		default:
			return "", false, false
		}
	}
	if !hasText && !hasImage {
		return "", false, false
	}
	return raw, true, !hasText && hasImage
}

// PlanRewind resolves a Claude assistant rewind target by exact targetItemID (preferred) or legacy prompt/occurrence.
// It inspects active (non-abandoned) items only, rejects non-user lines and messages before the latest active
// compact_boundary, and computes the --resume-session-at anchor UUID (or FirstMessage when no predecessor exists).
func (f *File) PlanRewind(targetItemID, prompt string, occurrence int, promptsAfter *int) RewindPlan {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.base > 0 {
		if f.loadOlder() == 0 {
			break
		}
	}
	plan := RewindPlan{history: f.history()}
	if f.tree == nil || len(f.items) == 0 {
		return plan
	}
	compactSeq := f.latestCompactSeqLocked()

	type lineGroup struct {
		uuid    string
		firstID string
		seq     int
		items   []proto.Item
	}
	var groups []lineGroup
	byUUID := map[string]int{}
	for _, it := range f.items {
		u := uuidOf(it.ID)
		if idx, ok := byUUID[u]; ok {
			groups[idx].items = append(groups[idx].items, it)
			continue
		}
		byUUID[u] = len(groups)
		groups = append(groups, lineGroup{uuid: u, firstID: it.ID, seq: it.Seq, items: []proto.Item{it}})
	}

	var chosen *lineGroup
	var chosenRaw string

	if targetItemID != "" {
		wantUUID := uuidOf(targetItemID)
		idx, ok := byUUID[wantUUID]
		if !ok {
			return plan
		}
		g := &groups[idx]
		raw, authored, _ := authoredUserLine(g.items)
		plan.found = true
		plan.targetUUID = g.uuid
		plan.targetItemID = primaryPromptItemID(g.items)
		if plan.targetItemID == "" {
			plan.targetItemID = g.firstID
		}
		if !authored || !ownersWords(g.items) {
			plan.nonUser = true
			return plan
		}
		chosen, chosenRaw = g, raw
	} else {
		want := squash(prompt)
		if want == "" || occurrence < 1 {
			return plan
		}
		type userPrompt struct {
			g   *lineGroup
			raw string
		}
		var promptsList []userPrompt
		for i := range groups {
			raw, authored, _ := authoredUserLine(groups[i].items)
			if !authored {
				continue
			}
			promptsList = append(promptsList, userPrompt{g: &groups[i], raw: raw})
		}
		seen := 0
		for i := len(promptsList) - 1; i >= 0; i-- {
			raw := promptsList[i].raw
			if squash(raw) != want && squash(StripInjected(raw)) != want {
				continue
			}
			seen++
			if seen != occurrence {
				continue
			}
			if promptsAfter != nil && len(promptsList)-1-i != *promptsAfter {
				return plan
			}
			chosen, chosenRaw = promptsList[i].g, raw
			plan.found = true
			plan.targetUUID = chosen.uuid
			plan.targetItemID = primaryPromptItemID(chosen.items)
			if plan.targetItemID == "" {
				plan.targetItemID = chosen.firstID
			}
			break
		}
		if chosen == nil {
			return plan
		}
	}

	plan.prompt = chosenRaw
	if compactSeq > 0 && chosen.seq < compactSeq {
		plan.beforeCompact = true
		return plan
	}
	anchor := f.tree.conversationAnchor(chosen.uuid)
	if anchor == "" {
		plan.firstMessage = true
	} else {
		plan.anchorUUID = anchor
	}
	return plan
}

// LatestCompactSeq returns the seq of the newest active compact_boundary item currently loaded in f (0 if none).
func (f *File) LatestCompactSeq() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.latestCompactSeqLocked()
}

// MarkBeforeCompact sets BeforeCompact on any item in items whose Seq precedes f's latest active compact_boundary.
// Applied on read responses (session.items / session.item) rather than inside File.Page so File's streaming invariant
// (items returned by Refresh equal items held in Page) stays exact when a compaction line arrives later.
func (f *File) MarkBeforeCompact(items []proto.Item) {
	if len(items) == 0 {
		return
	}
	compactSeq := f.LatestCompactSeq()
	if compactSeq <= 0 {
		return
	}
	for i := range items {
		if items[i].Seq < compactSeq {
			items[i].BeforeCompact = true
		}
	}
}

// latestCompactSeqLocked returns the seq of the newest active compact_boundary item in f.items (0 if none).
// Callers hold f.mu.
func (f *File) latestCompactSeqLocked() int {
	for i := len(f.items) - 1; i >= 0; i-- {
		if f.items[i].Compact != nil {
			return f.items[i].Seq
		}
	}
	return 0
}
