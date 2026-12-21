package visualevidence

import (
	"encoding/json"
	"fmt"
	"strings"
)

// RedirectAskUser reports whether an explicit, reviewable task link makes this an acceptance or
// task-output inspection decision. taskHasDecisionEvidence says the linked task already carries
// structured screenshots; contextView is the current ask's validated read-only view. The caller
// has already established review permission. Unlinked and internal questions never reach it.
// It deliberately does not block credentials, spending, priority choices or irreversible/outward
// decisions that do not ask the owner to verify task output.
func RedirectAskUser(todoID, whyOwner, decisionScope, questionText string, contextView []byte,
	taskHasDecisionEvidence bool) bool {
	if strings.TrimSpace(todoID) == "" || decisionScope == "internal" {
		return false
	}
	if whyOwner == "acceptance" {
		return true
	}
	if asksForOutputInspection(questionText) {
		return true
	}
	return (taskHasDecisionEvidence || contextViewHasImage(contextView)) && asksForDeliveryDecision(questionText)
}

func asksForOutputInspection(text string) bool {
	text = strings.ToLower(strings.Join(strings.Fields(text), " "))
	if text == "" {
		return false
	}
	phrases := []string{
		"inspect the", "inspect this", "inspect task", "look at the screenshot", "look at this screenshot",
		"review the screenshot", "check the screenshot", "verify the screenshot", "screenshot review",
		"visual verification", "verify the ui", "verify the visual", "review the ui", "check the ui",
		"does it look", "ready for acceptance", "accept the task", "verify the task", "task acceptance",
		"验收", "确认截图", "查看截图", "看一下截图", "检查截图", "视觉验收", "界面验收", "验收任务", "确认效果", // i18n-ignore: matches owner input
		"スクリーンショット", "見た目を確認", "画面を確認", "UIを確認", "受け入れ確認", "タスクを検証", // i18n-ignore: matches owner input
	}
	for _, p := range phrases {
		if strings.Contains(text, p) {
			return true
		}
	}
	return false
}

func asksForDeliveryDecision(text string) bool {
	text = strings.ToLower(text)
	for _, p := range []string{
		"ready to ship", "ready for release", "ready to release", "ship it", "release it", "approve delivery",
		"可以上线", "是否上线", "发布吗", "交付验收", "リリースして", "出荷して", // i18n-ignore: matches owner input
	} {
		if strings.Contains(text, p) {
			return true
		}
	}
	return false
}

// contextViewHasImage scans the already validated read-only view. A generic walk avoids
// coupling this policy package to generated client component types.
func contextViewHasImage(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return false
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			if typ, _ := x["type"].(string); typ == "image" {
				return true
			}
			for _, child := range x {
				if walk(child) {
					return true
				}
			}
		case []any:
			for _, child := range x {
				if walk(child) {
					return true
				}
			}
		}
		return false
	}
	return walk(value)
}

// Raw ask parsing below is unexported; the root only passes the original JSON and receives a
// ready error skeleton, so no new exported record enters the library's domain API.
type rawAskQuestion struct {
	Question  string `json:"question"`
	Body      string `json:"body"`
	Recommend string `json:"recommend"`
	Options   []struct {
		Label string `json:"label"`
	} `json:"options"`
}

type rawAskArgs struct {
	TodoID        string           `json:"todo_id"`
	WhyOwner      string           `json:"why_owner"`
	DecisionScope string           `json:"decision_scope"`
	ContextView   json.RawMessage  `json:"context_view"`
	PriorDecision string           `json:"prior_decision"`
	NewContext    string           `json:"new_context"`
	Questions     []rawAskQuestion `json:"questions"`
}

func parseRawAsk(raw []byte) (rawAskArgs, bool) {
	var a rawAskArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return a, false
	}
	return a, true
}

// AskUserTodoID extracts the optional task link without making the caller parse the ask schema
// twice in the root package. Invalid JSON was already rejected by the main argument parser.
func AskUserTodoID(raw []byte) string {
	a, _ := parseRawAsk(raw)
	return strings.TrimSpace(a.TodoID)
}

// AskUserRedirect returns a task_review replacement when this parsed ask is a linked acceptance
// or task-output inspection decision, and "" for every ordinary/unrelated question.
func AskUserRedirect(raw []byte, taskHasDecisionEvidence bool) string {
	a, ok := parseRawAsk(raw)
	if !ok {
		return ""
	}
	var text strings.Builder
	var options []string
	headline, recommend := "", ""
	for i, q := range a.Questions {
		text.WriteString(q.Question)
		text.WriteByte('\n')
		text.WriteString(q.Body)
		text.WriteByte('\n')
		if i == 0 {
			headline, recommend = q.Question, q.Recommend
			for _, o := range q.Options {
				options = append(options, o.Label)
			}
		}
	}
	scope := a.DecisionScope
	if scope == "internal" && strings.TrimSpace(a.WhyOwner) != "" {
		scope = "owner"
	}
	if !RedirectAskUser(strings.TrimSpace(a.TodoID), a.WhyOwner, scope, text.String(), a.ContextView, taskHasDecisionEvidence) {
		return ""
	}
	return TaskReviewSkeleton(a.TodoID, headline, recommend, a.PriorDecision, a.NewContext, options)
}

// TaskReviewSkeleton returns an actionable, English task_review replacement. Values copied
// from the rejected question are JSON-escaped; placeholders mark fields the caller must finish,
// including the decision brief task_review(needs_user) requires (prior_decision, new_context).
// The visual_evidence entry shows the supported shape without inventing a readable path.
func TaskReviewSkeleton(todoID, headline, recommend, priorDecision, newContext string, options []string) string {
	todoID, headline, recommend = strings.TrimSpace(todoID), strings.TrimSpace(headline), strings.TrimSpace(recommend)
	priorDecision, newContext = strings.TrimSpace(priorDecision), strings.TrimSpace(newContext)
	if headline == "" {
		headline = "<one sentence: what the owner should verify or decide>"
	}
	if recommend == "" {
		recommend = "<recommended option label>"
	}
	if priorDecision == "" {
		priorDecision = "<the owner's earlier decision on this and its date, or none>"
	}
	if newContext == "" {
		newContext = "<what changed since, or why that decision does not cover this>"
	}
	type option struct {
		Label   string `json:"label"`
		LeadsTo string `json:"leads_to"`
	}
	opts := make([]option, 0, max(2, len(options)))
	for _, label := range options {
		label = strings.TrimSpace(label)
		if label != "" {
			opts = append(opts, option{Label: label, LeadsTo: "<what choosing this leads to>"})
		}
	}
	for len(opts) < 2 {
		opts = append(opts, option{Label: fmt.Sprintf("<option %d>", len(opts)+1), LeadsTo: "<what choosing this leads to>"})
	}
	if len(opts) > 4 {
		opts = opts[:4]
	}
	payload := map[string]any{
		"todo_id":         todoID,
		"verdict":         "needs_user",
		"why_owner":       "acceptance",
		"headline":        headline,
		"reason":          headline,
		"recommend":       recommend,
		"prior_decision":  priorDecision,
		"new_context":     newContext,
		"options":         opts,
		"cost_of_waiting": "<one sentence: what remains blocked while the owner decides>",
		"visual_evidence": map[string]any{"screenshots": []map[string]string{{
			"label": "<what the owner should inspect>",
			"path":  "<absolute image path inside the task agent bound Cwd, or use img_key/preview_url instead>",
		}}},
	}
	raw, _ := json.MarshalIndent(payload, "", "  ")
	return fmt.Sprintf("ask_user was not sent and nothing was persisted or published. This linked task acceptance/verification decision belongs in task_review(verdict=needs_user), which keeps the task criteria, previous decision and visual evidence together. Adapt this call and replace every <...> placeholder (add machine_id for a remote task agent; path may instead be replaced by img_key or preview_url):\n%s", raw)
}
