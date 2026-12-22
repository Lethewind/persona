package livesnapshot

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Plan is c's own task list as the snapshot tells it, nil when it keeps none (docs/integrations/agent-goal.md "Plan").
func Plan(c proto.Session) *prompts.SnapshotAgentPlan {
	p := c.Plan
	if p == nil || p.Total == 0 {
		return nil
	}
	return &prompts.SnapshotAgentPlan{Done: p.Done, Total: p.Total, Current: textfmt.Clip(textfmt.OneLine(p.Current), 60)}
}

// Lead is the agent a task in state st is shown with: the latest of those that put it in that state (the one
// waiting for the user, cut off, finished unseen, working), so its session id and words are the ones the state is
// about (#4192); the latest of all when none does (a task that stopped, or is done).
func Lead(st string, agents []proto.Session) proto.Session {
	var lead, latest proto.Session
	for _, c := range agents {
		if latest.SessionID == "" || c.UpdatedAt.After(latest.UpdatedAt) {
			latest = c
		}
		var makes bool
		switch st {
		case "needs_you":
			makes = c.State == proto.StateNeedsYou || c.PendingInteractions > 0
		case "interrupted":
			makes = c.TurnError != "" && !usagelimit.Waiting(c, time.Now())
		case "usage_limit":
			makes = usagelimit.Waiting(c, time.Now())
		case "unread":
			makes = c.State == proto.StateUnread
		case "working":
			makes = c.State == proto.StateWorking && !AgentWaits(c)
		case "waiting":
			makes = AgentWaits(c)
		}
		if makes && (lead.SessionID == "" || c.UpdatedAt.After(lead.UpdatedAt)) {
			lead = c
		}
	}
	if lead.SessionID != "" {
		return lead
	}
	return latest
}

// AgentWaits: c's turn ended and the hub or its own background work brings it back, so its task waits rather than
// stopped (#3274): only background commands, subagents, Monitors or workflows still run and will report back
// (BackgroundWorking), or the hub waits out another agent, a deploy / CI / a time, or a moment's model failure for it
// and wakes it (Work blocked on anything but the user).
func AgentWaits(c proto.Session) bool {
	if c.State == proto.StateWorking {
		return c.BackgroundWorking
	}
	w := c.Work
	return c.State != proto.StateNeedsYou && c.State != proto.StateUnread && w != nil && w.Phase == proto.WorkBlocked &&
		(w.On == proto.WaitAgent || w.On == proto.WaitExternal || w.On == proto.WaitTransient)
}

// AgentState reports the state of an open task from its Agents.
func AgentState(agents []proto.Session, now time.Time) string {
	has := map[string]bool{}
	interrupted, limited, working, waiting := false, false, false, false
	for _, c := range agents {
		has[c.State] = true
		if AgentWaits(c) {
			waiting = true
		} else if c.State == proto.StateWorking {
			working = true
		}
		if usagelimit.Waiting(c, now) {
			limited = true
		} else {
			interrupted = interrupted || c.TurnError != ""
		}
	}
	switch {
	case has[proto.StateNeedsYou]:
		return "needs_you"
	case interrupted: // stopped on a model API error: not done, waiting for "Continue" (#1516)
		return "interrupted"
	case limited:
		return "usage_limit"
	case has[proto.StateUnread]:
		return "unread"
	case working:
		return "working"
	case waiting:
		return "waiting"
	case len(agents) > 0:
		return "followup"
	}
	return "not_started"
}

func TaskStateLabel(st string) string {
	// i18n-ignore: the model reads these snapshot labels
	return map[string]string{"done": "已完成", "auto_done": "已完成（hub 判断做完了，自动关的）", "failed": "没开起来", "needs_you": "等用户",
		"owner_wait": "等你处理", "awaiting_review": "已交付·待看", string(assistantwire.TodoListSectionCanWait): "可稍后处理", // i18n-ignore: the model reads these snapshot labels
		"interrupted": "模型服务出错，中断了（没做完，等用户让它继续）", "unread": "已交付·待看", "working": "在做",
		"followup": "停着", "not_started": "还没开始", "timed_out": "Timed out; Continue resumes the retained session", // i18n-ignore: the model reads these snapshot labels
		// "cancelled" shares the ignored final line: every label here is model-read prompt text, and this keeps the
		// hardcoded-Chinese baseline count unchanged instead of raising it.
		// i18n-ignore: the model reads it; "stopped" is "interrupted" when Persona's Stop did it (snapshotTask)
		"stopped":      "随对话一起被停下了（没做完：用户停了交出它的对话，它还没有任何输出；等用户让它继续）",
		"pr_conflicts": "PR 有冲突", "pr_changes_requested": "PR 待修改", "pr_checks_failed": "PR 检查失败", // i18n-ignore: the model reads these snapshot labels
		"pr_in_review": "PR 评审中", "pr_checks_pending": "PR 检查中", "pr_waiting_merge": "等合入", // i18n-ignore: the model reads these snapshot labels
		"parked": "已搁置", "tracking": "跟进中", "seen_open": "做完一轮，用户看过了，还没关（等用户确认完成后勾掉）", // i18n-ignore: the model reads these snapshot labels
		"cancelled": "已取消", "starting": "启动中", "waiting": "在等（后台命令、子 Agent 或外部条件，hub 会叫醒它，不用管）", "usage_limit": "订阅的用量额度用完了，等额度重置（没做完；重置前发「继续」也会被拒）"}[st] // i18n-ignore: the model reads it
}
