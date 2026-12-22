package hubconn

// archive_test.go replays the hub archive parity golden written by T16271-2 from the built-in Remote.Changes at
// the pinned persona commit (../../testdata/parity/hub/archive.json): the canned connector.changes answer is the
// reader's changes_first page, and the ported kbBatch mapping must produce the golden batches field for field
// (trimmed chat ids, PersonKey sender ids, phone/email handle kinds, lineText markers and the SYSTEM event type),
// with next "22" and more false. A not_handed answer returns the same cursor with no batches and no error and
// clears the Inbox memory, matching the golden's ai_off block and the slice's gate contract. The parity run also
// asserts empty stderr.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/wire"
)

// archiveGoldenFile is testdata/parity/hub/archive.json.
type archiveGoldenFile struct {
	Answers map[string]json.RawMessage `json:"answers"`
	Batches json.RawMessage            `json:"batches"`
	Next    string                     `json:"next"`
	More    bool                       `json:"more"`
	AIOff   struct {
		Batches json.RawMessage `json:"batches"`
		Next    string          `json:"next"`
		More    bool            `json:"more"`
	} `json:"ai_off"`
}

func loadArchiveGolden(t *testing.T) *archiveGoldenFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "parity", "hub", "archive.json"))
	if err != nil {
		t.Fatalf("read archive golden: %v", err)
	}
	var g archiveGoldenFile
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatalf("decode archive golden: %v", err)
	}
	if len(g.Answers) != 1 {
		t.Fatalf("archive golden answers = %d methods, want 1", len(g.Answers))
	}
	return &g
}

// TestArchiveParityGolden replays the archive golden through ArchiveChanges and the connector.archive.changes
// handler and pins the exact node call parameters (empty cursor starts the built-in's days-30 window, limit 300,
// keep contacts).
func TestArchiveParityGolden(t *testing.T) {
	g := loadArchiveGolden(t)
	node := &scriptedNode{answers: g.Answers}
	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Nodes:   node.call,
		Now:     fixedClock(),
		Zone:    time.UTC,
	})
	ctx := context.Background()

	var stderr string
	stderr = captureStderr(t, func() {
		batches, next, more, err := c.ArchiveChanges(ctx, "", 0)
		if err != nil {
			t.Errorf("ArchiveChanges: %v", err)
			return
		}
		if next != g.Next {
			t.Errorf("next = %q, want %q", next, g.Next)
		}
		if more != g.More {
			t.Errorf("more = %v, want %v", more, g.More)
		}
		got, err := json.Marshal(batches)
		if err != nil {
			t.Errorf("marshal batches: %v", err)
			return
		}
		assertJSONEqual(t, got, g.Batches)

		res, err := c.Handle(ctx, "archive.changes", json.RawMessage(`{"contribution":"imessage","cursor":""}`))
		if err != nil {
			t.Errorf("archive.changes handler: %v", err)
			return
		}
		cr, ok := res.(wire.ConnectorChangesResult)
		if !ok {
			t.Errorf("archive.changes result type %T", res)
			return
		}
		if cr.Next != g.Next || cr.More != g.More {
			t.Errorf("handler next/more = %q/%v, want %q/%v", cr.Next, cr.More, g.Next, g.More)
		}
		handlerJSON, err := json.Marshal(cr.Batches)
		if err != nil {
			t.Errorf("marshal handler batches: %v", err)
			return
		}
		assertJSONEqual(t, handlerJSON, g.Batches)
	})
	if strings.TrimSpace(stderr) != "" {
		t.Errorf("parity archive run wrote stderr:\n%s", stderr)
	}

	calls := node.recorded()
	if len(calls) != 2 {
		// One ArchiveChanges call plus the Handle call; both ask connector.changes with the same params.
		t.Fatalf("node calls = %d (%+v), want 2", len(calls), calls)
	}
	wantParams := `{"cursor":"","days":30,"id":"imessage","keep":"contacts","limit":300}`
	for i, call := range calls {
		if call.Method != imessagewire.MethodChanges {
			t.Errorf("call %d method = %s, want connector.changes", i, call.Method)
		}
		if call.Params != wantParams {
			t.Errorf("call %d params = %s, want %s", i, call.Params, wantParams)
		}
	}
}

// TestArchiveNotHandedReturnsSameCursor is the slice's gate contract for archive: a not_handed answer is the
// built-in's Hand-to-Persona-off result (empty batches, same cursor, more false, no error), and the refusal clears
// Inbox memory that a successful look had populated.
func TestArchiveNotHandedReturnsSameCursor(t *testing.T) {
	g := loadArchiveGolden(t)
	inbox := loadInboxGolden(t)
	node := &scriptedNode{answers: map[string]json.RawMessage{
		imessagewire.MethodChanges: g.Answers[imessagewire.MethodChanges],
		imessagewire.MethodChats:   inbox.Answers[imessagewire.MethodChats],
		imessagewire.MethodOlder:   inbox.Answers[imessagewire.MethodOlder],
	}}
	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Nodes:   node.call,
		Now:     fixedAt(parseMetaNow(t, inbox.Now)),
		Zone:    time.UTC,
	})
	ctx := context.Background()

	// A healthy Inbox look first: four things held in memory.
	c.look(ctx, func(string) {})
	if things := c.Collect(ctx); len(things) != 4 {
		t.Fatalf("precondition: %d things after look, want 4", len(things))
	}

	node.refuse(imessagewire.MethodChanges, ErrNotHanded)
	const cursor = "22"
	stderr := captureStderr(t, func() {
		batches, next, more, err := c.ArchiveChanges(ctx, cursor, 0)
		if err != nil {
			t.Errorf("not_handed ArchiveChanges must answer empty, not error: %v", err)
			return
		}
		if next != cursor {
			t.Errorf("next = %q, want the same cursor %q", next, cursor)
		}
		if more {
			t.Error("more = true, want false")
		}
		if len(batches) != 0 {
			t.Errorf("batches = %d, want 0", len(batches))
		}
		raw, _ := json.Marshal(batches)
		if string(raw) != "[]" {
			t.Errorf("batches JSON = %s, want []", raw)
		}

		// The gate refusal clears the Inbox memory (Remote.SetAI(false) semantics).
		if things := c.Collect(ctx); len(things) != 0 {
			t.Errorf("Collect after not_handed archive = %d things, want 0", len(things))
		}
		thingsJSON, _ := json.Marshal(c.Collect(ctx))
		assertJSONEqual(t, thingsJSON, inbox.ThingsAIOff)

		// The handler shape the hub decodes: empty batches, same cursor, more false.
		res, err := c.Handle(ctx, "archive.changes", json.RawMessage(`{"contribution":"imessage","cursor":"22"}`))
		if err != nil {
			t.Errorf("archive.changes handler: %v", err)
			return
		}
		cr := res.(wire.ConnectorChangesResult)
		if cr.Next != cursor || cr.More || len(cr.Batches) != 0 {
			t.Errorf("handler result = %+v, want empty batches next=%q more=false", cr, cursor)
		}
	})
	if strings.TrimSpace(stderr) != "" {
		t.Errorf("not_handed archive run wrote stderr:\n%s", stderr)
	}

	calls := node.recorded()
	last := calls[len(calls)-1]
	if last.Method != imessagewire.MethodChanges {
		t.Fatalf("last call = %s, want connector.changes", last.Method)
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(last.Params), &p); err != nil {
		t.Fatalf("params: %v", err)
	}
	if p["cursor"] != cursor || p["keep"] != imessagewire.KeepContacts || p["limit"] != float64(changesPage) {
		t.Errorf("refused changes params = %s", last.Params)
	}
}

// TestPersonKeyMatchesBuiltIn pins the identity hash the parity goldens record (PersonKey is ported verbatim).
func TestPersonKeyMatchesBuiltIn(t *testing.T) {
	cases := map[string]string{
		"+15550100":         "602cd7fbbe41",
		"alice@example.com": "ff8d9819fc0e",
		"+15550101":         "7fd29156a288",
		"+15550102":         "8895c6deb277",
	}
	for handle, want := range cases {
		if got := PersonKey(handle); got != want {
			t.Errorf("PersonKey(%q) = %q, want %q", handle, got, want)
		}
	}
}
