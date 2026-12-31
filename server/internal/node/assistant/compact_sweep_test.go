package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// runningCompactions is the records of the compactions that run, by conversation.
type runningCompactions struct {
	since map[string]time.Time
	ended map[string]string
}

func (r *runningCompactions) RunningCompactionStart(id string) (time.Time, bool) {
	at, ok := r.since[id]
	return at, ok
}

func (r *runningCompactions) EndCompaction(id, failure string) { r.ended[id] = failure }

// The record of a compaction whose process exited, or was replaced by one that knows nothing of it, is ended with the
// reason. One whose process runs it, or read its end a moment ago and is about to record that, is left alone, and so is
// a newer compaction than the one the look began with.
func TestSweepCompactions(t *testing.T) {
	now := time.Now().UTC()
	at := map[string]time.Time{"exited": now, "replaced": now.Add(-2 * time.Minute), "runs it": now.Add(-5 * time.Second), "just ended": now.Add(-30 * time.Second)}
	var o Owner
	for id, start := range at {
		p := newProcess(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude"})
		if id != "replaced" {
			p.CompactionAsked("", start)
		}
		if id == "just ended" {
			p.ResultRead(agentexec.TurnResult{}, nil, nil)
		}
		if id != "exited" {
			o.Register(id, "", p)
		}
	}
	records := &runningCompactions{since: at, ended: map[string]string{}}
	o.SweepCompactions(records, []string{"exited", "replaced", "runs it", "just ended", "ended since"})
	if len(records.ended) != 2 || records.ended["exited"] != w122CompactSweepExitedMessage || records.ended["replaced"] != w122CompactSweepRestartedMessage {
		t.Fatalf("ended %q", records.ended)
	}
}
