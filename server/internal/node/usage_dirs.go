package node

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usageledger"
)

// Project-directory resolution moved to agentexec/usageledger. The root keeps
// the *Node key/session wrappers and the connection-scoped handle; the pure
// remote/config/temp rules are leaf functions aliased below.

const (
	usageDirConfigMost = usageledger.DirConfigMost
	usageDirHeadMost   = usageledger.DirHeadMost
	usageDirGitWait    = usageledger.DirGitWait
	usageProjectTemp   = usageledger.ProjectTemp
)

type (
	usageDirs = usageledger.DirBook
)

func newUsageDirs(home string) *usageDirs { return usageledger.NewDirBook(home) }

var usageTempRoots = usageledger.TempRoots

func init() {
	// The leaf's temp-root scan must observe test overrides of the root seam.
	usageledger.TempRoots = func() []string { return usageTempRoots() }
}

func usageTempRoot(path string) string { return usageledger.TempRoot(path) }
func usageTempDir(path string) bool    { return usageledger.TempDir(path) }
func homeRelative(path, home string) string {
	return usageledger.HomeRelative(path, home)
}
func usageHost(h string) bool            { return usageledger.HostName(h) }
func usageSegment(s string) bool         { return usageledger.Segment(s) }
func gitConfigOf(worktree string) string { return usageledger.GitConfigOf(worktree) }
func rootCommit(ctx context.Context, worktree string) string {
	return usageledger.RootCommit(ctx, worktree)
}

// headCwd reads the first cwd of a transcript head through the bound zst port.
func headCwd(path string) string {
	return usageledger.Host.Zst.HeadCwd(path, usageOpen, usageDirHeadMost)
}

// usageDirsOn is the connection's resolver while its manager keeps directories.
type usageDirsOn struct{ p atomic.Pointer[usageDirs] }

func (o *usageDirsOn) get() *usageDirs { return o.p.Load() }

// usageDirKey names a bucket directory from the node home.
func (n *Node) usageDirKey(cwd string, temps bool) string {
	return usageledger.DirKey(cwd, n.home, temps)
}

// usageTempKey reports whether a bucket directory is temporary.
func (n *Node) usageTempKey(dir string) bool {
	return usageledger.TempKey(dir, n.home)
}

// usageKeepsDirs asks the manager for directory attribution features.
func (n *Node) usageKeepsDirs(ctx context.Context) (keeps, temps, sessions bool) {
	if n.peer == nil {
		return false, false, false
	}
	var out struct {
		Dirs     bool `json:"dirs"`
		TempDirs bool `json:"temp_dirs"`
		Sessions bool `json:"sessions"`
	}
	cctx, cancel := context.WithTimeout(ctx, backfillCall)
	defer cancel()
	if n.peer.Call(cctx, "usage.features", map[string]any{}, &out) != nil || !out.Dirs {
		return false, false, false
	}
	return true, out.TempDirs, out.Sessions
}

// meterDirs wires the meter's directory attribution ports.
func (n *Node) meterDirs(m *usageMeter, dirs *usageDirs) {
	m.Dirs = dirs
	fileDir := n.usageFileDirs(dirs.Temps)
	m.FileDir = func(f usagePath) string {
		dir := fileDir(f)
		dirs.Want(dir)
		return dir
	}
	m.RecordDir = func(q usageledger.Query, session string) string {
		dir := n.usageSessionDir(session, q.Dir(session), dirs.Temps)
		dirs.Want(dir)
		return dir
	}
}

// usageFileDirs names where a usage file's session started, cached per session.
func (n *Node) usageFileDirs(temps bool) func(usagePath) string {
	sessions := map[string]string{}
	return func(f usagePath) string {
		session := f.Source.Session(f.Path)
		key := f.Source.Agent() + "\x00" + session
		if dir, ok := sessions[key]; ok && session != "" {
			return dir
		}
		dir := n.usageSessionDir(session, f.Source.StartDir(f.Path, headCwd), temps)
		sessions[key] = dir
		return dir
	}
}

// usageSessionDir is where a session started: Persona's state, else its record.
func (n *Node) usageSessionDir(session, recorded string, temps bool) string {
	if session != "" {
		if st, ok := n.state.get(session); ok && st.Cwd != "" {
			return n.usageDirKey(st.Cwd, temps)
		}
	}
	return n.usageDirKey(recorded, temps)
}

// Compile-time anchor for the time import used by the timeout constant.
var _ = time.Second
