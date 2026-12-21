package node

import (
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// One-shot Claude Code (`claude -p`) transcript detection and the owner-line program classification live in
// agentexec/claude/runflow_w9b.go. This file keeps the node size/mtime cache, the Node state gates and the exact
// symbols white-box tests and callers depend on. The full placement rationale travels with the sink cores.

const (
	oneShotTail          = claude.OneShotTail
	oneShotLastReach     = claude.OneShotLastReach
	firstEntrypointReach = claude.FirstEntrypointReach
)

type entrypointMark struct {
	size        int64
	mtime       time.Time
	first, last string
}

// entrypoints is the process-long size/mtime cache behind transcriptEntrypoints. It stays in node because tests and
// the scan flows share this package-level book; only the pure file parsing moved to the sink.
var entrypoints = struct {
	sync.Mutex
	byPath map[string]entrypointMark
}{byPath: map[string]entrypointMark{}}

// transcriptEntrypoints are the first and last entrypoints of transcript p ("" where none is within reach); read again
// only when the file changed.
func transcriptEntrypoints(p string, st os.FileInfo) (first, last string) {
	entrypoints.Lock()
	m, ok := entrypoints.byPath[p]
	entrypoints.Unlock()
	if ok && m.size == st.Size() && m.mtime.Equal(st.ModTime()) {
		return m.first, m.last
	}
	first, last = readEntrypoints(p, st.Size())
	entrypoints.Lock()
	if len(entrypoints.byPath) > 20000 { // gone transcripts' marks: start over rather than keep them forever
		clear(entrypoints.byPath)
	}
	entrypoints.byPath[p] = entrypointMark{st.Size(), st.ModTime(), first, last}
	entrypoints.Unlock()
	return first, last
}

func readEntrypoints(p string, size int64) (first, last string) {
	return claude.ReadEntrypoints(p, size)
}

func readFirstEntrypoint(r io.Reader, reach int64) string {
	return claude.ReadFirstEntrypoint(r, reach)
}

// personaProjectDirs are the names Claude Code gives the projects of sessions started under Persona's state directory —
// its path, and its resolved path when links lead there, with every character but letters and digits as "-" — each
// followed by "-": a prefix of any directory under it.
func (n *Node) personaProjectDirs() []string {
	var dirs []string
	for _, dir := range []string{identity.DataDir(n.home), filepath.Join(n.home, ".persona"), filepath.Join(n.home, compat.StateDir)} {
		dirs = append(dirs, dir, realPath(dir))
	}
	return claude.PersonaProjectPrefixes(dirs)
}

// oneShotRun: the transcript at p (in project directory base) is a program's one-shot run of Claude Code that the offline
// list leaves out (see the sink rationale).
func (n *Node) oneShotRun(id, base, p string, st os.FileInfo, persona []string) bool {
	if claude.HasPersonaProjectPrefix(base, persona) {
		return false // started under Persona's state directory
	}
	if n.state != nil {
		if n.state.isLoading() {
			return false // which sessions the node keeps state for is not known yet
		}
		if _, ok := n.state.get(id); ok {
			return false // the node started or drove it
		}
	}
	first, last := transcriptEntrypoints(p, st)
	return claude.OneShotPair(first, last)
}

// oneShotIsProgram reports whether a line a one-shot run wrote is a program's prompt (ownerlines.go, #29255). The
// source/row/prefix exceptions are the sink classification; the node adds its live state book gate.
func (n *Node) oneShotIsProgram(s *proto.Session, p string, unlisted, forked map[string]bool, persona []string) bool {
	if !claude.ClassifyOneShotProgram(s, p, unlisted, forked, persona) {
		return false
	}
	if n.state != nil {
		if n.state.isLoading() {
			return false
		}
		if _, ok := n.state.get(s.SessionID); ok {
			return false
		}
	}
	return true
}
