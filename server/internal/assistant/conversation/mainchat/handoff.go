package mainchat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// handoffKey is the setting with what the old main conversation left, until the next one takes it.
const handoffKey = "assistant.main_handoff"

type handoffTurn struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// handoff is what a replaced main conversation left for the next one (node assistant.handoff), as it is stored. The
// segment switch keeps a record of the same shape in the root; TestMainHandoffRecordsShareTheirFields compares them.
type handoff struct {
	From      string    `json:"from"`
	MachineID string    `json:"machine_id"`
	Until     time.Time `json:"until"`
	// For: the new main conversation it waits in, started without a message (Android starts it empty, then sends).
	// A cleared external choice reserves this ID before its start, so retries cannot create another conversation.
	For               string                            `json:"for,omitempty"`
	FromEngine        string                            `json:"from_engine,omitempty"`
	NativeSessionID   string                            `json:"native_session_id,omitempty"`
	TranscriptPath    string                            `json:"transcript_path,omitempty"`
	FromLauncher      string                            `json:"from_launcher,omitempty"`
	FromModel         string                            `json:"from_model,omitempty"`
	Summary           string                            `json:"summary,omitempty"`
	SummarySource     proto.HandoffSummarySource        `json:"summary_source,omitempty"`
	SummaryFallback   string                            `json:"summary_fallback,omitempty"`
	OpenTodos         string                            `json:"open_todos,omitempty"`
	WorkflowProtocols string                            `json:"workflow_protocols,omitempty"`
	Partial           bool                              `json:"partial,omitempty"`
	HistoryMissing    bool                              `json:"history_missing,omitempty"`
	Recent            []handoffTurn                     `json:"recent,omitempty"`
	Older             []prompts.EngineHandoffTranscript `json:"older,omitempty"`
	// Pick: model pick of a cleared main conversation; nil for a replaced one.
	Pick *models.ModelPick `json:"pick,omitempty"`
}

// carries reports whether h has anything of the old conversation's content.
func (h handoff) carries() bool { return h.Summary != "" || len(h.Recent) > 0 }

func (h handoff) turns() []prompts.HandoffTurn {
	turns := make([]prompts.HandoffTurn, 0, len(h.Recent))
	for _, t := range h.Recent {
		turns = append(turns, prompts.HandoffTurn{Role: t.Role, Text: t.Text})
	}
	return turns
}

// bounded is h within the handoff budget.
func (h handoff) bounded() handoff {
	var recent []prompts.HandoffTurn
	h.FromLauncher, h.FromModel, h.Summary, recent, h.Partial = segmentrotate.BoundHandoff(h.FromLauncher, h.FromModel, h.Summary, h.turns(), h.Partial, true)
	h.OpenTodos = segmentrotate.BoundOpenTodos(h.OpenTodos)
	h.WorkflowProtocols = segmentrotate.BoundWorkflowProtocols(h.WorkflowProtocols)
	h.Recent = nil
	for _, t := range recent {
		h.Recent = append(h.Recent, handoffTurn{Role: t.Role, Text: t.Text})
	}
	return h
}

// render puts what the old main conversation left before text (prompts/assistant/main_handoff).
func (h handoff) render(zone *time.Location, text, agent string) string {
	hp := prompts.MainHandoff{FromID: h.From, Summary: h.Summary, Recent: h.turns(), Text: text}
	local := h.Until.In(zone)
	// i18n-ignore: a model reads it inside prompts/assistant/main_handoff, which is in the same words
	hp.Until = fmt.Sprintf("%d月%d日 %02d:%02d", local.Month(), local.Day(), local.Hour(), local.Minute())
	if agent == agentprompt.Antigravity {
		if ordered, ok := agentprompt.WorkflowCommand(text); ok {
			hp.Text = ""
			return agentprompt.WithContext(agent, ordered, strings.TrimSpace(prompts.RenderMainHandoff(hp)))
		}
	}
	return prompts.RenderMainHandoff(hp)
}

// readHandoff is what waits for the next main conversation. An unreadable one is an error, never none.
func (c *Chat) readHandoff(ctx context.Context) (handoff, error) {
	st := c.core.Store()
	if st == nil {
		c.keptMu.Lock()
		defer c.keptMu.Unlock()
		return c.kept.bounded(), nil
	}
	var h handoff
	if _, err := st.Setting(ctx, handoffKey, &h); err != nil {
		return handoff{}, err
	}
	// A previously prepared handoff can contain verbatim turns. Deleting its
	// source must not replay them into the next main conversation.
	if h.From != "" && c.sessions.Available(ctx, h.MachineID, h.From) != nil {
		return handoff{Pick: h.Pick}, nil
	}
	return h.bounded(), nil
}

func (c *Chat) saveHandoff(ctx context.Context, h handoff) error {
	if st := c.core.Store(); st != nil {
		return st.PutSetting(ctx, handoffKey, h)
	}
	c.keptMu.Lock()
	defer c.keptMu.Unlock()
	c.kept = h
	return nil
}

// dropCarriedPick saves h without the pick a clear carried: it can't run, or the next one starts on the default.
func (c *Chat) dropCarriedPick(ctx context.Context, h handoff) {
	h.Pick = nil
	if err := c.saveHandoff(ctx, h); err != nil {
		c.core.Logf("assistant: drop the cleared main conversation's model pick: %v", err)
	}
}

// prepareHandoff reads what the next main conversation carries over from old: the summary and the recent messages,
// those of the background rounds left out while assistant.main_handoff_skips_background is on.
func (c *Chat) prepareHandoff(ctx context.Context, machine, old string) (handoff, error) {
	read, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var h handoff
	params := map[string]any{"session_id": old}
	if c.profiles.Profile(ctx).skipsBackground {
		// a node from before it ignores the flag and hands over every round, as before
		params["skip_background"] = true
	}
	err := c.core.Call(read, machine, assistantwire.DeviceAssistantHandoff, params, &h)
	h.From, h.MachineID = old, machine
	// The existing summary carries the snapshot through an empty start as well.
	// Bound the transcript separately so a full checkpoint cannot crowd it out.
	h = h.bounded()
	if state := c.work.RollingState(ctx, machine, old); state != "" {
		summary := segmentrotate.ClipSummaryUTF8Bytes(h.Summary, segmentrotate.SummaryMaxBytes-len(state)-2)
		h.Summary = strings.TrimSpace(state + "\n\n" + summary)
	}
	return h, err
}

// CarriedPick is the model pick a cleared main conversation left for the next one.
func (c *Chat) CarriedPick(ctx context.Context) (models.ModelPick, bool) {
	h, _ := c.readHandoff(ctx)
	if h.Pick == nil {
		return models.ModelPick{}, false
	}
	return *h.Pick, true
}

// FirstMessage is the text of a message to conversation sid: with what the old main conversation left before it when
// sid is the new main one that was started empty and this is the first message to it.
func (c *Chat) FirstMessage(ctx context.Context, sid, agent, text string) string {
	if sid == "" {
		return text
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	h, _ := c.readHandoff(ctx)
	if h.From == "" || h.For != sid {
		return text
	}
	if err := c.saveHandoff(ctx, handoff{}); err != nil {
		c.core.Logf("assistant: clear what the old main conversation left: %v", err)
		return text
	}
	return h.render(c.core.Location(ctx), text, agent)
}
