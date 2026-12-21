package kbtools

import (
	"errors"
	"testing"
)

func TestKBGetRefReadsKBSearchPaths(t *testing.T) {
	for _, tc := range []struct {
		kind, id, path, section       string
		wantKind, wantID, wantSection string
	}{
		{kind: "projects", id: "alpha", wantKind: "projects", wantID: "alpha"},
		{kind: "project", id: "alpha", wantKind: "projects", wantID: "alpha"},
		{id: "chats/c1/summary.md", wantKind: "chats", wantID: "c1", wantSection: "summary"},
		{id: "[original] chats/c1/summary.md", wantKind: "chats", wantID: "c1", wantSection: "summary"},
		{path: "people/p1", wantKind: "people", wantID: "p1"},
		{path: "/data/projects/alpha/meta.json", section: "log", wantKind: "projects", wantID: "alpha", wantSection: "log"},
		{kind: "chats", id: "chats/c1/notes.md", wantKind: "chats", wantID: "c1"},
		{kind: "moments", id: "m1", wantKind: "moments", wantID: "m1"}, // unknown kinds still reach the engine
	} {
		kind, id, section, err := kbGetRef(tc.kind, tc.id, tc.path, tc.section)
		if err != nil || kind != tc.wantKind || id != tc.wantID || section != tc.wantSection {
			t.Errorf("kbGetRef(%q, %q, %q, %q) = %q, %q, %q, %v; want %q, %q, %q", tc.kind, tc.id, tc.path, tc.section,
				kind, id, section, err, tc.wantKind, tc.wantID, tc.wantSection)
		}
	}
	if _, _, _, err := kbGetRef("", "alpha", "", ""); !errors.Is(err, errKBGetKind) {
		t.Fatalf("empty kind: %v", err)
	}
}
