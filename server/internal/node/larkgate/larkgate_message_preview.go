package larkgate

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Inline message-preview caps. A longer body is cut and flagged Truncated, never passed off as complete.
const (
	LarkPreviewMaxBodyRunes    = 8000
	LarkPreviewMinBodyRunes    = 200
	LarkPreviewMaxBodyCapRunes = 16000
	// LarkPreviewMaxMentions bounds the mention chips of one preview.
	LarkPreviewMaxMentions = 20
	// LarkPreviewMaxMentionRunes bounds one mention label.
	LarkPreviewMaxMentionRunes = 80
)

var (
	// larkAtTagRe matches `<at user_id="ou_x">Name</at>` and returns the display name.
	larkAtTagRe = lazyre.New(`<at\b[^>]*>([^<]*)</at>`)
	// larkAtNameRe matches a plain `@name` that starts the text or follows whitespace, so addresses such as
	// `a@b.example` are not read as mentions.
	larkAtNameRe = lazyre.New(`(?:^|\s)@([\p{L}\p{N}_.\-]{1,64})`)
)

// LarkPreviewVerdictEligible reports whether v is exactly one gated call and nothing else, so the whole command is
// that one message and no other command can ride along unseen. It only gates a display; it decides nothing.
func LarkPreviewVerdictEligible(v LarkVerdict) bool {
	return len(v.Calls) == 1 && v.Deny == "" && !v.Other && !v.Unsure && !v.Unparsed && !v.Unknown && !v.Dynamic &&
		len(v.Unread) == 0 && !v.NonCallMentionsGateOrCLI && !v.ExecutableEnv
}

// LarkPreviewEnabled reports whether inline preview is switched on for the configured approval presentation.
func LarkPreviewEnabled(cfg proto.AssistantLark) bool {
	return cfg.ApprovalInlinePreview.Shown()
}

// LarkPreviewMaxRunes resolves the configured preview cap against the supported range.
func LarkPreviewMaxRunes(cfg proto.AssistantLark) int {
	if cfg.ApprovalInlinePreviewMaxChars <= 0 {
		return LarkPreviewMaxBodyRunes
	}
	if cfg.ApprovalInlinePreviewMaxChars < LarkPreviewMinBodyRunes {
		return LarkPreviewMinBodyRunes
	}
	if cfg.ApprovalInlinePreviewMaxChars > LarkPreviewMaxBodyCapRunes {
		return LarkPreviewMaxBodyCapRunes
	}
	return cfg.ApprovalInlinePreviewMaxChars
}

// LarkMessagePreviewForCalls previews the single call, or nil when inline preview is disabled, there is not
// exactly one call, or it cannot be parsed unambiguously. contexts are the call-aligned metadata lookups of
// LarkCardContexts.
func LarkMessagePreviewForCalls(cfg proto.AssistantLark, calls []LarkCall, contexts []LarkCardContext) *proto.ApprovalMessagePreview {
	if !LarkPreviewEnabled(cfg) || len(calls) != 1 {
		return nil
	}
	var meta LarkCardContext
	if len(contexts) == 1 {
		meta = contexts[0]
	}
	return LarkMessagePreviewWithLimit(calls[0], meta, LarkPreviewMaxRunes(cfg))
}

// LarkPreviewCallStatic rejects calls whose text could differ between the card and the send.
func LarkPreviewCallStatic(c LarkCall) bool {
	return !c.FileBody && !c.OpaqueBody && !c.QueryUnknown && !c.DataInQuery && !c.Unverified && !c.RelFile
}

// LarkMessagePreview extracts what one message call would send using the default body rune cap.
func LarkMessagePreview(c LarkCall, meta LarkCardContext) *proto.ApprovalMessagePreview {
	return LarkMessagePreviewWithLimit(c, meta, LarkPreviewMaxBodyRunes)
}

// LarkMessagePreviewWithLimit extracts what one message call would send. It returns nil for anything that is not a
// plain send/reply it can read unambiguously, in which case the card keeps its ordinary detail view.
func LarkMessagePreviewWithLimit(c LarkCall, meta LarkCardContext, maxBodyRunes int) *proto.ApprovalMessagePreview {
	if !LarkPreviewCallStatic(c) {
		return nil
	}
	var (
		body, id string
		kind     proto.ApprovalMessageTargetKind
		mentions []string
		topic    bool
	)
	if c.CLI {
		var ok bool
		if body, id, ok = LarkCLIMessageParts(c); !ok {
			return nil
		}
	} else {
		parsed, ok := ParseCleanLarkMessage(c)
		if !ok {
			return nil
		}
		_, chatID, _, ok := LarkEffectiveTarget(c, parsed)
		if !ok {
			return nil
		}
		body, id, mentions, topic = parsed.Text, chatID, parsed.Mentions, parsed.InTopic
	}
	if strings.TrimSpace(body) == "" {
		return nil
	}
	topic = topic || meta.InTopic
	switch {
	case topic:
		kind = proto.ApprovalMessageTargetTopic
	case strings.HasPrefix(id, "oc_"):
		kind = proto.ApprovalMessageTargetGroup
	case strings.HasPrefix(id, "ou_"):
		kind = proto.ApprovalMessageTargetDM
	}
	p := &proto.ApprovalMessagePreview{
		TargetName: LarkExcerpt(meta.Chat, 120),
		TargetID:   proto.ApprovalMessageTargetID(LarkExcerpt(id, 128)),
		TargetKind: kind,
		Mentions:   LarkPreviewMentions(mentions, body),
	}
	p.Body, p.Truncated = LarkPreviewBody(body, maxBodyRunes)
	return p
}

// LarkPreviewBody keeps the body's newlines and cuts only past maxRunes, reporting the cut.
func LarkPreviewBody(body string, maxRunes int) (string, bool) {
	if maxRunes <= 0 {
		maxRunes = LarkPreviewMaxBodyRunes
	}
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	body = strings.TrimSpace(body)
	if r := []rune(body); len(r) > maxRunes {
		return string(r[:maxRunes]), true
	}
	return body, false
}

// LarkPreviewMentions merges the explicit mention list with `<at>` tags and plain `@name` words in the text,
// without duplicates, bounded in count and length.
func LarkPreviewMentions(explicit []string, body string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(label string) {
		label = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(label), "@"))
		if label == "" || len(out) >= LarkPreviewMaxMentions {
			return
		}
		label = LarkExcerpt(label, LarkPreviewMaxMentionRunes)
		if !seen[label] {
			seen[label] = true
			out = append(out, label)
		}
	}
	for _, m := range explicit {
		add(m)
	}
	for _, m := range larkAtTagRe.FindAllStringSubmatch(body, LarkPreviewMaxMentions) {
		add(m[1])
	}
	for _, m := range larkAtNameRe.FindAllStringSubmatch(body, LarkPreviewMaxMentions) {
		add(m[1])
	}
	return out
}

// LarkPreviewContentText reads the text of a `--content` JSON payload. Unlike LarkNestedText it never falls back
// to the raw string: content that is not a JSON object with a non-empty text field gets no preview.
func LarkPreviewContentText(content string) (string, bool) {
	var v struct {
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(content), &v) != nil {
		return "", false
	}
	text := strings.TrimSpace(v.Text)
	return text, text != ""
}

// LarkCLIMessageParts reads the text and target of a static `lark-cli im +messages-send|+messages-reply` call.
// ok is false for any other command, a dynamic ($) argument, or a body it cannot read as plain text.
func LarkCLIMessageParts(c LarkCall) (body, target string, ok bool) {
	var send bool
	switch c.Path {
	case "/im/+messages-send":
		send = true
	case "/im/+messages-reply":
	default:
		return "", "", false
	}
	for _, a := range c.Args {
		if strings.Contains(a, "$") {
			return "", "", false
		}
	}
	for _, name := range []string{"--text", "--markdown"} {
		if v := FlagValue(c.Args, name); v != "" {
			if body != "" {
				return "", "", false // two bodies: ambiguous
			}
			body = v
		}
	}
	if content := FlagValue(c.Args, "--content"); content != "" {
		if body != "" {
			return "", "", false
		}
		var ok bool
		if body, ok = LarkPreviewContentText(content); !ok {
			return "", "", false
		}
	}
	if HasUnsafeDisplay(body, true) {
		return "", "", false
	}
	if send {
		target = FlagValue(c.Args, "--chat-id")
		if user := FlagValue(c.Args, "--user-id"); user != "" {
			if target != "" {
				return "", "", false
			}
			target = user
		}
		if target == "" {
			return "", "", false
		}
	} else if FlagValue(c.Args, "--message-id") == "" {
		return "", "", false
	}
	return body, target, body != ""
}
