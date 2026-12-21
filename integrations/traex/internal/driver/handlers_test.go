package driver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

// newHandlerTestDriver builds a Driver wired to a temp home without a runtime
// client or app-server. Items/history handlers only touch store+identity.
func newHandlerTestDriver(t *testing.T) (*Driver, string) {
	t.Helper()
	home := t.TempDir()
	d := &Driver{
		home:     home,
		store:    traexstore.New(home),
		identity: loadIdentity(home),
		turns:    newTurnTracker(),
		sessions: map[string]*sessionState{},
		watches:  map[string]watchState{},
	}
	return d, home
}

func writeHandlerRollout(t *testing.T, home, id string, lines []string, mod time.Time) {
	t.Helper()
	day := filepath.Join(home, "sessions", "2026", "12", "18")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(day, "rollout-2026-12-18T09-00-00-"+id+".jsonl")
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		_ = os.Chtimes(path, mod, mod)
	}
}

func metaLine(id string) string {
	return `{"timestamp":"2026-12-18T09:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/work/x"}}`
}

func msgLine(role, text string) string {
	return `{"timestamp":"2026-12-18T09:00:06Z","type":"response_item","payload":{"type":"message","role":"` + role + `","content":[{"type":"output_text","text":"` + text + `"}]}}`
}

func callItems(t *testing.T, d *Driver, params map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(params)
	out, err := d.handleItems(context.Background(), "session.items", raw)
	if err != nil {
		t.Fatalf("handleItems: %v", err)
	}
	return out.(map[string]any)
}

func itemsOf(res map[string]any) []runtimesdk.SessionItem {
	return res["items"].([]runtimesdk.SessionItem)
}

func TestHandleItemsFullPagingContract(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	lines := []string{metaLine(id)}
	for i := 1; i <= 12; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		lines = append(lines, msgLine(role, "m"+itoaTest(i)))
	}
	writeHandlerRollout(t, home, id, lines, time.Time{})

	// Default backward window covers all 12 (under the 80 default).
	res := callItems(t, d, map[string]any{"session_id": id})
	items := itemsOf(res)
	if len(items) != 12 {
		t.Fatalf("default window = %d items (all 12 under cap 80)", len(items))
	}
	if res["has_more"].(bool) {
		t.Fatal("has_more must be false for a window covering all items")
	}
	if res["more_after"].(bool) {
		t.Fatal("more_after must be false at the tail")
	}
	if res["to_seq"].(int64) != 12 {
		t.Fatalf("to_seq = %v want 12", res["to_seq"])
	}
	if res["history"] == "" {
		t.Fatal("history token must be present")
	}

	// Range page returns the canonical "more" field and bounded window.
	res = callItems(t, d, map[string]any{"session_id": id, "from_seq": 3, "through_seq": 7})
	rangeItems := itemsOf(res)
	if len(rangeItems) != 5 {
		t.Fatalf("range items = %d want 5", len(rangeItems))
	}
	if res["more"].(bool) {
		t.Fatal("small complete range must report more=false")
	}
	if res["to_seq"].(int64) != 7 {
		t.Fatalf("range to_seq = %v want 7", res["to_seq"])
	}

	// after_seq catch-up.
	res = callItems(t, d, map[string]any{"session_id": id, "after_seq": 10})
	after := itemsOf(res)
	if len(after) != 2 {
		t.Fatalf("after items = %d want 2", len(after))
	}
	if res["has_more"].(bool) {
		t.Fatal("after page has_more must be false")
	}

	// before_seq window reports the actual last seq, not global end.
	res = callItems(t, d, map[string]any{"session_id": id, "before_seq": 6, "limit": 2})
	before := itemsOf(res)
	if len(before) != 2 {
		t.Fatalf("before items = %d", len(before))
	}
	if res["to_seq"].(int64) != 5 {
		t.Fatalf("before to_seq = %v want 5", res["to_seq"])
	}
	if !res["more_after"].(bool) {
		t.Fatal("before page must report more_after when newer items exist")
	}
}

func TestHandleItemsNodeAliasResolvesToRollout(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	canonical := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	writeHandlerRollout(t, home, canonical, []string{metaLine(canonical), msgLine("assistant", "aliased")}, time.Time{})
	d.identity.Bind("node-alias-1", canonical, true, ownedStarted)

	res := callItems(t, d, map[string]any{"session_id": "node-alias-1"})
	items := itemsOf(res)
	if len(items) != 1 {
		t.Fatalf("alias read items = %d want 1", len(items))
	}
}

func TestHandleItemsUnknownSession(t *testing.T) {
	d, _ := newHandlerTestDriver(t)
	_, err := d.handleItems(context.Background(), "session.items",
		mustJSON(map[string]any{"session_id": "does-not-exist"}))
	if err == nil {
		t.Fatal("expected not_found error for unknown session")
	}
}

func TestHandleHistoryOrderCursorAndComplete(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	base := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	ids := []string{
		"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
		"cccccccc-cccc-4ccc-8ccc-cccccccccccc",
	}
	mods := []time.Time{base, base.Add(time.Hour), base.Add(2 * time.Hour)}
	for i, id := range ids {
		writeHandlerRollout(t, home, id, []string{metaLine(id)}, mods[i])
	}

	since := base.Add(-time.Hour).Format(time.RFC3339Nano)
	until := base.Add(3 * time.Hour).Format(time.RFC3339Nano)

	first := callHistory(t, d, map[string]any{"since": since, "until": until, "limit": 2})
	firstRows := first["rows"].([]runtimesdk.SessionRow)
	if len(firstRows) != 2 {
		t.Fatalf("first page rows = %d want 2", len(firstRows))
	}
	if first["complete"].(bool) != true {
		t.Fatal("complete must be true for a successful enumeration")
	}
	cursor := first["next_cursor"].(string)
	if cursor == "" {
		t.Fatal("next_cursor must be non-empty when more rows remain")
	}

	second := callHistory(t, d, map[string]any{"since": since, "until": until, "limit": 2, "cursor": cursor})
	secondRows := second["rows"].([]runtimesdk.SessionRow)
	if len(secondRows) != 1 {
		t.Fatalf("second page rows = %d want 1", len(secondRows))
	}
	if second["next_cursor"].(string) != "" {
		t.Fatal("last page must have an empty next_cursor")
	}

	gotIDs := []string{firstRows[0].SessionID, firstRows[1].SessionID, secondRows[0].SessionID}
	want := []string{ids[2], ids[1], ids[0]}
	for i := range want {
		if gotIDs[i] != want[i] {
			t.Fatalf("history order = %v want %v", gotIDs, want)
		}
	}
}

func TestHandleHistoryTieOrdersByIDAsc(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	mod := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	a := "88888888-8888-4888-8888-888888888888"
	b := "99999999-9999-4999-8999-999999999999"
	writeHandlerRollout(t, home, b, []string{metaLine(b)}, mod)
	writeHandlerRollout(t, home, a, []string{metaLine(a)}, mod)

	res := callHistory(t, d, map[string]any{
		"since": mod.Add(-time.Hour).Format(time.RFC3339Nano),
		"until": mod.Add(time.Hour).Format(time.RFC3339Nano),
	})
	rows := res["rows"].([]runtimesdk.SessionRow)
	if rows[0].SessionID != a {
		t.Fatalf("tie order first = %q want %q (id ascending)", rows[0].SessionID, a)
	}
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func callHistory(t *testing.T, d *Driver, params map[string]any) map[string]any {
	t.Helper()
	out, err := d.handleHistory(context.Background(), "sessions.history", mustJSON(params))
	if err != nil {
		t.Fatalf("handleHistory: %v", err)
	}
	return out.(map[string]any)
}

func TestIdleProbeSeesLiveTurnBeforeTranscript(t *testing.T) {
	d, _ := newHandlerTestDriver(t)
	probe := func(want bool) {
		t.Helper()
		got, err := d.handlers()[runtimesdk.MethodRuntimeCheckIdle](context.Background(), runtimesdk.MethodRuntimeCheckIdle, nil)
		idle, ok := got.(map[string]bool)
		if err != nil || !ok || idle["idle"] != want {
			t.Fatalf("idle=%v err=%v want=%t", got, err, want)
		}
	}
	d.turns.register("working")
	probe(false)
	d.turns.complete("working")
	probe(true)
}

func TestIdleProbeRejectsUnreadableOwner(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	dir := filepath.Join(home, "thread-writer-locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "unknown.owner.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := d.handleIdle(context.Background(), "", nil)
	if err != nil || out.(map[string]bool)["idle"] {
		t.Fatal("incomplete native evidence accepted")
	}
}

func TestIdleRowsRequireKnownStoppedSessions(t *testing.T) {
	if idleRows(nil) || !idleRows([]runtimesdk.SessionRow{}) {
		t.Fatal("missing and empty inventory are different")
	}
	for _, status := range []string{"idle", "offline", "done", "interrupted", "working", "blocked", "unknown", "future", ""} {
		row := runtimesdk.SessionRow{SessionID: "s", Status: status}
		want := status == "idle" || status == "offline" || status == "done" || status == "interrupted"
		if idleRows([]runtimesdk.SessionRow{row}) != want {
			t.Errorf("status %q", status)
		}
		row.Starting = true
		if idleRows([]runtimesdk.SessionRow{row}) {
			t.Errorf("accepted a launch in state %q", status)
		}
		row.Starting = false
		row.SessionID = ""
		if idleRows([]runtimesdk.SessionRow{row}) {
			t.Errorf("accepted a missing identity in state %q", status)
		}
	}
}
