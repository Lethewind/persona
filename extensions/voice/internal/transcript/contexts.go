package transcript

import (
	"github.com/nwverse/persona-extensions/extensions/voice/internal/compat"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/lazyre"
	"html"
	"strings"
)

var automaticContextOpen = lazyre.New(`^<` + compat.ContextPattern() + `\b([^<>]*)>`)

var nestedContextOpen = lazyre.New(`<` + compat.ContextPattern() + `\b`)

func stripAutomaticPromptContext(s string, clipped bool) string {
	if !strings.HasPrefix(strings.TrimSpace(s), "<") || !strings.Contains(s, `" url="">`) {
		return s
	}
	blocks, end := compat.FindLeadingContextBlocks(s)
	var out strings.Builder
	prev := 0
	for _, b := range blocks {
		body := s[b.OpenEnd():b.CloseAt()]
		if !automaticPromptContext(b.Attrs(), body) {
			continue
		}
		name := s[b.Start()+1 : b.OpenEnd()-1-len(b.Attrs())]
		if strings.TrimSpace(s[b.CloseAt()+2:b.End()-1]) != name || nestedContextOpen.MatchString(body) {
			continue // A malformed block's closing tag can belong to the user's following quote.
		}
		out.WriteString(s[prev:b.Start()])
		prev = b.End()
		// Consume the line break the prompt producer put between the block and the message.
		if strings.HasPrefix(s[prev:], "\r\n") {
			prev += 2
		} else if strings.HasPrefix(s[prev:], "\n") {
			prev++
		}
	}
	// Title windows and stored previews can end before the closing tag.
	if clipped && end < len(s) {
		tail := strings.TrimSpace(s[end:])
		if m := automaticContextOpen.FindStringSubmatchIndex(tail); m != nil && automaticPromptContext(tail[m[2]:m[3]], tail[m[1]:]) {
			out.WriteString(s[prev:max(prev, end)])
			return out.String()
		}
	}
	if prev == 0 {
		return s
	}
	out.WriteString(s[prev:])
	return out.String()
}

// Keep these signatures compatible with the output already saved by
// assistant/relay_later.md and assistant/segment_handoff.md. Quiet relay
// budgeting keeps the opening instruction even when it replaces the body.
func automaticPromptContext(attrs, body string) bool {
	title, ok := strings.CutPrefix(strings.TrimSpace(attrs), `kind="context" title="`)
	if !ok {
		return false
	}
	title, ok = strings.CutSuffix(title, `" url=""`)
	if !ok {
		return false
	}
	instruction, _, _ := strings.Cut(strings.TrimLeft(body, "\r\n"), "\n")
	instruction = strings.TrimSuffix(instruction, "\r")
	switch title {
	case "Messages that did not wake you":
		return strings.HasPrefix(instruction, "Other conversations sent you these with conversation_send wake: false.") ||
			strings.HasPrefix(instruction, "Quiet notes left by other conversations or external sources.")
	case "没有叫醒你的消息": // i18n-ignore: match the saved relay prompt.
		return strings.HasPrefix(instruction, "下面是别的对话用 conversation_send 带 wake: false 发来的，") || // i18n-ignore: match the saved relay prompt.
			strings.HasPrefix(instruction, "下面是其他对话或外部来源静默留下的消息，") // i18n-ignore: match the saved relay prompt.
	case "あなたを起こさなかったメッセージ": // i18n-ignore: match the saved relay prompt.
		return strings.HasPrefix(instruction, "ほかの会話が conversation_send の wake: false で送ってきたものです。") || // i18n-ignore: match the saved relay prompt.
			strings.HasPrefix(instruction, "ほかの会話や外部ソースが静かに残したメモです。") // i18n-ignore: match the saved relay prompt.
	case "Conversation continuity":
		return instruction == "This is a new execution session of the same conversation. Use the following as background and continue with the current message."
	case "接续对话": // i18n-ignore: match the saved segment handoff prompt.
		return instruction == "这是同一个对话的新运行会话。以下内容只作背景，请按本次消息继续处理。" // i18n-ignore: match the saved segment handoff prompt.
	case "会話の続き": // i18n-ignore: match the saved segment handoff prompt.
		return instruction == "同じ会話の別の実行セッションです。以下の内容を背景として、今回のメッセージに沿って続けてください。" // i18n-ignore: match the saved segment handoff prompt.
	}
	return false
}

// injectedBlockRes are the non-context blocks Persona and Claude Code put into a user message around what the user
// wrote: <persona-view-errors> feedback and <system-reminder>s. Context blocks are stripped with compat.StripContextBlocks.
var injectedBlockRes = []*lazyre.Regexp{
	lazyre.New(`(?s)<persona-view-errors\b[^>]*>.*?</persona-view-errors>`),
	lazyre.New(`(?s)<system-reminder\b[^>]*>.*?</system-reminder>`),
}

// clippedContextOpenRe matches an unclosed context block that was cut off by clipping: at the start of a line
// followed by a newline after '>' or truncated before its closing '>'. Ordinary inline prose mentioning
// <persona-context> is left intact.
var clippedContextOpenRe = lazyre.New(`(?:^|\n)<` + compat.ContextPattern() + `(?:\b[^<>]*(?:>\r?\n|$)|$)`)

// injectedOpenRe is one of the non-context injected blocks left open by a clip.
var injectedOpenRe = lazyre.New(`<(?:persona-view-errors|system-reminder)\b`)

// StripInjected is what the user wrote in a message, for a line that shows it (a title, a notification): without the
// injected blocks, a block cut off by a clip, and the paste wrappers (what was pasted stays). "" when nothing is left.
func StripInjected(s string) string {
	if !strings.Contains(s, "<") {
		return strings.TrimSpace(s)
	}
	s = compat.StripContextBlocks(s, " ", false)
	for _, re := range injectedBlockRes {
		s = re.ReplaceAllString(s, " ")
	}
	if loc := clippedContextOpenRe.FindStringIndex(s); loc != nil {
		s = s[:loc[0]]
	}
	if loc := injectedOpenRe.FindStringIndex(s); loc != nil {
		s = s[:loc[0]]
	}
	s = cutPartialTag(s)
	return strings.TrimSpace(pastedRe.ReplaceAllString(s, ""))
}

// injectedNames are the injected blocks' tag names, for an opening tag a clip cut inside its name.
var injectedNames = append(compat.ContextNames(), "persona-view-errors", "system-reminder")

// cutPartialTag drops an opening tag clipped before its name ended ("…<persona-con…"), which injectedOpenRe cannot
// tell from text: what follows the last "<" is a start of one of the names, behind which a clip's "…" ends the text
// (or which is long enough not to be someone's "<p").
func cutPartialTag(s string) string {
	i := strings.LastIndexByte(s, '<')
	if i < 0 {
		return s
	}
	rest := strings.TrimSpace(s[i+1:])
	clipped := strings.HasSuffix(rest, "…") || strings.HasSuffix(rest, "...")
	rest = strings.TrimSuffix(strings.TrimSuffix(rest, "…"), "...")
	if rest == "" || (!clipped && len(rest) < 4) {
		return s
	}
	for _, name := range injectedNames {
		if strings.HasPrefix(name, rest) {
			return s[:i]
		}
	}
	return s
}

// blockTitleRe is an attributed block's whole opening tag with its title.
var blockTitleRe = lazyre.New(`<` + compat.ContextPattern() + `\b[^>]*?\stitle="([^"]*)"[^>]*>`)

const startScriptFilename = `agent-start-\d+\.sh`

var startScriptTitleRe = lazyre.New(`^(?:\.|source)[ \t]+(?:` +
	`(?:[^'" \t\r\n;&|<>]*[/\\])?` + startScriptFilename + `|` +
	`'(?:[^'\r\n]*[/\\])?` + startScriptFilename + `'|` +
	`"(?:[^"\r\n]*[/\\])?` + startScriptFilename + `"` +
	`)(?:[ \t]+&&(?:[ \t]+(?:t|tr|tru|true(?:[ \t]+[A-Za-z0-9_.-]+)?))?)?(?:…|\.\.\.)?$`)

// IsStartScriptTitle recognizes the shell echo of Persona's sourced startup script, including clipped echoes.
func IsStartScriptTitle(title string) bool {
	title = strings.TrimSpace(title)
	return (strings.HasPrefix(title, ".") || strings.HasPrefix(title, "source")) && startScriptTitleRe.MatchString(title)
}

// Title is a message (or a title someone made of one) as a title or a preview line: what the user wrote, else the
// title of the first attributed block ("Continuing the old main chat" for a main conversation handed over), else "" (the caller
// falls back to the agent's project). A tag cut off by a clip ("<persona-context kind="context" title="Continuing…") has
// no title to take: it is dropped. Strip first, then clip: a clip first can end inside a tag.
func Title(s string) string {
	s = stripAutomaticPromptContext(s, true)
	if t := dropLeadingBlocks(StripInjected(s)); t != "" {
		if IsStartScriptTitle(t) {
			return ""
		}
		return t
	}
	if m := blockTitleRe.FindStringSubmatch(s); m != nil {
		return strings.TrimSpace(html.UnescapeString(m[1]))
	}
	return ""
}

// leadingTagRe is an opening tag with attributes at the start of a message (`<memory-index file="MEMORY.md">`), or one a
// clip cut off before its ">": markup a tool wrote into the first message, not words a person typed. Like a custom element
// the name has a "-" or "_", so HTML someone pasted (`<a href="…">`) stays.
var leadingTagRe = lazyre.New(`^<([A-Za-z][\w.]*[-_][\w.-]*)(?:\s+[\w:.-]+="[^"]*(?:"|$))+\s*(?:>|$)`)

// dropLeadingBlocks is a title without the blocks other tools put in front of what the user wrote: each one up to its
// closing tag, or to the end when a clip cut it off. Persona's own blocks are gone already (StripInjected).
func dropLeadingBlocks(s string) string {
	for {
		// Most titles start with words: skip the regexp for them, it allocates on every call (the session lists title
		// every row, #2371).
		if !strings.HasPrefix(s, "<") {
			return s
		}
		m := leadingTagRe.FindStringSubmatchIndex(s)
		if m == nil {
			return s
		}
		end := "</" + s[m[2]:m[3]] + ">"
		i := strings.Index(s[m[1]:], end)
		if i < 0 {
			return ""
		}
		s = strings.TrimSpace(s[m[1]+i+len(end):])
	}
}
