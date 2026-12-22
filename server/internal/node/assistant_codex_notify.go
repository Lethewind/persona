package node

import (
	"bufio"
	"encoding/json"
	"io"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// codexLineMax is the longest app-server line read; a var so tests can lower it.
var codexLineMax = 64 * 1024 * 1024

// read handles everything the app-server writes: responses, notifications, and requests to us (approvals…).
func (c *codexConn) read(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), codexLineMax)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' { // an interactive shell may print banners
			continue
		}
		var m codexMessage
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		c.receive(m)
	}
	stopUnreadAssistant(c.p.ownerOr(c.n).logger, c.p, "codex "+c.key, sc.Err()) // the exit goroutine in spawnCodex cleans up
}

func (c *codexConn) receive(m codexMessage) {
	if m.Method == "" && len(m.ID) > 0 {
		var id int64
		if json.Unmarshal(m.ID, &id) != nil {
			return
		}
		c.mu.Lock()
		ch := c.pending[id]
		c.mu.Unlock()
		if ch != nil {
			select {
			case ch <- codexReply{Result: m.Result, Err: m.Error}:
			default:
			}
		}
		return
	}
	// Replies and protocol notices, including deprecationNotice from a watchdog thread/read, leave the turn quiet.
	if m.Method != "" && (m.Method != "deprecationNotice" || len(m.ID) != 0) && c.p != nil {
		c.mu.Lock()
		c.p.reading.Add(1)
		if len(m.ID) > 0 {
			var request codexRequest
			if json.Unmarshal(m.Params, &request) == nil {
				c.noteTurnActivityLocked(request.ThreadID, request.TurnID)
			}
		}
		c.mu.Unlock()
		defer c.p.reading.Add(-1)
	}
	if c.onMessage != nil {
		c.onMessage(m)
		return
	}
	if m.Method != "" && len(m.ID) > 0 {
		c.serve(m)
	} else if m.Method != "" {
		c.notification(m.Method, m.Params)
	}
}

func (c *codexConn) notification(method string, params json.RawMessage) {
	if method == "deprecationNotice" {
		return
	}
	n, p := c.p.ownerOr(c.n), c.p
	var ev struct {
		ThreadID string `json:"threadId"`
		Settings struct {
			Approval      json.RawMessage `json:"approvalPolicy"`
			SandboxPolicy json.RawMessage `json:"sandboxPolicy"`
			SandboxRaw    json.RawMessage `json:"sandbox"`
			Permissions   json.RawMessage `json:"permissions"`
			Model         string          `json:"model"`
			ServiceTier   json.RawMessage `json:"serviceTier"`
		} `json:"threadSettings"`
		TurnID string `json:"turnId"`
		Delta  string `json:"delta"`
		Turn   struct {
			ID     string          `json:"id"`
			Status string          `json:"status"`
			Error  json.RawMessage `json:"error"`
		} `json:"turn"`
		Item struct {
			Type    string `json:"type"`
			ID      string `json:"id"`
			Text    string `json:"text"`
			Changes []struct {
				Path string `json:"path"`
			} `json:"changes"`
		} `json:"item"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		WillRetry bool            `json:"willRetry"`
		RequestID json.RawMessage `json:"requestId"`
		// TokenUsage: thread/tokenUsage/updated, a request's usage and the model's window (#10278).
		TokenUsage struct {
			Last struct {
				InputTokens int64 `json:"inputTokens"`
			} `json:"last"`
			ModelContextWindow int64 `json:"modelContextWindow"`
		} `json:"tokenUsage"`
	}
	if json.Unmarshal(params, &ev) != nil {
		return
	}
	c.mu.Lock()
	thread := c.threadID
	turn := ev.TurnID
	if method == "turn/completed" {
		turn = ev.Turn.ID
	}
	c.noteTurnActivityLocked(ev.ThreadID, turn)
	c.mu.Unlock()
	if ev.ThreadID != "" && thread != "" && ev.ThreadID != thread {
		return // a subagent's thread: its items are in the main rollout's events anyway
	}
	switch method {
	case "turn/plan/updated":
		c.mu.Lock()
		applied := ev.ThreadID != "" && ev.ThreadID == c.threadID &&
			codexChecklistTurn(ev.TurnID, c.turnID, c.endedTurnID) && c.checklist.update(params)
		c.mu.Unlock()
		if applied {
			n.notifyCodex()
		}
	case "thread/reverted":
		c.mu.Lock()
		c.checklist = codexChecklist{}
		c.mu.Unlock()
		n.notifyCodex()
	case "thread/settings/updated":
		c.mu.Lock()
		// An out-of-band policy change invalidates the thread acknowledgement.
		hasAny := ev.Settings.Approval != nil || ev.Settings.SandboxPolicy != nil || ev.Settings.SandboxRaw != nil || ev.Settings.Permissions != nil
		if hasAny {
			c.policy = nodekit.CodexPolicy{}
		}
		c.speedModel = firstNonEmpty(ev.Settings.Model, c.speedModel)
		if tier := codexServiceTier(ev.Settings.ServiceTier); tier != "" {
			c.serviceTier = tier
			c.serviceTierRevision++
		}
		c.mu.Unlock()
		n.notifyCodex()
	case "turn/started":
		c.mu.Lock()
		ended := ev.Turn.ID != "" && c.endedTurnID == ev.Turn.ID
		if !ended {
			c.turnID = ev.Turn.ID
			c.loop = codexCompactionLoop{}
			c.noteTurnActivityLocked(ev.ThreadID, ev.Turn.ID)
		}
		c.mu.Unlock()
		if ended {
			return // a duplicate notification after turn/completed cannot make the same turn active again
		}
		n.ttft.armIfUnarmed(p.id, time.Now(), ev.Turn.ID)
		p.mu.Lock()
		had := p.partial.Len() > 0
		p.partial.Reset()
		p.turnInterrupted = false
		p.turnError = ""
		p.turnErrorKind = ""
		resumed := !p.busy
		p.busy = true
		p.lastActive = time.Now()
		p.mu.Unlock()
		n.clearAssistantExitError(p.id)
		if resumed {
			n.notifySessions()
		}
		if had {
			n.emitDelta(p.id, "")
		}
	case "item/started":
		if ev.Item.Type == "fileChange" {
			var paths []string
			for _, ch := range ev.Item.Changes {
				paths = append(paths, ch.Path)
			}
			c.mu.Lock()
			c.files[ev.Item.ID] = paths
			c.mu.Unlock()
		}
		if ev.Item.Type != "agentMessage" {
			return
		}
		// A new message: the last one is in the rollout by now; clear the live copy so it is not shown twice.
		p.mu.Lock()
		had := p.partial.Len() > 0
		p.partial.Reset()
		p.lastActive = time.Now()
		p.mu.Unlock()
		if had {
			n.emitDelta(p.id, "")
		}
	case "item/agentMessage/delta":
		if ev.Delta != "" {
			n.ttft.firstToken(p.id, time.Now(), ev.TurnID)
		}
		p.mu.Lock()
		text := n.appendDeltaLocked(p, ev.Delta)
		p.lastActive = time.Now()
		p.mu.Unlock()
		if text != "" {
			n.emitDelta(p.id, text)
		}
	case "item/reasoning/textDelta", "item/reasoning/summaryTextDelta":
		if ev.Delta != "" {
			n.ttft.firstToken(p.id, time.Now(), ev.TurnID)
		}
	case "thread/tokenUsage/updated":
		c.noteRequest(ev.TokenUsage.Last.InputTokens, ev.TokenUsage.ModelContextWindow, c.turnModel())
	case "thread/compacted":
		c.compacted()
	case "item/completed":
		c.mu.Lock()
		delete(c.files, ev.Item.ID)
		delete(c.boundaryApprovals, ev.Item.ID)
		c.mu.Unlock()
		if ev.Item.Type == "commandExecution" {
			c.requestTaskSync()
		}
		if ev.Item.Type == "contextCompaction" {
			c.compacted()
		}
		if ev.Item.Type == "agentMessage" {
			n.emitDelta(p.id, ev.Item.Text) // until the item arrives from the rollout
		}
		if f, err := n.file(p.id); err == nil {
			n.refresh(p.id, f)
		}
	case "turn/completed":
		n.ttft.clearPending(p.id)
		c.mu.Lock()
		if ev.Turn.ID != "" {
			c.endedTurnID = ev.Turn.ID
		}
		if c.turnID == ev.Turn.ID {
			c.turnID = ""
			c.policy.EndTurn()
		}
		c.mu.Unlock()
		var failure, failureKind string
		modelServiceFailure := false
		if ev.Turn.Status != "interrupted" {
			if len(ev.Turn.Error) > 0 && string(ev.Turn.Error) != "null" {
				failure, failureKind, modelServiceFailure = transcript.CodexTurnErrorRecovery(ev.Turn.Error)
			}
			if failure == "" && (ev.Turn.Status == "failed" || (ev.Turn.Status != "completed" && ev.Turn.Status != "")) {
				failure = transcript.CodexTurnFailed
			}
		}
		if stop, model := c.endTurnLoop(); stop != "" {
			// The loop's interrupt (assistant_codex_compaction_loop.go): the user's to act on, never a "Continue".
			if failure == "" {
				failure, failureKind, modelServiceFailure = stop, proto.TurnErrorUser, false
			}
			n.leaveLoopingFallback(p.id, model)
		}
		if failure != "" {
			n.logger.Printf("assistant codex %s: turn %s: %s", short(p.id), ev.Turn.Status, failure)
		}
		failureKinds := []string{failureKind}
		if modelServiceFailure {
			failureKinds = append(failureKinds, assistantModelServiceFailure)
			if failureKind != proto.TurnErrorUser && failureKind != proto.TurnErrorUsageLimit {
				failureKind = proto.TurnErrorTransient
			}
		}
		recovering := n.recoverAssistantResult(p, failure != "", failure, failureKinds...)
		if !recovering {
			n.clearAssistantRecovery(p, failure == "")
			if failure != "" {
				n.handleModelRouteFailure(p, failure)
			}
		}
		p.mu.Lock()
		if !recovering {
			p.busy = false
		}
		p.turnError = failure
		p.turnErrorKind = failureKind
		p.turnInterrupted = false
		p.lastActive = time.Now()
		p.partial.Reset()
		manual := p.manual
		p.manual, p.compacting = false, false
		p.mu.Unlock()
		n.clearAssistantExitError(p.id)
		if manual { // the turn the compaction ran in ended before its item came: done, unless it failed
			n.compactionEnded(p.id, snippet(failure))
		}
		if f, err := n.file(p.id); err == nil {
			n.refresh(p.id, f)
		}
		n.emitDelta(p.id, "")
		if !recovering {
			n.notifySessions()
			if p.retiring.Load() {
				n.settleSoon(p)
			}
		}
		c.requestTaskSync()
	case "error":
		if !ev.WillRetry {
			n.logger.Printf("assistant codex %s: %s", short(p.id), ev.Error.Message)
		}
	case "serverRequest/resolved":
		// Answered some other way (the turn was interrupted): drop the phone's question.
		c.mu.Lock()
		cancel := c.asks[string(ev.RequestID)]
		c.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
}

func (c *codexConn) noteTurnActivityLocked(thread, turn string) {
	if thread != "" && thread == c.threadID && turn != "" && turn == c.turnID {
		c.p.printed()
	}
}
