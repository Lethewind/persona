package entry

import (
	"regexp"
	"strings"
)

var (
	// urlOrEmailStripRe removes URLs and email addresses before scanning for local
	// file or KB source references so public web links and addresses never trigger
	// false retired-source matches.
	urlOrEmailStripRe = regexp.MustCompile(`(?i)\b(?:https?://\S+|mailto:\S+|[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,})\b`)

	// kbRefTokenRe matches canonical knowledge-base references (e.g. docs/guide-1,
	// notes/archive-2, recordings/rec-3, kb:legacy-doc).
	kbRefTokenRe = regexp.MustCompile(`(?i)(?:^|[\s(\[{"'` + "`" + `，。；：、（）【】《》])((?:docs|notes|meetings|recordings|chats)/[a-z0-9][a-z0-9._/-]{0,120}|kb:[a-z0-9][a-z0-9._:/-]{0,120})`)

	// filePathTokenRe matches relative, home, or absolute file paths and standalone
	// filenames carrying a known document/config/code extension (e.g. docs/old.md,
	// ~/workspace/plan.yaml, /etc/app.conf, LEGACY_GUIDE.md).
	filePathTokenRe = regexp.MustCompile(`(?i)(?:^|[\s(\[{"'` + "`" + `，。；：、（）【】《》])((?:~?/(?:[a-z0-9._-]+/)+|[a-z0-9._-]+/(?:[a-z0-9._-]+/)*|\./)?[a-z0-9][a-z0-9._-]*\.(?:md|txt|json|jsonl|ya?ml|toml|csv|tsv|sh|py|go|ts|js|sql|conf|cfg|ini|env|xml|pdf|docx|xlsx))(?:$|[\s)\]}"'` + "`" + `.,;:!?，。；：、（）【】《》])`)
)

// RetiredSourceIndex holds a pre-normalized lookup set of explicitly retired
// source references (entries mapped to false in activeSources) so callers can
// scan many candidates in O(tokens) per candidate without rebuilding maps.
type RetiredSourceIndex struct {
	retired map[string]bool
}

// NewRetiredSourceIndex builds a pass-scoped index of explicitly retired source
// references from activeSources. Only entries explicitly mapped to false are
// treated as retired; entries mapped to true and unknown/unregistered paths
// (such as README.md or scripts/ci.sh) are never treated as retired.
//
// Matching checks exact lowercase normalized paths and leading "./" or "/"
// stripped forms. Returns nil when no explicitly retired sources exist.
func NewRetiredSourceIndex(activeSources map[string]bool) *RetiredSourceIndex {
	if len(activeSources) == 0 {
		return nil
	}
	var retired map[string]bool
	for raw, active := range activeSources {
		if active {
			continue
		}
		for _, k := range normalizedSourceKeys(raw) {
			if retired == nil {
				retired = make(map[string]bool, 8)
			}
			retired[k] = true
		}
	}
	if len(retired) == 0 {
		return nil
	}
	return &RetiredSourceIndex{retired: retired}
}

// Match reports whether text references any source explicitly recorded as
// retired in idx. Unknown or unregistered paths always pass.
func (idx *RetiredSourceIndex) Match(text string) (string, bool) {
	if idx == nil || len(idx.retired) == 0 || strings.TrimSpace(text) == "" {
		return "", false
	}
	refs := extractSourceRefTokens(text)
	if len(refs) == 0 {
		return "", false
	}
	for _, ref := range refs {
		for _, k := range normalizedSourceKeys(ref) {
			if idx.retired[k] {
				return ref, true
			}
		}
	}
	return "", false
}

// HasRetiredSourceRef checks whether text explicitly references a file path or KB
// source ref that is explicitly marked retired (false) in activeSources.
//
// It is completely generic and never hardcodes personal filenames or private paths.
// When activeSources is nil or contains no false entries, it returns ("", false).
// Unknown/unregistered paths (such as README.md or scripts/ci.sh) are always allowed.
func HasRetiredSourceRef(text string, activeSources map[string]bool) (string, bool) {
	return NewRetiredSourceIndex(activeSources).Match(text)
}

func extractSourceRefTokens(text string) []string {
	cleaned := urlOrEmailStripRe.ReplaceAllString(text, " ")
	var out []string
	seen := make(map[string]bool)
	add := func(tok string) {
		tok = strings.TrimRight(strings.TrimSpace(tok), ".,;:!?)]}\"'`")
		if tok == "" {
			return
		}
		low := strings.ToLower(tok)
		if seen[low] {
			return
		}
		seen[low] = true
		out = append(out, tok)
	}
	for _, m := range kbRefTokenRe.FindAllStringSubmatch(cleaned, -1) {
		if len(m) >= 2 {
			add(m[1])
		}
	}
	for _, m := range filePathTokenRe.FindAllStringSubmatch(cleaned, -1) {
		if len(m) >= 2 {
			add(m[1])
		}
	}
	return out
}

func normalizedSourceKeys(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	low := strings.ToLower(s)
	keys := []string{low}
	trimmed := strings.TrimPrefix(low, "./")
	trimmed = strings.TrimPrefix(trimmed, "/")
	if trimmed != "" && trimmed != low {
		keys = append(keys, trimmed)
	}
	return keys
}
