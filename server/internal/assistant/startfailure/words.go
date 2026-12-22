package startfailure

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Older nodes returned these validation errors without a code. Match their
// fixed wording before looking for launcher symptoms in an argument or screen.
var requestWords = lazyre.New(`^invalid launcher |^invalid session id |^invalid model$|^unknown permission mode |^unknown effort level |` +
	`^unsupported agent type |^permission mode and effort are only supported for Claude starts|` +
	`^普通 Agent 的启动只支持|^新建 Codex 的思考(强度|深度)由其启动器管理`) // i18n-ignore: legacy node replies

func requestRejected(text string) bool {
	switch text {
	case assistantwire.ConfigDirClaudeOnly,
		"Agents can only start with a Claude Code or Codex launcher",
		"A new Codex’s reasoning effort is set by its launcher. Switch back to inherited",
		"エージェントの起動はClaude CodeかCodexのランチャーにのみ対応しています", // i18n-ignore: launcher validation
		"新しいCodexの思考レベルはランチャーで管理されます。継承に戻してください":      // i18n-ignore: effort validation
		return true
	}
	return requestWords.MatchString(text)
}

func resumeFailed(msg string) bool {
	return strings.Contains(msg, "Failed to resume session") ||
		strings.Contains(msg, "Codex 没有在新标签页里接上会话") || // i18n-ignore
		strings.Contains(msg, "Codex 没有接上会话") // i18n-ignore
}

func legacyFact(text string) Fact {
	if text == "" {
		return Fact{}
	}
	f := Fact{evidence: EvidenceLegacy()}
	switch {
	case directoryMissingWords.MatchString(text):
		f.kind = KindDirectoryMissing()
	case requestRejected(text):
		f.kind = KindRequestRejected()
	case strings.Contains(text, signInScreenWords):
		f.kind = KindSignedOut()
		f.command = CommandClaude()
	default:
		return cliFact(text)
	}
	return f
}

func cliFact(text string) Fact {
	switch kind, _ := proto.CLIErrorKind(text); kind {
	case proto.CLIErrorQuota:
		return Fact{kind: KindUsageLimit(), evidence: EvidenceLegacy()}
	case proto.CLIErrorSignedOut:
		return Fact{kind: KindAuth(), evidence: EvidenceLegacy(), signInHint: true}
	}
	return Fact{}
}

// Only a subset of authentication failures indicates missing credentials
// on a native channel. A generic 403 may be a policy refusal.
const credentialWords = `invalid (or missing )?(api[ _-]?key|x-api-key|token|bearer)|` +
	`authentication_error|authentication[ _-]?required|unauthenticated|auth_required|` +
	`not logged in|please run /login|token (has )?expired|requires \w+ auth|no \w+ auth token|auth login`

// Keep the launcher checks' distinctions for uncoded diagnostics. The caller
// decides whether a hint warrants a check. A hint never proves a tab was kept.
var (
	// Older launcher-only callers recognize these pool diagnostics.
	launcherPoolWords = lazyre.New(`(?i)no other eligible account|no eligible upstream|upstream attempt budget|\bno_account\b`)
	usageWords        = lazyre.New(`(?i)\byou(?:'|’)ve hit your [^·\n.]{0,40}\blimit\b|usage limit reached|` +
		`usage_limit_exceeded|usageLimitExceeded|\b(?:individual|third-party) quota reached\b`)
	routeWords = lazyre.New(`(?i)bare claude model name|cannot be routed|no account match|` +
		`model[^.\n]{0,60}(not found|not supported|not available|does not exist|unknown)|unknown model|invalid model`)
	authWords = lazyre.New(`(?i)` + credentialWords +
		`|\b40[13]\b|unauthori[sz]ed|permission_error|forbidden|verification[ _-]?required`)
	signInWords = lazyre.New(`(?i)` + credentialWords +
		`|missing bearer|401\s+unauthori[sz]ed|\bunauthori[sz]ed\b|no oauth token|codex_not_logged_in|sign in|please log in`)
	outdatedWords = lazyre.New(`(?i)unknown option|unrecognized option|unexpected argument|method not found|` +
		`please (update|upgrade)|(update|upgrade) (claude|codex|your)|` +
		`version[^.\n]{0,40}(too old|no longer supported|not supported|outdated)|minimum (required )?version|requires (a )?newer`)
	timeoutWords             = lazyre.New(`(?i)deadline exceeded|timed? ?out|秒内没有回答`) // i18n-ignore: legacy node timeout
	incompatibleRuntimeWords = lazyre.New(`(?i)\bis not compatible with this Persona\b|\bno longer serves\b.*\bon its language server\b|\bagy_incompatible\b`)
	quotaWords               = lazyre.New(`(?i)quota|credit|billing|budget`)
)

func hintFact(text string) Fact {
	if text == "" {
		return Fact{}
	}
	text = textfmt.LauncherErrorSummary(text, 400)
	low := strings.ToLower(text)
	f := Fact{evidence: EvidenceHint()}
	switch {
	case strings.Contains(low, "command not found: claude"), strings.Contains(low, "claude: command not found"), strings.Contains(low, "claude not found"):
		f.kind = KindClaudeMissing()
		f.command = CommandClaude()
	case strings.Contains(low, "command not found"):
		f.kind = KindLauncherMissing()
		f.command = CommandLauncher()
	default:
		return launcherHint(text, modelretry.AccountExhausted(text))
	}
	return f
}

func launcherHint(text string, exhausted bool) Fact {
	if incompatibleRuntimeWords.MatchString(text) {
		return Fact{}
	}
	f := Fact{evidence: EvidenceHint()}
	switch {
	case strings.Contains(text, "hasCompletedOnboarding"), strings.Contains(text, "first-run setup"):
		f.kind = KindOnboarding()
	case usageWords.MatchString(text):
		f.kind = KindUsageLimit()
	case exhausted, launcherPoolWords.MatchString(text):
		f.kind = KindUpstreamUnavailable()
	case routeWords.MatchString(text):
		f.kind = KindModelRoute()
	case authWords.MatchString(text):
		f.kind = KindAuth()
		f.signInHint = signInWords.MatchString(text)
	case outdatedWords.MatchString(text):
		f.kind = KindCLIOutdated()
	case timeoutWords.MatchString(text):
		f.kind = KindTimeout()
	case modelretry.RateLimited(text):
		if quotaWords.MatchString(text) {
			f.kind = KindQuotaExhausted()
		} else if !modelretry.Permanent(text) {
			f.kind = KindRateLimited()
		}
	}
	if f.kind == KindUnknown() {
		return Fact{}
	}
	return f
}
