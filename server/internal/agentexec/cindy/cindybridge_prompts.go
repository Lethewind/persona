package cindy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/agentjson"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type cindyPendingInteraction struct {
	RequestID string          `json:"requestId"`
	Request   json.RawMessage `json:"request"`
}

func (b *cindyBridge) hasAsk(cindyID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, a := range b.asks {
		if a.cindyID == cindyID {
			return true
		}
	}
	return false
}

func (b *cindyBridge) syncPrompts(ctx context.Context, cindyID, personaID string, pending []cindyPendingInteraction) {
	for _, p := range pending {
		if p.RequestID == "" {
			continue
		}
		ix := mapCindyInteraction(personaID, p)
		if ix == nil {
			continue
		}
		key := cindyID + "/" + p.RequestID
		b.mu.Lock()
		if b.asks == nil {
			b.asks = map[string]*cindyAsk{}
		}
		a := b.asks[key]
		if a != nil && a.decision != nil {
			if a.retryAt.IsZero() || time.Now().Before(a.retryAt) {
				b.mu.Unlock()
				continue
			}
			a.retryAt = time.Time{}
			decision := a.decision
			b.mu.Unlock()
			go b.respondInteraction(ctx, key, cindyID, p.RequestID, decision, a)
			continue
		}
		due := a == nil || (!a.retryAt.IsZero() && !time.Now().Before(a.retryAt))
		var ask *cindyAsk
		if due {
			if a != nil && a.cancel != nil {
				a.cancel()
			}
			ask = &cindyAsk{cindyID: cindyID, reqID: p.RequestID}
			b.asks[key] = ask
		}
		b.mu.Unlock()
		if due {
			b.askInteraction(ctx, key, cindyID, p.RequestID, ix, ask)
		}
	}
}

func (b *cindyBridge) prunePrompts(ctx context.Context, livePrompts, keepPrompts map[string]bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, a := range b.asks {
		if livePrompts[key] || keepPrompts[a.cindyID] {
			continue
		}
		if a.cancel != nil {
			a.cancel()
		}
		delete(b.asks, key)
	}
}

func (b *cindyBridge) askInteraction(ctx context.Context, key, cindyID, requestID string, ix *proto.Interaction, ask *cindyAsk) {
	sum := sha256.Sum256([]byte(key))
	ix.ID = "cindy_" + hex.EncodeToString(sum[:8])
	askCtx, cancel := context.WithCancel(ctx)
	b.mu.Lock()
	if b.asks[key] != ask {
		b.mu.Unlock()
		cancel()
		return
	}
	ask.cancel, ask.retryAt = cancel, time.Time{}
	b.mu.Unlock()
	go func() {
		defer cancel()
		var res proto.Resolution
		err := b.peer.Call(askCtx, "interaction.create", agentjson.Object{"interaction": ix}, &res)
		if askCtx.Err() != nil {
			if ctx.Err() == nil {
				_ = b.peer.Notify("interaction.cancel", agentjson.Object{"id": ix.ID})
			}
			return
		}
		if err != nil {
			b.scheduleAskRetry(key, ask)
			return
		}
		if res.Dismiss {
			return
		}
		decision := mapCindyDecision(ix.Kind, res)
		b.mu.Lock()
		if b.asks[key] == ask {
			ask.decision = decision
		}
		b.mu.Unlock()
		b.respondInteraction(ctx, key, cindyID, requestID, decision, ask)
	}()
}

func (b *cindyBridge) scheduleAskRetry(key string, ask *cindyAsk) {
	b.mu.Lock()
	if b.asks[key] == ask {
		ask.retryAt = time.Now().Add(AskRetry)
	}
	b.mu.Unlock()
}

func (b *cindyBridge) respondInteraction(ctx context.Context, key, cindyID, requestID string, decision agentjson.Object, ask *cindyAsk) {
	if err := b.postJSON(ctx, "/api/interactions/respond", agentjson.Object{
		"sessionId": cindyID,
		"requestId": requestID,
		"decision":  decision,
	}, nil); err != nil && ctx.Err() == nil {
		b.scheduleAskRetry(key, ask)
	}
}

func mapCindyInteraction(personaID string, p cindyPendingInteraction) *proto.Interaction {
	var raw struct {
		Kind        string          `json:"kind"`
		ToolName    string          `json:"toolName"`
		ToolInput   json.RawMessage `json:"toolInput"`
		Description string          `json:"description"`
		Reason      string          `json:"reason"`
		Plan        string          `json:"plan"`
		Questions   []struct {
			Question    string `json:"question"`
			Header      string `json:"header"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(p.Request, &raw) != nil {
		return nil
	}
	ix := &proto.Interaction{SessionID: personaID}
	switch raw.Kind {
	case "plan":
		ix.Kind = proto.IxPlan
		ix.Plan = agentutil.FirstNonEmpty(raw.Plan, raw.Description)
		return ix
	case "question":
		for _, q := range raw.Questions {
			pq := proto.Question{Question: q.Question, Header: q.Header, MultiSelect: q.MultiSelect}
			for _, o := range q.Options {
				pq.Options = append(pq.Options, proto.QuestionOption{Label: o.Label, Description: o.Description})
			}
			ix.Questions = append(ix.Questions, pq)
		}
		if len(ix.Questions) == 0 {
			return nil
		}
		ix.Kind = proto.IxQuestion
		return ix
	default:
		ix.Kind = proto.IxPermission
		ix.ToolName = agentutil.FirstNonEmpty(raw.ToolName, "Tool")
		if len(raw.ToolInput) > 0 && string(raw.ToolInput) != "null" {
			ix.ToolInput = raw.ToolInput
			ix.Summary = toolSummary(ix.ToolName, raw.ToolInput)
		}
		if ix.Summary == "" {
			ix.Summary = agentutil.FirstNonEmpty(raw.Description, ix.ToolName)
		}
		ix.Reason = raw.Reason
		return ix
	}
}

func mapCindyDecision(kind string, res proto.Resolution) agentjson.Object {
	switch kind {
	case proto.IxQuestion:
		return agentjson.Object{"kind": "question", "answers": res.Answers}
	case proto.IxPlan:
		allow := res.Approve != nil && *res.Approve
		if !allow {
			return agentjson.Object{"kind": "permission", "behavior": "deny", "reason": agentutil.FirstNonEmpty(res.Feedback, res.Message, "denied")}
		}
		return agentjson.Object{"kind": "permission", "behavior": "allow"}
	default:
		allow := res.Allow != nil && *res.Allow
		if !allow {
			return agentjson.Object{"kind": "permission", "behavior": "deny", "reason": agentutil.FirstNonEmpty(res.Message, res.Feedback, "denied")}
		}
		return agentjson.Object{"kind": "permission", "behavior": "allow", "always": res.Always}
	}
}
