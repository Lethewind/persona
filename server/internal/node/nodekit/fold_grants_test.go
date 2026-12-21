package nodekit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// Folded-call grants (#23568): the in-memory session × original-tool grant table must be
// concurrency-safe, scope grants to (session, inner name), and clean up per
// session. It is memory-only by construction (no file or rule writes).

func TestFoldGrantTableScopingAndCleanup(t *testing.T) {
	var g FoldGrantTable
	const s1, s2 = "session-1", "session-2"

	if g.Allow(s1, "mail_send") {
		t.Fatal("empty table must not allow")
	}
	g.Grant(s1, "mail_send")
	g.Grant(s1, "todo_list")
	g.Grant(s2, "mail_send") // same inner name, different session

	if !g.Allow(s1, "mail_send") || !g.Allow(s1, "todo_list") {
		t.Fatal("s1 grants missing")
	}
	if !g.Allow(s2, "mail_send") {
		t.Fatal("s2 grant missing")
	}
	if g.Allow(s1, "kb_search") {
		t.Fatal("ungranted inner name must not be allowed")
	}
	if g.Len() != 2 {
		t.Fatalf("sessions = %d, want 2", g.Len())
	}
	if names := g.Names(s1); len(names) != 2 {
		t.Fatalf("s1 names = %v, want 2", names)
	}

	// Clearing one session leaves the other intact.
	g.ClearSession(s1)
	if g.Allow(s1, "mail_send") || g.Allow(s1, "todo_list") {
		t.Fatal("ClearSession must drop every grant of the session")
	}
	if !g.Allow(s2, "mail_send") {
		t.Fatal("ClearSession of s1 must not touch s2")
	}
	if g.Len() != 1 {
		t.Fatalf("sessions after clear = %d, want 1", g.Len())
	}

	// Clearing an unknown session and the whole table are safe.
	g.ClearSession("does-not-exist")
	g.Clear()
	if g.Len() != 0 || g.Allow(s2, "mail_send") {
		t.Fatal("Clear must empty the table")
	}

	// Nil receiver and empty keys never panic.
	var nilTable *FoldGrantTable
	nilTable.Grant(s1, "mail_send")
	if nilTable.Allow(s1, "mail_send") || nilTable.Len() != 0 || len(nilTable.Names(s1)) != 0 {
		t.Fatal("nil table must be a safe no-op")
	}
	g.Grant("", "mail_send")
	g.Grant(s1, "")
	if g.Len() != 0 {
		t.Fatal("empty keys must not create records")
	}
}

func TestFoldGrantTableConcurrent(t *testing.T) {
	var g FoldGrantTable
	const sessions, goroutines, grants = 16, 8, 64
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < grants; j++ {
				session := "s-" + strconv.Itoa(j%sessions)
				inner := "tool_" + strconv.Itoa(j)
				g.Grant(session, inner)
				_ = g.Allow(session, inner)
				if j%17 == 0 {
					g.ClearSession(session)
				}
			}
		}(i)
	}
	wg.Wait()
	// The table must remain usable and internally consistent after the race.
	g.Grant("final", "mail_send")
	if !g.Allow("final", "mail_send") {
		t.Fatal("grant after concurrent use failed")
	}
}

func TestFoldGrantTableBounds(t *testing.T) {
	var g FoldGrantTable
	// Per-session name cap fails closed: beyond foldGrantMaxNames new names are
	// not stored (existing grants still work).
	session := "bounded"
	for i := 0; i < foldGrantMaxNames+10; i++ {
		g.Grant(session, "tool_"+strconv.Itoa(i))
	}
	if got := len(g.Names(session)); got != foldGrantMaxNames {
		t.Fatalf("names per session = %d, want cap %d", got, foldGrantMaxNames)
	}
	if !g.Allow(session, "tool_0") {
		t.Fatal("first grant must survive the cap")
	}
	// Session cap evicts rather than growing without bound.
	for s := 0; s < foldGrantMaxSessions+50; s++ {
		g.Grant("session-"+strconv.Itoa(s), "tool")
	}
	if g.Len() > foldGrantMaxSessions {
		t.Fatalf("sessions = %d, must be bounded by %d", g.Len(), foldGrantMaxSessions)
	}
}

func TestFoldGrantTablePersistenceAndRedLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fold-grants.json")

	// Missing file binds cleanly with no error.
	var g1 FoldGrantTable
	if err := g1.BindFile(path); err != nil {
		t.Fatalf("BindFile on missing file: %v", err)
	}

	g1.Grant("s1", "todo_list")
	g1.Grant("s1", "mail_send")
	g1.Grant("s2", "todo_create")

	// Exact reject set, SensitiveWriteName, and unlock/disarm tools are never recorded or persisted.
	blocked := []string{
		"secret_run", "secret_handoff", "secret_store", "command_input",
		"personal_unlock", "auth_relay", "ask_user", "ui_confirm",
		"urgent_call", "phone_home_control", "computer_run", "browser_run",
		"iphone_do", "cloud_host_action", "machine_redeploy",
		"launcher_import", "skill_import",
		"mail_set_password", "api_token_create", "oauth_login", "pin_verify", "otp_check",
		"vault_unlock", "alarm_disarm", "SECRET_RUN",
	}
	for _, tool := range blocked {
		g1.Grant("s1", tool)
		if g1.Allow("s1", tool) {
			t.Fatalf("blocked tool %q was allowed in memory", tool)
		}
	}

	// Verify file exists with 0600 permissions and versioned format.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("file mode = %04o, want 0600", perm)
	}

	// Fresh table reloads valid grants across restart.
	var g2 FoldGrantTable
	if err := g2.BindFile(path); err != nil {
		t.Fatalf("BindFile reload: %v", err)
	}
	if !g2.Allow("s1", "todo_list") || !g2.Allow("s1", "mail_send") || !g2.Allow("s2", "todo_create") {
		t.Fatal("reloaded table missing valid grants")
	}
	for _, tool := range blocked {
		if g2.Allow("s1", tool) {
			t.Fatalf("blocked tool %q survived reload", tool)
		}
	}

	// ClearSession persists removal to disk.
	g2.ClearSession("s1")
	var g3 FoldGrantTable
	if err := g3.BindFile(path); err != nil {
		t.Fatalf("BindFile after ClearSession: %v", err)
	}
	if g3.Allow("s1", "todo_list") || g3.Allow("s1", "mail_send") {
		t.Fatal("ClearSession did not persist removal")
	}
	if !g3.Allow("s2", "todo_create") {
		t.Fatal("ClearSession removed unrelated session s2")
	}

	// Clear persists full wipe to disk.
	g3.Clear()
	var g4 FoldGrantTable
	if err := g4.BindFile(path); err != nil {
		t.Fatalf("BindFile after Clear: %v", err)
	}
	if g4.Len() != 0 {
		t.Fatalf("Clear did not persist wipe: len=%d", g4.Len())
	}

	// Hand-crafted disk file with blocked tools + stale session + over-cap names/sessions: BindFile enforces all guards.
	now := time.Now().UTC()
	staleAt := now.Add(-(foldGrantStale + time.Hour))
	injected := map[string]any{
		"version": 1,
		"sessions": map[string]any{
			"live": map[string]any{
				"touched": now,
				"names":   append([]string{"todo_list"}, blocked...),
			},
			"stale": map[string]any{
				"touched": staleAt,
				"names":   []string{"todo_list"},
			},
		},
	}
	raw, _ := json.Marshal(injected)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var g5 FoldGrantTable
	if err := g5.BindFile(path); err != nil {
		t.Fatalf("BindFile injected: %v", err)
	}
	if !g5.Allow("live", "todo_list") {
		t.Fatal("valid grant dropped from injected file")
	}
	if g5.Allow("stale", "todo_list") {
		t.Fatal("stale session (>7d) was not dropped on load")
	}
	for _, tool := range blocked {
		if g5.Allow("live", tool) {
			t.Fatalf("blocked tool %q loaded from disk", tool)
		}
	}

	// Corrupt JSON fails closed: clears existing memory and returns error without panic.
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g5.BindFile(path); err == nil {
		t.Fatal("corrupt JSON returned nil error")
	}
	if g5.Len() != 0 || g5.Allow("live", "todo_list") {
		t.Fatal("corrupt JSON did not fail closed")
	}

	// Unsupported version fails closed.
	g5.Grant("s1", "todo_list")
	if err := os.WriteFile(path, []byte(`{"version":99,"sessions":{"s1":{"touched":"2026-12-21T00:00:00Z","names":["todo_list"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g5.BindFile(path); err == nil {
		t.Fatal("unsupported version returned nil error")
	}
	if g5.Len() != 0 {
		t.Fatal("unsupported version did not fail closed")
	}
}

func TestFoldGrantTablePersistedConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fold-grants.json")
	var g FoldGrantTable
	if err := g.BindFile(path); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := range 20 {
				sid := "s-" + strconv.Itoa(j%4)
				g.Grant(sid, "todo_"+strconv.Itoa(worker)+"_"+strconv.Itoa(j))
				_ = g.Allow(sid, "todo_"+strconv.Itoa(worker)+"_"+strconv.Itoa(j))
				if j%11 == 0 {
					g.ClearSession(sid)
				}
			}
		}(i)
	}
	wg.Wait()
	g.Grant("final", "todo_list")
	var reloaded FoldGrantTable
	if err := reloaded.BindFile(path); err != nil {
		t.Fatalf("reload after concurrent writes: %v", err)
	}
	if !reloaded.Allow("final", "todo_list") {
		t.Fatal("final grant missing after concurrent persisted use")
	}
}
