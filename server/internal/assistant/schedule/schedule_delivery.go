package schedule

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// TaskDelivery sends a scheduled result to a group instead of the owner's DM.
// Without a thread ID each run starts a new card in the group.
type TaskDelivery = assistantwire.TaskDelivery

func cloneTaskDelivery(d *TaskDelivery) *TaskDelivery {
	if d == nil {
		return nil
	}
	cp := *d
	return &cp
}

func validDeliveryToken(s string) bool {
	return s != "" && len(s) <= 100 && !strings.ContainsFunc(s, unicode.IsSpace)
}

// cleanTaskDelivery validates and normalizes an optional delivery anchor.
// A nil or all-empty anchor clears delivery. A chat ID selects the group and a thread ID selects a topic in it.
func cleanTaskDelivery(d *TaskDelivery) (*TaskDelivery, error) {
	if d == nil {
		return nil, nil
	}
	ch := strings.ToLower(strings.TrimSpace(d.Channel))
	chat := strings.TrimSpace(string(d.ChatID))
	thread := strings.TrimSpace(string(d.ThreadID))
	if ch == "" && chat == "" && thread == "" {
		return nil, nil
	}
	if ch != channel.Feishu || !validDeliveryToken(chat) || thread != "" && !validDeliveryToken(thread) {
		return nil, i18n.Err("assistant-schedule.bad_delivery")
	}
	return &TaskDelivery{
		Channel:  ch,
		ChatID:   assistantwire.FeishuChatID(chat),
		ThreadID: assistantwire.FeishuThreadID(thread),
	}, nil
}

// deliveryRaw parses an optional delivery JSON field (from HTTP bodies or scheduling tools).
// Missing leaves it untouched (has=false); null or {} clears it (has=true, d=nil).
func deliveryRaw(raw json.RawMessage) (d *TaskDelivery, has bool, err error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false, nil
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, true, nil
	}
	var in TaskDelivery
	if err := json.Unmarshal(trimmed, &in); err != nil {
		return nil, true, i18n.Err("assistant-schedule.bad_delivery")
	}
	cleaned, err := cleanTaskDelivery(&in)
	return cleaned, true, err
}

func deliveryIn(raw map[string]json.RawMessage) (d *TaskDelivery, has bool, err error) {
	v, ok := raw["delivery"]
	if !ok {
		return nil, false, nil
	}
	return deliveryRaw(v)
}

// IsFeishuDelivery reports whether the task has an explicit Feishu destination, with or without a thread.
func IsFeishuDelivery(d *TaskDelivery) bool {
	return d != nil && d.Channel == channel.Feishu && d.ChatID != ""
}

// DeliveryTurnFilter keeps app replies and merged owner input in the execution chat.
// A scheduled run on an older node can have a plain opening prompt without source metadata.
func DeliveryTurnFilter(d *TaskDelivery) func([]proto.Item) bool {
	if !IsFeishuDelivery(d) || d.ThreadID != "" {
		return nil
	}
	return func(items []proto.Item) bool {
		if scheduledrun.HasNonRunUserInput(items, schedulewatch.IsToolResultMedia) || items[0].SupervisionUser {
			return false
		}
		src := prompts.ItemSource(items[0])
		return src == nil || !src.OwnerQuoted && (src.Kind == proto.SourcePatrol || src.Kind == proto.SourceFollowup)
	}
}

// TaskDeliveryForConversation looks up the scheduled task that owns or just ran in machine/session,
// returning its display label and optional group delivery.
// Only delivery to an existing topic can match a source conversation. A group card belongs to a run.
//
// The owner's main conversation never receives a group destination: an anchor on a task sourced
// from the main chat must not reroute the main DM/Sync mirror (feishuMirror) or the briefing fallback
// (briefDeliveryPort.SendFallback) into a group, nor bind a topic to the main session.
// Enforcing this at the lookup source protects every caller. mayBeMainNow only reads host settings and
// takes no schedule lock, so it runs before LockedSchedule (#25018, follow-up to #17139).
func (c *Component) TaskDeliveryForConversation(ctx context.Context, machine, session string) (string, *TaskDelivery) {
	if session == "" {
		return "", nil
	}
	if c.mayBeMainNow(ctx)(session) {
		return "", nil
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return "", nil
	}
	defer sc.Mu.Unlock()
	for _, t := range sc.Tasks {
		if t.RunSessionID == session && t.RunMachineID == machine {
			return t.Label(), cloneTaskDelivery(t.Delivery)
		}
	}
	for _, t := range sc.Tasks {
		if !IsFeishuDelivery(t.Delivery) {
			continue
		}
		if t.Delivery.ThreadID != "" && t.SessionID == session && (t.MachineID == "" || t.MachineID == machine) {
			return t.Label(), cloneTaskDelivery(t.Delivery)
		}
		if t.LastSessionID == session {
			return t.Label(), cloneTaskDelivery(t.Delivery)
		}
	}
	return "", nil
}
