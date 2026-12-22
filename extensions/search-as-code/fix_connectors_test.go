package main

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Regression tests for the connector review findings (connectors.go).

func TestAntigravityKeepsStepsAfterAnOverlongLine(t *testing.T) {
	dir := t.TempDir()
	huge := `{"step_index":1,"type":"PLANNER_RESPONSE","content":"` + strings.Repeat("x", maxSessionFileBytes+10) + `"}`
	body := `{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>tune the QUARTZWREN cache</USER_REQUEST>"}` + "\n" +
		huge + "\n" +
		`{"step_index":2,"type":"PLANNER_RESPONSE","content":"Raised the TTL of the cache."}` + "\n"
	writeFile(t, filepath.Join(dir, ".system_generated", "logs", "transcript.jsonl"), body)
	rec := parseAntigravity(dir, "c1", "antigravity")
	if rec == nil || len(rec.Turns) != 2 || !strings.Contains(rec.Turns[1].Text, "Raised the TTL") {
		t.Fatalf("steps after an overlong line must survive: %+v", rec)
	}
}

func TestEachLineSkipsOnlyOverlongLines(t *testing.T) {
	var got []string
	in := "a\r\n" + strings.Repeat("b", 200<<10) + "\nccc\n\ndd"
	if err := eachLine(strings.NewReader(in), 100<<10, func(l []byte) { got = append(got, string(l)) }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "|") != "a|ccc||dd" {
		t.Fatalf("lines: %q", got)
	}
}

func TestAntigravityArtifactThatCannotBeReadIsSkipped(t *testing.T) {
	dir := t.TempDir()
	// task.md as a directory: opening works, reading does not; the parser must skip it, not panic.
	if err := os.MkdirAll(filepath.Join(dir, "task.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "walkthrough.md"), "# Walkthrough\nMoved the parser behind a flag.")
	rec := parseAntigravity(dir, "c2", "antigravity")
	if rec == nil || len(rec.Turns) != 1 || !strings.Contains(rec.Turns[0].Text, "walkthrough.md") {
		t.Fatalf("artifacts: %+v", rec)
	}
	if _, _, err := readFileWithMod(filepath.Join(dir, "gone.md")); err == nil {
		t.Fatal("a missing artifact must be an error")
	}
}

func TestStampCacheDropsIdleEntries(t *testing.T) {
	c := &stampCache{m: map[string]stampEntry{}}
	c.m["old"] = stampEntry{stamp: "s", at: time.Now().Add(-2 * parseCacheIdle), seen: time.Now().Add(-2 * parseCacheIdle)}
	c.m["recent"] = stampEntry{stamp: "s", at: time.Now().Add(-2 * parseCacheIdle), seen: time.Now()}
	c.get("new", "s", 0, func() []*SessionRecord { return nil })
	if _, ok := c.m["old"]; ok {
		t.Fatal("an entry unseen for parseCacheIdle must be dropped")
	}
	if _, ok := c.m["recent"]; !ok {
		t.Fatal("a recently seen entry must be kept")
	}
	// A hit refreshes seen.
	c.m["hit"] = stampEntry{stamp: "s", at: time.Now(), seen: time.Now().Add(-2 * parseCacheIdle)}
	c.get("hit", "s", 0, func() []*SessionRecord { t.Fatal("a hit must not parse"); return nil })
	if time.Since(c.m["hit"].seen) > time.Minute {
		t.Fatal("a hit must refresh seen")
	}
}

func TestCursorCLIBlobBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	db := mkdb(t, path, `CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT)`, `CREATE TABLE blobs (id TEXT PRIMARY KEY, data BLOB)`)
	idU, idBig, root := strings.Repeat("aa", 32), strings.Repeat("bb", 32), strings.Repeat("cc", 32)
	link := func(ids ...string) []byte {
		var b []byte
		for _, id := range ids {
			raw, _ := hex.DecodeString(id)
			b = append(append(b, 0x0A, 0x20), raw...)
		}
		return b
	}
	user := jsonOf(t, map[string]any{"role": "user", "content": "<user_query>rename the MOSSGATE job</user_query>"})
	big := jsonOf(t, map[string]any{"role": "assistant", "content": strings.Repeat("y", maxCursorCLIBlobBytes+1)})
	for _, row := range [][2]any{{idU, []byte(user)}, {idBig, []byte(big)}, {root, link(idU, idBig)}} {
		if _, err := db.Exec(`INSERT INTO blobs VALUES (?, ?)`, row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	meta := hex.EncodeToString([]byte(jsonOf(t, map[string]any{"agentId": "agent-9", "latestRootBlobId": root})))
	if _, err := db.Exec(`INSERT INTO meta VALUES ('0', ?)`, meta); err != nil {
		t.Fatal(err)
	}
	rec := parseCursorCLI(path, "chat-9")
	if rec == nil || len(rec.Turns) != 1 || rec.Turns[0].Text != "rename the MOSSGATE job" {
		t.Fatalf("a blob over the budget must be skipped, the rest kept: %+v", rec)
	}
	if storeBytes(path) <= 0 {
		t.Fatal("storeBytes must count the database")
	}
}

func TestCursorGlobalKeepsNewestComposersByTimestamp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.vscdb")
	db := mkdb(t, path, `CREATE TABLE cursorDiskKV (key TEXT UNIQUE ON CONFLICT REPLACE, value BLOB)`)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	base := t0.UnixMilli()
	n := maxConnectorSessions + 5
	for i := range n {
		v := jsonOf(t, map[string]any{"composerId": fmt.Sprintf("c%d", i), "name": fmt.Sprintf("chat %d", i), "createdAt": base + int64(i)*1000,
			"conversation": []map[string]any{{"type": 1, "text": "question"}}})
		if _, err := tx.Exec(`INSERT INTO cursorDiskKV VALUES (?, ?)`, fmt.Sprintf("composerData:c%d", i), []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(`INSERT INTO cursorDiskKV VALUES ('composerData:broken', ?)`, []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got := bySession(parseCursorGlobal(path, nil))
	if len(got) != maxConnectorSessions {
		t.Fatalf("composers: %d", len(got))
	}
	for i := range 5 {
		if got[fmt.Sprintf("c%d", i)] != nil {
			t.Fatalf("oldest composer c%d must be dropped", i)
		}
	}
	if r := got[fmt.Sprintf("c%d", n-1)]; r == nil || len(r.Turns) != 1 {
		t.Fatalf("newest composer: %+v", r)
	}
}
