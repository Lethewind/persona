package transcript

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/transcript/diskindex"
)

// Opening a big transcript cold (a node that just started, a session not opened for a while) used to parse all of it
// to answer "the last two exchanges": 22 s for 317 MB on a busy machine, past the hub's timeout. Now a cold open of a
// file over 2×windowBytes counts its lines (fast: no JSON) and parses only a window at the end. Pages and after_seq
// that reach before the window parse the window before it, and so on back to the first line; a full text parses back
// only to the line that names its item (findOlder).
// Session-level Meta (turns, tokens, compactions) needs the whole file: it is worked out when first asked for
// (Meta), outside the file's lock.
//
// The items are exactly the ones a full read gives: what a line turns into depends on earlier lines only through
// the state below, and a window starts with it as it would be — the background-task notifications already
// shown (a repeat is dropped) and the calls they name, the reports subagents handed back before their
// notification, and the last "! cmd" input (its output line becomes the call) are read from the earlier lines that
// mention them, as is ultracode's pending command (its delayed attachment repeats command output), and the request
// whose usage the lines just before put on items (a reply's blocks are lines of their own; item_usage.go), and the
// backgrounded Codex commands still running (their terminal record gives only the result, codexPendingAt).
// Those lines are found by a byte search while counting lines, so a Claude window may start at any line; a
// Codex rollout records an item twice only within its turn, so its windows start at a turn (task_started).

// windowBytes is how much of a big file's end a cold open parses (and how much more each step back parses).
var windowBytes int64 = 8 << 20

// window is what a File keeps while lines at its start are not parsed: where each of those lines starts (and where
// the first parsed one does), and which of them carry state for later lines.
type window struct {
	starts    []int64 // starts[i]: offset of line i+1, for the lines before the first window and its first line
	end       int64   // where the complete lines end (the start of the partial line), for base == len(starts)
	degraded  bool    // a boundary may cut through a Codex turn, so older and parsed items can repeat an id
	notif     []notifSeed
	bash      []int // lines mentioning a "! cmd" (input or output)
	ultracode []int // lines mentioning ultracode attachments or local command output
	// background: lines mentioning a backgrounded Codex command (codexPendingAt); none in most rollouts.
	background []int
	// plan: lines calling a plan tool (planSeed); none in a Codex rollout, whose plan is read another way.
	plan  []int
	codex bool
	orca  bool            // a Codex rollout of a chat Orca runs, as its first line says (Meta.OrcaRollout)
	start int             // the first window's first line: the File's meta parses from there
	ids   map[string]bool // tasks whose earlier notifications the File's meta has seen
}

// notifSeed is a line mentioning a background-task notification, or a subagent handing its report back, and the
// task's id ("" when it could not be read).
type notifSeed struct {
	line int
	id   string
}

var (
	seedNotification = []byte("<task-notification>")
	seedBash         = []byte("<bash-")
	seedUltracode    = []byte("ultra_effort_")
	seedStdout       = []byte("local-command-stdout")
	seedHandback     = []byte(`"senderTaskId":"`)
	seedAgent        = []byte(`"Agent"`)
	seedTask         = []byte(`"Task"`)
	seedAgentID      = []byte(`agentId:`)
	seedAgentRecord  = []byte(`"agentId"`)
	seedPeer         = []byte(`"peer"`)
	seedBackgrounded = []byte(`"backgrounded"`)
	// seedMarkers are what scanLines looks for; seedBackgrounded stays last (it is left out of a Claude transcript).
	seedMarkers = [][]byte{seedNotification, seedBash, seedUltracode, seedStdout, seedHandback, seedAgent, seedTask, seedAgentID,
		seedAgentRecord, seedPeer, seedBackgrounded}
	// seedPlanMarkers find the calls of the plan tools Meta.trackPlan follows (planTools), in a Claude transcript only.
	// Unlike PlanMarkers none starts with a quote, which nearly every few bytes of a transcript hold: a search stops
	// at each byte that starts its marker, and these start with rarer ones (a quoted marker cost the 96 MB benchmark's
	// cold scan 30–65 ms each). The scan checks the quote before a name, and "Task" counts only before the rest of a
	// task tool's name (seedTaskTools).
	seedPlanMarkers = [][]byte{seedTaskTool, []byte(`TodoWrite"`), []byte(`__update_plan"`)}
	seedTaskTool    = []byte("Task")
	seedTaskTools   = [][]byte{[]byte(`Create"`), []byte(`Update"`), []byte(`List"`)}
)

// scanLines reads a file once without parsing it: where each complete line starts, which lines mention a seed marker,
// the first line, and where the last complete line ends (what follows is a line still being written). Big blocks and
// byte searches: a few hundred MB in a fraction of a second.
func scanLines(fh *os.File, size int64) (starts []int64, notif []notifSeed, bash, ultracode, background, plan []int, first []byte, lastNL int64, err error) {
	var s scanState
	if err := scanBlocks(fh, &s, 0, size); err != nil {
		return nil, nil, nil, nil, nil, nil, nil, 0, err
	}
	return scanFinish(fh, s)
}

// openWindow reads a big file cold: counts its lines, parses the window at its end. ok is false when no turn start
// is close enough to the end to make a window worth it (the caller reads the file whole). The scan starts from what
// an earlier one of the same file kept (scan_cache.go), except for a strict read. Callers hold f.mu.
func (f *File) openWindow(fh *os.File, st os.FileInfo, strict bool) (fresh []proto.Item, ok bool, err error) {
	size := st.Size()
	scan := scanLinesCached
	if strict {
		scan = func(_ string, fh *os.File, _ os.FileInfo) ([]int64, []notifSeed, []int, []int, []int, []int, []byte, int64, error) {
			return scanLines(fh, size)
		}
	}
	starts, notif, bash, ultracode, background, plan, first, lastNL, err := scan(f.Path, fh, st)
	if err != nil {
		return nil, false, err
	}
	n := len(starts)
	if n == 0 {
		// There is no complete line yet: one line is still being written, possibly a huge tool result. Do not buffer
		// the whole file waiting for its newline. Skip this truncated prefix; later appends are parsed from the new
		// bytes, and an explicit page back has no line boundary to start from either.
		f.refs = nil
		f.tree = f.freshTree()
		f.meta = Meta{Sidechain: f.meta.Sidechain, Codex: isCodexLine(first)}
		f.items = nil
		f.win = nil
		f.lines, f.base = 0, 0
		f.offset, f.partial = size, nil
		f.partialMeta = false
		f.firstHash = crc32.ChecksumIEEE(first)
		return nil, true, nil
	}
	w := &window{starts: starts, end: lastNL, notif: notif, bash: bash, ultracode: ultracode, background: background, plan: plan, codex: isCodexLine(first), orca: orcaRolloutLine(first)}
	// The window starts at the line windowBytes before the end (Codex: the turn starting there or before).
	from := sort.Search(n, func(i int) bool { return starts[i] >= size-windowBytes })
	b := max(from, 1)
	if w.codex {
		b = f.findTurn(fh, w, b, lastNL, size-4*windowBytes)
	}
	skipData := false
	degraded := false
	if b == 0 {
		degraded = true
		// No turn start is close enough to the end. Parsing the whole file just to find one turns a cold read of a
		// large rollout into the full-file parse this window exists to avoid. Start at the first complete line that
		// begins inside the tail and tolerate the truncated turn before it.
		b = from + 1
	}
	if b > n {
		// No line start lies inside the tail: a single line crosses the whole window. Mark it unparsed so an explicit
		// page back can still ask loadOlder to read it; paging never mistakes it for a line already parsed.
		b, skipData, degraded = n, true, true
	} else if b >= from && lastNL-starts[b-1] > 2*windowBytes {
		// The line holding the window edge is itself enormous. Starting at its beginning would read the whole file
		// again, so skip that truncated line and use only complete lines that begin inside the tail.
		degraded = true
		if from < n {
			b = from + 1
		} else {
			b, skipData = n, true
		}
	}
	if b <= 1 && n > 1 && from <= 1 {
		// The first line is the one crossing the tail boundary; do not read it from byte zero.
		b = 2
		degraded = true
	}
	if b > n {
		b, skipData, degraded = n, true, true
	}
	var data []byte
	if !skipData {
		data = make([]byte, lastNL-starts[b-1])
		if _, err := fh.ReadAt(data, starts[b-1]); err != nil {
			return nil, false, err
		}
	}
	branches, known := f.loadBranches(fh, st, starts, lastNL, strict)
	w.start, w.starts, w.degraded = b, starts[:b], degraded
	parseAt := int64(0)
	if b <= n {
		parseAt = starts[b-1]
	}
	// The tasks the seed read the earlier lines of, notifications and messages (senderTaskId) alike: a new line naming
	// one of them does not read those lines again (seeNotifications), which would start its agent over as running
	// and then drop the notification that ended it as one already shown.
	w.ids = seedTaskIDs(data)
	meta := f.seeded(fh, w, b, lastNL, w.ids)
	var kept []proto.Item
	f.refs = nil
	f.tree = f.freshTree()
	f.parseLines(data, parseAt, b, &meta, f.tree, &kept, &fresh)
	if gone := setOf(f.tree.settleCuts()); len(gone) > 0 { // the window starts inside a cut (rewind_point.go)
		kept, fresh = withoutLines(kept, gone), withoutLines(fresh, gone)
	}
	tail := make([]byte, size-lastNL)
	nr, err := fh.ReadAt(tail, lastNL)
	if err != nil && err != io.EOF {
		return nil, false, err
	}
	tail = tail[:nr]
	f.meta, f.items, f.win = meta, kept, w
	f.lines, f.base, f.offset, f.partial = n, b-1, lastNL+int64(nr), tail
	if skipData {
		// The last complete line was deliberately not parsed. base == len(starts) tells loadOlder that the
		// boundary is w.end, so an explicit page back can still read that line.
		f.base = n
	}
	f.firstHash = crc32.ChecksumIEEE(first)
	f.partialMeta = true
	f.treeWhole, f.branchesEnd = false, 0
	if known && f.restoreBranches(branches) {
		fresh = withoutLines(fresh, f.tree.hidden)
	}
	if f.treeWhole {
		f.tree.syncWithdrawn(fresh)
	}
	f.noteParsed()
	f.persistItemIndex(fh, st)
	return fresh, true, nil
}

// seeNotifications brings the File's meta up to date before it parses new lines (data): notifications of tasks
// it has not seen yet, from lines before the first window, so a repeat arriving now is dropped as a full read
// drops it. Callers hold f.mu.
func (f *File) seeNotifications(data []byte) {
	w := f.win
	if w == nil || !f.partialMeta {
		return
	}
	fresh := map[string]bool{}
	for id := range seedTaskIDs(data) {
		if !w.ids[id] {
			fresh[id], w.ids[id] = true, true
		}
	}
	if len(fresh) == 0 {
		return
	}
	fh, err := openTranscript(f.Path)
	if err != nil {
		return
	}
	defer fh.Close()
	scratch := Meta{Sidechain: f.meta.Sidechain, Codex: w.codex, notified: f.meta.notified, taskCalls: maps.Clone(f.meta.taskCalls),
		handbacks: f.meta.handbacks, agentCalls: maps.Clone(f.meta.agentCalls)}
	last := 0
	for _, s := range w.notif {
		if s.line >= w.start {
			break
		}
		if s.line == last || (s.id != "" && !fresh[s.id]) {
			continue
		}
		last = s.line
		line := make([]byte, w.lineStart(s.line+1, 0)-w.starts[s.line-1])
		if nr, err := fh.ReadAt(line, w.starts[s.line-1]); err == nil || err == io.EOF {
			ParseLine(s.line, bytes.TrimRight(line[:nr], "\n"), &scratch)
		}
	}
	f.meta.notified, f.meta.handbacks = scratch.notified, scratch.handbacks
	for id := range fresh {
		call := scratch.taskCalls[id]
		if call == "" {
			continue
		}
		if f.meta.taskCalls == nil {
			f.meta.taskCalls = map[string]string{}
		}
		f.meta.taskCalls[id] = call
		if agent, ok := scratch.agentCalls[call]; ok {
			if f.meta.agentCalls == nil {
				f.meta.agentCalls = map[string]agentCall{}
			}
			f.meta.agentCalls[call] = agent
		}
	}
}

// lineStart is where line n (1-based) starts; one past the last line known gives end.
func (w *window) lineStart(n int, end int64) int64 {
	if n-1 < len(w.starts) {
		return w.starts[n-1]
	}
	return end
}

// findTurn finds the last line at or before line `at` that starts a turn, not looking at lines starting before
// floor; 0 when there is none. Lines are read back from `at` a block at a time; end is where line `at` ends at the
// latest (the start of the line after it, or the end of the last line).
func (f *File) findTurn(fh *os.File, w *window, at int, end, floor int64) int {
	hi := at
	for hi >= 1 {
		if floor > 0 && w.starts[hi-1] < floor {
			return 0 // every earlier line starts before the bounded search floor
		}
		lo := hi
		for lo > 1 && w.starts[hi-1]-w.starts[lo-2] < windowBytes {
			if floor > 0 && w.starts[lo-2] < floor {
				break
			}
			lo--
		}
		blockEnd := end
		if hi < len(w.starts) {
			blockEnd = w.starts[hi]
		}
		data := make([]byte, blockEnd-w.starts[lo-1])
		nr, err := fh.ReadAt(data, w.starts[lo-1])
		if err != nil && err != io.EOF {
			return 0
		}
		data = data[:nr]
		for n := hi; n >= lo; n-- {
			if w.starts[n-1] < floor {
				return 0
			}
			a := w.starts[n-1] - w.starts[lo-1]
			if a >= int64(len(data)) {
				continue
			}
			z := int64(len(data))
			if n < hi {
				z = min(w.starts[n]-w.starts[lo-1], int64(len(data)))
			}
			line := bytes.TrimRight(data[a:z], "\n")
			if f.startsTurn(n, line, w.codex) {
				return n
			}
		}
		hi = lo - 1
	}
	return 0
}

// startsTurn says whether a Codex rollout's line starts a task (a turn).
func (f *File) startsTurn(_ int, line []byte, _ bool) bool {
	return bytes.Contains(line, []byte(`"type":"task_started"`))
}

// seeded is the parser state for a window starting at line b naming the tasks ids: what the earlier lines leave
// behind that changes what later lines turn into. Notifications already shown (a repeat is dropped), the calls
// they name and the reports handed back: only the earlier lines for a task the window mentions are read. The pending "! cmd": the last earlier line that is a "! cmd"
// input or output decides it. The request whose usage items already carry: the lines just before (seedUsage).
func (f *File) seeded(fh *os.File, w *window, b int, end int64, ids map[string]bool) Meta {
	readLine := func(n int) []byte {
		line := make([]byte, w.lineStart(n+1, end)-w.starts[n-1])
		nr, err := fh.ReadAt(line, w.starts[n-1])
		if err != nil && err != io.EOF {
			return nil
		}
		return bytes.TrimRight(line[:nr], "\n")
	}
	scratch := Meta{Sidechain: f.meta.Sidechain, Codex: w.codex}
	last := 0
	for _, s := range w.notif {
		if s.line >= b {
			break
		}
		if s.line == last || (s.id != "" && !ids[s.id]) {
			continue
		}
		last = s.line
		if line := readLine(s.line); line != nil {
			ParseLine(s.line, line, &scratch)
		}
	}
	const unset = "\x00"
	bash := ""
	for i := len(w.bash) - 1; i >= 0; i-- {
		if w.bash[i] >= b {
			continue
		}
		probe := Meta{Sidechain: f.meta.Sidechain, Codex: w.codex, bashInput: unset}
		if line := readLine(w.bash[i]); line != nil {
			ParseLine(w.bash[i], line, &probe)
		}
		if probe.bashInput != unset {
			bash = probe.bashInput
			break
		}
	}
	ultra := Meta{Sidechain: f.meta.Sidechain, Codex: w.codex, UltracodeSince: f.meta.UltracodeSince}
	for _, n := range w.ultracode {
		if n >= b {
			break
		}
		// Request blobs repeat command output and reminders from the entire conversation. Like node's bgScan,
		// skip huge lines before allocating or decoding them, preserving the bounded cold-open window.
		if w.lineStart(n+1, end)-w.starts[n-1] > 64<<10 {
			continue
		}
		if line := readLine(n); line != nil {
			ParseLine(n, line, &ultra)
		}
	}
	size := func(n int) int64 { return w.lineStart(n+1, end) - w.starts[n-1] }
	plan := planSeed(w.plan, b, f.meta.Sidechain, w.codex, chunkReader(fh, w, end), size)
	usage, codexTotal := f.seedUsage(seedLines{line: readLine, size: size,
		head: func(n int, most int64) []byte {
			head := make([]byte, min(size(n), most))
			nr, err := fh.ReadAt(head, w.starts[n-1])
			if err != nil && err != io.EOF {
				return nil
			}
			return head[:nr]
		},
		tokenCount: func(before int) int {
			at := w.lineStart(before, end)
			return lastMentionWithin(fh, w.starts, at, max(at-seedCodexSearch, 0), [][]byte{codexTokenCount})
		},
	}, b, w.codex)
	var pending map[string]bool
	var pendingIDs []string
	if w.codex {
		pending, pendingIDs = f.codexPendingAt(fh, w, b, end, readLine)
	}
	// A subagent's own work starts at its first user line (a fork's copied context is its first two lines at most): a
	// later window is past it. A window at the second line is past it when the first line is the subagent's prompt.
	sawUser := b > 2
	if b == 2 && f.meta.Sidechain {
		if line := readLine(1); line != nil {
			probe := Meta{Sidechain: true}
			ParseLine(1, line, &probe)
			sawUser = probe.sawUser
		}
	}
	return Meta{Sidechain: f.meta.Sidechain, Codex: w.codex, OrcaRollout: w.orca, notified: scratch.notified, taskCalls: scratch.taskCalls,
		handbacks: scratch.handbacks, agentCalls: scratch.agentCalls, bashInput: bash,
		Ultracode: ultra.Ultracode, UltracodeAt: ultra.UltracodeAt, UltracodeSince: ultra.UltracodeSince, ultracodeCommand: ultra.ultracodeCommand,
		usage: usage, codexTotal: tokenuse.CodexTotalFrom(codexTotal), sawUser: sawUser,
		codexPending: pending, codexPendingIDs: pendingIDs,
		codexPlanCalls: plan.codexPlanCalls, codexLastPlan: plan.codexLastPlan, CodexPlanAt: plan.CodexPlanAt,
		planItems: plan.planItems, desktopPlanDeltas: plan.desktopPlanDeltas, planUses: plan.planUses, planPending: plan.planPending, Plan: plan.Plan}
}

// planSeedChunk is how much chunkReader reads at once: a plan call and the lines up to its result, as a rule.
const planSeedChunk = 32 << 10

// chunkReader reads the lines before the parsed ones (line n, nil when it cannot be read) a chunk at a time into one
// buffer, for planSeed, which reads a plan call and then the lines after it. A read per line, or a new buffer per chunk,
// cost a cold page of a transcript with 5,000 task calls about 70 ms in system calls and page faults. A line handed out
// is good until the next call: ParseLine copies what it keeps.
func chunkReader(fh io.ReaderAt, w *window, end int64) func(int) []byte {
	var buf []byte
	var from int64
	return func(n int) []byte {
		start, stop := w.starts[n-1], w.lineStart(n+1, end)
		if start < from || stop > from+int64(len(buf)) {
			size := min(max(stop-start, planSeedChunk), end-start)
			if int64(cap(buf)) < size {
				buf = make([]byte, size)
			}
			nr, err := fh.ReadAt(buf[:size], start)
			if err != nil && err != io.EOF {
				buf = buf[:0]
				return nil
			}
			buf, from = buf[:nr], start
			if stop > from+int64(nr) {
				return nil
			}
		}
		return bytes.TrimRight(buf[start-from:stop-from], "\n")
	}
}

// codexPendingAt is the backgrounded Codex commands a full read has pending when it reaches line b: started in the
// background (codexCommandLines) with no terminal record yet. A window starting with them gives only the result of
// their terminal record, under the call an earlier window shows (#10817). Only the lines that mention such a command
// are read: the backgrounded records scanLines found, and back from b to the turn of each command's last one, the lines
// naming its id. That last record leaves the command pending unless a terminal record for it is in that turn (before
// it: the repeat is dropped as one already finished; after it: it finished) or in a later turn before b. Rollouts
// with no backgrounded command before b read nothing.
func (f *File) codexPendingAt(fh *os.File, w *window, b int, end int64, readLine func(int) []byte) (map[string]bool, []string) {
	last := map[string]int{} // a command's last backgrounded record before b
	for _, n := range w.background {
		if n >= b {
			break
		}
		line := readLine(n)
		if line == nil {
			continue
		}
		items := ParseLine(n, line, &Meta{Codex: true})
		for _, it := range items {
			if it.Kind == proto.KindToolUse && it.ToolUseID != "" && !slices.ContainsFunc(items, func(r proto.Item) bool {
				return r.Kind == proto.KindToolResult && r.ToolUseID == it.ToolUseID
			}) {
				last[it.ToolUseID] = n
			}
		}
	}
	if len(last) == 0 {
		return nil, nil
	}
	turn := map[string]int{} // the line starting the turn of a command's last backgrounded record
	floor := int64(-1)
	var needles [][]byte
	for id, n := range last {
		t := max(f.findTurn(fh, w, n, w.lineStart(n+1, end), 0), 1)
		turn[id] = t
		if floor < 0 || w.starts[t-1] < floor {
			floor = w.starts[t-1]
		}
		needles = append(needles, quoteID(id))
	}
	finished := map[string]bool{}
	for at := w.starts[b-1]; at > floor && len(finished) < len(last); {
		m := lastMentionWithin(fh, w.starts, at, floor, needles)
		if m == 0 {
			break
		}
		if line := readLine(m); line != nil {
			for _, it := range ParseLine(m, line, &Meta{Codex: true}) {
				if it.Kind == proto.KindToolResult && last[it.ToolUseID] > 0 && m >= turn[it.ToolUseID] {
					finished[it.ToolUseID] = true
				}
			}
		}
		at = w.starts[m-1]
	}
	var ids []string
	for id := range last {
		if !finished[id] {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	// oldest first, as a full read queues them; the cap keeps the newest (codexPendingAdd)
	slices.SortFunc(ids, func(a, b string) int { return cmp.Compare(last[a], last[b]) })
	if len(ids) > codexPendingKept {
		ids = ids[len(ids)-codexPendingKept:]
	}
	pending := make(map[string]bool, len(ids))
	for _, id := range ids {
		pending[id] = true
	}
	return pending, ids
}

// codexTokenCount marks a rollout's token_count line (seedCodexTotal).
var codexTokenCount = []byte(`"type":"token_count"`)

var taskIDRe = lazyre.New(`<task-id>([^<]{1,200})</task-id>`)
var seedRequestTypeRe = lazyre.New(`"type"\s*:\s*"(?:api-request-blob|api-request-shape|tools-used)"`)
var peerTaskIDRe = lazyre.New(`"(?:senderTaskId|from)"\s*:\s*"([^"\\]{1,200})"`)

func seedTaskIDs(data []byte) map[string]bool {
	ids := map[string]bool{}
	for _, re := range []*lazyre.Regexp{taskIDRe, peerTaskIDRe} {
		for _, m := range re.FindAllSubmatch(data, -1) {
			ids[string(m[1])] = true
		}
	}
	return ids
}

// parseLines parses complete lines in data (starting at file offset pos, line number n) into meta: the stored (light)
// items go to kept, the ones to send (light, images kept) to sent when it is not nil. Callers hold f.mu.
func (f *File) parseLines(data []byte, pos int64, n int, meta *Meta, tree *branchTree, kept, sent *[]proto.Item) {
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return
		}
		line, at := data[:i], pos
		data, pos = data[i+1:], pos+int64(i)+1
		if len(bytes.TrimSpace(line)) > 0 {
			items := ParseLine(n, line, meta)
			drop, changed := trackLine(tree, meta, items, kept, sent)
			if changed && f.Path != "" {
				f.itemIdx().dirty = true
			}
			if drop { // on a branch that was gone back over (branch.go)
				n++
				continue
			}
			for _, it := range items {
				if sent != nil {
					s, _ := light(it, true)
					*sent = append(*sent, s)
				}
				k, cut := light(it, false)
				*kept = append(*kept, k)
				if cut || it.SourceFingerprint != "" {
					f.rememberLine(n, lineRef{at, i})
				}
				f.rememberLineIndex(n, lineRef{at, i}, it, cut)
			}
		}
		n++
	}
}

// loadOlder parses the window before the parsed lines; it says how many bytes that was (0: nothing left, or the
// file changed). Callers hold f.mu.
func (f *File) loadOlder() int64 {
	got, _ := f.loadOlderWithin(0)
	return got
}

// loadOlderWithin is loadOlder with a byte ceiling. limit <= 0 keeps the unbounded exact path used by explicit
// Page/ensureItems and ensureAfter reads (and by findOlder's own scan); an explicit item lookup can therefore still
// parse a giant line that a backward turn page refused. With a limit, a Codex turn start is searched only inside that
// budget and, when none is found, parsing degrades to a line boundary. If one giant line fills the whole budget,
// nothing is parsed and false tells the caller to stop rather than allocating that line whole. Callers hold f.mu.
func (f *File) loadOlderWithin(limit int64) (int64, bool) {
	block, ok := f.readOlderBlock(f.base, limit, true)
	return block.bytes, ok
}

// olderBlock is one parsed range immediately before upper line hi. firstLine is its first line (or the oversized
// line that stopped it), and items are its parsed items in source order.
type olderBlock struct {
	items     []proto.Item
	firstLine int
	bytes     int64
	tooLarge  bool
}

// readOlderBlock parses lines before hi (hi <= f.base). When commit is true, hi is f.base and the range joins the
// contiguous cached tail: f.items and f.base advance together. When commit is false the call is a detached read for
// a cursor inside the unparsed prefix; it returns the range without changing f.items, f.base, the branch tree or the
// item index, so a later explicit Page/Full/After still reads the skipped gap. Callers hold f.mu.
func (f *File) readOlderBlock(hi int, limit int64, commit bool) (block olderBlock, ok bool) {
	if hi <= 0 || f.base == 0 || f.win == nil {
		return block, false
	}
	hi = min(hi, f.base)
	fh, err := openTranscript(f.Path)
	if err != nil {
		return block, false
	}
	defer fh.Close()
	w := f.win
	end := w.lineStart(hi+1, w.end) // where the upper line starts; w.end when hi == f.base == len(starts)
	if end <= w.starts[0] {
		return block, false // the cursor excludes every remaining line
	}
	st, err := statOpenedTranscript(fh)
	if err != nil || (f.ino != 0 && inode(st) != f.ino) || st.Size() < end {
		return block, false // replaced or truncated: the next Refresh starts over
	}
	from := sort.Search(hi, func(i int) bool { return w.starts[i] >= end-windowBytes })
	b := max(min(from+1, hi), 1)
	degraded := false
	if w.codex {
		floor := int64(0)
		if limit > 0 {
			floor = max(0, end-limit)
		}
		if b = f.findTurn(fh, w, b, end, floor); b == 0 {
			if limit <= 0 {
				b = 1 // the first line starts everything
			} else {
				b = max(min(from+1, hi), 1)
				degraded = true
			}
		}
	}
	if limit > 0 && end-w.starts[b-1] > limit {
		// The chosen block crosses the budget (usually one enormous line at its start). Try the first line start
		// inside the remaining budget; if none exists, the upper line itself is too large. Search and clamp with hi,
		// not f.base: a detached cursor can end before the cached tail.
		target := end - limit
		from = sort.Search(hi, func(i int) bool { return w.starts[i] >= target })
		b = max(min(from+1, hi), 1)
		degraded = true
		if end-w.starts[b-1] > limit {
			block.firstLine, block.tooLarge = hi, true
			return block, false
		}
	}
	data := make([]byte, end-w.starts[b-1])
	if nr, err := fh.ReadAt(data, w.starts[b-1]); err != nil || nr != len(data) {
		return block, false
	}
	meta := f.seeded(fh, w, b, end, seedTaskIDs(data))
	var older []proto.Item
	pre := &branchTree{}
	f.parseLines(data, w.starts[b-1], b, &meta, pre, &older, nil)
	if commit {
		// A branch can start in the lines before and be abandoned in the lines after: the tree is worked out again over
		// both, and what it now holds abandoned goes out of the items already there and the ones just read. A client that
		// had them sees the history token change.
		if f.tree == nil {
			f.tree = &branchTree{}
		}
		if f.treeWhole || f.coldInputs != nil || f.coldHighlights != nil {
			older = withoutLines(older, f.tree.hidden)
			f.tree.syncWithdrawn(older)
		} else {
			if len(f.tree.prepend(pre.recs)) > 0 || len(pre.hidden) > 0 {
				older = withoutLines(older, f.tree.hidden)
				f.items = withoutLines(f.items, f.tree.hidden)
				if f.Path != "" {
					f.itemIdx().dirty = true
				}
			}
			if len(f.tree.flips) > 0 && f.Path != "" {
				f.itemIdx().dirty = true
			}
			f.tree.syncWithdrawn(older)
			f.tree.syncWithdrawn(f.items)
			f.tree.flips = nil
		}
	} else if f.tree != nil {
		older = withoutLines(older, f.tree.hidden)
	}
	if w.codex && (w.degraded || degraded) {
		// A degraded boundary can cut through a turn whose item is also recorded on the parsed side. The two line
		// ranges are disjoint, but the native item id is not; do not prepend a second copy of an id already shown.
		seen := make(map[string]bool, len(f.items))
		for _, it := range f.items {
			if it.ID != "" {
				seen[it.ID] = true
			}
		}
		older = slices.DeleteFunc(older, func(it proto.Item) bool { return it.ID != "" && seen[it.ID] })
	}
	if commit {
		f.items = append(older, f.items...)
		f.base = b - 1
		if f.base == 0 {
			f.coldInputs = nil
			f.coldHighlights = nil
			f.dropColdScans()
		}
		if f.base == 0 && !f.partialMeta {
			f.win = nil
		}
		w.degraded = w.degraded || degraded
		f.noteParsed()
		f.saveBranches(fh, st)
		f.persistItemIndex(fh, st)
	}
	block.items, block.firstLine, block.bytes = older, b, int64(len(data))
	return block, true
}

// pageBudget is how much one page may parse back: a page of a long turn (a subagent's transcript is one prompt and
// hundreds of MB of work) comes back shorter, its earlier part on the next page, instead of parsing the whole file.
func pageBudget() int64 { return 3 * windowBytes }

// ensureItems parses back until more than n items come before beforeSeq (0: the end) — one more than a page of n
// needs, so the page knows whether anything is older — or the first line is parsed, or the page's budget is spent.
// Callers hold f.mu.
func (f *File) ensureItems(beforeSeq, n int) {
	for spent := int64(0); f.base > 0 && f.before(beforeSeq) <= n && (spent < pageBudget() || f.before(beforeSeq) == 0); {
		got := f.loadOlder()
		if got == 0 {
			return
		}
		spent += got
	}
}

// ensureTurns parses back until the page PageTurns takes (`turns` exchanges or maxItems items before beforeSeq) has
// an item before it, or the first line is parsed, or the page's budget is spent and it has an item. When a bounded
// page still has no item, the result is an exclusive before_seq that makes the next request continue: the requested
// cursor (or lines+1 for the latest page) after a budget stop, or f.base when the next line itself is too large and
// must be skipped by this backward page. 0 means no continuation hint. Callers hold f.mu.
func (f *File) ensureTurns(beforeSeq, turns, maxItems int) (nextBefore int) {
	for spent := int64(0); f.base > 0; {
		end := f.before(beforeSeq)
		bounded := f.win != nil && f.win.codex
		// Past the budget a windowed Codex page comes back short, even when it currently has no item: finding a turn
		// start could otherwise read a whole long turn or a giant line. Small files keep the exact older behavior;
		// an explicit Page/item/range read can still go farther without this budget.
		if spent >= pageBudget() && (end > 0 || bounded) {
			if end == 0 && bounded {
				return f.turnContinueBefore(beforeSeq)
			}
			return 0
		}
		start, seen := end, 0
		for start > 0 && seen < turns && end-start < maxItems {
			start--
			if pagePrompt(f.items[start]) {
				seen++
			}
		}
		if start > 0 {
			return 0
		}
		var got int64
		ok, tooLargeLine := true, 0
		if bounded {
			var block olderBlock
			block, ok = f.readOlderBlock(f.base, pageBudget()-spent, true)
			got, tooLargeLine = block.bytes, 0
			if block.tooLarge {
				tooLargeLine = block.firstLine
			}
		} else {
			got = f.loadOlder()
		}
		if !ok || got == 0 {
			if tooLargeLine > 0 {
				return tooLargeLine
			}
			return 0
		}
		spent += got
	}
	return 0
}

// turnContinueBefore is the exclusive line cursor for an empty bounded page that stopped at its byte budget.
func (f *File) turnContinueBefore(beforeSeq int) int {
	if beforeSeq > 0 {
		return beforeSeq
	}
	return f.lines + 1
}

// ensureAfter parses back until everything after afterSeq is parsed. Callers hold f.mu.
func (f *File) ensureAfter(afterSeq int) {
	for f.base > afterSeq && f.loadOlder() > 0 {
	}
}

// findOlder finds an item that is not among the parsed ones in the lines not parsed yet, parsing back only to the last
// of them that names its line: the uuid or Codex item id before the id's "#<n>", quoted as JSON writes it (a Codex
// FileChange's "<id>-<n>" is named by "<id>"), or the seq of a "line<seq>" id unless that Claude line has a uuid
// (its items are named by the uuid). A line that names it without holding it (a child's parentUuid, a call's output)
// sends the search further back. An id no line names loads nothing: a stale or mistyped one used to parse the whole
// file under the lock and keep all of it. Callers hold f.mu.
func (f *File) findOlder(id string) (proto.Item, bool, error) {
	if f.base == 0 || f.win == nil || id == "" {
		return proto.Item{}, false, nil
	}
	fh, err := openTranscript(f.Path)
	if err != nil {
		return proto.Item{}, false, err
	}
	defer fh.Close()
	stem := uuidOf(id)
	if rest, ok := strings.CutPrefix(stem, "line"); ok {
		if n, err := strconv.Atoi(rest); err == nil && n > 0 && strconv.Itoa(n) == rest {
			if n <= f.base && !f.win.codex && claudeLineUUID(fh, f.win.starts, n) != "" {
				return proto.Item{}, false, nil // a stale id: a rewind or a replaced file moved its line
			}
			f.ensureAfter(n - 1)
			if n <= f.base {
				return proto.Item{}, false, fmt.Errorf("could not read transcript line %d", n)
			}
			it, found := f.itemForFull(id)
			return it, found, nil
		}
	}
	needles := [][]byte{quoteID(stem)}
	if i := strings.LastIndexByte(stem, '-'); i > 0 && i < len(stem)-1 && strings.Trim(stem[i+1:], "0123456789") == "" {
		needles = append(needles, quoteID(stem[:i]))
	}
	for f.base > 0 && f.win != nil {
		end := f.win.lineStart(f.base+1, f.win.end)
		line := lastMention(fh, f.win.starts, end, needles)
		if line == 0 {
			return proto.Item{}, false, nil
		}
		base := f.base
		f.ensureAfter(line - 1)
		if it, ok := f.itemForFull(id); ok {
			return it, true, nil
		}
		if f.base == base { // the file changed: loadOlder parsed nothing
			return proto.Item{}, false, nil
		}
	}
	return proto.Item{}, false, nil
}

// claudeLineUUID is the uuid of line n (1-based, starts as in window) of a Claude transcript, which names the line's
// items by it; "" when it has none or cannot be read. The caller knows the file is not a Codex rollout, so the line is
// not tested again.
func claudeLineUUID(fh io.ReaderAt, starts []int64, n int) string {
	if n < 1 || n >= len(starts) {
		return ""
	}
	data := make([]byte, starts[n]-starts[n-1])
	nr, err := fh.ReadAt(data, starts[n-1])
	if err != nil && err != io.EOF {
		return ""
	}
	var e struct {
		UUID string `json:"uuid"`
	}
	if unmarshalLine(data[:nr], &e) != nil {
		return ""
	}
	return e.UUID
}

// quoteID is an id as a JSON string in a transcript line (ids are plain ASCII; the escaping is for odd ones).
func quoteID(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

var lastMentionBlock int64 = 4 << 20

// lastMention is the line (1-based, starts as in window) holding the last of the needles found in the file's bytes
// before end, read back a block at a time; 0 when none is (or the file cannot be read).
func lastMention(fh io.ReaderAt, starts []int64, end int64, needles [][]byte) int {
	return lastMentionWithin(fh, starts, end, 0, needles)
}

// lastMentionWithin is lastMention looking back only to floor.
func lastMentionWithin(fh io.ReaderAt, starts []int64, end, floor int64, needles [][]byte) int {
	if end <= floor {
		return 0
	}
	block := lastMentionBlock
	keep := 0 // a needle split across two blocks
	for _, n := range needles {
		keep = max(keep, len(n)-1)
	}
	buf := make([]byte, min(end-floor, block+int64(keep)))
	for hi := end; hi > floor; {
		lo := max(hi-block, floor)
		data := buf[:min(hi+int64(keep), end)-lo]
		nr, err := fh.ReadAt(data, lo)
		if err != nil && err != io.EOF {
			return 0
		}
		data = data[:nr]
		at := -1
		for _, n := range needles { // the last one, by forward searches: bytes.Index is much faster than LastIndex
			for i := 0; ; {
				j := bytes.Index(data[i:], n)
				if j < 0 {
					break
				}
				at, i = max(at, i+j), i+j+1
			}
		}
		if at >= 0 {
			off := lo + int64(at)
			return sort.Search(len(starts), func(i int) bool { return starts[i] > off })
		}
		hi = lo
	}
	return 0
}

// fullMeta works out the session-level Meta of a file opened by its end: every line, in order, as a full read
// would. It parses outside the lock (it takes as long as a full read), then catches up with lines read meanwhile.
func (f *File) fullMeta() Meta {
	f.mu.Lock()
	if !f.partialMeta {
		m := f.meta.clone()
		f.mu.Unlock()
		return m
	}
	end, lines, gen, path := f.offset-int64(len(f.partial)), f.lines, f.gen, f.Path
	m := Meta{Sidechain: f.meta.Sidechain}
	f.mu.Unlock()
	if parseRange(path, 0, end, 1, &m) != nil {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.meta.clone()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gen != gen || !f.partialMeta {
		return f.meta.clone()
	}
	if f.lines > lines {
		if parseRange(f.Path, end, f.offset-int64(len(f.partial)), lines+1, &m) != nil {
			return f.meta.clone()
		}
	}
	m.tree = treeLine{} // The last line was parser scratch, including its read buffer.
	f.meta, f.partialMeta = m, false
	if f.base == 0 {
		f.win = nil
	}
	return m.clone()
}

// parseRange runs the lines in [from, to) of a file (the first numbered n) through ParseLine for their Meta.
func parseRange(path string, from, to int64, n int, m *Meta) error {
	fh, err := openTranscript(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	r := bufio.NewReaderSize(io.NewSectionReader(fh, from, to-from), 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			if body := line[:len(line)-1]; len(bytes.TrimSpace(body)) > 0 {
				ParseLine(n, body, m)
			}
			n++
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// itemLocation is where Full finds one item without walking the file: the line
// bytes (off, n) and, for items cut on pages, a content-addressed full-item blob.
type itemLocation struct {
	seq       int
	off       int64
	n         int
	blob      diskindex.BlobRef
	hasBlob   bool
	withdrawn bool
}

type itemStem struct {
	seq int
	off int64
	n   int
}

type itemIndex struct {
	locs   map[string]itemLocation
	stems  map[string]itemStem
	meta   diskindex.Meta
	loaded bool
	dirty  bool
	// saved is the record last written while locs and stems are its entries and those of newLocs and newStems, keys it
	// does not have: persistItemIndex adds those to it instead of encoding a long session whole for every line. nil
	// after any other change.
	saved             []byte
	newLocs, newStems []string
}

// forgetSaved says locs or stems changed in another way than by new keys.
func (idx *itemIndex) forgetSaved() { idx.saved, idx.newLocs, idx.newStems = nil, nil, nil }

const itemIndexRecordVersion = 4 // 4: full reply blobs without Codex citation markers.

func (f *File) itemIdx() *itemIndex {
	if f.idx == nil {
		f.idx = &itemIndex{locs: map[string]itemLocation{}, stems: map[string]itemStem{}}
	}
	return f.idx
}

func mergeItemIndex(dst, src *itemIndex) {
	dst.forgetSaved()
	for k, v := range src.locs {
		if old, ok := dst.locs[k]; !ok {
			dst.locs[k] = v
		} else if !old.hasBlob && v.hasBlob && old.off == v.off && old.n == v.n {
			old.blob = v.blob
			old.hasBlob = true
			dst.locs[k] = old
		}
	}
	for k, v := range src.stems {
		if _, ok := dst.stems[k]; !ok {
			dst.stems[k] = v
		}
	}
}

func mergeHotItemIndex(dst, src *itemIndex, base int) {
	dst.forgetSaved()
	for k, v := range src.locs {
		if v.seq <= base {
			continue
		}
		if old, ok := dst.locs[k]; !ok {
			dst.locs[k] = v
		} else if !old.hasBlob && v.hasBlob && old.off == v.off && old.n == v.n {
			old.blob = v.blob
			old.hasBlob = true
			dst.locs[k] = old
		}
	}
	for k, v := range src.stems {
		if v.seq <= base {
			continue
		}
		if _, ok := dst.stems[k]; !ok {
			dst.stems[k] = v
		}
	}
}

// isCurrentDiskFile reports whether path on disk still matches meta's inode,
// size, mtime, and ctime. Called inside diskWriteMu only when reconciling against
// a newer, same-size-rewritten, or different-inode persisted record so truncated
// or rewritten files can replace obsolete caches while stale handles cannot
// downgrade newer ones.
func isCurrentDiskFile(path string, meta diskindex.Meta) bool {
	curSt, err := statTranscript(path)
	if err != nil {
		return false
	}
	curIno := inode(curSt)
	if meta.Inode() != 0 && curIno != 0 && curIno != meta.Inode() {
		return false
	}
	if curSt.Size() != meta.Size() || !curSt.ModTime().Equal(meta.ModTime()) {
		return false
	}
	ct := diskindex.FileChangeTime(curSt)
	if !meta.ChangeTime().IsZero() && !ct.IsZero() && !meta.ChangeTime().Equal(ct) {
		return false
	}
	return true
}

// rememberLineIndex records a parsed line's item locations and externalizes
// cut (oversized) items into the content-addressed blob store. Failures are
// silent: the raw line remains the fallback.
func (f *File) rememberLineIndex(seq int, ref lineRef, it proto.Item, cut bool) {
	if f.Path == "" || it.ID == "" {
		return
	}
	idx := f.itemIdx()
	loc := itemLocation{seq: seq, off: ref.off, n: ref.n, withdrawn: it.Withdrawn}
	if cut {
		if store := diskStore(); store != nil {
			// Clear transient withdrawal state before content-addressed blob storage;
			// decodeBlobItem reapplies current tree/locator withdrawal flags on read.
			blobItem := it
			blobItem.Withdrawn = false
			if data, err := json.Marshal(blobItem); err == nil {
				if bref, err := store.PutBlob(data); err == nil {
					loc.blob, loc.hasBlob = bref, true
				}
			}
		}
	}
	if old, ok := idx.locs[it.ID]; !ok || seq >= old.seq {
		if !ok {
			idx.newLocs = append(idx.newLocs, it.ID)
		} else if old != loc {
			idx.forgetSaved()
		}
		idx.locs[it.ID] = loc
	}
	stem, line := uuidOf(it.ID), itemStem{seq: seq, off: ref.off, n: ref.n}
	if old, ok := idx.stems[stem]; !ok || seq >= old.seq {
		if !ok {
			idx.newStems = append(idx.newStems, stem)
		} else if old != line {
			idx.forgetSaved()
		}
		idx.stems[stem] = line
	}
	idx.dirty = true
}

func itemIndexMetaValid(meta diskindex.Meta, fh *os.File, st os.FileInfo, ino uint64) bool {
	if meta.Size() <= 0 && len(meta.Tag()) == 0 {
		return false
	}
	if tag := meta.Tag(); len(tag) != 1 || tag[0] != itemIndexRecordVersion {
		return false
	}
	if ino != 0 && meta.Inode() != 0 && meta.Inode() != ino {
		return false
	}
	size := st.Size()
	if meta.Size() > size {
		return false
	}
	if meta.Size() == size {
		if !meta.ModTime().Equal(st.ModTime()) {
			return false
		}
		ct := diskindex.FileChangeTime(st)
		if !meta.ChangeTime().IsZero() && !ct.IsZero() && !meta.ChangeTime().Equal(ct) {
			return false
		}
	}
	sample, ok := diskindex.Sample(fh, meta.Size())
	return ok && sample == meta.Sample()
}

// ensureItemIndex loads the persisted locator index once for this File version.
// A mismatch or corruption silently leaves an empty index.
func (f *File) ensureItemIndex(fh *os.File, st os.FileInfo) *itemIndex {
	idx := f.itemIdx()
	if idx.loaded {
		return idx
	}
	idx.loaded = true
	store := diskStore()
	if store == nil {
		return idx
	}
	payload, meta, ok := store.GetRecord("items", f.Path)
	if !ok {
		return idx
	}
	if !itemIndexMetaValid(meta, fh, st, inode(st)) {
		return idx
	}
	stored, ok := decodeItemIndex(payload)
	if !ok {
		return idx
	}
	mergeItemIndex(idx, stored)
	idx.meta = meta
	return idx
}

// persistItemIndex merges new locators with the persisted ones and atomically
// writes the record. Callers hold f.mu and fh is the opened transcript.
func (f *File) persistItemIndex(fh *os.File, st os.FileInfo) {
	if f.Path == "" || f.idx == nil || !f.idx.dirty || f.tree.hasEphemeralState() || st.Size() != f.offset {
		return
	}
	store := diskStore()
	if store == nil {
		return
	}
	ino := inode(st)
	if ino == 0 {
		ino = f.ino
	}
	if f.ino != 0 && ino != 0 && ino != f.ino {
		return
	}
	size := st.Size()
	sample, ok := diskindex.Sample(fh, size)
	if !ok {
		return
	}
	meta := diskindex.NewMeta(ino, size, st.ModTime(), diskindex.FileChangeTime(st), sample, []byte{itemIndexRecordVersion})
	if !f.meta.Codex && !f.meta.Sidechain && !f.coldTreeLoaded() && !sameDiskMeta(f.idx.meta, meta) {
		f.pruneColdIndexLocked()
	}
	f.syncIndexTreeLocked()
	diskWriteMu.Lock()
	defer diskWriteMu.Unlock()
	payload, oldMeta, oldOK := store.GetRecord("items", f.Path)
	if oldOK && bytes.Equal(oldMeta.Tag(), meta.Tag()) {
		diffIno := ino != 0 && oldMeta.Inode() != 0 && oldMeta.Inode() != ino
		if !sameDiskMeta(oldMeta, meta) && (diffIno || oldMeta.Size() >= size) && !isCurrentDiskFile(f.Path, meta) {
			return
		}
		if bytes.Equal(payload, f.idx.saved) {
			// What this File wrote: every entry is in f.idx as it is there, so there is nothing to merge.
		} else if sameDiskMeta(oldMeta, meta) {
			if stored, ok := decodeItemIndex(payload); ok {
				mergeItemIndex(f.idx, stored)
				f.syncIndexTreeLocked()
			}
		} else if !diffIno && oldMeta.Size() < size && itemIndexMetaValid(oldMeta, fh, st, ino) {
			if stored, ok := decodeItemIndex(payload); ok {
				if f.meta.Codex || f.meta.Sidechain || f.coldTreeLoaded() {
					mergeItemIndex(f.idx, stored)
				} else {
					mergeHotItemIndex(f.idx, stored, f.base)
				}
				f.syncIndexTreeLocked()
			}
		}
	}
	f.idx.loaded = true
	if len(f.idx.locs) == 0 && len(f.idx.stems) == 0 {
		if oldOK || f.idx.meta.Size() > 0 {
			store.DeleteRecord("items", f.Path)
			f.idx.meta = diskindex.Meta{}
		}
		f.idx.dirty = false
		return
	}
	record := f.idx.record()
	if err := store.PutRecord("items", f.Path, meta, record); err == nil {
		f.idx.dirty = false
		f.idx.meta = meta
		f.idx.saved, f.idx.newLocs, f.idx.newStems = record, nil, nil
	}
}

func (f *File) coldTreeLoaded() bool {
	return (f.base == 0 && f.lines > 0) || f.coldInputs != nil || f.coldHighlights != nil
}

// pruneColdIndexLocked drops unparsed cold-prefix entries (seq <= f.base) when
// a Claude transcript grew since the persisted index was written and the cold
// branch tree is not loaded, preventing stale pre-growth cold entries from
// being re-stamped at the new file size. Callers hold f.mu.
func (f *File) pruneColdIndexLocked() {
	if f.idx == nil || f.base <= 0 {
		return
	}
	for id, loc := range f.idx.locs {
		if loc.seq <= f.base {
			delete(f.idx.locs, id)
			f.idx.forgetSaved()
		}
	}
	for stem, st := range f.idx.stems {
		if st.seq <= f.base {
			delete(f.idx.stems, stem)
			f.idx.forgetSaved()
		}
	}
}

// syncIndexTreeLocked prunes abandoned branches and keeps locator withdrawn flags
// synchronized with the branch tree and parsed items. Callers hold f.mu.
func (f *File) syncIndexTreeLocked() bool {
	idx := f.idx
	if idx == nil {
		return false
	}
	changed := false
	if f.tree != nil {
		for stem := range idx.stems {
			if f.tree.hidden[stem] || f.tree.withdrawn[stem] {
				delete(idx.stems, stem)
				changed = true
			}
		}
		fullTree := f.coldTreeLoaded()
		for id, loc := range idx.locs {
			u := uuidOf(id)
			if f.tree.hidden[u] {
				delete(idx.locs, id)
				changed = true
				continue
			}
			if f.tree.withdrawn[u] {
				if !loc.withdrawn {
					loc.withdrawn = true
					idx.locs[id] = loc
					changed = true
				}
			} else if loc.withdrawn && (fullTree || loc.seq > f.base) {
				loc.withdrawn = false
				idx.locs[id] = loc
				changed = true
			}
		}
	}
	for i := range f.items {
		loc, ok := idx.locs[f.items[i].ID]
		if ok && loc.withdrawn != f.items[i].Withdrawn {
			loc.withdrawn = f.items[i].Withdrawn
			idx.locs[f.items[i].ID] = loc
			changed = true
		}
	}
	if changed {
		idx.dirty = true
		idx.forgetSaved()
	}
	return changed
}

// record is encodeItemIndex(idx), made from the record last written when there is one to add to.
func (idx *itemIndex) record() []byte {
	if idx.saved == nil {
		return encodeItemIndex(idx)
	}
	slices.Sort(idx.newLocs)
	slices.Sort(idx.newStems)
	size := len(idx.saved) + 128*(len(idx.newLocs)+len(idx.newStems)) // about the most an entry takes
	e, d := diskEnc{b: make([]byte, 0, size)}, diskDec{b: idx.saved}
	e.u8(d.u8())
	addEntries(&e, &d, idx.newLocs, func(id string) { e.itemLoc(id, idx.locs[id]) }, func() {
		d.take(3 * 8)
		if d.u8()&1 != 0 {
			d.take(4 + 32 + 2*8)
		}
	})
	addEntries(&e, &d, idx.newStems, func(stem string) { e.itemStem(stem, idx.stems[stem]) }, func() { d.take(3 * 8) })
	return e.b
}

// addEntries copies one list of a record (its length, then its entries in the order of their keys) from d to e with
// the entries of keys, sorted and none of them in it, in their places. put writes one; skip reads past an entry's
// value.
func addEntries(e *diskEnc, d *diskDec, keys []string, put func(string), skip func()) {
	n := d.u32()
	e.u32(n + uint32(len(keys)))
	from := d.at
	for range n {
		at := d.at
		key := d.take(int(d.u32()))
		for len(keys) > 0 && keys[0] < string(key) {
			e.b = append(e.b, d.b[from:at]...)
			from = at
			put(keys[0])
			keys = keys[1:]
		}
		skip()
	}
	e.b = append(e.b, d.b[from:d.at]...)
	for _, key := range keys {
		put(key)
	}
}

func (e *diskEnc) itemLoc(id string, loc itemLocation) {
	e.str(id)
	e.i64(int64(loc.seq))
	e.i64(loc.off)
	e.i64(int64(loc.n))
	var flags byte
	if loc.hasBlob && loc.blob.Valid() {
		flags |= 1
	}
	if loc.withdrawn {
		flags |= 2
	}
	e.u8(flags)
	if flags&1 != 0 {
		e.bytes(loc.blob.Digest())
		e.i64(loc.blob.Offset())
		e.i64(loc.blob.Length())
	}
}

func (e *diskEnc) itemStem(stem string, v itemStem) {
	e.str(stem)
	e.i64(int64(v.seq))
	e.i64(v.off)
	e.i64(int64(v.n))
}

func encodeItemIndex(idx *itemIndex) []byte {
	var e diskEnc
	e.u8(itemIndexRecordVersion)
	ids := make([]string, 0, len(idx.locs))
	for id := range idx.locs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	e.u32(uint32(len(ids)))
	for _, id := range ids {
		e.itemLoc(id, idx.locs[id])
	}
	stems := make([]string, 0, len(idx.stems))
	for stem := range idx.stems {
		stems = append(stems, stem)
	}
	slices.Sort(stems)
	e.u32(uint32(len(stems)))
	for _, stem := range stems {
		e.itemStem(stem, idx.stems[stem])
	}
	return e.b
}

func decodeItemIndex(b []byte) (*itemIndex, bool) {
	d := diskDec{b: b}
	if d.u8() != itemIndexRecordVersion || d.err {
		return nil, false
	}
	idx := &itemIndex{locs: map[string]itemLocation{}, stems: map[string]itemStem{}}
	n := int(d.u32())
	if d.err || n < 0 || n > len(b) {
		return nil, false
	}
	for i := 0; i < n; i++ {
		id := d.str()
		loc := itemLocation{seq: int(d.i64()), off: d.i64(), n: int(d.i64())}
		if d.err || loc.off < 0 || loc.n < 0 || loc.seq < 0 || id == "" {
			return nil, false
		}
		flags := d.u8()
		loc.withdrawn = flags&2 != 0
		if flags&1 != 0 {
			digest := d.bytes(32)
			off, length := d.i64(), d.i64()
			if d.err || len(digest) != 32 {
				return nil, false
			}
			ref, err := diskindex.NewBlobRef(digest, off, length)
			if err != nil {
				return nil, false
			}
			loc.blob, loc.hasBlob = ref, true
		}
		idx.locs[id] = loc
	}
	m := int(d.u32())
	if d.err || m < 0 || m > len(b) {
		return nil, false
	}
	for i := 0; i < m; i++ {
		stem := d.str()
		v := itemStem{seq: int(d.i64()), off: d.i64(), n: int(d.i64())}
		if d.err || stem == "" || v.off < 0 || v.n < 0 || v.seq < 0 {
			return nil, false
		}
		idx.stems[stem] = v
	}
	if d.err || d.at != len(b) {
		return nil, false
	}
	return idx, true
}

// openIndexFile opens the transcript and loads a validated locator index for it.
// The caller closes fh promptly.
func (f *File) openIndexFile() (*os.File, os.FileInfo, *itemIndex, bool) {
	fh, err := openTranscript(f.Path)
	if err != nil {
		return nil, nil, nil, false
	}
	st, err := statOpenedTranscript(fh)
	if err != nil {
		_ = fh.Close()
		return nil, nil, nil, false
	}
	if f.ino != 0 && inode(st) != 0 && inode(st) != f.ino {
		_ = fh.Close()
		return nil, nil, nil, false
	}
	idx := f.ensureItemIndex(fh, st)
	if !itemIndexMetaValid(idx.meta, fh, st, inode(st)) {
		_ = fh.Close()
		return nil, nil, nil, false
	}
	return fh, st, idx, true
}

func (f *File) scratchMeta() Meta {
	return Meta{Sidechain: f.meta.Sidechain, Codex: f.meta.Codex, OrcaRollout: f.meta.OrcaRollout,
		agentCalls: maps.Clone(f.meta.agentCalls), taskCalls: maps.Clone(f.meta.taskCalls)}
}

func (f *File) applyTreeFlags(it *proto.Item) {
	if f.tree == nil {
		return
	}
	if f.tree.withdrawn[uuidOf(it.ID)] {
		it.Withdrawn = true
	}
}

func (f *File) decodeBlobItem(id string, ref diskindex.BlobRef, base proto.Item, haveBase bool) (proto.Item, bool) {
	store := diskStore()
	if store == nil {
		return proto.Item{}, false
	}
	data, err := store.ReadBlob(ref)
	if err != nil {
		return proto.Item{}, false
	}
	var full proto.Item
	if json.Unmarshal(data, &full) != nil || full.ID != id {
		return proto.Item{}, false
	}
	full.FullSize = 0
	full.QuestionRepliesCut = false
	if !haveBase {
		if f.tree != nil && f.tree.hidden[uuidOf(id)] {
			return proto.Item{}, false
		}
		full.Withdrawn = false
		f.applyTreeFlags(&full)
		return full, true
	}
	if base.SourceFingerprint != "" && full.SourceFingerprint != base.SourceFingerprint {
		return proto.Item{}, false
	}
	base.Text, base.FullSize, base.Image = full.Text, 0, full.Image
	base.QuestionReplies, base.QuestionRepliesCut = full.QuestionReplies, false
	f.applyTreeFlags(&base)
	return base, true
}

// fullFromBlobLocked resolves an already parsed item's full copy from its
// content-addressed sidecar blob in one open/seek.
func (f *File) fullFromBlobLocked(id string, base proto.Item) (proto.Item, bool) {
	if f.Path == "" || id == "" {
		return proto.Item{}, false
	}
	if f.idx != nil && f.idx.loaded {
		if loc, ok := f.idx.locs[id]; !ok || !loc.hasBlob {
			return proto.Item{}, false
		}
	}
	fh, _, idx, ok := f.openIndexFile()
	if !ok {
		return proto.Item{}, false
	}
	defer fh.Close()
	loc, ok := idx.locs[id]
	if !ok || !loc.hasBlob {
		return proto.Item{}, false
	}
	full, ok := f.decodeBlobItem(id, loc.blob, base, true)
	return full, ok
}

func (f *File) parseIndexedLine(fh *os.File, st os.FileInfo, id string, seq int, off, n int64) (proto.Item, bool) {
	if off < 0 || n <= 0 || off+n > st.Size() {
		return proto.Item{}, false
	}
	line := make([]byte, int(n))
	if nr, err := fh.ReadAt(line, off); err != nil && err != io.EOF || nr != len(line) {
		return proto.Item{}, false
	}
	scratch := f.scratchMeta()
	var found proto.Item
	ok := false
	for _, it := range ParseLine(seq, line, &scratch) {
		if it.ID == id {
			found, ok = it, true
			break
		}
	}
	if !ok {
		return proto.Item{}, false
	}
	if f.tree != nil && f.tree.hidden[uuidOf(id)] {
		return proto.Item{}, false
	}
	f.applyTreeFlags(&found)
	return found, true
}

func itemNotFoundErr(id string) error {
	if proto.PositionalItemID(id) {
		return ErrSourceChanged
	}
	return fmt.Errorf("no item %s", id)
}

// fullFromDiskLocked resolves an item outside the parsed window from the
// persisted locator/blob index: a blob is one open/seek, a line locator one
// ReadAt and ParseLine. It never walks the raw JSONL backwards or moves f.base.
func (f *File) fullFromDiskLocked(id string) (proto.Item, bool, error) {
	if f.base == 0 || f.Path == "" || id == "" {
		return proto.Item{}, false, nil
	}
	if !f.meta.Codex && !f.meta.Sidechain && !f.coldTreeLoaded() && !f.coldDiskChecked {
		f.coldDiskChecked = true
		f.loadColdDisk()
	}
	if u := uuidOf(id); f.tree != nil && f.tree.hidden[u] {
		if f.coldTreeLoaded() || f.tree.marked[u] {
			return proto.Item{}, false, itemNotFoundErr(id)
		}
		return proto.Item{}, false, nil
	}
	fh, st, idx, ok := f.openIndexFile()
	if !ok {
		return proto.Item{}, false, nil
	}
	defer fh.Close()
	fullTree := f.coldTreeLoaded()
	if !f.meta.Codex && !f.meta.Sidechain && !fullTree && idx.meta.Size() < st.Size() {
		return proto.Item{}, false, nil
	}
	if loc, ok := idx.locs[id]; ok {
		if loc.hasBlob {
			if it, ok := f.decodeBlobItem(id, loc.blob, proto.Item{}, false); ok {
				if !fullTree && loc.withdrawn {
					it.Withdrawn = true
				}
				return it, true, nil
			}
		}
		if it, ok := f.parseIndexedLine(fh, st, id, loc.seq, loc.off, int64(loc.n)); ok {
			if (!fullTree && loc.withdrawn) || (f.tree != nil && f.tree.withdrawn[uuidOf(id)]) {
				it.Withdrawn = true
			}
			return it, true, nil
		}
	}
	if stem := uuidOf(id); stem != "" && stem != id {
		if line, ok := idx.stems[stem]; ok {
			if it, ok := f.parseIndexedLine(fh, st, id, line.seq, line.off, int64(line.n)); ok {
				return it, true, nil
			}
		}
	}
	return proto.Item{}, false, nil
}
