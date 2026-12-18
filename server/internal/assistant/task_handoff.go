package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// taskHandoff is rendered after placement and launcher fitting. An optional node.info read must never turn a
// usable assignment into a failed or indefinitely waiting start merely because its handoff hint is unavailable.
func (s *Service) taskHandoff(ctx context.Context, machine string, fit models.StartAgent, task *PlanTask) string {
	entry := s.taskEntryWithHost(ctx, machine, fit, task.Host)
	entry.Readonly = task.Readonly
	if !s.promptWorkerSlimOn(ctx) {
		return prompts.RenderTaskHandoff(entry)
	}
	handoff := prompts.RenderSlimTaskHandoff(prompts.SlimTaskHandoff{TaskHandoff: entry, HasTodo: true, DeliveryPRHint: !task.Readonly})
	return handoff + "\n\n" + slimWorkerTaskFiles(task, entry.Language)
}

func isAgyMCPSource(source, agent string) bool {
	return agent == "agy" && (source == proto.HostAgy || source == "antigravity" || source == "agy-remote")
}

// taskEntry is the verified way the fitted Agent reaches its own Persona tools: the MCP tools, the terminal entry
// (the node's executable), or none. The handoff note names it, and a task leader's note follows it (#12136).
func (s *Service) taskEntry(ctx context.Context, machine string, fit models.StartAgent) prompts.TaskHandoff {
	return s.taskEntryWithHost(ctx, machine, fit, "")
}

func (s *Service) taskEntryWithHost(ctx context.Context, machine string, fit models.StartAgent, host string) prompts.TaskHandoff {
	source := compat.Source(fit.Source)
	// A runtime or app's same-family agent does not establish terminal caller identity.
	// Paseo injects the existing Persona MCP server into its Claude and Codex providers.
	// Antigravity ACP sessions mount mcp-proxy.mjs --agent with Persona MCP.
	if host == proto.HostAgy && fit.Agent == "agy" {
		return s.taskEntryFor(ctx, machine, fit.Agent, true, false)
	}
	forcedTerminal := host != "" && host != proto.HostAgy && !proto.RuntimeEngine(host)
	terminal := models.IsTerminalLauncherSource(source, fit.Agent) || forcedTerminal && fit.Agent == "agy"
	mcp := terminal && fit.Agent == "claude" || source == proto.EnginePaseo && (fit.Agent == "claude" || fit.Agent == "codex") || !forcedTerminal && isAgyMCPSource(source, fit.Agent)
	return s.taskEntryFor(ctx, machine, fit.Agent, mcp, terminal)
}

// adoptedTaskEntry uses the running session's provenance. A Codex app-server thread
// can identify its caller through CODEX_THREAD_ID even when it has no terminal pane.
func (s *Service) adoptedTaskEntry(ctx context.Context, machine string, c proto.Session) prompts.TaskHandoff {
	paseo := c.Host == proto.EnginePaseo
	agyMCP := c.SourceKind == proto.SourceRuntime && isAgyMCPSource(c.SourceInstanceID, c.Agent)
	terminal := !proto.RuntimeEngine(c.Host) && (c.SourceKind == "" || c.SourceKind == proto.SourceClaudeTerminal ||
		c.Agent == "codex" && c.SourceThreadID != "" && (c.SourceKind == "codex_app_server" || c.SourceKind == "codex_history"))
	mcp := terminal && c.Agent == "claude" || paseo && (c.Agent == "claude" || c.Agent == "codex") || agyMCP
	return s.taskEntryFor(ctx, machine, c.Agent, mcp, terminal)
}

func (s *Service) taskEntryFor(ctx context.Context, machine, agent string, mcp, terminal bool) prompts.TaskHandoff {
	h := prompts.TaskHandoff{Language: answerLanguage(s.hello(ctx).Locale), MCP: mcp}
	if !mcp && terminal && (agent == "codex" || proto.IsWorkAgentType(agent) || proto.IsNoModeAgentType(agent)) {
		h.Executable = s.nodeExecutable(ctx, machine)
	}
	return h
}

// nodeExecutable is machine's node program as the node names it (node.info's Executable, an absolute path) for an
// Agent to run Persona's tools from a terminal, encoded as a JSON string: paths, quotes and line breaks included, it
// stays data rather than shell code. "" when the node names none (#9846, #13893).
//
// It is the path the node named when its connection began, as the devices keep it (devices.Summary.Executable).
// Asking again is not cheap: a node works node.info out whole, Claude Code's version from an interactive login shell
// included, so on a computer whose shell takes seconds to start the answer came after the second this hint may wait,
// and every handoff there lost its terminal entry (#14446). The node is asked, within that second, only when the
// devices name no such path (a machine this manager does not hold, a node that did not say): an optional hint never
// holds up a start.
func (s *Service) nodeExecutable(ctx context.Context, machine string) string {
	if machine == "" {
		return ""
	}
	exe := ""
	if s.devs != nil {
		if m, ok := s.devs.Summary(machine); ok {
			exe = m.Executable
		}
	}
	if !proto.NodeAbs(exe) {
		cctx, cancel := context.WithTimeout(ctx, min(agentStartListTimeout, time.Second))
		defer cancel()
		var info proto.NodeInfo
		if s.call(cctx, machine, "node.info", map[string]any{}, &info) != nil {
			return ""
		}
		exe = info.Executable
	}
	if !proto.NodeAbs(exe) {
		return ""
	}
	// Keep paths, including quotes and line breaks, as JSON data rather than constructing a shell command.
	encoded, _ := json.Marshal(exe)
	return string(encoded)
}

var workerChecklistMarker = lazyre.New(`^(?:(?:[-*+•]|\p{Nd}+[.)]) +|\p{Nd}+[、．）] *)?(?:\[[ xX]\] +)?`) // i18n-ignore: CJK list numbering a task's checklist lines use, matched in its own text
var workerCriterionMarkup = lazyre.New("(`+[^`]+`+)|" + `\*\*([^*]+)\*\*|__([^_]+)__`)

const workerCriterionPunctuation = ".,;:!?…。，、；：！？" // i18n-ignore: CJK punctuation trimmed from criteria in the task's own words

// workerPromptCriteria removes criteria already supplied as checklist lines or longer clauses in the assignment.
// The supervisor keeps the original criteria and the worker sees the original wording of any remaining criteria.
func workerPromptCriteria(t *PlanTask) []string {
	if len(t.DoneWhen) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var paragraphs []string
	for _, body := range []string{t.Prompt, t.Context} {
		lines := strings.Split(body, "\n")
		for i, line := range lines {
			lines[i] = normalizeWorkerCriterionLine(line)
			seen[trimWorkerCriterion(lines[i])] = true
		}
		for paragraph := range strings.SplitSeq(strings.Join(lines, "\n"), "\n\n") {
			paragraphs = append(paragraphs, strings.Join(strings.Fields(paragraph), " "))
		}
	}
	var criteria []string
	for _, criterion := range t.DoneWhen {
		normalized := trimWorkerCriterion(normalizeWorkerCriterionLine(criterion))
		if !seen[normalized] && !workerCriterionInParagraphs(normalized, paragraphs) {
			criteria = append(criteria, criterion)
		}
	}
	return criteria
}

func normalizeWorkerCriterionLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	text = workerChecklistMarker.ReplaceAllString(text, "")
	// Keep emphasis-like characters inside inline code literal.
	text = workerCriterionMarkup.ReplaceAllString(text, "$1$2$3")
	return strings.TrimSpace(strings.ReplaceAll(text, "`", ""))
}

func trimWorkerCriterion(text string) string {
	return strings.Trim(text, " \"'“”‘’"+workerCriterionPunctuation)
}

// workerCriterionInParagraphs checks longer criteria at clause boundaries so short phrases and partial clauses
// cannot erase a new requirement merely because they share words with the assignment.
func workerCriterionInParagraphs(criterion string, paragraphs []string) bool {
	if utf8.RuneCountInString(criterion) < 20 {
		return false
	}
	for _, paragraph := range paragraphs {
		for start := 0; start < len(paragraph); {
			index := strings.Index(paragraph[start:], criterion)
			if index < 0 {
				break
			}
			i := start + index
			start = i + len(criterion)
			before := strings.TrimSpace(paragraph[:i])
			after := strings.TrimSpace(paragraph[start:])
			left, _ := utf8.DecodeLastRuneInString(before)
			right, _ := utf8.DecodeRuneInString(after)
			if (before == "" || strings.ContainsRune(workerCriterionPunctuation, left)) &&
				(after == "" || strings.ContainsRune(workerCriterionPunctuation, right)) {
				return true
			}
		}
	}
	return false
}

// A task can ask for a downloadable file in its text or criteria. Input attachments do not imply a file deliverable.
var workerFileDelivery = lazyre.New("(?im)" +
	`(?:^|[ \x60])file:[ \t]*(?:<|/|[a-z]:[\\/])|` +
	`\b(?:attach|deliver|export|provide|return|send)\b[^\n.!?]{0,64}\b(?:file|attachment|pdf|csv|xlsx|docx|zip|png|jpe?g|spreadsheet)s?\b|` +
	`(?:交付|导出|发送|提供|附上)[^\n。！？]{0,24}(?:文件|附件|表格|压缩包|pdf|csv|xlsx|docx|zip|png)|` + // i18n-ignore: Chinese words a task uses to ask for a file, matched in its own text
	`(?:ファイル|pdf|csv|xlsx|docx|zip|png)[^\n。！？]{0,24}(?:提出|納品|添付|出力|送付|エクスポート)`) // i18n-ignore: Japanese words a task uses to ask for a file, matched in its own text

func slimWorkerTaskFiles(t *PlanTask, language string) string {
	for _, texts := range [][]string{{t.Prompt, t.Goal, t.Context}, t.DoneWhen} {
		for _, text := range texts {
			if workerFileDelivery.MatchString(text) {
				return prompts.RenderTaskFiles(language)
			}
		}
	}
	return prompts.RenderSlimTaskFiles(language)
}
