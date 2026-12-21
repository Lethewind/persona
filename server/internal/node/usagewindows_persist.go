package node

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

// Persistence and the windows.json restore state machine live in
// agentexec/usagequota/orchestrator. The root keeps the *Node state, mutexes
// and the restore-once/persist sequencing; these wrappers preserve the
// historical method names and white-box call sites.

var usageWindowsMaxAge = orchestrator.MaxAge

func validUsageSampleTime(sample, now time.Time) bool {
	return orchestrator.SampleValid(sample, now)
}

func (n *Node) usageWindowsStore() *orchestrator.Store {
	st := orchestrator.NewStore(n.dir)
	// Keep the historical mkdir-then-atomic-write sequence and root writer.
	st.WriteAtomic = func(path string, data []byte) error {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		return writeFileAtomic(path, data)
	}
	return st
}

func (n *Node) usageWindowsPath() string {
	return n.usageWindowsStore().Path
}

// Restore once before a poll, report or snapshot can use the accounts.
func (n *Node) restoreUsageWindows(now time.Time) {
	st := &n.usageWin
	st.restore.Do(func() {
		if n.dir == "" {
			return
		}
		res := n.usageWindowsStore().Restore(now)
		if !res.Usable {
			return
		}
		st.mu.Lock()
		st.dirty = len(res.Accounts) != res.Count || res.Sanitized
		if len(res.Accounts) != 0 {
			st.accounts, st.at, st.scanRestored = res.Accounts, res.At, true
		}
		st.mu.Unlock()
	})
}

func (st *usageWindowsState) setAccounts(accounts map[string]proto.UsageNodeAccount, at time.Time) {
	dirty, inferred, _ := orchestrator.NewStore("").SetAccounts(st.accounts, accounts, at, st.dirty, st.builtinAgyInferred)
	st.dirty = dirty
	st.builtinAgyInferred = inferred
	st.accounts, st.at = accounts, at
}

func (st *usageWindowsState) copyAccounts() map[string]proto.UsageNodeAccount {
	accounts := make(map[string]proto.UsageNodeAccount, len(st.accounts)+1)
	for k, v := range st.accounts {
		accounts[k] = v
	}
	return accounts
}

func (n *Node) persistUsageWindows() {
	if n.dir == "" {
		return
	}
	st := &n.usageWin
	st.disk.Lock()
	defer st.disk.Unlock()
	st.mu.Lock()
	if st.off || !st.dirty {
		st.mu.Unlock()
		return
	}
	accounts := st.accounts
	st.dirty = false
	st.mu.Unlock()
	if err := n.writeUsageWindowsFile(accounts); err != nil {
		st.mu.Lock()
		st.dirty = true
		st.mu.Unlock()
		if n.logger != nil {
			n.logger.Printf("write usage windows: %v", err)
		}
	}
}

func (n *Node) writeUsageWindowsFile(accounts map[string]proto.UsageNodeAccount) error {
	return n.usageWindowsStore().Write(accounts)
}

func (n *Node) removeUsageWindowsFile() {
	if n.dir == "" {
		return
	}
	if err := n.usageWindowsStore().RemoveCache(); err != nil && n.logger != nil {
		n.logger.Printf("remove usage windows: %v", err)
	}
}

// collectLocalUsageFiles runs the bounded POSIX source scan behind the same
// single-flight localFileScan lock the root state owns.
func (n *Node) collectLocalUsageFiles(ctx context.Context, now time.Time) map[string]proto.UsageNodeAccount {
	scan := &n.usageWin.localFileScan
	if n.dir == "" || ctx.Err() != nil || !scan.TryLock() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, orchestrator.LocalFileScanBudget)
	defer cancel()
	found := make(chan map[string]proto.UsageNodeAccount, 1)
	go func() {
		samples := orchestrator.ReadLocalUsageFiles(ctx, n.dir, now)
		scan.Unlock()
		found <- samples
	}()
	select {
	case samples := <-found:
		if ctx.Err() == nil {
			return samples
		}
	case <-ctx.Done():
	}
	return nil
}
