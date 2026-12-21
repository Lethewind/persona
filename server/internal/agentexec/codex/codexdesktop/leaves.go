package codexdesktop

import (
	"bufio"
	"container/list"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex"
	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexlivetools"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

// newUUID returns a random RFC 4122 version 4 UUID string.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// validID reports whether id is a valid Persona/Codex session identifier.
func validID(id string) bool { return nodeclient.ValidSessionID(id) }

// rpcCode extracts the code from an *rpc.Error, or "".
func rpcCode(err error) string {
	var e *rpc.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// eachLineBack scans complete lines backward from a reader-at.
func eachLineBack(r io.ReaderAt, lo, hi int64, maxLine int, fn func([]byte) bool) int64 {
	return codexlivetools.BackwardLines(r, lo, hi, maxLine, fn)
}

// canonicalCodexHome canonicalizes a Codex home against base without a list
// pass cache.
func canonicalCodexHome(home, base string) string {
	return codexhome.CanonicalHome(home, base, nil)
}

func codexSourceID(home, raw, legacy string) string {
	return codexhome.SourceID(home, raw, legacy)
}

// envValue returns the value of k in an environment list.
func envValue(env []string, k string) string {
	for _, kv := range env {
		if strings.HasPrefix(kv, k+"=") {
			return kv[len(k)+1:]
		}
	}
	return ""
}

// withDirsAfter appends missing directories to a PATH list.
func withDirsAfter(path string, dirs []string) string {
	list := filepath.SplitList(path)
	for _, d := range dirs {
		if !slices.ContainsFunc(list, func(p string) bool { return p != "" && filepath.Clean(p) == d }) {
			list = append(list, d)
		}
	}
	return strings.Join(list, string(os.PathListSeparator))
}

// withoutEnv clones environ dropping the named keys (or prefixes with "*").
func withoutEnv(environ, clear []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		for _, c := range clear {
			if p, ok := strings.CutSuffix(c, "*"); ok && strings.HasPrefix(key, p) || key == c {
				return true
			}
		}
		return false
	})
}

// codexEffortLevels are the model-independent fallback reasoning levels.
var codexEffortLevels = codex.EffortLevels

// CodexModelEfforts is what model/list says about a model's efforts.
type CodexModelEfforts struct {
	levels []string
	def    string
	tiers  []proto.ServiceTier
}

// NewCodexModelEfforts builds the model effort descriptor from the model/list view.
func NewCodexModelEfforts(levels []string, def string, tiers []proto.ServiceTier) CodexModelEfforts {
	return CodexModelEfforts{levels: levels, def: def, tiers: tiers}
}

func readCodexModels(ctx context.Context, call func(context.Context, string, any, any) error) (map[string]CodexModelEfforts, error) {
	parsed, err := codex.ReadModels(ctx, call)
	if err != nil {
		return nil, err
	}
	models := make(map[string]CodexModelEfforts, len(parsed))
	for id, m := range parsed {
		models[id] = NewCodexModelEfforts(m.Levels(), m.Default(), m.Tiers())
	}
	return models, nil
}

func reconcileCodexEffort(meta CodexModelEfforts) string {
	return codex.ReconcileEffort(codex.NewModelEfforts(meta.levels, meta.def, meta.tiers))
}

// lru is a small generic least-recently-used cache.
type lru[K comparable, V any] struct {
	max   int
	items map[K]*list.Element
	order list.List
}

type lruItem[K comparable, V any] struct {
	key K
	val V
}

func newLRU[K comparable, V any](max int) *lru[K, V] {
	return &lru[K, V]{max: max, items: map[K]*list.Element{}}
}

func (c *lru[K, V]) get(k K) (V, bool) {
	el, ok := c.items[k]
	if !ok {
		var zero V
		return zero, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lruItem[K, V]).val, true
}

func (c *lru[K, V]) peek(k K) (V, bool) {
	el, ok := c.items[k]
	if !ok {
		var zero V
		return zero, false
	}
	return el.Value.(*lruItem[K, V]).val, true
}

func (c *lru[K, V]) put(k K, v V) {
	if el, ok := c.items[k]; ok {
		el.Value.(*lruItem[K, V]).val = v
		c.order.MoveToFront(el)
		return
	}
	c.items[k] = c.order.PushFront(&lruItem[K, V]{key: k, val: v})
	for c.max > 0 && c.order.Len() > c.max {
		c.removeOldest()
	}
}

func (c *lru[K, V]) delete(k K) {
	el, ok := c.items[k]
	if !ok {
		return
	}
	c.order.Remove(el)
	delete(c.items, k)
}

func (c *lru[K, V]) removeOldest() V {
	el := c.order.Back()
	c.order.Remove(el)
	item := el.Value.(*lruItem[K, V])
	delete(c.items, item.key)
	return item.val
}

// delivery seam aliases keep the moved call sites stable while routing to the
// typed delivery core. The moved refusal call sites all pass a nil payload;
// the variadic ...any keeps the engine free of untyped payload maps.
const deliveredNone = DeliveredNone

func refusal(code, message string, _ ...any) error { return Refusal(code, message) }

func uncertain(err error) error { return Uncertain(err) }

func maybeDelivered(err error) bool { return MaybeDelivered(err) }

func deliveredOf(e *rpc.Error) string { return DeliveredOf(e) }

// errSeamNotWired is returned by node-bound seams before the node bridge installs them.
var errSeamNotWired = errors.New("codexdesktop: node seam not wired")

// ---- pure leaf ports ----

func rolloutUUID(id string) bool { return codexrewrite.IsUUID(id) }

func codexDesktopAppGUI(exe string) bool { return codexdiscovery.DesktopAppGUI(exe) }

func parentPID(pid int) (int, error) { return procinfo.Parent(pid) }

func codexAppNodeBin(cli string) string { return codexstart.AppNodeBin(cli) }

func codexDBTarget(db string) string { return sqlitecli.Target(db) }

// codexGlobalStateExists reports whether the App's global state database is
// present for home (Windows bus availability probe).
func codexGlobalStateExists(home string) bool { return appdb.GlobalStateExists(home) }

func codexHistoryDBPath(home string) string {
	return codexNumberedDB(home, "thread_history_")
}

func codexNumberedDB(home, prefix string) string {
	return LatestDatabase(home, prefix, codexNumberedDBGlob)
}

// codexHeaderLineMax bounds the first session_meta line read for origin
// classification; it mirrors usagemeter.CodexHeaderLineMax (8 MiB).
const codexHeaderLineMax = 8 << 20

var codexLineReaders = sync.Pool{
	New: func() any { return bufio.NewReaderSize(nil, 32<<10) },
}

// codexNumberedDBGlob is indirected so tests can count history/log Globs.
var codexNumberedDBGlob = filepath.Glob

// codexWriterLockHeldOS is the node-free flock/LockFileEx probe.
func codexWriterLockHeldOS(src Source) bool {
	return codextakeover.WriterLockHeld(src.home, src.thread)
}

// ---- node-bound seams (installed by the node bridge) ----

// CodexStdio is the engine view of a bundled Codex CLI stdio connection.
type CodexStdio struct {
	callFn  func(ctx context.Context, method string, params any, out any) error
	closeFn func()
}

// NewCodexStdio builds the stdio handle from the node bridge's call/close functions.
func NewCodexStdio(callFn func(ctx context.Context, method string, params any, out any) error, closeFn func()) *CodexStdio {
	return &CodexStdio{callFn: callFn, closeFn: closeFn}
}

func (s *CodexStdio) call(ctx context.Context, method string, params any, out any) error {
	if s == nil || s.callFn == nil {
		return errSeamNotWired
	}
	return s.callFn(ctx, method, params, out)
}

func (s *CodexStdio) close() {
	if s != nil && s.closeFn != nil {
		s.closeFn()
	}
}

var (
	QuerySQLite                 func(ctx context.Context, db, q string, into any) error
	CodexSQLiteStamp            func() string
	CodexRolloutReader          func(f *os.File) (io.Reader, func(), error)
	StartCodexStdio             func(ctx context.Context, cli, home, dir string) (*CodexStdio, error)
	CodexAppCLI                 func() (string, error)
	BundledCodexCLIs            func() []string
	ReadCodexHomeModelEfforts   func(home string) (map[string]CodexModelEfforts, bool)
	CodexAppThreads             func(home string) map[string]AppThread
	CodexAppThreadOf            func(src Source) (AppThread, bool)
	CodexAppThreadOfIn          func(src Source, pass *CodexListPass) (AppThread, bool)
	CodexPaginatedThreadOf      func(src Source) (AppThread, bool)
	CodexDesktopProjectSnapshot func(home string) (appdb.Snapshot, error)
	ScanCodexProcesses          func() []Process
	ProcessExecPath             func(pid int) (string, error)
	PrepareDesktopChild         func(cmd *exec.Cmd)
	KillGroupOnCancel           func(cmd *exec.Cmd)
	CodexStartProgram           func(path string, message bool, env []string) (string, []string, error)
	AgentExecutableOnDisk       func(bin string) string
	DesktopSeedEnv              func(env []string) []string
	WithoutGoneRollout          func(src Source, pass *CodexListPass) Source
	InterruptForSteer           func(ctx context.Context, interrupt func(context.Context) (bool, error), settled func(context.Context) bool) error
)

// Seam constants that are pure values.
const (
	codexAppClient       = "persona_codex_app"
	codexAssistantClient = "persona"
	codexAppSeedWait     = 30 * time.Second
	codexAppSidebarMax   = 2000
	codexAppDBRefresh    = 5 * time.Second
)
