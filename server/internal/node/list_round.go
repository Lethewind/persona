package node

import (
	"errors"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// listRound is one session-list rebuild: what its sources share, and each source's own facts of the rebuild, which only
// that source reads and writes. A nil round, or a source's nil facts, look everything up each time.
type listRound struct {
	fs       *listFS
	rollouts *rolloutRound
	codex    *codexRound
	claude   *claudeRound
	agy      *agyRound

	inventory localext.ContextInventory
	// persona is ownPersonaOf, built once per rebuild (#22961).
	persona *ownPersona
	guests  sessionassistant.GuestDirMemo
	// runtimes is the runtime session each Codex thread is listed as (runtimecodex.go); the list has that row, so the
	// thread's own is left out and its subagents hang off the session.
	runtimes    map[string]codexClaim
	runtimeRows map[string]*proto.Session
	// runtimeSnap captures unlisted runtime state and initial-list generation atomically with appendSessions.
	runtimeSnap runtimeListSnapshot
	// assistantRoutes memoizes assistantSessionRoute within one rebuild.
	assistantRoutes map[string]assistantRouteMemo
	// agentKinds maps a listed session id to its row's agent kind, so transcript lookup can skip a TRAE probe.
	agentKinds map[string]string
}

type assistantRouteMemo struct {
	assistant bool
	cwd       string
}

func newListRound() *listRound {
	fs := &listFS{
		real: map[string]string{}, stats: map[string]codexStat{},
		evalPath: filepath.EvalSymlinks, statPath: os.Stat,
	}
	rollouts := &rolloutRound{fs: fs, unavailableHomes: map[string]string{}, refreshingHomes: map[string]bool{},
		rolloutSnapshots: map[string]*rolloutSnapshot{}, paginated: map[string]map[string]appdb.Thread{},
		looks: map[string]*missLook{}, titles: map[string]*codexhistory.TitleSnapshot{}}
	codex := &codexRound{rollouts: rollouts, unavailable: map[string]bool{}, liveRows: map[string]proto.Session{},
		desktop: map[string]bool{}, desktopQueue: map[string]string{}, desktopRun: map[string]bool{}, apps: map[string]*codexAppState{},
		checkedRolloutPaths: map[string]bool{}, writerLockDirs: map[string]writerLockDirEntry{}}
	return &listRound{fs: fs, rollouts: rollouts, codex: codex, claude: &claudeRound{}, agy: &agyRound{}}
}

func (n *Node) newPollRound() *listRound {
	p := newListRound()
	if nodekit.PollExistsOn {
		p.fs.pollExists = &n.pollExists
		p.fs.pollExistsAt = time.Now()
		p.fs.lstatPath = os.Lstat
		p.fs.pollDirNames = &n.pollDirNames
		p.fs.readDirNames = nodekit.ReadDirNames
	}
	return p
}

// parts are the parts of p, all nil without a round.
func (p *listRound) parts() *listRound {
	if p == nil {
		return &listRound{}
	}
	return p
}

func (p *listRound) files() *listFS              { return p.parts().fs }
func (p *listRound) rolloutFacts() *rolloutRound { return p.parts().rollouts }
func (p *listRound) codexFacts() *codexRound     { return p.parts().codex }
func (p *listRound) claudeFacts() *claudeRound   { return p.parts().claude }
func (p *listRound) agyFacts() *agyRound         { return p.parts().agy }

// runtimeOf is the runtime session that names Codex thread as its conversation; the zero claim when none does.
func (p *listRound) runtimeOf(thread string) codexClaim {
	if p == nil || thread == "" {
		return codexClaim{}
	}
	return p.runtimes[thread]
}

// knownNonTraexAgent reports whether this pass's list row for id is an agent other than TRAE, so a fresh cached
// transcript path needs no TRAE database probe. A nil pass or an id the pass did not tag answers false and preserves
// the probe, keeping every caller without list agent knowledge on the original lookup order.
func (p *listRound) knownNonTraexAgent(id string) bool {
	if p == nil || p.agentKinds == nil {
		return false
	}
	kind := p.agentKinds[id]
	return kind != "" && kind != traexAgent
}

// ownPersona is n.ownPersonaOf, built once per pass (it follows links).
func (p *listRound) ownPersona(n *Node) ownPersona {
	if p == nil {
		return n.ownPersonaOf()
	}
	if p.persona == nil {
		homeReal := n.codexHomeAlias.Resolve(n.home, time.Now(), realHome)
		o := ownPersonaWithHome(n.home, homeReal, p.files(), sessionassistant.GuestPathFold(), n.dir, identity.DataDir(n.home))
		p.persona = &o
	}
	return *p.persona
}

// listFS is the filesystem evidence one session-list rebuild shares across every source: resolved paths, stats,
// directory reads and the poll caches. The list is rebuilt every second; with a few hundred rollouts each thread used
// to resolve its directory's symlinks and stat its rollout several times. The shared evidence is looked up once for
// the whole rebuild, while the node's longer-lived caches serve polling. A nil round looks everything up each time.
type listFS struct {
	evalPath  func(string) (string, error)
	stats     map[string]codexStat // exact path → file metadata or lookup error for this rebuild
	statPath  func(string) (os.FileInfo, error)
	lstatPath func(string) (os.FileInfo, error)
	real      map[string]string // path → realPath
	links     map[string]listPathLinks
	// pollExists is the node-wide existence cache used by polling passes; nil for fresh checks.
	pollExists   *nodekit.PollExistsCache
	pollExistsAt time.Time
	pollDirNames *nodekit.PollDirNamesCache
	readDirNames func(string) ([]string, error)
	diskNames    localpath.DiskNames
}

type codexStat struct {
	info os.FileInfo
	err  error
}

type listPathLinks struct {
	real string
	err  error
}

func (p *listFS) realPath(path string) string {
	if p == nil {
		return realPath(path)
	}
	real, ok := p.real[path]
	if !ok {
		real = realPathIn(path, p)
		p.real[path] = real
	}
	return real
}

// Share the filesystem result without sharing the callers' different fallbacks for missing paths.
func (p *listFS) evalSymlinks(path string) (string, error) {
	if p == nil {
		return filepath.EvalSymlinks(path)
	}
	links, ok := p.links[path]
	if !ok {
		links.real, links.err = p.evalPath(path)
		if p.links == nil {
			p.links = make(map[string]listPathLinks)
		}
		p.links[path] = links
	}
	return links.real, links.err
}

func (p *listFS) stat(path string) (os.FileInfo, error) {
	if p == nil {
		return os.Stat(path)
	}
	st, ok := p.stats[path]
	if !ok {
		st.info, st.err = p.statPath(path)
		p.stats[path] = st
	}
	return st.info, st.err
}

// pathPresence reports the directory bit and any lookup error. The rollout and App history lookups accept any
// successful stat, while a known transcript path must be a non-directory.
func (p *listFS) pathPresence(path string) (isDir bool, err error) {
	if p != nil && p.pollExists != nil {
		if _, seen := p.stats[path]; !seen {
			dir, missing := p.settledPollParent(path)
			if missing {
				return false, os.ErrNotExist
			}
			if dir != nil {
				return p.pollExists.PathPresence(path, dir, p.pollExistsAt, p.lstatPath, p.stat, func(info os.FileInfo) {
					p.stats[path] = codexStat{info: info}
				})
			}
		}
	}
	info, err := p.stat(path)
	return err == nil && info.IsDir(), err
}

// settledPollParent returns a directory eligible for caching, or reports a missing parent for this pass alone.
func (p *listFS) settledPollParent(path string) (os.FileInfo, bool) {
	// Splitting a relative or unclean path could check a different directory than the kernel would traverse.
	if !nodekit.CleanAbsolutePollPath(path) {
		return nil, false
	}
	dir, err := p.stat(nodekit.PollParentDir(path))
	if err != nil || !dir.IsDir() {
		return nil, errors.Is(err, os.ErrNotExist)
	}
	if !nodekit.SettledFileInfo(dir, p.pollExistsAt) {
		return nil, false
	}
	return dir, false
}

// archiveStat returns FileInfo for a compressed Codex rollout archive (.jsonl.zst), reusing settled regular-file
// metadata from pollExists across polling passes while falling back to pass.stat for plain .jsonl and unsettled paths.
func (p *listFS) archiveStat(path string) (os.FileInfo, error) {
	if p == nil || p.pollExists == nil || !strings.HasSuffix(path, ".jsonl.zst") {
		return p.stat(path)
	}
	if st, seen := p.stats[path]; seen {
		return st.info, st.err
	}
	dir, missing := p.settledPollParent(path)
	if missing {
		p.stats[path] = codexStat{err: os.ErrNotExist}
		return nil, os.ErrNotExist
	}
	if dir != nil {
		info, err := p.pollExists.ArchiveStat(path, dir, p.pollExistsAt, p.lstatPath, p.stat)
		if info != nil || errors.Is(err, os.ErrNotExist) {
			p.stats[path] = codexStat{info: info, err: err}
		}
		return info, err
	}
	return p.stat(path)
}

// dirNames lists sorted entry names, including any read before an error. Treat the returned slice as read-only.
// Directory stamps can validate the list of names only. File metadata and contents need their own lookups.
func (p *listFS) dirNames(dir string) ([]string, error) {
	stat, read := os.Stat, nodekit.ReadDirNames
	var cache *nodekit.PollDirNamesCache
	var at time.Time
	if p != nil && p.pollExists != nil {
		stat, read, cache, at = p.stat, p.readDirNames, p.pollDirNames, p.pollExistsAt
	}
	return cache.DirNames(dir, at, stat, read)
}
