package compat

import (
	"strings"
	"testing"
	"time"
)

func TestCleanAgyUserTextFusedAndNestedSnapshots(t *testing.T) {
	const (
		label         = "Content of persona-context:///snapshot.txt:\n"
		context       = "<persona-context>\nAttached context\n</persona-context>"
		recovery      = "<persona-context kind=\"compaction-recovery\" checkpoint=\"cp-1\">\nEarlier work, summarized\n</persona-context>"
		attached      = "<attached_images>\n/tmp/photo.png\n</attached_images>"
		refusedNotice = "[1 attached picture was incomplete or damaged and not sent; tell the user and go on without it]"
	)
	names := ContextNames()
	legacyCtx, canonicalCtx := names[0], names[1]
	multiContext := strings.Join([]string{
		"<persona-context>\n<snapshot>state</snapshot>\n</persona-context>",
		"<persona-context>\n<persona-context kind=\"context\" title=\"Interject\" url=\"\">\nRespond briefly.\n</persona-context>\n</persona-context>",
	}, "\n\n")
	nestedBlank := "<persona-context>\nHeader\n<persona-context kind=\"note\">inner</persona-context>\n\nSnapshot detail\n</persona-context>"
	wrap := func(inner string) string {
		return "<USER_REQUEST>\n" + inner + "\n</USER_REQUEST>\n<ADDITIONAL_METADATA>clock</ADDITIONAL_METADATA>"
	}

	cases := []struct {
		name  string
		input string
		want  string
	}{
		// Baseline CleanAgyUserText behaviors (preserving every legacy/unicode check from node).
		{"wrapped bare snapshot", "<USER_REQUEST>\n<persona-context>\nsnapshot\n</persona-context>\n\nHello world\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\ntime\n</ADDITIONAL_METADATA>", "Hello world"},
		{"bare canonical and legacy blocks with NBSP", "A<persona-context>x</persona-context>\u00a0<" + legacyCtx + ">y</" + legacyCtx + ">B", "AB"},
		{"leading uppercase/legacy closes and attributed view errors", "\ufeff</PERSONA-CONTEXT>\v</" + legacyCtx + "><persona-view-errors id=\"1\">hidden</persona-view-errors>\u2028Keep this\ufeff", "Keep this"},
		{"system-reminder and pasted_content stay intact", "see <system-reminder>keep me</system-reminder> and <pasted_content id=\"1\">p</pasted_content>", "see <system-reminder>keep me</system-reminder> and <pasted_content id=\"1\">p</pasted_content>"},
		{"unclosed context tag stays intact", "before <persona-context unclosed and after", "before <persona-context unclosed and after"},
		{"mismatched bare canonical/legacy close stays intact", "A<" + canonicalCtx + ">x</" + legacyCtx + ">B", "A<" + canonicalCtx + ">x</" + legacyCtx + ">B"},
		{"unicode long-s close does not match ASCII persona-context", "</per\u017fona-context>Keep this", "</per\u017fona-context>Keep this"},

		// Zero-separator fused and nested snapshot cases.
		{"fused ASCII punctuation", wrap("Please reply OK." + label + context), "Please reply OK."},
		{"fused CJK text", wrap("\u8bf7\u5e2e\u6211\u68c0\u67e5\u961f\u5217\u72b6\u6001" + label + context), "\u8bf7\u5e2e\u6211\u68c0\u67e5\u961f\u5217\u72b6\u6001"},
		{"fused trailing space", wrap("Please reply OK. " + label + context), "Please reply OK."},
		{"fused colon inside USER_REQUEST", wrap("Example: " + label + context), "Example:"},
		{"fused clipped trailing snapshot", wrap("Check progress" + label + "<persona-context>\nStart\n<truncated 1800 bytes>\nEnd\n</persona-context>"), "Check progress"},
		{"fused nested snapshot with blank line and prose", wrap("Check" + label + nestedBlank), "Check"},
		{"newline-separated nested snapshot with blank line and prose", wrap("Check\n" + label + nestedBlank), "Check"},
		{"newline-separated nested snapshot before compaction recovery", wrap("Check\n" + label + nestedBlank + "\n\n" + recovery), "Check\n\n" + recovery},
		{"newline-separated nested snapshot before independent quote", wrap("Check\n" + label + nestedBlank + "\n\n<persona-context kind=\"quote\">quoted</persona-context>"), "Check\n\n<persona-context kind=\"quote\">quoted</persona-context>"},
		{"fused multi-block wrapped context", wrap("status update?" + label + multiContext), "status update?"},
		{"fused snapshot after compaction recovery", wrap("Check progress\n\n" + recovery + label + context), "Check progress\n\n" + recovery},
		{"fused snapshot before compaction recovery", wrap("Check progress" + label + context + "\n\n" + recovery), "Check progress\n\n" + recovery},
		{"fused snapshot before view errors with newline", wrap("Check progress" + label + context + "\n<persona-view-errors>bad</persona-view-errors>"), "Check progress"},
		{"fused snapshot before view errors without newline", wrap("Check progress" + label + context + "<persona-view-errors>bad</persona-view-errors>"), "Check progress"},
		{"fused snapshot before attached images", wrap("Compare this" + label + context + attached), "Compare this\n\n" + attached},
		{"fused snapshot before refused image notice", wrap("Compare this" + label + context + refusedNotice), "Compare this\n\n" + refusedNotice},
		{"fused snapshot before phantom compact with newline", wrap("Fix /compact handling" + label + context + "\n/compact"), "Fix /compact handling"},
		{"fused snapshot before phantom compact without newline", wrap("Fix /compact handling" + label + context + "/compact"), "Fix /compact handling"},
		{"fused snapshot containing /compact before phantom compact", wrap("Check progress" + label + "<persona-context>\nFix /compact bug\n</persona-context>\n/compact"), "Check progress"},
		{"fused snapshot before attached images and phantom compact", wrap("Fix /compact" + label + context + "\n" + attached + "/compact"), "Fix /compact\n\n" + attached},
		{"fused snapshot before truncated tail and phantom compact with newline", wrap("Check progress" + label + context + "<truncated 123 bytes>\n/compact"), "Check progress\n\n<truncated 123 bytes>"},
		{"fused snapshot before truncated tail adjacent to phantom compact", wrap("Check progress" + label + context + "<truncated 123 bytes>/compact"), "Check progress\n\n<truncated 123 bytes>"},
		{"truncated marker directly adjacent to phantom compact", wrap("Check progress\n<truncated 123 bytes>/compact"), "Check progress\n<truncated 123 bytes>"},
		{"fused snapshot after genuine trailing /compact", wrap("Please run this next\n/compact" + label + context), "Please run this next\n/compact"},
		{"fused snapshot after workflow command", wrap("/boost fix the race\nkeep the body" + label + context), "/boost fix the race\nkeep the body"},
		{"two successive fused trailing resources", wrap("Check progress" + label + context + label + context), "Check progress"},

		// View errors spanning and closing whitespace guards (P1-3, P2-6).
		{"two view-errors blocks with user prose between", wrap("<persona-view-errors>first</persona-view-errors>\nKeep this user prose\n<persona-view-errors>second</persona-view-errors>"), "Keep this user prose"},
		{"unclosed view-errors before user prose and trailing view-errors", wrap("<persona-view-errors>open\nKeep this user prose\n<persona-view-errors>second</persona-view-errors>"), "<persona-view-errors>open\nKeep this user prose"},
		{"unclosed view-errors with inline second view-errors preserves prose", wrap("Explain\n<persona-view-errors>open\nKeep this user prose <persona-view-errors>second</persona-view-errors>"), "Explain\n<persona-view-errors>open\nKeep this user prose"},
		{"unclosed view-errors with mixed-case inner view-errors preserves prose", wrap("Explain\n<persona-view-errors>open\nKeep this user prose <PERSONA-VIEW-ERRORS>second</persona-view-errors>"), "Explain\n<persona-view-errors>open\nKeep this user prose"},
		{"unclosed view-errors with malformed inner view-errors preserves prose", wrap("Explain\n<persona-view-errors>open\nKeep <PERSONA-VIEW-ERRORS bad</persona-view-errors>"), "Explain\n<persona-view-errors>open\nKeep <PERSONA-VIEW-ERRORS bad</persona-view-errors>"},
		{"nested view-errors collapses cleanly", wrap("Explain\n<persona-view-errors><PERSONA-VIEW-ERRORS>nested</persona-view-errors></PERSONA-VIEW-ERRORS>"), "Explain"},
		{"fused snapshot before nested view-errors strips cleanly", wrap("Check" + label + context + "<persona-view-errors><persona-view-errors>nested</persona-view-errors></persona-view-errors>"), "Check"},
		{"fused snapshot before unclosed mixed-case view-errors preserves prose", wrap("Check" + label + context + "<persona-view-errors>open\nKeep prose <PERSONA-VIEW-ERRORS>second</persona-view-errors>"), "CheckContent of persona-context:///snapshot.txt:\n<persona-view-errors>open\nKeep prose"},
		{"view-errors closing tag with trailing whitespace before bracket", wrap("Explain\n<persona-view-errors>bad</persona-view-errors   >\n"), "Explain"},
		{"view-errors stripped before bare snapshot blocks", "<persona-view-errors><persona-context></persona-view-errors>keep</persona-context>", "keep</persona-context>"},

		// Truncation breaking outer closing tag stays conservative.
		{"truncation breaking outer closing tag", wrap("Check progress" + label + "<persona-context>\nStart\n<truncated 123 bytes>\n/compact"), "Check progress" + label + "<persona-context>\nStart\n<truncated 123 bytes>"},

		// Safety boundaries preserving literal/attributed content (both fused and newline-preceded).
		{"leading attributed resource without user text before still strips", wrap(label + "<persona-context kind=\"context\">lead</persona-context>\nExplain"), "Explain"},
		{"fused attributed quote inside USER_REQUEST stays intact", wrap("Explain " + label + "<persona-context kind=\"quote\">keep</persona-context>"), "Explain " + label + "<persona-context kind=\"quote\">keep</persona-context>"},
		{"newline-preceded attributed quote inside USER_REQUEST stays intact", wrap("Explain\n" + label + "<persona-context kind=\"quote\">keep</persona-context>"), "Explain\n" + label + "<persona-context kind=\"quote\">keep</persona-context>"},
		{"newline-preceded quoted-message inside USER_REQUEST stays intact", wrap("Explain\n" + label + "<persona-context kind=\"quoted-message\">keep</persona-context>"), "Explain\n" + label + "<persona-context kind=\"quoted-message\">keep</persona-context>"},
		{"newline-preceded forward inside USER_REQUEST stays intact", wrap("Explain\n" + label + "<persona-context kind=\"forward\">keep</persona-context>"), "Explain\n" + label + "<persona-context kind=\"forward\">keep</persona-context>"},
		{"newline-preceded arbitrary attribute inside USER_REQUEST stays intact", wrap("Explain\n" + label + "<persona-context url=\"u\">keep</persona-context>"), "Explain\n" + label + "<persona-context url=\"u\">keep</persona-context>"},
		{"mismatched outer close tag on fused resource stays intact", wrap("Explain " + label + "<" + canonicalCtx + ">keep</" + legacyCtx + ">"), "Explain " + label + "<" + canonicalCtx + ">keep</" + legacyCtx + ">"},
		{"mismatched outer close tag on newline-preceded resource stays intact", wrap("Explain\n" + label + "<" + canonicalCtx + ">keep</" + legacyCtx + ">"), "Explain\n" + label + "<" + canonicalCtx + ">keep</" + legacyCtx + ">"},
		{"fused bare snapshot before attributed quote keeps label", wrap("Explain " + label + context + "\n<persona-context kind=\"quote\">keep</persona-context>"), "Explain Content of persona-context:///snapshot.txt:\n<persona-context kind=\"quote\">keep</persona-context>"},
		{"literal fused label without context envelope", wrap("Example: " + label + "Keep this line"), "Example: " + label + "Keep this line"},
		{"incomplete fused envelope", wrap("Example: " + label + "<persona-context>unfinished"), "Example: " + label + "<persona-context>unfinished"},
		{"inline quoted label before user prose inside USER_REQUEST", wrap("Example: " + label + context + "\n\nWhy did this leak?"), "Example: Content of persona-context:///snapshot.txt:\nWhy did this leak?"},
		{"inline quoted label before user prose plus real fused trailing snapshot", wrap("Example: " + label + context + "\n\nWhy did this leak?" + label + context), "Example: Content of persona-context:///snapshot.txt:\nWhy did this leak?"},
		{"malformed fused URI", wrap("Check progressContent of persona-context:// /snapshot.txt:\n" + context), "Check progressContent of persona-context:// /snapshot.txt:"},
		{"other scheme fused", wrap("Check progressContent of file:///snapshot.txt:\n" + context), "Check progressContent of file:///snapshot.txt:"},
		{"similar scheme fused", wrap("Check progressContent of persona-context-extra:///snapshot.txt:\n" + context), "Check progressContent of persona-context-extra:///snapshot.txt:"},
		{"unwrapped inline quoted trailing label stays untouched", "Example: " + label + context, "Example: Content of persona-context:///snapshot.txt:"},
		{"nested resource with outer trailing prose still preserves user paragraph", "Intro\n\n" + label + "<persona-context>\n<persona-context>generated</persona-context>\n\nUser paragraph\n</persona-context>\n\nMore prose", "Intro\n\nUser paragraph\n</persona-context>\n\nMore prose"},

		// JS <-> Go parity edge cases (ASCII-only folding, uppercase truncated, ECMAScript whitespace).
		{"unicode kelvin sign does not match ASCII kind attribute", wrap("Check" + label + context + "\n<persona-context \u212aind=\"quote\">x</persona-context>"), "Check\n\n<persona-context \u212aind=\"quote\">x</persona-context>"},
		{"unicode long-s does not match ASCII refused-image notice", wrap("Check" + label + context + "[1 attached picture\u017f was incomplete or damaged]"), "CheckContent of persona-context:///snapshot.txt:\n[1 attached picture\u017f was incomplete or damaged]"},
		{"uppercase truncated tail marker accepted in fused trailing tail", wrap("Check" + label + context + "<TRUNCATED 2 BYTES>"), "Check\n\n<TRUNCATED 2 BYTES>"},
		{"U+0085 NEL is not ECMAScript whitespace", "<persona-context>snap</persona-context>\u0085Keep", "\u0085Keep"},
		{"U+0085 NEL inside tag open is not ECMAScript whitespace", "A<persona-context\u0085>x</persona-context>B", "A<persona-context\u0085>x</persona-context>B"},
		{"NBSP inside bare context open tag strips cleanly", "A<persona-context\u00a0>x</persona-context>B", "AB"},
		{"BOM-only line counts as blank in nested paragraph heuristic", "Intro\n\n" + label + "<persona-context>\n<persona-context>gen</persona-context>\n\ufeff\nUser paragraph\n</persona-context>\n\nMore prose", "Intro\n\n\ufeff\nUser paragraph\n</persona-context>\n\nMore prose"},
		// Quote-aware view-errors and context tag scanning (P1-2 / P1-3).
		{"quoted greater-than inside self-closing view-errors preserves following prose", "A<PERSONA-VIEW-ERRORS title='a>b'/>KEEP</persona-view-errors>B", "A<PERSONA-VIEW-ERRORS title='a>b'/>KEEP</persona-view-errors>B"},
		{"quoted slash-greater-than inside open view-errors strips block", "A<persona-view-errors note='a/>b'>INTERNAL</persona-view-errors>B", "AB"},
		{"apostrophe inside unquoted view-errors attribute does not swallow tag close", "A<persona-view-errors data-msg=can't>it's broken</persona-view-errors>B", "AB"},
		{"quoted greater-than before trailing quote kind preserves fused label", wrap("Check" + label + context + "\n<persona-context title='a > b' kind=\"quote\">keep</persona-context>"), "CheckContent of persona-context:///snapshot.txt:\n<persona-context title='a > b' kind=\"quote\">keep</persona-context>"},
		{"quoted kind inside title does not masquerade as trailing quote", wrap("Check" + label + context + "\n<persona-context title='x kind=\"quote\" > y'>meta</persona-context>"), "Check\n\n<persona-context title='x kind=\"quote\" > y'>meta</persona-context>"},
		{"quoted slash-greater-than inside attributed context tag keeps block whole", "<persona-context title='a/>b'>keep</persona-context>", "<persona-context title='a/>b'>keep</persona-context>"},
		{"consecutive leading canonical and legacy closing tags strip cleanly", wrap("</persona-context>\n</" + ContextNames()[0] + ">\nCheck"), "Check"},
		{"handoff and visible request both contain snapshot refs", wrap("<persona-context>Previous" + agyVirtualSnapshotRefs + "</persona-context>Review @[report.pdf]" + agyVirtualSnapshotRefs), "Review @[report.pdf]"},
		{"editor pair before phantom compact", wrap("Fix /compact handling" + agyVirtualSnapshotRefs + "\n/compact"), "Fix /compact handling"},
		{"fused snapshot before editor pair", wrap("Check" + label + context + agyVirtualSnapshotRefs), "Check"},
		{"literal editor pair in prose", wrap("Explain " + agyVirtualSnapshotRefs + " here"), "Explain " + agyVirtualSnapshotRefs + " here"},
		{"virtual editor snapshot pair strips once inside USER_REQUEST while keeping ordinary file mentions", wrap("Review @[report.pdf] and @[/.persona-snapshot]@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]"), "Review @[report.pdf] and @[/.persona-snapshot]"},
		{"virtual editor snapshot pair outside USER_REQUEST stays intact", "Example @[/.persona-snapshot]@[/.persona-snapshot (editor contents)]", "Example @[/.persona-snapshot]@[/.persona-snapshot (editor contents)]"},
		{"typed.txt compaction-recovery newline-separated with virtual editor pair strips cleanly", wrap("Check\nContent of persona-context:///typed.txt:\n" + recovery + "@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]"), "Check"},
		{"typed.txt compaction-recovery fused with virtual editor pair strips cleanly", wrap("CheckContent of persona-context:///typed.txt:\n" + recovery + "@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]"), "Check"},
		{"typed.txt skill-instructions newline-separated with virtual editor pair strips cleanly", wrap("Check\nContent of persona-context:///typed.txt:\n<persona-context kind=\"skill-instructions\">Use skill X</persona-context>@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]"), "Check"},
		{"typed.txt skill-instructions fused with virtual editor pair strips cleanly", wrap("CheckContent of persona-context:///typed.txt:\n<persona-context kind=\"skill-instructions\">Use skill X</persona-context>@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]"), "Check"},
		{"typed.txt attributed quote stays intact", wrap("Explain\nContent of persona-context:///typed.txt:\n<persona-context kind=\"quote\">keep</persona-context>"), "Explain\nContent of persona-context:///typed.txt:\n<persona-context kind=\"quote\">keep</persona-context>"},
		{"typed.txt data-kind compaction-recovery quote stays intact", wrap("Explain\nContent of persona-context:///typed.txt:\n<persona-context kind=\"quote\" data-kind=\"compaction-recovery\">keep</persona-context>"), "Explain\nContent of persona-context:///typed.txt:\n<persona-context kind=\"quote\" data-kind=\"compaction-recovery\">keep</persona-context>"},
		{"two consecutive typed.txt resources with nested tag and blank-line paragraph in recovery strip without truncation", wrap("Check\nContent of persona-context:///typed.txt:\n<persona-context kind=\"compaction-recovery\" checkpoint=\"cp-1\">\nHeader\n<persona-context>inner</persona-context>\n\nPlain recovery paragraph\n</persona-context>\nContent of persona-context:///typed.txt:\n<persona-context kind=\"skill-instructions\">Use skill X</persona-context>"), "Check"},
		{"two fused typed.txt resources with virtual editor pair strip cleanly", wrap("CheckContent of persona-context:///typed.txt:\n<persona-context kind=\"compaction-recovery\" checkpoint=\"cp-1\">Earlier</persona-context>Content of persona-context:///typed.txt:\n<persona-context kind=\"skill-instructions\">Use skill X</persona-context>@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]"), "Check"},
		{"fused typed.txt before typed.txt attributed quote stays rejected", wrap("CheckContent of persona-context:///typed.txt:\n<persona-context kind=\"compaction-recovery\">rec</persona-context>\nContent of persona-context:///typed.txt:\n<persona-context kind=\"quote\">keep</persona-context>"), "CheckContent of persona-context:///typed.txt:\n<persona-context kind=\"compaction-recovery\">rec</persona-context>\nContent of persona-context:///typed.txt:\n<persona-context kind=\"quote\">keep</persona-context>"},
		{"fused bare snapshot before typed.txt attributed quote keeps quote intact", wrap("Check" + label + context + "\nContent of persona-context:///typed.txt:\n<persona-context kind=\"quote\">keep</persona-context>"), "CheckContent of persona-context:///snapshot.txt:\nContent of persona-context:///typed.txt:\n<persona-context kind=\"quote\">keep</persona-context>"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CleanAgyUserText(tc.input); got != tc.want {
				t.Errorf("CleanAgyUserText() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCleanAgyUserTextLinearScaling(t *testing.T) {
	const (
		label   = "Content of persona-context:///snapshot.txt:\n"
		context = "<persona-context>Attached context</persona-context>"
	)
	const n = 1600
	input := "<USER_REQUEST>\nStatus" + strings.Repeat(label+context, n) + "\nFollow-up\n</USER_REQUEST>"
	start := time.Now()
	got := CleanAgyUserText(input)
	if !strings.HasPrefix(got, "StatusContent of persona-context:///snapshot.txt:") || !strings.HasSuffix(got, "\nFollow-up") {
		t.Fatalf("unexpected output prefix/suffix: len=%d", len(got))
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CleanAgyUserText repeated took %v for n=%d (expected linear time)", elapsed, n)
	}

	unclosed := "<USER_REQUEST>\nStatus" + strings.Repeat(label+"<persona-context>", n) + "unfinished\n</USER_REQUEST>"
	start = time.Now()
	if got := CleanAgyUserText(unclosed); !strings.HasSuffix(got, "unfinished") {
		t.Fatalf("unexpected unclosed output tail")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CleanAgyUserText unclosed took %v for n=%d", elapsed, n)
	}

	nestedFallback := strings.Repeat("X\n"+label+"<persona-context><persona-context>X</persona-context>\n\nkeep\n", n) +
		strings.Repeat("</persona-context>", n) + "\nend"
	start = time.Now()
	if got := CleanAgyUserText(nestedFallback); !strings.HasSuffix(got, "\nend") {
		t.Fatalf("unexpected nested fallback tail")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CleanAgyUserText nested fallback took %v for n=%d", elapsed, n)
	}

	manyViewErrors := "Explain" + strings.Repeat("\n<PERSONA-VIEW-ERRORS>bad</PERSONA-VIEW-ERRORS>", n)
	start = time.Now()
	if got := CleanAgyUserText(manyViewErrors); got != "Explain" {
		t.Fatalf("CleanAgyUserText view-errors = %q, want Explain", got)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CleanAgyUserText view-errors took %v for n=%d", elapsed, n)
	}

	for _, depth := range []int{400, 800, 1600, 3200} {
		nestedViewErrors := "Explain\n" + strings.Repeat("<persona-view-errors>", depth) + "a" + strings.Repeat("</persona-view-errors>", depth)
		start = time.Now()
		if got := CleanAgyUserText(nestedViewErrors); got != "Explain" {
			t.Fatalf("CleanAgyUserText nested view-errors depth=%d = %q, want Explain", depth, got)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("CleanAgyUserText nested view-errors depth=%d took %v", depth, elapsed)
		}
	}

	longSpace := "<persona-context" + strings.Repeat(" ", n*20)
	start = time.Now()
	if got := CleanAgyUserText(longSpace); got != "<persona-context" {
		t.Fatalf("CleanAgyUserText long space = %q", got)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CleanAgyUserText long space took %v for n=%d", elapsed, n)
	}

	unclosedQuotedViewErrors := strings.Repeat("<persona-view-errors a='", n) + "'"
	start = time.Now()
	if got := CleanAgyUserText(unclosedQuotedViewErrors); got != unclosedQuotedViewErrors {
		t.Fatalf("unexpected unclosed quoted view-errors output len=%d", len(got))
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CleanAgyUserText unclosed quoted view-errors took %v for n=%d", elapsed, n)
	}

	nestedQuotedViewErrors := "Explain\n" + strings.Repeat("<persona-view-errors a='b>c'>", n) + "x" + strings.Repeat("</persona-view-errors>", n)
	start = time.Now()
	if got := CleanAgyUserText(nestedQuotedViewErrors); got != "Explain" {
		t.Fatalf("CleanAgyUserText nested quoted view-errors = %q, want Explain", got)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CleanAgyUserText nested quoted view-errors took %v for n=%d", elapsed, n)
	}

	manyNewlinesFused := "<USER_REQUEST>\nX" + strings.Repeat("\n", 16000) + "Y" + label + context + "\n</USER_REQUEST>"
	start = time.Now()
	if got := CleanAgyUserText(manyNewlinesFused); got != "X"+strings.Repeat("\n", 16000)+"Y" {
		t.Fatalf("unexpected many-newlines fused output len=%d", len(got))
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CleanAgyUserText many-newlines fused took %v", elapsed)
	}

	longCompact := "<USER_REQUEST>\nCheck /compact" + strings.Repeat("q", 16000) + " /compact\n</USER_REQUEST>"
	start = time.Now()
	if got := CleanAgyUserText(longCompact); got != "Check /compact"+strings.Repeat("q", 16000)+" /compact" {
		t.Fatalf("unexpected long compact output len=%d", len(got))
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CleanAgyUserText long compact took %v", elapsed)
	}

	leadingCloses := "<USER_REQUEST>\n" + strings.Repeat("</persona-context>\n", 1600) + "Check\n</USER_REQUEST>"
	start = time.Now()
	if got := CleanAgyUserText(leadingCloses); got != "Check" {
		t.Fatalf("CleanAgyUserText leading closes = %q, want Check", got)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CleanAgyUserText leading closes took %v", elapsed)
	}
}

func TestCleanAgyUserTextZeroAllocPlain(t *testing.T) {
	for _, sample := range []string{
		"plain user prompt",
		"  \tplain prompt with spaces\r\n",
		"Content of persona-context:///snapshot.txt:\nliteral label without tag",
	} {
		allocs := testing.AllocsPerRun(100, func() {
			_ = CleanAgyUserText(sample)
		})
		if allocs != 0 {
			t.Fatalf("CleanAgyUserText(%q) allocs = %v, want 0", sample, allocs)
		}
	}
}
