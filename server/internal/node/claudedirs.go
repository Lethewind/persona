package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// Claude Code keeps everything (projects/<cwd>/<session>.jsonl, sessions/<pid>.json, settings.json) under its config
// directory: $CLAUDE_CONFIG_DIR, else ~/.claude. Launchers for several accounts or profiles set CLAUDE_CONFIG_DIR, so one
// machine can have many. The node looks in all of them:
//   - the node's own default ($CLAUDE_CONFIG_DIR of the node, else ~/.claude);
//   - the machine's Agent directory, private assistant profiles, and explicitly selected assistant directories;
//   - every running claude process's CLAUDE_CONFIG_DIR (scanned every 30 s; also tells which directory a pid uses);
//   - the hub's list: hub.json machines[].claude_config_dirs plus directories scanned earlier (node.configure), so a
//     profile's past sessions stay listed when none of its claudes runs.
// Directories are compared by their real path: ~/.claude/projects symlinked into a profile is the same directory.
// Directories the user blocked for this machine (node.configure claude_dirs_blocked, proto.ClaudeDirBlocked) are left
// out of all of it: not looked in, not reported, their sessions not listed. The node's default directory is never
// blocked. Launch selection is separate from discovery below.

// claudeScanEvery is how often running claude processes are scanned for their config directory.
const claudeScanEvery = 30 * time.Second

type claudeDirs struct {
	scanMu           sync.Mutex
	mu               sync.Mutex
	known            []string           // from the hub: configured and remembered
	explicit         []string           // from the hub: configured, when it names the subset (node.configure claude_config_dirs)
	explicitKnown    bool               // false for an older hub: its mixed known list cannot tell configured from remembered
	blocked          []string           // from the hub: patterns of directories kept out (proto.ClaudeDirBlocked)
	found            []string           // seen in running claude processes, in order of discovery
	byPID            map[int]string     // live claude pid -> its config directory
	defaultPIDs      map[int]bool       // live claude pids scanned with no CLAUDE_CONFIG_DIR (use default dir)
	bySession        map[string]procEnv // session a live claude runs (its sessions/<pid>.json) -> that claude's environment
	scanned          time.Time
	scanComplete     bool                // the last process scan could read the whole table, command lines and environments
	scanGeneration   uint64              // increments for every process scan
	scanFresh        bool                // the last scan was forced to bypass the shared process snapshot
	scanning         bool                // one process scan is populating the fields above
	report           func(dirs []string) // tells the hub about newly found directories
	scan             func() map[int]procEnv
	scanChecked      func() (map[int]procEnv, bool)
	scanCheckedFresh func() (map[int]procEnv, bool) // a test seam for the forced expiration scan
	procEnv          func(int) (string, error)      // optional test seam for per-PID environment lookup

	// runs: session a live claude runs -> that claude, when the scan read its command line (offlauncher.go).
	runs map[string]claudeRun
}

// procEnv is what the scan keeps from a running claude's environment: its config directory, and the API endpoint
// and model a launcher function exported (used to tell which launcher started a claude Persona did not start).
// The parser and its typed record live in the agentexec/claude core; the node aliases the same shape so scan and
// fan-out code keeps reading its exported fields.
type procEnv = claude.ProcEnv

func newClaudeDirs() *claudeDirs {
	return &claudeDirs{byPID: map[int]string{}, defaultPIDs: map[int]bool{}, bySession: map[string]procEnv{}, runs: map[string]claudeRun{},
		scanChecked: scanClaudeProcessesChecked}
}

// defaultClaudeDir is the inherited legacy default, also kept for old-session discovery.
func (n *Node) defaultClaudeDir() string {
	if n.sessionScope != nil {
		return n.sessionScope.claude
	}
	return claudeDirOf(n.home)
}

// claudeDirOf is the node's own default Claude Code directory for home: $CLAUDE_CONFIG_DIR, else ~/.claude.
func claudeDirOf(home string) string { return nodeclient.ClaudeDir(home) }

func claudeDirHasParent(dir string) bool { return mcpcatalog.DirHasParent(dir) }

func (n *Node) expandClaudeDir(dir string) string {
	return usagemeterlocal.ExpandClaudeDir(n.home, dir)
}

// claudeConfigDirs also supplies the configured default when a caller needs a path before any directory exists.
func (n *Node) claudeConfigDirs() []string {
	if dirs := n.existingClaudeDirs(); len(dirs) > 0 {
		return dirs
	}
	return []string{n.defaultClaudeDir()}
}

func (n *Node) existingClaudeDirs() []string {
	return n.discoverClaudeDirs(n.claudeDirResolver())
}

func (n *Node) existingClaudeDirsIn(pass *codexListPass) []string {
	if pass == nil {
		return n.existingClaudeDirs()
	}
	if !pass.claudeExistingDirsSet {
		pass.claudeExistingDirs = n.existingClaudeDirs()
		pass.claudeExistingDirsSet = true
	}
	return pass.claudeExistingDirs
}

// claudeDirResolver spends the list budget only while a probe is awaited: discovery scans the running claudes between
// probes, and a slow scan must not leave a healthy directory reported unavailable (#32296).
func (n *Node) claudeDirResolver() func(string) (string, error) {
	remaining := n.dirProbes.ListBudget()
	return func(dir string) (string, error) {
		started := time.Now()
		real, err := n.resolveReadableDir(dir, started.Add(remaining))
		remaining -= time.Since(started)
		return real, err
	}
}

type claudeDirCandidate struct {
	dir     string
	sources map[string]bool
}

type claudeDirsSnapshot struct {
	candidates    []claudeDirCandidate
	blocked       []string
	explicit      []string
	explicitKnown bool
	byPID         map[int]string
	scanComplete  bool
	generation    uint64
	fresh         bool
}

// claudeDirCandidates is the mixed directory list with where each spelling came from. It deliberately does not
// resolve symlinks: discovery keeps the spelling passed to EvalSymlinks, then compares the resolved path too.
func (n *Node) claudeDirCandidates() claudeDirsSnapshot {
	spellings := make(map[string]int)
	var candidates []claudeDirCandidate
	add := func(dir, source string) {
		if dir == "" {
			return
		}
		// Keep the spelling passed to EvalSymlinks: cleaning link/../dir before following link can name a different directory.
		if at, ok := spellings[dir]; ok {
			candidates[at].sources[source] = true
			return
		}
		expanded := n.expandClaudeDir(dir)
		at, ok := spellings[expanded]
		if ok {
			candidates[at].sources[source] = true
		} else {
			at = len(candidates)
			candidates = append(candidates, claudeDirCandidate{dir: expanded, sources: map[string]bool{source: true}})
			spellings[expanded] = at
		}
		spellings[dir] = at
	}
	usagemeterlocal.ClaudeDirs(n.home, n.dir, n.defaultClaudeDir(), add)
	if dir := n.claudeStartDir.Load(); dir != nil && *dir != "" {
		add(*dir, "start")
	}
	if n.state != nil {
		n.state.mu.Lock()
		for id := range n.state.Sessions {
			if dir := n.state.Sessions[id].ConfigDir; dir != "" && dir != "default" {
				add(dir, "session")
			}
		}
		n.state.mu.Unlock()
	}
	if d := n.cdirs; d != nil {
		d.mu.Lock()
		for _, dir := range d.found {
			add(dir, "found")
		}
		for _, dir := range d.known {
			add(dir, "known")
		}
		snapshot := claudeDirsSnapshot{
			candidates:    candidates,
			blocked:       slices.Clone(d.blocked),
			explicit:      slices.Clone(d.explicit),
			explicitKnown: d.explicitKnown,
			scanComplete:  d.scanComplete,
			generation:    d.scanGeneration,
			fresh:         d.scanFresh,
		}
		byPID := make(map[int]string, len(d.byPID))
		for pid, dir := range d.byPID {
			byPID[pid] = dir
		}
		snapshot.byPID = byPID
		d.mu.Unlock()
		return snapshot
	}
	return claudeDirsSnapshot{candidates: candidates}
}

// needsFreshClaudeDirScan says a complete scan is about to hide a temporary root. Discovery refreshes before hiding,
// including for a root it hid on an earlier call: a process may have started since that scan. An incomplete scan never
// authorizes hiding, so there is nothing to refresh for.
func (n *Node) needsFreshClaudeDirScan(snapshot claudeDirsSnapshot, resolve func(string) (string, error)) bool {
	if !snapshot.scanComplete {
		return false
	}
	live := n.newClaudeLiveIndex(snapshot.byPID)
	for _, candidate := range snapshot.candidates {
		onlyAutomatic := len(candidate.sources) > 0
		for source := range candidate.sources {
			if source != "found" && source != "known" {
				onlyAutomatic = false
				break
			}
		}
		if !onlyAutomatic || (candidate.sources["known"] && !snapshot.explicitKnown) ||
			(!claudeDirHasParent(candidate.dir) && live.HasSpelling(candidate.dir)) {
			continue
		}
		real, err := resolve(candidate.dir)
		if err != nil {
			continue
		}
		if n.expiredTemporaryClaudeDir(candidate.dir, real, candidate.sources, snapshot.explicit,
			snapshot.explicitKnown, live, snapshot.scanComplete) {
			return true
		}
	}
	return false
}

type claudeDirDiscovery struct {
	roots    []string
	expired  map[string][]string // real path -> spellings hidden on this discovery
	snapshot claudeDirsSnapshot
}

func (n *Node) discoverClaudeDirs(resolve func(string) (string, error)) []string {
	return n.discoverClaudeDirState(resolve).roots
}

func (n *Node) discoverClaudeDirState(resolve func(string) (string, error)) claudeDirDiscovery {
	if n.sessionScope != nil {
		return claudeDirDiscovery{roots: []string{n.sessionScope.claude}, expired: map[string][]string{}}
	}
	n.refreshClaudeDirs()
	snapshot := n.claudeDirCandidates()
	memoResolve := mcpcatalog.MemoizeResolver(resolve)
	for attempts := 0; attempts < 2 && !snapshot.fresh && n.needsFreshClaudeDirScan(snapshot, memoResolve); attempts++ {
		n.refreshClaudeDirsForExpiration(snapshot.generation)
		snapshot = n.claudeDirCandidates()
		memoResolve = mcpcatalog.MemoizeResolver(resolve)
	}

	var out []string
	var defaultReal string
	seen := make(map[string]bool)
	expired := map[string][]string{}
	own := n.lazyOwnPersona()
	live := n.newClaudeLiveIndex(snapshot.byPID)
	for i, candidate := range snapshot.candidates {
		dir := candidate.dir
		real, err := memoResolve(dir)
		if err != nil || seen[real] {
			continue
		}
		if i == 0 {
			defaultReal = real
		} else if n.blockedBy(dir, real, snapshot.candidates[0].dir, defaultReal, snapshot.blocked) {
			continue
		} else if !candidate.sources["profile"] && (otherPersonaProfile(dir, own) || otherPersonaProfile(real, own)) {
			continue // another Persona's private profile, found through its claudes or remembered by the hub (#22961)
		}
		if snapshot.fresh && n.expiredTemporaryClaudeDir(candidate.dir, real, candidate.sources, snapshot.explicit,
			snapshot.explicitKnown, live, snapshot.scanComplete) {
			expired[real] = append(expired[real], candidate.dir)
			continue
		}
		delete(expired, real)
		seen[real] = true
		if claudeDirHasParent(dir) {
			dir = real
		}
		out = append(out, dir)
	}
	return claudeDirDiscovery{roots: out, expired: expired, snapshot: snapshot}
}

// expiredTemporaryClaudeDir says an automatic or remembered root under a temporary directory may be dropped. It is
// deliberately conservative: a root another source names, an explicit root, a live root, a non-temporary root, or a
// scan that could not be completed all keep it. Only a completed scan with no live claude using it proves it expired.
func (n *Node) expiredTemporaryClaudeDir(dir, real string, sources map[string]bool, explicit []string,
	explicitKnown bool, live *claudeLiveIndex, scanComplete bool) bool {
	if !scanComplete || len(sources) == 0 {
		return false
	}
	for source := range sources {
		if source != "found" && source != "known" {
			return false // another source (default, profile, start, session) makes this root ambiguous
		}
	}
	if sources["known"] && !explicitKnown {
		return false // an older hub's mixed list cannot tell a configured root from a remembered one
	}
	if n.claudeDirExplicit(dir, real, explicit) || !n.claudeDirTemporary(dir, real) ||
		live.Live(dir, real) {
		return false
	}
	return true
}

func (n *Node) claudeDirExplicit(dir, real string, explicit []string) bool {
	for _, candidate := range explicit {
		candidate = n.expandClaudeDir(candidate)
		if candidate == "" {
			continue
		}
		if sameDir(candidate, dir) || (real != "" && sameDir(candidate, real)) {
			return true
		}
	}
	return false
}

func (n *Node) claudeDirTemporary(dir, real string) bool {
	return usageTempDir(filepath.Clean(n.expandClaudeDir(dir))) ||
		(real != "" && usageTempDir(filepath.Clean(real)))
}

type claudeLiveIndex = mcpcatalog.LiveIndex

func (n *Node) newClaudeLiveIndex(byPID map[int]string) *claudeLiveIndex {
	return mcpcatalog.NewLiveIndex(byPID, n.expandClaudeDir)
}

// projectDirs: the projects directory of each config directory. Two config directories may share one through a
// symlink; that one is listed once.
func (n *Node) projectDirs() []string {
	return n.projectDirsFor(n.existingClaudeDirs())
}

// projectDirsIn returns projectDirs shared for one list pass: every row's transcript lookup otherwise re-runs
// existingClaudeDirs discovery (expiry probes + resolution) even though the root set is fixed for the rebuild.
func (n *Node) projectDirsIn(pass *codexListPass) []string {
	if pass == nil {
		return n.projectDirs()
	}
	if !pass.claudeProjectDirsSet {
		pass.claudeProjectDirs = n.projectDirsFor(n.existingClaudeDirsIn(pass))
		pass.claudeProjectDirsSet = true
	}
	return pass.claudeProjectDirs
}

// claudeTranscriptIndexIn builds, once per list pass, the session-id -> main
// transcript paths index across the projects roots, from the shared directory
// entry cache. The per-row literal glob otherwise probes every root with an
// Lstat for each row (<rows> × <roots> syscalls per rebuild, #27051); the index
// turns those lookups into map hits. It lists the same main transcripts as
// globProjects("*", "*.jsonl"), applies the same scope filters, and keeps every
// copy (a session may be resumed under another project/profile) so the caller
// can apply newest-first selection unchanged.
func (n *Node) claudeTranscriptIndexIn(pass *codexListPass) map[string][]string {
	if pass == nil {
		return nil
	}
	if pass.claudeTranscriptIndex != nil {
		return pass.claudeTranscriptIndex
	}
	idx := make(map[string][]string)
	for _, p := range n.projectDirsIn(pass) {
		if n.sessionScope != nil && !sessionScopeWithin(n.sessionScope.claude, p) {
			continue
		}
		mains, _, _ := n.projectDirectories.walk(filepath.Clean(p), false)
		for _, path := range mains {
			if !n.scopedTranscript(path) {
				continue
			}
			id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
			idx[id] = append(idx[id], path)
		}
	}
	pass.claudeTranscriptIndex = idx
	return idx
}

// healthProjectDirs includes roots expiry removes from discovery. Expiry only affects session, usage and memory
// discovery; it must not remove the health chat's transcript/memory deny rules from the main conversation.
func (n *Node) healthProjectDirs() []string {
	resolve := n.claudeDirResolver()
	discovery := n.discoverClaudeDirState(resolve)
	roots := slices.Clone(discovery.roots)
	expired := make([]string, 0, len(discovery.expired))
	for real := range discovery.expired {
		expired = append(expired, real)
	}
	slices.Sort(expired)
	for _, real := range expired {
		spellings := discovery.expired[real]
		roots = append(roots, real)
		roots = append(roots, spellings...)
	}
	var out []string
	for _, root := range roots {
		projects := filepath.Join(root, "projects")
		if _, err := resolve(projects); err != nil || slices.Contains(out, projects) {
			continue
		}
		out = append(out, projects)
	}
	return out
}

func (n *Node) projectDirsFor(roots []string) []string {
	return usagemeterlocal.ProjectDirs(roots, n.dirProbes.ListBudget(), n.dirReadable)
}

// globProjects globs pattern (relative to a projects directory) in every projects directory.
func (n *Node) globProjects(pattern ...string) []string {
	return n.globProjectsInDirs(n.projectDirs(), pattern...)
}

// globProjectsInPass is globProjects with the projects-directory list shared by the list pass.
func (n *Node) globProjectsInPass(pass *codexListPass, pattern ...string) []string {
	return n.globProjectsInDirs(n.projectDirsIn(pass), pattern...)
}

func (n *Node) globProjectsInDirs(dirs []string, pattern ...string) []string {
	n.projectGlobs.Add(1)
	var out []string
	for _, p := range dirs {
		if n.sessionScope != nil && !sessionScopeWithin(n.sessionScope.claude, p) {
			continue
		}
		var m []string
		if len(pattern) == 2 && pattern[0] == "*" && pattern[1] == "*.jsonl" && !hasGlobMeta(p) {
			m, _, _ = n.projectDirectories.walk(filepath.Clean(p), false)
		} else {
			m = globLiteralLast(filepath.Join(append([]string{p}, pattern...)...))
		}
		for _, path := range m {
			if n.scopedTranscript(path) {
				out = append(out, path)
			}
		}
	}
	return out
}

// globLiteralLast is filepath.Glob(pattern) for a pattern whose last element names one file (<id>.jsonl under
// projects/*): it globs the directories and looks for that name in each with an Lstat, as Glob matches it, instead of
// reading every directory's names the way Glob does. A row whose transcript is in no projects directory (another
// runtime's session, a pane before its first line) looked for it twice a pass, reading all 419 project directories
// each time (#19447). A pattern with a metacharacter in its last element goes to Glob as it is.
func globLiteralLast(pattern string) []string {
	dir, file := filepath.Split(pattern)
	if file == "" || hasGlobMeta(file) || !hasGlobMeta(dir) {
		m, _ := filepath.Glob(pattern)
		return m
	}
	dirs, _ := filepath.Glob(filepath.Clean(dir))
	var out []string
	for _, d := range dirs {
		p := filepath.Join(d, file)
		if _, err := os.Lstat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// procConfigDirOf returns CLAUDE_CONFIG_DIR from pid's own environment when readable,
// falling back to the cached byPID map. Isolated test nodes without cdirs or with a stubbed
// process scan skip real host environment reads unless cdirs.procEnv is explicitly configured.
func (n *Node) procConfigDirOf(pid int) string {
	if pid <= 0 || n.sessionScope != nil || n.cdirs == nil {
		return ""
	}
	d := n.cdirs
	d.mu.Lock()
	cached := d.byPID[pid]
	customEnv := d.procEnv
	stubbedScan := d.scan != nil
	d.mu.Unlock()
	readEnv := readProcEnviron
	if customEnv != nil {
		readEnv = customEnv
	} else if stubbedScan {
		return cached
	}
	if env, err := readEnv(pid); err == nil {
		if pe := parseProcEnv(env); pe.ConfigDir != "" {
			return pe.ConfigDir
		}
	}
	return cached
}

// claudeSessionFile is sessions/<pid>.json of that claude: in the directory its environment names when known, else
// the newest one among the config directories (a stale file of a reused pid may sit in another). When pid runs inside
// a child PID namespace on Linux, Claude writes only sessions/<inner-pid>.json using its container-namespace PID, so
// look up only that inner PID to avoid reading a stale host-PID file.
func (n *Node) claudeSessionFile(pid int) string {
	p, _, _ := n.claudeSessionFileInfo(pid)
	return p
}

func (n *Node) claudeSessionFileInfo(pid int) (string, os.FileInfo, bool) {
	filePID := pid
	if inner := procInnerNSPID(pid); inner > 0 {
		filePID = inner
	}
	return n.claudeSessionFileExact(pid, filePID)
}

func (n *Node) claudeSessionProc(pid int) (claudeProc, bool) {
	f, st, ok := n.claudeSessionFileInfo(pid)
	if !ok || st == nil || st.Size() > claudeFileMaxBytes {
		return claudeProc{}, false
	}
	p, decoded := n.cfiles.parse(f, st)
	return p, decoded
}

func (n *Node) claudeSessionFileExact(envPID, filePID int) (string, os.FileInfo, bool) {
	name := filepath.Join("sessions", strconv.Itoa(filePID)+".json")
	if dir := n.procConfigDirOf(envPID); dir != "" {
		p := n.claudeSessionFileIn(dir, name)
		if p == "" {
			return "", nil, false
		}
		st, err := os.Stat(p)
		return p, st, err == nil
	}
	if d := n.cdirs; d != nil {
		n.refreshClaudeDirs()
		d.mu.Lock()
		dir, ok := d.byPID[envPID]
		defPID := !ok && d.defaultPIDs[envPID]
		d.mu.Unlock()
		if ok {
			p := n.claudeSessionFileIn(dir, name)
			st, err := os.Stat(p)
			return p, st, err == nil
		}
		if defPID {
			p := n.claudeSessionFileIn(n.defaultClaudeDir(), name)
			st, err := os.Stat(p)
			return p, st, err == nil
		}
	}
	var best string
	var bestSt os.FileInfo
	var bestT time.Time
	for _, dir := range n.claudeSessionSearchIndex().CandidateDirs(filePID) {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && st.ModTime().After(bestT) {
			best, bestSt, bestT = p, st, st.ModTime()
		}
	}
	if best == "" {
		p := n.claudeSessionFileIn(n.defaultClaudeDir(), name)
		st, err := os.Stat(p)
		return p, st, err == nil
	}
	return best, bestSt, true
}

const claudeSessionSearchDirsCacheTTL = time.Second

func (n *Node) claudeSessionSearchDirs() []string {
	return n.claudeSessionSearchIndex().Dirs()
}

func (n *Node) claudeSessionSearchIndex() *mcpcatalog.SessionFileIndex {
	if n.sessionScope != nil {
		return mcpcatalog.NewRawSessionFileIndex([]string{n.sessionScope.claude})
	}
	if idx := n.cachedClaudeSearchIndex(); idx != nil {
		return idx
	}
	idx := mcpcatalog.BuildSessionFileIndex(n.claudeSessionSearchDirsUncached(), n.cfiles.jsonNamesSettled)
	n.storeClaudeSearchIndex(idx)
	return idx
}

func (n *Node) cachedClaudeSearchDirs() []string {
	return n.cachedClaudeSearchIndex().Dirs()
}

func (n *Node) cachedClaudeSearchIndex() *mcpcatalog.SessionFileIndex {
	if n == nil || n.cdirs == nil {
		return nil
	}
	d := n.cdirs
	d.mu.Lock()
	gen := d.scanGeneration
	d.mu.Unlock()
	n.claudeSearchDirsMu.Lock()
	defer n.claudeSearchDirsMu.Unlock()
	if n.claudeSearchDirsCache != nil && n.claudeSearchDirsGen == gen &&
		time.Since(n.claudeSearchDirsAt) < claudeSessionSearchDirsCacheTTL {
		return n.claudeSearchDirsCache
	}
	return nil
}

func (n *Node) storeClaudeSearchDirs(dirs []string) {
	n.storeClaudeSearchIndex(mcpcatalog.NewRawSessionFileIndex(dirs))
}

func (n *Node) storeClaudeSearchIndex(idx *mcpcatalog.SessionFileIndex) {
	if n == nil {
		return
	}
	var gen uint64
	if n.cdirs != nil {
		n.cdirs.mu.Lock()
		gen = n.cdirs.scanGeneration
		n.cdirs.mu.Unlock()
	}
	n.claudeSearchDirsMu.Lock()
	n.claudeSearchDirsCache = idx
	n.claudeSearchDirsGen = gen
	n.claudeSearchDirsAt = time.Now()
	n.claudeSearchDirsMu.Unlock()
}

// invalidateClaudeSearchDirsCache drops the memo after a hub config edit so a
// newly blocked/known root is reflected on the next pid lookup.
func (n *Node) invalidateClaudeSearchDirsCache() {
	if n == nil {
		return
	}
	n.claudeSearchDirsMu.Lock()
	n.claudeSearchDirsCache = nil
	n.claudeSearchDirsMu.Unlock()
}

// claudeSessionSearchDirsUncached computes the fan-out root list. It
// deliberately does NOT call
// existingClaudeDirs/discoverClaudeDirState: that path can force a fresh
// /proc scan (refreshClaudeDirsForExpiration) on every miss when the snapshot
// looks stale, which is the per-miss storm #27065 removes. Instead it reads
// the current candidate snapshot and applies the same eligibility filters as
// discovery — blocked roots, another Persona's private profile (#22961), and
// expired temporary roots judged from the latest completed scan's liveness
// evidence — so the lookup can never bind a pane to a root the list must hide.
// Resolution goes through the
// bounded directory probe (same budget/concurrency guard as discovery) so an
// offline mount or a stuck permission prompt cannot stall every pid miss.
// The os.Stat in the caller already checks existence and follows symlinks.
func (n *Node) claudeSessionSearchDirsUncached() []string {
	if n.sessionScope != nil {
		return []string{n.sessionScope.claude}
	}
	snapshot := n.claudeDirCandidates()
	deadline := time.Now().Add(n.dirProbes.ListBudget())
	own := n.lazyOwnPersona()
	dirs := make([]string, 0, len(snapshot.candidates))
	seen := make(map[string]bool, len(snapshot.candidates))
	live := n.newClaudeLiveIndex(snapshot.byPID)
	var defaultReal string
	for i, c := range snapshot.candidates {
		if c.dir == "" {
			continue
		}
		// Resolve through the bounded probe: an unresolvable root (e.g. a
		// missing ".." component, an offline mount) is dropped exactly as
		// existingClaudeDirs drops it; a raw filepath.Join would lexically
		// cancel the ".." and search the parent.
		real, err := n.resolveReadableDir(c.dir, deadline)
		if err != nil || seen[real] {
			continue
		}
		if i == 0 {
			defaultReal = real
		} else {
			if n.blockedBy(c.dir, real, snapshot.candidates[0].dir, defaultReal, snapshot.blocked) {
				continue
			}
			if !c.sources["profile"] && (otherPersonaProfile(c.dir, own) || otherPersonaProfile(real, own)) {
				continue // another Persona's private profile, as discovery excludes it (#22961)
			}
		}
		// Expired temporary roots are excluded with the latest completed
		// scan's byPID liveness evidence, exactly as discovery's filter does.
		// We do not run discovery's force-refresh loop here: that fresh /proc
		// scan is the per-miss cost #27065 removes. A scan still in progress
		// leaves scanComplete=false, so expiredTemporaryClaudeDir keeps every
		// root (the scan's own recursive lookups run in that window); the
		// worst case on a stale-but-complete snapshot is one missed bind,
		// corrected by the next 30s scan, whereas hiding a root never
		// misattributes a pid to an expired config.
		if n.expiredTemporaryClaudeDir(c.dir, real, c.sources, snapshot.explicit,
			snapshot.explicitKnown, live, snapshot.scanComplete) {
			continue
		}
		seen[real] = true
		dirs = append(dirs, real)
	}
	return dirs
}

func (n *Node) claudeSessionFileIn(dir, name string) string {
	dir = n.expandClaudeDir(dir)
	if claudeDirHasParent(dir) {
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return ""
		}
		dir = real
	}
	return filepath.Join(dir, name)
}

// primaryClaudeDir is the config directory most running claudes use (the default when none runs): the one whose
// settings the machine settings page shows.
func (n *Node) primaryClaudeDir() string {
	dirs := n.claudeConfigDirs()
	d := n.cdirs
	if d == nil {
		return dirs[0]
	}
	count := map[string]int{}
	d.mu.Lock()
	for _, dir := range d.byPID {
		if real, err := filepath.EvalSymlinks(n.expandClaudeDir(dir)); err == nil {
			count[real]++
		}
	}
	d.mu.Unlock()
	best, bestN := dirs[0], -1
	for _, dir := range dirs {
		real, _ := filepath.EvalSymlinks(dir)
		if count[real] > bestN {
			best, bestN = dir, count[real]
		}
	}
	return best
}

// claudeDirBlocked: dir (or its real path) matches a blocked pattern. The default directory never does.
func (n *Node) claudeDirBlocked(dir, real string) bool {
	d := n.cdirs
	if d == nil {
		return false
	}
	d.mu.Lock()
	blocked := d.blocked
	d.mu.Unlock()
	def := n.expandClaudeDir(n.defaultClaudeDir())
	var defReal string
	if len(blocked) != 0 && real != "" {
		defReal, _ = filepath.EvalSymlinks(def)
	}
	return n.blockedBy(dir, real, def, defReal, blocked)
}

// cwdBlocked: true if a session's working directory matches any of the machine's blocked patterns.
func (n *Node) cwdBlocked(cwd string) bool {
	if cwd == "" {
		return false
	}
	if n.agentDirBlocked(cwd) { // a blocked Agent folder (agentdirs.go)
		return true
	}
	return n.claudeDirBlocks(cwd)
}

// claudeDirBlocks: cwd is under a blocked Claude config folder (the claude_dirs_blocked part of cwdBlocked).
func (n *Node) claudeDirBlocks(cwd string) bool {
	d := n.cdirs
	if d == nil {
		return false
	}
	d.mu.Lock()
	blocked := d.blocked
	d.mu.Unlock()
	return n.dirMatches(cwd, blocked)
}

func (n *Node) blockedBy(dir, real, def, defReal string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	dir = n.expandClaudeDir(dir)
	if dir == def || (real != "" && real == defReal) {
		return false
	}
	if !claudeDirHasParent(dir) && !claudeDirHasParent(def) && filepath.Clean(dir) == filepath.Clean(def) {
		return false
	}
	// Either name of a linked home (a resolved spelling names it by its real path), as dirMatches compares.
	homeReal := realHome(n.home)
	return proto.DirPatternMatchedOn(dir, n.home, homeReal, patterns) != "" ||
		(real != "" && proto.DirPatternMatchedOn(real, n.home, homeReal, patterns) != "")
}

// reportableDirs: the found directories the hub may remember, those patterns do not block.
func (n *Node) reportableDirs(found, patterns []string) []string {
	var out []string
	def := n.expandClaudeDir(n.defaultClaudeDir())
	var defReal string
	if len(patterns) > 0 && len(found) > 0 {
		defReal, _ = filepath.EvalSymlinks(def)
	}
	for _, dir := range found {
		real, _ := filepath.EvalSymlinks(n.expandClaudeDir(dir))
		if !n.blockedBy(dir, real, def, defReal, patterns) {
			out = append(out, dir)
		}
	}
	return out
}

// setBlockedClaudeDirs takes the hub's blocked patterns (node.configure). The session list is rebuilt on its next
// read; directories found while blocked are reported once unblocked, so the hub remembers them again.
func (n *Node) setBlockedClaudeDirs(patterns []string) {
	d := n.cdirs
	if d == nil {
		return
	}
	patterns = proto.CleanClaudeDirPatterns(patterns)
	d.mu.Lock()
	before := d.blocked
	d.blocked = patterns
	found, report := slices.Clone(d.found), d.report
	d.mu.Unlock()
	if slices.Equal(before, patterns) {
		return
	}
	n.invalidateClaudeSearchDirsCache()
	offlineCache.Lock()
	offlineCache.at = time.Time{}
	offlineCache.Unlock()
	if report == nil {
		return
	}
	if now := n.reportableDirs(found, patterns); len(now) > len(n.reportableDirs(found, before)) {
		report(now)
	}
}

// claudeScanGOOS is the platform refreshClaudeDirs reads running claudes' directories on (tests set it).
var claudeScanGOOS = runtime.GOOS

func scannedConfigDir(goos, dir string) string { return mcpcatalog.ScannedConfigDir(goos, dir) }

func (n *Node) setKnownClaudeDirs(dirs []string) { n.setKnownClaudeDirsWithExplicit(dirs, nil) }

// setKnownClaudeDirsWithExplicit applies node.configure claude_dirs and optional explicit subset,
// re-reporting previously found directories missing from the manager's list after reconnect.
func (n *Node) setKnownClaudeDirsWithExplicit(dirs []string, explicit *[]string) {
	if n.cdirs == nil {
		return
	}
	missing := n.resident.StateDirty().MissingClaudeDirs(dirs)
	n.cdirs.mu.Lock()
	n.cdirs.known, n.cdirs.explicit, n.cdirs.explicitKnown = slices.Clone(dirs), nil, false
	if explicit != nil {
		n.cdirs.explicit, n.cdirs.explicitKnown = slices.Clone(*explicit), true
	}
	for _, d := range missing {
		if !slices.Contains(n.cdirs.found, d) {
			n.cdirs.found = append(n.cdirs.found, d)
		}
	}
	blocked, report := n.cdirs.blocked, n.cdirs.report
	n.cdirs.mu.Unlock()
	n.invalidateClaudeSearchDirsCache()
	if report != nil {
		if resend := n.reportableDirs(missing, blocked); len(resend) > 0 {
			report(resend)
		}
	}
}

func (n *Node) refreshClaudeDirs() bool { return n.refreshClaudeDirsOnce(false, nil) }
func (n *Node) refreshClaudeDirsForExpiration(generation uint64) {
	n.refreshClaudeDirsOnce(true, &generation)
}

func (n *Node) refreshClaudeDirsOnce(force bool, afterGeneration *uint64) (scanned bool) {
	if n.sessionScope != nil {
		return false
	}
	d := n.cdirs
	if d == nil {
		return false
	}
	d.mu.Lock()
	if d.scanning {
		d.mu.Unlock()
		return false
	}
	d.mu.Unlock()
	d.scanMu.Lock()
	defer d.scanMu.Unlock()
	d.mu.Lock()
	if d.scanning {
		d.mu.Unlock()
		return false
	}
	if !force && time.Since(d.scanned) < claudeScanEvery {
		d.mu.Unlock()
		return false
	}
	if afterGeneration != nil && d.scanGeneration != *afterGeneration {
		d.mu.Unlock()
		return false
	}
	d.scanned = time.Now()
	d.scanning = true
	d.scanFresh = false
	d.scanComplete = false // discovery during the scan must not take the previous result for this one
	scan := d.scan
	scanChecked := d.scanChecked
	scanCheckedFresh := d.scanCheckedFresh
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.scanning = false
		d.mu.Unlock()
	}()
	var envs map[int]procEnv
	var complete bool
	switch {
	case scan != nil: // a test's process table is complete by construction
		envs, complete = scan(), true
	case force:
		if scanCheckedFresh != nil {
			envs, complete = scanCheckedFresh()
		} else {
			envs, complete = scanClaudeProcessesCheckedFresh()
		}
	case scanChecked != nil:
		envs, complete = scanChecked()
	default:
		envs, complete = scanClaudeProcessesChecked()
	}
	byPID := map[int]string{}
	defaultPIDs := map[int]bool{}
	for pid, e := range envs {
		if e.ConfigDir != "" {
			byPID[pid] = scannedConfigDir(claudeScanGOOS, e.ConfigDir)
		} else {
			defaultPIDs[pid] = true
		}
	}
	d.mu.Lock()
	d.byPID = byPID
	d.defaultPIDs = defaultPIDs
	d.mu.Unlock()
	// Which session each claude runs: its sessions/<pid>.json (found through the directory just scanned).
	bySession := map[string]procEnv{}
	runs := map[string]claudeRun{}
	twice := map[string]bool{}
	defDir := n.defaultClaudeDir()
	for pid, e := range envs {
		launcher := e.BaseURL != "" || e.Model != "" || e.ConfigDir != "" || e.Settings != "" || e.FastUnavailable || e.Vertex
		if !launcher && !e.Cmd {
			continue
		}
		filePID := pid
		if inner := procInnerNSPID(pid); inner > 0 {
			filePID = inner
		}
		dir := byPID[pid]
		if dir == "" {
			dir = defDir
		}
		sf := n.claudeSessionFileIn(dir, filepath.Join("sessions", strconv.Itoa(filePID)+".json"))
		var id, cwd string
		if sf != "" {
			if st, err := os.Stat(sf); err == nil && st.Size() <= claudeFileMaxBytes {
				if p, ok := n.cfiles.parse(sf, st); ok {
					id, cwd = p.SessionID, p.Cwd
				}
			}
		}
		if id == "" {
			id = e.SessionID
		}
		if id == "" {
			continue
		}
		if e.Settings != "" {
			e.Settings = resolveSessionSettingsPath(e.Settings, cwd, n.home)
		}
		if launcher {
			bySession[id] = e
		}
		if e.Cmd {
			_, twice[id] = runs[id]
			runs[id] = claudeRun{PID: pid, Start: procStartMark(pid), MCPConfig: e.MCPConfig}
		}
	}
	for id, two := range twice {
		if two { // two claudes have it open: which one is it is not for the scan to say
			delete(runs, id)
		}
	}
	// Another Persona's claudes (#22961): its node lists their conversations to its own hub. Told before the lock, as
	// it may stat.
	own, others := n.lazyOwnPersona(), map[string]bool{}
	for _, dir := range byPID {
		if otherPersonaProfile(dir, own) {
			others[dir] = true
		}
	}
	d.mu.Lock()
	d.bySession = bySession
	d.runs = runs
	d.scanComplete = complete
	d.scanGeneration++
	d.scanFresh = force
	var added []string
	for _, dir := range byPID {
		if others[dir] {
			continue
		}
		if !slices.Contains(d.found, dir) {
			d.found = append(d.found, dir)
			added = append(added, dir)
		}
	}
	found, report := slices.Clone(d.found), d.report
	blocked := d.blocked
	d.mu.Unlock()
	n.resident.StateDirty().RecordFoundClaudeDirs(found)
	if report != nil && len(n.reportableDirs(added, blocked)) > 0 {
		report(n.reportableDirs(found, blocked))
	}
	return true
}

// sessionEnv is the scanned environment of the live claude running session id. It returns false when the scan
// found no launcher or fast-mode information for the session.
func (n *Node) sessionEnv(id string) (procEnv, bool) {
	d := n.cdirs
	if d == nil {
		return procEnv{}, false
	}
	n.refreshClaudeDirs()
	d.mu.Lock()
	defer d.mu.Unlock()
	e, ok := d.bySession[id]
	return e, ok
}

// sessionRun is the live claude running session id as the last scan saw it (false when none was seen, two were, or the
// scan cannot read command lines here).
func (n *Node) sessionRun(id string) (claudeRun, bool) {
	d := n.cdirs
	if d == nil {
		return claudeRun{}, false
	}
	n.refreshClaudeDirs()
	d.mu.Lock()
	defer d.mu.Unlock()
	r, ok := d.runs[id]
	return r, ok
}

// envVarRe matches NAME=value in a NUL- (/proc/<pid>/environ) or space-separated (ps -E) environment.
func envVarRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[\x00\s])` + name + `=([^\x00\s]+)`)
}

func claudeEnvFlag(value string) bool { return mcpcatalog.EnvFlag(value) }

// parseProcEnv is the node symbol the scan and white-box tests call; the parser core lives in agentexec/claude.
func parseProcEnv(env string) procEnv { return claude.ParseProcEnv(env) }

// scanClaudeProcesses maps this user's running claude processes to the variables procEnv keeps from their
// environment and command line. Linux and macOS read the environment of the claudes in the shared walk of this user's
// processes (userProcesses: /proc, or macOS's process table), and nobody else's; Windows reads the process table
// (scanClaudeProcessesOS). Windows keeps
// no command line, and so leaves out the processes that set none of the variables (default directory and endpoint):
// how the start's --mcp-config path reaches claude through PowerShell and Git Bash is not verified, and a different
// spelling would list every Agent off its launcher (offlauncher.go).
func scanClaudeProcesses() map[int]procEnv {
	out, _ := scanClaudeProcessesChecked()
	return out
}

// scanClaudeProcessesChecked is scanClaudeProcesses and whether it read the complete process set: every process of this
// user, every command line, and the environment of every claude. Discovery may omit an expired temporary root only
// when this is true; a failure to tell must keep the root. A process that exited while being read does not make the
// scan incomplete unless a Windows PEB/command-line read was short or unparseable; that result stays incomplete rather
// than treating an unknown process as evidence that no live Claude uses a root.
func scanClaudeProcessesChecked() (map[int]procEnv, bool) {
	return scanClaudeProcessesCheckedMode(false)
}

// scanClaudeProcessesCheckedFresh bypasses the shared process snapshot (Linux, macOS). Discovery calls it immediately before
// hiding a temporary root; otherwise a process that started after that snapshot but before discovery could still be
// missed for the snapshot's ten-second lifetime.
func scanClaudeProcessesCheckedFresh() (map[int]procEnv, bool) {
	return scanClaudeProcessesCheckedMode(true)
}

func scanClaudeProcessesCheckedMode(fresh bool) (map[int]procEnv, bool) {
	out := map[int]procEnv{}
	if runtime.GOOS == "windows" {
		return scanClaudeProcessesOSChecked()
	}
	if procs, complete, ok := userProcessArgv(fresh); ok {
		for pid, argv := range procs {
			if !isClaudeCmd(argv) {
				continue // read no environments of other processes
			}
			env, err := readProcEnviron(pid)
			if err != nil {
				if !os.IsNotExist(err) { // exited since the walk is fine; unreadable is not
					complete = false
				}
				continue
			}
			pe := parseProcEnv(env)
			pe.Cmd, pe.MCPConfig = true, claudeMCPConfigs(argv)
			if !argsHasPrintFlag(argv) {
				pe.SessionID = argvSessionID(argv)
			}
			if s := claudeSettingsFlag(argv); s != "" {
				pe.Settings = resolveProcSettingsPath(s, procCwd(pid))
			}
			out[pid] = pe
		}
		return out, complete
	}
	return scanClaudeProcessesPS()
}

// scanClaudeProcessesPS is the scan from `ps -E`, which prints every process of the user with its environment: what
// macOS runs when its process table cannot be listed in-process (userProcessArgv).
func scanClaudeProcessesPS() (map[int]procEnv, bool) {
	out := map[int]procEnv{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "ps", "-E", "-ww", "-o", "pid=,command=", "-U", strconv.Itoa(os.Getuid())).Output()
	if err != nil {
		return out, false
	}
	return parsePSEnvChecked(string(b))
}

// parsePSEnv reads `ps -E -o pid=,command=` output: the command line is followed by the environment. The pure parse
// lives in agentexec/claude; this wrapper keeps the node's per-pid cwd resolution of a relative --settings value.
func parsePSEnv(s string) map[int]procEnv {
	out, _ := parsePSEnvChecked(s)
	return out
}

// parsePSEnvChecked is parsePSEnv and whether every non-empty line was a process line. A line ps printed but this
// parser could not identify may have been a claude, so the caller must keep roots rather than omit them.
func parsePSEnvChecked(s string) (map[int]procEnv, bool) {
	out, complete := claude.ParsePSEnvChecked(s)
	for pid, pe := range out {
		if pe.Settings != "" {
			pe.Settings = resolveProcSettingsPath(pe.Settings, procCwd(pid))
			out[pid] = pe
		}
	}
	return out, complete
}

// isClaudeCmd: the command line runs Claude Code — its native binary, or its script under node / bun. The classifier
// lives in the agentexec/claude core; the node keeps the symbol as a thin wrapper because process scans across
// platform files call it.
func isClaudeCmd(argv []string) bool { return claude.IsClaudeCmd(argv) }

func claudeSettingsFlag(argv []string) string { return mcpcatalog.SettingsFlag(argv) }

func psSettingsFlag(line string) string { return mcpcatalog.PSSettingsFlag(line) }

// procCwd returns the live process's working directory on Linux via /proc/<pid>/cwd, or "" when unavailable.
func procCwd(pid int) string {
	if runtime.GOOS != "linux" || pid <= 0 {
		return ""
	}
	cwd, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		return ""
	}
	return cwd
}

func resolveProcSettingsPath(path, cwd string) string {
	return mcpcatalog.ResolveProcSettingsPath(path, cwd)
}

func resolveSessionSettingsPath(path, cwd, home string) string {
	resolved := resolveProcSettingsPath(path, cwd)
	if resolved == "" {
		return ""
	}
	return canonicalSettingsPath(resolved, home)
}

// listClaudeDirs: every config directory the node knows of (default, found in running claudes, from the hub),
// existing, each once, blocked ones marked: what the settings page offers to block and unblock.
func (n *Node) listClaudeDirs() []proto.ClaudeDir {
	resolve := n.claudeDirResolver()
	discovery := n.discoverClaudeDirState(resolve)
	snapshot := discovery.snapshot
	type cand struct{ dir, source string }
	cands := []cand{{n.defaultClaudeDir(), "default"}}
	running := map[string]int{}
	for _, f := range snapshot.candidates {
		if f.sources["found"] || f.sources["known"] {
			cands = append(cands, cand{f.dir, "found"}) // the hub tells config ones apart
		}
	}
	for _, dir := range snapshot.byPID {
		if real, err := resolve(n.expandClaudeDir(dir)); err == nil {
			running[real]++
		}
	}
	var out []proto.ClaudeDir
	var seen []string
	for i, c := range cands {
		real, err := resolve(n.expandClaudeDir(c.dir))
		if err != nil || slices.Contains(seen, real) {
			continue
		}
		if _, expired := discovery.expired[real]; expired {
			continue
		}
		seen = append(seen, real)
		files, _ := filepath.Glob(filepath.Join(real, "projects", "*", "*.jsonl"))
		r := running[real]
		if i == 0 {
			r = 0 // claudes without CLAUDE_CONFIG_DIR are not scanned: unknown
		}
		out = append(out, proto.ClaudeDir{Path: c.dir, Default: i == 0, Blocked: i > 0 && n.claudeDirBlocked(c.dir, real),
			Source: c.source, Running: r, Sessions: len(files)})
	}
	return out
}
