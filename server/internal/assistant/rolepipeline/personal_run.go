package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/clubagentread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Startup recovery only needs to read the current stage. It must never dispatch a turn.
type personalStageReader interface {
	On(ctx context.Context) bool
	Load(ctx context.Context) (*assistantwire.RolePipeline, error)
}

// PreservePersonalStart reports whether a plan with no terminal request should stay
// out of interrupted-start recovery. A recorded turn, even one waiting for the owner,
// belongs to the personal stage. An active stage that stopped before ClaimTurn has
// nothing to poll and still needs the interrupted-start warning.
func PreservePersonalStart(ctx context.Context, h personalStageReader) (bool, error) {
	if !h.On(ctx) {
		return true, nil
	}
	p, err := h.Load(ctx)
	if err != nil || p == nil || p.Current < 0 || p.Current >= len(p.Stages) || p.Stages[p.Current].PersonalAgent == nil {
		return false, err
	}
	return p.PersonalTurn != nil || !PersonalStage(p), nil
}

// PersonalHost is what running a personal stage needs from the manager that owns one to-do's pipeline: its durable
// document, the Labs switch, the stage's handoff text and a connector call made on the owner's behalf.
type PersonalHost interface {
	Connector
	personalStageReader
	Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error)
	Title() string
	Message(ctx context.Context, p *assistantwire.RolePipeline) string
	// Send calls a personal Agent tool with the originating device (empty for a background lease).
	Send(ctx context.Context, name string, args json.RawMessage, device string) (proto.ToolResult, bool)
	// Advance follows an applied receipt: the review wake-up or the next stage's dispatch.
	Advance(ctx context.Context, saved *assistantwire.RolePipeline, decision assistantwire.RolePipelineDecision, now time.Time) error
	Logf(format string, args ...any)
	ReleaseSeat(ctx context.Context, seat assistantwire.RolePipelineVerifySeat)
}

// CheckTurn admits a receipt only from the live turn of a personal stage, and never a turn's receipt elsewhere.
func CheckTurn(p *assistantwire.RolePipeline, turn assistantwire.RoleTurnID) error {
	if PersonalStage(p) {
		if turn == "" || p.PersonalTurn == nil || p.PersonalTurn.ID != turn {
			return ErrConflict
		}
	} else if turn != "" {
		return ErrConflict
	}
	return nil
}

// ClaimTurn records a dispatch in the durable document before anything is sent, so a retry after a timeout never
// sends the same instructions twice. Without a device or a background lease the turn waits for the owner.
func ClaimTurn(ctx context.Context, h PersonalHost, p *assistantwire.RolePipeline, device string, id assistantwire.RoleTurnID, now time.Time) (*assistantwire.RolePipeline, error) {
	if p.PersonalTurn != nil && (p.PersonalTurn.ID != "" || device == "") {
		return p, nil
	}
	turn := &assistantwire.RolePersonalTurn{}
	if device != "" || p.Stages[p.Current].PersonalAgent.Background {
		turn.ID, turn.StartedAt = id, now.UTC()
	}
	p = Clone(p)
	p.PersonalTurn = turn
	saved, err := h.Save(ctx, p, p.Revision, now)
	if err != nil {
		return nil, err
	}
	if turn.ID != "" {
		go sendTurn(context.WithoutCancel(ctx), h, Clone(saved), device)
	}
	return saved, nil
}

func sendTurn(ctx context.Context, h PersonalHost, p *assistantwire.RolePipeline, device string) {
	sendCtx, cancel := context.WithTimeout(ctx, 16*time.Minute)
	defer cancel()
	target, err := Resolve(sendCtx, h, p.Stages[p.Current].PersonalAgent)
	if err != nil {
		BlockTurn(ctx, h, p, "Personal Agent unavailable")
		return
	}
	if device == "" && !target.Background {
		p.PersonalTurn = &assistantwire.RolePersonalTurn{}
		saveTurn(ctx, h, p)
		return
	}
	name, key := StartTool, target.SessionKey
	args := map[string]any{"text": h.Message(ctx, p)}
	if key != "" {
		name = SendTool
		args["session_key"] = key
	} else {
		args["account_id"] = target.AccountID
		args["title"] = textfmt.ClipRunes(h.Title(), 120)
	}
	raw, _ := json.Marshal(args)
	live, err := h.Load(ctx)
	if err != nil {
		h.Logf("task %s: check personal Agent turn: %v", p.TodoID, err)
		return
	}
	if !sameLiveTurn(p, live) || !h.On(ctx) {
		return
	}
	res, ok := h.Send(sendCtx, name, raw, device)
	if key == "" {
		key = assistantwire.PersonalSessionKey(clubagentread.StartedKey(res))
	}
	if !ok || res.IsError || key == "" {
		BlockTurn(ctx, h, p, "Personal Agent dispatch was declined or could not be verified")
		return
	}
	// Only the local write can be retried. The connector has already sent the turn.
	for attempt := 0; attempt < casAttempts; attempt++ {
		if attempt > 0 {
			live, err = h.Load(ctx)
			if err != nil {
				break
			}
		}
		if !sameLiveTurn(p, live) {
			return
		}
		live.PersonalTurn.SessionKey = key
		_, err = h.Save(ctx, live, live.Revision, time.Now())
		if !errors.Is(err, ErrConflict) {
			break
		}
	}
	if err != nil {
		h.Logf("task %s: record sent personal Agent turn: %v", p.TodoID, err)
	}
}

func sameLiveTurn(sent, live *assistantwire.RolePipeline) bool {
	return sameStageRound(sent, live) && PersonalStage(live) && sent.PersonalTurn != nil && sent.PersonalTurn.ID != "" &&
		live.PersonalTurn != nil && live.PersonalTurn.ID == sent.PersonalTurn.ID && live.PersonalTurn.SessionKey == ""
}

func saveTurn(ctx context.Context, h PersonalHost, p *assistantwire.RolePipeline) {
	if _, err := h.Save(ctx, p, p.Revision, time.Now()); err != nil && !errors.Is(err, ErrConflict) {
		h.Logf("task %s: save personal Agent turn: %v", p.TodoID, err)
	}
}

// BlockTurn ends the live turn with a blocked receipt.
func BlockTurn(ctx context.Context, h PersonalHost, p *assistantwire.RolePipeline, reason string) {
	FinishTurn(ctx, h, p, assistantwire.RolePipelineReceipt{Kind: assistantwire.RoleReceiptBlocked, StageIndex: p.Current, Summary: reason})
}

// FinishTurn applies a receipt bound to p's live turn; a done result that breaks the contract blocks the stage.
func FinishTurn(ctx context.Context, h PersonalHost, p *assistantwire.RolePipeline, in assistantwire.RolePipelineReceipt) {
	turn := p.PersonalTurn.ID
	saved, decision, err := ApplyReceipt(func() (*assistantwire.RolePipeline, error) {
		cur, err := h.Load(ctx)
		if err != nil || cur == nil {
			return cur, err
		}
		return cur, CheckTurn(cur, turn)
	}, func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
		return h.Save(ctx, p, expected, now)
	}, in, p.Revision, time.Now())
	if err != nil {
		if errors.Is(err, ErrInvalid) && in.Kind == assistantwire.RoleReceiptDone {
			BlockTurn(ctx, h, p, err.Error())
		}
		return
	}
	if err := h.Advance(ctx, saved, decision, time.Now()); err != nil {
		h.Logf("task %s: follow up personal stage receipt: %v", saved.TodoID, err)
	}
}

// PollTurn reads one to-do's live turn and applies its receipt, or saves a change to its waiting flag.
func PollTurn(ctx context.Context, h PersonalHost, now time.Time) {
	p, err := h.Load(ctx)
	if err != nil || !PersonalStage(p) || p.PersonalTurn == nil || p.PersonalTurn.ID == "" {
		return
	}
	waiting := p.PersonalTurn.Waiting
	if receipt := Poll(ctx, h, p, now); receipt != nil {
		FinishTurn(ctx, h, p, *receipt)
	} else if p.PersonalTurn.Waiting != waiting {
		saveTurn(ctx, h, p)
	}
}

// HotSwapPersonal retires the live turn of a personal stage whose role changed, keeping the chosen executor and
// its conversation: the owner sends again instead of the linked terminal receiving the stage.
func HotSwapPersonal(p *assistantwire.RolePipeline, idx int, from assistantwire.CollaborationRoleSlug, in assistantwire.RolePipelineHotSwapRequest, now time.Time) error {
	stage := &p.Stages[idx]
	if idx != p.Current || p.PersonalTurn == nil || in.Launcher != "" || in.Runtime != "" || in.Model != "" {
		return fmt.Errorf("%w: cannot override the personal Agent runtime", ErrInvalid)
	}
	if p.PersonalTurn.ID != "" && p.PersonalTurn.SessionKey == "" {
		return ErrConflict
	}
	if key := p.PersonalTurn.SessionKey; key != "" {
		stage.PersonalAgent.SessionKey = key
	}
	p.PersonalTurn = &assistantwire.RolePersonalTurn{}
	p.HotSwaps = append(p.HotSwaps, assistantwire.RolePipelineHotSwap{StageIndex: idx, FromRole: from, ToRole: in.Role, At: now,
		Reason: textfmt.Clip(strings.TrimSpace(in.Reason), 300)})
	if len(p.HotSwaps) > 20 {
		p.HotSwaps = p.HotSwaps[len(p.HotSwaps)-20:]
	}
	return nil
}
