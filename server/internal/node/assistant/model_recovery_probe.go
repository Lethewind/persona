package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// ModelProbe tests a single configured model through its launcher. It may block.
type ModelProbe func(ctx context.Context, launcher, model string) bool

// WatchMarks asks every minute until ctx is done whether configured models are back (ProbeMarks).
func (o *Owner) WatchMarks(ctx context.Context, d MarkRecords, probe ModelProbe) {
	t := time.NewTicker(ModelRecoveryProbeEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			o.ProbeMarks(ctx, d, probe)
		}
	}
}

// ProbeMarks asks for each protected conversation on a fallback whether its configured model answers, and notes in the
// mark that it does. The switch itself happens on the next message.
func (o *Owner) ProbeMarks(ctx context.Context, d MarkRecords, probe ModelProbe) {
	sessions := d.ModelSessions()
	launchers := make(map[string]string, len(sessions))
	persisted := make(map[string]*proto.ModelRecovery, len(sessions))
	for id, st := range sessions {
		launchers[id] = st.launcher
		if st.recovery != nil {
			persisted[id] = st.recovery
		}
	}
	for id, want := range assistantrecovery.CollectProbeTargets(o.allMarks(), persisted, launchers) {
		if ctx.Err() != nil {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		ok := probe(cctx, want.Launcher(), want.ProbeFrom())
		cancel()
		if !ok {
			continue
		}
		live, known := o.mark(id) // before the record is read: a mark ended after this look is seen by swapMark
		st := d.ModelSession(id)
		r := live
		if !known && !want.FromLive() {
			r = st.recovery
		}
		if !assistantrecovery.ProbeTargetCurrent(r, want.From(), want.ProbeFrom(), want.To(), want.At(), want.Launcher(), st.launcher) {
			continue
		}
		c := *r
		c.Returning = true
		if o.swapMark(id, live, known, &c) {
			o.RecordMark(d, id)
			d.MarksChanged()
		}
	}
}
