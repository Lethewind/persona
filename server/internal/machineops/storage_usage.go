package machineops

// The disk usage map's orchestration (#14576, docs/server/machine-usage-map.md): machine.storage.usage sizes the disk as a
// tree, machine.storage.trash moves items picked on it to the trash after the protection rules agreed again,
// machine.storage.untrash puts them back, machine.storage.purge deletes for good only what this flow put in the trash,
// and machine.storage.check answers the rules for paths an offload provider is about to be handed. The scan and the
// rules are package node/workspace; the trash filesystem operations are supplied by the node through UsageHost, because
// they share the file browser's guard and trash layout. None of these is on the ops command line or the MCP server.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// trashSizingMost bounds the time one trash call spends sizing folders the map has not measured, across all its
// paths, so 50 unmeasured folders still answer well inside the manager's 60 s. Past it an item's bytes are what was
// measured, or 0.
const trashSizingMost = 20 * time.Second

// UsageHost is the node-side filesystem and guard seam the usage orchestration
// needs. The node implements it with the same path guards and trash helpers the
// file browser uses, so protection semantics stay identical.
type UsageHost interface {
	// Home is the node's home folder ("" when unset).
	Home() string
	// DataDir is the node's Persona data directory.
	DataDir() string
	// Loggerf logs a line with the node logger.
	Loggerf(format string, args ...any)
	// OffLimitsResolved reports whether a real resolved path is refused by the
	// node's secret/manager guards.
	OffLimitsResolved(real string) error
	// ToTrash moves one real path into the node trash and returns its opaque id.
	ToTrash(real, shown string) (string, error)
	// TrashDirs returns the trash files dir and optional info dir.
	TrashDirs() (files, info string, err error)
	// RestoreOne restores one decoded trash record into its original location.
	RestoreOne(files, info string, t TrashID) error
	// VerifyTrashDirs refuses symlinked or non-directory trash components.
	VerifyTrashDirs() error
}

// UsageService owns the usage map and the ledger of items this flow moved into
// the trash. Its concrete record is unexported and exposed by alias so the
// package adds no app-exported-record.
type usageService struct {
	host UsageHost

	once sync.Once
	m    *workspace.Map

	ledger TrashLedger
}

// UsageService is the construction alias for usageService.
type UsageService = usageService

// NewUsageService builds the service for a node host.
func NewUsageService(host UsageHost) *UsageService {
	return &usageService{host: host}
}

// DiskMap builds the usage map on first use with the node's home/data/cache
// configuration.
func (s *UsageService) DiskMap() *workspace.Map {
	s.once.Do(func() {
		var agents []string
		for _, v := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
			if d := os.Getenv(v); filepath.IsAbs(d) {
				agents = append(agents, d)
			}
		}
		home := s.host.Home()
		data := s.host.DataDir()
		persona := []string{data}
		if home != "" {
			persona = append(persona, identity.DataDir(home))
		}
		s.m = workspace.New(workspace.Options{Home: home, Caches: netdiag.CacheFolders(runtime.GOOS, home, os.Getenv),
			CachesInUse: netdiag.CachesInUse, AgentDirs: agents, PersonaDirs: persona})
	})
	return s.m
}

func storageBadRequest(msg string) error { return &rpc.Error{Code: "bad_request", Message: msg} }

// Usage is machine.storage.usage.
func (s *UsageService) Usage(ctx context.Context, p proto.StorageUsageParams) (proto.StorageUsageReport, error) {
	if s.host.Home() == "" {
		return proto.StorageUsageReport{}, errors.New("no home folder")
	}
	r, err := s.DiskMap().Usage(ctx, p)
	if errors.Is(err, workspace.ErrBadPath) {
		return r, storageBadRequest("not a folder the map opens")
	}
	return r, err
}

// Check is machine.storage.check.
func (s *UsageService) Check(_ context.Context, p proto.StorageCheckParams) (proto.StorageCheckResult, error) {
	if len(p.Paths) == 0 || len(p.Paths) > proto.StoragePathsMost {
		return proto.StorageCheckResult{}, storageBadRequest(fmt.Sprintf("1 to %d paths", proto.StoragePathsMost))
	}
	if p.Purpose != proto.StoragePurposeTrash && p.Purpose != proto.StoragePurposeOffload {
		return proto.StorageCheckResult{}, storageBadRequest("purpose is trash or offload")
	}
	items := s.DiskMap().Check(p.Paths, p.Purpose)
	for i := range items {
		if items[i].OK && s.host.OffLimitsResolved(items[i].Path) != nil {
			items[i].OK, items[i].Refusal = false, proto.RefusalPersonaData
		}
	}
	return proto.StorageCheckResult{Items: items}, nil
}

// Trash is machine.storage.trash: every path is checked again and moved on its own; one refusal undoes nothing.
func (s *UsageService) Trash(_ context.Context, p proto.StorageTrashParams) (proto.StorageTrashResult, error) {
	if len(p.Paths) == 0 || len(p.Paths) > proto.StoragePathsMost {
		return proto.StorageTrashResult{}, storageBadRequest(fmt.Sprintf("1 to %d paths", proto.StoragePathsMost))
	}
	if !p.DryRun && !p.Confirm {
		return proto.StorageTrashResult{}, &rpc.Error{Code: proto.CodeConfirmationRequired, Message: "a trash needs dry_run or confirm"}
	}
	if s.host.Home() == "" {
		return proto.StorageTrashResult{}, errors.New("no home folder")
	}
	m := s.DiskMap()
	out := proto.StorageTrashResult{DryRun: p.DryRun, Items: []proto.StorageTrashItem{}}
	out.AvailableBefore = m.Free()
	var seen []string
	trashed := 0
	sizeBy := time.Now().Add(trashSizingMost)
	for _, path := range p.Paths {
		it := s.trashOne(m, path, p.DryRun, &seen, time.Until(sizeBy))
		if it.Status == proto.StorageTrashTrashed {
			out.PendingBytes += it.Bytes
			trashed++
		}
		out.Items = append(out.Items, it)
	}
	out.AvailableAfter = m.Free()
	out.FreedBytes = max(out.AvailableAfter-out.AvailableBefore, 0)
	if !p.DryRun {
		s.host.Loggerf("usage map: moved %d of %d items to the trash (%d bytes)", trashed, len(p.Paths), out.PendingBytes)
	}
	return out, nil
}

// trashOne checks and (unless dryRun) trashes one path, sizing it within sizeFor.
func (s *UsageService) trashOne(m *workspace.Map, path string, dryRun bool, seen *[]string, sizeFor time.Duration) proto.StorageTrashItem {
	it := proto.StorageTrashItem{Path: path, Display: path}
	real, err := m.Resolve(path)
	if err != nil {
		it.Status, it.Refusal = proto.StorageTrashRefused, proto.RefusalNotFound
		return it
	}
	it.Path, it.Display = real, m.Display(real)
	if slices.Contains(*seen, real) {
		it.Status, it.Error = proto.StorageTrashFailed, "named twice"
		return it
	}
	*seen = append(*seen, real)
	refusal, _ := m.Refusal(real, proto.StoragePurposeTrash)
	if refusal == "" && s.host.OffLimitsResolved(real) != nil {
		refusal = proto.RefusalPersonaData
	}
	switch refusal {
	case "":
	case proto.RefusalNotFound:
		it.Status = proto.StorageTrashMissing
		return it
	default:
		it.Status, it.Refusal = proto.StorageTrashRefused, refusal
		return it
	}
	it.Bytes, _ = m.Size(real, sizeFor)
	if dryRun {
		it.Status = proto.StorageTrashPreview
		return it
	}
	id, err := s.host.ToTrash(real, it.Display)
	if err != nil {
		if errors.Is(err, syscall.ENAMETOOLONG) {
			err = fmt.Errorf("%s has a name too long for the trash", it.Display)
		}
		it.Status, it.Error = proto.StorageTrashFailed, err.Error()
		return it
	}
	it.Status, it.TrashID = proto.StorageTrashTrashed, proto.StorageTrashID(id)
	m.Removed(real, it.Bytes)
	s.ledger.Remember(id, real, it.Bytes)
	return it
}

// Untrash is machine.storage.untrash: each item goes back where it was, refused where that place is taken.
func (s *UsageService) Untrash(_ context.Context, p proto.StorageUntrashParams) (proto.StorageUntrashResult, error) {
	if len(p.TrashIDs) == 0 || len(p.TrashIDs) > proto.StoragePathsMost {
		return proto.StorageUntrashResult{}, storageBadRequest(fmt.Sprintf("1 to %d trash_ids", proto.StoragePathsMost))
	}
	files, info, err := s.host.TrashDirs()
	if err != nil {
		return proto.StorageUntrashResult{}, err
	}
	out := proto.StorageUntrashResult{Restored: []proto.StorageRestoredItem{}}
	for _, raw := range p.TrashIDs {
		t, err := DecodeTrashID(string(raw))
		if err != nil {
			return out, storageBadRequest("bad trash_id")
		}
		if err := s.host.RestoreOne(files, info, t); err != nil {
			return out, err
		}
		if real, bytes, ok := s.ledger.Take(string(raw)); ok {
			_ = real
			s.DiskMap().Restored(t.Real, bytes)
		}
		out.Restored = append(out.Restored, proto.StorageRestoredItem{Path: t.Shown})
	}
	s.host.Loggerf("usage map: put back %d items from the trash", len(out.Restored))
	return out, nil
}

// Purge is machine.storage.purge: what this flow put in the trash is deleted for good, measured on the volume.
func (s *UsageService) Purge(_ context.Context, p proto.StoragePurgeParams) (proto.StoragePurgeResult, error) {
	if len(p.TrashIDs) == 0 || len(p.TrashIDs) > proto.StoragePathsMost {
		return proto.StoragePurgeResult{}, storageBadRequest(fmt.Sprintf("1 to %d trash_ids", proto.StoragePathsMost))
	}
	if !p.Confirm {
		return proto.StoragePurgeResult{}, &rpc.Error{Code: proto.CodeConfirmationRequired, Message: "a purge needs confirm"}
	}
	m := s.DiskMap()
	out := proto.StoragePurgeResult{Items: []proto.StoragePurgeItem{}}
	out.AvailableBefore = m.Free()
	purged := 0
	for _, id := range p.TrashIDs {
		it := s.purgeOne(id)
		if it.Status == proto.StoragePurgePurged {
			purged++
		}
		out.Items = append(out.Items, it)
	}
	out.AvailableAfter = m.Free()
	out.FreedBytes = max(out.AvailableAfter-out.AvailableBefore, 0)
	s.host.Loggerf("usage map: deleted %d of %d items from the trash for good (%d bytes freed)", purged, len(p.TrashIDs), out.FreedBytes)
	return out, nil
}

// PurgeOne deletes one trashed item for good: only one this flow put there,
// under a plain name in the host's own trash folder.
func (s *UsageService) PurgeOne(id proto.StorageTrashID) proto.StoragePurgeItem {
	return s.purgeOne(id)
}

// LedgerRemember records an id the usage flow put in the trash.
func (s *UsageService) LedgerRemember(id, real string, bytes int64) {
	s.ledger.Remember(id, real, bytes)
}

// purgeOne deletes one trashed item for good: only one this flow put there, under a plain name in the node's own
// trash folder.
func (s *UsageService) purgeOne(id proto.StorageTrashID) proto.StoragePurgeItem {
	it := proto.StoragePurgeItem{TrashID: id, Status: proto.StoragePurgeMissing}
	if runtime.GOOS == "windows" {
		it.Status = proto.StoragePurgeUnsupported
		return it
	}
	t, err := DecodeTrashID(string(id))
	if err != nil {
		return it
	}
	files, info, err := s.host.TrashDirs()
	if err != nil || files == "" {
		it.Status, it.Error = proto.StoragePurgeUnsupported, "no trash folder"
		return it
	}
	if err := s.host.VerifyTrashDirs(); err != nil {
		it.Status, it.Error = proto.StoragePurgeFailed, err.Error()
		return it
	}
	if _, _, ok := s.ledger.Take(string(id)); !ok {
		return it // not put there by this flow (or before the node restarted): the user empties the trash
	}
	at := filepath.Join(files, t.Name)
	if filepath.Dir(at) != filepath.Clean(files) {
		return it
	}
	if _, err := os.Lstat(at); err != nil {
		return it
	}
	if err := os.RemoveAll(at); err != nil {
		it.Status, it.Error = proto.StoragePurgeFailed, err.Error()
		return it
	}
	if info != "" {
		_ = os.Remove(filepath.Join(info, t.Name+".trashinfo"))
	}
	it.Status = proto.StoragePurgePurged
	return it
}
