package larkgate

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// W10-1d2 property tests for the relocated pure gate rules. They are fully
// deterministic: no filesystem, network, clock or sleeping timers. The properties
// pin the security invariants the hand-written boundary tables also exercise,
// so a one-line weakening of a cap, normalization or route rule turns a
// generated case red.

// TestRapidPreviewBodyTruncationInvariants covers message-body normalization:
// CRLF/CR are canonicalized to LF, trimming is stable, the returned body never
// exceeds the requested rune cap, and the truncated flag is exact.
func TestRapidPreviewBodyTruncationInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Include Unicode, CRLF/CR line endings and whitespace so rune, not byte,
		// counting is exercised.
		alphabet := []rune("abcXYZ 中文字符\n\r\t🙂@_-.")
		runes := rapid.SliceOfN(rapid.SampledFrom(alphabet), 0, 200).Draw(t, "runes")
		body := string(runes)
		cap := rapid.IntRange(1, 120).Draw(t, "cap")

		got, truncated := LarkPreviewBody(body, cap)

		if len([]rune(got)) > cap {
			t.Fatalf("preview body runes %d exceed cap %d", len([]rune(got)), cap)
		}
		if strings.ContainsRune(got, '\r') {
			t.Fatalf("preview body still contains CR: %q", got)
		}
		// Trimming happens before the rune cut; an exact cap cut can itself end
		// on whitespace, so the trim invariant applies only to untruncated output.
		if !truncated && got != strings.TrimSpace(got) {
			t.Fatalf("untruncated preview body is not trimmed: %q", got)
		}
		canonical := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n"))
		wantTrunc := len([]rune(canonical)) > cap
		if truncated != wantTrunc {
			t.Fatalf("truncated=%v want %v for body=%q cap=%d", truncated, wantTrunc, body, cap)
		}
		// The result equals cutting the canonical trimmed body to the cap; a
		// cut ending in whitespace is trimmed on a subsequent pass and then
		// converges, so two passes never change the text after the second.
		wantBody, wantTrunc := LarkPreviewBody(canonical, cap)
		if got != wantBody || truncated != wantTrunc {
			t.Fatalf("preview disagrees with canonical cut: got %q/%v want %q/%v", got, truncated, wantBody, wantTrunc)
		}
		once, _ := LarkPreviewBody(got, cap)
		twice, _ := LarkPreviewBody(once, cap)
		if once != twice {
			t.Fatalf("preview did not converge: %q -> %q -> %q", got, once, twice)
		}
	})
}

// TestRapidPreviewMentionsBoundAndDedup covers mention extraction: at most the
// global chip cap, each label within the rune bound, and no duplicates.
func TestRapidPreviewMentionsBoundAndDedup(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		labels := rapid.SliceOfN(rapid.StringMatching(`[A-Za-z0-9_-]{0,40}`), 0, 60).Draw(t, "labels")
		bodyParts := rapid.SliceOfN(rapid.StringMatching(`(?:@[A-Za-z0-9_.\-]{1,30}|<at user_id="ou_[a-z0-9]+">[A-Za-z]{1,20}</at>|[^@<]{0,12})`), 0, 40).Draw(t, "parts")
		body := strings.Join(bodyParts, " ")

		got := LarkPreviewMentions(labels, body)

		if len(got) > LarkPreviewMaxMentions {
			t.Fatalf("mentions %d exceed cap %d", len(got), LarkPreviewMaxMentions)
		}
		seen := map[string]bool{}
		for _, m := range got {
			if len([]rune(m)) > LarkPreviewMaxMentionRunes {
				t.Fatalf("mention %q exceeds %d runes", m, LarkPreviewMaxMentionRunes)
			}
			if seen[m] {
				t.Fatalf("duplicate mention %q", m)
			}
			seen[m] = true
			if strings.HasPrefix(m, "@") {
				t.Fatalf("mention retained leading @: %q", m)
			}
		}
	})
}

// TestRapidRouteBoundaryNormalization covers the outbound route hard boundary:
// stripping query/fragment and decode layers must keep a known outbound route
// classified, and normalization converges/idempotently.
func TestRapidRouteBoundaryNormalization(t *testing.T) {
	w10d2WireModuleGate()
	rapid.Check(t, func(t *rapid.T) {
		outbound := rapid.SampledFrom([]string{
			"/im/messages",
			"/im/+messages-send",
			"/open-apis/im/v1/messages",
			"/im/messages/om_1/replies",
			"/mail/send",
		}).Draw(t, "route")
		suffix := rapid.SampledFrom([]string{"", "?x=1", "#frag", "?a=b#c"}).Draw(t, "suffix")
		encoded := rapid.Bool().Draw(t, "encoded")
		route := outbound + suffix
		if encoded {
			route = strings.ReplaceAll(route, "messages", "m%65ssages")
		}

		stripped := LarkStripRouteQuery(route)
		if strings.ContainsAny(stripped, "?#") {
			t.Fatalf("query/fragment not stripped from %q -> %q", route, stripped)
		}
		if LarkStripRouteQuery(stripped) != stripped {
			t.Fatalf("strip not idempotent: %q -> %q", stripped, LarkStripRouteQuery(stripped))
		}
		decoded := LarkDecodeBoundaryRoute(route)
		d2 := LarkDecodeBoundaryRoute(decoded)
		d3 := LarkDecodeBoundaryRoute(d2)
		if d2 != d3 {
			t.Fatalf("decode did not converge: %q -> %q -> %q -> %q", route, decoded, d2, d3)
		}
		// The normalization used for the hard boundary must still classify a
		// known outbound route as outbound after stripping/decoding. The module
		// taxonomy matches lark-cli shortcut routes under method "CLI".
		method := "POST"
		if strings.Contains(outbound, "+") {
			method = "CLI"
		}
		if !LarkRouteIsOutbound(method, stripped) && !LarkRouteIsOutbound(method, decoded) {
			t.Fatalf("outbound route lost its boundary after normalization: method=%s %q stripped=%q decoded=%q", method, route, stripped, decoded)
		}
	})
}

// TestRapidUsageLineFilterGrammar covers the usage-pipeline grammar: a line
// filter accepts only head/tail with a literal non-negative count.
func TestRapidUsageLineFilterGrammar(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tool := rapid.SampledFrom([]string{"head", "tail", "grep", "sed"}).Draw(t, "tool")
		count := rapid.StringMatching(`[0-9]{0,4}`).Draw(t, "count")
		shape := rapid.IntRange(0, 2).Draw(t, "shape")
		words := []string{tool}
		switch shape {
		case 0:
			if count != "" {
				words = append(words, "-n"+count)
			}
		case 1:
			if count != "" {
				words = append(words, "-n", count)
			}
		case 2:
			if count != "" {
				words = append(words, "-"+count)
			}
		}
		got := GateUsageLineFilter(words)
		want := tool == "head" || tool == "tail"
		if count == "" && len(words) > 1 {
			want = false
		}
		if len(words) == 3 && words[1] == "-n" && count == "" {
			want = false
		}
		if got != want {
			t.Fatalf("GateUsageLineFilter(%v) = %v, want %v", words, got, want)
		}
	})
}

// TestRapidVerdictEligibilityExactlyOneCall pins the display-only eligibility
// predicate against structurally generated verdicts.
func TestRapidVerdictEligibilityExactlyOneCall(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		calls := rapid.IntRange(0, 3).Draw(t, "calls")
		v := LarkVerdict{Calls: make([]LarkCall, calls)}
		v.Other = rapid.Bool().Draw(t, "other")
		v.Unsure = rapid.Bool().Draw(t, "unsure")
		v.Unparsed = rapid.Bool().Draw(t, "unparsed")
		v.Unknown = rapid.Bool().Draw(t, "unknown")
		v.Dynamic = rapid.Bool().Draw(t, "dynamic")
		v.NonCallMentionsGateOrCLI = rapid.Bool().Draw(t, "nonCallMention")
		v.ExecutableEnv = rapid.Bool().Draw(t, "executableEnv")
		v.Deny = rapid.SampledFrom([]string{"", "denied"}).Draw(t, "deny")
		v.Unread = rapid.SliceOfN(rapid.IntRange(0, 3), 0, 2).Draw(t, "unread")

		got := LarkPreviewVerdictEligible(v)
		want := calls == 1 && v.Deny == "" && !v.Other && !v.Unsure && !v.Unparsed && !v.Unknown && !v.Dynamic &&
			len(v.Unread) == 0 && !v.NonCallMentionsGateOrCLI && !v.ExecutableEnv
		if got != want {
			t.Fatalf("eligibility = %v, want %v for verdict %+v", got, want, v)
		}
	})
}
