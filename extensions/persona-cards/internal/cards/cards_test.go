package cards

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
)

func TestCompileWritesScopeSinceAndBaseline(t *testing.T) {
	d := Draft{Key: AsOwnerCasual, Lang: "zh-Hans", Baseline: true, Rules: []Rule{
		{Text: "先说结论", Surface: "voice"},
		{Text: "不用表格", Since: "2026-12-08", Previously: "对比时用表格"},
		{Text: "随口一点", Setting: "familiar", Language: "zh"},
	}}
	got := Compile(d)
	for _, want := range []string{"- 先说结论（只在语音里）", "- 不用表格（2026-12-08 起；之前：对比时用表格）", "- 随口一点（只在对熟人、用中文时）", "熟人场合写法底线：", "- 短，像随手打的。不加解释性或客套的尾巴。"} {
		if !strings.Contains(got, want) {
			t.Errorf("compiled card lacks %q:\n%s", want, got)
		}
	}
	en := Compile(Draft{Key: ToOwner, Lang: "en", Rules: []Rule{{Text: "Lead with the answer", Surface: "voice"}}})
	if en != "- Lead with the answer (only in voice)" {
		t.Errorf("en: %q", en)
	}
}

func TestCompileStaysUnderTheHubLimit(t *testing.T) {
	var rules []Rule
	for i := 0; i < 8; i++ {
		rules = append(rules, Rule{Text: strings.Repeat("长", 400)})
	}
	got := Compile(Draft{Key: AsOwnerFormal, Lang: "zh-Hans", Rules: rules, Baseline: true})
	if n := utf8.RuneCountInString(got); n > MaxRulesRunes || n == 0 {
		t.Fatalf("length %d", n)
	}
	if !strings.Contains(got, "正式场合写法底线") {
		t.Fatal("the baseline stays; rules go first")
	}
}

func TestEditedTextKeepsTheBaseline(t *testing.T) {
	d := Draft{Key: AsOwnerCasual, Lang: "en", Baseline: true, RulesText: "- Short.\n- No emoji."}
	got := d.Text()
	title := BaselineTitle(AsOwnerCasual, i18n.En)
	if !strings.HasPrefix(got, "- Short.\n- No emoji.") || !strings.Contains(got, title) || strings.Contains(got, BaselineTitle(AsOwnerFormal, i18n.En)) {
		t.Fatalf("edited text: %q", got)
	}
	d.RulesText += "\n" + title + "\n- my own"
	if strings.Count(d.Text(), title) != 1 {
		t.Fatal("the baseline is not added twice")
	}
	toMe := Draft{Key: ToOwner, Lang: "en", RulesText: "- Short."}
	if toMe.Text() != "- Short." {
		t.Fatalf("to me has no baseline: %q", toMe.Text())
	}
}

func TestCleanExamples(t *testing.T) {
	var in []Example
	for i := 0; i < 20; i++ {
		in = append(in, Example{Lang: "zh", Text: strings.Repeat("例", 700+i)})
	}
	in = append(in, Example{Lang: "klingon", Text: "x"}, Example{Lang: "en", Text: ""})
	out := CleanExamples(in)
	if len(out) != MaxExamples {
		t.Fatalf("%d examples", len(out))
	}
	for _, e := range out {
		if e.Lang != "zh-Hans" || utf8.RuneCountInString(e.Text) > MaxExampleRunes {
			t.Fatalf("example %q %d", e.Lang, utf8.RuneCountInString(e.Text))
		}
	}
}

func TestNames(t *testing.T) {
	if NameOf(ToOwner, i18n.ZhHans) != "对我" || NameOf(AsOwnerCasual, i18n.ZhHans) != "我的语气·熟人" || NameOf(AsOwnerFormal, i18n.ZhHans) != "我的语气·正式" ||
		NameOf(AsOwnerCasual, i18n.En) != "My voice · casual" {
		t.Fatal("card names")
	}
	if DefaultUseOf(ToOwner) != "owner" || DefaultUseOf(AsOwnerCasual) != "outward_casual" || DefaultUseOf(AsOwnerFormal) != "outward_formal" {
		t.Fatal("default uses")
	}
	if TierOf(AsOwnerCasual) != "familiar" || TierOf(AsOwnerFormal) != "formal" || TierOf(ToOwner) != "" {
		t.Fatal("tiers")
	}
}

func TestExpand(t *testing.T) {
	got, bad := Expand([]string{"as_owner", "to_owner", "as_owner_formal", "nope"})
	if strings.Join(got, ",") != "as_owner_casual,as_owner_formal,to_owner" || len(bad) != 1 || bad[0] != "nope" {
		t.Fatalf("got %v bad %v", got, bad)
	}
}

func TestVisibleAndVisibleLine(t *testing.T) {
	in := "\uFE0F- 短\u202e一点\u2066\u2028\u2029\n- 不用\U000E0041\U000E0100\u3164\u2800\u034F\u115F\u1160\u17B4\u17B5\uFFA0表情 \uFE0F❤\uFE0F\uFE0F\t好\ufeff的\r\xff"
	want := "- 短一点\n- 不用表情 ❤\uFE0F\t好的"
	if got := Visible(in); got != want {
		t.Fatalf("Visible = %q, want %q", got, want)
	}
	if !utf8.ValidString(Visible(in)) {
		t.Fatal("Visible must produce valid UTF-8")
	}

	lineIn := "\n搭\u200b\u2028\u3164\t\r\n档\u2800\uFE0F\n"
	if got := VisibleLine(lineIn); got != "搭 档\uFE0F" {
		t.Fatalf("VisibleLine = %q, want %q", got, "搭 档\uFE0F")
	}
	if got := VisibleLine("\uFE0F搭\n\uFE0F档"); got != "搭 档" {
		t.Fatalf("VisibleLine stray VS after newline = %q, want %q", got, "搭 档")
	}
}

func TestVisiblePreservesZWJAndZWNJ(t *testing.T) {
	cases := []string{
		"👨‍👩‍👧",
		"🏳️‍🌈",
		"می\u200cخواهم",
		"क\u094d\u200dष",
		"简短直接 👨‍👩‍👧 🏳️‍🌈 می‌خواهم क्‍ष",
	}
	for _, s := range cases {
		if got := Visible(s); got != s {
			t.Errorf("Visible(%q) = %q, want unchanged", s, got)
		}
		if got := VisibleLine(s); got != s {
			t.Errorf("VisibleLine(%q) = %q, want unchanged", s, got)
		}
	}
}

// corePlain is a verbatim copy of core plain() from nwverse/persona commit b02ec7bf,
// server/internal/assistant/tonecard/tonecardadapt/tonecardadapt.go:249-271.
func corePlain(s string, lines bool) bool {
	if !utf8.ValidString(s) {
		return false
	}
	prev := rune(-1)
	for _, r := range s {
		switch {
		case lines && (r == '\n' || r == '\t' || r == '\r'):
		case unicode.IsControl(r), unicode.In(r, unicode.Zl, unicode.Zp), r >= 0xE0100 && r <= 0xE01EF:
			return false
		case r == 0x034F, r == 0x115F, r == 0x1160, r == 0x17B4, r == 0x17B5, r == 0x2800, r == 0x3164, r == 0xFFA0:
			return false
		case unicode.Is(unicode.Variation_Selector, r):
			if prev < 0 || unicode.Is(unicode.Variation_Selector, prev) || unicode.IsSpace(prev) || unicode.IsControl(prev) {
				return false
			}
		case unicode.Is(unicode.Cf, r) && r != 0x200C && r != 0x200D:
			return false
		}
		prev = r
	}
	return true
}

func TestVisibleParityWithCorePlain(t *testing.T) {
	dirty := []string{
		"",
		"\x00\x07\x1b\x7f\u0085",
		"a\u200bb\u202ec\u2066d\ufeffe\u00adf",
		"a\u2028b\u2029c",
		"a\u034fb\u115fc\u1160d\u17b4e\u17b5f\u2800g\u3164h\uffa0i",
		"\U000E0001\U000E0041\U000E007F\U000E0100\U000E01EFok",
		"\uFE0Fstart",
		"space \uFE0Fafter",
		"double ❤\uFE0F\uFE0F",
		"tab\t\uFE0Fline\n\uFE0Fcr\r\n",
		"bad\xff\xfeutf8",
		"mix 👨‍👩‍👧\u200b 🏳️‍🌈\u2028 می‌خواهم\u3164 क्‍ष\u2800\nnext",
		"\u200c\uFE0F\u200d\uFE0F",
		"\u200b\uFE0F",
	}
	for _, in := range dirty {
		got := Visible(in)
		if !corePlain(got, true) {
			t.Errorf("corePlain(Visible(%q), true) = false; got %q", in, got)
		}
		gotLine := VisibleLine(in)
		if !corePlain(gotLine, false) {
			t.Errorf("corePlain(VisibleLine(%q), false) = false; got %q", in, gotLine)
		}
	}

	// Valid text corePlain accepts (without \r, which Visible strips) passes through unchanged.
	validMultiline := []string{
		"- 先说结论\n- 不用表格\t保持简洁",
		"👨‍👩‍👧 🏳️‍🌈 ❤️\nمی‌خواهم क्‍ष",
		"Plain ASCII, 日本語, 한국어, العربية",
	}
	for _, s := range validMultiline {
		if !corePlain(s, true) {
			t.Fatalf("test fixture not corePlain: %q", s)
		}
		if got := Visible(s); got != s {
			t.Errorf("Visible altered valid text %q -> %q", s, got)
		}
	}
	validSingleLine := []string{
		"我的语气·熟人",
		"My voice · casual 👨‍👩‍👧 🏳️‍🌈",
		"می‌خواهم क्‍ष",
	}
	for _, s := range validSingleLine {
		if !corePlain(s, false) {
			t.Fatalf("test fixture not corePlain single-line: %q", s)
		}
		if got := VisibleLine(s); got != s {
			t.Errorf("VisibleLine altered valid single-line text %q -> %q", s, got)
		}
	}
}
