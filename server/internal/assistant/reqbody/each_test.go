package reqbody

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestEachOfRunsOnceAnEntryAndReportsEach(t *testing.T) {
	var calls []string
	call := func(args json.RawMessage) (string, error) {
		var a struct {
			Machine   string `json:"machine"`
			SessionID string `json:"session_id"`
			Close     bool   `json:"close"`
		}
		if err := json.Unmarshal(args, &a); err != nil || strings.Contains(string(args), "session_ids") {
			t.Fatalf("call got %s", args)
		}
		calls = append(calls, a.Machine+"/"+a.SessionID)
		if a.SessionID == "busy" {
			return "", errors.New("refused: busy\nworking")
		}
		return "Archived " + a.SessionID, nil
	}
	out, err := EachOf(json.RawMessage(`{"machine": "mac", "session_ids": ["s1", "busy", " s1 ", "", "s2"], "close": true}`), "session_id", "session_ids", 50, call)
	if err != nil {
		t.Fatal(err)
	}
	if want := "s1: Archived s1\nbusy: refused: refused: busy working\ns2: Archived s2"; out != want {
		t.Fatalf("out = %q, want %q", out, want)
	}
	if strings.Join(calls, ",") != "mac/s1,mac/busy,mac/s2" {
		t.Fatalf("calls %v", calls)
	}
	// Without the list the call gets the arguments unchanged.
	calls = nil
	if out, err := EachOf(json.RawMessage(`{"machine": "mac", "session_id": "s9"}`), "session_id", "session_ids", 50, call); err != nil || out != "Archived s9" {
		t.Fatalf("single: %q %v", out, err)
	}
	// Every entry refused is a refusal; both keys, an empty or an over-long list are refused before any call.
	if _, err := EachOf(json.RawMessage(`{"machine": "mac", "session_ids": ["busy"]}`), "session_id", "session_ids", 50, call); err == nil || !strings.Contains(err.Error(), "busy: refused") {
		t.Fatalf("all refused: %v", err)
	}
	calls = nil
	for _, args := range []string{`{"session_id": "s1", "session_ids": ["s2"]}`, `{"session_ids": []}`, `{"session_ids": ["a", "b", "c"]}`, `{"session_ids": "s1"}`} {
		if _, err := EachOf(json.RawMessage(args), "session_id", "session_ids", 2, call); err == nil || len(calls) != 0 {
			t.Fatalf("%s: err %v calls %v", args, err, calls)
		}
	}
}
