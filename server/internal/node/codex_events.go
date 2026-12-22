package node

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type codexChecklist struct {
	plan *proto.PlanInfo
	at   time.Time
}

func codexChecklistTurn(turn, active, ended string) bool {
	return turn != "" && turn != ended && (active == "" || turn == active)
}

func (c *codexChecklist) update(params json.RawMessage) bool {
	at := time.Now().UTC()
	plan, valid := transcript.CodexLivePlan(params, at)
	if !valid {
		return false
	}
	if sameCodexChecklist(plan, c.plan) {
		plan.At = c.plan.At
	}
	c.plan, c.at = plan, at
	return true
}

func (c codexChecklist) apply(row *proto.Session, rolloutAt time.Time) {
	if row.Plan != nil && row.Plan.At.After(rolloutAt) {
		rolloutAt = row.Plan.At
	}
	if c.at.After(rolloutAt) {
		plan := c.plan.Clone()
		if plan != nil && sameCodexChecklist(plan, row.Plan) && row.Plan.At.Before(plan.At) {
			plan.At = row.Plan.At
		}
		row.Plan = plan
	}
}

func sameCodexChecklist(left, right *proto.PlanInfo) bool {
	return left != nil && right != nil && left.Done == right.Done && left.Total == right.Total &&
		left.Current == right.Current && slices.Equal(left.Items, right.Items)
}

func (n *Node) notifyCodex() {
	if n.codices == nil {
		return
	}
	select {
	case n.codices.kick <- struct{}{}:
	default:
	}
}

func (n *Node) publishCodex(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-n.codices.kick:
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		for len(n.codices.kick) > 0 {
			<-n.codices.kick
		}
		n.notifySessions()
	}
}

type remoteEventItem struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Text    string `json:"text"`
	Changes []struct {
		Path string `json:"path"`
	} `json:"changes"`
}

func (it *remoteEventItem) UnmarshalJSON(raw []byte) error {
	type plain remoteEventItem
	var envelope struct {
		Payload json.RawMessage `json:"payload"`
		*plain
	}
	envelope.plain = (*plain)(it)
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	if len(envelope.Payload) > 0 && string(envelope.Payload) != "null" {
		return json.Unmarshal(envelope.Payload, (*plain)(it))
	}
	return nil
}
