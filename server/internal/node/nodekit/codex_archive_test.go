package nodekit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

func TestResolveCodexRolloutPath(t *testing.T) {
	const (
		plain = `C:\Users\dev\.codex\sessions\2026\12\14\rollout-2026-12-14T10-00-00-01961234-5678-7000-8000-000000000002.jsonl`
		zst   = plain + ".zst"
	)

	for _, want := range []string{plain, zst} {
		got, err := ResolveCodexRolloutPath(plain, func(p string) (bool, error) {
			if p == want {
				return false, nil
			}
			return false, os.ErrNotExist
		})
		if err != nil || got != want {
			t.Fatalf("resolved %q, %v, want %q", got, err, want)
		}
	}
	got, err := ResolveCodexRolloutPath(plain, func(p string) (bool, error) {
		if p != plain {
			t.Fatal("fell back to compressed path on an access error")
		}
		return false, os.ErrPermission
	})
	if got != "" || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("%q, %v", got, err)
	}
}

func TestUnloadedOnAllRequiresEveryPeerAndPage(t *testing.T) {
	for _, tc := range []struct {
		name, second string
		want         bool
	}{
		{"not loaded", `{"data":[]}`, true},
		{"loaded on second page", `{"data":["target"]}`, false},
		{"missing list", `{}`, false},
		{"invalid id", `{"data":[""]}`, false},
		{"overlapping pages", `{"data":["first"]}`, false},
		{"repeated cursor", `{"data":[],"nextCursor":"more"}`, false},
		{"reconnect", `{"data":[]}`, false},
		{"pending request", `{"data":[]}`, false},
		{"process scan failed", `{"data":[]}`, false},
		{"source unavailable", `{"data":[]}`, false},
		{"timeout", `{"data":[]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed := false
			peers := func() (map[string]int, bool) {
				wire := 1
				if observed && tc.name == "reconnect" {
					wire = 2
				}
				return map[string]int{"one": wire, "two": 3}, tc.name != "source unavailable"
			}
			read := func(peer int) func(context.Context, string, any, any) error {
				if observed && tc.name == "pending request" && peer == 3 {
					return nil
				}
				return func(_ context.Context, method string, args, out any) error {
					if method != "thread/loaded/list" {
						t.Fatal(method)
					}
					if peer != 1 {
						return json.Unmarshal([]byte(`{"data":[]}`), out)
					}
					if tc.name == "timeout" {
						return context.DeadlineExceeded
					}
					if args.(map[string]any)["cursor"] == nil {
						return json.Unmarshal([]byte(`{"data":["first"],"nextCursor":"more"}`), out)
					}
					observed = true
					return json.Unmarshal([]byte(tc.second), out)
				}
			}
			got := UnloadedOnAll(t.Context(), "target", peers, read, func(id string) bool { return id != "" }, func() bool { return tc.name != "process scan failed" })
			if got != tc.want {
				t.Fatalf("unloaded=%t", got)
			}
		})
	}
}
