package cursor

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestCursorProcVisibilityRequired(t *testing.T) {
	const base = "15 1 0:5 / /proc rw,nosuid - proc proc rw"
	for _, tc := range []struct {
		info     string
		complete bool
	}{
		{base, true}, {base + ",hidepid=0", true}, {base + ",hidepid=off", true},
		{base + ",hidepid=2", false}, {base + ",hidepid=invisible", false},
		{"15 1 0:5 / /proc rw,hidepid=1 - proc proc rw", false},
		{"", false}, {"15 1 0:5 / /proc rw", false},
	} {
		if procListsAll([]byte(tc.info)) != tc.complete {
			t.Errorf("unexpected coverage for %q", tc.info)
		}
	}
}

func TestCursorProcScanRequiresEveryDescriptor(t *testing.T) {
	root := t.TempDir()
	targets := []string{filepath.Join(root, "session.db")}
	probe := func(want bool) {
		t.Helper()
		found, complete := inspectOpenPaths(t.Context(), root, targets, 0)
		if complete != want || len(found) != 0 {
			t.Fatalf("found %v, complete=%v, want %v", found, complete, want)
		}
	}
	probe(false)
	if err := os.Mkdir(filepath.Join(root, strconv.Itoa(os.Getpid())), 0700); err != nil {
		t.Fatal(err)
	}
	probe(true)
	pid := filepath.Join(root, strconv.Itoa(os.Getpid()+1))
	if err := os.Mkdir(pid, 0700); err != nil {
		t.Fatal(err)
	}
	probe(false)
	fd := filepath.Join(pid, "fd")
	if err := os.Mkdir(fd, 0700); err != nil {
		t.Fatal(err)
	}
	probe(true)
	if err := os.WriteFile(filepath.Join(fd, "1"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	probe(false)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, ok := inspectOpenPaths(ctx, root, targets, 0); ok {
		t.Fatal("cancelled probe returned complete")
	}
	if err := os.Symlink(targets[0]+"-wal", filepath.Join(fd, "2")); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	found, ok := inspectOpenPaths(t.Context(), root, targets, 0)
	if ok || found[targets[0]] != os.Getpid()+1 {
		t.Fatalf("partial positive match lost: %v %v", found, ok)
	}
}

func TestCursorWriterScanResolvesLinkedStores(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	for _, id := range []int{os.Getpid(), os.Getpid() + 1} {
		if err := os.MkdirAll(filepath.Join(proc, strconv.Itoa(id), "fd"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	fd := filepath.Join(proc, strconv.Itoa(os.Getpid()+1), "fd", "8")
	db := filepath.Join(root, "store.db")
	resolved := filepath.Join(root, "real.db")
	if err := os.WriteFile(resolved, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(resolved, db); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	mapped, err := filepath.EvalSymlinks(resolved)
	if err != nil {
		t.Fatal(err)
	}
	quiet := func() bool {
		return procStoresQuiet(t.Context(), proc, []string{db})
	}
	if !quiet() {
		t.Fatal("quiet linked store rejected")
	}
	if err := os.Symlink(mapped, fd); err != nil {
		t.Fatal(err)
	}
	if quiet() {
		t.Error("open canonical database was missed")
	}
	if err := os.Remove(fd); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(resolved+"-wal", db+"-wal"); err != nil {
		t.Fatal(err)
	}
	if quiet() {
		t.Error("dangling sidecar link was ignored")
	}
	if err := os.WriteFile(resolved+"-wal", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mapped+"-wal", fd); err != nil {
		t.Fatal(err)
	}
	if quiet() {
		t.Error("open linked WAL was missed")
	}
}

func TestCursorWriterScanRegularSidecarsBesideLinkAndTarget(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	for _, pid := range []int{os.Getpid(), os.Getpid() + 1} {
		if err := os.MkdirAll(filepath.Join(proc, strconv.Itoa(pid), "fd"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	realDB := filepath.Join(root, "data")
	alias := filepath.Join(root, "store.db")
	if err := os.WriteFile(realDB, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDB, alias); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	for _, base := range []string{realDB, alias} {
		for _, suffix := range []string{"-wal", "-shm"} {
			if err := os.WriteFile(base+suffix, nil, 0600); err != nil {
				t.Fatal(err)
			}
			physical, err := filepath.EvalSymlinks(base + suffix)
			if err != nil {
				t.Fatal(err)
			}
			fd := filepath.Join(proc, strconv.Itoa(os.Getpid()+1), "fd", "12")
			if err := os.Symlink(physical, fd); err != nil {
				t.Fatal(err)
			}
			if procStoresQuiet(t.Context(), proc, []string{alias}) {
				t.Errorf("missed %s beside %s", suffix, base)
			}
			if err := os.Remove(fd); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !procStoresQuiet(t.Context(), proc, []string{alias}) {
		t.Fatal("closed sidecars held admission")
	}
}

// A user service cannot open even PID 1's descriptor table. Only a
// positively identified unrelated account can be outside its inventory.
func TestCursorAccountWriterInventory(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "store.db")
	if err := os.WriteFile(db, nil, 0600); err != nil {
		t.Fatal(err)
	}
	proc := filepath.Join(root, "proc")
	peer := filepath.Join(proc, strconv.Itoa(os.Getpid()+1))
	fdDir := filepath.Join(peer, "fd")
	for _, path := range []string{filepath.Join(proc, strconv.Itoa(os.Getpid())), fdDir} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	status := filepath.Join(peer, "status")
	identify := func(line string) {
		t.Helper()
		if err := os.WriteFile(status, []byte("Name:\ttask\nUid:\t"+line+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	quiet := func() bool { return procStoresQuiet(t.Context(), proc, []string{db}) }
	physical, err := filepath.EvalSymlinks(db)
	if err != nil {
		t.Fatal(err)
	}
	fd := filepath.Join(fdDir, "8")
	if err := os.Symlink(physical, fd); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	identify("0 0 0 0")
	if quiet() {
		t.Error("discarded a readable writer belonging to another user")
	}
	if err := os.Remove(fd); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fdDir, 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(fdDir, 0700)
	t.Run("denied table as a user service", func(t *testing.T) {
		if _, err := os.ReadDir(fdDir); !os.IsPermission(err) || os.Geteuid() <= 0 || os.Getuid() != os.Geteuid() {
			t.Skip("requires an unprivileged account with denied directory access")
		}
		if !quiet() {
			t.Error("unrelated account's denied descriptor table stalled a complete user scan")
		}
		identify("0 0 " + strconv.Itoa(os.Geteuid()) + " 0")
		if quiet() {
			t.Error("inaccessible task with the account's saved UID was ignored")
		}
		if err := os.Remove(status); err != nil {
			t.Fatal(err)
		}
		if quiet() {
			t.Error("unidentified task was ignored")
		}
	})
	if err := os.Chmod(fdDir, 0700); err != nil {
		t.Fatal(err)
	}
	identify("0 0 0 0")
	if err := os.Remove(fdDir); err != nil {
		t.Fatal(err)
	}
	if quiet() {
		t.Error("missing descriptor table was treated as a permission denial")
	}
}

func TestCursorOnlyExcludeDeniedForeignProcess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "status")
	proc, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Close()
	denied := &os.PathError{Op: "open", Path: filepath.Join(dir, "fd"), Err: os.ErrPermission}
	if unrelatedProcTable(proc, denied, 1001) {
		t.Fatal("missing identity was accepted")
	}
	for _, tc := range []struct {
		status string
		want   bool
	}{
		{"Name:\tinit\nUid:\t0 0 0 0\nGid:\t0 0 0 0\n", true},
		{"Uid: 1002 1002 1002 1002", true},
		{"Uid: 1001 1001 1001 1001", false},
		{"Uid: 1001 0 0 0", false},
		{"Uid: 0 1001 0 0", false},
		{"Uid: 0 0 1001 0", false},
		{"Uid: 0 0 0 1001", false},
		{"Uid: 0 0 0", false},
		{"Uid: 0 0 0 bad", false},
		{"Uid: 0 0 0 4294967295", false},
		{"Uid: 0 0 0 4294967296", false},
		{"Uid: 0 0 0 0\nUid: 0 0 0 0", false},
		{"Name: x\nGid: 0 0 0 0", false},
	} {
		if err := os.WriteFile(path, []byte(tc.status), 0600); err != nil {
			t.Fatal(err)
		}
		if unrelatedProcTable(proc, denied, 1001) != tc.want {
			t.Errorf("wrong scope for %q", tc.status)
		}
		if unrelatedProcTable(proc, os.ErrNotExist, 1001) || unrelatedProcTable(proc, nil, 1001) || unrelatedProcTable(proc, denied, 0) || unrelatedProcTable(proc, denied, -1) {
			t.Fatalf("unexpected permission or caller for %q", tc.status)
		}
	}
}

// A denial and the identity used to classify it must refer to the same
// process, even when its numeric directory is recycled between reads.
func TestCursorDeniedTableKeepsProcessIdentity(t *testing.T) {
	root := t.TempDir()
	pid := filepath.Join(root, "123")
	makeTask := func(ids string) {
		t.Helper()
		if err := os.Mkdir(pid, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pid, "status"), []byte("Uid: "+ids), 0600); err != nil {
			t.Fatal(err)
		}
	}
	makeTask("1001 1001 1001 1001")
	proc, err := os.OpenRoot(pid)
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Close()
	if err := os.Rename(pid, filepath.Join(root, "old")); err != nil {
		t.Skipf("directory rename unavailable: %v", err)
	}
	makeTask("0 0 0 0")
	if unrelatedProcTable(proc, os.ErrPermission, 1001) {
		t.Fatal("a new process at the old path hid a same-account denial")
	}
}
