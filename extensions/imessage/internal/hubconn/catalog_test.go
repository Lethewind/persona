package hubconn

// catalog_test.go replays the subscription catalog golden written by T16271-2 from the built-in Remote at the
// pinned persona commit (../../testdata/parity/hub/catalog.json): after one look at the canned inbox answers with
// the clock fixed at meta.now, connector.catalog.list must equal the golden sources (one source "imessage" /
// "信息", tools chats, read, search, inbox_things, all read_only) and connector.catalog.call for inbox_things must
// answer exactly the golden {"things": [...]} rows — the same rows the Watch look kept and Collect returns.
// Admission follows the host's connector.CallCatalog rule: a missing or non-read-only tool answers not_read_only
// with the built-in message; catalog.call for chats routes to the read-tool JSON; a not_handed gate gives the
// built-in errNotHanded text. The replay stays silent on stderr.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// catalogGoldenFile is testdata/parity/hub/catalog.json.
type catalogGoldenFile struct {
	Sources     json.RawMessage `json:"sources"`
	InboxThings json.RawMessage `json:"inbox_things"`
}

func loadCatalogGolden(t *testing.T) *catalogGoldenFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "parity", "hub", "catalog.json"))
	if err != nil {
		t.Fatalf("read catalog golden: %v", err)
	}
	var g catalogGoldenFile
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatalf("decode catalog golden: %v", err)
	}
	return &g
}

// TestCatalogParityGolden replays catalog.json through CatalogList and CatalogCall after a look.
func TestCatalogParityGolden(t *testing.T) {
	g := loadCatalogGolden(t)
	now := parseMetaNow(t, loadMetaNow(t))
	inbox := loadInboxGolden(t) // its answers are the same canned chatsPage(meta.now)/olderPage the writer used
	node := &scriptedNode{answers: inbox.Answers}
	c := New(Config{
		Machine: testMacID,
		Name:    parityName(),
		Nodes:   node.call,
		Now:     fixedAt(now),
		Zone:    time.UTC,
	})
	ctx := context.Background()

	var stderr string
	stderr = captureStderr(t, func() {
		c.look(ctx, func(string) {})

		catalog, err := c.CatalogList(ctx)
		if err != nil {
			t.Fatalf("CatalogList: %v", err)
		}
		gotSources, err := json.Marshal(catalog.Sources)
		if err != nil {
			t.Fatal(err)
		}
		assertJSONEqual(t, gotSources, g.Sources)

		// The protocol handler returns the typed catalog.
		res, err := c.Handle(ctx, "catalog.list", json.RawMessage(`{"contribution":"imessage"}`))
		if err != nil {
			t.Fatalf("Handle catalog.list: %v", err)
		}
		hc, ok := res.(wire.ConnectorCatalog)
		if !ok {
			t.Fatalf("catalog.list result type %T", res)
		}
		handlerSources, _ := json.Marshal(hc.Sources)
		assertJSONEqual(t, handlerSources, g.Sources)

		// The source identity and tool order the golden pins.
		if len(catalog.Sources) != 1 {
			t.Fatalf("sources = %d, want 1", len(catalog.Sources))
		}
		src := catalog.Sources[0]
		if src.ID != imessagewire.ID || src.Name != connectorName {
			t.Errorf("source identity = %q/%q, want %q/%q", src.ID, src.Name, imessagewire.ID, connectorName)
		}
		wantTools := []string{"chats", "read", "search", "inbox_things"}
		if len(src.Tools) != len(wantTools) {
			t.Fatalf("catalog tools = %d, want %d", len(src.Tools), len(wantTools))
		}
		for i, want := range wantTools {
			if src.Tools[i].Name != want {
				t.Errorf("tool %d = %q, want %q", i, src.Tools[i].Name, want)
			}
			if !src.Tools[i].ReadOnly {
				t.Errorf("catalog tool %q is not read_only", want)
			}
		}

		// inbox_things: a fresh rows pass answers exactly the golden {"things": [...]}.
		text, err := c.CatalogCall(ctx, wire.ConnectorCatalogCallParams{
			Contribution: imessagewire.ID, Source: imessagewire.ID, Tool: "inbox_things", Args: json.RawMessage(`{}`),
		})
		if err != nil {
			t.Fatalf("CatalogCall inbox_things: %v", err)
		}
		assertJSONEqual(t, json.RawMessage(text), g.InboxThings)

		// The look's rows populated the context cache, so the catalog's second rows pass asks only for chats again
		// (the two unread conversations' older pages are cached); every call still carries keep=contacts.
		calls := node.recorded()
		if len(calls) != 4 {
			t.Fatalf("node calls = %d (%+v), want look chats+2 older and catalog chats", len(calls), calls)
		}
		wantMethods := []string{
			imessagewire.MethodChats, imessagewire.MethodOlder, imessagewire.MethodOlder, imessagewire.MethodChats,
		}
		for i, wantMethod := range wantMethods {
			if calls[i].Method != wantMethod {
				t.Errorf("call %d method = %s, want %s", i, calls[i].Method, wantMethod)
			}
			var p map[string]any
			if err := json.Unmarshal([]byte(calls[i].Params), &p); err != nil {
				t.Fatalf("call %d params: %v", i, err)
			}
			if p["keep"] != imessagewire.KeepContacts {
				t.Errorf("call %d %s lacks keep=contacts: %s", i, wantMethod, calls[i].Params)
			}
		}
	})
	if strings.TrimSpace(stderr) != "" {
		t.Errorf("catalog parity run wrote stderr:\n%s", stderr)
	}

	// The protocol handler's catalog.call path is replayed on its own conn (its rows pass makes its own node
	// calls); the JSON string rides in ConnectorCallResult.Text and must equal the same golden.
	hnode := &scriptedNode{answers: inbox.Answers}
	hc := New(Config{
		Machine: testMacID, Name: parityName(), Nodes: hnode.call, Now: fixedAt(now), Zone: time.UTC,
	})
	params, _ := json.Marshal(wire.ConnectorCatalogCallParams{
		Contribution: imessagewire.ID, Source: imessagewire.ID, Tool: "inbox_things", Args: json.RawMessage(`{}`),
	})
	res, err := hc.Handle(ctx, "catalog.call", params)
	if err != nil {
		t.Fatalf("Handle catalog.call inbox_things: %v", err)
	}
	cr, ok := res.(wire.ConnectorCallResult)
	if !ok {
		t.Fatalf("catalog.call result type %T", res)
	}
	assertJSONEqual(t, json.RawMessage(cr.Text), g.InboxThings)

	// The same rows the catalog answered are the Collect memory the look kept.
	things := c.Collect(ctx)
	gotCollect, _ := json.Marshal(map[string]any{"things": things})
	assertJSONEqual(t, gotCollect, g.InboxThings)
}

// TestCatalogAdmissionAndRouting covers the host's catalog admission rule and the read-tool routing.
func TestCatalogAdmissionAndRouting(t *testing.T) {
	ctx := context.Background()
	cases := loadToolCallsGolden(t)
	chatCase := cases[0] // imessage_chats with the shared canned answers
	node := &scriptedNode{answers: chatCase.Answers}
	c := New(Config{Machine: testMacID, Name: parityName(), Nodes: node.call, Zone: time.UTC})

	// A missing tool and a missing source are not_read_only with the built-in message and code.
	for _, q := range []wire.ConnectorCatalogCallParams{
		{Contribution: imessagewire.ID, Source: imessagewire.ID, Tool: "nope"},
		{Contribution: imessagewire.ID, Source: "other", Tool: "chats"},
		{Contribution: imessagewire.ID, Source: imessagewire.ID, Tool: "imessage_chats"}, // catalog names are short
	} {
		_, err := c.CatalogCall(ctx, q)
		if err == nil {
			t.Errorf("CatalogCall %s/%s = nil error, want not_read_only", q.Source, q.Tool)
			continue
		}
		var coded *ext.Error
		if !asExtError(err, &coded) || coded.Code != wire.ConnectorErrorCodeNotReadOnly {
			t.Errorf("CatalogCall %s/%s = %v, want *ext.Error %s", q.Source, q.Tool, wire.ConnectorErrorCodeNotReadOnly, err)
		}
		if coded.Message != "The source and tool must be in the read-only catalog" {
			t.Errorf("not_read_only message = %q", coded.Message)
		}

		params, _ := json.Marshal(q)
		_, err = c.Handle(ctx, "catalog.call", params)
		if !asExtError(err, &coded) || coded.Code != wire.ConnectorErrorCodeNotReadOnly {
			t.Errorf("Handle catalog.call %s/%s = %v, want not_read_only", q.Source, q.Tool, err)
		}
	}

	// A non-read-only declaration is refused by the admission helper the same way.
	bad := wire.ConnectorCatalog{Sources: []wire.ConnectorCatalogSource{{
		ID: imessagewire.ID, Name: connectorName,
		Tools: []wire.ConnectorCatalogTool{{Name: "write", Description: "x", InputSchema: json.RawMessage(`{}`), ReadOnly: false}},
	}}}
	if _, readOnly, found := catalogAdmission(bad, imessagewire.ID, "write"); !found || readOnly {
		t.Fatalf("admission of a write tool = found %v readOnly %v", found, readOnly)
	}
	if err := notReadOnlyError(); err == nil {
		t.Fatal("notReadOnlyError returned nil")
	}

	// Args must be a JSON object.
	_, err := c.CatalogCall(ctx, wire.ConnectorCatalogCallParams{
		Source: imessagewire.ID, Tool: "inbox_things", Args: json.RawMessage(`[1,2]`),
	})
	if err == nil || err.Error() != "catalog.call args must be an object" {
		t.Errorf("non-object args error = %v, want %q", err, "catalog.call args must be an object")
	}

	// catalog.call for the short "chats" name routes to the imessage_chats JSON answer, equal to the tool golden.
	text, err := c.CatalogCall(ctx, wire.ConnectorCatalogCallParams{
		Source: imessagewire.ID, Tool: "chats", Args: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("CatalogCall chats: %v", err)
	}
	assertJSONEqual(t, json.RawMessage(text), chatCase.JSON)
	calls := node.recorded()
	if len(calls) != 1 || calls[0].Method != imessagewire.MethodChats {
		t.Fatalf("catalog chats calls = %+v, want one connector.chats", calls)
	}
}

// TestCatalogNotHandedText pins the gate sentence for both the inbox_things catalog tool and a routed read tool.
func TestCatalogNotHandedText(t *testing.T) {
	ctx := context.Background()
	g := loadCatalogGolden(t)
	now := parseMetaNow(t, loadMetaNow(t))
	inbox := loadInboxGolden(t)
	node := &scriptedNode{answers: inbox.Answers}
	node.refuse(imessagewire.MethodChats, ErrNotHanded)
	c := New(Config{Machine: testMacID, Name: parityName(), Nodes: node.call, Now: fixedAt(now), Zone: time.UTC})

	_, err := c.CatalogCall(ctx, wire.ConnectorCatalogCallParams{
		Source: imessagewire.ID, Tool: "inbox_things", Args: json.RawMessage(`{}`),
	})
	if err == nil || err.Error() != errNotHandedText {
		t.Errorf("catalog inbox_things gated = %v, want %q", err, errNotHandedText)
	}
	if things := c.Collect(ctx); len(things) != 0 {
		t.Errorf("gated catalog left %d things", len(things))
	}

	_, err = c.CatalogCall(ctx, wire.ConnectorCatalogCallParams{
		Source: imessagewire.ID, Tool: "chats", Args: json.RawMessage(`{}`),
	})
	if err == nil || err.Error() != errNotHandedText {
		t.Errorf("catalog chats gated = %v, want %q", err, errNotHandedText)
	}

	// The golden itself stays the success shape the gate protects.
	if len(g.InboxThings) == 0 {
		t.Fatal("catalog golden has no inbox_things")
	}
}
