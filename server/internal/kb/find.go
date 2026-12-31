package kb

import (
	"context"
	"encoding/json"
	"golang.org/x/text/unicode/norm"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// Searching for the app (docs/assistant/knowledge.md "Search"): results are entries, not lines. Every line containing all the
// words is found (archived messages newest day first), grouped by the entry it belongs to, the entries ranked
// (name matches, then importance, relevance, how much matched, recency), a few lines kept for each. Opening one, Matches
// gives every place in that entry with a few messages around each, and Day the whole day a message is in.

// Found is one line of an entry that matched.
type Found struct {
	Path string `json:"path"` // relative to the data dir
	Line string `json:"line"`
	// N is the line's number in its file (1-based): messages are found again by it on the day page.
	N int `json:"n"`
}

// Result is one entry found by a search: the entry as ranked lists show it and its first lines.
type Result struct {
	Entry Entry   `json:"entry"`
	Count int     `json:"count"` // lines matched in all, at most foundCap
	Hits  []Found `json:"hits"`
	// InName: the name itself matched (those come first).
	InName bool `json:"in_name,omitempty"`
}

const (
	hitsPerResult = 3
	foundCap      = 99
)

// fold is the form text and queries are compared in: lowercased, then composed (NFC), so "café" typed precomposed
// finds the decomposed "cafe\u0301" macOS often writes, and the other way round. Already composed text (nearly all of
// the archive) passes norm's quick check without being copied. Text of ASCII and caseless scripts, which is most of a
// Chinese or Japanese archive, needs neither mapping: only its ASCII capitals can change (asciiFoldPrefix).
func fold(s string) string {
	n, upper := asciiFoldPrefix(s)
	if n < len(s) {
		return foldUnicode(s)
	}
	if upper == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	from := 0 // what is not written yet
	for i := 0; i < len(s); i++ {
		if ch := s[i]; 'A' <= ch && ch <= 'Z' {
			b.WriteString(s[from:i])
			b.WriteByte(ch + ('a' - 'A'))
			from = i + 1
		}
	}
	b.WriteString(s[from:])
	return b.String()
}

// foldUnicode is fold for text asciiFoldPrefix stops in, for a caller that has asked it already.
func foldUnicode(s string) string { return norm.NFC.String(strings.ToLower(s)) }

// asciiFoldPrefix returns how many bytes of s, from its start, folding can change nothing in but ASCII capitals, and
// which of those they have (bit 0 is A). It stops at the first rune it does not know and at anything that is not valid
// UTF-8. What follows can still combine with the last rune before the stop, never with an earlier one.
func asciiFoldPrefix(s string) (n int, upper uint32) {
	rest := s
	for {
		i := 0
		for ; i < len(rest); i++ {
			ch := rest[i]
			if ch >= utf8.RuneSelf {
				break
			}
			if ch >= 'A' && ch <= 'Z' {
				upper |= 1 << (ch - 'A')
			}
		}
		rest = rest[i:]
		for len(rest) >= 3 && rest[0]>>4 == 0xE && rest[1]>>6 == 2 && rest[2]>>6 == 2 &&
			caselessStarter(rune(rest[0]&0xF)<<12|rune(rest[1]&0x3F)<<6|rune(rest[2]&0x3F)) {
			rest = rest[3:]
		}
		if len(rest) == 0 || rest[0] >= utf8.RuneSelf {
			return len(s) - len(rest), upper
		}
	}
}

// caselessStarter holds only runes that have no lower case, are their own composed form and never combine with the
// rune before them, so text made of them is folded already whatever their order. It need not know every such rune.
func caselessStarter(r rune) bool {
	switch {
	case r >= 0x4E00:
		return r <= 0x9FFF || // CJK ideographs
			r >= 0xFF01 && r <= 0xFF20 || r >= 0xFF3B && r <= 0xFF65 // fullwidth digits and punctuation, no capitals
	case r >= 0x3000:
		return r <= 0x3029 || // CJK punctuation, short of its tone marks
			r >= 0x3041 && r <= 0x3096 || r >= 0x309B && r <= 0x30FF || // kana, without the combining sound marks
			r >= 0x3400 && r <= 0x4DBF
	}
	return r >= 0x2010 && r <= 0x2027 || r >= 0x2030 && r <= 0x205E // dashes, quotes, ellipsis, bullets
}

// words is the query folded and split; a file without all of them is skipped whole.
func words(query string) []string { return strings.Fields(fold(query)) }

// hasAll is the whole-file check: most files have none of the words, and one pass over the file is much cheaper than
// a match per line (the archive is ~400k lines; everything is read, the oldest days too).
func hasAll(lowered string, ws []string) bool {
	for _, w := range ws {
		if !strings.Contains(lowered, w) {
			return false
		}
	}
	return true
}

// matcher returns whether a line has every word of the query (case- and normalization-insensitive, fold); nil for an
// empty query.
func matcher(query string) func(string) bool {
	words := words(query)
	if len(words) == 0 {
		return nil
	}
	return func(l string) bool {
		l = fold(l)
		for _, w := range words {
			if !strings.Contains(l, w) {
				return false
			}
		}
		return true
	}
}

// searchable reports whether a file of the data dir (path relative to it) may enter the shared directory walk
// and search index. Any path with a leading-dot file or directory segment is unconditionally excluded
// (.search/, .trash/, projects/.dedupe.json, projects/.agent-projects.json, recordings/.deleted.json,
// chats/.crosswalk.json, chats/.larksync_repair.json, chats/<id>/.receipts.json, .ingest.json, .topics.json,
// messages/.zone, …), together with all internal bookkeeping directories and ledgers. Legacy Engine.Search
// continues to read user-authored files under entity directories, while kb_search further converges on the
// explicit allowlist in kbSearchAllowed.
func searchable(rel string) bool {
	slash := filepath.ToSlash(rel)
	parts := strings.Split(slash, "/")
	for _, p := range parts {
		if p == "" || strings.HasPrefix(p, ".") {
			return false
		}
	}
	switch {
	case slash == IndexFile:
		return false
	case parts[0] == "cursors" || parts[0] == "history" || parts[0] == selectDir || parts[0] == "attachments" || parts[0] == opReplayDir:
		return false
	case len(parts) == 3 && parts[0] == KindChat && (parts[2] == retentionFile || parts[2] == retentionLog):
		return false
	case len(parts) == 3 && parts[0] == KindRecording && (parts[2] == recordingJournal || parts[2] == "minutes.json" || parts[2] == "segments.json"):
		return false
	case len(parts) == 3 && parts[0] == KindRecording && (parts[2] == recapFile || parts[2] == recapNotesFile):
		return false
	case len(parts) >= 3 && parts[0] == KindRecording && strings.HasPrefix(parts[2], liveFile):
		return false
	case len(parts) >= 3 && parts[0] == KindRecording && strings.HasPrefix(parts[2], meetingFile):
		return false
	case len(parts) >= 3 && parts[0] == KindRecording && strings.HasPrefix(parts[2], photosFile):
		return false
	case len(parts) >= 3 && parts[0] == KindRecording && strings.HasPrefix(parts[2], artifactsFile):
		return false
	case len(parts) >= 3 && parts[0] == KindRecording && strings.HasPrefix(parts[2], hubSegmentsFile):
		return false
	case len(parts) >= 3 && parts[0] == KindRecording && strings.HasPrefix(parts[2], speakerTurnsFile):
		return false
	case len(parts) == 3 && parts[0] == KindPerson && (parts[2] == "handles.json" || parts[2] == profilesFile):
		return false
	case len(parts) == 3 && parts[0] == KindProject && parts[2] == "moments-judged.json":
		return false
	case len(parts) >= 4 && parts[0] == KindProject && parts[2] == projectLogArchiveDir && !isProjectLogShardRel(slash):
		return false
	case len(parts) == 3 && parts[0] == KindTopic && parts[2] == topicPointsFile:
		return false
	case len(parts) == 3 && parts[0] == "moments" && parts[1] == "posts" && !strings.HasSuffix(parts[2], ".md"):
		return false
	}
	return true
}

// kbSearchAllowed is the explicit corpus allowlist for kb_search (SearchTieredText and SearchKindFiltered):
//   - dotfiles and dotdirs are unconditionally excluded
//   - entity files match entryOf + shown (summaries, logs, meta.json, chat message days, recording transcripts,
//     minutes, recaps, photos/artifacts markdown, and docs/meetings/events JSON items)
//   - non-entity content files: README.md, moments/posts/*.md, shared project/topic agent-notes.md, and
//     markdown notes directly under docs/
//
// ExtraDirs notes live outside Store.Dir and are handled separately.
func kbSearchAllowed(rel string) bool {
	slash := filepath.ToSlash(rel)
	// Only the short non-entity forms below need the components.
	var parts [3]string
	n := 0
	for p := range strings.SplitSeq(slash, "/") {
		if n < len(parts) {
			parts[n] = p
		}
		n++
		if p == "" || strings.HasPrefix(p, ".") {
			return false
		}
	}
	if kind, _, ok := entryOf(slash); ok && shown(kind, slash) {
		return true
	}
	if slash == "README.md" {
		return true
	}
	if n == 3 && parts[0] == "moments" && parts[1] == "posts" && strings.HasSuffix(parts[2], ".md") {
		return true
	}
	if n == 3 && (parts[0] == KindProject || parts[0] == KindTopic) && parts[2] == agentNoteFile {
		return true
	}
	if n == 2 && parts[0] == KindDoc && strings.HasSuffix(parts[1], ".md") {
		return true
	}
	return false
}

// SearchPathMatches accepts only canonical archive references for a filtered
// semantic result. Provider-local opaque paths cannot widen a kind or message
// filter.
func SearchPathMatches(ref, kind string, messages bool) bool {
	if ref == "" || strings.Contains(ref, `\`) || filepath.IsAbs(ref) || filepath.ToSlash(filepath.Clean(ref)) != ref || !kbSearchAllowed(ref) {
		return false
	}
	return (kind == "" || strings.HasPrefix(ref, kind+"/")) &&
		(messages || !strings.HasPrefix(ref, "chats/") || !strings.Contains(ref, "/messages/"))
}

// entryOf maps a path relative to the data dir to the entry it belongs to: chats/<id>/…, docs/<id>.json.
func entryOf(rel string) (kind, id string, ok bool) {
	kind, rest, found := strings.Cut(filepath.ToSlash(rel), "/")
	if !found {
		return "", "", false
	}
	id, _, nested := strings.Cut(rest, "/")
	switch kind {
	case KindChat, KindPerson, KindProject, KindRecording, KindTopic:
		if nested {
			return kind, id, true
		}
	case KindDoc, KindMeeting, KindEvent:
		if stem, ok := strings.CutSuffix(id, ".json"); ok && !nested {
			return kind, stem, true
		}
	}
	return "", "", false
}

// shown reports whether Matches reads the file at rel (relative to the data dir) for the entry kind/id it belongs to:
// Find only counts lines from those, so every result it gives can be located once opened. Other files under an entry
// (a project's moments-judged.json, a person's handles.json) are bookkeeping, not something to show.
func shown(kind, rel string) bool {
	// rest is what follows <kind>/<id>/ (entryOf has checked there is one).
	_, rest, _ := strings.Cut(filepath.ToSlash(rel), "/")
	_, rest, _ = strings.Cut(rest, "/")
	switch kind {
	case KindChat, KindPerson, KindProject:
		if rest == "summary.md" || rest == "log.md" || rest == "meta.json" {
			return true
		}
		if kind == KindProject {
			if shard, ok := strings.CutPrefix(rest, projectLogArchiveDir+"/"); ok {
				return validProjectLogShardName(shard)
			}
		}
		// Store.Days: the .md files directly in a chat's messages/.
		day, ok := strings.CutPrefix(rest, "messages/")
		return kind == KindChat && ok && strings.HasSuffix(day, ".md") && !strings.Contains(day, "/")
	case KindRecording:
		return rest == "summary.md" || rest == "minutes.md" || rest == recapMarkdown || rest == "transcript.md" || rest == photosText || rest == artifactsText || rest == "meta.json"
	case KindTopic:
		return rest == "summary.md" || rest == "meta.json"
	case KindDoc, KindMeeting, KindEvent:
		return true // entryOf already keeps only <kind>/<id>.json
	}
	return false
}

// isUntitledDocStub reports whether rel is a docs/<id>.json stub whose stored title is empty.
// Untitled doc stubs are hidden from Engine.List and Find and should not pollute kb_search results.
func (e *Engine) isUntitledDocStub(rel string) bool {
	kind, id, ok := entryOf(rel)
	if !ok || kind != KindDoc {
		return false
	}
	it, ok := e.Store.Item(KindDoc, id)
	return ok && strings.TrimSpace(it.Title) == ""
}

// isUntitledDocStubContent checks the already-loaded content of rel for an untitled docs/<id>.json stub,
// avoiding an extra disk read during content scanning. Non-JSON fixtures return false.
func isUntitledDocStubContent(rel, raw string) bool {
	var decoded hitJSON
	return isUntitledDocStubContentDecoded(rel, raw, &decoded)
}

// isUntitledDocStubContentDecoded shares the matched file's single Item decode. The narrow struct fallback keeps the
// old answer when an unrelated field prevents a full Item decode.
func isUntitledDocStubContentDecoded(rel, raw string, decoded *hitJSON) bool {
	kind, _, ok := entryOf(rel)
	if !ok || kind != KindDoc {
		return false
	}
	if decoded != nil {
		if it, fullOK := decoded.decode(raw); fullOK {
			return it.ID != "" && strings.TrimSpace(it.Title) == ""
		}
	}
	var it struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if json.Unmarshal([]byte(raw), &it) != nil {
		return false
	}
	return it.ID != "" && strings.TrimSpace(it.Title) == ""
}

// Find searches every entry and returns at most limit, ranked; none when limit <= 0.
func (e *Engine) Find(query string, limit int) []Result {
	return e.FindContext(context.Background(), query, limit)
}

// FindContext is Find with foreground admission and cancellation. A context that ends while queued for a scan slot
// or for the directory-walk lock returns no result; cancellation during the file scan stops at the next boundary.
func (e *Engine) FindContext(ctx context.Context, query string, limit int) []Result {
	out, _, _ := e.FindContextOutcome(ctx, query, limit)
	return out
}

// FindContextOutcome is FindContext with the observed stop outcome and cause for the default ranked HTTP search and
// its slow-search log. Unlike the tiered tool path, its hit count is the number of displayable result entries.
func (e *Engine) FindContextOutcome(ctx context.Context, query string, limit int) (out []Result, reason, cause string) {
	revision := memorypurge.Revision()
	defer func() {
		if revision != memorypurge.Revision() {
			out, reason, cause = nil, kbwire.SearchStopIncomplete, kbwire.SearchCauseUnknown
		}
	}()
	defer func() {
		out = slices.DeleteFunc(out, func(r Result) bool { return e.ArchiveHidden(r.Entry.Kind, r.Entry.ID) })
	}()
	runStats := newSearchRunStats()
	ctx = contextWithSearchStats(ctx, runStats)
	ctx, release, err := e.beginSearchContext(ctx)
	if err != nil {
		reason, cause = classifySearchAdmission(ctx, err)
		e.logSlowSearch(runStats, 0, 0, reason, cause)
		return nil, reason, cause
	}
	defer release()
	defer func() {
		if reason == "" {
			reason, cause = classifySearchStop(ctx.Err(), runStats.interrupted.Load(), len(out), false)
		}
		hitLines := 0
		for i := range out {
			hitLines += len(out[i].Hits)
		}
		e.logSlowSearch(runStats, hitLines, hitLines, reason, cause)
		if kbwire.SearchStopIsIncomplete(reason) {
			out = nil
		}
	}()
	stopped := func() bool {
		if ctx.Err() == nil {
			return false
		}
		runStats.noteInterrupted()
		return true
	}
	match := matcher(query)
	if match == nil || limit <= 0 {
		return nil, "", ""
	}
	recording := e.Store.recordingSearchSourceContext(ctx)
	recording.shared = &e.find
	ws := words(query)
	// Lowercase and NFC do not compose across line breaks. Each line
	// can reuse the file's ASCII change mask and still show its original text.
	// read is what one file gives: its first lines that match and how many do.
	read := func(c *findText, rel string) (found []Found, count int) {
		if !c.matchesWords(c.raw, ws, false) {
			return nil, 0
		}
		return fileFound(c.raw, rel, func(line string) bool {
			return c.matchesWords(line, ws, false)
		})
	}
	// Every file is looked at, in parallel: one stat each, which is all most of them cost. The search index
	// (search_index.go) rules out the files that cannot hold every word, as long as they are as it read them; the
	// others are read, through findCache (the app searches as the user types, so a file unchanged since the last
	// search is not read again). Without an index, or for the files it does not have, that is every file.
	walkStart := time.Now()
	walk := e.filesContext(ctx)
	walkFiles := 0
	if walk != nil {
		walkFiles = len(walk.all)
	}
	runStats.walkDone(walkStart, walkFiles)
	if stopped() || walk == nil {
		return nil, "", ""
	}
	scanStart := time.Now()
	defer runStats.scanDone(scanStart)
	all := walk.all
	filter := e.searchFilterContext(ctx, ws)
	gen := e.find.begin()
	const (
		findSkip = iota // not a file of an entry, gone, or ruled out by the index
		findRead        // to read
		findDone        // read already: a recording's uploaded files, which are not read from disk (searchText)
	)
	state := make([]uint8, len(all))
	stats := make([]fileStat, len(all))
	type fileHits struct {
		found []Found // what fileFound keeps
		count int
	}
	var early sync.Map // by index: the fileHits of the findDone files
	workers := max(1, min(8, runtime.NumCPU()))
	// unread: a file that is there was not read, so its cached text was not seen by this search.
	var unread atomic.Bool
	each(len(all), workers, func(i int) {
		if stopped() {
			return
		}
		f := all[i]
		if f.kind() == "" { // a file Matches does not read (shown)
			return
		}
		path := f.fullPath(e.Store.Dir)
		if recordingViewFile(f.rel) {
			readStart := time.Now()
			c, st, ok := e.searchTextAtRel(path, f.rel, gen, recording, runStats)
			runStats.readDone(readStart, ok)
			stats[i], state[i] = st, findDone
			if ok {
				var fh fileHits
				if fh.found, fh.count = read(c, f.rel); fh.count > 0 {
					early.Store(i, fh)
				}
			}
			return
		}
		st := statFile(path)
		runStats.noteStat()
		if !st.ok {
			runStats.noteInterrupted()
			return
		}
		stats[i] = fileStat{path: path, mod: st.mod, size: st.size}
		if filter != nil && filter.skip(f.rel, st) {
			runStats.noteIndexExcluded()
			unread.Store(true)
			return
		}
		state[i] = findRead
	})
	if stopped() {
		return nil, "", ""
	}
	// The entries the lists show depend only on the JSON files (meta.json, docs/<id>.json): kept while none changed.
	var metas []fileStat
	for i, f := range all {
		if f.kind() != "" && strings.HasSuffix(f.rel, ".json") {
			metas = append(metas, stats[i])
		}
	}
	overBefore := e.find.knownOverBudget.Load()
	known := e.find.entriesContext(ctx, metas, func() map[string]Entry {
		known := map[string]Entry{}
		for _, k := range []string{KindProject, KindChat, KindPerson, KindDoc, KindMeeting, KindEvent, KindTopic} {
			for _, en := range e.List(k, "") {
				known[k+"/"+en.ID] = en
			}
		}
		for id, r := range recording.metas() {
			known[KindRecording+"/"+id] = recordingEntry(r)
		}
		return known
	})
	if after := e.find.knownOverBudget.Load(); after > overBefore && e.find.logKnownRejection(time.Now()) {
		e.logf("find: known snapshot rejected entries=%d limit_bytes=%d",
			len(known), e.find.knownLimit())
	}
	if stopped() {
		return nil, "", "" // do not prune or publish a partial read/entry view after cancellation
	}
	// The files to read, by entry and in file order, so the lines kept for an entry are its profile's first, then
	// the newest days'. Files of an entry the lists do not show (a doc without a title yet) are not read: there
	// would be nothing to open.
	type entryFiles struct {
		key   string
		res   *Result
		files []int // indices in all
		next  int   // files[:next] are read
		batch int
	}
	type entryKey struct{ kind, id string }
	groups := map[entryKey]*entryFiles{}
	var order []*entryFiles
	for i, f := range all {
		if state[i] == findSkip {
			continue
		}
		g := groups[entryKey{f.kind(), f.id}]
		if g == nil {
			g = &entryFiles{key: f.kind() + "/" + f.id, batch: 16}
			groups[entryKey{f.kind(), f.id}] = g
			if _, ok := known[g.key]; ok {
				order = append(order, g)
			}
		}
		g.files = append(g.files, i)
	}
	by := map[string]*Result{}
	// add counts one file's lines for its entry, and reports whether the entry is settled: at foundCap lines with
	// every line it shows, nothing a later file has changes it.
	add := func(g *entryFiles, fh fileHits) bool {
		if fh.count == 0 {
			return false
		}
		if g.res == nil {
			g.res = &Result{Entry: known[g.key]}
			by[g.key] = g.res
		}
		r := g.res
		r.Count = min(foundCap, r.Count+fh.count)
		for _, f := range fh.found {
			if len(r.Hits) < hitsPerResult && !hasLine(r.Hits, f.Line) {
				r.Hits = append(r.Hits, f)
			}
		}
		return r.Count >= foundCap && len(r.Hits) == hitsPerResult
	}
	// Read in rounds: of every entry not settled yet its next files, a few at first and more each round, so an
	// entry with a line on every day costs its newest days, and one with none is read through in a few rounds.
	type task struct {
		g *entryFiles
		i int
	}
	var tasks []task
	var hits []fileHits
	for len(order) > 0 {
		if stopped() {
			return nil, "", ""
		}
		tasks = tasks[:0]
		for _, g := range order {
			for _, i := range g.files[g.next:min(len(g.files), g.next+g.batch)] {
				tasks = append(tasks, task{g, i})
			}
		}
		hits = append(hits[:0], make([]fileHits, len(tasks))...)
		each(len(tasks), workers, func(n int) {
			if stopped() {
				return
			}
			i := tasks[n].i
			if state[i] == findDone {
				if fh, ok := early.Load(i); ok {
					hits[n] = fh.(fileHits)
				}
				return
			}
			readStart := time.Now()
			c, ok := e.find.textAtObserved(stats[i].path, gen, stats[i], runStats)
			runStats.readDone(readStart, ok)
			if !ok {
				runStats.noteInterrupted()
			}
			if ok {
				hits[n].found, hits[n].count = read(c, all[i].rel)
			}
		})
		if stopped() {
			return nil, "", "" // before seen/prune: partial rounds leave the cache's prior generation intact
		}
		n := 0
		left := order[:0]
		for _, g := range order {
			end := min(len(g.files), g.next+g.batch)
			settled := false
			for ; g.next < end; g.next, n = g.next+1, n+1 {
				settled = settled || add(g, hits[n])
			}
			if g.batch = min(4*g.batch, 4096); !settled && g.next < len(g.files) {
				left = append(left, g)
			} else if g.next < len(g.files) {
				unread.Store(true)
			}
		}
		order = left
	}
	if unread.Load() {
		// The files not read (ruled out by the index, or of an entry settled before them) are still as the cache
		// has them when their stat is the cached one: prune leaves their texts, and drops those of files gone.
		e.find.seen(gen, func(yield func(fileStat) bool) {
			for i := range all {
				if stats[i].path != "" && !yield(stats[i]) {
					return
				}
			}
		})
	}
	e.find.prune(gen)
	// Names: an entry whose name matches is found even when no file line does.
	for key, en := range known {
		if match(en.Name) {
			if by[key] == nil {
				by[key] = &Result{Entry: en}
			}
			by[key].InName = true
		}
	}
	out = make([]Result, 0, len(by))
	for _, r := range by {
		r.Hits = sortHits(r.Hits)
		out = append(out, *r)
	}
	imp := func(s string) int {
		if s == "" {
			return 4
		}
		return int(s[1] - '0')
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.InName != b.InName {
			return a.InName
		}
		if imp(a.Entry.Importance) != imp(b.Entry.Importance) {
			return imp(a.Entry.Importance) < imp(b.Entry.Importance)
		}
		if a.Entry.Relevance != b.Entry.Relevance {
			return a.Entry.Relevance > b.Entry.Relevance
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if !a.Entry.Updated.Equal(b.Entry.Updated) {
			return a.Entry.Updated.After(b.Entry.Updated)
		}
		return a.Entry.Kind+a.Entry.ID < b.Entry.Kind+b.Entry.ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, "", ""
}

// files lists the profile files (summaries, metadata, timelines) and the message days, newest day first. What it
// returns is shared with findCache: callers only read it.
func (e *Engine) files() *dirWalk {
	return e.filesContext(context.Background())
}

// filesContext is files with a cancellable wait for the shared directory-walk lock. A canceled caller gets nil and
// does not queue behind a background index enumeration or another search.
func (e *Engine) filesContext(ctx context.Context) *dirWalk {
	c := &e.find
	if !lockMutexContext(ctx, &c.walkMu) {
		return nil
	}
	defer c.walkMu.Unlock()
	return e.walkLocked(ctx)
}

// walkLocked is files with walkMu held. Unchanged directories cost a stat each: their listings are kept with every
// child's relative path and kind, and the lists are gathered into scratch slices, copied only when something changed.
func (e *Engine) walkLocked(ctx context.Context) *dirWalk {
	c := &e.find
	c.beginWalkLocked()
	changed := false
	files, days := c.scratch[0][:0], c.scratch[1][:0]
	var walk func(dir, rel string)
	walk = func(dir, rel string) {
		if ctx.Err() != nil {
			return
		}
		ents, fresh := e.listDir(ctx, dir, rel)
		changed = changed || fresh
		for i := range ents {
			switch d := &ents[i]; {
			case d.dir:
				// Attachments hold no text; dotfiles/dotdirs, history/, select/ and cursors/ hold bookkeeping, not searched.
				if d.name != "attachments" && !strings.HasPrefix(d.name, ".") && d.rel != "history" && d.rel != selectDir && d.rel != "cursors" {
					walk(d.fullPath(e.Store.Dir), d.rel)
				}
			case d.day:
				days = append(days, d)
			case d.file:
				files = append(files, d)
			}
		}
	}
	walk(e.Store.Dir, "")
	if stats := searchStatsFromContext(ctx); ctx.Err() != nil || stats != nil && stats.interrupted.Load() {
		c.dropWalkLocked()
		return &dirWalk{}
	}
	clear(files[len(files):cap(files)])
	clear(days[len(days):cap(days)])
	c.scratch = [2][]*dirEnt{files, days}
	if c.pruneDirsLocked(c.walkGen) {
		changed = true
	}
	if !changed && c.walked {
		return c.walk
	}
	w := &dirWalk{files: slices.Clone(files), walkDays: slices.Clone(days), days: slices.Clone(days)}
	sort.SliceStable(w.days, func(i, j int) bool { return w.days[i].name > w.days[j].name })
	w.all = append(slices.Clip(w.files), w.days...)
	c.walk, c.walked = w, !changed
	c.accountWalkLocked()
	return w
}

// searchOrder is the order Search reads the data dir's files in: the profile files as walked, the message days
// newest first and the Moments posts (.md) newest first.
type searchOrder struct {
	files, days, moments []*dirEnt
}

// searchFiles returns the data dir's files in Search's order, worked out once per change of the walk. The days are
// in Search's own order (sort.Slice of the walk's, which can put same-named days of different chats the other way
// round from Find's). Shared: callers only read it.
func (e *Engine) searchFiles() *searchOrder {
	return e.searchFilesContext(context.Background())
}

// searchFilesContext is searchFiles with a cancellable wait for the shared directory-walk lock. It returns nil when
// the context ends before the walk can start. The caller reports a retryable error instead of queueing
// behind a background index walk.
func (e *Engine) searchFilesContext(ctx context.Context) *searchOrder {
	c := &e.find
	if !lockMutexContext(ctx, &c.walkMu) {
		return nil
	}
	defer c.walkMu.Unlock()
	w := e.walkLocked(ctx)
	if w.search != nil {
		return w.search
	}
	o := &searchOrder{}
	for i, l := range [][]*dirEnt{w.files, w.walkDays} {
		for _, d := range l {
			switch {
			case d.moment: // read after everything else, whatever else it would be
				if strings.HasSuffix(d.name, ".md") {
					o.moments = append(o.moments, d)
				}
			case i == 0:
				o.files = append(o.files, d)
			default:
				o.days = append(o.days, d)
			}
		}
	}
	sort.Slice(o.days, func(i, j int) bool { return o.days[i].name > o.days[j].name })
	sort.Slice(o.moments, func(i, j int) bool { return o.moments[i].rel > o.moments[j].rel }) // newer post ids first
	w.search = o
	c.accountWalkLocked()
	return o
}

// searchFileTier orders profile files scanned by Engine.Search so distilled summaries (projects, topics, recordings,
// docs, meetings, events, people) are always searched before high-volume chat profiles and metadata.
func searchFileTier(rel string) int {
	slash := filepath.ToSlash(rel)
	kind, _, _ := strings.Cut(slash, "/")
	base := 50
	switch kind {
	case KindProject:
		base = 0
	case KindTopic:
		base = 10
	case KindRecording:
		base = 20
	case KindDoc, KindMeeting, KindEvent:
		base = 30
	case KindPerson:
		base = 40
	case KindChat:
		base = 50
	default:
		base = 60
	}
	switch {
	case strings.HasSuffix(slash, "/summary.md"), strings.HasSuffix(slash, "/minutes.md"), strings.HasSuffix(slash, "/"+recapMarkdown):
		return base + 0
	case strings.HasSuffix(slash, "/log.md") || isProjectLogShardRel(slash):
		return base + 1
	case strings.HasSuffix(slash, "/meta.json"):
		return base + 2
	default:
		return base + 3
	}
}

// sortHits puts what says most first: the profile, the timeline, messages, then metadata (a tag, a member's name).
func sortHits(h []Found) []Found {
	rank := func(f Found) int {
		switch {
		case strings.HasSuffix(f.Path, "/summary.md"), strings.HasSuffix(f.Path, "/minutes.md"), strings.HasSuffix(f.Path, "/"+recapMarkdown):
			return 0
		case strings.HasSuffix(f.Path, "/log.md") || isProjectLogShardRel(f.Path):
			return 1
		case strings.Contains(f.Path, "/messages/"), strings.HasSuffix(f.Path, "/transcript.md"), strings.HasSuffix(f.Path, "/"+photosText), strings.HasSuffix(f.Path, "/"+artifactsText):
			return 2
		}
		return 3
	}
	sort.SliceStable(h, func(i, j int) bool { return rank(h[i]) < rank(h[j]) })
	return h
}

func hasLine(h []Found, line string) bool {
	for _, f := range h {
		if f.Line == line {
			return true
		}
	}
	return false
}

// fileFound is what Find keeps of one file (rel, relative to the data dir): its first hitsPerResult distinct lines
// that match, clipped as results show them and numbered as in the file, and how many lines match, at most foundCap.
// No other line of the file can be shown: an entry already holding h lines takes at most hitsPerResult-h more, and
// at most h of the file's distinct lines repeat those.
func fileFound(raw, rel string, match func(string) bool) (found []Found, count int) {
	path := filepath.ToSlash(rel)
	for n, rest, more := 1, raw, true; more; n++ {
		var l string
		l, rest, more = strings.Cut(rest, "\n")
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "# ") || !match(t) {
			continue
		}
		count++
		if len(found) < hitsPerResult {
			if line := clip(t, 300); !hasLine(found, line) {
				found = append(found, Found{Path: path, Line: line, N: n})
			}
		}
		if count >= foundCap && len(found) == hitsPerResult {
			break
		}
	}
	return found, min(count, foundCap)
}
