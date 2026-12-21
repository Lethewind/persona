package sessionauth

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// PageToolName is the stable wire name of the Dashboards page tool. It is the one page-routine-dependent tool that a
// verified routine run keeps, narrowed to its own page; an unverified identity loses it entirely.
const PageToolName = "page"

// PageRoutineDeniedTool reports whether a tool is never listed to a page-bound routine run, even when the run's page
// grant is verified: the delivery, inbox and publishing tools a scheduled run must not use. This is the single truth
// for the set shared by the views component and the mcpdiscovery answer.
func PageRoutineDeniedTool(name string) bool {
	switch name {
	case "notify_user", "inbox_post", "phone_notify", assistantwire.ArtifactToolName:
		return true
	}
	return false
}

// PageRoutineFallbackTools returns the ordered, always-non-nil list kept for a caller whose page-routine identity
// cannot be established. It drops the page tool and every delivery/publishing tool whose listing depends on the
// page-routine grant; every other tool stays in its original order.
func PageRoutineFallbackTools(tools []proto.Tool) []proto.Tool {
	out := make([]proto.Tool, 0, len(tools))
	for _, tool := range tools {
		if tool.Name == PageToolName || PageRoutineDeniedTool(tool.Name) {
			continue
		}
		out = append(out, tool)
	}
	return out
}

// PageRoutineAttested reports whether the node supplied model_source evidence naming a non-empty routine. A known
// attestation with an empty routine is the node explicitly saying this is not a routine, so it does not count.
func PageRoutineAttested(ctx context.Context) bool {
	attested := PageRoutineAttestationOf(ctx)
	return attested.Known() && attested.Routine() != ""
}
