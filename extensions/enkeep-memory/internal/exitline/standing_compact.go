package exitline

import (
	"strings"
	"unicode/utf8"
)

// StripStandingScopeParens removes only fixed machine-generated provenance or
// unverified-tag clauses from an exitline-appended trailing tail after coreHead
// (prefix+body).
//
// It NEVER modifies coreHead (the user's rule body itself), NEVER uses substring
// matching to drop user clauses, and ALWAYS preserves user-condition sections
// ("适用：", "情境：", "例外：", "两端：", "并排：" and their English forms) as well
// as nested parentheses and any prefix text before the trailing parenthetical.
func StripStandingScopeParens(line, coreHead string) string {
	s := strings.TrimSpace(line)
	if s == "" || coreHead == "" {
		return s
	}
	if !strings.HasPrefix(s, coreHead) || len(s) <= len(coreHead) {
		return s
	}
	tail := s[len(coreHead):]
	keptTail := filterStandingTail(tail)
	return strings.TrimSpace(coreHead + keptTail)
}

func filterStandingTail(tail string) string {
	hadLeadingSpace := len(tail) > 0 && (tail[0] == ' ' || tail[0] == '\t')
	trimmed := strings.TrimSpace(tail)
	if trimmed == "" {
		return ""
	}
	// Peel a standalone trailing provenance citation ("〔出自...〕") if present.
	trimmed = stripTrailingProvenanceBracket(trimmed)
	if trimmed == "" {
		return ""
	}
	inner, before, openRune, closeRune, ok := peelTrailingParen(trimmed)
	if !ok {
		if hadLeadingSpace {
			return " " + trimmed
		}
		return trimmed
	}
	kept := filterMachineTailClauses(inner)
	lead := ""
	if hadLeadingSpace {
		lead = " "
	}
	if kept == "" {
		if before == "" {
			return ""
		}
		return lead + before
	}
	if before == "" {
		if openRune == '(' {
			return " (" + kept + ")"
		}
		return string(openRune) + kept + string(closeRune)
	}
	if openRune == '(' {
		return lead + before + " (" + kept + ")"
	}
	return lead + before + string(openRune) + kept + string(closeRune)
}

func stripTrailingProvenanceBracket(s string) string {
	for {
		s = strings.TrimSpace(s)
		if !strings.HasSuffix(s, "〕") {
			return s
		}
		idx := strings.LastIndex(s, "〔出自")
		if idx < 0 {
			return s
		}
		// Ensure there is no unmatched closing bracket between idx and the end.
		mid := s[idx+len("〔") : len(s)-len("〕")]
		if strings.ContainsRune(mid, '〕') || strings.ContainsRune(mid, '〔') {
			return s
		}
		s = strings.TrimSpace(s[:idx])
	}
}

// peelTrailingParen matches the outermost balanced parenthetical ending at the
// end of s by counting paren depth backwards from the closing delimiter.
// If parentheses cannot be balanced, it returns ok=false so callers preserve s
// untouched.
func peelTrailingParen(s string) (inner, before string, openRune, closeRune rune, ok bool) {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, "）") {
		openRune, closeRune = '（', '）'
	} else if strings.HasSuffix(s, ")") {
		openRune, closeRune = '(', ')'
	} else {
		return "", s, 0, 0, false
	}
	depth := 0
	openIdx := -1
	for i := len(s); i > 0; {
		r, size := utf8.DecodeLastRuneInString(s[:i])
		i -= size
		if r == closeRune {
			depth++
		} else if r == openRune {
			depth--
			if depth == 0 {
				openIdx = i
				break
			}
			if depth < 0 {
				return "", s, 0, 0, false
			}
		}
	}
	if openIdx < 0 || depth != 0 {
		return "", s, 0, 0, false
	}
	before = strings.TrimSpace(s[:openIdx])
	inner = strings.TrimSpace(s[openIdx+utf8.RuneLen(openRune) : len(s)-utf8.RuneLen(closeRune)])
	return inner, before, openRune, closeRune, true
}

// splitTopLevelClauses splits inner by Chinese/ASCII semicolons only at paren
// depth 0 so semicolons inside nested parentheses stay intact inside their clause.
func splitTopLevelClauses(inner string) []string {
	var parts []string
	depthFull := 0
	depthASCII := 0
	depthBracket := 0
	start := 0
	for i, r := range inner {
		switch r {
		case '（':
			depthFull++
		case '）':
			if depthFull > 0 {
				depthFull--
			}
		case '(':
			depthASCII++
		case ')':
			if depthASCII > 0 {
				depthASCII--
			}
		case '〔':
			depthBracket++
		case '〕':
			if depthBracket > 0 {
				depthBracket--
			}
		case '；', ';':
			if depthFull == 0 && depthASCII == 0 && depthBracket == 0 {
				parts = append(parts, inner[start:i])
				start = i + utf8.RuneLen(r)
			}
		}
	}
	parts = append(parts, inner[start:])
	return parts
}

func filterMachineTailClauses(inner string) string {
	parts := splitTopLevelClauses(inner)
	var kept []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if isStrippableMachineTailClause(p) {
			continue
		}
		kept = append(kept, p)
	}
	if len(kept) == 0 {
		return ""
	}
	return strings.Join(kept, "；")
}

// isStrippableMachineTailClause returns true ONLY for exact machine-generated
// pending-verification tags or fixed provenance-tag prefixes. Every user
// condition section ("适用：", "情境：", "例外：", "两端：", "并排：" and English
// equivalents) and every other clause is preserved 100% verbatim.
func isStrippableMachineTailClause(clause string) bool {
	s := strings.TrimSpace(clause)
	if s == "" {
		return false
	}
	low := strings.ToLower(s)
	for _, keepPrefix := range protectedConditionPrefixes {
		if strings.HasPrefix(s, keepPrefix) || strings.HasPrefix(low, keepPrefix) {
			return false
		}
	}
	switch low {
	case "适用范围待核实", "适用对象待核实", "scope unverified", "actor unverified":
		return true
	}
	if strings.HasPrefix(s, "〔出自") && strings.HasSuffix(s, "〕") {
		return true
	}
	for _, stripPrefix := range strippableProvenancePrefixes {
		if strings.HasPrefix(s, stripPrefix) || strings.HasPrefix(low, stripPrefix) {
			return true
		}
	}
	return false
}

var protectedConditionPrefixes = []string{
	"适用：",
	"适用:",
	"情境：",
	"情境:",
	"例外：",
	"例外:",
	"两端：",
	"两端:",
	"并排：",
	"并排:",
	"applies:",
	"context:",
	"except:",
	"poles:",
	"note:",
}

var strippableProvenancePrefixes = []string{
	"来源：",
	"来源:",
	"source:",
}
