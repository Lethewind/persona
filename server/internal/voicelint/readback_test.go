package voicelint

import (
	"slices"
	"strings"
	"testing"
)

func mustVerifyReadback(t *testing.T, localMD, remoteContent, format string, opts ...ReadbackOption) ReadbackResult {
	t.Helper()
	res, err := VerifyReadback(localMD, remoteContent, format, opts...)
	if err != nil {
		t.Fatalf("VerifyReadback(%q) unexpected error: %v", format, err)
	}
	return res
}

func TestVerifyReadbackInvalidFormat(t *testing.T) {
	for _, bad := range []string{"", "html", "text", "md", "json"} {
		if _, err := VerifyReadback("a", "a", bad); err == nil {
			t.Errorf("VerifyReadback with format %q: expected error, got nil", bad)
		}
	}
	if _, err := VerifyReadback("a", "a", " XML "); err != nil {
		t.Errorf("VerifyReadback with trimmed/uppercase XML failed: %v", err)
	}
}

func TestVerifyReadbackStrikethrough(t *testing.T) {
	// XML unexpected <del>/<s>/<strike> increase.
	local := "Remaining ~14~16 ms gap"
	for _, remote := range []string{
		"<p>Remaining <del>14</del>16 ms gap</p>",
		"<p>Remaining <DEL class=\"x\">14</DEL>16 ms gap</p>",
		"<p>Remaining <s>14</s>16 ms gap</p>",
		"<p>Remaining <strike>14</strike>16 ms gap</p>",
	} {
		res := mustVerifyReadback(t, local, remote, ReadbackFormatXML)
		if res.OK() || !slices.Contains(res.WarningCodes(), WarningCodeUnexpectedStrikethrough) {
			t.Errorf("remote=%q expected UNEXPECTED_STRIKETHROUGH, got %v", remote, res.WarningCodes())
		}
		w := res.Warnings()[0]
		if w.LocalCount() != 0 || w.RemoteCount() != 1 {
			t.Errorf("remote=%q counts=(%d,%d), want (0,1)", remote, w.LocalCount(), w.RemoteCount())
		}
	}

	// Empty <del></del> and <code><del>x</del></code> do not trigger.
	okEmpty := mustVerifyReadback(t, "hello", "<p>hello <del>  </del><code><del>x</del></code><strong>bold</strong></p>", ReadbackFormatXML)
	if !okEmpty.OK() {
		t.Fatalf("unexpected warning on empty del/code/strong: %+v", okEmpty.Warnings())
	}

	// Intentional ~~old~~ preserved -> 0 warnings.
	okIntentional := mustVerifyReadback(t, "This is ~~old~~ text", "<p>This is <del>old</del> text</p>", ReadbackFormatXML)
	if !okIntentional.OK() {
		t.Fatalf("intentional strikethrough should pass: %+v", okIntentional.Warnings())
	}

	// Markdown ~~ increase.
	mdBad := mustVerifyReadback(t, "Keep ~~one~~ only", "Keep ~~one~~ and ~~two~~", ReadbackFormatMarkdown)
	if !slices.Contains(mdBad.WarningCodes(), WarningCodeUnexpectedStrikethrough) {
		t.Fatalf("expected UNEXPECTED_STRIKETHROUGH in markdown, got %v", mdBad.WarningCodes())
	}

	// Repeated unclosed <del>/<s>/<strike> completes in linear time with 0 hits.
	if got := countXMLStrikethrough(strings.Repeat("<del><s><strike>", 3000)); got != 0 {
		t.Fatalf("expected 0 on unclosed strikethrough tags, got %d", got)
	}
}

func TestVerifyReadbackURLsHeadingsCodeListsNegation(t *testing.T) {
	// URL normalization: trailing '/' and XML '&amp;'.
	localURL := "See [doc](https://example.com/path/?a=1&b=2) and https://example.com/keep/"
	remoteURLOK := `<p><a href="https://example.com/path/?a=1&amp;b=2">doc</a> https://example.com/keep</p>`
	if res := mustVerifyReadback(t, localURL, remoteURLOK, ReadbackFormatXML); !res.OK() {
		t.Fatalf("URL normalization failed: %+v", res.Warnings())
	}
	remoteURLMissing := `<p><a href="https://example.com/path/?a=1&amp;b=2">doc</a></p>`
	if res := mustVerifyReadback(t, localURL, remoteURLMissing, ReadbackFormatXML); !slices.Contains(res.WarningCodes(), WarningCodeMissingURL) || res.Warnings()[0].Missing() != 1 {
		t.Fatalf("expected 1 MISSING_URL, got %+v", res.Warnings())
	}

	// Headings H1-H3 (with and without matching external title; H4 and fenced code ignored; uppercase &#X26; decoded).
	localHeadings := "# Doc Title\n\n## **Section** One & Two\n\n### Sub  Section\n\n#### Ignored H4\n\n```\n# Not A Heading\n```\n"
	remoteWithoutH1 := "<h2>Section One &#X26; Two</h2><h3>Sub Section</h3><pre># Not A Heading</pre>"
	if res := mustVerifyReadback(t, localHeadings, remoteWithoutH1, ReadbackFormatXML); !slices.Contains(res.WarningCodes(), WarningCodeMissingHeading) {
		t.Fatalf("expected MISSING_HEADING when title omitted, got %v", res.WarningCodes())
	}
	if res := mustVerifyReadback(t, localHeadings, remoteWithoutH1, ReadbackFormatXML, WithReadbackTitle("Doc Title")); !res.OK() {
		t.Fatalf("expected OK when leading H1 matches title, got %+v", res.Warnings())
	}
	remoteMissingH2 := "<h1>Doc Title</h1><h3>Sub Section</h3><pre># Not A Heading</pre>"
	if res := mustVerifyReadback(t, localHeadings, remoteMissingH2, ReadbackFormatXML); !slices.Contains(res.WarningCodes(), WarningCodeMissingHeading) {
		t.Fatalf("expected MISSING_HEADING for dropped H2, got %v", res.WarningCodes())
	}

	// Blockquoted heading in Markdown remote matches cleanly.
	if res := mustVerifyReadback(t, "> # Quoted H1\n", "> # Quoted H1\n", ReadbackFormatMarkdown); !res.OK() {
		t.Fatalf("blockquoted H1 should pass: %+v", res.Warnings())
	}

	// Repeated unclosed '[' in stripInlineMarkdownSyntax stays linear time.
	if got := stripInlineMarkdownSyntax(strings.Repeat("[", 5000) + "ok"); got != strings.Repeat("[", 5000)+"ok" {
		t.Fatalf("unexpected stripInlineMarkdownSyntax length=%d", len(got))
	}

	// Code block drop (<pre><code> counts as 1; inline <code> inside <p>/<li> does NOT count unless lang/language attr).
	localCode := "```go\na()\n```\n\n```sh\nb\n```\n\nUse `foo` and `bar`.\n"
	if res := mustVerifyReadback(t, localCode, "<p>Use <code>foo</code> and <code>bar</code>.</p>", ReadbackFormatXML); !slices.Contains(res.WarningCodes(), WarningCodeMissingCodeBlock) {
		t.Fatalf("inline <code> inside <p> must not hide dropped fenced blocks: %+v", res.Warnings())
	}
	if res := mustVerifyReadback(t, localCode, "<p><code title=\"lang=go\">foo</code> and <code>bar</code>.</p>", ReadbackFormatXML); !slices.Contains(res.WarningCodes(), WarningCodeMissingCodeBlock) {
		t.Fatalf("title attribute containing lang= must not count as lang attr: %+v", res.Warnings())
	}
	if res := mustVerifyReadback(t, localCode, "<pre><code>a()</code></pre>", ReadbackFormatXML); !slices.Contains(res.WarningCodes(), WarningCodeMissingCodeBlock) {
		t.Fatalf("expected MISSING_CODE_BLOCK (1 < 2), got %v", res.WarningCodes())
	}
	if res := mustVerifyReadback(t, localCode, "<pre><code>a()</code></pre><code lang=\"sh\">b</code>", ReadbackFormatXML); !res.OK() {
		t.Fatalf("expected OK with 2 XML code blocks, got %+v", res.Warnings())
	}
	if res := mustVerifyReadback(t, localCode, "<div><code>a()</code></div><p><code disabled language=\"sh\">b</code></p>", ReadbackFormatXML); !res.OK() {
		t.Fatalf("expected OK with block-level <code> and language-attributed <code>, got %+v", res.Warnings())
	}
	if res := mustVerifyReadback(t, localCode, "```go\na()\n```\n", ReadbackFormatMarkdown); !slices.Contains(res.WarningCodes(), WarningCodeMissingCodeBlock) {
		t.Fatalf("expected MISSING_CODE_BLOCK in markdown, got %v", res.WarningCodes())
	}

	// List item drop (< 70% vs >= 70%, and ignored when local < 5).
	localList5 := "- a\n- b\n- c\n- d\n- e\n"
	if res := mustVerifyReadback(t, localList5, "<ul><li>a</li><li>b</li><li>c</li></ul>", ReadbackFormatXML); !slices.Contains(res.WarningCodes(), WarningCodeListItemDrop) {
		t.Fatalf("expected LIST_ITEM_DROP for 3/5, got %v", res.WarningCodes())
	}
	if res := mustVerifyReadback(t, localList5, "<ul><li>a</li><li>b</li><li>c</li><li>d</li></ul>", ReadbackFormatXML); !res.OK() {
		t.Fatalf("expected OK for 4/5, got %+v", res.Warnings())
	}
	localList10 := "1. a\n2. b\n3. c\n4. d\n5. e\n6. f\n7. g\n8. h\n9. i\n10. j\n"
	remoteList7 := "1. a\n2. b\n3. c\n4. d\n5. e\n6. f\n7. g\n"
	if res := mustVerifyReadback(t, localList10, remoteList7, ReadbackFormatMarkdown); !res.OK() {
		t.Fatalf("expected OK for exact 7/10 (70%%), got %+v", res.Warnings())
	}
	if res := mustVerifyReadback(t, "- a\n- b\n- c\n- d\n", "- a\n", ReadbackFormatMarkdown); !res.OK() {
		t.Fatalf("expected OK when local list < 5, got %+v", res.Warnings())
	}

	// Missing negation anchor (EN, ZH, and ZH with uppercase/CamelCase ASCII terms).
	if res := mustVerifyReadback(t, "Do not overwrite production tables.", "<p>Do not overwrite production tables.</p>", ReadbackFormatXML); !res.OK() {
		t.Fatalf("expected OK when EN negation preserved, got %+v", res.Warnings())
	}
	if res := mustVerifyReadback(t, "Do not overwrite production tables.", "<p>Overwrite production tables.</p>", ReadbackFormatXML); !slices.Contains(res.WarningCodes(), WarningCodeMissingNegationAnchor) {
		t.Fatalf("expected MISSING_NEGATION_ANCHOR when EN negation dropped, got %v", res.WarningCodes())
	}
	if res := mustVerifyReadback(t, "该表不含用户手机号", "<p>该表含用户手机号</p>", ReadbackFormatXML); !slices.Contains(res.WarningCodes(), WarningCodeMissingNegationAnchor) { // i18n-ignore: negation readback fixture
		t.Fatalf("expected MISSING_NEGATION_ANCHOR when ZH negation dropped, got %v", res.WarningCodes())
	}
	for _, phrase := range []string{
		"不走 LegacyAPI", // i18n-ignore: ZH negation with CamelCase ASCII fixture
		"不含 UserID",    // i18n-ignore: ZH negation with CamelCase ASCII fixture
		"未启用 CORS",     // i18n-ignore: ZH negation with uppercase ASCII fixture
	} {
		if res := mustVerifyReadback(t, phrase, phrase, ReadbackFormatMarkdown); !res.OK() {
			t.Errorf("ZH negation %q falsely flagged: %+v", phrase, res.Warnings())
		}
	}
}

func TestVerifyReadbackXMLSkipsCodeTagBlocksInPlainTextChecks(t *testing.T) {
	// LIST_ITEM_DROP must not be masked by list lines inside Feishu <code lang="..."> or block-level <code>.
	localList := "- alpha\n- beta\n- gamma\n- delta\n- epsilon\n\n```yaml\n- name: one\n- name: two\n- name: three\n- name: four\n```\n"
	for _, tc := range []struct {
		name   string
		remote string
	}{
		{
			name:   "lang-attributed code block",
			remote: "<ul><li>alpha</li><li>beta</li></ul><code lang=\"yaml\">- name: one\n- name: two\n- name: three\n- name: four</code>",
		},
		{
			name:   "block-level code tag",
			remote: "<ul><li>alpha</li><li>beta</li></ul><div><code>- name: one\n- name: two\n- name: three\n- name: four</code></div>",
		},
	} {
		t.Run("list_drop/"+tc.name, func(t *testing.T) {
			res := mustVerifyReadback(t, localList, tc.remote, ReadbackFormatXML)
			if !slices.Contains(res.WarningCodes(), WarningCodeListItemDrop) {
				t.Fatalf("expected LIST_ITEM_DROP for %s, got %+v", tc.name, res.Warnings())
			}
		})
	}

	// MISSING_HEADING must not be masked by a matching line inside <code lang="...">.
	t.Run("missing_heading", func(t *testing.T) {
		localHeading := "## Deploy Checklist\n\n```sh\nDeploy Checklist\n```\n"
		remoteMissingHeading := "<p>Body text</p><code lang=\"sh\">Deploy Checklist</code>"
		if res := mustVerifyReadback(t, localHeading, remoteMissingHeading, ReadbackFormatXML); !slices.Contains(res.WarningCodes(), WarningCodeMissingHeading) {
			t.Fatalf("expected MISSING_HEADING when heading only appears inside <code lang>, got %+v", res.Warnings())
		}
	})

	// MISSING_NEGATION_ANCHOR must not be masked by a negated comment inside <code lang="...">.
	t.Run("missing_negation", func(t *testing.T) {
		localNeg := "Do not overwrite production tables.\n\n```sql\n-- Do not overwrite production tables.\n```\n"
		remoteDroppedNeg := "<p>Overwrite production tables.</p><code lang=\"sql\">-- Do not overwrite production tables.</code>"
		if res := mustVerifyReadback(t, localNeg, remoteDroppedNeg, ReadbackFormatXML); !slices.Contains(res.WarningCodes(), WarningCodeMissingNegationAnchor) {
			t.Fatalf("expected MISSING_NEGATION_ANCHOR when negation only appears inside <code lang>, got %+v", res.Warnings())
		}
	})

	// Inline <code> inside headings and paragraphs must still remain visible to prose verification.
	t.Run("inline_code_preserved", func(t *testing.T) {
		localInline := "## Use `LegacyAPI`\n\nDo not call `LegacyAPI` directly.\n"
		remoteInline := "<h2>Use <code>LegacyAPI</code></h2><p>Do not call <code>LegacyAPI</code> directly.</p>"
		if res := mustVerifyReadback(t, localInline, remoteInline, ReadbackFormatXML); !res.OK() {
			t.Fatalf("inline <code> inside heading/paragraph must stay preserved: %+v", res.Warnings())
		}
	})
}
