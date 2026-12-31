//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var idleCompactPolicy = assistantwire.IdleCompaction{Enabled: true, IdleMinutes: 30, ContextTokens: 300000}

type idleCompactSink struct {
	syncBuffer
	compact chan struct{}
}

func (s *idleCompactSink) Close() error { return nil }

func (s *idleCompactSink) Write(line []byte) (int, error) {
	n, err := s.syncBuffer.Write(line)
	var v struct {
		Type    string `json:"type"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &v) == nil && v.Type == "user" && string(v.Message.Content) == `"/compact"` {
		select {
		case s.compact <- struct{}{}:
		default:
		}
	}
	return n, err
}

func idleCompactFixture(t *testing.T, started ...func(*procNow)) (*Node, *nodeassistant.Process, *idleCompactSink) {
	t.Helper()
	n := codexTestNode(t)
	// Record the fake process's launcher and profile as a real start would. The
	// compaction watchdog can then time delivery without discovering a legacy profile in the host shell.
	const launcher = "idle-compaction-test"
	n.setManaged([]proto.ManagedLauncher{{Name: launcher, Kind: "api", Agent: "claude"}})
	cachedAssistantProbe(t, launcher, proto.LauncherDetail{Agent: "claude"})
	sink := &idleCompactSink{compact: make(chan struct{}, 10)}
	in := &ackControlWriter{WriteCloser: sink}
	p := viewErrorsClaude(t, n, in, func(v *procNow) {
		v.Launcher, v.Model.IsMain, v.Model.ConfigDir = launcher, true, "default"
		v.Context = idleCompactPolicy.ContextTokens
		for _, change := range started {
			change(v)
		}
		v.Fingerprint = n.executionFingerprint(v.Launcher, v.Model)
	})
	in.p = p
	recordtest.Edit(n.state, p.ID(), func(st *recordtest.Row) bool {
		st.Launcher, st.ConfigDir = p.StartedWith().Launcher, nowOf(p).Model.ConfigDir
		st.IsMain = true
		st.OriginKnown = true
		st.IdleCompaction = &recordwire.IdleCompactionState{
			Policy: idleCompactPolicy, Since: time.Now().Add(-time.Hour), Tokens: idleCompactPolicy.ContextTokens,
		}
		return true
	})
	return n, p, sink
}

func idleCompactCall(ctx context.Context, n *Node, p *nodeassistant.Process, policy assistantwire.IdleCompaction, source *proto.MessageSource) error {
	params, _ := json.Marshal(map[string]any{
		"session_id": p.ID(), "text": "background wake", "is_main": true,
		"idle_compaction": policy, "message_source": source,
	})
	_, err := n.handle(ctx, "assistant.send", params)
	return err
}

func idleCompactStream(n *Node, p *nodeassistant.Process, lines ...string) {
	n.readAssistant(p, strings.NewReader(strings.Join(lines, "\n")+"\n"))
}

func idleCompactAwait(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("unattended delivery did not finish")
	}
}

const emptyCompactionResult = `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["Error during compaction: summarization produced empty response"]}`

// idleAnHour has the fixture's process last at work an hour ago, with a context it is compacted at.
func idleAnHour(v *procNow) { v.LastActive, v.CompactIdleAt = time.Now().Add(-time.Hour), v.Context }

func TestMainIdleReleaseCompactionReportsEmptySummary(t *testing.T) {
	n, p, sink := idleCompactFixture(t, idleAnHour)
	previous, _ := recordtest.Get(n.state, p.ID())
	n.sweepAssistants()
	st, _ := recordtest.Get(n.state, p.ID())
	if st.Compaction == nil || st.Compaction.State != proto.CompactionRunning || !strings.Contains(sink.String(), `"/compact"`) {
		t.Fatalf("release did not report its compaction: %+v", st.Compaction)
	}
	idleCompactStream(n, p, emptyCompactionResult)
	recordtest.Put(n.state, p.ID(), previous)
	st, _ = recordtest.Get(n.state, p.ID())
	if st.Compaction == nil || st.Compaction.State != proto.CompactionFailed || !strings.Contains(st.Compaction.Error, "summarization produced empty response") {
		t.Fatalf("release lost the provider's reason: %+v", st.Compaction)
	}
	again := p.IdleCompactable()
	if again {
		t.Fatal("the reaper would send /compact again once the process is idle long enough")
	}
}

// The explicit compact_if_full ask on a managed assistant (#32367). Unlike idle compaction, this is a caller that
// requires the compaction before its text goes in, so a failure or a still-running compaction must withhold the
// message and answer with a delivered:"none" refusal the scheduler can retry idempotently.
const (
	explicitFullWindow = 200000
	explicitFullTokens = 190000 // 95% of the window: over proto.ContextNearlyFullShare (0.85)
)
