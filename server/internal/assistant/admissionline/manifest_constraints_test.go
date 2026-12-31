package admissionline

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestNormalizeManifestConstraints(t *testing.T) {
	clis, repo, egress, skill, err := NormalizeManifestConstraints(
		[]string{" GO >= 1.24 ", "swift", "go>=1.24", "   "},
		"GitHub.com/NWVerse/Persona.git/",
		" Corp-Egress ",
		" S1-deadbeef ",
		16, 64,
	)
	if err != nil {
		t.Fatalf("NormalizeManifestConstraints: %v", err)
	}
	if !slices.Equal(clis, []string{"go>=1.24", "swift"}) || repo != "github.com/nwverse/persona" || egress != "corp-egress" || skill != "s1-deadbeef" {
		t.Fatalf("got clis=%v repo=%q egress=%q skill=%q", clis, repo, egress, skill)
	}

	// Trailing slash before .git and multiple trailing slashes both normalize cleanly.
	for _, rawRepo := range []string{
		"github.com/nwverse/persona.git",
		"github.com/nwverse/persona.git/",
		"github.com/nwverse/persona.git///",
		"github.com/nwverse/persona/",
		"github.com/nwverse/persona/.git/",
	} {
		_, gotRepo, _, _, err := NormalizeManifestConstraints(nil, rawRepo, "", "", 16, 64)
		if err != nil {
			t.Fatalf("rawRepo=%q unexpected err: %v", rawRepo, err)
		}
		if gotRepo != "github.com/nwverse/persona" {
			t.Fatalf("rawRepo=%q normalized to %q, want github.com/nwverse/persona", rawRepo, gotRepo)
		}
	}

	for _, bad := range []struct {
		name   string
		clis   []string
		repo   string
		egress string
		skill  string
	}{
		{name: "bad cli version", clis: []string{"go>=abc"}},
		{name: "bad cli name", clis: []string{"../bin/sh"}},
		{name: "repo with url", repo: "https://example.com/org/repo"},
		{name: "repo with creds", repo: "user@example.com/org/repo"},
		{name: "repo with backslash", repo: `example.com/org\repo`},
		{name: "repo without slash", repo: "example.com"},
		{name: "bad egress", egress: "http://" + netip.AddrFrom4([4]byte{10, 0, 0, 1}).String()},
		{name: "bad skill", skill: "s1/bad"},
	} {
		if _, _, _, _, err := NormalizeManifestConstraints(bad.clis, bad.repo, bad.egress, bad.skill, 16, 64); err == nil {
			t.Errorf("%s: expected error, got nil", bad.name)
		}
	}
}

func TestNormalizePlacementConstraintsIncludesManifestFields(t *testing.T) {
	out, err := NormalizePlacementConstraints(&assistantwire.PlacementConstraints{
		OS:                       " LINUX ",
		Workload:                 " Heavy ",
		Capabilities:             []string{"GPU"},
		CandidateMachines:        []string{"Box"},
		RequiredCLIs:             []string{"Go>=1.24"},
		RequiredRepoOrigin:       "github.com/nwverse/persona.git",
		RequiredEgressClass:      "direct",
		RequiredSkillFingerprint: "s1-abc",
	}, 16, 32, 64, func(v string) string {
		if v == "Box" {
			return "m-box"
		}
		return v
	})
	if err != nil {
		t.Fatalf("NormalizePlacementConstraints: %v", err)
	}
	if out.OS != "linux" || out.Workload != "heavy" || !slices.Equal(out.CandidateMachines, []string{"m-box"}) ||
		!slices.Equal(out.RequiredCLIs, []string{"go>=1.24"}) || out.RequiredRepoOrigin != "github.com/nwverse/persona" ||
		out.RequiredEgressClass != "direct" || out.RequiredSkillFingerprint != "s1-abc" {
		t.Fatalf("unexpected normalized constraints: %+v", out)
	}
}

func TestCheckSameOSReroute(t *testing.T) {
	canon := func(id string) string { return id }
	for _, tc := range []struct {
		name        string
		taskMachine string
		fromOS      string
		altOS       string
		constraints *assistantwire.PlacementConstraints
		wantKey     string
		wantOK      bool
	}{
		{name: "linux to darwin blocked", taskMachine: "dev-1", fromOS: "linux", altOS: "darwin", wantKey: "os_mismatch"},
		{name: "darwin to linux blocked", taskMachine: "mac-1", fromOS: "darwin", altOS: "linux", wantKey: "os_mismatch"},
		{name: "linux to windows blocked", taskMachine: "dev-1", fromOS: "linux", altOS: "windows", wantKey: "os_mismatch"},
		{name: "same linux allowed", taskMachine: "dev-1", fromOS: "linux", altOS: "linux", wantOK: true},
		{name: "same darwin allowed", taskMachine: "mac-1", fromOS: "Darwin", altOS: "darwin", wantOK: true},
		{name: "unknown source OS allowed", taskMachine: "dev-1", fromOS: "", altOS: "darwin", wantOK: true},
		{name: "unknown candidate OS allowed", taskMachine: "dev-1", fromOS: "linux", altOS: "", wantOK: true},
		{name: "empty taskMachine (auto) allowed", taskMachine: "", fromOS: "linux", altOS: "darwin", wantOK: true},
		{name: "explicit auto sentinel allowed", taskMachine: "auto", fromOS: "linux", altOS: "darwin", wantOK: true},
		{name: "explicit placement_constraints.os allows cross-OS", taskMachine: "dev-1", fromOS: "linux", altOS: "darwin", constraints: &assistantwire.PlacementConstraints{OS: "darwin"}, wantOK: true},
		{name: "explicit candidate_machines allows listed cross-OS alt", taskMachine: "dev-1", fromOS: "linux", altOS: "darwin", constraints: &assistantwire.PlacementConstraints{CandidateMachines: []string{"alt-box"}}, wantOK: true},
		{name: "candidate_machines without alt still blocks", taskMachine: "dev-1", fromOS: "linux", altOS: "darwin", constraints: &assistantwire.PlacementConstraints{CandidateMachines: []string{"other-box"}}, wantKey: "os_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, args, err := CheckSameOSReroute(tc.taskMachine, tc.fromOS, tc.altOS, "alt-box", "Alt Box", canon, tc.constraints)
			if tc.wantOK != (err == nil) || key != tc.wantKey {
				t.Fatalf("got (key=%q, args=%v, err=%v), want (key=%q, ok=%v)", key, args, err, tc.wantKey, tc.wantOK)
			}
			if !tc.wantOK && (args["required"] != NormalizeOS(tc.fromOS) || args["actual"] != NormalizeOS(tc.altOS)) {
				t.Fatalf("mismatch args = %v, want required=%q actual=%q", args, NormalizeOS(tc.fromOS), NormalizeOS(tc.altOS))
			}
		})
	}
}

func TestRehomeAllowedAndHomePrefixOS(t *testing.T) {
	if got := HomePrefixOS("/home/dev/repo"); got != "linux" {
		t.Fatalf("HomePrefixOS(/home/dev/repo) = %q, want linux", got)
	}
	if got := HomePrefixOS("/Users/dev/repo"); got != "darwin" {
		t.Fatalf("HomePrefixOS(/Users/dev/repo) = %q, want darwin", got)
	}
	if got := HomePrefixOS("/srv/repo"); got != "" {
		t.Fatalf("HomePrefixOS(/srv/repo) = %q, want empty", got)
	}
	for _, tc := range []struct {
		name, dir, fromOS, toOS string
		want                    bool
	}{
		{"tilde portable across OS", "~/code/app", "linux", "darwin", true},
		{"same linux home allowed", "/home/dev/repo", "linux", "linux", true},
		{"same darwin home allowed", "/Users/dev/repo", "darwin", "darwin", true},
		{"cross-OS absolute path blocked", "/home/dev/repo", "linux", "darwin", false},
		{"cross-OS darwin to linux blocked", "/Users/dev/repo", "darwin", "linux", false},
		{"linux home prefix to darwin target blocked even if source OS unknown", "/home/dev/repo", "", "darwin", false},
		{"darwin home prefix to linux target blocked even if source OS unknown", "/Users/dev/repo", "", "linux", false},
		{"both OS unknown preserves legacy rehome", "/home/dev/repo", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RehomeAllowed(tc.dir, tc.fromOS, tc.toOS); got != tc.want {
				t.Fatalf("RehomeAllowed(%q, %q, %q) = %v, want %v", tc.dir, tc.fromOS, tc.toOS, got, tc.want)
			}
		})
	}
}
