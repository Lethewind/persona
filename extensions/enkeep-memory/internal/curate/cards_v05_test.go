package curate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
)

// All fixtures in this file use strictly synthetic placeholders.

// Verify deep dimensions (thinking_style, decision_style, cares_about, how_to_collaborate),
// PortraitSummary marked 仅供参考, mandatory [转述 · 来自 <SpeakerName>] across Card/PersonProfile/RenderProfile/Export,
// and script-contamination filtering during applyCard.
func TestV05CardsDeepDimsPortraitSummaryAndReportedProvenance(t *testing.T) {
	c := cardCurator(t)
	c.St.S.Contacts[pA].Name = "person-alpha"
	c.St.S.Contacts[pA].PortraitTier = entry.PortraitTierFocus
	c.St.S.Contacts[pB] = &entry.Contact{Person: pB, Name: "person-beta", Ties: map[string]int{people.TieGroup: 2}, Score: 2, Last: "2026-11-05"}

	if err := c.BindPersonAlias(pA, "甲代号"); err != nil {
		t.Fatal(err)
	}

	// First-hand fact + observations supporting deep dimensions (some reported by person-beta with ReportedBy + AuthReportedByOther).
	a1 := c.Observe(&entry.Entry{
		Facet: entry.People, Grain: entry.Action, Person: pA, Part: entry.PartFact, Type: "role",
		Text: "负责社区图书馆周末借阅台", Domain: entry.Work, Impact: entry.Impact{Moment: "kb_lookup"},
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/g1", Day: "2026-11-02", N: 1, Who: pA, Speaker: "person-alpha", Quote: "周末借阅台我来负责"}},
	}, "t")
	a2 := c.Observe(&entry.Entry{
		Facet: entry.People, Grain: entry.Action, Person: pA, Part: entry.PartFact, Type: "shared_focus",
		Text: "下月将主导稳定性专项治理", Domain: entry.Work, ReportedOnly: true, Impact: entry.Impact{Moment: "kb_lookup"},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/g2", Day: "2026-11-03", N: 2,
			Who: pB, Speaker: "person-beta", Reported: true, Authority: entry.AuthReportedByOther, ReportedBy: "person-beta",
			Quote: "person-beta 说 person-alpha 下月要主导稳定性专项治理",
		}},
	}, "t")
	a3 := c.Observe(&entry.Entry{
		Facet: entry.People, Grain: entry.Action, Person: pA, Part: entry.PartInferred, Inferred: true, Type: "thinking_style",
		Text: "修补旧书先从装订线走向反推破损原因", Domain: entry.Work, Impact: entry.Impact{Moment: "kb_lookup"},
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/g3", Day: "2026-11-04", N: 1, Who: pA, Speaker: "person-alpha", Quote: "先看装订线再定位破损页"}},
	}, "t")
	a4 := c.Observe(&entry.Entry{
		Facet: entry.People, Grain: entry.Action, Person: pA, Part: entry.PartInferred, Inferred: true, Type: "decision_style",
		Text: "挑选果苗看重根系长度与嫁接记录", Domain: entry.Work, ReportedOnly: true, Impact: entry.Impact{Moment: "kb_lookup"},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/g4", Day: "2026-11-05", N: 4,
			Who: pB, Speaker: "person-beta", Reported: true, Authority: entry.AuthReportedByOther, ReportedBy: "person-beta",
			Quote: "person-alpha 挑果苗都会问根系和嫁接记录",
		}},
	}, "t")
	a5 := c.Observe(&entry.Entry{
		Facet: entry.People, Grain: entry.Action, Person: pA, Part: entry.PartInferred, Inferred: true, Type: "cares_about",
		Text: "非常关注温室夜间保温时长", Domain: entry.Work, Impact: entry.Impact{Moment: "kb_lookup"},
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/g5", Day: "2026-11-06", N: 2, Who: pA, Speaker: "person-alpha", Quote: "温室夜里必须保持 15 度以上"}},
	}, "t")
	a6 := c.Observe(&entry.Entry{
		Facet: entry.People, Grain: entry.Action, Person: pA, Part: entry.PartInferred, Inferred: true, Type: "how_to_collaborate",
		Text: "嫁接苹果苗时先削斜面再绑两道麻绳最容易成活", Domain: entry.Work, Impact: entry.Impact{Moment: "kb_lookup"},
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/g6", Day: "2026-11-07", N: 1, Who: pA, Speaker: "person-alpha", Quote: "先削斜面再绑两道麻绳就行"}},
	}, "t")
	_ = []string{a1, a2, a3, a4, a5, a6}

	m := cardsAnswer(func(in map[string]any) any {
		it, _ := cardIDs(in)
		// Verify reported_by is passed to the card model for reported observations.
		foundReportedBy := false
		for _, raw := range in["items"].([]any) {
			item := raw.(map[string]any)
			if item["reported_by"] == "person-beta" {
				foundReportedBy = true
			}
		}
		if !foundReportedBy {
			t.Errorf("cardInput items missing reported_by=person-beta: %+v", in["items"])
		}
		return map[string]any{
			"lines": []any{
				map[string]any{"line": "", "key": "n1", "part": "fact", "dim": "role", "text": "负责社区图书馆周末借阅台", "items": []string{it["负责社区图书馆周末借阅台"]}},
				map[string]any{"line": "", "key": "n2", "part": "fact", "dim": "shared_focus", "text": "下月将主导稳定性专项治理", "items": []string{it["下月将主导稳定性专项治理"]}},
				map[string]any{"line": "", "key": "n3", "part": "inferred", "dim": "thinking_style", "text": "修书偏好从装订线走向反推破损原因", "items": []string{it["修补旧书先从装订线走向反推破损原因"]}},
				map[string]any{"line": "", "key": "n4", "part": "inferred", "dim": "decision_style", "text": "挑果苗看重根系与嫁接记录", "items": []string{it["挑选果苗看重根系长度与嫁接记录"]}},
				map[string]any{"line": "", "key": "n5", "part": "inferred", "dim": "cares_about", "text": "核心关注温室夜间保温时长", "items": []string{it["非常关注温室夜间保温时长"]}},
				map[string]any{"line": "", "key": "n6", "part": "inferred", "dim": "how_to_collaborate", "text": "嫁接前备好斜面刀、麻绳与两种砧木最易成活", "items": []string{it["嫁接苹果苗时先削斜面再绑两道麻绳最容易成活"]}},
				// Contaminated stray Cyrillic line must be dropped.
				map[string]any{"line": "", "key": "n7", "part": "inferred", "dim": "style", "text": "沟通област风格", "items": []string{}},
			},
			"skip":             []string{},
			"advice":           "去苗圃挑果苗时先带上根系照片、嫁接记录与备选品种。",
			"portrait_summary": "社区图书馆周末借阅台负责人，下月将推进稳定性治理。修书习惯从装订线出发，挑果苗看重根系与嫁接记录，嫁接时先削斜面再绑两道麻绳。",
		}
	})

	run := newRunT()
	c.RunCards(context.Background(), m, "2026-11-08", run)
	if run.Counts["cards_script_contaminated"] != 1 {
		t.Fatalf("expected 1 contaminated card text rejected, counts=%v", run.Counts)
	}

	card := c.PersonCard(pA, "2026-11-08")
	if !strings.Contains(card.PortraitSummary, "仅供参考") {
		t.Fatalf("PortraitSummary missing 仅供参考: %q", card.PortraitSummary)
	}

	// Verify all 4 deep inferred dimensions landed on the card.
	dims := map[string]bool{}
	for _, l := range card.Parts[people.SecInferred] {
		dims[l.Dim] = true
	}
	for _, wantDim := range []string{"thinking_style", "decision_style", "cares_about", "how_to_collaborate"} {
		if !dims[wantDim] {
			t.Errorf("missing deep inferred dim %q on card, got %v", wantDim, dims)
		}
	}

	// Verify kbsrc.PersonProfile and RenderProfile 100% preserve [转述 · 来自 person-beta] and satisfy CheckProfile.
	prof, _ := c.cardProfile(card, true)
	if err := kbsrc.CheckProfile(&prof); err != nil {
		t.Fatalf("CheckProfile failed: %v", err)
	}
	rendered := kbsrc.RenderProfile(&prof)
	if !strings.Contains(rendered, "[转述 · 来自 person-beta]") {
		t.Fatalf("RenderProfile missing [转述 · 来自 person-beta]:\n%s", rendered)
	}
	foundReportedFact := false
	for _, f := range prof.Facts {
		if strings.Contains(f.Text, "稳定性专项治理") && strings.Contains(f.Text, "[转述 · 来自 person-beta]") {
			foundReportedFact = true
		}
	}
	if !foundReportedFact {
		t.Fatalf("reported fact in PersonProfile missing [转述 · 来自 person-beta]: %+v", prof.Facts)
	}
	foundReportedInf := false
	for _, inf := range prof.Inferences {
		if strings.Contains(inf.Text, "根系与嫁接记录") && strings.Contains(inf.Basis, "[转述 · 来自 person-beta]") {
			foundReportedInf = true
		}
	}
	if !foundReportedInf {
		t.Fatalf("reported inference in PersonProfile.Basis missing [转述 · 来自 person-beta]: %+v", prof.Inferences)
	}

	// Verify people.ExportPersonPortraitsWithIndex exposes Focus contact with alias in Subjects, PortraitSummary, and [转述 · 来自 person-beta].
	exports := people.ExportPersonPortraitsWithIndex(people.NewCardIndex(c.cardInput("2026-11-08")), 25, c.language())
	var gotExp *entry.PersonPortraitExport
	for i := range exports {
		if exports[i].Person == pA {
			gotExp = &exports[i]
			break
		}
	}
	if gotExp == nil {
		t.Fatalf("missing Focus export for %s: %+v", pA, exports)
	}
	if !slices.Contains(gotExp.Subjects, "甲代号") || !slices.Contains(gotExp.Subjects, "person-alpha") {
		t.Errorf("Export Subjects missing alias or name: %v", gotExp.Subjects)
	}
	if !strings.Contains(gotExp.PortraitSummary, "仅供参考") {
		t.Errorf("Export PortraitSummary missing 仅供参考: %q", gotExp.PortraitSummary)
	}
	if !strings.Contains(strings.Join(gotExp.ReportedMentions, "\n"), "[转述 · 来自 person-beta]") {
		t.Errorf("Export ReportedMentions missing [转述 · 来自 person-beta]: %v", gotExp.ReportedMentions)
	}
}

// Verify RunCards and proposePeople process only Focus Roster contacts (Top 25 + manual added),
// skip explicitly excluded high-score contacts, and skip LocalOnly contacts during KB writeback.
func TestV05CardsFocusRosterGatingAndLocalOnlySkip(t *testing.T) {
	c := lockedCurator(t)
	c.Cards = PeopleCards{}
	today := "2026-11-30"

	// Create 35 synthetic contacts with descending scores plus 1 excluded top contact and 1 LocalOnly contact.
	for i := 1; i <= 35; i++ {
		pid := fmt.Sprintf("person:lark-f%d", i)
		score := (40 - i) * 3
		c.St.S.Contacts[pid] = &entry.Contact{
			Person: pid, Name: fmt.Sprintf("member-%02d", i),
			Ties: map[string]int{people.TieDM: 40 - i}, Score: score, First: "2026-11-01", Last: "2026-11-28",
		}
		cardAct(c, pid, entry.PartFact, "role", fmt.Sprintf("role-%02d", i), "chats/g1", "2026-11-20", pid, false)
	}
	// Exclude the #1 highest-scoring contact.
	if err := c.SetPersonFocus("person:lark-f1", "member-01", false); err != nil {
		t.Fatal(err)
	}
	// Manually focus a tail contact (#35).
	if err := c.SetPersonFocus("person:lark-f35", "member-35", true); err != nil {
		t.Fatal(err)
	}
	// Create a LocalOnly Focus contact (must get card folded, must NOT produce a KB person_card proposal).
	localID, err := c.CreateLocalPerson("local-placeholder", []string{"LocalNick"})
	if err != nil {
		t.Fatal(err)
	}
	cardAct(c, localID, entry.PartFact, "role", "local-role", "chats/g1", "2026-11-20", localID, false)

	called := 0
	m := cardsAnswer(func(in map[string]any) any {
		called++
		it, _ := cardIDs(in)
		var ls []any
		for text, id := range it {
			ls = append(ls, map[string]any{"line": "", "part": "fact", "dim": "role", "text": "folded-" + text, "items": []string{id}})
		}
		return map[string]any{"lines": ls, "skip": []string{}, "advice": ""}
	})

	run := newRunT()
	c.RunCards(context.Background(), m, today, run)

	// Focus Roster = 25 auto (f2..f26) + f35 (manual added) + localID (manual added, LocalOnly) = 27 contacts.
	if called != 27 {
		t.Fatalf("RunCards called %d times, want 27 (Top 25 + manual added + local, excluding f1 and f27..f34)", called)
	}
	if len(peopleClasses(c.St.S, "person:lark-f1", entry.PartFact)) != 0 {
		t.Error("excluded contact lark-f1 should not have been folded by RunCards")
	}
	if len(peopleClasses(c.St.S, "person:lark-f30", entry.PartFact)) != 0 {
		t.Error("non-focus standard contact lark-f30 should not have been folded by RunCards")
	}
	if len(peopleClasses(c.St.S, "person:lark-f35", entry.PartFact)) != 1 {
		t.Error("manually added focus contact lark-f35 should have been folded")
	}

	c.proposePeople(context.Background(), today, run)
	for _, pr := range c.St.S.Proposals {
		if pr.Kind == "person_fact" {
			t.Fatalf("person_fact proposal should not be emitted in v0.5: %+v", pr)
		}
		if pr.Target == "people/"+people.PersonID(localID) {
			t.Fatalf("LocalOnly contact %s must not generate a KB proposal", localID)
		}
		if pr.Target == "people/lark-f1" || pr.Target == "people/lark-f30" {
			t.Fatalf("excluded/non-focus contact %s must not generate a KB proposal", pr.Target)
		}
	}
}
