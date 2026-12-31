package notifylog

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/attentiondecay"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// Only a committed owner transition to handled is evidence of an action.
// Neither a log entry nor a transport receipt confirms presentation. Automatic
// handling, list reads and surface watermarks supply no per-item outcome.
func (c *Component) recordAction(ctx context.Context, rec assistantwire.NotificationRecord, now time.Time) {
	store := c.host.Store()
	if store == nil || !rec.Kind.Valid() {
		return
	}
	source := assistantwire.AttentionDecaySourceAssistant
	if rec.Kind == assistantwire.NotificationKindRoutinePush || rec.Source == "notify_scheduled" {
		source = assistantwire.AttentionDecaySourceSchedule
	}
	file := managerconf.DefaultFile(identity.HomeDir())
	recorder, err := attentiondecay.Open(file, attentiondecay.NewSettingsStore(store), func() time.Time { return now })
	if err != nil || recorder.Record(ctx, source, rec.Kind, assistantwire.AttentionDecayActed) != nil {
		// Configuration and storage errors can contain private data.
		c.host.Logf("assistant: could not record notification outcome")
	}
}
