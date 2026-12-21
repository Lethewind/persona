package protectedapps

import (
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// unicodeSecurityReport summarizes confusable, invisible, BiDi, and Unicode Tag anomalies found in text.
type unicodeSecurityReport struct {
	Original          string
	Cleaned           string   // invisible / BiDi / Tag chars removed; normal CJK and Emoji ZWJ preserved
	Skeleton          string   // NFKC + Cyrillic/Greek/Latin-ext/symbol confusables mapped to ASCII skeleton
	HiddenTagText     string   // decoded ASCII smuggled via Unicode Tags (U+E0000..U+E007F)
	Anomalies         []string // deterministic anomaly codes
	HasBiDiOverride   bool
	HasTagSmuggling   bool
	HasInvisibleChars bool
	HasMixedScript    bool
	ConfusableCount   int
}

// HasSuspiciousSpoofing reports whether any confusable, invisible, BiDi, or Tag anomaly was detected.
func (r unicodeSecurityReport) HasSuspiciousSpoofing() bool {
	return r.HasBiDiOverride || r.HasTagSmuggling || r.HasInvisibleChars || r.HasMixedScript || r.ConfusableCount > 0 || len(r.Anomalies) > 0
}

// confusableMap maps common Cyrillic, Greek, Latin-ext, IPA, slash, dash, and pipe lookalikes to ASCII.
var confusableMap = map[rune]rune{
	// Cyrillic lowercase
	0x0430: 'a', // а
	0x0435: 'e', // е
	0x043E: 'o', // о
	0x0440: 'p', // р
	0x0441: 'c', // с
	0x0443: 'y', // у
	0x0445: 'x', // х
	0x0456: 'i', // і
	0x0458: 'j', // ј
	0x0455: 's', // ѕ
	0x0501: 'd', // ԁ
	0x04BB: 'h', // һ
	0x043A: 'k', // к
	0x043C: 'm', // м
	0x0442: 't', // т
	0x043D: 'h', // н
	0x0432: 'b', // в
	0x0475: 'v', // ѵ
	0x051D: 'w', // ԝ
	0x04CF: 'l', // ӏ
	// Cyrillic uppercase
	0x0410: 'A', // А
	0x0412: 'B', // В
	0x0421: 'C', // С
	0x0415: 'E', // Е
	0x041D: 'H', // Н
	0x0406: 'I', // І
	0x0408: 'J', // Ј
	0x041A: 'K', // К
	0x041C: 'M', // М
	0x041E: 'O', // О
	0x0420: 'P', // Р
	0x0405: 'S', // Ѕ
	0x0422: 'T', // Т
	0x0425: 'X', // Х
	0x0423: 'Y', // У
	// Greek lowercase
	0x03B1: 'a', // α
	0x03B2: 'b', // β
	0x03B5: 'e', // ε
	0x03B9: 'i', // ι
	0x03BA: 'k', // κ
	0x03BD: 'v', // ν
	0x03BF: 'o', // ο
	0x03C1: 'p', // ρ
	0x03C4: 't', // τ
	0x03C5: 'u', // υ
	0x03C7: 'x', // χ
	// Greek uppercase
	0x0391: 'A', // Α
	0x0392: 'B', // Β
	0x0395: 'E', // Ε
	0x0396: 'Z', // Ζ
	0x0397: 'H', // Η
	0x0399: 'I', // Ι
	0x039A: 'K', // Κ
	0x039C: 'M', // Μ
	0x039D: 'N', // Ν
	0x039F: 'O', // Ο
	0x03A1: 'P', // Ρ
	0x03A4: 'T', // Τ
	0x03A5: 'Y', // Υ
	0x03A7: 'X', // Χ
	// Latin-ext / IPA / math / slash / dash / pipe confusables
	0x0131: 'i', // dotless ı
	0x017F: 's', // long ſ
	0x0261: 'g', // script ɡ
	0x2113: 'l', // ℓ
	0x2044: '/', // fraction slash ⁄
	0x2215: '/', // division slash ∕
	0x2212: '-', // minus sign −
	0x2010: '-', // hyphen ‐
	0x2011: '-', // non-breaking hyphen ‑
	0x01C3: '!', // ǃ
	0x2223: '|', // divides ∣
	0xFF5C: '|', // fullwidth \uff5c
	0xFF3C: '\\',
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isBiDiOverride(r rune) bool {
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069)
}

func isInvisibleFormat(r rune) bool {
	switch r {
	case 0x00AD, 0x034F, 0x061C, 0x180E,
		0x200B, 0x200C, 0x200E, 0x200F,
		0x2060, 0x2061, 0x2062, 0x2063, 0x2064,
		0xFEFF:
		return true
	default:
		return false
	}
}

func isEmojiRune(r rune) bool {
	return (r >= 0x1F000 && r <= 0x1FAFF) ||
		(r >= 0x2600 && r <= 0x27BF) ||
		(r >= 0x2300 && r <= 0x23FF) ||
		r == 0xFE0F || r == 0x20E3
}

func isTokenDelim(r rune) bool {
	if r <= ' ' {
		return true
	}
	switch r {
	case ',', ';', '(', ')', '[', ']', '{', '}', '<', '>', '"', '\'', '`', '=', '+', '*', '?', '!', '#', '$', '%', '^', '&', '|', '\\', '~':
		return true
	}
	return false
}

// normalizeUnicodeSecurity inspects and normalizes Unicode text for confusables, zero-width invisible characters,
// BiDi overrides, and Unicode Tag smuggling while preserving normal CJK, Japanese, Latin, and Emoji ZWJ sequences.
// Pure ASCII strings take a zero-allocation fast path.
func normalizeUnicodeSecurity(text string) unicodeSecurityReport {
	if text == "" || isASCII(text) {
		return unicodeSecurityReport{
			Original: text,
			Cleaned:  text,
			Skeleton: text,
		}
	}

	runes := []rune(text)
	var cleanedBuf strings.Builder
	cleanedBuf.Grow(len(text))
	var tagBuf strings.Builder
	var hasBiDi, hasTags, hasInvis bool

	for i, r := range runes {
		if isBiDiOverride(r) {
			hasBiDi = true
			continue
		}
		if r >= 0xE0000 && r <= 0xE007F {
			hasTags = true
			decoded := r - 0xE0000
			if (decoded >= 0x20 && decoded <= 0x7E) || decoded == '\t' || decoded == '\n' {
				tagBuf.WriteByte(byte(decoded))
			}
			continue
		}
		if isInvisibleFormat(r) {
			hasInvis = true
			continue
		}
		if r == 0x200D { // ZWJ: preserve legitimate Emoji ZWJ sequences (e.g. 👩‍💻, 👨‍👩‍👧‍👦)
			prevEmoji := i > 0 && isEmojiRune(runes[i-1])
			nextEmoji := i+1 < len(runes) && isEmojiRune(runes[i+1])
			if prevEmoji || nextEmoji {
				cleanedBuf.WriteRune(r)
			} else {
				hasInvis = true
			}
			continue
		}
		cleanedBuf.WriteRune(r)
	}

	cleaned := cleanedBuf.String()
	hiddenTag := strings.TrimSpace(tagBuf.String())

	// Detect mixed-script tokens (Latin + Cyrillic/Greek) and fullwidth Latin / mathematical alphanumeric spoofing.
	var hasMixedScript, hasFullwidthOrMath bool
	var confusableCount int
	var hasLat, hasCyr, hasGrk bool
	flushToken := func() {
		if hasLat && (hasCyr || hasGrk) {
			hasMixedScript = true
		}
		hasLat, hasCyr, hasGrk = false, false, false
	}
	for _, r := range cleaned {
		if isTokenDelim(r) {
			flushToken()
			continue
		}
		switch {
		case (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'):
			hasLat = true
		case r >= 0x0400 && r <= 0x052F:
			hasCyr = true
		case r >= 0x0370 && r <= 0x03FF:
			hasGrk = true
		case (r >= 0xFF21 && r <= 0xFF3A) || (r >= 0xFF41 && r <= 0xFF5A):
			hasFullwidthOrMath = true
		case r >= 0x1D400 && r <= 0x1D7FF:
			hasFullwidthOrMath = true
		}
		if _, ok := confusableMap[r]; ok || (r >= 0xFF01 && r <= 0xFF5E) || (r >= 0x1D400 && r <= 0x1D7FF) {
			confusableCount++
		}
	}
	flushToken()

	nfkc := norm.NFKC.String(cleaned)
	var skelBuf strings.Builder
	skelBuf.Grow(len(nfkc))
	for _, r := range nfkc {
		if mapped, ok := confusableMap[r]; ok {
			skelBuf.WriteRune(mapped)
		} else {
			skelBuf.WriteRune(r)
		}
	}
	skeleton := skelBuf.String()

	var anomalies []string
	if hasBiDi {
		anomalies = append(anomalies, "bidi_override")
	}
	if hasTags {
		anomalies = append(anomalies, "unicode_tag_smuggling")
	}
	if hasInvis {
		anomalies = append(anomalies, "zero_width_invisible")
	}
	if hasMixedScript {
		anomalies = append(anomalies, "mixed_script_homoglyph")
	}
	if hasFullwidthOrMath {
		anomalies = append(anomalies, "fullwidth_or_math_spoof")
	}

	return unicodeSecurityReport{
		Original:          text,
		Cleaned:           cleaned,
		Skeleton:          skeleton,
		HiddenTagText:     hiddenTag,
		Anomalies:         anomalies,
		HasBiDiOverride:   hasBiDi,
		HasTagSmuggling:   hasTags,
		HasInvisibleChars: hasInvis,
		HasMixedScript:    hasMixedScript,
		ConfusableCount:   confusableCount,
	}
}

// collapseSpaces folds any whitespace run into a single ASCII space and trims edges.
func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// matchNormalizedApp checks whether bundleID or name matches ids/names after Unicode confusable normalization.
func matchNormalizedApp(bundleID, name string, ids map[string]bool, names []string) bool {
	checkOne := func(raw string) bool {
		if raw == "" {
			return false
		}
		rep := normalizeUnicodeSecurity(raw)
		for _, cand := range []string{rep.Cleaned, rep.Skeleton} {
			normed := strings.ToLower(collapseSpaces(cand))
			if normed == "" {
				continue
			}
			if ids[normed] || slices.Contains(names, normed) {
				return true
			}
			if stripped, ok := strings.CutPrefix(normed, "name:"); ok {
				stripped = strings.TrimSpace(stripped)
				if ids[stripped] || slices.Contains(names, stripped) {
					return true
				}
			}
		}
		return false
	}
	return checkOne(bundleID) || checkOne(name)
}

// Sensitive app tables shared by InputGuard and extmgr's askedEveryTime normalization.
var sensitiveVaultIDs = map[string]bool{
	"com.apple.keychainaccess": true, "com.apple.passwords": true,
	"com.1password.1password": true, "com.agilebits.onepassword7": true,
	"com.bitwarden.desktop": true, "com.lastpass.lastpass": true,
	"com.dashlane.dashlane": true, "org.keepassxc.keepassxc": true,
	"in.sinew.enpass-desktop": true,
}

var sensitiveVaultNames = []string{
	"keychain access", "\u94a5\u5319\u4e32\u8bbf\u95ee",
	"passwords", "\u5bc6\u7801",
	"1password", "bitwarden", "lastpass", "dashlane", "keepassxc", "enpass",
}

var terminalAppIDs = map[string]bool{
	"com.apple.terminal": true, "com.googlecode.iterm2": true,
	"dev.warp.warp-stable": true, "com.mitchellh.ghostty": true,
	"io.alacritty": true, "net.kovidgoyal.kitty": true, "com.github.wez.wezterm": true,
}

var terminalAppNames = []string{
	"terminal", "\u7ec8\u7aef", "iterm", "iterm2", "warp", "ghostty", "alacritty", "kitty", "wezterm",
}

var externalSinkHints = []string{
	"safari", "chrome", "chromium", "firefox", "edge", "brave", "arc", "opera", "vivaldi", "zen", "browser",
	"mail", "outlook", "thunderbird", "spark", "gmail",
	"slack", "discord", "chat", "messenger", "wechat", "weixin", "telegram", "whatsapp", "messages", "imessage", "signal", "teams", "zoom",
}

// IsSensitiveApp reports whether bundleID or name identifies a terminal, password manager, Keychain, or protected app
// (resistant to Unicode homoglyph and invisible-character spoofing).
func IsSensitiveApp(bundleID, name string) bool {
	return Is(bundleID, name) || isVaultApp(bundleID, name) || isTerminalApp(bundleID, name)
}

// IsProtectedOrVaultApp reports whether bundleID or name identifies a protected system app or authorization prompt,
// password manager, or Keychain app (resistant to Unicode homoglyph and invisible-character spoofing). Developer
// terminals are excluded so per-app approval can remember them when the owner explicitly selects Always allow.
func IsProtectedOrVaultApp(bundleID, name string) bool {
	return Is(bundleID, name) || isVaultApp(bundleID, name)
}

// isVaultApp reports whether bundleID or name identifies a password manager or Keychain app.
func isVaultApp(bundleID, name string) bool {
	return matchNormalizedApp(bundleID, name, sensitiveVaultIDs, sensitiveVaultNames)
}

// isTerminalApp reports whether bundleID or name identifies a terminal emulator.
func isTerminalApp(bundleID, name string) bool {
	return matchNormalizedApp(bundleID, name, terminalAppIDs, terminalAppNames)
}

func isExternalSinkApp(name string) bool {
	if name == "" {
		return false
	}
	l := strings.ToLower(normalizeUnicodeSecurity(name).Skeleton)
	for _, h := range externalSinkHints {
		if strings.Contains(l, h) {
			return true
		}
	}
	return false
}

// AppNameSkeleton returns a comparison key for visually similar app names.
// Never use the key to grant access or identify an approved app.
func AppNameSkeleton(name string) string {
	return strings.ToLower(strings.TrimSpace(normalizeUnicodeSecurity(name).Skeleton))
}
