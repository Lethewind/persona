package usageledger

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

// OpenFunc opens a file. It is a type alias (not a defined type) so the leaf
// ports match the concrete node/usagezst signatures exactly.
type OpenFunc = func(string) (*os.File, error)

// Source is the ledger's narrow view of usagemeter/local.UsageSource. The node
// adapters satisfy it structurally; the leaf cannot import usagemeter/local
// because that package transitively imports internal/node.
type Source interface {
	Agent() string
	Paths(since time.Time) []string
	Session(path string) string
	Parser() tokenuse.Parser
	StartDir(path string, headCwd func(string) string) string
}

// ZstEngine is the compressed-rollout engine the ledger needs from the frozen
// internal/node/usagezst package, bound by the node root.
type ZstEngine interface {
	IsZst(path string) bool
	DefaultCacheLimit() int
	NewBackfillBudget(limit int) Budget
	NewBackfillState(budget Budget) BackfillState
	StartOffsetFrom(path string, size int64, cutoff time.Time, small int64) (off, probed int64)
	StreamLive(path string, size int64, open OpenFunc, eachLine func(io.Reader, func([]byte)) int64, fn func([]byte)) (int64, bool)
	FirstTime(b []byte) time.Time
	FirstCwd(b []byte) string
	HeadCwd(path string, open OpenFunc, headMost int) string
	ReadHead(ctx context.Context, path string, open OpenFunc, buf []byte,
		wrap func(io.Reader) io.Reader, onPlainRead func(int)) (time.Time, string)
}

// Budget bounds future-week records stashed across one backfill run.
type Budget any

// BackfillState is one compressed rollout's single-pass cross-week state.
type BackfillState interface {
	CachedDir() (string, bool)
	SetDir(dir string)
	ScanSlice(ctx context.Context, path string, compressedSize int64, open OpenFunc,
		wrap func(io.Reader) io.Reader, eachLine func(io.Reader, func([]byte) bool) int64,
		parseLine func([]byte) (tokenuse.Record, bool), emit func(tokenuse.Record),
		start, end, horizon time.Time, pastLimit int) (int64, error)
}

// SQLQuery runs a SQLite JSON query through the node's sqlite3 wrapper.
type SQLQuery func(ctx context.Context, db, query string, into any) error

// HostPorts are the host effects the ledger needs. The node root binds the
// package Host once; leaf tests may substitute fields.
type hostPorts struct {
	Open        OpenFunc
	Zst         ZstEngine
	SQL         SQLQuery
	FileStamp   func(path string) string
	RealPath    func(string) string
	GitTimed    func(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error)
	LoadAverage func() float64
	TempRoots   func() []string
	// CodexSource maps a rollout path to its registry public source id.
	CodexSource func(path, legacy string) string
}

// path is one listed file with its stat and owning source; Path is its alias.
type path struct {
	Path   string
	Stat   os.FileInfo
	Source Source
}

// Host is the process-wide binding. The node root sets it during construction.
var Host HostPorts

func openFile(path string) (*os.File, error) {
	if Host.Open != nil {
		return Host.Open(path)
	}
	return os.Open(path)
}

func realPath(p string) string {
	if Host.RealPath != nil {
		return Host.RealPath(p)
	}
	return p
}
