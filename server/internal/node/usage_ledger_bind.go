package node

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/sysmon"
)

// usageLedgerZst adapts the frozen node/usagezst package to the
// usageledger.ZstEngine port so the leaf stays node-free.
type usageLedgerZst struct{}

func (usageLedgerZst) IsZst(path string) bool { return usagezst.IsZst(path) }

func (usageLedgerZst) DefaultCacheLimit() int { return usagezst.DefaultCacheLimit() }

func (usageLedgerZst) NewBackfillBudget(limit int) usageledger.Budget {
	return usagezst.NewBackfillBudget(limit)
}

func (usageLedgerZst) NewBackfillState(budget usageledger.Budget) usageledger.BackfillState {
	return usagezst.NewBackfillState(budget.(*usagezst.BackfillBudget))
}

func (usageLedgerZst) StartOffsetFrom(path string, size int64, cutoff time.Time, small int64) (int64, int64) {
	return usagezst.StartOffsetFrom(path, size, cutoff, small)
}

func (usageLedgerZst) StreamLive(path string, size int64, open usageledger.OpenFunc, eachLine func(io.Reader, func([]byte)) int64, fn func([]byte)) (int64, bool) {
	return usagezst.StreamLive(path, size, func(p string) (*os.File, error) { return open(p) }, eachLine, fn)
}

func (usageLedgerZst) FirstTime(b []byte) time.Time { return usagezst.FirstTime(b) }
func (usageLedgerZst) FirstCwd(b []byte) string     { return usagezst.FirstCwd(b) }

func (usageLedgerZst) HeadCwd(path string, open usageledger.OpenFunc, headMost int) string {
	return usagezst.HeadCwd(path, func(p string) (*os.File, error) { return open(p) }, headMost)
}

func (usageLedgerZst) ReadHead(ctx context.Context, path string, open usageledger.OpenFunc, buf []byte,
	wrap func(io.Reader) io.Reader, onPlainRead func(int)) (time.Time, string) {
	return usagezst.ReadHead(ctx, path, func(p string) (*os.File, error) { return open(p) }, buf, wrap, onPlainRead)
}

func init() {
	usageledger.Host.Zst = usageLedgerZst{}
	// The opener closure reads the root usageOpen seam dynamically so tests
	// that reassign usageOpen keep counting opens.
	usageledger.Host.Open = func(path string) (*os.File, error) { return usageOpen(path) }
	usageledger.Host.SQL = querySQLite
	usageledger.Host.FileStamp = fileStamp
	usageledger.Host.RealPath = realPath
	usageledger.Host.GitTimed = gitTimed
	usageledger.Host.LoadAverage = sysmon.LoadAverage
	usageledger.Host.CodexSource = codexUsageSource
}

// sysmonLoadAverage keeps the bind import explicit; the root loadAverage wrapper
// delegates to the same kernel read without recursing through the leaf.
var _ = sysmon.LoadAverage
