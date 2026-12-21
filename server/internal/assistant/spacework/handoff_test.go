package spacework

import (
	"reflect"
	"testing"
)

func TestHandoffSpaces(t *testing.T) {
	cases := []struct {
		name        string
		noted       string
		notedOK     bool
		leader      []string
		leaderKnown bool
		wantSpaces  []string
		wantKnown   bool
	}{
		{
			name:        "persisted hidden note wins over an empty later list",
			noted:       "health",
			notedOK:     true,
			leader:      []string{""},
			leaderKnown: true,
			wantSpaces:  []string{"health", ""},
			wantKnown:   true,
		},
		{
			name:        "persisted hidden note wins over an out-of-space directory",
			noted:       "health",
			notedOK:     true,
			leader:      []string{"errands"},
			leaderKnown: true,
			wantSpaces:  []string{"errands", "health"},
			wantKnown:   true,
		},
		{
			name:        "noted assistant own space stays known when silently offline",
			noted:       "",
			notedOK:     true,
			leader:      []string{""},
			leaderKnown: false,
			wantSpaces:  []string{""},
			wantKnown:   true,
		},
		{
			name:        "no evidence stays unknown fail closed",
			noted:       "",
			notedOK:     false,
			leader:      []string{""},
			leaderKnown: false,
			wantSpaces:  []string{""},
			wantKnown:   false,
		},
		{
			name:        "all link spaces retained and de-duplicated",
			noted:       "health",
			notedOK:     true,
			leader:      []string{"health", "app"},
			leaderKnown: true,
			wantSpaces:  []string{"app", "health"},
			wantKnown:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotSpaces, gotKnown := HandoffSpaces(tc.noted, tc.notedOK, tc.leader, tc.leaderKnown)
			if !reflect.DeepEqual(gotSpaces, tc.wantSpaces) || gotKnown != tc.wantKnown {
				t.Fatalf("HandoffSpaces() = %v, %v; want %v, %v", gotSpaces, gotKnown, tc.wantSpaces, tc.wantKnown)
			}
		})
	}
}

// TestHandoffSpacesNonEmptyRepresentativeFirst covers the small ordering fix: a single-space caller
// reads Space() == spaces[0], so the empty assistant-own marker must not sort ahead of a durable
// non-empty hidden space and make the representative "" instead of "health".
func TestHandoffSpacesNonEmptyRepresentativeFirst(t *testing.T) {
	spaces, known := HandoffSpaces("health", true, []string{""}, true)
	if !known {
		t.Fatal("a noted health space must keep the handoff known")
	}
	if spaces[0] != "health" {
		t.Fatalf("representative space = %q, want \"health\" (spaces=%v)", spaces[0], spaces)
	}
	if !containsSpace(spaces, "") {
		t.Fatalf("the empty marker stays as trailing evidence: %v", spaces)
	}

	// Several real spaces stay sorted and lead; the empty marker remains last.
	spaces, _ = HandoffSpaces("health", true, []string{"", "app"}, true)
	if want := []string{"app", "health", ""}; !reflect.DeepEqual(spaces, want) {
		t.Fatalf("spaces = %v, want %v", spaces, want)
	}

	// Only the empty marker present keeps it as the sole representative.
	spaces, known = HandoffSpaces("", true, nil, false)
	if !known || len(spaces) != 1 || spaces[0] != "" {
		t.Fatalf("empty-only note: %v known=%v", spaces, known)
	}
}
