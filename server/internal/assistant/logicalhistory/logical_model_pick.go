package logicalhistory

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

// Equal engine kinds do not prove that a runtime can resume another connection's
// transcript. Ordinary model picks never grant permission to create a new segment.
func (sw *Component) LogicalAdapterPick(ctx context.Context, machine string, row proto.Session, launcher string) error {
	if row.Launcher == launcher || proto.IsExternalLauncher(row.Launcher) || proto.IsExternalLauncher(launcher) {
		return nil // External picks retain their separate, scoped-main binding path.
	}
	runtime := row.SourceKind == proto.SourceRuntime
	if !runtime {
		list, err := sw.models.Models().PickerLaunchers(ctx, machine)
		if err != nil {
			return err
		}
		for _, l := range list {
			if l.Name == launcher {
				runtime = models.RuntimeSource(l.Source)
				break
			}
		}
	}
	if !runtime {
		return nil
	}
	source := proto.AssistantExecutionIdentity(proto.SessionEngineAgent(row), row.SourceKind, row.SourceInstanceID, row.Launcher)
	if source == "" {
		return sw.host.Refusal(ctx, "unknown_engine")
	}
	var resume string
	if row.Agent == "agy" && row.SourceKind == proto.SourceRuntime {
		resume = row.SessionID
		c, err := sw.LogicalPickConversation(ctx, row.MachineID, row.SessionID)
		if err != nil {
			return err
		}
		if c != nil {
			active, _ := c.Active()
			resume = active.SessionID
		}
	}
	target, err := sw.models.LogicalTarget(ctx, machine, launcher, resume)
	if err != nil {
		return err
	}
	// Older nodes omit the receipt. Never persist an unverified channel change.
	if target.Engine != source || resume != "" && target.ResumeSession != resume {
		return sw.host.Refusal(ctx, "explicit_switch_required")
	}
	return nil
}
