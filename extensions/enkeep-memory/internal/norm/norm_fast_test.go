package norm

import (
	"testing"
)

func TestQFastPathParityAllBMPRunesAndMixedStrings(t *testing.T) {
	// Exhaustively verify every BMP code point U+0000..U+FFFF (skipping UTF-16 surrogates).
	for r := rune(0); r <= 0xFFFF; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		s := string(r)
		got := Q(s)
		want := qSlow(s)
		if got != want {
			t.Fatalf("Q(U+%04X %q) = %q, want %q", r, s, got, want)
		}
		if HasCanonicalContent(s) != (want != "") {
			t.Fatalf("HasCanonicalContent(U+%04X) = %v, want %v", r, HasCanonicalContent(s), want != "")
		}
	}

	samples := []string{
		"",
		"   \t\r\n  ",
		"orchard-inventory-2026",
		"Orchard Inventory: Apples, Pears (Lot #42)!",
		"【合成样例】果园仓库盘点：苹果、梨与桃子（每日清点）！",
		"【合成样例】图书馆借阅记录：第12架，编号A-09；例外：周日闭馆。",
		"【合成样例】厨房烘焙清单：面粉500克、酵母5克，温度180度。",
		"Café résumé naïve e\u0301",
		"Ｆｕｌｌｗｉｄｔｈ　ＡＢＣ１２３！＠＃",
		"々〆〇",
		"zero\u200bwidth\ufeffjoiner",
		"invalid-\xff-utf8-bytes",
		"【合成样例】花园浇水计划：清晨07:00，避开雨天！",
	}
	for _, s := range samples {
		got := Q(s)
		want := qSlow(s)
		if got != want {
			t.Fatalf("Q(%q) = %q, want %q", s, got, want)
		}
		if HasCanonicalContent(s) != (want != "") {
			t.Fatalf("HasCanonicalContent(%q) = %v, want %v", s, HasCanonicalContent(s), want != "")
		}
	}
}

func TestQAndHasCanonicalContentAllocBound(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation bounds skipped under -race")
	}
	alreadyCanon := "orchard2026果园盘点"
	if allocs := testing.AllocsPerRun(200, func() {
		if got := Q(alreadyCanon); got != alreadyCanon {
			t.Fatalf("Q = %q, want %q", got, alreadyCanon)
		}
	}); allocs != 0 {
		t.Fatalf("Q(already canonical) allocs = %.1f, want 0", allocs)
	}

	mixed := "【合成样例】果园仓库盘点：Apples & Pears (Lot #7)！"
	if allocs := testing.AllocsPerRun(200, func() {
		if got := Q(mixed); got == "" {
			t.Fatal("unexpected empty canonical string")
		}
	}); allocs > 1 {
		t.Fatalf("Q(mixed ASCII+CJK) allocs = %.1f, want <= 1", allocs)
	}
	if allocs := testing.AllocsPerRun(200, func() {
		if !HasCanonicalContent(mixed) {
			t.Fatal("expected canonical content")
		}
	}); allocs != 0 {
		t.Fatalf("HasCanonicalContent(mixed) allocs = %.1f, want 0", allocs)
	}
}
