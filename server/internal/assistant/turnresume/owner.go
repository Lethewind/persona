package turnresume

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// RecordOwner vouches for one authenticated owner input. Ordinary conversations
// have historically had no logical row until a switch or clear; adopting them
// here is what makes the durable ledger reachable. Failures are coverage gaps,
// never reasons to block the owner's message.
func (c *Component) RecordOwner(ctx context.Context, machine, physicalSession, input, finalText string, params map[string]any) {
	c.recordTurn(ctx, machine, physicalSession, input, finalText, params, false)
}

// RecordSystem vouches for one manager-initiated turn (supervision, scheduled
// task, inbox auto-processing, or inter-conversation relay). It never cancels
// an unfinished foreground owner turn.
func (c *Component) RecordSystem(ctx context.Context, machine, physicalSession, input, finalText string, params map[string]any) {
	if input != "" && !transcript.IsSystemTurnID(input) {
		input = transcript.SystemTurnClientIDPrefix + input
	}
	c.recordTurn(ctx, machine, physicalSession, input, finalText, params, true)
}

// RecordManagerCall records any manager-initiated assistant send (supervision,
// scheduled task, inbox auto-processing, inter-conversation relay, or new
// conversation start) once the node has accepted it.
func (c *Component) RecordManagerCall(ctx context.Context, machine, method string, rawParams any, res json.RawMessage, taken bool) {
	if !taken || c.ledger() == nil {
		return
	}
	if method != assistantwire.DeviceAssistantSend && method != assistantwire.DeviceSessionSend && method != assistantwire.DeviceSessionSendOnce {
		return
	}
	p, ok := rawParams.(map[string]any)
	if !ok || isSkippedTurnParams(p) {
		return
	}
	text, _ := p["text"].(string)
	if strings.TrimSpace(text) == "" || isNonResumableCommand(text) {
		return
	}
	if in := prompts.ParseInjected(text); in != nil && in.State == "answer_again" {
		return
	}
	clientID, _ := p["client_msg_id"].(string)
	if transcript.IsAutoResumeContinuationID(clientID) {
		return
	}
	sessionID, _ := p["session_id"].(string)
	if sessionID == "" {
		if method != assistantwire.DeviceAssistantSend {
			return
		}
		var started struct {
			SessionID string `json:"session_id"`
			Existed   bool   `json:"existed"`
		}
		if json.Unmarshal(res, &started) != nil || started.SessionID == "" || started.Existed {
			return
		}
		origin, _ := p["origin"].(string)
		// Channel starts record their exact channel client_msg_id via AdoptChannelStart/AdoptFeishuStart.
		if origin == "channel" || origin == "meeting" {
			return
		}
		systemTurn := origin != "" && origin != "user" && origin != "lark_agent"
		turnID := clientID
		if turnID == "" {
			if relayID := prompts.RelayMessageID(text); relayID != "" {
				turnID = relayID
			} else if onceID, _ := p["once_id"].(string); onceID != "" {
				turnID = onceID
			} else {
				turnID = "first-start:" + started.SessionID
			}
		}
		if systemTurn && !transcript.IsSystemTurnID(turnID) {
			turnID = transcript.SystemTurnClientIDPrefix + turnID
		}
		go c.recordFirstTurn(context.WithoutCancel(context.Background()), machine, started.SessionID, turnID, text, cloneTurnConfigParams(p), systemTurn)
		return
	}
	// If this send was already recorded as an owner turn (for example, a channel
	// send that passed through SendParams before DeviceSessionSendOnce), keep the
	// owner row rather than adding a duplicate system row.
	if clientID != "" {
		if store, ok := c.host.Store().(turnExecutionExistence); ok {
			checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			exists, err := store.TurnExecutionExists(checkCtx, machine, sessionID, clientID)
			cancel()
			if err == nil && exists {
				return
			}
		}
	}
	turnID := systemTurnID(p, text)
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	c.RecordSystem(recordCtx, machine, sessionID, turnID, text, p)
}

func (c *Component) recordTurn(ctx context.Context, machine, physicalSession, input, finalText string, params map[string]any, system bool) {
	ledger := c.ledger()
	st := c.logicalStore()
	if ledger == nil || st == nil || input == "" || transcript.IsAutoResumeContinuationID(input) {
		return
	}
	if isNonResumableCommand(finalText) || isSkippedTurnParams(params) {
		return
	}
	conv, err := c.host.PhysicalLogicalConversation(ctx, machine, physicalSession)
	if err != nil {
		c.host.Logf("turn recovery %s: resolve logical conversation: %v", shortID(physicalSession), err)
		return
	}
	if conv == nil {
		row, known := c.host.HistorySession(ctx, machine, physicalSession)
		if !known {
			// The main chat's durable route can precede the node's fleet update for an empty start.
			main, machineRoute := c.host.MainRoute(ctx)
			if physicalSession == main && c.host.SameMachine(machine, machineRoute) {
				launcher := cmp.Or(turnParam(params, "launcher"), c.host.DefaultLauncher(ctx), "claude")
				agent := c.host.LauncherAgent(ctx, machine, launcher)
				if proto.AssistantEngineKind(agent) != "" {
					row, known = proto.Session{Assistant: true, Agent: agent, Launcher: launcher}, true
				}
			}
		}
		if !known || !c.host.IsAssistantRow(row) || row.Origin == "meeting" ||
			proto.AssistantExecutionIdentity(proto.SessionEngineAgent(row), row.SourceKind, row.SourceInstanceID, row.Launcher) == "" {
			return
		}
		conv, err = c.host.AdoptOrdinary(ctx, machine, physicalSession, row)
		if err != nil {
			c.host.Logf("turn recovery %s: adopt ordinary conversation: %v", shortID(physicalSession), err)
			return
		}
		c.host.LogicalChanged()
	}
	if conv == nil || conv.Deleted {
		return
	}
	c.captureConfig(ctx, conv, params)
	if fresh, readErr := st.LogicalConversation(ctx, conv.MachineID, conv.SessionID); readErr == nil && fresh != nil {
		conv = fresh
	}
	digest := sha256.Sum256([]byte(strings.TrimSpace(finalText)))
	if system {
		if err := ledger.RecordSystemTurnInput(ctx, conv.MachineID, conv.SessionID, input, conv.Epoch, digest[:], turnConfigFingerprint(conv)); err != nil {
			c.host.Logf("turn recovery %s: record system input: %v", shortID(physicalSession), err)
		}
		return
	}
	if err := ledger.RecordOwnerTurnInput(ctx, conv.MachineID, conv.SessionID, input, conv.Epoch, digest[:], turnConfigFingerprint(conv)); err != nil {
		c.host.Logf("turn recovery %s: record owner input: %v", shortID(physicalSession), err)
	}
}

func systemTurnID(params map[string]any, text string) string {
	if relayID := prompts.RelayMessageID(text); relayID != "" {
		return transcript.SystemTurnClientIDPrefix + relayID
	}
	if onceID := turnParam(params, "once_id"); onceID != "" {
		return transcript.SystemTurnClientIDPrefix + onceID
	}
	if clientID := turnParam(params, "client_msg_id"); clientID != "" {
		return transcript.SystemTurnClientIDPrefix + clientID
	}
	return transcript.SystemTurnClientIDPrefix + randomTurnToken()
}

func isSkippedTurnParams(params map[string]any) bool {
	if params == nil {
		return false
	}
	if keep, _ := params["cache_keepalive"].(bool); keep {
		return true
	}
	// A background supervision round (supervise_round) is recorded like any other
	// manager turn: its relay head is retired once the send is accepted, so a
	// kill mid-generation has no queue replay. The transcript assessment settles a
	// round that finished via a silent supervision_finish as answered, so quiet
	// rounds are never continued.
	if params["guest"] != nil {
		return true
	}
	if origin, _ := params["origin"].(string); origin == "meeting" {
		return true
	}
	if src, _ := params["message_source"].(*proto.MessageSource); src != nil && src.Kind == proto.SourceMeeting {
		return true
	}
	return false
}

func isNonResumableCommand(text string) bool {
	if _, end := compat.FindLeadingContextBlocks(text); end > 0 {
		text = text[end:]
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || !strings.HasPrefix(trimmed, "/") {
		return false
	}
	cmd := strings.Fields(trimmed)[0]
	switch strings.ToLower(cmd) {
	case "/compact", "/clear", "/exit", "/quit":
		return true
	default:
		return false
	}
}

func cloneTurnConfigParams(params map[string]any) map[string]any {
	if params == nil {
		return nil
	}
	out := make(map[string]any, 4)
	for _, key := range []string{"launcher", "model", "effort", "permission_mode"} {
		if v := turnParam(params, key); v != "" {
			out[key] = v
		}
	}
	return out
}

func turnParam(params map[string]any, key string) string {
	v, _ := params[key].(string)
	return v
}

func (c *Component) captureConfig(ctx context.Context, conv *db.LogicalConversation, params map[string]any) {
	configs := c.configStore()
	a, active := conv.Active()
	if configs == nil || !active {
		return
	}
	route := conv.Route(a.ID)
	pick := db.ConversationPick{
		Launcher: cmp.Or(turnParam(params, "launcher"), a.Launcher),
		Model:    cmp.Or(turnParam(params, "model"), a.Model),
		Effort:   cmp.Or(turnParam(params, "effort"), a.Effort),
		Runtime:  route.Runtime,
		Channel:  route.Channel,
	}
	if pick.Launcher != a.Launcher || pick.Model != a.Model || pick.Effort != a.Effort {
		if err := configs.SetConversationPick(ctx, conv.MachineID, conv.SessionID, conv.Epoch, pick); err != nil {
			c.host.Logf("turn recovery %s: save execution pick: %v", shortID(conv.SessionID), err)
			return
		}
	}
	if mode := turnParam(params, "permission_mode"); mode != "" && mode != a.PermissionMode {
		if err := configs.SetConversationSegmentModes(ctx, conv.MachineID, conv.SessionID, conv.Epoch, a.ID, nil, nil, &mode); err != nil {
			c.host.Logf("turn recovery %s: save permission mode: %v", shortID(conv.SessionID), err)
		}
	}
}
