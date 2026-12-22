package github

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

func TestCatalogHasOnlyTheFourReadTools(t *testing.T) {
	c, _ := fakeAPI(t)
	tools := c.CatalogTools()
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	want := []string{"github_search", "github_read", "github_diff", "github_checks"}
	if !slices.Equal(names, want) {
		t.Fatalf("catalog tools %v, want %v", names, want)
	}
	if slices.Contains(names, SnapshotTool) {
		t.Fatal("the hidden CI snapshot is a runtime tool, not a catalog source tool")
	}
	out, err := c.CatalogCall(context.Background(), "search", json.RawMessage(`{"query":"involves:@me is:open"}`))
	if err != nil || out == "" {
		t.Fatalf("catalog.call search: %q %v", out, err)
	}
	for _, bad := range []string{"ci_snapshot_v1", "github_search", "comment", "../read"} {
		if _, err := c.CatalogCall(context.Background(), bad, json.RawMessage(`{}`)); !errors.Is(err, connector.ErrUnknownCatalogTool) {
			t.Errorf("unknown tool %q: %v", bad, err)
		}
	}
}

func TestKnownReadOnlyScopesWithholdWritesAndRecall(t *testing.T) {
	if !CanWrite([]string{"repo"}, true) || !CanWrite([]string{"public_repo"}, true) ||
		CanWrite([]string{"notifications", "read:org"}, true) || !CanWrite(nil, false) {
		t.Fatal("unexpected write-scope decision")
	}
	c, _, hits := fakeWrites(t)
	c.scopes = []string{"notifications"}
	c.scopesKnown = true
	if len(c.Actions()) != 0 {
		t.Fatal("a known read-only token was offered write actions")
	}
	if c.CanRecall("github_comment") {
		t.Fatal("a known read-only token can recall")
	}
	comment := json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"x"}`)
	if _, err := c.Do(context.Background(), "github_comment", comment); !errors.Is(err, errWritePermission) {
		t.Fatalf("Do with read-only scopes: %v", err)
	}
	target := json.RawMessage(`{"ref":"example-org/example-repo#12"}`)
	if err := c.Recall(context.Background(), "github_comment", "100", target); !errors.Is(err, connector.ErrRecallUnavailable) {
		t.Fatalf("Recall with read-only scopes: %v", err)
	}
	if *hits != 0 {
		t.Fatalf("read-only writes reached GitHub %d times", *hits)
	}
}
