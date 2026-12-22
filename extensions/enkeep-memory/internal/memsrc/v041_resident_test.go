package memsrc

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All texts are placeholders.

// sized is a candidate whose text is n bytes (rounded down to whole characters) of the idx-th run of CJK characters,
// so no two candidates are alike.
func sized(idx int, id, bucket string, l1 bool, score, n int) Candidate {
	var b strings.Builder
	base := rune(0x4e00 + idx*40)
	for i := 0; b.Len()+3 <= n; i++ {
		b.WriteRune(base + rune(i%40))
	}
	kind := entry.KindUnderstanding
	if bucket == BucketContract {
		kind = entry.KindRules
	}
	return Candidate{ID: id, Kind: kind, Bucket: bucket, L1: l1, Score: score, Text: b.String()}
}

// resident_bytes is bounded to the hub's 4/8/16 KB rooms.
func TestClampResidentBytes(t *testing.T) {
	for in, want := range map[int]int{0: ResidentBytes, -5: ResidentBytes, 100: MinResidentBytes, 1400: 1400, 4096: 4096,
		8192: 8192, 16384: 16384, 20000: MaxResidentBytes} {
		if got := ClampResidentBytes(in); got != want {
			t.Errorf("ClampResidentBytes(%d) = %d, want %d", in, got, want)
		}
	}
}

// Under v0.6 AllocateStandingBudget(B), 4 KB strictly caps Band 1B [画] at <=12% (<=3 lines) and prioritizes
// Band 2 contracts (~48%+), while 16 KB fits all 6 profile lines, all 11 principles, and all 5 hard contracts;
// legacy v0.5 mode preserves the 4 KB 6-profile / 9-principle distribution for A/B comparison.
func TestResidentSharesFitProfileCoreAndPrinciples(t *testing.T) {
	var cs []Candidate
	for i, n := range []int{136, 169, 114, 193, 135, 156} {
		cs = append(cs, sized(i, fmt.Sprintf("prof%d", i), BucketProfile, true, 200-i, n-12+len(ProfileTag)))
	}
	for i, n := range []int{230, 200, 320, 111, 108, 140, 150, 130, 125, 120, 135} {
		cs = append(cs, sized(10+i, fmt.Sprintf("princ%d", i), BucketPrinciple, true, 150-i, n))
	}
	for i := 0; i < 34; i++ {
		c := sized(30+i, fmt.Sprintf("cont%d", i), BucketContract, true, 140-i, 90+(i*13)%80)
		c.Polarity = []string{"check", "act", "communicate", "route"}[i%4]
		c.Hard = i < 5
		cs = append(cs, c)
	}
	for _, room := range []int{4096, 8192, 16384} {
		alloc := AllocateStandingBudget(room)
		got := ResidentWithin(cs, room, ResidentMostFor(room))
		n := map[string]int{}
		bytes := map[string]int{}
		total, hard := 0, 0
		for _, c := range got {
			n[c.Bucket]++
			sz := len(c.Text) + residentOverhead
			bytes[c.Bucket] += sz
			total += sz
			if strings.HasPrefix(c.Text, HardTag) {
				hard++
			}
		}
		if total > room {
			t.Errorf("room %d: %d bytes > %d", room, total, room)
		}
		if n[BucketProfile] == 0 || n[BucketProfile] > alloc.MaxProfileLines {
			t.Errorf("room %d: profile lines = %d, want in [1, %d] (%v)", room, n[BucketProfile], alloc.MaxProfileLines, n)
		}
		if n[BucketPrinciple] == 0 {
			t.Errorf("room %d: principles starved (%v)", room, n)
		}
		if n[BucketContract] == 0 || hard == 0 || hard > HardContractLimitFor(room) {
			t.Errorf("room %d: contracts = %d, hard tags = %d (max %d)", room, n[BucketContract], hard, HardContractLimitFor(room))
		}
		if room == 4096 {
			if float64(bytes[BucketProfile])/float64(room) > 0.12 {
				t.Errorf("4 KB: [画] exceeded 12%% cap: %d B (%.2f%%)", bytes[BucketProfile], 100*float64(bytes[BucketProfile])/float64(room))
			}
			if bytes[BucketContract] < alloc.Cap2 {
				t.Errorf("4 KB: contracts squeezed to %d B (want >= %d B)", bytes[BucketContract], alloc.Cap2)
			}
		}
		if room == 16384 {
			if n[BucketProfile] != 6 {
				t.Errorf("16 KB: profile lines = %d, want all 6 (%v)", n[BucketProfile], n)
			}
			if hard != 5 {
				t.Errorf("16 KB: hard tags = %d, want all 5 (within 16 KB cap %d)", hard, HardContractLimitFor(room))
			}
			if n[BucketPrinciple] != 11 {
				t.Errorf("16 KB: principle lines = %d, want all 11", n[BucketPrinciple])
			}
		}
		// Legacy v0.5 mode still satisfies the original v0.4.1/v0.5 6-profile / >=9-principle regression test.
		gotV05, _ := ResidentWithinWithOptions(cs, room, ResidentMostFor(room), ResidentOptions{AllocMode: StandingAllocV05})
		n05 := map[string]int{}
		total05 := 0
		for _, c := range gotV05 {
			n05[c.Bucket]++
			total05 += len(c.Text) + residentOverhead
		}
		if total05 > room || n05[BucketProfile] != 6 || n05[BucketPrinciple] < 9 {
			t.Errorf("v05 mode room %d: total=%d profile=%d principle=%d", room, total05, n05[BucketProfile], n05[BucketPrinciple])
		}
	}
}

// The section tags are the short forms; the old long forms are still stripped.
func TestStandingTagsShort(t *testing.T) {
	if StandingPrefix(BucketProfile, false, "") != "[画]" || StandingPrefix(BucketPrinciple, false, "") != "[原]" ||
		StandingPrefix(BucketContract, true, "check") != "" || HardTag != "[硬]" {
		t.Error("standing tags")
	}
	for _, tag := range []string{ProfileTag, PrincipleTag, HardTag} {
		if len(tag) != 5 {
			t.Errorf("tag %q is %d bytes, want 5", tag, len(tag))
		}
	}
	for _, s := range []string{"[原]先小块地试种", "【原则】先小块地试种", "【画像】先小块地试种", "[硬]先小块地试种"} {
		if StripStandingTag(s) != "先小块地试种" {
			t.Errorf("StripStandingTag(%q) = %q", s, StripStandingTag(s))
		}
	}
}

// Cold start: three wordings of "逐个对照标签清单核对果酱" stand as one line; different rules that merely share a few words
// both stand.
func TestColdStartDedupNearDuplicateContracts(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	add := func(id, text string, count int) {
		st.Entries[id] = &entry.Entry{ID: id, Facet: entry.Interaction, Origin: entry.Behavior, Status: entry.Stable,
			Text: text, Count: count, Last: "2026-11-25", Tagged: true,
			Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
			Evidence: []entry.Evidence{{Source: entry.SrcAsk, Ref: "a/" + id, Day: "2026-11-25", Who: entry.WhoSelf, Quote: "q " + id}}}
	}
	add("i-aaaaaaaa01", "用户要求装罐时先贴一张总标签，再逐个对照标签清单核对果酱，并按清单写明内容（水果品种、熬制日期、糖度、净含量和保质期）；标不全的要写清缺了哪项和该由谁补。", 5)
	add("i-aaaaaaaa02", "用户要求没贴全的罐子照实挑出来，并写明缺的项目、补贴方式、补贴时是否需要店长看；标不全的要写清缺了什么、该由谁补，逐个对照标签清单。", 4)
	add("i-aaaaaaaa03", "用户要求装罐完成后逐个对照标签清单核对果酱，标不全的要写清缺了哪项和该由谁来补。", 3)
	add("i-aaaaaaaa04", "用户要求烤整盘饼干前先试烤两三块并调好火候，不接受直接把整盘送进烤炉。", 3)
	add("i-aaaaaaaa05", "用户在装罐中要求没拧紧的盖子必须重新拧好，不能随手放过。", 3)
	add("i-aaaaaaaa06", "用户反感花坛里的塑料假花，要求用应季鲜花与错落层次，不滥用彩色石子。", 3)

	res, _, err := PageWith(st, nil, nil, Params{Contribution: "memory", Limit: 50, ResidentBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	stood := map[string]bool{}
	for _, e := range res.Entries {
		if e.Standing {
			stood[e.ID] = true
		}
	}
	dups := 0
	for _, id := range []string{"i-aaaaaaaa01", "i-aaaaaaaa02", "i-aaaaaaaa03"} {
		if stood[id] {
			dups++
		}
	}
	if dups != 1 {
		t.Errorf("jar-label wordings standing = %d, want 1 (%v)", dups, stood)
	}
	for _, id := range []string{"i-aaaaaaaa04", "i-aaaaaaaa05", "i-aaaaaaaa06"} {
		if !stood[id] {
			t.Errorf("distinct rule %s was deduplicated away (%v)", id, stood)
		}
	}
	if coldAlike("用户要求助手先浇花", "用户要求助手先剪枝") {
		t.Error("two short different rules read as one")
	}
}
