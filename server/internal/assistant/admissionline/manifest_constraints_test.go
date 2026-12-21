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
