package imessage

// serve_test.go adapts the cases of the built-in module's node_test.go at the pinned persona commit
// (server/internal/modules/imessage/node_test.go, dropped from this port because it targeted persona's rpc.Error
// and proto codes). The dispatch under test is Serve (serve.go), which returns *ext.Error with the same wire codes
// and messages the built-in returned. The synthetic fixture is the copied testdata/home (reached through the
// package-relative testdata symlink, exactly as the verbatim copied tests use it).

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

const messagesHome = "testdata/home" // synthetic (testdata/gen/make.py), same tree as the parity goldens

// extCodeMessage extracts the code and message of an *ext.Error, mirroring the parity golden error envelope.
func extCodeMessage(t *testing.T, err error) (code, message string) {
	t.Helper()
	var ee *ext.Error
	if !errors.As(err, &ee) {
		t.Fatalf("error %T (%v) is not *ext.Error", err, err)
	}
	return ee.Code, ee.Message
}

func TestServeConnectorsOnlyOnAMac(t *testing.T) {
	ctx := context.Background()
	res, err := Serve(ctx, &Reader{Home: messagesHome}, false, "connector.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(res); string(raw) != `{"connectors":[]}` {
		t.Errorf("list = %s", raw)
	}
	_, err = Serve(ctx, &Reader{Home: messagesHome}, false, "connector.chats", json.RawMessage(`{"id":"imessage"}`))
	if code, msg := extCodeMessage(t, err); code != "" || msg != "no connector imessage on this machine" {
		t.Errorf("chats off a Mac: code=%q msg=%q", code, msg)
	}
	_, err = Serve(ctx, &Reader{Home: messagesHome}, true, "connector.chats", json.RawMessage(`{"id":"github"}`))
	if code, msg := extCodeMessage(t, err); code != "" || msg != "no connector github on this machine" {
		t.Errorf("a connector this node does not have: code=%q msg=%q", code, msg)
	}
}

// Without Full Disk Access the list says so with the steps, and a read fails with no_permission.
func TestServeWithoutPermission(t *testing.T) {
	ctx := context.Background()
	denied := filepath.Join(t.TempDir(), "sqlite3")
	_ = os.WriteFile(denied, []byte("#!/bin/sh\necho 'Error: in prepare, authorization denied (23)' >&2\nexit 1\n"), 0o755)
	r := &Reader{Home: messagesHome, SQLite: denied, Via: "ssh"}
	res, err := Serve(ctx, r, true, "connector.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(res)
	var list struct {
		Connectors []struct {
			ID     string   `json:"id"`
			Status string   `json:"status"`
			Guide  []string `json:"guide"`
			Via    string   `json:"via"`
		} `json:"connectors"`
	}
	_ = json.Unmarshal(raw, &list)
	if len(list.Connectors) != 1 || list.Connectors[0].ID != "imessage" || list.Connectors[0].Status != "no_permission" ||
		len(list.Connectors[0].Guide) != 3 || list.Connectors[0].Via != "ssh" {
		t.Errorf("list = %s", raw)
	}
	_, err = Serve(ctx, r, true, "connector.older", json.RawMessage(`{"id":"imessage","chat":"imessage-000000000000"}`))
	code, msg := extCodeMessage(t, err)
	if code != "no_permission" || !strings.Contains(msg, "完全磁盘访问权限") {
		t.Errorf("older = code=%q msg=%q", code, msg)
	}
}

func TestServeReadsMessages(t *testing.T) {
	ctx := context.Background()
	r := &Reader{Home: messagesHome, SQLite: sqlite3WithJSON(t)}
	res, err := Serve(ctx, r, true, "connector.chats", json.RawMessage(`{"id":"imessage","limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	chats := res.(ChatsPage)
	if len(chats.Chats) != 2 || !chats.More || chats.Before == "" {
		t.Fatalf("chats = %+v", chats)
	}
	res, err = Serve(ctx, r, true, "connector.older", json.RawMessage(`{"id":"imessage","chat":"`+chats.Chats[0].ID+`","limit":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if page := res.(MessagesPage); len(page.Messages) != 3 || !page.More || page.Chat.ID != chats.Chats[0].ID {
		t.Errorf("older = %+v", page)
	}
	_, err = Serve(ctx, r, true, "connector.older", json.RawMessage(`{"id":"imessage","chat":"imessage-000000000000"}`))
	if code, msg := extCodeMessage(t, err); code != "no_chat" || msg != "no such conversation" {
		t.Errorf("unknown chat = code=%q msg=%q", code, msg)
	}

	// What goes to Persona: changes after a cursor (the first from days back), and a search.
	res, err = Serve(ctx, r, true, "connector.changes", json.RawMessage(`{"id":"imessage","days":4000,"limit":100}`))
	if err != nil {
		t.Fatal(err)
	}
	if changes := res.(ChangesPage); len(changes.Batches) != 4 || changes.Next != "22" {
		t.Errorf("changes = %d batches, next %q", len(changes.Batches), changes.Next)
	}
	res, err = Serve(ctx, r, true, "connector.search", json.RawMessage(`{"id":"imessage","query":"周五","days":4000}`))
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(res); !strings.Contains(string(raw), "示例消息：周五下午三点见") {
		t.Errorf("search = %s", raw)
	}
}

// Unknown method and malformed JSON params are coded protocol errors; huge days must clamp instead of overflow.
func TestServeValidationAndClamp(t *testing.T) {
	ctx := context.Background()
	r := &Reader{Home: messagesHome, SQLite: sqlite3WithJSON(t)}
	for _, tc := range []struct {
		method, params, wantMsg string
	}{
		{"connector.unknown", `{"id":"imessage"}`, "unknown method connector.unknown"},
		{"connector.chats", `{"id":"imessage"`, "invalid parameters"},
	} {
		_, err := Serve(ctx, r, true, tc.method, json.RawMessage(tc.params))
		code, msg := extCodeMessage(t, err)
		if msg != tc.wantMsg {
			t.Fatalf("%s(%s): code=%q msg=%q, want msg %q", tc.method, tc.params, code, msg, tc.wantMsg)
		}
	}
	// The unknown-method envelope keeps the empty wire code the built-in rpc.Error had (the parity golden
	// err_unknown_method records code ""), so the parity replay compares code+message exactly.
	_, err := Serve(ctx, r, true, "connector.nope", json.RawMessage(`{"id":"imessage"}`))
	if code, msg := extCodeMessage(t, err); code != "" || msg != "unknown method connector.nope" {
		t.Errorf("unknown method envelope = code=%q msg=%q", code, msg)
	}
	res, err := Serve(ctx, r, true, "connector.changes", json.RawMessage(`{"id":"imessage","days":200000000,"limit":100}`))
	if err != nil || len(res.(ChangesPage).Batches) != 4 {
		t.Fatalf("huge days changes = %+v, err=%v", res, err)
	}
}
