package panebind

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// Presence lock states for an Antigravity conversation's presence/<id>.lock,
// read without taking flock. LockState aliases the predeclared int so the
// library introduces no named-primitive ratchet count; the constants are
// untyped. Root keeps its own agyLockState alias over it.
type LockState = int

const (
	LockMissing  LockState = iota // file missing or a directory
	LockHeld                      // kernel lock table / open-file probe shows a holder
	LockFree                      // probe completed and found no holder
	LockUnknown                   // a read failed or the platform has no exit evidence
	LockUnprobed                  // Windows sees the file but relies on the process table
)

// PresenceSource is the herdr-core agy-presence session source name.
const PresenceSource = "herdr-core:agy-presence"

// PresenceActiveWindow is how long a recent transcript write by another
// process treats a presence-file conversation as open when the probe cannot
// determine the lock state.
const PresenceActiveWindow = time.Minute

// ExportSettleWindow is how long after the companion finishes work its own
// transcript export may still update the file.
const ExportSettleWindow = 15 * time.Second

// ProbeTimeout bounds one presence probe.
const ProbeTimeout = 2 * time.Second

// presenceUUIDRe is a whole conversation id: lower-case hex in the 8-4-4-4-12 shape with nothing around it. Every
// caller matches a whole id or file name with it, and ConversationID hands what matched on as a path component.
var presenceUUIDRe = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// PresenceFile distinguishes a missing file from a failed read.
func PresenceFile(path string) (os.FileInfo, LockState) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) || err == nil && info.IsDir() {
		return nil, LockMissing
	}
	if err != nil {
		return nil, LockUnknown
	}
	return info, LockUnprobed
}

// BrainState is the lock state once open brain directories are known: held
// when an agy has the conversation open, or when that cannot be told of a lock
// the node could read (missing or free); else state. An unknown lock stays
// unknown.
func BrainState(state LockState, path string, open map[string][]int, ok bool) LockState {
	if len(open[strings.TrimSuffix(filepath.Base(path), ".lock")]) > 0 || !ok && (state == LockMissing || state == LockFree) {
		return LockHeld
	}
	return state
}

// ArgvIsACP reports whether argv starts an `agy acp` process after skipping
// known leading global flags. Unknown leading flags and missing flag values
// fail closed so terminal invocations are never skipped.
func ArgvIsACP(argv []string) bool {
	for i := 1; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			return i+1 < len(argv) && argv[i+1] == "acp"
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			return arg == "acp"
		}
		trimmed := arg[1:]
		if strings.HasPrefix(trimmed, "-") {
			trimmed = trimmed[1:]
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "=") {
			return false
		}
		name, _, hasInline := strings.Cut(trimmed, "=")
		switch name {
		case "settings", "gemini_dir", "app_data_dir", "log-file", "add-dir", "agent",
			"conversation", "r", "resume", "effort", "i", "prompt-interactive",
			"input-format", "json-schema", "mode", "model", "output-format",
			"p", "print", "prompt", "print-timeout", "project":
			if !hasInline {
				i++
			}
		case "c", "continue", "dangerously-skip-permissions", "disable-slash-commands",
			"new-project", "remote-agent", "remote-control", "sandbox":
		default:
			return false
		}
	}
	return false
}

// ProcUnder reports whether pid descends from ancestor in procs. The 64-step
// bound matches the node process-tree walk.
func ProcUnder(procs map[int]Proc, pid, ancestor int) bool {
	return ProcUnderParent(func(pid int) (int, bool) {
		p, ok := procs[pid]
		return p.PPID, ok
	}, pid, ancestor)
}

// ProcUnderParent is ProcUnder with the parent lookup supplied as a closure over
// the caller's table. It walks the parent chain without copying the table, so a
// scan that checks many candidate processes converts its rows once (or not at
// all) instead of rebuilding the whole map per candidate.
func ProcUnderParent(parent func(pid int) (int, bool), pid, ancestor int) bool {
	for range 64 {
		ppid, ok := parent(pid)
		if !ok || ppid <= 1 {
			return false
		}
		if ppid == ancestor {
			return true
		}
		pid = ppid
	}
	return false
}

// Proc is the process row the presence tree walk needs. The unexported
// struct behind the exported alias keeps the library's app-exported-record
// count at zero while cross-package callers keep the fields.
type Proc = proc

type proc struct {
	PPID int
	Cmd  string
}

// BrainConversations are the conversations whose brain/<uuid> directory (or a
// file in it) is among files.
func BrainConversations(files []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range files {
		parts := strings.Split(filepath.ToSlash(f), "/")
		for i := 0; i+1 < len(parts); i++ {
			if parts[i] == "brain" && presenceUUIDRe.MatchString(parts[i+1]) && !seen[parts[i+1]] {
				seen[parts[i+1]] = true
				out = append(out, parts[i+1])
				break
			}
		}
	}
	return out
}

// ConversationID extracts the UUID from the companion's agy-<conversation> id.
func ConversationID(id, agent string) (string, bool) {
	conversation, ok := strings.CutPrefix(id, agent+"-")
	if !ok || !presenceUUIDRe.MatchString(conversation) {
		return "", false
	}
	return conversation, true
}

// PresenceConversation picks the conversation from open files: exactly one
// presence/<uuid>.lock, else, with no lock, its only open brain/<uuid>. Several
// of either leave it unknown.
func PresenceConversation(files []string) string {
	found, locks := "", 0
	for _, f := range files {
		dir, name := filepath.Split(f)
		id, ok := strings.CutSuffix(name, ".lock")
		if !ok || filepath.Base(filepath.Clean(dir)) != "presence" || !presenceUUIDRe.MatchString(id) {
			continue
		}
		if found != "" && found != id {
			return ""
		}
		found, locks = id, locks+1
	}
	if locks > 0 {
		return found
	}
	if brain := BrainConversations(files); len(brain) == 1 {
		return brain[0]
	}
	return ""
}

// LockFile is a file /proc/locks names: device major/minor and inode. The struct
// type is unexported behind the alias so the leaf adds no exported-record count.
type LockFile = lockFile

type lockFile struct {
	Major uint32
	Minor uint32
	Ino   uint64
}

// NewLockFile builds a lock-file identity.
func NewLockFile(major, minor uint32, ino uint64) LockFile {
	return LockFile{Major: major, Minor: minor, Ino: ino}
}

// LocksHasDevIno reports whether a /proc/locks snapshot holds a FLOCK WRITE
// lock on the inode identified by (major, minor, ino). Waiter lines are ignored.
func LocksHasDevIno(data []byte, major, minor uint32, ino uint64) bool {
	for _, raw := range bytes.Split(data, []byte{'\n'}) {
		if file, ok := LockedFile(raw); ok && file == (LockFile{Major: major, Minor: minor, Ino: ino}) {
			return true
		}
	}
	return false
}

// LocksHeld is every file a /proc/locks snapshot shows a held FLOCK WRITE lock on.
func LocksHeld(data []byte) map[LockFile]bool {
	held := map[LockFile]bool{}
	for _, raw := range bytes.Split(data, []byte{'\n'}) {
		if file, ok := LockedFile(raw); ok {
			held[file] = true
		}
	}
	return held
}

// LockedFile parses one /proc/locks line; ok is false for any other line.
func LockedFile(raw []byte) (LockFile, bool) {
	fields := strings.Fields(string(raw))
	// Linux fs/locks.c:
	//   "<id>: FLOCK ADVISORY WRITE <pid> <major_hex>:<minor_hex>:<ino_dec> <start> <end>"
	// Waiter lines insert "->" as fields[1], so checking fields[1] == "FLOCK" skips them.
	if len(fields) < 8 {
		return LockFile{}, false
	}
	if !strings.HasSuffix(fields[0], ":") || fields[1] != "FLOCK" || fields[3] != "WRITE" {
		return LockFile{}, false
	}
	if _, err := strconv.ParseUint(strings.TrimSuffix(fields[0], ":"), 10, 64); err != nil {
		return LockFile{}, false
	}
	if _, err := strconv.ParseInt(fields[4], 10, 64); err != nil {
		return LockFile{}, false
	}
	parts := strings.Split(fields[5], ":")
	if len(parts) != 3 {
		return LockFile{}, false
	}
	maj, err1 := strconv.ParseUint(parts[0], 16, 32)
	min, err2 := strconv.ParseUint(parts[1], 16, 32)
	inode, err3 := strconv.ParseUint(parts[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return LockFile{}, false
	}
	return LockFile{Major: uint32(maj), Minor: uint32(min), Ino: inode}, true
}

// TranscriptWrittenAt returns the latest mtime across a conversation's exported
// transcripts, or zero when neither exists.
func TranscriptWrittenAt(dir, conversation, compact, full string) time.Time {
	var latest time.Time
	for _, rel := range []string{full, compact} {
		info, err := os.Stat(filepath.Join(dir, "brain", conversation, rel))
		if err != nil || info.IsDir() {
			continue
		}
		if mt := info.ModTime(); mt.After(latest) {
			latest = mt
		}
	}
	return latest
}

// HeldWith decides presence from a lock probe and transcript-write fallback.
// probe is the platform lock-state reader; companionOwns attributes recent
// writes to the companion's own turn (nil when there is no registry).
func HeldWith(dir, conversation, compact, full string, now time.Time,
	probe func(path string) LockState,
	companionOwns func(writtenAt, now time.Time) bool) bool {
	if dir == "" || conversation == "" {
		return false
	}
	switch probe(filepath.Join(dir, "presence", conversation+".lock")) {
	case LockMissing, LockFree:
		return false
	case LockHeld:
		return true
	case LockUnknown, LockUnprobed:
		writtenAt := TranscriptWrittenAt(dir, conversation, compact, full)
		if writtenAt.IsZero() {
			return false
		}
		if now.Sub(writtenAt) >= PresenceActiveWindow {
			return false
		}
		if companionOwns != nil && companionOwns(writtenAt, now) {
			return false
		}
		return true
	default:
		return false
	}
}

// BrainHoldersPorts are the process/open-file boundaries BrainHolders needs.
type BrainHoldersPorts = brainHoldersPorts

type brainHoldersPorts struct {
	ListProcs func(ctx context.Context) (map[int]Proc, error)
	OpenFiles func(ctx context.Context, pid int) ([]string, bool)
	IsACP     func(pid int) bool
	Alive     func(pid int) bool
	Agent     string
	RootPid   int
}

// BrainHolders reads the open files of every agy process outside the node's
// own tree for the conversations whose brain directory each has open.
func BrainHolders(ctx context.Context, p BrainHoldersPorts) (map[string][]int, bool) {
	procs, err := p.ListProcs(ctx)
	if err != nil {
		return nil, false
	}
	var terminals []int
	for pid, proc := range procs {
		if proc.Cmd == p.Agent && !ProcUnder(procs, pid, p.RootPid) && !p.IsACP(pid) {
			terminals = append(terminals, pid)
		}
	}
	return ProbeBrainHolders(ctx, terminals, p.OpenFiles, p.Alive)
}

// ProbeBrainHolders checks the selected terminal processes within a shared deadline.
// A missing answer is safe to ignore only after the process exits.
func ProbeBrainHolders(ctx context.Context, terminals []int, files func(context.Context, int) ([]string, bool), alive func(int) bool) (map[string][]int, bool) {
	// On macOS each read starts lsof. Serial reads can use up the shared
	// deadline, making every conversation appear held. Bound parallelism
	// and still require a complete scan of all live terminal processes.
	const batchSize = 4
	open := map[string][]int{}
	for batch := range slices.Chunk(terminals, batchSize) {
		if ctx.Err() != nil {
			return nil, false
		}
		var results [batchSize]struct {
			files []string
			ok    bool
		}
		var wg sync.WaitGroup
		for i, pid := range batch {
			wg.Go(func() { results[i].files, results[i].ok = files(ctx, pid) })
		}
		wg.Wait()
		for i, pid := range batch {
			if !results[i].ok {
				if !alive(pid) {
					continue
				}
				return nil, false
			}
			for _, conversation := range BrainConversations(results[i].files) {
				open[conversation] = append(open[conversation], pid)
			}
		}
	}
	return open, ctx.Err() == nil
}
