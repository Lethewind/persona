package node

import (
	"cmp"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
)

const offlineWindow = sessionexec.OfflineWindow

// spaceOfflineWindow keeps Space-directory transcripts readable longer than ordinary workspace sessions. They are
// counted in their own bucket below, so a busy coding-agent machine cannot crowd them out of the others' budget.
const spaceOfflineWindow = sessionexec.SpaceOfflineWindow

// maxSpaceOffline bounds the separate Space bucket. The manager's keep set is checked before either window/cap and
// can protect up to its own larger bound; this cap only applies to unkept Space transcripts.
const maxSpaceOffline = sessionexec.MaxSpaceOffline

const (
	// offlineCacheTTL is how long the offline transcript list is reused on a normal machine.
	offlineCacheTTL = sessionexec.OfflineCacheTTL
	// offlineCacheMaxTTL bounds the adaptive extension: a very slow scan must not make the list stale for minutes.
	offlineCacheMaxTTL = sessionexec.OfflineCacheMaxTTL
)

// offlineRefreshTTL paces full rescans by their measured cost. The decision
// lives in sessionexec; this wrapper keeps the node test name.
func offlineRefreshTTL(lastScan time.Duration) time.Duration {
	return sessionexec.OfflineRefreshTTL(lastScan)
}

var offlineCache struct {
	sync.Mutex
	at      time.Time
	scanDur time.Duration // wall cost of the last full refresh, drives offlineRefreshTTL
	home    string        // whose scan it is: another node's (tests run many in one process) scans its own
	list    []proto.Session
	// parents: the desktop app's side sessions and the sessions that started them, read with the scan
	// (claudeDesktopIndex.Parents, linkSideSessions); replaced whole, never changed in place.
	parents map[string]string
	// origins: the folders the desktop app's sessions were started in (claudeDesktopIndex.Origins, placeClaudeDesktop),
	// read and replaced the same way.
	origins map[string]string
	// folds: the transcripts the desktop app's sessions went on from (foldDesktopEarlier, #14394), read and replaced
	// the same way.
	folds desktopFolds
	// archived: transcripts whose Claude Desktop entries are all archived, read and replaced the same way.
	archived map[string]bool
}

// appendOffline appends to dst the recent transcripts without a live agent, straight into the caller's list (sessionList's);
// the directory scan is cached, with a refresh interval that grows with the scan's own cost (see offlineRefreshTTL).
func (n *Node) appendOffline(dst []proto.Session, live map[string]bool) []proto.Session {
	offlineCache.Lock()
	defer offlineCache.Unlock()
	if time.Since(offlineCache.at) > offlineRefreshTTL(offlineCache.scanDur) || offlineCache.home != n.offlineCacheKey() {
		started := time.Now()
		offlineCache.list = n.scanOffline()
		desktop := readClaudeDesktopIndex(n.home) // its files were just read: unchanged ones are not parsed again
		offlineCache.parents, offlineCache.origins = desktop.Parents, desktop.Origins
		offlineCache.folds = desktopFolds{earlier: desktop.Earlier, before: desktop.Before}
		archived := map[string]bool{}
		for id, visible := range desktop.Visible {
			if !visible {
				archived[id] = true
			}
		}
		for id := range desktop.Earlier {
			if _, has := desktop.Visible[id]; !has && wentOn(desktop.Earlier[id], nil) {
				archived[id] = true
			}
		}
		offlineCache.archived = archived
		offlineCache.scanDur = time.Since(started)
		offlineCache.at, offlineCache.home = time.Now(), n.offlineCacheKey()
	}
	for i := range offlineCache.list {
		if !live[offlineCache.list[i].SessionID] {
			dst = append(dst, offlineCache.list[i])
		}
	}
	return dst
}

// maxRuntimeKeepSessions caps the kept session list forwarded to runtime companions.
const maxRuntimeKeepSessions = 512

// setKept replaces the sessions that are always listed; the next list has them. A runtime's session ("agy-<uuid>")
// is one too: its rows are bounded by the same keep (agyassistants_bound.go, agy_idle_compact.go) and forwarded to
// connected runtimes so their recent-session caps do not evict active conversations.
func (n *Node) setKept(ids []string) bool {
	m := map[string]bool{}
	for _, id := range ids {
		if validID(id) || runtimeSessionID(id) {
			m[id] = true
		}
	}
	n.mu.Lock()
	changed := n.kept == nil || !maps.Equal(n.kept, m)
	n.kept = m
	rh := n.runtimeHost
	n.mu.Unlock()
	forgetOfflineScan()
	if changed && rh != nil {
		rh.setKeepSessions(n.keptSessionList())
	}
	return changed
}

// keptSessionList returns a deterministic, bounded slice of the node's kept session IDs.
func (n *Node) keptSessionList() []string {
	n.mu.Lock()
	if len(n.kept) == 0 {
		n.mu.Unlock()
		return nil
	}
	out := make([]string, 0, len(n.kept))
	for id := range n.kept {
		out = append(out, id)
	}
	n.mu.Unlock()
	slices.Sort(out)
	if len(out) > maxRuntimeKeepSessions {
		out = out[:maxRuntimeKeepSessions]
	}
	return out
}

// offlineDesktop is what the last offline scan of this node's home read of the desktop app's index: the side sessions'
// parents and the sessions' start folders (offlineCache.parents, .Origins); nil when another home's scan is cached.
func (n *Node) offlineDesktop() (parents, origins map[string]string) {
	offlineCache.Lock()
	defer offlineCache.Unlock()
	if offlineCache.home != n.offlineCacheKey() {
		return nil, nil
	}
	return offlineCache.parents, offlineCache.origins
}

// offlineFolds is what the last offline scan of this node's home read of the transcripts the desktop app's sessions
// went on from (offlineCache.folds); none when another home's scan is cached.
func (n *Node) offlineFolds() desktopFolds {
	offlineCache.Lock()
	defer offlineCache.Unlock()
	if offlineCache.home != n.offlineCacheKey() {
		return desktopFolds{}
	}
	return offlineCache.folds
}

// offlineDesktopArchived reports whether the last offline scan of this node's home found transcript id archived
// in Claude Desktop.
func (n *Node) offlineDesktopArchived(id string) bool {
	if id == "" {
		return false
	}
	offlineCache.Lock()
	defer offlineCache.Unlock()
	if offlineCache.home != n.offlineCacheKey() {
		return false
	}
	return offlineCache.archived[id]
}

// alwaysListed are the sessions the offline scan lists whatever the desktop app's index says of them: the kept ones
// (the main conversation) and "Branch to New Chat"'s copies (fork.go).
func (n *Node) alwaysListed() map[string]bool {
	out := map[string]bool{}
	for id := range n.keptSessions() {
		out[id] = true
	}
	n.mu.Lock()
	for id := range n.forked {
		out[id] = true
	}
	n.mu.Unlock()
	return out
}

// forgetOfflineScan drops the cached scan of offline transcripts: the next list scans again.
func forgetOfflineScan() {
	offlineCache.Lock()
	offlineCache.at = time.Time{}
	offlineCache.Unlock()
}

func (n *Node) keptSessions() map[string]bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.kept
}

func (n *Node) scanOffline() []proto.Session {
	var out []proto.Session
	files := n.globProjects("*", "*.jsonl")
	n.maybePruneGoneMetas(files)
	// Which count a transcript is listed under: the assistant's conversations are counted on their own (a script running
	// `claude -p` hundreds of times a day filled the 80 newest with its sessions, and the "Chat" tab lost every conversation
	// quieter than a couple of hours, #2105); kept ones are not counted.
	const (
		others = iota
		assistants
		keptOnes
		desktopOnes // the desktop app's unarchived sessions, whatever their age (claudedesktop.go)
		// desktopFolded: the ones of them a client draws under another row, not as a row (a side session or a fork under
		// the session it came from, a scheduled task's earlier runs under its newest): counted apart, so they do not
		// take the places of the sessions the sidebar lists at the top level (#15279).
		desktopFolded
		spaceOnes // transcripts whose directory is inside a Space: outside the others' 80 and held for 30 days
	)
	type cand struct {
		path  string
		st    os.FileInfo
		count int
	}
	var cands []cand
	keep := n.keptSessions()
	n.mu.Lock()
	forked := maps.Clone(n.forked) // "Branch to New Chat"'s copies (fork.go)
	n.mu.Unlock()
	unlisted := n.runtimes.unlistedTranscripts() // sessions of a runtime's own that it no longer lists (runtimeunlisted.go)
	// The desktop app's sessions as its sidebar lists them (claudedesktop.go).
	desktop := readClaudeDesktopIndex(n.home)
	desktopProjects := map[string]string{}
	ownedOnly := n.personaStartedSessionsOnly.Load()
	elig := n.newEligCtx(keep, forked, unlisted, desktop)
	for _, p := range files {
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if !validID(id) || n.isRoundFork(id) {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		if keep[id] { // the main conversation: listed however long it has been quiet and however busy the machine
			cands = append(cands, cand{p, st, keptOnes})
			continue
		}
		// In the desktop app's sidebar: listed however long it has been quiet, and however little it says yet.
		inDesktop := desktop.Listed(id)
		age := time.Since(st.ModTime())
		if !inDesktop && (age > spaceOfflineWindow ||
			(st.Size() < 2048 && !forked[id] && (!ownedOnly || !n.state.ownsLaunch(id)))) {
			continue
		}
		// Whether p is this node's own assistant conversation, another platform's run (agentfilters.go) or a
		// program's one-shot run (`claude -p`, claude_oneshot.go) — those go before the newest are counted: hundreds
		// a day would crowd out the user's own, unless the desktop app's sidebar lists the transcript: a session New
		// Agent starts there is written by `claude -p` and taken over by the app (claudedesktop_new.go), and says
		// only sdk-cli until the app ends a turn in it (#15522). agent_session_eligible.go.
		base := filepath.Base(filepath.Dir(p))
		assistant, ok := n.claudeCandidateAllowed(elig, id, base, p, st, inDesktop)
		if !ok {
			continue
		}
		assistantSpace := false
		if assistant {
			dir := n.assistantDirOfProject(base)
			if dir == "" && !healthSpaceProject(base) || dir != "" && !identity.InSpace(dir) {
				if !inDesktop && age > offlineWindow {
					continue // the assistant's own quiet transcripts keep their existing window
				}
				cands = append(cands, cand{p, st, assistants})
				continue
			}
			assistantSpace = true // built-in/current/legacy Health and health-m-<id> directories
		}
		if inDesktop { // counted on their own: they neither take the others' 80 nor are pushed out by them
			count := desktopOnes
			if desktop.Parents[id] != "" {
				count = desktopFolded
			}
			cands = append(cands, cand{p, st, count})
			continue
		}
		// For transcripts older than the ordinary window, avoid opening every coding workspace just to classify it.
		// Node state can decide directly; otherwise only a project that can encode a Space directory needs a head read.
		if age > offlineWindow {
			if n.state != nil {
				if state, ok := n.state.get(id); ok && state.Cwd != "" {
					if !identity.InSpace(state.Cwd) {
						continue
					}
					cands = append(cands, cand{p, st, spaceOnes})
					continue
				}
			}
			if !assistantSpace && !spaceProjectPossible(base) {
				continue
			}
		}
		// A Space directory is known from the transcript's start/current directory, not from the lossy encoded
		// project name. Read the cached meta before applying the ordinary seven-day cutoff so a 7–30 day old Space
		// conversation is neither dropped nor charged to the others' budget.
		m := n.meta(p, st)
		cwd := m.cwd
		if cwd == "" {
			cwd = m.start
		}
		inSpace := identity.InSpace(n.assistantHome(id, cwd))
		if age > offlineWindow && !inSpace {
			continue
		}
		count := others
		if inSpace {
			count = spaceOnes
		}
		cands = append(cands, cand{p, st, count})
	}
	// Newest first, and only what is listed counts: a session the filters below leave out (a blocked or out-of-scope
	// directory, a probe that never said anything, an older copy) took one of the 80 and pushed a listed one out.
	slices.SortStableFunc(cands, func(a, b cand) int {
		return cmp.Or(b.st.ModTime().Compare(a.st.ModTime()), cmp.Compare(a.path, b.path))
	})
	limit := [...]int{others: 80, assistants: maxAssistantOffline, keptOnes: len(cands), desktopOnes: maxDesktopOffline,
		desktopFolded: maxDesktopFolded, spaceOnes: maxSpaceOffline}
	var counted, ownedCounted [len(limit)]int
	listed := map[string]bool{}
	shown := map[string]bool{} // what the desktop app's rules look at: rows are left out before they are counted
	for _, c := range cands {
		id := strings.TrimSuffix(filepath.Base(c.path), ".jsonl")
		if listed[id] {
			continue // an older copy in another config directory (newest first): it used to win, and list the session twice
		}
		listed[id] = true
		if !keep[id] && !forked[id] && desktop.Hidden(id, shown) {
			continue // an archived session of the desktop app, or a transcript its session went on from
		}
		owned := ownedOnly && n.state.ownsLaunch(id)
		if counted[c.count] >= limit[c.count] && (!owned || ownedCounted[c.count] >= limit[c.count]) {
			continue
		}
		m := n.meta(c.path, c.st)
		// Whether the transcript belongs in this node's Agent work at all, and where it is listed: a launcher health
		// check's run, a session deleted in the desktop app, a directory outside this node's scope or blocked, and
		// another Persona's assistant conversation on this computer are all left out here (agent_session_eligible.go).
		title, cwd, ok := n.claudeAgentEligible(elig, id, c.path, c.st, m, c.count == assistants || c.count == spaceOnes, c.count == desktopOnes || c.count == desktopFolded)
		if !ok {
			continue
		}
		n.setPath(id, c.path)
		s := proto.Session{
			SessionID: id, Title: title, Cwd: cwd, Status: proto.StatusOffline, Model: n.shownModel(id, m.model),
			Agent: "claude", AgentSurface: m.surface,
			Subagents: subagentsInPass(id, subagentDirectory(c.path), nil, n.backgroundScan(c.path)),
			LastText:  snippet(m.lastText), UpdatedAt: lastUsed(m, c.st), Rev: c.st.Size(),
		}
		m.putActivity(&s)
		n.setSessionContext(&s, m)
		m.turnErr.set(&s) // Preserve the full gateway error and its reset after the terminal Agent exits.
		s.ModelFallback = m.modelFallback
		n.setModelRestore(&s, c.path, m)
		n.terminalModesRow(&s, m)
		untitled(&s, m)
		if m.agentIntroduced {
			s.SetAgentIntroduced(true)
		}
		n.orcaHeads.note(id, m.first, c.path) // a worker Orca dispatched (orcaworkers.go)
		n.decorateClaudeDesktop(&s, desktop, desktopProjects)
		out = append(out, s)
		shown[id] = true
		counted[c.count]++
		if owned {
			ownedCounted[c.count]++
		}
	}
	return out
}

// codexAssistantsAtRest lists the assistant's Codex conversations whose process has been let go (assistantIdleTimeout).
// scanOffline reads only Claude's projects and codexSessions keeps the assistant's out of Agents, so such a conversation
// had no row at all, and every client turned its composer off, with nothing left to send the message that resumes it (#2126).
func (n *Node) codexAssistantsAtRest(seen map[string]bool) []proto.Session {
	return n.codexAssistantsAtRestIn(seen, nil)
}

func (n *Node) codexAssistantsAtRestIn(seen map[string]bool, pass *codexListPass) []proto.Session {
	if n.state == nil || n.codices == nil {
		return nil
	}
	n.state.mu.Lock()
	cwds := map[string]string{}
	for id, st := range n.state.Sessions {
		if !seen[id] && validID(id) && (st.Cwd != "" || canRestoreCodexAssistant(st)) {
			cwds[id] = st.Cwd
		}
	}
	n.state.mu.Unlock()
	keep := n.keptSessions()
	type cand struct {
		id, path, cwd string
		st            os.FileInfo
	}
	var cands []cand
	for id, stored := range cwds {
		cwd := n.resolvedCodexAssistantDir(id, sessionState{Cwd: stored}, pass)
		if cwd == "" {
			continue
		}
		src, ok := n.codexAssistantResumeSource(id, pass)
		if !ok {
			continue
		}
		path := rolloutPathIn(src.home, src.thread, pass)
		if path == "" {
			continue
		}
		st, err := pass.stat(path)
		if err != nil || filepath.Base(filepath.Dir(path)) == "archived_sessions" ||
			!keep[id] && time.Since(st.ModTime()) > offlineWindow {
			continue
		}
		cands = append(cands, cand{id, path, cwd, st})
	}
	slices.SortFunc(cands, func(a, b cand) int {
		return cmp.Or(b.st.ModTime().Compare(a.st.ModTime()), cmp.Compare(a.id, b.id))
	})
	var out []proto.Session
	quiet := 0
	for _, c := range cands {
		if !keep[c.id] {
			if quiet++; quiet > maxAssistantOffline {
				continue
			}
		}
		m := n.meta(c.path, c.st)
		s := proto.Session{
			SessionID: c.id, Title: m.title, Cwd: c.cwd, Status: proto.StatusOffline, Model: m.model, Agent: "codex",
			LastText: snippet(m.lastText), UpdatedAt: lastUsed(m, c.st), Rev: c.st.Size(), Plan: m.plan,
		}
		m.putActivity(&s)
		setContext(&s, m)
		s.ModelFallback = m.modelFallback
		s.PermissionMode, s.Effort = n.currentModes(c.id, m)
		untitled(&s, m)
		n.decorateIn(&s, pass)
		out = append(out, s)
	}
	return out
}

var nonAlnum = lazyre.New(`[^A-Za-z0-9]`)

// maxAssistantOffline is how many of the assistant directory's quiet transcripts the list keeps, apart from the 80
// newest of every other directory.
const maxAssistantOffline = sessionexec.MaxAssistantOffline

// assistantProject is the projects directory name Claude Code keeps for this node's assistant directory.
func (n *Node) assistantProject() string {
	return sessionexec.AssistantProjectName(n.home)
}

// assistantDirOfProject is the directory of this node's assistant (or its health space) whose projects directory
// Claude Code names base, "" for any other. Only this node's own names map back: the projects directory's name is
// lossy ("/", ".", "-" and "_" all become "-"), so the former state directory's or a symlinked home's cannot be told
// apart from another directory's (assistant-bin, another manager's assistant-m-<hex>).
func (n *Node) assistantDirOfProject(base string) string {
	return sessionexec.AssistantProjectOf(n.home, base)
}

// spaceProjectPossible says an encoded Claude projects directory could belong to a Space: a default tracks path, the
// built-in Health directory, or a manager-named track directory (including a session started in one of its subtrees).
func spaceProjectPossible(base string) bool {
	return sessionexec.SpaceProjectPossible(base)
}

// healthSpaceProject recognizes current and former Health directory names, including a manager's health-m-<hex>
// directory and a session started below one. The Claude project name is lossy, so match its encoded path suffixes.
func healthSpaceProject(base string) bool {
	return sessionexec.HealthSpaceProject(base)
}

// assistantHome is the directory session id is listed in at rest: the directory its node record says it started in,
// when that is an assistant or space directory (the unresolved path its running process and resumes use), else cwd
// (what its transcript says: where an assistant conversation started, an agent's latest directory, #2368). A record
// of a scoped node's unlisted built-in directory (unlistedAssistantDir) is passed over for the transcript's.
func (n *Node) assistantHome(id, cwd string) string {
	if n.state == nil {
		return cwd
	}
	if st, ok := n.state.get(id); ok && (identity.IsAssistantDir(st.Cwd) || identity.InSpace(st.Cwd)) && !n.unlistedAssistantDir(st.Cwd) {
		return st.Cwd
	}
	return cwd
}

var formerProjectPrefix = sync.OnceValue(func() string {
	return "-" + nonAlnum.ReplaceAllString(compat.StateDir, "-")
})

var meetingProjectMarkers = sync.OnceValue(func() [2]string {
	return [2]string{"--persona-guest-meeting-", formerProjectPrefix() + "-guest-meeting-"}
})

// isMeetingRoomProject: base is the projects folder of a meeting room's directory (guest-meeting/<recording id> in the
// node's state directory, either spelling).
func isMeetingRoomProject(base string) bool {
	return sessionexec.IsMeetingRoomProject(base)
}

// isLauncherCheckRun: the transcript at path is a launcher health check's: its directory — a temp directory the check
// made and removed when it ended — no longer exists, and the run started there (the head's start directory, which
// Claude Code names even after `cd`s; the check never runs a Bash that could move). A directory of the user's own with
// a similar name exists, so the name alone is not enough (#2959). The head is the meta the listing has already read.
func isLauncherCheckRun(path string, m quickMeta) bool {
	base := filepath.Base(filepath.Dir(path))
	if !sessionexec.LauncherCheckProject(base) {
		return false
	}
	st, err := os.Stat(m.start)
	startDirExists := err == nil && st.IsDir()
	return sessionexec.LauncherCheckRun(base, m.start, startDirExists)
}
