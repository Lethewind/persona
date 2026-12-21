package node

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/usagemeter"
)

const runtimeUsageMaxCount = 1_000_000_000

type runtimeUsageReports = runtimeextras.UsageReports

type runtimeUsageReport struct {
	SessionID  string    `json:"session_id"`
	TS         time.Time `json:"ts"`
	Model      string    `json:"model"`
	RequestID  string    `json:"request_id"`
	Input      int64     `json:"input"`
	Output     int64     `json:"output"`
	CacheRead  int64     `json:"cache_read"`
	CacheWrite int64     `json:"cache_write"`
	Reasoning  int64     `json:"reasoning"`
}

func (n *Node) runtimeUsageReport(h *runtimeConn, params json.RawMessage, now time.Time) {
	var p runtimeUsageReport
	if json.Unmarshal(params, &p) != nil || n.peer == nil || n.runtimes == nil {
		return
	}
	minute := p.TS.Truncate(time.Minute)
	if minute.Before(now.Truncate(time.Minute).Add(-usageWindow)) || p.TS.After(now.Add(time.Minute)) || p.Model == "" || len(p.Model) > 256 || len(p.RequestID) > 512 {
		return
	}
	// Real requests fit comfortably below this ceiling. Reasoning is already in output.
	total := int64(0)
	for _, v := range []int64{p.Input, p.Output, p.CacheRead, p.CacheWrite} {
		if v < 0 || v > runtimeUsageMaxCount {
			return
		}
		total += v
	}
	if total == 0 || p.Reasoning < 0 || p.Reasoning > p.Output {
		return
	}
	agent := n.runtimes.usageAgent(h, p.SessionID)
	if !runtimeIDRe.MatchString(agent) || usagemeter.FileMetered(agent) {
		return
	}
	st, _ := n.state.get(p.SessionID)
	dir := ""
	if dirs := n.usageDirs.get(); dirs != nil { // a manager that keeps directories (usage_dirs.go)
		cwd := st.Cwd
		if cwd == "" && n.runtimes != nil {
			if row, _, ok := n.runtimes.rowOf(p.SessionID); ok {
				cwd = row.Cwd
			}
		}
		dir = n.usageDirKey(cwd, dirs.Temps)
		dirs.Want(dir)
	}
	n.runtimeUsage.Record(h.serial, p.SessionID, p.RequestID, now, p.TS, proto.UsageBucket{
		Minute: minute.Unix(), Model: p.Model, Launcher: st.Launcher, Agent: agent, Dir: dir,
		Input: p.Input, Output: p.Output, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite, Requests: 1,
	})
}

func (n *Node) flushRuntimeUsage() {
	if n.peer == nil {
		return
	}
	dirs := n.usageDirs.get()
	n.runtimeUsage.Flush(dirs != nil && dirs.Sessions, func(buckets []proto.UsageReportBucket) error {
		return n.peer.Notify("usage", map[string]any{"add": true, "buckets": buckets})
	})
}

// Resolve ownership, the listed row and its authorized attribution at one registry snapshot.
func (b *runtimeRegistry) usageAgent(h *runtimeConn, id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.owner[id] != h {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	defaultAgent := h.hello.Agent
	if defaultAgent == "" {
		defaultAgent = h.hello.Runtime
	}
	for _, row := range h.sessions {
		if row.SessionID != id {
			continue
		}
		if row.Agent == defaultAgent {
			return row.Agent
		}
		for _, launcher := range h.hello.Launchers {
			if launcher.Agent == row.Agent {
				return row.Agent
			}
		}
	}
	return ""
}
