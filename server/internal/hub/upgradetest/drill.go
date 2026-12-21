// Package upgradetest provides disposable database, process, and recovery fixtures for Hub upgrade tests.
//
//persona:layer testkit
package upgradetest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/update"
)

type drillManifest struct {
	FromVersion string             `json:"from_version"`
	ToVersion   string             `json:"to_version"`
	Files       []backup.FileEntry `json:"files"`
	Previous    []string           `json:"previous_programs"`
	Databases   []struct {
		Part     string `json:"part"`
		Identity string `json:"identity"`
		Parked   string `json:"parked_database"`
		From     int64  `json:"from_generation"`
		To       int64  `json:"to_generation"`
		Park     string `json:"park_command"`
		Restore  string `json:"restore_command"`
	} `json:"databases"`
}

func Database(t *testing.T, base string, set db.Sets, options ...db.OpenOption) (string, string) {
	t.Helper()
	dsn, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	if dsn == base {
		t.Skip("the recovery drill requires permission to create and rename disposable databases")
	}
	d, err := db.Open(t.Context(), dsn, set, options...)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	identity, err := d.Identity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if set == db.ManagerSet {
		if err := d.MarkMovedIn(t.Context(), "fresh install"); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `CREATE TABLE upgrade_drill_entries (id int PRIMARY KEY, body text NOT NULL);
			INSERT INTO upgrade_drill_entries VALUES (1, 'first')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return dsn, identity
}

func ReadManifest(t *testing.T, root string) (drillManifest, string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(root, "*", "manifest.json"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected one complete manifest, got %v: %v", matches, err)
	}
	var m drillManifest
	raw, err := os.ReadFile(matches[0])
	if err != nil || json.Unmarshal(raw, &m) != nil {
		t.Fatalf("read recovery manifest: %v", err)
	}
	destination := filepath.Dir(matches[0])
	if info, err := os.Stat(matches[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("manifest permissions: %v %v", info, err)
	}
	for _, dir := range []string{root, destination} {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("backup directory permissions: %v %v", info, err)
		}
	}
	for _, file := range m.Files {
		path := filepath.Join(destination, file.Path)
		info, err := os.Stat(path)
		mode := os.FileMode(0o600)
		if strings.HasPrefix(file.Path, "programs/") {
			mode = 0o700
		}
		if err != nil || info.Mode().Perm() != mode || file.Mode != uint32(mode) {
			t.Fatalf("backup material permissions: %s: %v %v", file.Path, info, err)
		}
		data, err := os.ReadFile(path)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != file.SHA256 {
			t.Fatalf("backup material checksum: %s %v", file.Path, err)
		}
	}
	if m.FromVersion != "v1.0.0" || m.ToVersion != "v2.0.0" {
		t.Fatalf("manifest versions = %s -> %s", m.FromVersion, m.ToVersion)
	}
	return m, destination
}

func CheckDatabases(t *testing.T, m drillManifest, want map[string]string) {
	t.Helper()
	got := make(map[string]string)
	from := map[string]int64{"hub": db.CurrentCompatibility(db.HubMigrationTrack()).Write.Max, "manager": 1}
	for _, d := range m.Databases {
		if d.From != from[d.Part] || d.To != d.From+1 {
			t.Fatalf("bad generation transition for %s: %d -> %d", d.Part, d.From, d.To)
		}
		got[d.Part] = d.Identity
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("manifest covers %v, want %v", got, want)
	}
}

func Restore(t *testing.T, base, root, target, destination string, m drillManifest) {
	t.Helper()
	for _, d := range m.Databases {
		for _, command := range []string{d.Park, d.Restore} {
			out, err := exec.CommandContext(t.Context(), "sh", "-c", command).CombinedOutput()
			if err != nil {
				t.Fatalf("manifest restore for %s: %v\n%s", d.Part, err, out)
			}
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, err := pgx.Connect(ctx, base)
			if err == nil {
				_, err = conn.Exec(ctx, "DROP DATABASE "+pgx.Identifier{d.Parked}.Sanitize())
				conn.Close(ctx)
			}
			if err != nil {
				t.Errorf("clean up parked drill database: %v", err)
			}
		})
	}
	for _, f := range m.Files {
		if runtimeFile, ok := strings.CutPrefix(f.Path, "runtime/"); ok {
			data, err := os.ReadFile(filepath.Join(destination, f.Path))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, runtimeFile), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(m.Previous) != 1 || filepath.Dir(m.Previous[0]) != filepath.Join(destination, "programs") {
		t.Fatalf("unexpected previous program paths: %v", m.Previous)
	}
	if err := update.Restore(target, m.Previous[0]); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"controlled-upgrade/attempt.json", "update/pending.json"} {
		if err := os.Rename(filepath.Join(root, name), filepath.Join(destination, filepath.Base(name))); err != nil {
			t.Fatal(err)
		}
	}
}

func CheckOldRows(t *testing.T, managerURL string) {
	t.Helper()
	d, err := db.Open(t.Context(), managerURL, db.ManagerSet)
	if err != nil {
		t.Fatalf("previous Manager compatibility gate: %v", err)
	}
	defer d.Close()
	var data string
	if err := d.QueryRow(t.Context(), `SELECT string_agg(body, ',' ORDER BY id) FROM upgrade_drill_entries`).Scan(&data); err != nil || data != "first,last" {
		t.Fatalf("predecessor data = %q: %v", data, err)
	}
}

// Address is a free loopback address for the reference Hub, which binds it only after its config is written. A port
// from 127.0.0.1:0 is in the kernel's ephemeral range, which every :0 listener and outgoing connection of the tests
// beside this one draws from: under the canary's load one took it first and the Hub exited at once ("bind: address
// already in use", #28050). A port below that range, chosen at random and checked free, is left to fixed-port listeners.
func Address(t *testing.T) string {
	t.Helper()
	low, high := 10000, 32767 // below Linux's default ephemeral range (32768-60999) and macOS's (49152-65535)
	if b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range"); err == nil {
		if f := strings.Fields(string(b)); len(f) == 2 {
			if first, err := strconv.Atoi(f[0]); err == nil && first-1 > low {
				high = min(high, first-1)
			}
		}
	}
	for range 100 {
		address := fmt.Sprintf("127.0.0.1:%d", low+rand.IntN(high-low+1))
		if listener, err := osproc.Listen("tcp", address); err == nil {
			listener.Close()
			return address
		}
	}
	t.Fatal("no free loopback port below the ephemeral range")
	return ""
}

type drillProgram struct {
	stopped <-chan struct{}
}

func StartProgram(t *testing.T, program string, env []string) drillProgram {
	t.Helper()
	output, err := os.CreateTemp(t.TempDir(), "reference-hub-*.log")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(program, "hub", "run")
	cmd.Env, cmd.Stdout, cmd.Stderr = env, output, output
	err = cmd.Start()
	output.Close()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(12 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
		if t.Failed() {
			log, _ := os.ReadFile(output.Name())
			t.Logf("reference Hub log:\n%s", log)
		}
	})
	return drillProgram{done}
}

func (p drillProgram) WaitExit(t *testing.T) {
	t.Helper()
	select {
	case <-p.stopped:
	case <-time.After(20 * time.Second):
		t.Fatal("Hub remained up after failing the committed cutover")
	}
}

// DrillRequirements renders the preflight requirement JSON for a Hub split-table
// reference drill. It lives in this test helper so the Hub root test package
// keeps its size ratchet unchanged.
func DrillRequirements(includeHub bool) string {
	if includeHub {
		return fmt.Sprintf(`{"format":1,"hub_from_generation":%d,"manager_from_generation":1}`,
			db.CurrentCompatibility(db.HubMigrationTrack()).Write.Max)
	}
	return `{"format":1,"manager_from_generation":1}`
}
