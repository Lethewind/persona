package claude

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestPickLiveCandidatePrecedence pins the disambiguation order of the machine-wide scan: strongest signal rank
// (verified session file 0 > argv flag 1 > open fd 2), then the target pane env, then the target PID namespace.
// A tie that leaves no unique answer yields no candidate.
func TestPickLiveCandidatePrecedence(t *testing.T) {
	refs := func(pid int) []string {
		switch pid {
		case 101:
			return []string{"w1:p1"}
		case 102:
			return []string{"w2:p2"}
		case 103:
			return []string{"w1:p1", "w2:p2"}
		}
		return nil
	}
	nsOf := func(pid int) string {
		if pid == 201 {
			return "ns-a"
		}
		return "ns-b"
	}

	cases := []struct {
		name     string
		matches  []LiveCandidate
		wantPane string
		wantNS   string
		wantPID  int
		wantOK   bool
	}{
		{
			name:    "single match wins",
			matches: []LiveCandidate{{pid: 7, rank: 2}},
			wantPID: 7, wantOK: true,
		},
		{
			name: "strongest rank wins over a weaker one",
			matches: []LiveCandidate{
				{pid: 100, rank: 1}, // argv flag
				{pid: 101, rank: 0}, // verified session file
			},
			wantPID: 101, wantOK: true,
		},
		{
			name: "strongest rank scan order independent",
			matches: []LiveCandidate{
				{pid: 101, rank: 0},
				{pid: 100, rank: 1},
			},
			wantPID: 101, wantOK: true,
		},
		{
			name: "same rank unique after rank filter",
			matches: []LiveCandidate{
				{pid: 101, rank: 0},
				{pid: 102, rank: 2},
				{pid: 103, rank: 1},
			},
			wantPID: 101, wantOK: true,
		},
		{
			name: "target pane disambiguates a rank tie",
			matches: []LiveCandidate{
				{pid: 101, rank: 1},
				{pid: 102, rank: 1},
			},
			wantPane: "w1:p1",
			wantPID:  101, wantOK: true,
		},
		{
			name: "target pane with two refs still matches",
			matches: []LiveCandidate{
				{pid: 101, rank: 1},
				{pid: 103, rank: 1},
			},
			wantPane: "w2:p2",
			wantPID:  103, wantOK: true,
		},
		{
			name: "pane tie falls through to namespace",
			matches: []LiveCandidate{
				{pid: 201, rank: 1},
				{pid: 202, rank: 1},
			},
			wantPane: "w1:p1",
			wantNS:   "ns-a",
			wantPID:  201, wantOK: true,
		},
		{
			name: "fully ambiguous yields nothing",
			matches: []LiveCandidate{
				{pid: 101, rank: 1},
				{pid: 102, rank: 1},
			},
			wantPane: "w9:missing",
			wantNS:   "ns-missing",
			wantOK:   false,
		},
		{
			name: "namespace alone disambiguates",
			matches: []LiveCandidate{
				{pid: 201, rank: 2},
				{pid: 202, rank: 2},
			},
			wantNS:  "ns-a",
			wantPID: 201, wantOK: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := PickLiveCandidate(tc.matches, tc.wantPane, tc.wantNS, refs, nsOf)
			if ok != tc.wantOK {
				t.Fatalf("PickLiveCandidate ok = %v, want %v (candidate=%+v)", ok, tc.wantOK, got)
			}
			if ok && got.pid != tc.wantPID {
				t.Fatalf("PickLiveCandidate pid = %d, want %d", got.pid, tc.wantPID)
			}
		})
	}
}

// TestRapidPickCandidateAlwaysStrongestRank is a property: whenever the rank filter leaves a single candidate (the
// common unambiguous case), the returned candidate carries the minimum rank of the whole set and is one of the
// inputs. The rank-direction operator is what the mutation proof flips.
func TestRapidPickCandidateAlwaysStrongestRank(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 12).Draw(t, "n")
		matches := make([]LiveCandidate, 0, n)
		minRank := 3
		for i := 0; i < n; i++ {
			rank := rapid.IntRange(0, 2).Draw(t, "rank")
			if rank < minRank {
				minRank = rank
			}
			matches = append(matches, LiveCandidate{pid: 1000 + i, rank: rank})
		}
		// No pane/ns resolvers: the pure rank path only returns a candidate when the minimum rank is unique.
		got, ok := PickLiveCandidate(matches, "", "", nil, nil)
		if !ok {
			// Ambiguous minimum rank is the only false result on the rank-only path.
			count := 0
			for _, m := range matches {
				if m.rank == minRank {
					count++
				}
			}
			if count != 1 {
				return
			}
			t.Fatalf("unique min rank %d but no candidate returned", minRank)
		}
		if got.rank != minRank {
			t.Fatalf("chosen rank %d, want minimum %d", got.rank, minRank)
		}
		if got.pid < 1000 || got.pid >= 1000+n {
			t.Fatalf("chosen pid %d is not an input", got.pid)
		}
	})
}

func validTestSessionID(s string) bool {
	return strings.HasPrefix(s, "sid-") && len(s) > 4
}

// TestArgvSessionIDTable pins the explicit-id extraction and the --fork-session / "--" rules.
func TestArgvSessionIDTable(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{"short argv", []string{"claude"}, ""},
		{"session-id space form", []string{"claude", "--session-id", "sid-abc"}, "sid-abc"},
		{"session-id equals form", []string{"claude", "--session-id=sid-abc"}, "sid-abc"},
		{"resume short", []string{"claude", "-r", "sid-resume"}, "sid-resume"},
		{"resume long", []string{"claude", "--resume", "sid-resume"}, "sid-resume"},
		{"resume equals", []string{"claude", "--resume=sid-resume"}, "sid-resume"},
		{"r equals", []string{"claude", "-r=sid-r"}, "sid-r"},
		{"resume wins over session", []string{"claude", "--session-id", "sid-one", "--resume", "sid-two"}, "sid-two"},
		{"dash dash stops parsing", []string{"claude", "--", "--session-id", "sid-late"}, ""},
		{"fork session flag drops id", []string{"claude", "--fork-session", "--session-id", "sid-x"}, ""},
		{"fork session equals drops id", []string{"claude", "--fork-session=true", "--session-id=sid-x"}, ""},
		{"fork session after resume", []string{"claude", "--resume", "sid-x", "--fork-session"}, ""},
		{"fork session after r", []string{"claude", "-r", "sid-x", "--fork-session"}, ""},
		{"fork session before resume equals", []string{"claude", "--fork-session", "--resume=sid-x"}, ""},
		{"fork session after session-id", []string{"claude", "--session-id", "sid-x", "--fork-session"}, ""},
		{"invalid id ignored", []string{"claude", "--session-id", "not-an-id"}, ""},
		{"missing value ignored", []string{"claude", "--session-id"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ArgvSessionID(tc.argv, validTestSessionID); got != tc.want {
				t.Fatalf("ArgvSessionID(%v) = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}
}

// TestRapidArgvSessionIDInvariant generates arbitrary argv around the id flags and checks that every non-empty
// result is a valid session id and that a --fork-session anywhere before "--" always yields "".
func TestRapidArgvSessionIDInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id := rapid.StringMatching(`sid-[a-z0-9]{3}`).Draw(t, "id")
		argv := []string{"claude"}
		// Occasionally insert the id via one of the supported forms.
		form := rapid.IntRange(0, 5).Draw(t, "form")
		switch form {
		case 0:
			argv = append(argv, "--session-id", id)
		case 1:
			argv = append(argv, "--session-id="+id)
		case 2:
			argv = append(argv, "--resume", id)
		case 3:
			argv = append(argv, "-r", id)
		case 4:
			argv = append(argv, "--resume="+id)
		case 5:
			argv = append(argv, "-r="+id)
		}
		if rapid.Bool().Draw(t, "fork") {
			argv = append(argv, "--fork-session")
		}
		if rapid.Bool().Draw(t, "dashdash") {
			argv = append(argv, "--", "--session-id", "sid-after")
		}
		got := ArgvSessionID(argv, validTestSessionID)
		if got != "" && !validTestSessionID(got) {
			t.Fatalf("ArgvSessionID returned invalid id %q", got)
		}
		if strings.Contains(strings.Join(argv, " "), "--fork-session") && got != "" {
			t.Fatalf("fork-session must suppress id, got %q from %v", got, argv)
		}
	})
}

func TestArgsHasPrintFlagTable(t *testing.T) {
	cases := []struct {
		argv []string
		want bool
	}{
		{[]string{"claude"}, false},
		{[]string{"claude", "-p"}, true},
		{[]string{"claude", "--print"}, true},
		{[]string{"claude", "--print", "-r", "sid-x"}, true},
		{[]string{"claude", "--", "-p"}, false},
		{[]string{"claude", "-r", "sid-x", "--", "--print"}, false},
	}
	for _, tc := range cases {
		if got := ArgsHasPrintFlag(tc.argv); got != tc.want {
			t.Fatalf("ArgsHasPrintFlag(%v) = %v, want %v", tc.argv, got, tc.want)
		}
	}
}

func TestLiveProcIdentity(t *testing.T) {
	p := NewLiveProc(42, "start", "w1:p1", 7, []string{"claude"})
	if !p.Known() || p.PID() != 42 || p.Start() != "start" || p.Pane() != "w1:p1" || p.PanePID() != 7 {
		t.Fatalf("LiveProc getters mismatch: %+v", p)
	}
	var empty LiveProc
	if empty.Known() {
		t.Fatal("zero LiveProc must be unknown")
	}
}

func TestDescendants(t *testing.T) {
	got := Descendants(map[int]int{2: 1, 3: 2, 4: 2, 5: 9, 6: 6}, []int{1, 1, 0})
	slices.Sort(got)
	if !slices.Equal(got, []int{2, 3, 4}) {
		t.Fatalf("below 1: %v", got)
	}
}
