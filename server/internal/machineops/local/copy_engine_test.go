package local

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestCopyExistsErrorCarriesNameData pins the conflict contract the web FileOps
// UI reads: the error serializes with code "exists" and data.name set to the
// conflicting entry name.
func TestCopyExistsErrorCarriesNameData(t *testing.T) {
	err := copyExistsError("foo.txt")
	re, ok := err.(*rpc.Error)
	if !ok {
		t.Fatalf("want *rpc.Error, got %T", err)
	}
	if re.Code != proto.CodeExists {
		t.Fatalf("code=%q want %q", re.Code, proto.CodeExists)
	}
	if len(re.Data) == 0 {
		t.Fatal("copyExistsError dropped structured Data")
	}

	var wire struct {
		Code string `json:"code"`
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	raw, err := json.Marshal(err)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if wire.Code != "exists" {
		t.Fatalf("wire code=%q want %q (raw=%s)", wire.Code, proto.CodeExists, raw)
	}
	if wire.Data.Name != "foo.txt" {
		t.Fatalf("data.name=%q want %q (raw=%s)", wire.Data.Name, "foo.txt", raw)
	}
}
