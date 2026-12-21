//go:build !node_shard || node_session

package node

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestLegacyStateRetryAndWireRoundTrip(t *testing.T) {
	n := &Node{dir: t.TempDir(), state: newState()}
	path := filepath.Join(n.dir, "sessions.json")
	const source = `{"sessions":{"s":{"launcher":"claude","model":"original"}}}`
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	n.peer = rpc.New("failed", creationLogFailedWriter{})
	n.importLegacyState()
	if b, err := os.ReadFile(path); err != nil || string(b) != source {
		t.Fatalf("retry file: %s %v", b, err)
	}
	v, ok := n.state.get("s")
	if !ok || v.Launcher != "claude" || v.Model != "original" {
		t.Fatalf("local import: %+v", v)
	}

	var wire bytes.Buffer
	n.peer = rpc.New("retry", &wire)
	n.importLegacyState()
	if b, err := os.ReadFile(path + ".migrated"); err != nil || string(b) != source {
		t.Fatalf("archive: %s %v", b, err)
	}
	n.importLegacyState()
	v.CreationID = "new-field"
	n.persistState("s", v)
	// Read the original migration and a current write as the old hub would.
	dec := json.NewDecoder(&wire)
	for i := range 2 {
		var event struct {
			Event  string `json:"event"`
			Params struct {
				SessionID string          `json:"session_id"`
				State     json.RawMessage `json:"state"`
			} `json:"params"`
		}
		if err := dec.Decode(&event); err != nil || event.Event != "state.put" || event.Params.SessionID != "s" {
			t.Fatalf("event %d: %+v %v", i, event, err)
		}
		var old struct{ Launcher, Model string }
		if err := json.Unmarshal(event.Params.State, &old); err != nil || old.Launcher != "claude" || old.Model != "original" {
			t.Fatalf("legacy read: %+v %v", old, err)
		}
		var current sessionState
		if err := json.Unmarshal(event.Params.State, &current); err != nil || (current.CreationID == "new-field") != (i == 1) {
			t.Fatalf("current read: %+v %v", current, err)
		}
	}
	if dec.More() {
		t.Fatal("archived sessions were uploaded again")
	}
}
