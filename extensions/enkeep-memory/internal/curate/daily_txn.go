package curate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// The daily pass runs as one transaction on the store (store/txn.go): from its start to its Stage 5 commit nothing
// it changes reaches the disk, whoever saves meanwhile, and the snapshot the pages read is not republished. A pass
// that stops before its commit leaves the store poisoned; the store is read again from the disk (here, or by the
// next holder of the run lock), so a pass run again in the same process starts from the committed state.

// DailyInFlight reports whether a daily pass's transaction fences the store's writes (also while a stopped pass waits
// for the store to be read again). Writers that must not lose a change check it and queue or refuse the change.
// Safe without any lock.
func (c *Curator) DailyInFlight() bool { return c != nil && c.St != nil && c.St.TxnActive() }

// DailyCommitting reports whether a daily pass is currently inside its Stage 5 commit window.
// Lock-free in-memory mirror of DailyCheckpointMeta.Committing for non-blocking drain status probes.
func (c *Curator) DailyCommitting() bool { return c != nil && c.dailyCommitting.Load() }

// DailyDrainEstimateMS returns a lock-free drain time estimate in milliseconds for an active daily pass.
func (c *Curator) DailyDrainEstimateMS() int64 {
	if c == nil {
		return 0
	}
	if c.dailyCommitting.Load() {
		var stateBytes int64
		if c.St != nil {
			stateBytes = c.St.CachedStateFileBytes()
		}
		return dailyDrainBudget.Milliseconds() + stateBytes*1000/(64<<20)
	}
	if c.DailyInFlight() {
		return dailyDrainBudget.Milliseconds()
	}
	return 0
}

// ErrDailyInFlight is what a write that cannot wait for the daily pass's commit returns meanwhile.
var ErrDailyInFlight = errors.New("the daily pass is writing the memory; try again after it")

// reloadIfPoisonedLocked reads the store again when a stopped daily pass left memory the disk does not hold, and
// publishes the committed state. Call it with c.St's lock held.
func (c *Curator) reloadIfPoisonedLocked() error {
	if c == nil || c.St == nil || !c.St.TxnPoisoned() {
		return nil
	}
	if err := c.St.ReloadFromDiskLocked(); err != nil {
		c.logf("store: reading the state again after a stopped daily pass: %v", err)
		return err
	}
	c.logf("store: state read again from the disk after a daily pass stopped before its commit")
	c.Publish()
	return nil
}

// RecoverStoppedDaily reads the store again after a daily pass stopped before its commit (a drain that keeps the
// process running); a no-op otherwise.
func (c *Curator) RecoverStoppedDaily() error {
	if c == nil || c.St == nil || !c.St.TxnPoisoned() {
		return nil
	}
	c.runMu.Lock()
	defer c.runMu.Unlock()
	c.St.Lock()
	defer c.St.Unlock()
	return c.reloadIfPoisonedLocked()
}

// lockRun takes the run lock, reading the store again first when a stopped daily pass left it poisoned.
func (c *Curator) lockRun() {
	c.runMu.Lock()
	if c.St != nil && c.St.TxnPoisoned() {
		c.St.Lock()
		_ = c.reloadIfPoisonedLocked()
		c.St.Unlock()
	}
}

// dailyPause is how runDaily reports a pause (the model away or held, the assistant's computer away): the wrapper
// notes it on the committed state once the store was read again, so only the lightweight pause marker is saved.
type dailyPause struct {
	cause error
	what  string
}

func (p *dailyPause) Error() string { return p.cause.Error() }
func (p *dailyPause) Unwrap() error { return p.cause }

// UpdateStagedLedgerLocked applies fn to the ledger while a daily pass's transaction is open: to the ledger the pass
// has staged (the committed one when it has staged none yet), and the result is staged in turn, written with the
// pass's commit and dropped with a stop before it. A change written straight to ledger-state.json meanwhile would be
// replaced by the pass's staged copy at its commit. It reports false, doing nothing, when no transaction is open, when
// an aborted one left the store poisoned (no commit follows it), or when the committed ledger cannot be read: the
// caller then writes the ledger itself. Call it with c.St's lock held.
func (c *Curator) UpdateStagedLedgerLocked(fn func(*ledger.State) (bool, error)) (bool, error) {
	if c == nil || c.St == nil || c.St.Dir == "" || c.St.NoEvents || !c.St.TxnActive() || c.St.TxnPoisoned() || fn == nil {
		return false, nil
	}
	var ls *ledger.State
	if raw, removed, ok := c.txf.stagedFile(filepath.Join(c.St.Dir, ledger.File)); ok && !removed {
		parsed, err := ledger.ParseState(raw)
		if err != nil {
			return false, err
		}
		ls = parsed
	} else {
		loaded, err := ledger.LoadState(c.St.Dir)
		if err != nil {
			return false, err
		}
		ls = loaded
	}
	changed, err := fn(ls)
	if err != nil || !changed {
		return true, err
	}
	c.saveLedger(ls, false)
	return true, nil
}

// DailyCommitHooks are what the caller of a daily pass adds to it: PreCommit runs with the store's lock held right
// before the Stage 5 commit, so what it changes is written by that one commit (and nowhere else); Committed runs
// after a successful commit, outside the lock, unless the pass is being stopped.
type DailyCommitHooks struct {
	PreCommit func(day string, run *store.Run)
	Committed func(day string)
}

type dailyCommitHooksKey struct{}

// WithDailyCommitHooks returns ctx carrying h for the daily pass run with it.
func WithDailyCommitHooks(ctx context.Context, h DailyCommitHooks) context.Context {
	return context.WithValue(ctx, dailyCommitHooksKey{}, h)
}

func dailyCommitHooksOf(ctx context.Context) DailyCommitHooks {
	h, _ := ctx.Value(dailyCommitHooksKey{}).(DailyCommitHooks)
	return h
}

// txnFiles holds the files a daily pass writes beside the state (the exits, the profile summary, the ledger) from
// its start to its commit: they are written right after state.json and dropped with a pass that stops before it.
// A pass reads its own staged ledger back (stagedFile).
type txnFiles struct {
	mu  sync.Mutex
	ops []txnFileOp
	gen uint64 // counts puts, so a reader can cache what it derived from a staged file
}

type txnFileOp struct {
	path   string
	data   []byte
	remove bool
	dir    bool // remove the directory when it is empty
}

func (t *txnFiles) reset() {
	t.mu.Lock()
	t.ops = nil
	t.gen++
	t.mu.Unlock()
}

// put stages one write or removal; a later one of the same path replaces the earlier.
func (t *txnFiles) put(op txnFileOp) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.gen++
	for i := range t.ops {
		if t.ops[i].path == op.path && t.ops[i].dir == op.dir {
			t.ops = append(t.ops[:i], t.ops[i+1:]...)
			break
		}
	}
	t.ops = append(t.ops, op)
}

// stagedFile is the staged content of path: (nil, true, false) when its removal is staged, ok false when nothing is.
func (t *txnFiles) stagedFile(path string) (data []byte, removed, ok bool) {
	data, removed, ok, _ = t.stagedFileGen(path)
	return data, removed, ok
}

// stagedFileGen is stagedFile with the staging's generation (see txnFiles.gen).
func (t *txnFiles) stagedFileGen(path string) (data []byte, removed, ok bool, gen uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, op := range t.ops {
		if op.path == path && !op.dir {
			return op.data, op.remove, true, t.gen
		}
	}
	return nil, false, false, t.gen
}

// flush writes what was staged, in order; it runs after state.json is written.
func (t *txnFiles) flush() error {
	t.mu.Lock()
	ops := t.ops
	t.ops = nil
	t.gen++
	t.mu.Unlock()
	var errs []error
	for _, op := range ops {
		switch {
		case op.dir:
			_ = os.Remove(op.path)
		case op.remove:
			if err := os.Remove(op.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		default:
			if err := writeFileSynced(op.path, op.data); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func writeFileSynced(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return store.SyncDir(filepath.Dir(path))
}

// txnFileSink is the exits' FileSink while a daily pass's transaction is open (nil otherwise: they write directly).
func (c *Curator) txnFileSink() export.FileSink {
	if c == nil || c.St == nil || !c.St.TxnActive() {
		return nil
	}
	return txnExitSink{t: &c.txf}
}

type txnExitSink struct{ t *txnFiles }

func (s txnExitSink) WriteFile(path string, data []byte) error {
	s.t.put(txnFileOp{path: path, data: append([]byte(nil), data...)})
	return nil
}

func (s txnExitSink) Remove(path string) error {
	s.t.put(txnFileOp{path: path, remove: true})
	return nil
}

func (s txnExitSink) RemoveEmptyDir(path string) { s.t.put(txnFileOp{path: path, dir: true}) }

// txnFileWriter is the profile summary's writer while a daily pass's transaction is open (nil otherwise).
func (c *Curator) txnFileWriter() func(path string, data []byte) error {
	if c == nil || c.St == nil || !c.St.TxnActive() {
		return nil
	}
	return func(path string, data []byte) error {
		c.txf.put(txnFileOp{path: path, data: append([]byte(nil), data...)})
		return nil
	}
}
