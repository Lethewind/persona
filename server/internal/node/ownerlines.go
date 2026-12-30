package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The node's private report of the lines written into its Agents' sessions (#22405, step 3 of #22393;
// docs/design/proposals/owner-utterances.md "The node's private report"; the wire is assistantwire/owner_lines.go).
//
// Where the words come from. Claude Code's UserPromptSubmit hook has a prompt's text, but the apps see every hook event
// (hookEventParams sends none of it, on purpose), it fires only in sessions with Persona's or the global hooks and
// before the line is written, so without the line's id, and Codex and the other runtimes have no such hook. The
// transcript has every line, typed or not, with its id, the same way for Claude Code and Codex: the report reads each
// listed session's transcript as it grows, with a reader of its own (ownerTail) so the watched sessions' shared files
// (transcript_files.go) keep their new items for their watchers, and parses only what was appended.
//
// What it sends. Every user line with words (not a tool's result) of a session the owner may have typed into: not the
// assistant's conversations (the manager has those), not a health conversation, not a subagent's, not a session the
// owner left out (a blocked folder or herdr session never reaches the list; with "Persona-started sessions only" on,
// only those). Each carries its masked text, whether the transcript counts it as a typed turn, the marks the line
// itself has about its sender (ownerMarks) and, for a line Persona's send route wrote, the client_msg_id the node's
// echo ties it to, and the end of the Agent's latest reply before it (#29254: what a short answer such as "ok" answers;
// the reader keeps it as it reads, and one that starts over from a saved position, as after a restart, reads back the
// reply before it once the transcript grows).
// A line Claude Code wrote for a one-shot run of its command line (`claude -p`: the line's own
// entrypoint is "sdk-cli", transcript.ClaudeOneShot) is a program's prompt and goes marked program (#29255), unless its
// session is one where that entrypoint is the owner's: a runtime's row (Paseo runs the command line itself), the desktop
// app's (New Agent starts with it, #15522), one Persona started or forked, or a transcript a runtime names as its own
// (oneShotIsProgram, the exceptions the offline list makes, claude_oneshot.go). The offline list leaves such runs out, but
// only when it finds their entrypoint near the transcript's end, which a run still being written may not have there. A typed line with none of these is looked up with the node's one sender matcher (findSenders,
// senders.go, #22324): the session whose tool call carried its words just before it. The query holds only the runs of
// the line's words the matcher compares (proto.LineSenderQueryFor, from the text before masking; a line under six runes,
// an owner's "ok", whole, against the calls that may have gone to its session, #28730), and only until the line
// is resolved; a search that could not read everything (Stats.Complete false) is asked again the next round, up to
// ownerLinesSearchTries rounds, after which the line goes marked incomplete. It judges nothing: the manager decides with
// the owner_messages rule.
//
// When. A round runs after every tick of the session poll (pollAgents, once a second) on a goroutine of its own, so a
// big first read never holds the list up; the poll only hands it the rows whose transcript grew. The lines a round
// reads wait for the next round before they are queued: an app's send is tied to its line by the echo check, which may
// come just after the line is written.
//
// Reliability. Lines go to a queue kept with the readers' positions in one file (owner-lines.json in the data dir,
// 0600, written whole and renamed), and leave it only when the manager says it took them: a manager away or one that
// refuses keeps them, and a later connection (a resident node carries the report from one connection's Node to the
// next, attach.go) sends them. A position is saved only up to the lines already queued, so a node that stops between
// reading a line and queuing it reads it again. While rounds run, a position-only save can wait up to a minute.
// On restart the node rereads that tail, and the copy keys saved at enqueue time keep previously queued user lines
// out of the queue. The manager also deduplicates on (machine, session, item). The queue keeps the newest
// ownerLinesQueueMost lines and ownerLinesQueueBytes, none older than ownerLinesQueueAge. The copies resume and fork
// write of earlier lines (same second, same words, another session) are sent once (Copies).
//
// A transcript seen for the first time (a new session, or one the file does not name) is read from at most its last
// ownerLinesColdBytes, and its lines count only after Since (when this computer first ran the report: nothing written
// before is sent) and within ownerLinesBackfill; one not written in that long is not read until it grows.

// ownerLinesFile is the report's file in the data dir.
const ownerLinesFile = "owner-lines.json"

// OwnerLinesPath is where the node keeps its report's queue and its readers' positions.
func OwnerLinesPath() string { return filepath.Join(identity.HomeDir(), ownerLinesFile) }

const (
	ownerLinesColdBytes         = 4 << 20        // a transcript first seen is read from at most this much before its end
	ownerLinesReadMost          = 16 << 20       // bytes one round reads of one transcript; the rest the next round
	ownerLinesBackfill          = 24 * time.Hour // a line of a transcript first seen counts only this far back
	ownerLinesCopyKeep          = 24 * time.Hour // how long a line's copy key is kept
	ownerLinesTailKeep          = 7 * 24 * time.Hour
	ownerLinesPositionSaveEvery = time.Minute
	ownerLinesSendWait          = 30 * time.Second
	ownerLinesRetryFirst        = 5 * time.Second
	ownerLinesRetryMost         = 5 * time.Minute
	ownerLinesBatchBytes        = 1 << 20
	ownerLinesSearchWait        = 20 * time.Second // how long one round's sender search may take
	ownerLinesSearchTries       = 10               // rounds a line waits for a complete search before it goes as incomplete
	// ownerLinesSettleAfter: a search that found no sender settles a line only once it ran this long after the line
	// arrived; the sending call may reach its transcript a moment after the line reaches its own (#25394).
	ownerLinesSettleAfter = 10 * time.Second
)

var (
	ownerLinesQueueMost  = 2000
	ownerLinesQueueBytes = 8 << 20
	ownerLinesQueueAge   = 7 * 24 * time.Hour
)

// ownerLinesState is what the file keeps.
type ownerLinesState struct {
	Since  time.Time                `json:"since"`
	Tails  map[string]ownerTailMark `json:"tails,omitempty"`
	Queue  []ownerQueued            `json:"queue,omitempty"`
	Copies map[string]time.Time     `json:"copies,omitempty"`
}

// ownerQueued is a queued line: its report, and while its sender is still looked for, the query (the runs of its words
// the matcher compares, never the words) and the rounds that looked. Only a line with no query left is sent.
type ownerQueued struct {
	Line  assistantwire.OwnerLine `json:"line"`
	Query *proto.SenderQuery      `json:"query,omitempty"`
	Tries int                     `json:"tries,omitempty"`
}

// ownerTailMark is where a reader of one transcript is: the bytes and lines read, a hash of its first line (a file
// rewritten or replaced under the same path starts over) and when it last moved.
type ownerTailMark struct {
	Off   int64     `json:"off"`
	Lines int       `json:"lines"`
	Head  uint32    `json:"head,omitempty"`
	Seen  time.Time `json:"seen"`
}

// ownerRow is one listed session whose transcript grew. program: a line a one-shot run of Claude Code wrote here is a
// program's (oneShotIsProgram).
type ownerRow struct {
	session, path                             string
	runtime, workspace, tab, cwd, title, pane string
	program                                   bool
}

// ownerHeld is a line read in one round and queued in the next.
type ownerHeld struct {
	row     ownerRow
	item    proto.Item
	typed   bool   // the transcript counts it as a typed turn
	program bool   // a program's one-shot run of Claude Code wrote it (ownerRow.program and the line's entrypoint)
	reply   string // the end of the Agent's latest reply before it, unmasked
}

// ownerTail reads one transcript as it grows.
type ownerTail struct {
	path    string
	off     int64
	lines   int
	head    uint32
	partial []byte
	meta    transcript.Meta
	cold    bool // read from a position no file named: its lines count only after Since and within the backfill
	seen    time.Time
	// reply is the end of the Agent's latest reply read so far (its text items since the user line before them, at
	// most ownerReplyKeep bytes, unmasked); replied: a user line came after it, so the Agent's next text starts another.
	// resumed: the reader starts from a saved position and has not read back the reply before it yet (seedReply).
	reply   []byte
	replied bool
	resumed bool
}

// ownerReplySeedBytes is how much of a transcript before a saved position a resumed reader reads back for the reply
// before it: the reply ends where the reader stopped, so its text is in the last few KiB.
const ownerReplySeedBytes = 64 << 10

// noteItem notes what an item says of the reply: an Agent's text is part of it; a user line ends it. An end with
// nothing to say (CodexHeartbeatQuiet) is no reply: the owner still answers the one before it.
func (t *ownerTail) noteItem(it proto.Item) {
	switch {
	case it.CodexHeartbeatQuiet:
	case it.Role == "assistant" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "":
		t.noteReply(strings.TrimSpace(it.Text))
	case ownerUserText(it):
		t.replied = true
	}
}

// ownerUserText: a user line with words, not a tool's result.
func ownerUserText(it proto.Item) bool {
	return it.Role == "user" && it.Kind == proto.KindText && it.ToolUseID == "" && strings.TrimSpace(it.Text) != ""
}

// seedReply reads back the reply before a resumed reader's position (#29254): a node restarted between the Agent's
// reply and the owner's answer to it (every upgrade restarts it) would otherwise send the answer with none. It reads
// at most ownerReplySeedBytes before the position, from the first whole line in them.
func (t *ownerTail) seedReply(fh *os.File) {
	t.resumed, t.meta.OrcaRollout = false, transcript.OrcaRollout(fh)
	start := max(0, t.off-ownerReplySeedBytes)
	buf := make([]byte, t.off-start)
	n, err := fh.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return
	}
	buf = buf[:n]
	if start > 0 { // the window starts inside a line
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return
		}
		buf = buf[i+1:]
	}
	meta := transcript.Meta{OrcaRollout: t.meta.OrcaRollout}
	for line := range bytes.SplitSeq(buf, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		for _, it := range transcript.ParseLine(0, line, &meta) {
			t.noteItem(it)
		}
	}
}

// ownerReplyKeep is how much of a reply a reader keeps before masking: room for what masking takes away.
const ownerReplyKeep = 2 * assistantwire.OwnerLineReplyMax

// noteReply adds an Agent's text item to the reply it belongs to: the latest, or a new one after a user line.
func (t *ownerTail) noteReply(text string) {
	if t.replied {
		t.reply, t.replied = t.reply[:0], false
	}
	if len(t.reply) > 0 {
		t.reply = append(t.reply, '\n')
	}
	t.reply = append(t.reply, text...)
	if len(t.reply) > ownerReplyKeep {
		cut := len(t.reply) - ownerReplyKeep
		for cut < len(t.reply) && !utf8.RuneStart(t.reply[cut]) {
			cut++
		}
		t.reply = append(t.reply[:0], t.reply[cut:]...)
	}
}

// ownerRound is what a round reads, and how it sends and ties lines to Persona's sends.
type ownerRound struct {
	rows []ownerRow
	send func(context.Context, []assistantwire.OwnerLine) error
	// echo gives a session's items the client_msg_id of the sends their lines are (echo.go); nil: as they are.
	echo func(session string, items []proto.Item) []proto.Item
	// senders is the node's sender matcher (Node.findSenders); nil: lines are not looked up.
	senders func(ctx context.Context, lines []proto.SenderQuery) proto.SendersResult
}

// ownerLineReport is a node process's report, carried from one connection's Node to the next.
type ownerLineReport struct {
	path string
	logf func(string, ...any)
	now  func() time.Time

	// feedMu: the poll's side. revs are each session's rev as the poll last handed it on; next waits for the round
	// running (running) to end. A round never holds it while it reads.
	feedMu  sync.Mutex
	revs    map[string]int64
	next    *ownerRound
	running bool

	// mu: the round's side, held through a round.
	mu             sync.Mutex
	loaded         bool
	stopped        bool
	state          ownerLinesState
	tails          map[string]*ownerTail
	committed      map[string]ownerTailMark // the positions up to the lines queued: what the file gets
	held           []ownerHeld
	immediateDirty bool
	positionDirty  bool // committed positions or expired copy keys awaiting a save
	lastSaved      time.Time
	retryAt        time.Time
	retryWait      time.Duration
}

func newOwnerLineReport(path string, logf func(string, ...any)) *ownerLineReport {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &ownerLineReport{path: path, logf: logf, now: time.Now}
}

// grew says whether session's rev moved since the poll last handed it on, and remembers it. A rev of 0 (the list
// knows no size) always counts: the reader's own stat says whether there is anything new.
func (r *ownerLineReport) grew(session string, rev int64) bool {
	r.feedMu.Lock()
	defer r.feedMu.Unlock()
	if r.revs == nil {
		r.revs = map[string]int64{}
	}
	if rev != 0 && r.revs[session] == rev {
		return false
	}
	r.revs[session] = rev
	return true
}

// feed hands a round its rows. A round running takes them when it ends, together with any it was handed meanwhile.
func (r *ownerLineReport) feed(round *ownerRound) {
	r.feedMu.Lock()
	if r.next != nil {
		seen := map[string]bool{}
		for _, row := range round.rows {
			seen[row.path] = true
		}
		for _, row := range r.next.rows {
			if !seen[row.path] {
				round.rows = append(round.rows, row)
			}
		}
	}
	r.next = round
	if r.running {
		r.feedMu.Unlock()
		return
	}
	r.running = true
	r.feedMu.Unlock()
	go r.drain()
}

func (r *ownerLineReport) drain() {
	for {
		r.feedMu.Lock()
		round := r.next
		r.next = nil
		if round == nil {
			r.running = false
			r.feedMu.Unlock()
			return
		}
		r.feedMu.Unlock()
		r.round(round)
	}
}

// round queues the lines the previous round held, reads what the rows' transcripts gained, saves if due and sends.
func (r *ownerLineReport) round(round *ownerRound) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return
	}
	now := r.now()
	r.load(now)
	before := r.positions() // the positions after the lines held: what the file gets once they are queued
	r.queueHeld(round, now)
	r.lookForSenders(round)
	r.held = r.read(round, now)
	if !maps.Equal(before, r.committed) {
		r.positionDirty = true
	}
	r.committed = before
	r.prune(now)
	// Queue changes and their copy keys must reach disk together. A stale position only costs a reread because
	// those keys are already on disk. Only committed positions are eligible for either kind of save.
	if r.immediateDirty || r.positionDirty && r.now().Sub(r.lastSaved) >= ownerLinesPositionSaveEvery {
		r.save()
	}
	if round.send != nil && !now.Before(r.retryAt) {
		r.sendQueue(round.send)
	}
}

// load reads the file once; a missing or broken one starts the report now.
func (r *ownerLineReport) load(now time.Time) {
	if r.loaded {
		return
	}
	r.loaded = true
	r.tails = map[string]*ownerTail{}
	raw, err := os.ReadFile(r.path)
	if err == nil {
		err = json.Unmarshal(raw, &r.state)
	}
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			r.logf("owner lines: %s: %v: starting over", r.path, err)
		}
		r.state = ownerLinesState{}
	}
	if r.state.Since.IsZero() {
		r.state.Since = now
		r.immediateDirty = true
	}
	if r.state.Copies == nil {
		r.state.Copies = map[string]time.Time{}
	}
	r.committed = r.state.Tails
	if r.committed == nil {
		r.committed = map[string]ownerTailMark{}
	}
}

// positions are every reader's position now, and the file's for the paths not read since the node started.
func (r *ownerLineReport) positions() map[string]ownerTailMark {
	out := make(map[string]ownerTailMark, len(r.committed)+len(r.tails))
	for path, m := range r.committed {
		out[path] = m
	}
	for path, t := range r.tails {
		out[path] = ownerTailMark{Off: t.off, Lines: t.lines, Head: t.head, Seen: t.seen}
	}
	return out
}

// read reads every row's transcript and returns its user lines to hold.
func (r *ownerLineReport) read(round *ownerRound, now time.Time) []ownerHeld {
	var held []ownerHeld
	seen := map[string]bool{}
	for _, row := range round.rows {
		if row.path == "" || seen[row.path] {
			continue
		}
		seen[row.path] = true
		t := r.tail(row.path, now)
		if t == nil {
			continue
		}
		off := t.off
		items, oneShot := t.readNew()
		if t.off != off {
			t.seen = now
		}
		after := r.state.Since
		if t.cold {
			after = latest(after, now.Add(-ownerLinesBackfill))
			t.cold = false
		}
		if len(items) == 0 {
			continue
		}
		typed := map[string]bool{}
		for _, p := range transcript.UserInputPositions(items) {
			typed[ownerItemStem(p.ID)] = true
		}
		for _, it := range items {
			if !ownerUserText(it) {
				t.noteItem(it)
				continue
			}
			reply := string(t.reply)
			t.noteItem(it)
			if it.TS.IsZero() || !it.TS.After(after) {
				continue
			}
			stem := ownerItemStem(it.ID)
			held = append(held, ownerHeld{row: row, item: it, typed: typed[stem], program: row.program && oneShot[stem], reply: reply})
		}
	}
	return held
}

// tail is path's reader: the one this process has, else one from the file's position, else a cold one; nil for a file
// not written within the backfill that no reader has yet (read once it grows).
func (r *ownerLineReport) tail(path string, now time.Time) *ownerTail {
	if t := r.tails[path]; t != nil {
		return t
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	t := &ownerTail{path: path, seen: now}
	if m, ok := r.committed[path]; ok {
		t.off, t.lines, t.head, t.resumed = m.Off, m.Lines, m.Head, m.Off > 0
	} else {
		if now.Sub(st.ModTime()) > ownerLinesBackfill {
			return nil
		}
		t.cold = true
	}
	r.tails[path] = t
	return t
}

// queueHeld ties the lines the previous round held to Persona's sends, turns them into reports with their candidates
// and queues them; a copy of a line already queued is left out.
func (r *ownerLineReport) queueHeld(round *ownerRound, now time.Time) {
	if len(r.held) == 0 {
		return
	}
	held := r.held
	r.held = nil
	if round.echo != nil {
		bySession := map[string][]int{}
		for i, h := range held {
			bySession[h.row.session] = append(bySession[h.row.session], i)
		}
		for session, at := range bySession {
			items := make([]proto.Item, len(at))
			for j, i := range at {
				items[j] = held[i].item
			}
			items = round.echo(session, items)
			for j, i := range at {
				held[i].item = items[j]
			}
		}
	}
	for _, h := range held {
		key := ownerCopyKey(h.item.TS, h.item.Text)
		if _, dup := r.state.Copies[key]; dup {
			continue
		}
		r.state.Copies[key] = now
		e := ownerQueued{Line: r.line(h)}
		if round.senders != nil && ownerNeedsSender(e.Line) {
			if q, ok := proto.LineSenderQueryFor(ownerQueryKey(e.Line), h.item.TS, h.row.session, h.row.pane, h.item.Text); ok {
				e.Query = &q
			}
		}
		r.state.Queue = append(r.state.Queue, e)
		r.immediateDirty = true
	}
}

// line is the report of one held line.
func (r *ownerLineReport) line(h ownerHeld) assistantwire.OwnerLine {
	it := h.item
	text, clipped := clipBytes(transcript.MaskSecrets(it.Text), assistantwire.OwnerLineTextMax)
	return assistantwire.OwnerLine{
		SessionID: wireids.SessionID(h.row.session), Item: assistantwire.TranscriptItemID(it.ID), At: it.TS.UTC(),
		Runtime: h.row.runtime, Workspace: h.row.workspace, Tab: h.row.tab, Cwd: h.row.cwd, Title: h.row.title,
		Text: text, Clipped: clipped, Reply: tailBytes(transcript.MaskSecrets(h.reply), assistantwire.OwnerLineReplyMax),
		TypedTurn: h.typed, Marks: ownerMarks(it, h.program), From: it.From,
		ClientMsgID: wireids.ClientMsgID(it.ClientMsgID),
	}
}

// ownerNeedsSender: the line is looked up with the matcher: a typed turn with no mark of another sender (queued only
// says when it was typed) and not one Persona's send route wrote (its record says who sent it), nor a command.
func ownerNeedsSender(l assistantwire.OwnerLine) bool {
	if !l.TypedTurn || l.ClientMsgID != "" || strings.HasPrefix(strings.TrimSpace(l.Text), "/") {
		return false
	}
	for _, m := range l.Marks {
		if m != assistantwire.OwnerLineMarkQueued {
			return false
		}
	}
	return true
}

// ownerQueryKey is a queued line's key in a sender query: its session and item, unique in the queue.
func ownerQueryKey(l assistantwire.OwnerLine) string {
	return string(l.SessionID) + " " + string(l.Item)
}

// lookForSenders asks the matcher once about every queued line still waiting for its sender: a line it finds one for,
// or one a complete search found none for, is resolved; one an incomplete search missed waits for the next round, up
// to ownerLinesSearchTries rounds.
func (r *ownerLineReport) lookForSenders(round *ownerRound) {
	if round.senders == nil {
		return
	}
	var queries []proto.SenderQuery
	for _, e := range r.state.Queue {
		if e.Query != nil && len(queries) < proto.SendersMaxLines {
			queries = append(queries, *e.Query)
		}
	}
	if len(queries) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), ownerLinesSearchWait)
	res := round.senders(ctx, queries)
	cancel()
	found := make(map[string]proto.SenderMatch, len(res.Senders))
	for _, m := range res.Senders {
		found[m.Key] = m
	}
	asked := make(map[string]bool, len(queries))
	for _, q := range queries {
		asked[q.Key] = true
	}
	for i := range r.state.Queue {
		e := &r.state.Queue[i]
		if e.Query == nil || !asked[e.Query.Key] {
			continue
		}
		m, ok := found[e.Query.Key]
		switch {
		case ok:
			m.Key = string(e.Line.Item)
			e.Line.Sender, e.Line.Search = &m, assistantwire.OwnerLineSearchComplete
		case res.Stats.Complete && r.now().Sub(e.Line.At) < ownerLinesSettleAfter:
			continue // too soon to call it no one's: looked for again the next round
		case res.Stats.Complete:
			e.Line.Search = assistantwire.OwnerLineSearchComplete
		default:
			if e.Tries++; e.Tries < ownerLinesSearchTries {
				r.immediateDirty = true
				continue
			}
			e.Line.Search = assistantwire.OwnerLineSearchIncomplete
		}
		e.Query, e.Tries = nil, 0
		r.immediateDirty = true
	}
}

// prune drops what is past its time or over the queue's bounds.
func (r *ownerLineReport) prune(now time.Time) {
	for k, at := range r.state.Copies {
		if now.Sub(at) > ownerLinesCopyKeep {
			delete(r.state.Copies, k)
			r.positionDirty = true
		}
	}
	for path, m := range r.committed {
		if now.Sub(m.Seen) > ownerLinesTailKeep {
			delete(r.committed, path)
			delete(r.tails, path)
			r.positionDirty = true
		}
	}
	r.state.Tails = r.committed
	q := r.state.Queue
	old := now.Add(-ownerLinesQueueAge)
	drop := 0
	for drop < len(q) && q[drop].Line.At.Before(old) {
		drop++
	}
	size := 0
	for _, e := range q[drop:] {
		size += ownerLineSize(e.Line)
	}
	for drop < len(q) && (len(q)-drop > ownerLinesQueueMost || size > ownerLinesQueueBytes) {
		size -= ownerLineSize(q[drop].Line)
		drop++
	}
	if drop > 0 {
		r.state.Queue = slices.Clone(q[drop:])
		r.immediateDirty = true
		r.logf("owner lines: the queue was full or old: %d of the oldest lines dropped", drop)
	}
}

// save writes the file whole under mu (a crash leaves the old one or the new one).
func (r *ownerLineReport) save() {
	raw, err := json.Marshal(r.state)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(r.path), 0o700)
	}
	if err == nil {
		err = writeFileAtomic(r.path, raw) // 0600 (writeAtomic)
	}
	if err != nil {
		r.logf("owner lines: save %s: %v", r.path, err)
		return
	}
	r.immediateDirty, r.positionDirty = false, false
	r.lastSaved = r.now()
}

// stop flushes committed progress when the node exits. A late poll cannot write after this flush.
func (r *ownerLineReport) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	if r.immediateDirty || r.positionDirty {
		r.save()
	}
}

// sendQueue sends the queue's resolved lines (no query left) in batches until none is left or the manager does not
// take one; then it waits longer before the next try, up to ownerLinesRetryMost.
func (r *ownerLineReport) sendQueue(send func(context.Context, []assistantwire.OwnerLine) error) {
	for {
		batch := ownerBatch(r.state.Queue)
		if len(batch) == 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), ownerLinesSendWait)
		err := send(ctx, batch)
		cancel()
		if err != nil {
			r.retryWait = min(max(2*r.retryWait, ownerLinesRetryFirst), ownerLinesRetryMost)
			r.retryAt = r.now().Add(r.retryWait)
			r.logf("owner lines: %d lines not taken (next try in %s): %v", len(batch), r.retryWait, err)
			return
		}
		r.retryWait, r.retryAt = 0, time.Time{}
		taken := make(map[string]bool, len(batch))
		for _, l := range batch {
			taken[ownerQueryKey(l)] = true
		}
		r.state.Queue = slices.DeleteFunc(r.state.Queue, func(e ownerQueued) bool { return e.Query == nil && taken[ownerQueryKey(e.Line)] })
		r.immediateDirty = true
		r.save()
	}
}

// ownerBatch is the queue's first resolved lines that fit one request.
func ownerBatch(q []ownerQueued) []assistantwire.OwnerLine {
	var out []assistantwire.OwnerLine
	size := 0
	for _, e := range q {
		if e.Query != nil {
			continue
		}
		if len(out) == assistantwire.OwnerLinesBatchMax || len(out) > 0 && size+ownerLineSize(e.Line) > ownerLinesBatchBytes {
			break
		}
		size += ownerLineSize(e.Line)
		out = append(out, e.Line)
	}
	return out
}

// ownerLineSize is about what a line takes in the file and on the wire.
func ownerLineSize(l assistantwire.OwnerLine) int {
	return len(l.Text) + len(l.Reply) + len(l.Cwd) + len(l.Title) + 256
}

// readNew parses what was appended since the last read (at most ownerLinesReadMost of it), starting over when the
// file was rewritten or replaced. A cold reader starts at most ownerLinesColdBytes before the end, counting the lines
// before it so that a line's seq (and the id of a line that has none) is what the session's own reader gives it.
// oneShot holds the item stems of the lines Claude Code wrote for a one-shot run (their own entrypoint "sdk-cli").
func (t *ownerTail) readNew() (out []proto.Item, oneShot map[string]bool) {
	fh, err := os.Open(t.path)
	if err != nil {
		return nil, nil
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, nil
	}
	size := st.Size()
	if t.off > 0 && (size < t.off || t.head != 0 && firstLineHash(fh) != t.head) {
		t.off, t.lines, t.head, t.partial, t.meta, t.cold, t.resumed = 0, 0, 0, nil, transcript.Meta{}, true, false
	}
	if t.cold && t.off == 0 && size > ownerLinesColdBytes {
		lines, at, ok := countLinesBefore(fh, size-ownerLinesColdBytes)
		if !ok {
			return nil, nil
		}
		t.off, t.lines, t.head = at, lines, firstLineHash(fh)
		t.meta.OrcaRollout = transcript.OrcaRollout(fh)
	}
	if size == t.off {
		return nil, nil
	}
	if t.resumed { // only once it grows: a transcript no one writes to again needs no reply
		t.seedReply(fh)
	}
	end := min(size, t.off+ownerLinesReadMost)
	buf := make([]byte, end-t.off)
	n, err := fh.ReadAt(buf, t.off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, nil
	}
	data := append(t.partial, buf[:n]...)
	t.off += int64(n)
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		line := data[:i]
		data = data[i+1:]
		t.lines++
		if t.lines == 1 {
			t.head = crc32.ChecksumIEEE(line)
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		t.meta.Entrypoint = "" // only this line's own entrypoint counts
		items := transcript.ParseLine(t.lines, line, &t.meta)
		if len(items) > 0 && items[0].Role == "user" && transcript.ClaudeOneShot(t.meta.Entrypoint) {
			if oneShot == nil {
				oneShot = map[string]bool{}
			}
			oneShot[ownerItemStem(items[0].ID)] = true
		}
		out = append(out, items...)
	}
	t.partial = append([]byte(nil), data...)
	if len(t.partial) > ownerLinesReadMost { // a line this long is no turn: let go
		t.partial = nil
	}
	return out, oneShot
}

// countLinesBefore counts the lines that end before start and returns them with where the line after them begins.
func countLinesBefore(fh *os.File, start int64) (int, int64, bool) {
	buf := make([]byte, 1<<20)
	lines, next := 0, int64(0)
	for at := int64(0); at < start; {
		n, err := fh.ReadAt(buf[:min(int64(len(buf)), start-at)], at)
		for i := 0; i < n; {
			j := bytes.IndexByte(buf[i:n], '\n')
			if j < 0 {
				break
			}
			lines++
			next = at + int64(i+j) + 1
			i += j + 1
		}
		at += int64(n)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, 0, false
		}
		if n == 0 {
			break
		}
	}
	return lines, next, true
}

// firstLineHash is the hash of a file's first line (of its first 64 KiB when that has no line end yet).
func firstLineHash(fh *os.File) uint32 {
	buf := make([]byte, 64<<10)
	n, _ := fh.ReadAt(buf, 0)
	if i := bytes.IndexByte(buf[:n], '\n'); i >= 0 {
		n = i
	}
	return crc32.ChecksumIEEE(buf[:n])
}

// ownerMarks are the marks a line carries about its sender; program: a program's one-shot run of Claude Code wrote it.
func ownerMarks(it proto.Item, program bool) []assistantwire.OwnerLineMark {
	var out []assistantwire.OwnerLineMark
	add := func(ok bool, m assistantwire.OwnerLineMark) {
		if ok {
			out = append(out, m)
		}
	}
	add(it.From != "", assistantwire.OwnerLineMarkPeer)
	add(prompts.ItemSource(it) != nil || prompts.DeliveredSource(it.Text) != nil, assistantwire.OwnerLineMarkEnvelope)
	add(it.Injected != nil || prompts.ParseInjected(it.Text) != nil, assistantwire.OwnerLineMarkInjected)
	add(strings.Contains(it.Text, "<task-notification>"), assistantwire.OwnerLineMarkNotification)
	add(it.Wake, assistantwire.OwnerLineMarkWake)
	add(it.SupervisionUser, assistantwire.OwnerLineMarkSupervision)
	add(it.Botmux != nil, assistantwire.OwnerLineMarkBot)
	add(it.ClientMsgID != "", assistantwire.OwnerLineMarkSendRoute)
	add(it.Queued, assistantwire.OwnerLineMarkQueued)
	add(program, assistantwire.OwnerLineMarkProgram)
	return out
}

// ownerCopyKey keys a line's copies: its second and its words.
func ownerCopyKey(at time.Time, text string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(text)))
	return at.UTC().Format("20060102T150405") + ":" + hex.EncodeToString(sum[:8])
}

// ownerItemStem is the line part of an item id (before "#").
func ownerItemStem(id string) string {
	stem, _, _ := strings.Cut(id, "#")
	return stem
}

// clipBytes cuts s to at most most bytes on a rune boundary.
func clipBytes(s string, most int) (string, bool) {
	if len(s) <= most {
		return s, false
	}
	end := most
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end], true
}

// tailBytes is s's last most bytes, cut on a rune boundary, trimmed.
func tailBytes(s string, most int) string {
	if len(s) > most {
		cut := len(s) - most
		for cut < len(s) && !utf8.RuneStart(s[cut]) {
			cut++
		}
		s = s[cut:]
	}
	return strings.TrimSpace(s)
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// ---- the Node's part ----

// feedOwnerLines hands the report the poll's rows whose transcript grew, while the manager takes it
// (managerOwnerLines).
func (n *Node) feedOwnerLines(list []proto.Session, pass *listRound) {
	if !n.managerOwnerLines.Load() || n.peer == nil {
		return
	}
	r := n.ownerLineReport()
	var visible map[string]bool
	if n.personaStartedSessionsOnly.Load() {
		visible = map[string]bool{}
		for _, s := range n.visibleSessions(list) {
			visible[s.SessionID] = true
		}
	}
	var rows []ownerRow
	var unlisted, forked map[string]bool
	var persona []string
	programs := sync.OnceFunc(func() { // read only when a row is handed on
		unlisted, persona = n.runtimes.unlistedTranscripts(), n.personaProjectDirs()
		n.mu.Lock()
		forked = maps.Clone(n.forked)
		n.mu.Unlock()
	})
	for i := range list {
		s := &list[i]
		id := s.SessionID
		if !validID(id) || s.Assistant || strings.Contains(id, subagentSep) || identity.SpaceOf(s.Cwd) == identity.SpaceHealth ||
			(visible != nil && !visible[id]) {
			continue
		}
		rowPass := pass
		if pass.codexFacts().rowUnavailable(id) {
			// A carried-forward row has no current transcript observation in the list pass.
			rowPass = nil
		}
		if n.isAssistantSessionIn(id, rowPass) || !r.grew(id, s.Rev) {
			continue
		}
		path := n.transcriptPathIn(id, rowPass)
		if path == "" {
			continue
		}
		programs()
		rows = append(rows, ownerRow{session: id, path: path, runtime: s.Agent, workspace: s.SpaceName, tab: s.SlotName,
			cwd: s.Cwd, title: s.Title, pane: s.PaneID, program: n.oneShotIsProgram(s, path, unlisted, forked, persona)})
	}
	peer := n.peer
	r.feed(&ownerRound{
		rows: rows,
		send: func(ctx context.Context, lines []assistantwire.OwnerLine) error {
			_, err := buswire.Call(ctx, peer, assistantwire.OwnerLinesMethod, assistantwire.OwnerLinesRequest{Lines: lines})
			return err
		},
		echo:    n.ownerLinesEchoed,
		senders: n.findSenders,
	})
}

// ownerLinesEchoed gives items of session the client_msg_id of the app's sends they are: a send the node still looks
// for is looked for first, as the hub's echo check does (readEcho), on the session's own reader.
func (n *Node) ownerLinesEchoed(session string, items []proto.Item) []proto.Item {
	if !n.echoes.Known(session) {
		return items
	}
	if _, waiting := n.echoes.WaitingFrom(session, transcriptindex.EchoInTranscript); waiting {
		if f, err := n.file(session); err == nil && n.refresh(session, f) == nil {
			n.echoed(session, f, nil)
		}
	}
	return n.echoes.Tag(session, transcriptindex.EchoInTranscript, items)
}

// ownerLineReport is the report this Node feeds: the resident node's, carried from one connection to the next
// (attach.go), else one of its own over the same file.
func (n *Node) ownerLineReport() *ownerLineReport {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ownerLines == nil {
		n.ownerLines = newOwnerLineReport(OwnerLinesPath(), n.logger.Printf)
	}
	return n.ownerLines
}
