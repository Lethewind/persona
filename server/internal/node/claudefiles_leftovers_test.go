//go:build !node_shard || node_claude

package node

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/procinfo"
)

// writeRegistration writes sessions/<pid>.json as Claude Code does, with procStart, an hour old.
func writeRegistration(t testing.TB, sessions string, pid int, procStart string) string {
	t.Helper()
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"pid":%d,"sessionId":"0bd545f1-681d-4d98-bf5a-%012d","cwd":"/work/app","procStart":%q,"kind":"interactive",`+
		`"entrypoint":"cli","status":"idle"}`, pid, pid, procStart)
	path := filepath.Join(sessions, fmt.Sprintf("%d.json", pid))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(path, old, old)
	return path
}

// ownProcStart is this process's start as Claude Code would write it in procStart ("" where none is written).
func ownProcStart() string {
	mark := procinfo.StartMark(os.Getpid())
	if _, after, ok := strings.Cut(mark, ":"); ok {
		return after
	}
	return mark
}

// A sessions directory keeps the file of every claude that did not exit cleanly: thousands on the hub machine of
// #19447. Their pids are passed over by name when no process has them, before any stat, read or /proc look; a file
// whose pid runs is still checked against its start, so a reused pid does not make a stale file live.
func TestLiveClaudesPassesOverPIDsNoProcessHas(t *testing.T) {
	dir := t.TempDir()
	sessions := filepath.Join(dir, "sessions")
	self := os.Getpid()
	live := writeRegistration(t, sessions, self, ownProcStart())
	const exited, reused = 4_000_001, 4_000_002
	gone := writeRegistration(t, sessions, exited, "1")
	other := writeRegistration(t, sessions, reused, "1")

	prev, prevFrom := runningPIDs, runningPIDsFrom
	runningPIDs = func() map[int]bool { return map[int]bool{self: true, reused: true} }
	runningPIDsFrom = 1
	t.Cleanup(func() { runningPIDs, runningPIDsFrom = prev, prevFrom })

	n := &Node{sessionScope: &nodeSessionScope{claude: dir}}
	got := n.liveClaudes()
	if len(got) != 1 || got[0].pid != self {
		t.Fatalf("live claudes %+v, want only pid %d", got, self)
	}
	n.cfiles.mu.Lock()
	_, readGone := n.cfiles.files[gone]
	_, readLive := n.cfiles.files[live]
	_, readOther := n.cfiles.files[other]
	n.cfiles.mu.Unlock()
	if readGone {
		t.Errorf("the file of a pid no process has was read")
	}
	if !readLive || !readOther {
		t.Errorf("files of running pids not read (live %v, reused %v)", readLive, readOther)
	}
}

// Where processes are not listed (runningPIDs nil: not Linux, or /proc unreadable) every file is checked as before.
func TestLiveClaudesWithoutProcessListChecksEveryFile(t *testing.T) {
	dir := t.TempDir()
	sessions := filepath.Join(dir, "sessions")
	writeRegistration(t, sessions, os.Getpid(), ownProcStart())
	gone := writeRegistration(t, sessions, 4_000_001, "1")

	prev := runningPIDs
	runningPIDs = func() map[int]bool { return nil }
	t.Cleanup(func() { runningPIDs = prev })

	n := &Node{sessionScope: &nodeSessionScope{claude: dir}}
	got := n.liveClaudes()
	if len(got) != 1 || got[0].pid != os.Getpid() {
		t.Fatalf("live claudes %+v, want only pid %d", got, os.Getpid())
	}
	n.cfiles.mu.Lock()
	_, readGone := n.cfiles.files[gone]
	n.cfiles.mu.Unlock()
	if !readGone {
		t.Errorf("without a process list the exited claude's file was not checked")
	}
}

// A sessions directory is listed again only when its modification time moved, and never kept from a listing made
// within claudeFileRacy of that time (a file created in the same clock tick would leave it as it was).
func TestClaudeFilesListsADirectoryAgainOnlyWhenItChanged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	writeRegistration(t, dir, 101, "1")
	old := time.Now().Add(-time.Minute).Truncate(time.Second)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	var c claudeFiles
	if got := c.jsonNames(dir); !slices.Equal(got, []string{"101.json"}) {
		t.Fatalf("first listing %v", got)
	}

	// A file added with the directory's time put back: the kept listing is what this call returns.
	writeRegistration(t, dir, 102, "1")
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	if got := c.jsonNames(dir); !slices.Equal(got, []string{"101.json"}) {
		t.Fatalf("unchanged directory listed again: %v", got)
	}

	// Its time moved: listed again, sorted, other names left out.
	if err := os.WriteFile(filepath.Join(dir, "102.0123.key"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	moved := old.Add(10 * time.Second)
	if err := os.Chtimes(dir, moved, moved); err != nil {
		t.Fatal(err)
	}
	if got := c.jsonNames(dir); !slices.Equal(got, []string{"101.json", "102.json"}) {
		t.Fatalf("changed directory listed %v, want both files", got)
	}

	// Modified just now: listed every time until the time is older than claudeFileRacy.
	writeRegistration(t, dir, 103, "1")
	now := time.Now()
	if err := os.Chtimes(dir, now, now); err != nil {
		t.Fatal(err)
	}
	c.jsonNames(dir)
	writeRegistration(t, dir, 104, "1")
	if err := os.Chtimes(dir, now, now); err != nil {
		t.Fatal(err)
	}
	if got := c.jsonNames(dir); len(got) != 4 {
		t.Fatalf("racy listing kept: %v", got)
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if got := c.jsonNames(dir); got != nil {
		t.Fatalf("removed directory listed %v", got)
	}
}
