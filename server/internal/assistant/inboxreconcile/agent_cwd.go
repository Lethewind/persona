package inboxreconcile

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// InboxSuggestCwdFallbackNotice is appended to the inbox_suggest tool reply when a new-Agent
// suggestion passed the main assistant workspace as cwd and was silently normalized to default (~).
const InboxSuggestCwdFallbackNotice = "The submitted cwd pointed to the assistant workspace, so it was reset to the default directory (~); pass a project folder or omit cwd next time."

// AppendCwdFallbackNotice appends InboxSuggestCwdFallbackNotice to reply when fellBack is true.
func AppendCwdFallbackNotice(reply string, fellBack bool) string {
	if !fellBack {
		return reply
	}
	return reply + " " + InboxSuggestCwdFallbackNotice
}

// ResolveNewInboxAgentSuggestion validates/normalizes an optional new-Agent cwd and resolves an
// optional tier preset while the inbox lock is released.
func ResolveNewInboxAgentSuggestion(
	rawCwd, tier string,
	guardCwd func() (string, bool, error),
	pickTier func() (string, error),
) (cwd string, cwdFallback bool, resolvedTier string, err error) {
	cwd, resolvedTier = rawCwd, tier
	if strings.TrimSpace(rawCwd) != "" && guardCwd != nil {
		cwd, cwdFallback, err = guardCwd()
		if err != nil {
			return "", false, "", err
		}
	}
	if tier != "" && pickTier != nil {
		picked, err := pickTier()
		if err != nil {
			return "", false, "", err
		}
		if picked != "" {
			resolvedTier = picked
		}
	}
	return cwd, cwdFallback, resolvedTier, nil
}

const (
	errProtectedSpaceCwd = "cannot start an Agent inside a protected Space directory: pass a project directory outside protected Space paths, a permitted Space work directory, or omit cwd to use the default directory (~)"
	errCrossSpaceCwd     = "cannot start an Agent in another Space's directory: pass a project directory outside protected Space paths or omit cwd to use the default directory (~)"
)

// ExpandAgentCwd expands leading ~, $HOME, and ${HOME} references against a machine's home directory
// and canonicalizes home symlink aliases via proto.HomeNamed.
func ExpandAgentCwd(rawCwd, home, homeReal string) string {
	raw := strings.TrimSpace(rawCwd)
	if raw == "" {
		return ""
	}
	raw = normalizeLeadingHomeVar(raw)
	expanded := proto.ExpandHome(raw, home)
	return proto.HomeNamed(expanded, home, homeReal)
}

func normalizeLeadingHomeVar(p string) string {
	switch {
	case p == "$HOME" || p == "${HOME}":
		return "~"
	case strings.HasPrefix(p, "$HOME/"):
		return "~/" + p[len("$HOME/"):]
	case strings.HasPrefix(p, "${HOME}/"):
		return "~/" + p[len("${HOME}/"):]
	case strings.HasPrefix(p, `$HOME\`):
		return `~\` + p[len(`$HOME\`):]
	case strings.HasPrefix(p, `${HOME}\`):
		return `~\` + p[len(`${HOME}\`):]
	default:
		return p
	}
}

// CleanAgentNodePath normalizes Windows separators (drive-letter, UNC, or ~\ paths) to POSIX
// slashes and cleans . and .. segments so ancestor checks never misclassify escaped paths.
func CleanAgentNodePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if strings.Contains(p, `\`) {
		if proto.WindowsPath(p) || strings.HasPrefix(p, `~\`) {
			p = strings.ReplaceAll(p, `\`, "/")
		}
	}
	if strings.HasPrefix(p, "//") {
		rest := cleanPOSIXPath(strings.TrimLeft(p, "/"))
		if rest == "." {
			return "//"
		}
		return "//" + rest
	}
	return cleanPOSIXPath(p)
}

func cleanPOSIXPath(p string) string {
	if p == "" {
		return "."
	}
	rooted := p[0] == '/'
	parts := strings.Split(p, "/")
	out := make([]string, 0, len(parts))
	for _, seg := range parts {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(out) > 0 && out[len(out)-1] != ".." {
				// Never pop a Windows drive prefix like "C:".
				if len(out) == 1 && isWindowsDrive(out[0]) {
					continue
				}
				out = out[:len(out)-1]
			} else if !rooted {
				out = append(out, "..")
			}
		default:
			out = append(out, seg)
		}
	}
	if len(out) == 0 {
		if rooted {
			return "/"
		}
		return "."
	}
	if rooted {
		return "/" + strings.Join(out, "/")
	}
	return strings.Join(out, "/")
}

func isWindowsDrive(seg string) bool {
	return len(seg) == 2 && seg[1] == ':' && (('a' <= seg[0] && seg[0] <= 'z') || ('A' <= seg[0] && seg[0] <= 'Z'))
}

func parentPOSIXPath(p string) string {
	if p == "" || p == "/" || p == "." || p == "//" || isWindowsDrive(p) {
		return p
	}
	if len(p) == 3 && isWindowsDrive(p[:2]) && p[2] == '/' {
		return p
	}
	i := strings.LastIndexByte(p, '/')
	if i < 0 {
		return "."
	}
	if i == 0 {
		return "/"
	}
	parent := p[:i]
	if parent == "/" && strings.HasPrefix(p, "//") {
		return "//"
	}
	return parent
}

// WalkPathAncestors cleans p and evaluates match on p and each ancestor directory upward until the root.
func WalkPathAncestors(p string, match func(string) bool) bool {
	if match == nil {
		return false
	}
	cur := CleanAgentNodePath(p)
	if cur == "" || cur == "." {
		return false
	}
	for {
		if match(cur) {
			return true
		}
		parent := parentPOSIXPath(cur)
		if parent == cur || parent == "" {
			return false
		}
		cur = parent
	}
}

// GuardInboxAgentCwd classifies an Inbox kind="agent" launch cwd before suggestion persistence
// or confirmation launch:
//   - Protected Space boundaries (Space root, outside Space workdir root, or cross-Space) are never
//     silently rewritten; when allowReject is true, an actionable refusal error is returned for the
//     AI twin to self-correct, and when allowReject is false, the raw cwd is preserved for downstream
//     hard refusal.
//   - The main assistant workspace itself and any subdirectory under it silently fall back to
//     fallbackCwd ("" at inbox_suggest time, "~" at confirm/auto-start time) so the user never sees
//     a 502 or broken card.
//   - Valid project directories, permitted <space>/work/... directories, and empty cwd pass unchanged.
func GuardInboxAgentCwd(
	rawCwd, home, homeReal, callerSpace, fallbackCwd string,
	allowReject bool,
	judgeWorkdir func(path string) (rejectAssistant, rejectSpace bool),
	isMainAssistantDir func(path string) bool,
	spaceAt func(path string) string,
) (resolvedCwd string, fellBack bool, err error) {
	raw := strings.TrimSpace(rawCwd)
	if raw == "" {
		return "", false, nil
	}
	expanded := CleanAgentNodePath(ExpandAgentCwd(raw, home, homeReal))
	var rejectAssistant, rejectSpace bool
	if judgeWorkdir != nil {
		rejectAssistant, rejectSpace = judgeWorkdir(expanded)
	}
	if rejectSpace {
		if allowReject {
			return "", false, errors.New(errProtectedSpaceCwd)
		}
		return raw, false, nil
	}
	if callerSpace != "" && spaceAt != nil {
		if targetSpace := strings.TrimSpace(spaceAt(expanded)); targetSpace != "" && targetSpace != callerSpace {
			if allowReject {
				return "", false, errors.New(errCrossSpaceCwd)
			}
			return raw, false, nil
		}
	}
	isMain := rejectAssistant || WalkPathAncestors(expanded, func(dir string) bool {
		if isMainAssistantDir != nil && isMainAssistantDir(dir) {
			return true
		}
		if judgeWorkdir != nil {
			ra, _ := judgeWorkdir(dir)
			return ra
		}
		return false
	})
	if isMain {
		return fallbackCwd, true, nil
	}
	return raw, false, nil
}

// AgentConfirmFailReasonKey returns the localized chain failure key that includes a controlled detail reason.
func AgentConfirmFailReasonKey(continued bool) string {
	if continued {
		return "assistant-inbox_chain.failed_agent_continue_reason"
	}
	return "assistant-inbox_chain.failed_agent_reason"
}

// FormatAgentConfirmFailureReason builds the user- and retry-facing handling error when starting or
// continuing a confirmed Inbox Agent fails. Controlled, sanitized diagnostic reasons are included so
// the owner and retrying AI twin can see the cause, while unknown or raw system errors stay generic.
func FormatAgentConfirmFailureReason(lang i18n.Lang, continued bool, err error) string {
	base := i18n.T(lang, AgentConfirmFailKey(continued))
	detail := SafeAgentConfirmErrorDetail(lang, err)
	if detail == "" || detail == base {
		return base
	}
	return i18n.T(lang, AgentConfirmFailReasonKey(continued), i18n.Args{"reason": detail})
}

// SafeAgentConfirmErrorDetail extracts a safe, localized, controlled failure reason from err for
// Inbox handling/chain/retry surfaces. Uncontrolled system errors, raw stderr, local paths, and
// secret-like tokens never pass through.
func SafeAgentConfirmErrorDetail(lang i18n.Lang, err error) string {
	if err == nil {
		return ""
	}
	var msg *i18n.Message
	if errors.As(err, &msg) && msg != nil && isSafeAgentConfirmMessage(msg) {
		return clipDiagnosticDetail(msg.Text(lang))
	}
	var re *rpc.Error
	if errors.As(err, &re) && re != nil {
		if detail := safeRPCErrorDetail(lang, re); detail != "" {
			return clipDiagnosticDetail(detail)
		}
	}
	switch {
	case errors.Is(err, db.ErrConversationDeleted):
		return clipDiagnosticDetail(i18n.T(lang, "http-status.gone"))
	case errors.Is(err, apierr.ErrOffline), errors.Is(err, assistantwire.ErrNoDevice):
		return clipDiagnosticDetail(i18n.T(lang, "rpc-errors.offline"))
	case errors.Is(err, apierr.ErrReconnecting), errors.Is(err, rpc.ErrSuspended):
		return clipDiagnosticDetail(i18n.T(lang, "rpc-errors.reconnecting"))
	default:
		return ""
	}
}

func clipDiagnosticDetail(text string) string {
	text = textfmt.OneLine(strings.TrimSpace(text))
	if text == "" {
		return ""
	}
	return textfmt.Clip(text, 240)
}

func isSafeAgentConfirmMessage(msg *i18n.Message) bool {
	if msg == nil || !isSafeAgentConfirmMessageKey(msg.Key) {
		return false
	}
	for k, v := range msg.Args {
		if !isSafeDiagnosticArgKey(k) {
			return false
		}
		if subErr, ok := v.(error); ok {
			var subMsg *i18n.Message
			if !errors.As(subErr, &subMsg) || !isSafeAgentConfirmMessage(subMsg) {
				return false
			}
			continue
		}
		if !isSafeDiagnosticArgValue(fmt.Sprint(v)) {
			return false
		}
	}
	return true
}

func isSafeAgentConfirmMessageKey(key string) bool {
	switch {
	case strings.HasPrefix(key, "rpc-errors."):
		switch key {
		case "rpc-errors.fork_resume_failed",
			"rpc-errors.agy_start_timeout_reason",
			"rpc-errors.pull_failed",
			"rpc-errors.push_failed",
			"rpc-errors.fetch_failed",
			"rpc-errors.modes_codex_refused",
			"rpc-errors.agent_speed_unsupported",
			"rpc-errors.agent_speed_start_only",
			"rpc-errors.agent_speed_model",
			"rpc-errors.agent_speed_invalid",
			"rpc-errors.effort_input_draft",
			"rpc-errors.effort_input_draft_plain",
			"rpc-errors.speed_input_draft",
			"rpc-errors.speed_input_draft_plain",
			"rpc-errors.input_box_unclear",
			"rpc-errors.orca_refused",
			"rpc-errors.orca_mode_unsupported",
			"rpc-errors.orca_start_launcher",
			"rpc-errors.terminal_open_failed",
			"rpc-errors.tab_close_failed",
			"rpc-errors.pane_close_failed",
			"rpc-errors.pane_split_failed",
			"rpc-errors.pane_foreground_unreadable",
			"rpc-errors.agent_busy_terminal_command",
			"rpc-errors.agent_busy_terminal_shell",
			"rpc-errors.machine_unhealthy_disk",
			"rpc-errors.data_dir_too_long":
			return false
		default:
			return i18n.Has(key)
		}
	case strings.HasPrefix(key, "assistant-tasks_workspace."):
		switch key {
		case "assistant-tasks_workspace.none_requires_cwd",
			"assistant-tasks_workspace.scratch_unsupported",
			"assistant-tasks_workspace.scratch_create",
			"assistant-tasks_workspace.scratch_path",
			"assistant-tasks_workspace.space_cross",
			"assistant-tasks_workspace.space_dir_unknown",
			"assistant-tasks_workspace.space_host_required",
			"assistant-tasks_workspace.space_system_path",
			"assistant-tasks_workspace.prepare",
			"assistant-tasks_workspace.engine_path",
			"assistant-tasks_workspace.engine_checkout",
			"assistant-tasks_workspace.machine_local",
			"assistant-tasks_workspace.create",
			"assistant-tasks_workspace.own_checkout_dirty":
			return true
		default:
			return false
		}
	case strings.HasPrefix(key, "assistant-execution."):
		switch key {
		case "assistant-execution.err_start_destination",
			"assistant-execution.refusal_readonly_unsupported",
			"assistant-execution.refusal_preset_unknown",
			"assistant-execution.refusal_launcher_unknown",
			"assistant-execution.refusal_machine_no_candidate",
			"assistant-execution.refusal_speed_unsupported",
			"assistant-execution.refusal_capability_exceeded",
			"assistant-execution.refusal_mode_exceeds_ceiling",
			"assistant-execution.reason_machine_offline",
			"assistant-execution.reason_machine_unknown",
			"assistant-execution.reason_runtime_not_ready",
			"assistant-execution.reason_channel_not_ready",
			"assistant-execution.reason_channel_not_logged_in",
			"assistant-execution.reason_channel_out_of_scope",
			"assistant-execution.reason_model_not_offered":
			return true
		default:
			return false
		}
	case key == "assistant-inbox.reply_policy_blocked",
		key == "assistant-inbox_agent.disabled",
		key == "assistant-inbox_agent.never",
		key == "inbox-errors.cannot_reply",
		key == "inbox-errors.reply_policy_blocked":
		return true
	default:
		return false
	}
}

func isSafeDiagnosticArgKey(key string) bool {
	switch key {
	case "machine", "engine", "program", "agent", "launcher", "model", "runtime", "channel",
		"preset", "requested", "ceiling", "source", "speed", "effort", "tier", "from", "to",
		"seconds", "available", "used", "limit", "count", "max":
		return true
	default:
		return false
	}
}

func isSafeDiagnosticArgValue(val string) bool {
	val = strings.TrimSpace(val)
	if len(val) > 120 {
		return false
	}
	if strings.ContainsAny(val, "\r\n\t/\\") {
		return false
	}
	for _, r := range val {
		if unicode.IsControl(r) {
			return false
		}
	}
	return !containsSensitiveDiagnosticToken(val)
}

func safeRPCErrorDetail(lang i18n.Lang, re *rpc.Error) string {
	switch re.Code {
	case "agent_assistant_workspace":
		return i18n.T(lang, "rpc-errors.agent_assistant_workspace")
	case "machine_offline", "no_device", "node_unreachable":
		return i18n.T(lang, "rpc-errors.offline")
	case "node_reconnecting":
		return i18n.T(lang, "rpc-errors.reconnecting")
	case "conversation_deleted":
		return i18n.T(lang, "http-status.gone")
	case "agent_target_unavailable":
		return sanitizeControlledRPCMessage(re.Message)
	case "readonly_unsupported",
		"launcher_kind_missing",
		"launcher_incompatible",
		"inbox_launcher_unsupported",
		"engine_none",
		"codex_not_logged_in",
		"claude_not_logged_in",
		"codex_invalid_config_model",
		"agy_companion_offline",
		"agy_pool_full",
		"agy_upgrading",
		"agy_cold_start_timeout",
		"agy_incompatible",
		"agy_mcp_unavailable",
		"agy_google_unreachable",
		"workspace_start_in_flight",
		"workspace_session_active",
		"agent_stopped",
		"resume_not_allowed",
		"not_running_directory_gone",
		"not_running_agent_exited",
		"directory_untypable",
		"terminal_not_ready",
		"node_outdated",
		"timeout":
		return i18n.T(lang, "rpc-errors."+re.Code)
	default:
		return ""
	}
}

func sanitizeControlledRPCMessage(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" || len(msg) > 200 || strings.ContainsAny(msg, "\r\n\t/\\") {
		return ""
	}
	for _, r := range msg {
		if unicode.IsControl(r) {
			return ""
		}
	}
	if containsSensitiveDiagnosticToken(msg) {
		return ""
	}
	return msg
}

func containsSensitiveDiagnosticToken(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{
		"bearer ", "sk-", "ghp_", "github_pat_", "xox", "akia",
		"token=", "password=", "passwd=", "secret=", "api_key=", "apikey=",
		"authorization:", "-----begin", "stderr", "stack trace", "panic:",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// classifyDeterministicWorkspaceError maps deterministic workspace/directory refusal errors from
// agent_start to a structured 409 Conflict route classification rather than an opaque HTTP 502.
func classifyDeterministicWorkspaceError(err error) (status int, code, key string, withItem, structured bool) {
	var msg *i18n.Message
	if errors.As(err, &msg) && msg != nil {
		switch msg.Key {
		case "rpc-errors.agent_assistant_workspace":
			return http.StatusConflict, "agent_assistant_workspace", msg.Key, true, true
		case "assistant-tasks_workspace.space_cross",
			"assistant-tasks_workspace.space_system_path",
			"assistant-tasks_workspace.space_host_required",
			"assistant-tasks_workspace.space_dir_unknown",
			"assistant-tasks_workspace.none_requires_cwd":
			return http.StatusConflict, "invalid_workspace", msg.Key, true, true
		}
	}
	var re *rpc.Error
	if errors.As(err, &re) && re != nil && re.Code == "agent_assistant_workspace" {
		return http.StatusConflict, "agent_assistant_workspace", "rpc-errors.agent_assistant_workspace", true, true
	}
	return 0, "", "", false, false
}

// WriteSuggestionRouteError writes a classified suggestion API error response and reports whether err matched.
func WriteSuggestionRouteError(
	w http.ResponseWriter, err error, item any, hasItem bool,
	errNotFound, errStale, errDone, errInvalidSender, errSenderChanged, errAnswerOnly, errTodoSection, errMailTarget, errReplyPolicy error,
	isSuggestionErr bool,
) bool {
	status, code, key, withItem, structured := ClassifySuggestionRouteError(err, errNotFound, errStale, errDone,
		errInvalidSender, errSenderChanged, errAnswerOnly, errTodoSection, errMailTarget, errReplyPolicy, isSuggestionErr)
	if status == 0 {
		return false
	}
	if code == "" {
		apierr.Write(w, status, err)
		return true
	}
	msg := err.Error()
	if key != "" {
		msg = i18n.T(i18n.OfWriter(w), key)
	}
	body := map[string]any{"code": code, "error": msg}
	if structured {
		body["retryable"], body["delivered"] = false, "none"
	}
	if withItem && (hasItem || !structured) {
		body["item"] = item
	}
	apierr.WriteBody(w, status, body)
	return true
}
