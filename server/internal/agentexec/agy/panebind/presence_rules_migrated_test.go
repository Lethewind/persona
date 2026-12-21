package panebind_test

// Migrated from server/internal/node/agypresence_test.go (#33387, W10-1c2).
// These are the pure presence classification tables: open-file conversation
// selection, /proc/locks DevIno parsing and the lock-probe/transcript-fallback
// decision. The root helpers are thin wrappers over panebind; the fallback test
// ports the hook-overridden root call to panebind.HeldWith with explicit clock
// and probe. Assertions and table rows are preserved verbatim; only root
// aliases resolve to the exported domain API and the temp-transcript writer is
// re-homed here with the migPb prefix. Real-flock, /proc/locks, herdrNode
// and RPC suites stay in the node root package.

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
)

const (
	migPbTestID      = "11111111-2222-4333-8444-555555555555"
	migPbOtherTestID = "22222222-3333-4444-8555-666666666666"
)

func TestAgyPresenceConversation(t *testing.T) {
	lock := func(id string) string { return "/home/u/.gemini/antigravity-cli/presence/" + id + ".lock" }
	for _, tc := range []struct {
		name  string
		files []string
		want  string
	}{
		{"one", []string{"/dev/null", lock(migPbTestID), "socket:[1]"}, migPbTestID},
		{"same twice", []string{lock(migPbTestID), lock(migPbTestID)}, migPbTestID},
		{"two conversations", []string{lock(migPbTestID), lock(migPbOtherTestID)}, ""},
		{"not a presence dir", []string{"/tmp/other/" + migPbTestID + ".lock"}, ""},
		{"not a conversation", []string{lock("settings")}, ""},
		{"none", nil, ""},
	} {
		if got := panebind.PresenceConversation(tc.files); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestProcLocksHasDevIno(t *testing.T) {
	for _, tc := range []struct {
		name  string
		table string
		major uint32
		minor uint32
		ino   uint64
		want  bool
	}{
		{
			name:  "matching FLOCK ADVISORY WRITE",
			table: "1: FLOCK  ADVISORY  WRITE 12345 08:01:67890 0 EOF\n",
			major: 8, minor: 1, ino: 67890, want: true,
		},
		{
			name:  "matching hex major and minor lowercase",
			table: "8: FLOCK  ADVISORY  WRITE 9 00:2c:3445397 0 EOF\n",
			major: 0, minor: 0x2c, ino: 3445397, want: true,
		},
		{
			name:  "matching uppercase hex and large major/minor and 64-bit inode",
			table: "42: FLOCK  ADVISORY  WRITE 0 103:10A0B1:9007199254740993 0 EOF\n",
			major: 0x103, minor: 0x10a0b1, ino: 9007199254740993, want: true,
		},
		{
			name:  "matching MANDATORY FLOCK WRITE with tabs and CRLF",
			table: "7:\tFLOCK\tMANDATORY\tWRITE\t88\tfe:0f:123456\t0\tEOF\r\n",
			major: 0xfe, minor: 0x0f, ino: 123456, want: true,
		},
		{
			name: "match on later line after unrelated entries",
			table: "1: POSIX  ADVISORY  WRITE 100 08:01:67890 0 EOF\n" +
				"2: FLOCK  ADVISORY  READ  101 08:01:67890 0 EOF\n" +
				"3: -> FLOCK  ADVISORY  WRITE 102 08:01:67890 0 EOF\n" +
				"4: FLOCK  ADVISORY  WRITE 103 08:01:67890 0 EOF\n",
			major: 8, minor: 1, ino: 67890, want: true,
		},
		{
			name:  "waiter line with arrow does not hold lock",
			table: "8: -> FLOCK  ADVISORY  WRITE 12 00:2c:3445397 0 EOF\n",
			major: 0, minor: 0x2c, ino: 3445397, want: false,
		},
		{
			name:  "shared FLOCK READ does not match",
			table: "1: FLOCK  ADVISORY  READ  12345 08:01:67890 0 EOF\n",
			major: 8, minor: 1, ino: 67890, want: false,
		},
		{
			name:  "POSIX lock does not match",
			table: "1: POSIX  ADVISORY  WRITE 12345 08:01:67890 0 EOF\n",
			major: 8, minor: 1, ino: 67890, want: false,
		},
		{
			name:  "OFDLCK does not match",
			table: "1: OFDLCK ADVISORY  WRITE -1 08:01:67890 0 EOF\n",
			major: 8, minor: 1, ino: 67890, want: false,
		},
		{
			name:  "LEASE does not match",
			table: "1: LEASE  ACTIVE    WRITE 12345 08:01:67890 0 EOF\n",
			major: 8, minor: 1, ino: 67890, want: false,
		},
		{
			name:  "wrong major",
			table: "1: FLOCK  ADVISORY  WRITE 12345 09:01:67890 0 EOF\n",
			major: 8, minor: 1, ino: 67890, want: false,
		},
		{
			name:  "wrong minor",
			table: "1: FLOCK  ADVISORY  WRITE 12345 08:02:67890 0 EOF\n",
			major: 8, minor: 1, ino: 67890, want: false,
		},
		{
			name:  "wrong inode",
			table: "1: FLOCK  ADVISORY  WRITE 12345 08:01:67891 0 EOF\n",
			major: 8, minor: 1, ino: 67890, want: false,
		},
		{
			name:  "empty table",
			table: "",
			major: 8, minor: 1, ino: 67890, want: false,
		},
		{
			name: "malformed and truncated lines ignored",
			table: "\n" +
				"garbage line\n" +
				": FLOCK ADVISORY WRITE 1 08:01:67890 0 EOF\n" +
				"abc: FLOCK ADVISORY WRITE 1 08:01:67890 0 EOF\n" +
				"1: FLOCK ADVISORY WRITE notpid 08:01:67890 0 EOF\n" +
				"1: FLOCK ADVISORY WRITE 1 08:01:67890\n" +
				"1: FLOCK ADVISORY WRITE 1 08:01:67890 0\n" +
				"1: FLOCK ADVISORY WRITE 1 08:01 0 EOF\n" +
				"1: FLOCK ADVISORY WRITE 1 zz:01:67890 0 EOF\n" +
				"1: FLOCK ADVISORY WRITE 1 08:01:notino 0 EOF\n",
			major: 8, minor: 1, ino: 67890, want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := panebind.LocksHasDevIno([]byte(tc.table), tc.major, tc.minor, tc.ino); got != tc.want {
				t.Fatalf("procLocksHasDevIno(%q, %d, %d, %d) = %v, want %v", tc.table, tc.major, tc.minor, tc.ino, got, tc.want)
			}
			// The sweep's one read of the table agrees (#21257).
			if got := panebind.LocksHeld([]byte(tc.table))[panebind.LockFile{Major: tc.major, Minor: tc.minor, Ino: tc.ino}]; got != tc.want {
				t.Fatalf("procLocksHeld(%q) has %d:%d:%d = %v, want %v", tc.table, tc.major, tc.minor, tc.ino, got, tc.want)
			}
		})
	}
}

func migPbWriteTranscriptAt(t *testing.T, dir, id, rel string, mtime time.Time) string {
	t.Helper()
	p := filepath.Join(dir, "brain", id, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"step_index":0,"type":"USER_INPUT","content":"hi"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAgyPresenceHeldFallback(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

	state := panebind.LockMissing
	// The root suite overrode agyPresenceLockProbe/agyPresenceNow; here the same
	// stub probe and fixed clock are passed straight to the domain decision.
	held := func(conversation string) bool {
		return panebind.HeldWith(dir, conversation, agytranscript.TranscriptPath, agytranscript.FullTranscriptPath, now,
			func(string) panebind.LockState { return state }, nil)
	}

	// No presence file: never held even when the transcript was just written.
	migPbWriteTranscriptAt(t, dir, migPbTestID, agytranscript.TranscriptPath, now.Add(-5*time.Second))
	if held(migPbTestID) {
		t.Fatal("missing presence file read as held")
	}

	// Lock table explicitly says held: held even with no transcript.
	state = panebind.LockHeld
	if !held(migPbOtherTestID) {
		t.Fatal("lock-table held state read as free")
	}

	// Lock table explicitly says free: NOT held even when transcript was just written.
	state = panebind.LockFree
	if held(migPbTestID) {
		t.Fatal("lock-table free state fell back to transcript mtime")
	}

	// Unknown lock state (non-Linux or unreadable /proc/locks): falls back to recent transcript writes.
	state = panebind.LockUnknown
	if held(migPbOtherTestID) {
		t.Fatal("presence file without transcript read as held")
	}
	if !held(migPbTestID) {
		t.Fatal("presence file with recent transcript.jsonl write read as free")
	}

	// Exact active-window boundary (60s): quiet again.
	migPbWriteTranscriptAt(t, dir, migPbTestID, agytranscript.TranscriptPath, now.Add(-panebind.PresenceActiveWindow))
	if held(migPbTestID) {
		t.Fatal("stale transcript at active-window boundary read as held")
	}

	// Recent transcript_full.jsonl takes precedence over an older transcript.jsonl.
	migPbWriteTranscriptAt(t, dir, migPbTestID, agytranscript.FullTranscriptPath, now.Add(-10*time.Second))
	if !held(migPbTestID) {
		t.Fatal("presence file with recent transcript_full.jsonl write read as free")
	}

	// Both stale: not held.
	migPbWriteTranscriptAt(t, dir, migPbTestID, agytranscript.FullTranscriptPath, now.Add(-2*time.Minute))
	if held(migPbTestID) {
		t.Fatal("stale transcripts read as held")
	}
}
