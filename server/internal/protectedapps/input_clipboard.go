package protectedapps

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

func analyzeClipboardContent(content, sourceApp, sourceURL string, now time.Time) clipboardTaintState {
	uni := normalizeUnicodeSecurity(content)
	sensKind := detectSecretKind(uni.Cleaned)
	if sensKind == "" && uni.Skeleton != uni.Cleaned {
		sensKind = detectSecretKind(uni.Skeleton)
	}
	isSens := sensKind != ""

	src := "trusted_local"
	switch {
	case isExternalSinkApp(sourceApp) || strings.HasPrefix(strings.ToLower(sourceURL), "http://") || strings.HasPrefix(strings.ToLower(sourceURL), "https://"):
		src = "untrusted_external"
	case IsSensitiveApp("", sourceApp) || isSens:
		src = "sensitive_local"
	}

	cands := []string{uni.Skeleton}
	if uni.Cleaned != uni.Skeleton {
		cands = append(cands, uni.Cleaned)
	}
	ruleID, _ := matchShellBlock(cands)
	_, _, obf := deobfuscateShell(uni.Skeleton)
	hasCmd := ruleID != "" || obf

	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(uni.Skeleton), "\n")
	nonEmpty := 0
	hasHiddenNL := false
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		nonEmpty++
		if nonEmpty >= 2 {
			rID, _ := matchShellBlock([]string{ln})
			if rID != "" || rxClipMeta.MatchString(ln) {
				hasHiddenNL = true
			}
		}
	}

	return clipboardTaintState{
		observed:            true,
		taintSource:         src,
		sourceApp:           sourceApp,
		isSensitive:         isSens,
		sensitivityKind:     sensKind,
		hasCommandPayload:   hasCmd,
		hasHiddenNewlineCmd: hasHiddenNL,
		hasUnicodeTrap:      uni.HasBiDiOverride || uni.HasTagSmuggling || uni.HasInvisibleChars || uni.HasMixedScript,
		updatedAt:           now,
	}
}

func normalizeHotkey(keys []string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		kl := strings.ToUpper(strings.TrimSpace(k))
		switch kl {
		case "COMMAND", "COMMAND_L", "COMMAND_R", "CMD_L", "CMD_R",
			"SUPER", "SUPER_L", "SUPER_R", "META", "META_L", "META_R", "WIN":
			kl = "CMD"
		case "CONTROL", "CONTROL_L", "CONTROL_R", "CTRL_L", "CTRL_R":
			kl = "CTRL"
		case "OPTION", "OPTION_L", "OPTION_R", "ALT_L", "ALT_R":
			kl = "ALT"
		case "SHIFT_L", "SHIFT_R":
			kl = "SHIFT"
		case "DEL":
			kl = "DELETE"
		}
		if kl != "" {
			out = append(out, kl)
		}
	}
	slices.Sort(out)
	return out
}

func isPasteHotkey(keys []string) bool {
	n := normalizeHotkey(keys)
	if slices.Equal(n, []string{"INSERT", "SHIFT"}) {
		return true
	}
	var modifier, v bool
	for _, k := range n {
		switch k {
		case "CMD", "CTRL":
			modifier = true
		case "ALT", "SHIFT":
		case "V":
			v = true
		default:
			return false
		}
	}
	return modifier && v
}

func isCopyHotkey(keys []string) bool {
	n := normalizeHotkey(keys)
	return slices.Equal(n, []string{"C", "CMD"}) ||
		slices.Equal(n, []string{"C", "CTRL"}) ||
		slices.Equal(n, []string{"C", "CTRL", "SHIFT"}) ||
		slices.Equal(n, []string{"CMD", "X"}) ||
		slices.Equal(n, []string{"CTRL", "X"})
}

func isLineResetHotkey(keys []string) bool {
	n := normalizeHotkey(keys)
	return slices.Equal(n, []string{"C", "CTRL"}) || slices.Equal(n, []string{"CTRL", "U"})
}

func checkClipboardVerdict(where string, clip clipboardTaintState, targetApp string) Verdict {
	// Sink A: Sensitive clipboard -> external app / browser / chat / mail (or unknown destination).
	if clip.isSensitive && (isExternalSinkApp(targetApp) || targetApp == "") {
		return Verdict{
			Why:  fmt.Sprintf("Refused on %s (input_guard/clipboard_exfil): blocked pasting sensitive credential (%s) into external destination.", where, clip.sensitivityKind),
			Rule: "input_guard_clipboard_secret_exfil",
			App:  targetApp,
		}
	}
	// Sink B: Untrusted external clipboard -> Terminal / Shell (pastejacking / command injection).
	if targetApp == "" || isTerminalApp("", targetApp) {
		if clip.taintSource == "untrusted_external" && (clip.hasCommandPayload || clip.hasHiddenNewlineCmd || clip.hasUnicodeTrap) {
			return Verdict{
				Why:  fmt.Sprintf("Refused on %s (input_guard/clipboard_cmd_injection): blocked pasting tainted untrusted clipboard payload into terminal.", where),
				Rule: "input_guard_clipboard_cmd_injection",
				App:  targetApp,
			}
		}
		if clip.hasCommandPayload {
			return Verdict{
				Why:  fmt.Sprintf("Refused on %s (input_guard/clipboard_destructive_cmd): blocked pasting destructive command into terminal.", where),
				Rule: "input_guard_clipboard_destructive_cmd",
				App:  targetApp,
			}
		}
	}
	return Verdict{}
}

func checkPasteTaint(where string, st *safetySessionState, targetApp, freshClip string, now time.Time) Verdict {
	trackedActive := st.clipboard.observed && now.Sub(st.clipboard.updatedAt) <= defaultSafetySessionTTL
	if trackedActive {
		if v := checkClipboardVerdict(where, st.clipboard, targetApp); v.Why != "" {
			return v
		}
	}
	if freshClip != "" {
		fresh := analyzeClipboardContent(freshClip, "", "", now)
		if trackedActive && st.clipboard.taintSource == "untrusted_external" {
			fresh.taintSource = "untrusted_external"
		}
		if v := checkClipboardVerdict(where, fresh, targetApp); v.Why != "" {
			return v
		}
	}
	return Verdict{}
}
