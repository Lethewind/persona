package execpolicy

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// writeBoundaryStartsFile is the node-local record of the conversations this node started as the main conversation
// with the write boundary, each with the boundary it started with (without its writable directories).
//
// Why it exists: the manager's stored sessions do not keep the main mark, and Node.writeLaunchKept, the boundary kept
// for a replacement while the node has no policy to go by, lives in memory. After the node process starts afresh, a
// start the manager does not decide for (lost-task recovery, a cold compaction or rewind while the manager cannot
// answer) had nothing saying the conversation was the protected main one, and started it without the boundary. A new
// Node loads this record into writeLaunchKept (loadWriteBoundaryStarts), so those starts go by it as they do by a
// boundary kept in memory: launchWritePolicy starts it with the boundary, and startsAsMain takes it as the main
// conversation. An entry is written when a process becomes such a conversation's (recordWriteBoundaryStart, never for
// a spare until it is adopted) and dropped once a main start under a fetched policy has the boundary off, or the
// manager's own answer says the conversation is not the main one. A process a previous version of the node started is
// recorded at its next start.
//
// It is kept whatever manager the connection turns out to have: it says what this node did. A record that cannot be
// read (damaged, as against missing) names no conversation: it is logged as such and replaced at once with an empty
// one, and a conversation recovered before its next start may then start without the boundary; the recorded policy
// (write_boundary_seed.go) still covers fresh starts. Written like that record: a regular file in the node's directory, 0600, synced, renamed.
const writeBoundaryStartsFile = "write-boundary-starts.json"

const (
	writeBoundaryStartsMax = 256 << 10 // bytes read
	StartsLimit            = 64        // conversations kept, the most recent first
)

type writeBoundaryStart struct {
	WriteBoundary proto.AssistantWriteBoundary `json:"write_boundary"`
	StartedAt     time.Time                    `json:"started_at"`
}

type writeBoundaryStartsRecord struct {
	Conversations map[string]writeBoundaryStart `json:"conversations"`
}

func StartsPath(dir string) string {
	return filepath.Join(dir, writeBoundaryStartsFile)
}

// readWriteBoundaryStarts is the record in dir, and whether it could be read (nil without one).
func readWriteBoundaryStarts(dir string) (map[string]writeBoundaryStart, bool) {
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, true
	}
	raw, found, ok := readNodeRecord(StartsPath(dir), writeBoundaryStartsMax)
	if !found {
		return nil, true
	}
	var record writeBoundaryStartsRecord
	if !ok || json.Unmarshal(raw, &record) != nil {
		return nil, false
	}
	for id, start := range record.Conversations {
		if id == "" || start.WriteBoundary.IsZero() {
			delete(record.Conversations, id)
			continue
		}
		start.WriteBoundary.WritableRoots = nil // never granted from the record
		record.Conversations[id] = start
	}
	return record.Conversations, true
}

// loadWriteBoundaryStarts puts the conversations this node started protected into writeLaunchKept, behind any kept
// in memory (New, before the connection is served).
func (n Records) LoadStarts(store *PolicyStore) {
	writeStartsRecords.Lock()
	starts, ok := readWriteBoundaryStarts(n.dir)
	if !ok {
		starts, ok = readWriteBoundaryStarts(n.dir) // once more: it may have just been replaced
	}
	var replaced error
	if !ok {
		// Not left broken: replaced at once by what this process last wrote, if it wrote one, or by a clean, empty one.
		if cached, had := writeStartsRecords.byDir[n.dir]; had {
			starts = maps.Clone(cached)
		}
		if starts == nil {
			starts = map[string]writeBoundaryStart{}
		}
		raw, _ := json.MarshalIndent(writeBoundaryStartsRecord{Conversations: starts}, "", "  ")
		replaced = writeFileSynced(StartsPath(n.dir), raw)
	}
	if n.dir != "" && (ok || replaced == nil) {
		writeStartsRecords.byDir[n.dir] = maps.Clone(starts) // what this process writes next starts from it
		if writeStartsRecords.byDir[n.dir] == nil {
			writeStartsRecords.byDir[n.dir] = map[string]writeBoundaryStart{}
		}
	}
	writeStartsRecords.Unlock()
	if !ok {
		// Unlike a missing record, which says no conversation was started protected here.
		n.logf("write boundary: the record of protected starts was damaged; replaced with what this process last wrote "+
			"(%d conversations; written: %v); others recovered before their next start may start without the boundary", len(starts), replaced == nil)
		if replaced != nil || len(starts) == 0 {
			return
		}
	}
	if len(starts) == 0 {
		return
	}
	kept := make(map[string]proto.AssistantWriteBoundary, len(starts))
	for id, start := range starts {
		kept[id] = start.WriteBoundary
	}
	store.mu.Lock()
	store.launches.Merge(Launches{kept})
	store.mu.Unlock()
}

// recordWriteBoundaryStart notes conversation id's new process once it is that conversation's (not a spare's): a
// main start that is not an Inbox turn records its launch boundary, or forgets the conversation when it has none under
// a fetched policy (the boundary off). Another start leaves the record as it is: only the manager's own answer in a
// start it may not decide for (startsAsMain) says a conversation is no longer the main one. Never called with n.mu held.
func (n Records) RecordStart(p Snapshot, id string, main, inbox bool, launch proto.AssistantWriteBoundary) {
	if id != "" && main && !inbox && (!launch.IsZero() || p.Verified()) { // no boundary without a policy is not "off"
		n.Note(id, launch)
	}
}

// writeBoundaryStartRefresh is how old a recorded start may get before a start with the same boundary records it
// again, so the conversations still started are the ones the record keeps (StartsLimit).
const writeBoundaryStartRefresh = time.Hour

// noteWriteBoundaryStart records that conversation id was just started as the main conversation with policy, its
// launch boundary, or, with an empty one, that it no longer counts as such. Records are written one at a time across
// the process, from what was last written (writeStartsRecords), and only when they change. Never called with n.mu held.
func (n Records) Note(id string, policy proto.AssistantWriteBoundary) {
	if id == "" || n.dir == "" || !filepath.IsAbs(n.dir) {
		return
	}
	policy.WritableRoots = nil
	writeStartsRecords.Lock()
	defer writeStartsRecords.Unlock()
	starts, cached := writeStartsRecords.byDir[n.dir]
	if !cached {
		starts, _ = readWriteBoundaryStarts(n.dir) // an unreadable record is replaced
		if starts == nil {
			starts = map[string]writeBoundaryStart{}
		}
		writeStartsRecords.byDir[n.dir] = starts
	}
	previous, had := starts[id]
	now := time.Now().UTC()
	next := maps.Clone(starts) // what is written; the cache follows only once it is
	switch {
	case policy.IsZero() && !had:
		return
	case policy.IsZero():
		delete(next, id)
	case had && previous.WriteBoundary.Equal(policy) && now.Sub(previous.StartedAt) < writeBoundaryStartRefresh:
		return // recorded already, recently
	default:
		next[id] = writeBoundaryStart{WriteBoundary: policy, StartedAt: now}
	}
	if len(next) > StartsLimit {
		ids := slices.SortedFunc(maps.Keys(next), func(a, b string) int {
			return next[b].StartedAt.Compare(next[a].StartedAt)
		})
		for _, old := range ids[StartsLimit:] {
			delete(next, old)
		}
	}
	raw, err := json.MarshalIndent(writeBoundaryStartsRecord{Conversations: next}, "", "  ")
	if err != nil {
		return
	}
	if err := writeFileSynced(StartsPath(n.dir), raw); err != nil {
		n.logf("write boundary: record a protected start: %v", err) // tried again on the next start
		return
	}
	writeStartsRecords.byDir[n.dir] = next
}

// writeStartsRecords serializes noteWriteBoundaryStart across every Node of the process, with each node directory's
// record as last written (read once, on first use).
var writeStartsRecords = struct {
	sync.Mutex
	byDir map[string]map[string]writeBoundaryStart
}{byDir: map[string]map[string]writeBoundaryStart{}}

// Records stores only recovery evidence. Neither file grants writable roots.
type Records struct {
	dir  string
	logf func(string, ...any)
}

func OpenRecords(dir string, logf func(string, ...any)) Records { return Records{dir, logf} }
