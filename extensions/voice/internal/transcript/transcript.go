package transcript

import (
	"github.com/nwverse/persona-extensions/extensions/voice/internal/lazyre"
)

// pastedRe matches the wrapper Claude Code puts around long pasted input (also what herdr's bracketed paste from
// the phone, e.g. a WeChat voice-input transcript, turns into): <pasted_content id="ae9b">…</pasted_content id="ae9b">.
var pastedRe = lazyre.New(`<[\\/]*pasted_content(?:\s+id="[^"]*")?\s*>`)

// APIRetrying ends an API error notice Claude Code is still retrying: the turn goes on.
const APIRetrying = "（正在重试）"

// InterruptedNotice is the notice a turn stopped by the user becomes (Claude Code and Codex); APIErrorPrefix starts
// the notice of a turn the model service failed. The channels read them as why a turn ended without words
// (channel.Stopped).
const (
	InterruptedNotice = "已中断"
	APIErrorPrefix    = "API 错误："
	// CompactedNotice marks where the context was compacted (Claude Code's compact_boundary, Codex's
	// ContextCompaction); CompactSummaryNotice stands for the summary a compacted conversation goes on from.
	CompactedNotice      = "上下文已压缩"
	CompactSummaryNotice = "已从压缩的上下文继续"
)

// CompactNotice is the notice a /compact command becomes (no user line): a /compact sent from the phone
// is tied to it (node/echo.go).
const CompactNotice = "压缩上下文"
