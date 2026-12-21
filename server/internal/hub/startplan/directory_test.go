package startplan

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDirectoryRefusalRequiresExactUncodedDiagnostic(t *testing.T) {
	const dir = "/work/missing folder"
	const text = "directory " + dir + " does not exist"
	for _, unchanged := range []*rpc.Error{
		{Message: text, Code: "busy"},
		{Message: text, Data: json.RawMessage(`{"delivered":"unknown"}`)},
		{Message: "directory /elsewhere does not exist"},
		{Message: text + " on this host"},
	} {
		if got := DirectoryRefusal(unchanged, dir); got != unchanged {
			t.Errorf("changed an unrelated or uncertain error: %v", got)
		}
	}
	got, ok := DirectoryRefusal(&rpc.Error{Message: text}, dir).(*rpc.Error)
	var data map[string]any
	if !ok || got.Code != proto.CodeDirectoryMissing || json.Unmarshal(got.Data, &data) != nil ||
		data["directory"] != dir || data["delivered"] != "none" || data["retryable"] != false {
		t.Fatalf("wrong legacy refusal: %+v", got)
	}
}

func TestCutNameFromKeepsWholeRunes(t *testing.T) {
	prefix := strings.Repeat("é", assistantwire.StartedNameFromRunes)
	if CutNameFrom(prefix+"!") != prefix || CutNameFrom(prefix) != prefix || CutNameFrom("ok") != "ok" {
		t.Fatal("start name did not preserve the rune boundary")
	}
}
