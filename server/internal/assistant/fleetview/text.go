package fleetview

import (
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The node writes a session's activity, a background command's stand-in and a queued message's sender in Chinese
// (internal/transcript): it does not know the user's language. The session lists the apps get have them in the user's
// language (docs/protocol/i18n.md); zh-Hans, and anything not recognized (an older or newer node's wording), go out as the node
// wrote them. The transcripts' own lines the hub rewrites for each app (hub/transcripttext/text.go).

const transcriptNS = "hub-transcript_text."

func tt(l i18n.Lang, key string, args ...i18n.Args) string {
	return i18n.T(l, transcriptNS+key, args...)
}

// fromName is the sender's name in l when it is the node's stand-in for a sender without one.
func fromName(l i18n.Lang, from string) string {
	switch from {
	case transcript.FromSession:
		return tt(l, "from_session")
	case "队友":
		return tt(l, "from_teammate")
	}
	return from
}

// ---- a session's activity, background tasks and queue ----

// activityLen is transcript's: an activity is one short line on a task card.
const activityLen = 40

// activityText is transcript.Activity's line in l; one it does not know stays as it is.
func activityText(l i18n.Lang, s string) string {
	if key, _ := transcript.ActivityKey(s); key != "" {
		return tt(l, key)
	}
	verb, what, ok := strings.Cut(s, " ")
	if !ok || what == "" {
		return s
	}
	key, isVerb := transcript.ActivityKey(verb)
	if !isVerb {
		return s
	}
	out := tt(l, key+"_what", i18n.Args{"what": what})
	if r := []rune(out); len(r) > activityLen {
		out = strings.TrimSuffix(string(r[:activityLen-1]), "…") + "…"
	}
	return out
}

// queuedFrom starts a queued message another session sent (transcript/user_text.go applyQueue).
const queuedFrom = "【来自 "

// runtimeFailureText is a runtime session's last words in l when they are its bridge's own for an agent that stopped on
// a failure (transcript.RuntimeError…: Paseo's, #8133); its agent's own words stay as they are.
func runtimeFailureText(l i18n.Lang, s string) string {
	if s == transcript.RuntimeError {
		return tt(l, "runtime_error")
	}
	if cause, ok := strings.CutPrefix(s, transcript.RuntimeErrorLead); ok {
		return tt(l, "runtime_error_cause", i18n.Args{"error": cause})
	}
	return s
}

// LocalizeSession sets s's activity summary and original and rewrites s's node-written lines in l: its activity, a runtime bridge's last words for a failure, a
// background command's stand-in description, the sender of a queued message, what its workflow agents' and subagents'
// latest tool calls do. The node's slices are shared: changed ones are copied.
func LocalizeSession(l i18n.Lang, s *proto.Session) {
	summary, original := transcript.ActivityParts(s.Activity, s.ActivityOriginal()) // the owner's words apart from the Agent's, whole from a newer node (#24549, #24758)
	s.SetActivityParts(activityText(l, summary), original)
	if !i18n.Valid(l) {
		return
	}
	// Older nodes also send the unbound pane reason in English.
	if l != i18n.ZhHans || s.ReadOnlyReason == proto.ReadOnlyClaudeUnbound {
		s.ReadOnlyReason = localizeReadOnlyReason(l, s.ReadOnlyReason)
	}
	if l == i18n.ZhHans {
		return
	}
	s.Activity = activityText(l, s.Activity)
	if s.SourceKind == proto.SourceRuntime {
		s.LastText = runtimeFailureText(l, s.LastText)
	}
	localizeWorkflows(l, s)
	localizeSubagents(l, s)
	s.AttentionReason = localizeAttentionReason(l, s.AttentionReason)
	copied := false
	for i, b := range s.Background {
		if b.Description == "超时转到后台的命令" {
			if !copied {
				s.Background, copied = append([]proto.BackgroundTask(nil), s.Background...), true
			}
			s.Background[i].Description = tt(l, "background_moved")
		}
	}
	copied = false
	for i, q := range s.Queued {
		rest, ok := strings.CutPrefix(q, queuedFrom)
		if !ok {
			continue
		}
		from, body, ok := strings.Cut(rest, "】")
		if !ok {
			continue
		}
		if !copied {
			s.Queued, copied = append([]string(nil), s.Queued...), true
		}
		s.Queued[i] = tt(l, "queued_from", i18n.Args{"from": fromName(l, from)}) + body
	}
}

// localizeWorkflows rewrites the summary of each workflow agent's latest tool call (transcript.Activity's line, as a
// session's activity) in l, copying the workflows, agents and tools it changes.
func localizeWorkflows(l i18n.Lang, s *proto.Session) {
	copied := false
	for i := range s.Workflows {
		var agents []proto.WorkflowAgent
		for j, a := range s.Workflows[i].Agents {
			if a.LatestTool == nil {
				continue
			}
			sum := activityText(l, a.LatestTool.Summary)
			if sum == a.LatestTool.Summary {
				continue
			}
			if agents == nil {
				agents = append([]proto.WorkflowAgent(nil), s.Workflows[i].Agents...)
			}
			agents[j].LatestTool = localizedTool(a.LatestTool, sum)
		}
		if agents == nil {
			continue
		}
		if !copied {
			s.Workflows, copied = append([]proto.Workflow(nil), s.Workflows...), true
		}
		s.Workflows[i].Agents = agents
	}
}

// localizeSubagents rewrites the summary of each subagent's latest tool call (the same activity line, #5602) in l,
// copying the subagents and tools it changes.
func localizeSubagents(l i18n.Lang, s *proto.Session) {
	copied := false
	for i, a := range s.Subagents {
		if a.LastTool == nil {
			continue
		}
		sum := activityText(l, a.LastTool.Summary)
		if sum == a.LastTool.Summary {
			continue
		}
		if !copied {
			s.Subagents, copied = append([]proto.Subagent(nil), s.Subagents...), true
		}
		s.Subagents[i].LastTool = localizedTool(a.LastTool, sum)
	}
}

// localizedTool is a copy of t (its call id and name kept) with summary for its summary.
func localizedTool(t *proto.WorkflowTool, summary string) *proto.WorkflowTool {
	c := *t
	c.Summary = summary
	return &c
}

// claudeLiveTexts are what the node says about a Claude session outside Persona's terminals (proto/claudelive.go),
// with their keys. The pre-#5965 attention sentence and the pre-#22853 agy terminal sentence stay as aliases so an older
// node is still localized.
var claudeLiveTexts = map[string]string{
	proto.ReadOnlyClaudeBg:                  "read_only_claude_bg",
	proto.ReadOnlyClaudeNoInbox:             "read_only_claude_no_inbox",
	proto.ReadOnlyClaudeInbox:               "read_only_claude_inbox",
	proto.ReadOnlyClaudeUnbound:             "read_only_claude_unbound",
	proto.ReadOnlyAgyTerminal:               "read_only_agy_terminal",
	proto.ReadOnlyAgyTerminalBefore22853:    "read_only_agy_terminal",
	proto.AttentionClaudeComputer:           "attention_claude_computer",
	proto.AttentionClaudeComputerBefore5965: "attention_claude_computer",
	proto.AttentionClaudeDesktopComputer:    "attention_claude_desktop_computer",
	proto.AttentionClaudePluginPassedOver:   "attention_claude_plugin_passed_over",
	proto.AttentionClaudeAnswer:             "attention_claude_answer",
}

// claudeLiveText is one of them in l; anything else stays as it is.
func claudeLiveText(l i18n.Lang, s string) string {
	if key, ok := claudeLiveTexts[s]; ok {
		return tt(l, key)
	}
	return s
}

func localizeAttentionReason(l i18n.Lang, s string) string {
	if got := claudeLiveText(l, s); got != s {
		return got
	}
	if s == "" {
		return s
	}
	for _, key := range [...]string{
		transcriptNS + "work_agent_first_dialog",
		"rpc-errors.agy_eligibility",
		transcriptNS + "agy_first_eligibility",
	} {
		if s == i18n.T(i18n.Default, key) {
			return i18n.T(l, key)
		}
	}
	return s
}

type localizedKeyArgs struct {
	key  string
	args i18n.Args
}

var codexHistoryReadOnlyTexts = sync.OnceValue(buildCodexHistoryReadOnlyTexts)

func buildCodexHistoryReadOnlyTexts() map[string]localizedKeyArgs {
	out := map[string]localizedKeyArgs{}
	add := func(key string, args i18n.Args) {
		out[i18n.T(i18n.Default, key, args)] = localizedKeyArgs{key: key, args: args}
	}
	for _, holder := range []string{"Codex", "app-server"} {
		add("codex-history.stalled_turn", i18n.Args{"holder": holder})
	}
	for _, key := range []string{
		"codex-history.shared_socket_gone",
		"codex-history.shared_endpoint_invalid",
		"codex-history.shared_unreachable",
		"codex-history.shared_home_mismatch",
		"codex-history.shared_not_loaded",
	} {
		add(key, nil)
	}
	return out
}

func localizeReadOnlyReason(l i18n.Lang, s string) string {
	if got := claudeLiveText(l, s); got != s {
		return got
	}
	if match, ok := codexHistoryReadOnlyTexts()[s]; ok {
		return i18n.T(l, match.key, match.args)
	}
	return s
}
