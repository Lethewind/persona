package execpolicy

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// writeBoundarySeedFile is the node-local record of the main conversation's write boundary as last fetched from the
// manager (assistant.lark), and which manager it came from.
//
// Why it exists: a node process that starts afresh (a restart, a hot update's exec) holds no policy until its first
// fetch succeeds, and an empty policy reads as "boundary off": while the manager cannot answer, a main conversation
// started then, or the warm spare, would start without the boundary the owner turned on. With this record a new Node
// takes the last fetched boundary as its policy until a fetch succeeds (seedWriteBoundaryPolicy), not yet current
// (assistantLarkKnown says unknown) and without its writable directories: protected conversations start with the
// boundary and their writes are refused as unverifiable; reads go on. Once the connection's manager is known, a record
// of another manager is dropped (confirmWriteBoundarySeed). The first successful fetch replaces it, and every fetch
// that changes the boundary rewrites the record, "off" included (recordWriteBoundary).
//
// It is a regular file in the node's own directory, written whole (a temp file in the same folder, 0600, then a
// rename), without the boundary's writable directories (never granted from it). A record that is not a small regular file, cannot be read, or lacks its manager or boundary is taken as
// evidence that the boundary is on (enforced, no writable directories), never as "off".
const writeBoundarySeedFile = "write-boundary.json"

// writeBoundarySeedMax bounds the record read: a larger file is not one this node wrote.
const writeBoundarySeedMax = 64 << 10

type writeBoundarySeed struct {
	ManagerID     string                       `json:"manager_id"`
	WriteBoundary proto.AssistantWriteBoundary `json:"write_boundary"`
	UpdatedAt     time.Time                    `json:"updated_at"`
}

// writeSeedState is the recorded boundary a Node took at start (seedWriteBoundaryPolicy), until a fetch replaces it.
type writeSeedState struct {
	active     bool
	manager    string                       // the manager the record names
	unreadable bool                         // the record could not be read: it names no manager
	policy     proto.AssistantWriteBoundary // what was taken
}

func SeedPath(dir string) string {
	return filepath.Join(dir, writeBoundarySeedFile)
}

// readWriteBoundarySeed reads the record in dir. found: there is something at its path; ok: it is a small regular
// file that reads back as a record with both a manager id and a boundary ("off" is an empty object, never null).
func readWriteBoundarySeed(dir string) (seed writeBoundarySeed, found, ok bool) {
	if dir == "" || !filepath.IsAbs(dir) {
		return seed, false, false
	}
	raw, found, ok := readNodeRecord(SeedPath(dir), writeBoundarySeedMax)
	if !ok {
		return seed, found, false
	}
	var fields struct {
		ManagerID     *string         `json:"manager_id"`
		WriteBoundary json.RawMessage `json:"write_boundary"`
	}
	if json.Unmarshal(raw, &fields) != nil || fields.ManagerID == nil || len(fields.WriteBoundary) == 0 ||
		string(fields.WriteBoundary) == "null" || json.Unmarshal(fields.WriteBoundary, &seed.WriteBoundary) != nil {
		return writeBoundarySeed{}, true, false
	}
	seed.ManagerID = *fields.ManagerID
	return seed, true, true
}

// readNodeRecord reads a record the node keeps in its directory. found: there is something at path; ok: it is a
// regular file of at most max bytes, the same one when opened as when looked at, read whole. A link, a pipe or a
// device is not a record this node wrote; it is opened without waiting, should a pipe be put there meanwhile.
func readNodeRecord(path string, max int64) (raw []byte, found, ok bool) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, false
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > max {
		return nil, true, false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, true, false
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return nil, true, false // replaced since it was looked at
	}
	raw, err = io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(raw)) > max {
		return nil, true, false
	}
	return raw, true, true
}

// seedWriteBoundaryPolicy takes the recorded boundary as a new Node's policy while it holds none: not current
// (larkCfgAt stays zero) and without its writable directories, so nothing is granted before the policy is verified.
// It applies before the connection's manager is known, so no main conversation or spare started meanwhile goes
// without the boundary; confirmWriteBoundarySeed drops it then if the record is another manager's.
func (n Records) Seed(store *PolicyStore) {
	seed, found, ok := readWriteBoundarySeed(n.dir)
	if found && !ok {
		seed, found, ok = readWriteBoundarySeed(n.dir) // once more: another process may have just replaced it
	}
	if !found {
		return
	}
	policy := seed.WriteBoundary
	if !ok {
		policy = proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	}
	if policy.IsZero() {
		return
	}
	policy.WritableRoots = nil
	store.mu.Lock()
	defer store.mu.Unlock()
	if !store.current.at.IsZero() || !store.current.cfg.WriteBoundary.IsZero() {
		return
	}
	store.current.generation = uint64(writeRecordSequence.Add(1))
	store.current.cfg.WriteBoundary = policy
	store.current.seed = writeSeedState{active: true, manager: seed.ManagerID, unreadable: !ok, policy: policy}
	n.logf("write boundary: no policy fetched yet; going by the one last recorded on this computer")
}

// confirmWriteBoundarySeed checks a boundary taken from the record against managerID, the manager this connection
// belongs to: a record of another manager is not gone by, unless a fetch or a kept policy has replaced it already. An
// unreadable record names no manager and stays until a fetch.
func (n Records) Confirm(store *PolicyStore, managerID string) {
	store.mu.Lock()
	defer store.mu.Unlock()
	s := store.current.seed
	if !s.active || s.unreadable || s.manager == managerID {
		return
	}
	store.current.generation = uint64(writeRecordSequence.Add(1))
	store.current.seed = writeSeedState{}
	if store.current.at.IsZero() && store.current.cfg.WriteBoundary.Equal(s.policy) {
		store.current.cfg.WriteBoundary = proto.AssistantWriteBoundary{}
	}
	n.logf("write boundary: the recorded policy is another manager's; not going by it")
}

// recordWriteBoundary records policy, the boundary of the fetch committed as seq (writeRecordSequence), for the
// manager this node belongs to. Records are written one at a time across the process, in the order the fetches were
// committed (writeSeedRecords); one not recorded yet (no manager known, an unowned node, or a failed write) is tried
// again on the next fetch. A Node whose connection was handed over records nothing more, and a record already saying
// the same, privately, is left as it is. A failure is logged; the policy in memory is what counts.
func (n Records) Record(manager *string, policy proto.AssistantWriteBoundary, seq int64) {
	if n.dir == "" || !filepath.IsAbs(n.dir) {
		return
	}
	policy.WritableRoots = nil // never granted from the record (seedWriteBoundaryPolicy), so never kept in it
	writeSeedRecords.Lock()
	defer writeSeedRecords.Unlock()
	if seq <= writeSeedRecords.recorded[n.dir] {
		return
	}

	if manager == nil || *manager == "" {
		return
	}
	if seed, _, ok := readWriteBoundarySeed(n.dir); ok && seed.ManagerID == *manager && seed.WriteBoundary.Equal(policy) &&
		writeBoundarySeedPrivate(n.dir) {
		writeSeedRecords.recorded[n.dir] = seq // recorded already: a new connection does not rewrite the same record
		return
	}
	raw, err := json.MarshalIndent(writeBoundarySeed{ManagerID: *manager, WriteBoundary: policy, UpdatedAt: time.Now().UTC()}, "", "  ")
	if err != nil {
		return
	}
	if err := writeFileSynced(SeedPath(n.dir), raw); err != nil {
		n.logf("write boundary: record the fetched policy: %v", err)
		return
	}
	writeSeedRecords.recorded[n.dir] = seq
}

// writeBoundarySeedPrivate says the record in dir is readable by its owner alone (0600; on Windows, where it is in the
// user's own profile, it is).
func writeBoundarySeedPrivate(dir string) bool {
	info, err := os.Lstat(SeedPath(dir))
	return err == nil && (!osproc.PosixFileMode || info.Mode().Perm() == 0o600)
}

// writeRecordSequence numbers the fetches committed across every Node of the process, in commit order: the order in
// which their records may be written (recordWriteBoundary), independent of the clock.
var writeRecordSequence atomic.Int64

// writeSeedRecords serializes recordWriteBoundary across every Node of the process, by node directory, with the
// writeRecordSequence number each last recorded: an earlier fetch that lands late does not replace a later record.
var writeSeedRecords = struct {
	sync.Mutex
	recorded map[string]int64
}{recorded: map[string]int64{}}

// writeFileSynced is writeFileAtomic with the new file flushed to disk before the rename, so a crash never leaves a
// partly written record in place.
func writeFileSynced(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp") // 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
