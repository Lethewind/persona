package taskapp

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// CleanCriterionArtifacts preserves checked revisions and never accepts caller-supplied live facts.
// bindPR validates the PR URL and fills a missing head from existing observations.
// linkedMachine confirms whether a file or image belongs to a current task agent.
//
// defaultMachine is the verified machine of the caller reporting the evidence. A file or image that
// omits machine_id is attributed to it before the same linkedMachine check runs; the check is never
// skipped, so a supervisor/conversation machine that is not an active task agent is rejected. An
// empty defaultMachine means no caller machine is available, so a missing machine_id is rejected.
// An explicitly supplied other machine is never overwritten or trusted.
func CleanCriterionArtifacts(input []assistantwire.CriterionArtifact, defaultMachine wireids.MachineID, bindPR func(*assistantwire.CriterionArtifact) error, linkedMachine func(wireids.MachineID) bool) ([]assistantwire.CriterionArtifact, error) {
	if len(input) > 8 {
		return nil, fmt.Errorf("artifacts: at most 8 per criterion")
	}
	out := slices.Clone(input)
	for j := range out {
		a := &out[j]
		loc := fmt.Sprintf("artifacts[%d]", j)
		if !a.Kind.Valid() {
			return nil, fmt.Errorf("%s: unknown artifact kind %q", loc, a.Kind)
		}
		a.Label = strings.TrimSpace(a.Label)
		if len(a.Label) > 200 || len(a.URL) > 2048 || len(a.Path) > 4096 || len(a.HeadOid) > 128 || len(a.Build) > 256 {
			return nil, fmt.Errorf("%s (%s): field too long", loc, a.Kind)
		}
		a.CurrentBuild, a.Stale = "", false
		a.CurrentHeadOid, a.ObservedState, a.ObservedAt, a.VersionChangedAt = "", "", "", ""
		if a.URL != "" {
			u, err := url.Parse(a.URL)
			if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
				return nil, fmt.Errorf("%s (%s): safe HTTP(S) URL required", loc, a.Kind)
			}
		}
		switch a.Kind {
		case assistantwire.CriterionArtifactKindPr:
			if err := bindPR(a); err != nil {
				return nil, fmt.Errorf("%s (%s): %w", loc, a.Kind, err)
			}
		case assistantwire.CriterionArtifactKindFile, assistantwire.CriterionArtifactKindImage:
			if !proto.NodeAbs(a.Path) {
				return nil, fmt.Errorf("%s (%s): absolute file path required", loc, a.Kind)
			}
			if a.MachineID == "" {
				if defaultMachine == "" {
					return nil, fmt.Errorf("%s (%s): machine_id is required and no calling task machine is available", loc, a.Kind)
				}
				a.MachineID = defaultMachine
			}
			if !linkedMachine(a.MachineID) {
				return nil, fmt.Errorf("%s (%s): machine_id is not linked to this task", loc, a.Kind)
			}
		case assistantwire.CriterionArtifactKindURL:
			if a.URL == "" {
				return nil, fmt.Errorf("%s (%s): URL required", loc, a.Kind)
			}
		case assistantwire.CriterionArtifactKindDeploy:
			if a.HeadOid != "" {
				if _, err := hex.DecodeString(a.HeadOid); len(a.HeadOid) != 40 || err != nil {
					return nil, fmt.Errorf("%s (%s): checked deployment commit must be a full SHA", loc, a.Kind)
				}
			}
			a.HeadOid = strings.ToLower(a.HeadOid)
			if strings.TrimSpace(a.Build) == "" {
				return nil, fmt.Errorf("%s (%s): checked deployment build required", loc, a.Kind)
			}
		}
	}
	return out, nil
}
