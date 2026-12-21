package node

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/sessionsearch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// searchCandidate is the node's alias of the sessionexec scan candidate. The
// discovery and hit readers stay in the node; the ordering/filter/loop rules
// live in the core.
type searchCandidate = sessionexec.SearchCandidate

// searchCandidateCache remembers, by a Claude transcript's path, size and modification time, the id, title, cwd
// and eligibility a previous sessions.search scan already worked out for it (claudeCandidateAllowed,
// claudeAgentEligible, agent_session_eligible.go), so a search run again soon after, with most of the node's
// transcripts unchanged, does not repeat that work for every one of them. It is pure process memory: nothing here
// is written to disk, and an entry for a path that changed size or mtime is simply replaced, never read stale.
var searchCandidateCacheState = struct {
	mu     sync.Mutex
	byPath map[string]searchCandidateCacheEntry
}{byPath: map[string]searchCandidateCacheEntry{}}

type searchCandidateCacheEntry struct {
	size           int64
	mtime          time.Time
	id, title, cwd string
	eligible       bool
}

func searchCandidateCacheGet(path string, st os.FileInfo) (searchCandidateCacheEntry, bool) {
	searchCandidateCacheState.mu.Lock()
	defer searchCandidateCacheState.mu.Unlock()
	e, ok := searchCandidateCacheState.byPath[path]
	if !ok || e.size != st.Size() || !e.mtime.Equal(st.ModTime()) {
		return searchCandidateCacheEntry{}, false
	}
	return e, true
}

func searchCandidateCachePut(path string, st os.FileInfo, e searchCandidateCacheEntry) {
	e.size, e.mtime = st.Size(), st.ModTime()
	searchCandidateCacheState.mu.Lock()
	searchCandidateCacheState.byPath[path] = e
	searchCandidateCacheState.mu.Unlock()
}

// searchClaudeCandidates lists every Claude transcript this node would ever consider its own Agent work
// (agent_session_eligible.go's claudeCandidateAllowed and claudeAgentEligible, exactly as scanOffline applies
// them: assistant conversations, the health space, meeting rooms, other platforms' runs, one-shot `claude -p`
// runs, launcher health checks, out-of-scope and blocked directories are never candidates), without
// scanOffline's 7-day window or small-file grace: content search reaches further back than the list does.
func (n *Node) searchClaudeCandidates(ctx context.Context) []searchCandidate {
	files := n.globProjects("*", "*.jsonl")
	keep := n.keptSessions()
	n.mu.Lock()
	forked := maps.Clone(n.forked)
	n.mu.Unlock()
	unlisted := n.runtimes.unlistedTranscripts()
	desktop := readClaudeDesktopIndex(n.home)
	elig := n.newEligCtx(keep, forked, unlisted, desktop)
	var out []searchCandidate
	seen := map[string]bool{}
	for _, p := range files {
		if err := ctx.Err(); err != nil { // the budget/supersede deadline bounds discovery too, not just the hit search below
			break
		}
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if !validID(id) || n.isRoundFork(id) || seen[id] {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		if cached, ok := searchCandidateCacheGet(p, st); ok {
			seen[id] = true
			if cached.eligible {
				out = append(out, searchCandidate{ID: id, Harness: "claude", Cwd: cached.cwd, Title: cached.title, Mtime: st.ModTime(), Path: p})
			}
			continue
		}
		inDesktop := desktop.Listed(id)
		base := filepath.Base(filepath.Dir(p))
		assistant, ok := n.claudeCandidateAllowed(elig, id, base, p, st, inDesktop)
		title, cwd, eligible := "", "", false
		if ok && !assistant { // assistant_search already covers the assistant's own conversations (the plan's "Which sessions")
			m := n.metaQuick(p, st)
			title, cwd, eligible = n.claudeAgentEligible(elig, id, p, st, m, assistant, inDesktop)
		}
		searchCandidateCachePut(p, st, searchCandidateCacheEntry{id: id, title: title, cwd: cwd, eligible: eligible})
		seen[id] = true
		if eligible {
			n.setPath(id, p)
			out = append(out, searchCandidate{ID: id, Harness: "claude", Cwd: cwd, Title: title, Mtime: st.ModTime(), Path: p})
		}
	}
	return out
}

// searchCodexCandidates lists every Codex (and compatible CLI) rollout thread this node would consider its own
// Agent work (codexAgentEligible), one candidate per logical thread at its newest segment, with any older
// continuation segments of the same thread kept for a search of their own (searchCandidate.OlderCodexSegments).
func (n *Node) searchCodexCandidates(ctx context.Context) []searchCandidate {
	keep := n.keptSessions()
	var out []searchCandidate
	for _, home := range n.codexInventory().Homes {
		if err := ctx.Err(); err != nil {
			break
		}
		canonical, legacy := n.codexSearchHome(home)
		if canonical == "" {
			continue
		}
		segs := rolloutSegments(home)
		order := make([]string, 0, len(segs))
		byID := map[string][]codexRollout{}
		for _, s := range segs {
			if _, ok := byID[s.id]; !ok {
				order = append(order, s.id)
			}
			byID[s.id] = append(byID[s.id], s)
		}
		for _, id := range order {
			if err := ctx.Err(); err != nil {
				break
			}
			list := byID[id]
			newest := list[0]
			if !validID(id) {
				continue
			}
			sid := codexSourceID(canonical, id, legacy) // the session id the node lists the thread under
			if !n.codexAgentEligible(sid, newest.path, newest.cwd, keep) {
				continue
			}
			var older []string
			for _, s := range list[1:] {
				older = append(older, s.path)
			}
			out = append(out, searchCandidate{ID: sid, Harness: "codex", Cwd: newest.cwd, Mtime: newest.mtime, Path: newest.path, OlderCodexSegments: older})
		}
	}
	return out
}

// searchCodexAppCandidates lists every Codex App chat with no rollout this node would consider its own Agent
// work, across every Codex home it reads.
func (n *Node) searchCodexAppCandidates(ctx context.Context) []searchCandidate {
	keep := n.keptSessions()
	var out []searchCandidate
	for _, home := range n.codexInventory().Homes {
		if err := ctx.Err(); err != nil {
			break
		}
		for _, c := range n.codexAppSearchCandidates(home, keep) {
			out = append(out, searchCandidate{ID: c.id, Harness: "codex_app", Cwd: c.cwd, Title: c.title, Mtime: c.updated, Path: c.path})
		}
	}
	return out
}

// searchCandidates is every candidate this node would search, newest first, from every source
// (searchClaudeCandidates, searchCodexCandidates, searchCodexAppCandidates): the order the scan reads them in. ctx
// bounds discovery itself, not just the hit search that follows it — a node with a huge number of transcripts must
// not blow through the whole budget before ever searching one.
func (n *Node) searchCandidates(ctx context.Context) []searchCandidate {
	var out []searchCandidate
	out = append(out, n.searchClaudeCandidates(ctx)...)
	out = append(out, n.searchCodexCandidates(ctx)...)
	out = append(out, n.searchCodexAppCandidates(ctx)...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Mtime.After(out[j].Mtime) })
	return out
}

// searchCandidateMatchesFilters is the node-facing name of the core filter; kept for the wiring and tests.
func searchCandidateMatchesFilters(c searchCandidate, project, harness string, since time.Time) bool {
	return sessionexec.CandidateMatchesFilters(c, project, harness, since)
}

// sessionSearchSource adapts the node's discovery, codex_app materialization
// and hit reading to the sessionexec scan engine. The prefilter is built once
// per scan, exactly as the old scan built it once for every candidate.
type sessionSearchSource struct {
	n  *Node
	pf *sessionsearch.Prefilter
}

func (s sessionSearchSource) Candidates(ctx context.Context) []sessionexec.SearchCandidate {
	return s.n.searchCandidates(ctx)
}

func (s sessionSearchSource) CodexAppFile(ctx context.Context, id string) (string, bool, bool) {
	return s.n.codexAppSearchFile(ctx, id)
}

func (s sessionSearchSource) Hits(ctx context.Context, c sessionexec.SearchCandidate, words []string, includeTools bool) (devicewire.SearchSession, int, bool, bool) {
	return s.n.searchCandidateHits(ctx, c, words, s.pf, includeTools)
}

// sessionsSearchScan is sessions.search's only backend today ("scan", docs/plans/plan-session-search.md section
// 2): ctx carries the request's budget and this node's single-flight cancellation (sessions_search.go); words are
// the already-folded query (searchtext.Words). The bounded loop, filters and truncation live in sessionexec.Scan;
// this node supplies discovery and transcript reads.
func (n *Node) sessionsSearchScan(ctx context.Context, words []string, p devicewire.SessionsSearchParams, limit int) devicewire.SessionsSearchReply {
	return sessionexec.Scan(ctx, sessionSearchSource{n: n, pf: sessionsearch.NewPrefilter(words)}, words, p, limit)
}

func addUncovered(m map[string]int, program string) map[string]int {
	return sessionexec.AddUncovered(m, program)
}

// searchCandidateHits searches one candidate's newest file, and (for a continued Codex thread) its older
// segments, for words; ok is false when it has no hit to show at all. hitBytes is the total snippet length added
// (the caller's own size cap, sessions_search.go), and partial is true when ctx ended before every older segment
// of a continued Codex thread was searched.
func (n *Node) searchCandidateHits(ctx context.Context, c searchCandidate, words []string, pf *sessionsearch.Prefilter, includeTools bool) (sess devicewire.SearchSession, hitBytes int, partial bool, ok bool) {
	sess = devicewire.SearchSession{SessionID: wireids.SessionID(c.ID), Harness: c.Harness, Cwd: c.Cwd, Title: c.Title, UpdatedAt: c.Mtime}
	moreHits := 0
	if c.Path != "" {
		if sessionsearch.FileMayMatch(ctx, c.Path, pf) {
			f, items, err := n.searchTranscript(c.ID, c.Path)
			if err == nil {
				hits, more, n := searchItemsForHits(f, items, words, includeTools, searchMaxHitsPerSession-len(sess.Hits))
				sess.Hits = append(sess.Hits, hits...)
				moreHits += more
				hitBytes += n
			}
		} else if ctx.Err() != nil {
			return devicewire.SearchSession{}, 0, true, false
		}
	}
	for _, old := range c.OlderCodexSegments {
		if err := ctx.Err(); err != nil {
			partial = true
			break
		}
		if len(sess.Hits) >= searchMaxHitsPerSession {
			break
		}
		if !sessionsearch.FileMayMatch(ctx, old, pf) {
			if ctx.Err() != nil {
				partial = true
				break
			}
			continue
		}
		of := transcript.NewFile(old)
		items, err := of.Refresh() // a file of its own, read once: every line it has
		if err != nil {
			continue
		}
		hits, more, n := searchItemsForHits(of, items, words, includeTools, searchMaxHitsPerSession-len(sess.Hits))
		for i := range hits {
			hits[i].ItemID, hits[i].Seq, hits[i].Segment = "", 0, "older"
		}
		sess.Hits = append(sess.Hits, hits...)
		moreHits += more
		hitBytes += n
	}
	sess.MoreHits = moreHits
	if len(sess.Hits) == 0 {
		return devicewire.SearchSession{}, 0, partial, false
	}
	return sess, hitBytes, partial, true
}

// searchTranscript opens path afresh for one search, never through the node's shared transcript.File
// (n.transcriptFile): that file's Refresh hands out only the lines appended since its last read, so a second search,
// or a search of a session someone has open, saw almost nothing; and its new lines are the live watch's to push
// (session_watch.go), which a search reading them first would have kept from the people watching. A rewind the node
// keeps for the session (applyPersistedRewind) is applied to this copy alone, so what is searched is what
// session.items shows. items are the visible items read.
func (n *Node) searchTranscript(id, path string) (*transcript.File, []proto.Item, error) {
	f := transcript.NewFile(path)
	if _, _, err := f.RefreshSpan(); err != nil {
		return nil, nil, err
	}
	if n.state != nil {
		if st, ok := n.state.get(id); ok && st.PendingRewindCutUUID != "" {
			f.RewoundAt(st.PendingRewindCutUUID)
		}
	}
	items, _ := f.LoadedItems()
	return f, items, nil
}

// searchItemsForHits is the node-facing name of the sessionexec hit matcher; the
// matching/redaction rules live in the core and are exercised there.
func searchItemsForHits(f *transcript.File, items []proto.Item, words []string, includeTools bool, max int) (hits []devicewire.SearchHit, more, totalBytes int) {
	return sessionexec.SearchItemsForHits(f, items, words, includeTools, max)
}
