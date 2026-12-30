package schedule

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	scheduleActionCreate  = "create"
	scheduleActionEdit    = "edit"
	scheduleActionPromote = "promote"
)

// OwnerRecurringEditActionRe matches explicit modification or re-enable
// verbs in the current turn (used by external watch resume verification).
var OwnerRecurringEditActionRe = lazyre.New(`(?i)` + strings.Join([]string{
	`改(?:成|为|到|一下|下|掉|写|动|改)?|修改|调整|调(?:到|成|为|早|晚)|换(?:成|到|为)|更新|变更|重设|重新(?:设置|配置|开启|打开|启用)|设(?:成|为)|开启|打开|启用|恢复|重开|重启|加上|加入|添加|增加|补充|删掉|去掉|移除|清除|取消|切换|推迟|提前|延长|缩短|每次都?推|只在.{0,8}推`, // i18n-ignore: matches owner's Chinese edit verb
	`\b(?:change|changes|changing|update|updates|updating|edit|edits|editing|modify|modifies|modifying|adjust|adjusts|adjusting|switch|switches|switching|move|moves|moving|shift|reschedule|reschedules|rescheduling|reconfigure|configure|enable|re-enable|reenable|resume|resumes|resuming|restart|turn\s+on|add|include|append|remove|clear|drop|extend|shorten|make\s+it|keep\s+it)\b`,
	`\bset\b.*\bto\b`,
	`変更|修正|更新|調整|切り替え|切替|設定|再開|有効|オン|追加|削除|解除|変えて|直して|戻して|動かして`, // i18n-ignore: matches owner's Japanese edit verb
}, `|`))

// IsUnattended reports whether (machine, session) is currently executing in an
// unattended, non-owner, or unverifiable context (scheduled round, external watch wake,
// handover, inbox, page routine, guest conversation, or non-interactive/unknown turn).
func (c *Component) IsUnattended(ctx context.Context, machine, session string) bool {
	return c.recurringCallUnattended(ctx, machine, session) || c.TurnProvenance(ctx, machine, session) != TurnInteractive
}

// LiveUnattended reports whether (machine, session) has live unattended activity
// under way right now (scheduled round, clean round, external watch wake, handover,
// inbox, page routine, or guest conversation) without reading the transcript.
// Callers that read the transcript themselves call this before and after their read.
func (c *Component) LiveUnattended(ctx context.Context, machine, session string) bool {
	return c.recurringCallUnattended(ctx, machine, session)
}

// recurringCallUnattended checks live activity only. verifiedOwnerTurn calls
// it before and after its own transcript read and checks scheduledTurn on that read.
func (c *Component) recurringCallUnattended(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" {
		return true
	}
	if c.roundUnderWay(machine, session) || c.CleanRoundSession(session) {
		return true
	}
	if _, waking := c.host.ActiveExternalWatchWake(machine, session, time.Now()); waking {
		return true
	}
	if c.host.HandedOver(session) {
		return true
	}
	if c.host.IsInboxAgent(session) || c.host.IsInboxModelCall(ctx, machine, session, "") {
		return true
	}
	if c.pages != nil && c.pages.IsSession(ctx, session) {
		return true
	}
	if c.host.IsGuest(ctx, machine, session) {
		return true
	}
	return false
}

// VerifiedOwnerTurnTexts is the words of the latest turn of (machine, session)
// when verifiedOwnerTurn vouches for that turn and it has words; false for a
// turn of pictures alone, which no word in it can authorize.
func (c *Component) VerifiedOwnerTurnTexts(ctx context.Context, machine, session string) ([]string, bool) {
	texts, ok := c.verifiedOwnerTurn(ctx, machine, session)
	return texts, ok && len(texts) > 0
}

// VerifiedOwnerTurn says whether verifiedOwnerTurn vouches for the latest turn
// of (machine, session), with words or without (a later message's pictures
// alone; never a new conversation's first message with a picture): the same walk
// as VerifiedOwnerTurnTexts, for a caller that asks who sent the turn, not what
// it says (home_terminal_read's OwnerSentTurn).
func (c *Component) VerifiedOwnerTurn(ctx context.Context, machine, session string, opening ...*proto.Item) bool {
	_, ok := c.verifiedOwnerTurn(ctx, machine, session, opening...)
	return ok
}

// verifiedOwnerTurn reads the latest turn of (machine, session) and returns
// its hub-vouched owner message texts, ok only when:
//  1. the conversation is user-opened (OriginUser, originByStart, no extension);
//  2. no unattended activity (scheduled round, handover, inbox, page routine,
//     guest) is active before OR after the transcript RPC;
//  3. every non-tool-result user item in the current turn is a hub-vouched owner
//     message (a picture too) with no scheduled/supervision/relay/injected/task/
//     wake provenance.
//
// A vouched turn may have no words (a picture alone, a context block alone):
// texts is then empty and ok true. A new conversation's first message is the
// exception: the node gives its line no client_msg_id, so only its words are
// vouched (HumanSentFirst, Start's record of them) and a picture on that line,
// with words or alone, is vouched by nothing: the turn is refused.
func (c *Component) verifiedOwnerTurn(ctx context.Context, machine, session string, opening ...*proto.Item) ([]string, bool) {
	if c.recurringCallUnattended(ctx, machine, session) {
		return nil, false
	}
	if !c.host.UserOpened(ctx, session) {
		return nil, false
	}
	var res proto.TurnOriginPage
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.host.Call(cctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": session, "turns": 1, "lazy_images": true}, &res); err != nil {
		return nil, false
	}
	if res.Partial || res.Fallback || len(res.Items) == 0 {
		return nil, false
	}
	turnItems := res.Items
	if res.TurnOrigin != nil {
		if !res.TurnOrigin.Complete || res.TurnOrigin.Opening == nil || len(res.TurnOrigin.UserItems) == 0 {
			return nil, false
		}
		turnItems = res.TurnOrigin.UserItems
		// The opening item must be the same input the hub will verify below.
		opening, first := res.TurnOrigin.Opening, turnItems[0]
		if opening.ID != first.ID || opening.ClientMsgID != first.ClientMsgID ||
			opening.Kind != first.Kind || opening.Text != first.Text {
			return nil, false
		}
	} else if len(res.Items) >= sharedelegation.HandoffTurnMost {
		return nil, false
	}
	if prov, _ := turnPageProvenance(res); prov != TurnInteractive || scheduledTurn(turnItems) {
		return nil, false
	}
	if first := turnItems[0]; first.Role != "user" || (first.Kind != proto.KindText && first.Kind != proto.KindImage) || first.Queued {
		return nil, false
	}
	var texts []string
	for idx, it := range turnItems {
		if it.Wake {
			return nil, false
		}
		if it.Role != "user" || it.Kind == proto.KindToolResult {
			continue
		}
		if it.Source != nil || it.Injected != nil || it.From != "" || it.Task != nil || it.Wake || prompts.ItemSource(it) != nil {
			return nil, false
		}
		if it.ToolUseID != "" || cardpolicy.IsHubDispatchedClientMsgID(it.ClientMsgID) || strings.HasPrefix(it.ClientMsgID, "ci-") {
			return nil, false
		}
		line := sharedelegation.HandoffLine(it.ID)
		if it.Kind == proto.KindImage {
			if !c.host.HumanSentHas(session, it.ClientMsgID, "", true, line) {
				return nil, false
			}
			continue
		}
		if it.Kind != proto.KindText {
			return nil, false
		}
		if it.ClientMsgID != "" {
			if !c.host.HumanSentHas(session, it.ClientMsgID, it.Text, false, line) {
				return nil, false
			}
		} else if idx != 0 || !c.host.HumanSentFirst(session, it.Text, line) {
			return nil, false
		}
		if cleaned := strings.TrimSpace(sharedelegation.WithoutContext(it.Text)); cleaned != "" {
			texts = append(texts, cleaned)
		}
	}
	// Recheck live unattended activity after the RPC in case a scheduled round
	// or handover began while the transcript still showed an earlier owner turn.
	if c.recurringCallUnattended(ctx, machine, session) {
		return nil, false
	}
	if len(opening) > 0 {
		*opening[0] = turnItems[0]
	}
	return texts, true
}

// taskDefinitionSnapshot captures every user-configurable definition field of a
// Task so no-op detection and stale-edit checks ignore runtime-only timestamps
// (LastRun, LastStatus, etc.) while catching any real schedule/prompt change.
type taskDefinitionSnapshot struct {
	Tags               []string                   `json:"tags,omitempty"`
	Title              string                     `json:"title,omitempty"`
	Mode               string                     `json:"mode,omitempty"`
	Script             *proto.ScheduledScriptSpec `json:"script,omitempty"`
	Prompt             string                     `json:"prompt,omitempty"`
	Repeat             string                     `json:"repeat,omitempty"`
	Time               string                     `json:"time,omitempty"`
	Weekdays           []int                      `json:"weekdays,omitempty"`
	Cron               string                     `json:"cron,omitempty"`
	EveryMinutes       int                        `json:"every_minutes,omitempty"`
	At                 time.Time                  `json:"at,omitzero"`
	Enabled            bool                       `json:"enabled"`
	Report             bool                       `json:"report,omitempty"`
	Push               string                     `json:"push,omitempty"`
	Inbox              string                     `json:"inbox,omitempty"`
	Until              time.Time                  `json:"until,omitzero"`
	CatchUpMinutes     int                        `json:"catch_up_window_minutes,omitempty"`
	RunIf              *RoutineCheck              `json:"run_if,omitempty"`
	FreshEachRun       bool                       `json:"fresh_each_run,omitempty"`
	TodoID             string                     `json:"todo_id,omitempty"`
	StallPolicy        string                     `json:"stall_policy,omitempty"`
	PageID             string                     `json:"page_id,omitempty"`
	Tier               string                     `json:"tier,omitempty"`
	Delivery           *TaskDelivery              `json:"delivery,omitempty"`
	SessionID          string                     `json:"session_id,omitempty"`
	PromptSelections   bool                       `json:"prompt_selections,omitempty"`
	ExecutionMachineID string                     `json:"execution_machine_id,omitempty"`
	Cwd                string                     `json:"cwd,omitempty"`
	Launcher           string                     `json:"launcher,omitempty"`
	Model              string                     `json:"model,omitempty"`
	PermissionMode     string                     `json:"permission_mode,omitempty"`
	Effort             string                     `json:"effort,omitempty"`
	Space              string                     `json:"space,omitempty"`
	Facts              bool                       `json:"facts,omitempty"`
	WakeOn             *TaskWakeOn                `json:"wake_on,omitempty"`
	Visitor            bool                       `json:"visitor,omitempty"`
}

func canonicalTaskDefinition(t Task) []byte {
	at := t.At
	if t.Repeat != RepeatOnce {
		// Repeating tasks recompute At on runs and rearm; ignore next-run drift
		// so only real schedule/definition changes mark a task changed or stale.
		at = time.Time{}
	}
	raw, _ := json.Marshal(taskDefinitionSnapshot{
		Tags:               t.Tags,
		Title:              t.Title,
		Mode:               t.Mode,
		Script:             t.Script,
		Prompt:             t.Prompt,
		Repeat:             t.Repeat,
		Time:               t.Time,
		Weekdays:           t.Weekdays,
		Cron:               t.Cron,
		EveryMinutes:       t.EveryMinutes,
		At:                 at.UTC(),
		Enabled:            t.Enabled,
		Report:             t.Report,
		Push:               t.Push,
		Inbox:              t.Inbox,
		Until:              t.Until.UTC(),
		CatchUpMinutes:     t.CatchUpMinutes,
		RunIf:              t.RunIf,
		FreshEachRun:       t.FreshEachRun,
		TodoID:             t.TodoID,
		StallPolicy:        t.StallPolicy,
		PageID:             t.PageID,
		Tier:               t.Tier,
		Delivery:           t.Delivery,
		SessionID:          t.SessionID,
		PromptSelections:   t.PromptSelections,
		ExecutionMachineID: t.ExecutionMachineID,
		Cwd:                t.Cwd,
		Launcher:           t.Launcher,
		Model:              t.Model,
		PermissionMode:     t.PermissionMode,
		Effort:             t.Effort,
		Space:              t.Space,
		Facts:              t.Facts,
		WakeOn:             t.WakeOn,
		Visitor:            t.Visitor,
	})
	return raw
}

func sameTaskDefinition(a, b Task) bool {
	return bytes.Equal(canonicalTaskDefinition(a), canonicalTaskDefinition(b))
}
