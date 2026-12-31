package spaceprofile_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
)

func TestSpaceProfilePolicy(t *testing.T) {
	r := spaceprofileadapt.Record{Slug: "team", Projects: []string{"one", "two", "one"}, SupervisionPolicy: "routine"}
	got, err := spaceprofileadapt.Context(r, "lead")
	if err != nil || got.Domain != "work" || got.ContextMode != "track" || got.SupervisionPolicy != "space_lead" || !slices.Equal(got.Projects, []string{"one", "two"}) {
		t.Fatal(got, err)
	}
	r.Domain = "health"
	r.ContextMode = "none"
	got, err = spaceprofileadapt.Context(r, "")
	if err != nil || got.Domain != "health" || got.ContextMode != "none" || got.SupervisionPolicy != "routine" {
		t.Fatal(got, err)
	}
	r.Domain = "unknown"
	if _, err := spaceprofileadapt.Context(r, ""); err == nil {
		t.Fatal("invalid domain")
	}
	for _, tc := range []struct {
		name, slug, domain, want string
	}{
		{"main unset stays unscoped", "", "", ""},
		{"builtin health unset defaults health", "health", "", "health"},
		{"unset exact life slug defaults work", "life", "", "work"},
		{"unset life-space slug defaults work", "life-space", "", "work"},
		{"explicit life domain wins", "life-space", "life", "life"},
		{"explicit work on life slug wins", "life", "work", "work"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := spaceprofileadapt.Context(spaceprofileadapt.Record{Slug: tc.slug, Domain: tc.domain}, "")
			if err != nil || got.Domain != tc.want {
				t.Fatalf("Context(slug=%q, domain=%q) = (%q, %v), want (%q, nil)", tc.slug, tc.domain, got.Domain, err, tc.want)
			}
		})
	}
}
