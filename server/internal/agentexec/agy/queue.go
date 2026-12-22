package agy

import (
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Antigravity CLI (agy) buffers follow-up prompts typed while busy in TUI
// memory and draws them above the prompt as `<preview>... (alt+m to send
// immediately)` without writing USER_INPUT to transcript.jsonl until consumed
// (#14871). This file holds the pure queue-text normalization and preview
// matching rules shared by the node queue book and its tests.

// AttachedImagesBlockRE strips Persona's attached_images block when comparing
// a TUI preview to the full prompt text.
var AttachedImagesBlockRE = lazyre.New(`(?s)<attached_images>.*?</attached_images>`)

// NormalizeQueueText removes the attached-images block and collapses whitespace
// for comparison.
func NormalizeQueueText(s string) string {
	s = AttachedImagesBlockRE.ReplaceAllString(s, " ")
	s = compat.CleanAgyUserText(s)
	return strings.Join(strings.Fields(s), " ")
}

// PreviewMatchesText reports whether a TUI queue preview (possibly truncated
// with "..." or "…") represents fullText.
func PreviewMatchesText(preview, fullText string) bool {
	p := strings.TrimSpace(preview)
	p = strings.TrimSuffix(p, "...")
	p = strings.TrimSuffix(p, "…")
	p = strings.Join(strings.Fields(p), " ")
	if p == "" {
		return false
	}
	full := NormalizeQueueText(fullText)
	if full == "" {
		return false
	}
	lp, lf := strings.ToLower(p), strings.ToLower(full)
	return strings.HasPrefix(lf, lp) || strings.Contains(lf, lp)
}

// ScreenShowsQueued reports whether any screen line matches text, or (when no
// line matched and beforeCount is non-negative) the screen gained lines.
func ScreenShowsQueued(lines []string, text string, beforeCount int) bool {
	if len(lines) == 0 {
		return false
	}
	for _, line := range lines {
		if PreviewMatchesText(line, text) {
			return true
		}
	}
	return beforeCount >= 0 && len(lines) > beforeCount
}

// CombineItems extracts each tracked item's text and merges it with screen previews.
func CombineItems[T any](items []T, screenQueued []string, textOf func(T) string) []string {
	texts := make([]string, len(items))
	for i, item := range items {
		texts[i] = textOf(item)
	}
	return CombineQueued(texts, screenQueued)
}

// CombineQueued merges tracked full prompts with screen previews, dropping
// screen previews already represented by a tracked prompt.
func CombineQueued(tracked []string, screenQueued []string) []string {
	if len(tracked) == 0 && len(screenQueued) == 0 {
		return nil
	}
	out := make([]string, 0, len(tracked)+len(screenQueued))
	usedScreen := make([]bool, len(screenQueued))
	for _, item := range tracked {
		out = append(out, item)
		for i, preview := range screenQueued {
			if !usedScreen[i] && PreviewMatchesText(preview, item) {
				usedScreen[i] = true
				break
			}
		}
	}
	for i, preview := range screenQueued {
		if !usedScreen[i] {
			out = append(out, preview)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
