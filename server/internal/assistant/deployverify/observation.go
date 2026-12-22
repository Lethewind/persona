package deployverify

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deployverify/ledger"
	"github.com/nwverse/persona/server/internal/update"
)

type Observation = ledger.Observation

func ObservationDetail(o Observation, target Target) string {
	if target.Local() {
		return fmt.Sprintf("The local hub build %s contains %s from %s. Reassess the task against its criteria.", o.Commit, target.Commit, target.Repository)
	}
	return fmt.Sprintf("The running build %s in %s contains %s from %s. Reassess the task against its criteria.",
		cmp.Or(o.Commit, o.Version), target.Environment, target.Commit, target.Repository)
}

// LocalWait checks the installed manifest or ancestry, then confirms the serving build stayed put.
func LocalWait(ctx context.Context, target Target, hub string, manifest *update.DeploymentHistory,
	compare func(context.Context, string, string, string) (bool, bool, error), readHead func(context.Context) (string, error)) Observation {
	call, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if hub != target.Commit && (manifest == nil || !strings.EqualFold(manifest.Repository(), target.Repository) || !manifest.Contains(target.Commit)) {
		in, found, err := compare(call, target.Repository, target.Commit, hub)
		if err != nil || !found || !in {
			return Observation{}
		}
	}
	if current, err := readHead(call); err != nil || current != hub {
		return Observation{}
	}
	return Observation{Commit: hub}
}
