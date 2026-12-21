package node

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

// A Unix control endpoint whose app-server never came up is not dialled every 5 s for good (#2439): discovered
// endpoints are never forgotten (the manager keeps them in the inventory it gives back), and each failed attempt
// ended in a whole session list for the manager. While its socket looks the same it waits 5, 10, 20, 40 s, then
// 60 s between attempts; any change to the socket (it appears, is replaced, its directory or alias target changes)
// is tried at once, so a restarted app-server is joined as fast as before. WebSocket endpoints keep the 5 s retry.
// codexRetrySlack: runCodex's calls come every 5 s, later by its own work in between; an attempt due within half
// a tick goes with this call rather than the next. The schedule and slack live in agentexec/codex policy.
const codexRetrySlack = codex.RetrySlack

// codexSlowRetry is one slow-read thread's attempt stamp inside a codexRemote
// refresh book (codex_remote.go). It is a node-local value, unrelated to the
// registry endpoint retry schedule that moved to codexdaemon.RetryBook.
type codexSlowRetry struct {
	at    time.Time // when the last read attempt ended
	fails int
}

// codexRetryWait is how long after an attempt the next goes, fails attempts in a row having failed. The schedule
// lives in agentexec/codex so it is covered by standalone tests.
func codexRetryWait(fails int) time.Duration { return codex.RetryWait(fails) }

// retryDue: spec may be dialled at now, its socket looking like print. Callers hold r.mu.
func (r *codexRegistry) retryDue(spec proto.CodexServer, now time.Time, print string) bool {
	return r.retryBook.Due(spec.ID, spec, now, print)
}

// attempted: spec is being dialled from now, its socket looking like print. Callers hold r.mu.
func (r *codexRegistry) attempted(spec proto.CodexServer, now time.Time, print string) {
	r.retryBook.Begin(spec.ID, spec, now, print)
}

// attemptEnded: the connection to spec ended; reached: its handshake had gone through. Callers hold r.mu.
func (r *codexRegistry) attemptEnded(spec proto.CodexServer, reached bool) {
	r.retryBook.End(spec.ID, spec, reached)
}

// codexEndpointPrint is how a Unix control endpoint's socket looks now: its directory and the path, and for an alias
// (codexSocketPath) the link's target and the target's directory, each as missing or its inode, mode and mtime. ""
// for any other endpoint.
func codexEndpointPrint(endpoint string) string {
	path, ok := strings.CutPrefix(endpoint, "unix://")
	if !ok || path == "" {
		return ""
	}
	var b strings.Builder
	look := func(p string) {
		st, err := os.Lstat(p)
		if err != nil {
			b.WriteString("-|")
			return
		}
		b.WriteString(strconv.FormatUint(fileInode(st), 10))
		b.WriteByte('/')
		b.WriteString(strconv.FormatUint(uint64(st.Mode()), 8))
		b.WriteByte('/')
		b.WriteString(strconv.FormatInt(st.ModTime().UnixNano(), 10))
		b.WriteByte('|')
	}
	look(filepath.Dir(path))
	look(path)
	if target, err := os.Readlink(path); err == nil {
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		b.WriteString(target)
		b.WriteByte('|')
		look(filepath.Dir(target))
		look(target)
	}
	return b.String()
}
