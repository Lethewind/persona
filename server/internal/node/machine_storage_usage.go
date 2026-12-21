package node

import (
	"context"

	machineops "github.com/nwverse/persona/server/internal/machineops"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
)

// The disk usage map's orchestration lives in machineops (storage_usage.go); the
// node implements UsageHost over its path guards and the file browser's trash.
// The service is built once and cached on the Node.

func init() {
	nodeRPC(proto.MethodMachineStorageUsage, (*Node).storageUsage)
	nodeRPC(proto.MethodMachineStorageTrash, (*Node).storageTrash)
	nodeRPC(proto.MethodMachineStorageUntrash, (*Node).storageUntrash)
	nodeRPC(proto.MethodMachineStoragePurge, (*Node).storagePurge)
	nodeRPC(proto.MethodMachineStorageCheck, (*Node).storageCheck)
}

// usageMapHost adapts the Node to machineops.UsageHost.
type usageMapHost struct{ n *Node }

func (h usageMapHost) Home() string { return h.n.home }
func (h usageMapHost) DataDir() string {
	if h.n.dir != "" {
		return h.n.dir
	}
	return ""
}
func (h usageMapHost) Loggerf(format string, args ...any) { h.n.logf(format, args...) }
func (h usageMapHost) OffLimitsResolved(real string) error {
	return h.n.offLimitsResolved(real)
}
func (h usageMapHost) ToTrash(real, shown string) (string, error) { return h.n.toTrash(real, shown) }
func (h usageMapHost) TrashDirs() (string, string, error)         { return h.n.trashDirs() }
func (h usageMapHost) RestoreOne(files, info string, t machineops.TrashID) error {
	return h.n.restoreOne(files, info, trashID(t))
}
func (h usageMapHost) VerifyTrashDirs() error { return h.n.verifyTrashDirs() }

func (n *Node) usageService() *machineops.UsageService {
	n.usageSvcOnce.Do(func() { n.usageSvc = machineops.NewUsageService(usageMapHost{n: n}) })
	return n.usageSvc
}

// diskMap is the node's usage map, made on first use.
func (n *Node) diskMap() *workspace.Map { return n.usageService().DiskMap() }

func (n *Node) storageUsage(ctx context.Context, p proto.StorageUsageParams) (proto.StorageUsageReport, error) {
	return n.usageService().Usage(ctx, p)
}

func (n *Node) storageCheck(ctx context.Context, p proto.StorageCheckParams) (proto.StorageCheckResult, error) {
	return n.usageService().Check(ctx, p)
}

func (n *Node) storageTrash(ctx context.Context, p proto.StorageTrashParams) (proto.StorageTrashResult, error) {
	return n.usageService().Trash(ctx, p)
}

func (n *Node) storageUntrash(ctx context.Context, p proto.StorageUntrashParams) (proto.StorageUntrashResult, error) {
	return n.usageService().Untrash(ctx, p)
}

func (n *Node) storagePurge(ctx context.Context, p proto.StoragePurgeParams) (proto.StoragePurgeResult, error) {
	return n.usageService().Purge(ctx, p)
}

// rememberTrash/purgeOne keep the file-edit white-box tests on the node entry
// points; the ledger and purge engine live in machineops.
func (n *Node) rememberTrash(id, real string, bytes int64) {
	n.usageService().LedgerRemember(id, real, bytes)
}

func (n *Node) purgeOne(id proto.StorageTrashID) proto.StoragePurgeItem {
	return n.usageService().PurgeOne(id)
}

// trashID is the node-side codec record. It is a defined type (not an alias) so
// the white-box suite keeps the lowercase encode method; conversions cross the
// machineops boundary at the host seam.
type trashID machineops.TrashID

func (t trashID) encode() string { return machineops.TrashID(t).Encode() }

func decodeTrashID(s string) (trashID, error) {
	t, err := machineops.DecodeTrashID(s)
	return trashID(t), err
}
