package modelpool

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The failure-classification regexes are the same rules the node's assistantrecovery package owns; they are declared
// here because agentexec may not import the node subtree.
var (
	rateLimitRe   = lazyre.New(`\b429\b`)
	clientErrorRe = lazyre.New(`\b4(?:0[0-9]|1[0-9]|2[0-8]|[3-9][0-9])\b`) // every 4xx but 429
)

// ShellStartupNoise reports a shell startup notice that is not command output (Ubuntu sudo warning, job-control
// warnings for a shell with no controlling terminal).
func ShellStartupNoise(line string) bool {
	if strings.HasPrefix(line, `To run a command as administrator (user "`) && strings.HasSuffix(line, `"), use "sudo <command>".`) ||
		line == `See "man sudo_root" for details.` {
		return true
	}
	shell, msg, ok := strings.Cut(line, ": ")
	if !ok || shell == "" || strings.ContainsAny(shell, " \t") {
		return false
	}
	return msg == "no job control in this shell" ||
		strings.HasPrefix(msg, "cannot set terminal process group (") && strings.HasSuffix(msg, "): Inappropriate ioctl for device")
}

// DropShellStartupNoise removes the two warnings an interactive bash prints when it has no terminal (a node run as a
// daemon, CI), Ubuntu's hint on how to use sudo, and the "exit" it echoes last when the script runs the exit builtin:
// they are not a command's output and would crowd the last lines the user sees.
func DropShellStartupNoise(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\r\n"), "\n")
	kept := lines[:0]
	for _, line := range lines {
		if !ShellStartupNoise(strings.TrimRight(line, "\r")) {
			kept = append(kept, line)
		}
	}
	// Only a script ending in the exit builtin makes bash echo this; "claude update" itself never does.
	if last := len(kept) - 1; last >= 0 && strings.TrimRight(kept[last], "\r") == "exit" {
		kept = kept[:last]
	}
	return strings.Join(kept, "\n")
}

// CodexExecOut is the classified result of `codex exec --json` JSONL events.
type CodexExecOut struct {
	text      string
	usage     aiwire.Usage
	completed bool
	failed    bool
	errCode   string
	errMsg    string
}

// Text is the final agent message.
func (o CodexExecOut) Text() string { return o.text }

// Usage is the token usage.
func (o CodexExecOut) Usage() aiwire.Usage { return o.usage }

// Completed reports whether a turn.completed event was seen.
func (o CodexExecOut) Completed() bool { return o.completed }

// Failed reports whether a turn.failed event was seen.
func (o CodexExecOut) Failed() bool { return o.failed }

// ErrCode is the classified structured error code.
func (o CodexExecOut) ErrCode() string { return o.errCode }

// ErrMsg is the classified error message.
func (o CodexExecOut) ErrMsg() string { return o.errMsg }

// ParseCodexExecOutput reads `codex exec --json` JSONL events, ignoring interactive shell noise and non-fatal
// item-level warnings (e.g. malformed user agent files or WebSocket-to-HTTPS fallback notices).
func ParseCodexExecOutput(out string) CodexExecOut {
	var res CodexExecOut
	var lastTopErr, lastTopCode string
	for line := range strings.SplitSeq(textfmt.StripTerminalEscapes(out), "\n") {
		i := strings.IndexByte(line, '{')
		if i < 0 {
			continue
		}
		var ev struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
			Item    *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
			Usage *struct {
				InputTokens           int `json:"input_tokens"`
				CachedInputTokens     int `json:"cached_input_tokens"`
				CacheWriteInputTokens int `json:"cache_write_input_tokens"`
				OutputTokens          int `json:"output_tokens"`
			} `json:"usage"`
			Error *struct {
				Code           string          `json:"code"`
				Type           string          `json:"type"`
				Message        string          `json:"message"`
				CodexErrorInfo json.RawMessage `json:"codex_error_info"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(line[i:]), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "item.completed":
			if ev.Item != nil && ev.Item.Type == "agent_message" {
				res.text = ev.Item.Text
			}
		case "turn.completed":
			res.completed = true
			if ev.Usage != nil {
				// Codex reports total input_tokens inclusive of cached_input_tokens, matching OpenAI Responses usage.
				res.usage = aiwire.Usage{
					InputTokens:              max(ev.Usage.InputTokens-ev.Usage.CachedInputTokens, 0),
					OutputTokens:             ev.Usage.OutputTokens,
					CacheReadInputTokens:     ev.Usage.CachedInputTokens,
					CacheCreationInputTokens: ev.Usage.CacheWriteInputTokens,
				}
			}
		case "turn.failed":
			res.failed = true
			if ev.Error != nil {
				if msg := strings.TrimSpace(ev.Error.Message); msg != "" {
					res.errMsg = msg
				}
				if code := CodexErrorInfoCode(ev.Error.Code, ev.Error.Type, ev.Error.CodexErrorInfo); code != "" {
					res.errCode = code
				}
			}
			if res.errMsg == "" && strings.TrimSpace(ev.Message) != "" {
				res.errMsg = strings.TrimSpace(ev.Message)
			}
		case "error":
			if msg := strings.TrimSpace(ev.Message); msg != "" {
				lastTopErr = msg
			}
			if code := strings.TrimSpace(ev.Code); code != "" {
				lastTopCode = code
			}
		}
	}
	if res.errMsg == "" && (!res.completed || res.failed) {
		res.errMsg = lastTopErr
	}
	if res.errCode == "" && (!res.completed || res.failed) {
		res.errCode = lastTopCode
	}
	return res
}

// CodexStderrText is what codex printed to stderr besides JSON lines. A launcher shell's startup notices come on
// every run, failed or not; they go, so the summary names the real failure, and when nothing else is left the exit
// status does.
func CodexStderrText(out string) string {
	var lines []string
	for line := range strings.SplitSeq(textfmt.StripTerminalEscapes(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !json.Valid([]byte(line)) && !ShellStartupNoise(line) {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// CodexErrorInfoCode extracts the structured error code from a codex error envelope.
func CodexErrorInfoCode(code, typ string, raw json.RawMessage) string {
	if s := strings.TrimSpace(cmp.Or(code, typ)); s != "" {
		return s
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return strings.TrimSpace(str)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil {
		for k := range obj {
			if strings.TrimSpace(k) != "" {
				return strings.TrimSpace(k)
			}
		}
	}
	return ""
}

// CodexLimitCode classifies structured Codex failure codes/messages without scanning streamed item.* content.
func CodexLimitCode(errCode, errMsg string) string {
	codeLow := strings.ToLower(strings.TrimSpace(errCode))
	if codeLow != "" {
		if CodexQuotaString(codeLow, false) {
			return proto.CodeModelRunQuota
		}
		if CodexRateLimitString(codeLow, false) {
			return proto.CodeModelRunRateLimit
		}
	}
	msg := strings.TrimSpace(errMsg)
	if msg == "" {
		return ""
	}
	if assistantwire.UsageLimitText(msg) {
		return proto.CodeModelRunQuota
	}
	low := strings.ToLower(msg)
	client4xx := codeLow == "" && clientErrorRe.MatchString(low) && !rateLimitRe.MatchString(low)
	if CodexQuotaString(low, client4xx) {
		return proto.CodeModelRunQuota
	}
	if !client4xx && CodexRateLimitString(low, true) {
		return proto.CodeModelRunRateLimit
	}
	return ""
}

// CodexQuotaString reports whether low names a quota exhaustion.
func CodexQuotaString(low string, client4xx bool) bool {
	for _, needle := range []string{
		"usage_limit",
		"usage limit",
		"insufficient_quota",
		"account_quota_exhausted",
		"quota_exhausted",
		"exceeded your current quota",
		"credit_balance_exhausted",
		"spend_limit_exceeded",
		"budget_exhausted",
		"billing_hard_limit",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	if client4xx {
		return false
	}
	return strings.Contains(low, "quota") && !strings.Contains(low, "disk quota")
}

// CodexRateLimitString reports whether low names a rate limit.
func CodexRateLimitString(low string, checkStatus429 bool) bool {
	if checkStatus429 && rateLimitRe.MatchString(low) {
		return true
	}
	return strings.Contains(low, "rate_limit") ||
		strings.Contains(low, "rate limit") ||
		strings.Contains(low, "too many requests") ||
		strings.Contains(low, "slow_down")
}

// IsCodexLoggedOut reports a codex authentication failure.
func IsCodexLoggedOut(text string) bool {
	low := strings.ToLower(text)
	for _, needle := range []string{
		"401 unauthorized",
		"missing bearer or basic authentication",
		"not logged in",
		"codex login",
		"authentication required",
		"invalid_api_key",
		"incorrect api key",
		"refresh_token_reused",
		"token expired",
		"please sign in",
		"please log in",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

// IsIsolationFlagError detects CLI argument/feature rejection from an older binary that lacks required isolation flags.
// model.run always fails closed on these errors rather than retrying without isolation.
func IsIsolationFlagError(text string) bool {
	low := strings.ToLower(text)
	for _, needle := range []string{
		"unexpected argument",
		"unknown option",
		"unknown flag",
		"flag provided but not defined",
		"unrecognized option",
		"unknown feature flag",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

// AgyStreamOut is the classified result of an agy stream-json/JSON run.
type AgyStreamOut struct {
	model      string
	status     string
	stopReason string
	response   string
	errMsg     string
	usage      aiwire.Usage
	hasResult  bool
}

// Model is the init model.
func (o AgyStreamOut) Model() string { return o.model }

// Status is the result status.
func (o AgyStreamOut) Status() string { return o.status }

// StopReason is the result stop reason.
func (o AgyStreamOut) StopReason() string { return o.stopReason }

// Response is the final response text.
func (o AgyStreamOut) Response() string { return o.response }

// ErrMsg is the error envelope message.
func (o AgyStreamOut) ErrMsg() string { return o.errMsg }

// Usage is the token usage.
func (o AgyStreamOut) Usage() aiwire.Usage { return o.usage }

// HasResult reports whether a result envelope was parsed.
func (o AgyStreamOut) HasResult() bool { return o.hasResult }

// ParseAgyStreamOutput parses `agy --output-format stream-json` NDJSON events (as well as single-envelope
// `--output-format json`).
func ParseAgyStreamOutput(out string) AgyStreamOut {
	var res AgyStreamOut
	for line := range strings.SplitSeq(textfmt.StripTerminalEscapes(out), "\n") {
		line = strings.TrimSpace(line)
		i := strings.IndexByte(line, '{')
		if i < 0 {
			continue
		}
		raw := []byte(line[i:])
		var env struct {
			Event string `json:"event"`
			Init  *struct {
				Model string `json:"model"`
			} `json:"init"`
			Result *struct {
				Status        string `json:"status"`
				StopReason    string `json:"stop_reason"`
				StopReasonAlt string `json:"stopReason"`
				Response      string `json:"response"`
				Error         string `json:"error"`
				Usage         *struct {
					InputTokens     int `json:"input_tokens"`
					OutputTokens    int `json:"output_tokens"`
					CacheReadTokens int `json:"cache_read_tokens"`
				} `json:"usage"`
			} `json:"result"`
			// Flat single-envelope JSON format fallback (e.g. error envelopes printed directly on startup failure).
			Status        string `json:"status"`
			StopReason    string `json:"stop_reason"`
			StopReasonAlt string `json:"stopReason"`
			Response      string `json:"response"`
			Error         string `json:"error"`
			Usage         *struct {
				InputTokens     int `json:"input_tokens"`
				OutputTokens    int `json:"output_tokens"`
				CacheReadTokens int `json:"cache_read_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		if env.Event == "init" && env.Init != nil && env.Init.Model != "" {
			res.model = env.Init.Model
		}
		if env.Event == "result" && env.Result != nil {
			res.hasResult = true
			res.status = env.Result.Status
			res.stopReason = cmp.Or(env.Result.StopReason, env.Result.StopReasonAlt)
			res.response = env.Result.Response
			res.errMsg = strings.TrimSpace(env.Result.Error)
			if env.Result.Usage != nil {
				// agy reports input_tokens exclusive of cache_read_tokens (total_tokens = input_tokens + output_tokens).
				res.usage = aiwire.Usage{
					InputTokens:          env.Result.Usage.InputTokens,
					OutputTokens:         env.Result.Usage.OutputTokens,
					CacheReadInputTokens: env.Result.Usage.CacheReadTokens,
				}
			}
			continue
		}
		if env.Event == "" && env.Status != "" {
			res.hasResult = true
			res.status = env.Status
			res.stopReason = cmp.Or(env.StopReason, env.StopReasonAlt)
			res.response = env.Response
			res.errMsg = strings.TrimSpace(env.Error)
			if env.Usage != nil {
				res.usage = aiwire.Usage{
					InputTokens:          env.Usage.InputTokens,
					OutputTokens:         env.Usage.OutputTokens,
					CacheReadInputTokens: env.Usage.CacheReadTokens,
				}
			}
		}
	}
	return res
}

// IsAgyStructuredOutputLine reports whether line is a structured JSON object (e.g. NDJSON init, step_update, or result
// payload from `agy --output-format stream-json`), which must not be matched by interactive OAuth prompt detection.
func IsAgyStructuredOutputLine(line string) bool {
	trimmed := strings.TrimSpace(textfmt.StripTerminalEscapes(line))
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	var obj map[string]json.RawMessage
	return json.Unmarshal([]byte(trimmed), &obj) == nil
}

// IsAgyInteractiveAuthPrompt detects an interactive OAuth/browser sign-in prompt line.
func IsAgyInteractiveAuthPrompt(line string) bool {
	if IsAgyStructuredOutputLine(line) {
		return false
	}
	low := strings.ToLower(textfmt.StripTerminalEscapes(line))
	return strings.Contains(low, "authentication required") || strings.Contains(low, "waiting for authentication")
}

// IsAgyLoggedOut reports an agy sign-in failure.
func IsAgyLoggedOut(text string) bool {
	low := strings.ToLower(text)
	for _, needle := range []string{
		"authentication required",
		"authentication failed",
		"authentication timed out",
		"waiting for authentication",
		"not logged in",
		"not signed in",
		"signed out",
		"logged out",
		"please sign in",
		"please log in",
		"invalid_grant",
		"re-authenticate",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

// IsAgyMissingAgentError reports an unknown-agent error.
func IsAgyMissingAgentError(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "unknown agent") || strings.Contains(low, "agent not found")
}

// ExitCodeOf returns the process exit code of an *exec.ExitError.
func ExitCodeOf(err error) (int, bool) {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), true
	}
	return 0, false
}

// IsAgyBinaryNotFound reports whether an agy run failed because the launcher or its wrapped binary could not be
// found (commonly a shell wrapper referencing $HOME while model.run overrides HOME to isoHome).
func IsAgyBinaryNotFound(runErr error, output, isoHome string) bool {
	if code, ok := ExitCodeOf(runErr); ok && code == 127 {
		return true
	}
	if errors.Is(runErr, exec.ErrNotFound) || errors.Is(runErr, os.ErrNotExist) {
		return true
	}
	clean := textfmt.StripTerminalEscapes(output)
	low := strings.ToLower(clean)
	if low == "" {
		return false
	}
	if !strings.Contains(low, "not found") && !strings.Contains(low, "no such file or directory") {
		return false
	}
	if isoHome != "" && strings.Contains(clean, isoHome) {
		return true
	}
	return strings.Contains(low, "command not found") || strings.Contains(low, "exec:")
}
