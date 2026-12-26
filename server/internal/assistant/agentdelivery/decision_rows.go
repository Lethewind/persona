package agentdelivery

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/matter/gate"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	maxDecisionRows  = 60
	maxDecisionBytes = 32 * 1024
)

// DecisionHistory contains only effective decisions. A failed read is distinct from an empty history.
type DecisionHistory struct {
	rows       []db.TodoDecisionRow
	readFailed bool
}

// ReadDecisionHistory keeps successful reads even when one of the continuation ancestors is unavailable.
func ReadDecisionHistory(ctx context.Context, ids []string,
	list func(context.Context, string, bool) ([]db.TodoDecisionRow, error), logf func(string, ...any),
) DecisionHistory {
	var h DecisionHistory
	for _, id := range ids {
		rows, err := list(ctx, id, false)
		if err != nil {
			logf("decisions: todo %s: %v", id, err)
			h.readFailed = true
			continue
		}
		h.rows = append(h.rows, rows...)
	}
	slices.SortFunc(h.rows, func(a, b db.TodoDecisionRow) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return h
}

func (h DecisionHistory) Empty() bool { return len(h.rows) == 0 && !h.readFailed }

// Render chooses newest first within each source group, then restores chronological order for display.
func (h DecisionHistory) Render(language, title string, view func(db.TodoDecisionRow) prompts.TodoDecision) string {
	var users, others []int
	for i, row := range slices.Backward(h.rows) {
		if gate.OwnerSource(row.Source) {
			users = append(users, i)
		} else {
			others = append(others, i)
		}
	}
	order := append(users, others...)
	render := func(indices []int) string {
		d := prompts.TodoDecisions{Language: language, Title: title, Decisions: make([]prompts.TodoDecision, 0, len(indices))}
		omittedUsers := len(users)
		for _, i := range slices.Sorted(slices.Values(indices)) {
			r := h.rows[i]
			if gate.OwnerSource(r.Source) {
				omittedUsers--
			}
			item := view(r)
			item.N = len(d.Decisions) + 1
			d.Decisions = append(d.Decisions, item)
		}
		return decisionNotice(prompts.RenderTodoDecisions(d), language, len(order)-len(indices), omittedUsers, h.readFailed)
	}

	// Most histories need one render. Charge the actual escaped text, labels, and notices to the byte limit.
	n := min(len(order), maxDecisionRows)
	if full := render(order[:n]); len(full) <= maxDecisionBytes {
		return full
	}
	// A large row can leave space for smaller decisions. Never split a row or drop the warning.
	kept := make([]int, 0, n)
	result := render(nil)
	for _, i := range order {
		if len(kept) == maxDecisionRows {
			break
		}
		r := h.rows[i]
		if len(result)+len(r.Question)+len(r.Choice)+len(r.Reason) > maxDecisionBytes {
			continue
		}
		candidate := append(kept, i)
		if trial := render(candidate); len(trial) <= maxDecisionBytes {
			kept = candidate
			result = trial
		}
	}
	return result
}

// Keep status separate from the numbered decisions and from the user's message, even if every read failed.
func decisionNotice(block, language string, omitted, users int, failed bool) string {
	if omitted == 0 && !failed {
		return block
	}
	title := "Decision history"
	counts := "Decisions omitted: %d (user decisions: %d). User decisions were prioritized."
	warning := "Could not read decision history. Please verify prior decisions."
	switch language {
	case "":
		// i18n-ignore: model context in the language of todo/decisions.
		title, warning = "决定记录", "历史决定读取失败，请核实。"
		counts = "另有 %d 条决定未列出，其中用户决定 %d 条。已优先保留用户决定。" // i18n-ignore: model context
	case i18n.Ja.Name():
		// i18n-ignore: model context in the language of todo/decisions.
		title, warning = "決定履歴", "決定履歴を読み込めませんでした。過去の決定を確認してください。"
		counts = "ユーザーの決定を優先し、%d 件を省略しました（うちユーザーの決定は %d 件）。" // i18n-ignore: model context
	}
	var lines []string
	if omitted > 0 {
		lines = append(lines, fmt.Sprintf(counts, omitted, users))
	}
	if failed {
		lines = append(lines, warning)
	}
	if block != "" {
		block += "\n\n"
	}
	return block + fmt.Sprintf("<persona-context kind=\"context\" title=\"%s\" url=\"\">\n%s\n</persona-context>", title, strings.Join(lines, "\n"))
}

// OwnerCannotStats sums the events of kind (the owner could not answer) by the supervisor conversation that asked, then by answer.
func OwnerCannotStats(events []db.WorkEvent, kind string) map[string]map[string]int {
	out := map[string]map[string]int{}
	for _, e := range events {
		if e.Kind != kind {
			continue
		}
		sup, _ := e.Detail["supervisor"].(string)
		resp, _ := e.Detail["response"].(string)
		if out[sup] == nil {
			out[sup] = map[string]int{}
		}
		out[sup][resp]++
	}
	return out
}
