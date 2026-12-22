package traexstore

import (
	"encoding/json"
	"regexp"
	"strings"
)

// This file ports the text-template half of the canonical isPagePrompt
// predicate (integrations/runtime-sdk/lib/items.js). The wire SessionItem does
// not carry the JS runtime's queued/wake/injected/source/from provenance
// fields, and the node pages before the hub attaches that provenance, so the
// exact Persona templates embedded in the rollout text are the authoritative
// signal for TRAE transcripts. Keep the marker strings byte-for-byte equal to
// the canonical templates: they are data that must match real output.

var automaticSourceKinds = map[string]bool{
	"patrol":         true,
	"supervise":      true,
	"supervision":    true,
	"followup":       true,
	"scheduled_task": true,
	"extension":      true,
}

var (
	contextKindRe   = regexp.MustCompile("(?i)\\bkind\\s*=\\s*[\"']([^\"']+)[\"']")
	scheduledTaskRe = regexp.MustCompile(`(?is)^<scheduled-task\b([^>]*)>([\s\S]*?)(?:</scheduled-task>|$)`)
	userInitAttrRe  = regexp.MustCompile(`(?i)\buser_initiated\s*=\s*(?:"true"|'true'|true\b)`)
	wakeHeadRe      = regexp.MustCompile(`^⏰（Persona 叫醒你，第 \d+ 次）`)
	followupHeadRe  = regexp.MustCompile(`^⏰ .+（(?:你之前安排的跟进|定时任务(?:，每 [^）]+)?)）$`)
	leadResourceRe  = regexp.MustCompile(`(?s)^(?:\s*(?:Content of (?:persona|jarvis)-context://[^\s<>]+:\r?\n|<persona-view-errors\b[^>]*>.*?</persona-view-errors>))+`)
)

// isAutomaticPromptText reports whether text is a Persona-generated automatic
// user record rather than a question authored by the person. It returns false
// for ordinary prose and for templates that carry explicit user provenance.
func isAutomaticPromptText(text string) bool {
	if strings.TrimSpace(text) == "" {
		// An empty user row carries no automatic template; count it as a prompt
		// exactly as the previous broad predicate did.
		return false
	}

	body, verdict := classifyLeadingContext(text)
	switch verdict {
	case contextVerdictAutomatic:
		return true
	case contextVerdictUser:
		return false
	}

	body = leadResourceRe.ReplaceAllString(body, "")
	body = strings.TrimSpace(body)

	// <scheduled-task> records are automatic unless explicitly user-initiated.
	if m := scheduledTaskRe.FindStringSubmatch(body); m != nil {
		attrs, inner := m[1], strings.TrimSpace(m[2])
		if userInitAttrRe.MatchString(attrs) {
			return false
		}
		if strings.HasPrefix(inner, "{") {
			var meta struct {
				UserInitiated *bool `json:"user_initiated"`
			}
			if json.Unmarshal([]byte(inner), &meta) == nil && meta.UserInitiated != nil && *meta.UserInitiated {
				return false
			}
		}
		return true
	}

	nl := strings.IndexByte(body, '\n')
	head := body
	rest := ""
	if nl >= 0 {
		head = body[:nl]
		rest = body[nl+1:]
	}
	head = strings.TrimSuffix(head, "\r")

	return hasAutomaticHeadMarker(head, rest)
}

type contextVerdict int

const (
	contextVerdictNone contextVerdict = iota
	contextVerdictAutomatic
	contextVerdictUser
)

// classifyLeadingContext consumes the leading context blocks
// (and the resource prefixes/view-error spans that may precede them) and reads
// their source kind or JSON provenance. It returns the remaining body and a
// decisive verdict when a block already proves the record's origin.
func classifyLeadingContext(text string) (string, contextVerdict) {
	pos := 0
	for {
		// Skip whitespace and the "Content of <scheme>-context://…:" /
		// <persona-view-errors> prefixes between/around leading blocks.
		for pos < len(text) {
			switch text[pos] {
			case ' ', '\t', '\r', '\n':
				pos++
				continue
			}
			rest := text[pos:]
			if strings.HasPrefix(rest, "Content of persona-context://") ||
				strings.HasPrefix(rest, "Content of jarvis-context://") {
				if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
					pos += nl + 1
					continue
				}
			}
			if strings.HasPrefix(rest, "<persona-view-errors") {
				if close := strings.Index(rest, "</persona-view-errors>"); close >= 0 {
					pos += close + len("</persona-view-errors>")
					continue
				}
			}
			break
		}

		block, end, ok := matchLeadingContextBlock(text, pos)
		if !ok {
			break
		}
		pos = end

		ctxKind := contextKindFromAttrs(block.attrs)
		if ctxKind != "" && automaticSourceKinds[ctxKind] {
			return text[pos:], contextVerdictAutomatic
		}
		body := strings.TrimSpace(block.body)
		if ctxKind == "message-source" || strings.HasPrefix(body, "{") {
			if v := provenanceFromJSON(body, ctxKind); v != contextVerdictNone {
				return text[pos:], v
			}
		}
	}
	return text[pos:], contextVerdictNone
}

type contextBlock struct {
	attrs string
	body  string
}

// matchLeadingContextBlock matches one <persona-context …>…</persona-context>
// or legacy context tag block starting at pos, nesting-aware so an inner
// same-name tag does not truncate the outer block.
func matchLeadingContextBlock(s string, pos int) (contextBlock, int, bool) {
	if pos >= len(s) || s[pos] != '<' {
		return contextBlock{}, pos, false
	}
	rest := s[pos+1:]
	name := ""
	for _, candidate := range []string{"persona-context", "jarvis-context"} {
		if strings.HasPrefix(rest, candidate) {
			name = candidate
			break
		}
	}
	if name == "" {
		return contextBlock{}, pos, false
	}
	afterName := pos + 1 + len(name)
	if afterName >= len(s) {
		return contextBlock{}, pos, false
	}
	if s[afterName] != '>' && s[afterName] != ' ' && s[afterName] != '\t' && s[afterName] != '\r' && s[afterName] != '\n' {
		return contextBlock{}, pos, false
	}
	openEnd := strings.IndexByte(s[afterName:], '>')
	if openEnd < 0 {
		return contextBlock{}, pos, false
	}
	openEnd = afterName + openEnd
	attrs := s[afterName:openEnd]
	if strings.HasSuffix(attrs, "/") {
		// Self-closing block.
		return contextBlock{attrs: strings.TrimSuffix(attrs, "/")}, openEnd + 1, true
	}
	bodyStart := openEnd + 1

	openTag := "<" + name
	closeTag := "</" + name + ">"
	depth := 1
	i := bodyStart
	for i < len(s) && depth > 0 {
		nextOpen := indexAtWordBoundary(s, i, openTag)
		nextClose := strings.Index(s[i:], closeTag)
		if nextClose < 0 {
			return contextBlock{}, pos, false
		}
		nextCloseAt := i + nextClose
		if nextOpen >= 0 && nextOpen < nextCloseAt {
			depth++
			i = nextOpen + len(openTag)
			continue
		}
		depth--
		i = nextCloseAt + len(closeTag)
		if depth == 0 {
			return contextBlock{attrs: attrs, body: s[bodyStart:nextCloseAt]}, i, true
		}
	}
	return contextBlock{}, pos, false
}

// indexAtWordBoundary returns the index of openTag in s at or after from when
// it is a real opening tag (followed by > or whitespace), or -1.
func indexAtWordBoundary(s string, from int, openTag string) int {
	for from < len(s) {
		idx := strings.Index(s[from:], openTag)
		if idx < 0 {
			return -1
		}
		at := from + idx
		after := at + len(openTag)
		if after < len(s) {
			switch s[after] {
			case '>', ' ', '\t', '\r', '\n':
				return at
			}
		}
		from = after
	}
	return -1
}

func contextKindFromAttrs(attrs string) string {
	m := contextKindRe.FindStringSubmatch(attrs)
	if m == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(m[1]))
}

// provenanceFromJSON reads a leading context block's JSON metadata author/kind,
// matching server/internal/assistant/histguard/paging.go and
// integrations/runtime-sdk/lib/items.js.
func provenanceFromJSON(body, ctxKind string) contextVerdict {
	body = strings.TrimSpace(body)
	var decoded any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		if ctxKind == "message-source" {
			return contextVerdictUser
		}
		return contextVerdictNone
	}
	raw, ok := decoded.(map[string]any)
	if !ok {
		return contextVerdictNone
	}
	if author, _ := raw["author"].(string); author == "user" {
		return contextVerdictUser
	}
	kind, _ := raw["kind"].(string)
	if kind = strings.ToLower(strings.TrimSpace(kind)); kind != "" && automaticSourceKinds[kind] {
		return contextVerdictAutomatic
	}
	if ctxKind == "message-source" && kind == "" {
		return contextVerdictUser
	}
	return contextVerdictNone
}

// hasAutomaticHeadMarker applies the canonical first-line denylist.
func hasAutomaticHeadMarker(head, rest string) bool {
	switch head {
	case "<persona-answer-again />",
		"<persona-limit-continue />",
		"<persona-limit-fallback />",
		"This is an event reported by an extension, not a message from the user.":
		return true
	}
	switch {
	case strings.HasPrefix(head, "<persona-wake>"),
		strings.HasPrefix(head, "<persona-inbox>"),
		strings.HasPrefix(head, "⚠️ 运行你的 node 刚重启过"),
		strings.HasPrefix(head, "⏰（Persona 叫你接着做）"),
		wakeHeadRe.MatchString(head),
		followupHeadRe.MatchString(head):
		return true
	}
	if strings.HasPrefix(head, "📋 督办：") && strings.Contains(rest, "这是 Persona 的督办消息") {
		return true
	}
	if strings.HasPrefix(head, "🔔 任务「") && strings.Contains(rest, "这是 Persona 的任务通知") {
		return true
	}
	if strings.HasPrefix(head, "📥 收件箱事件「") && strings.Contains(rest, "这是 Persona 的收件箱通知") {
		return true
	}
	if strings.HasPrefix(head, "🔔 你 ") && strings.HasSuffix(rest, "（这是 Persona 的通知，不是用户在这里发的消息。）") {
		return true
	}
	return false
}
