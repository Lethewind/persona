package overview

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestContractViolationsWindowAndRate(t *testing.T) {
	e1 := &entry.Entry{
		ID: "e-no-reconfirm", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
		Text: "登记过的书别再盖一遍章", Rejected: "反复盘问借书人", Status: entry.Stable, Origin: entry.Behavior,
		First: "2026-11-04", Last: "2026-12-03", Count: 3, Tagged: true,
		Evidence: []entry.Evidence{
			{Source: entry.SrcAssistant, Ref: "chat/old", Day: "2026-11-06", Who: entry.WhoSelf, Quote: "早就盖过章了"},
			{Source: entry.SrcAsk, Ref: "asks/1128", Day: "2026-11-28", Who: entry.WhoSelf, Quote: "盖过了别再盖"},
			{Source: entry.SrcAsk, Ref: "asks/1128", Day: "2026-11-28", Who: entry.WhoSelf, Quote: "同一本书盖了两次"},
			{Source: entry.SrcAssistant, Ref: "chat/1203", Day: "2026-12-03", Who: entry.WhoSelf, Quote: "又盖了一遍"},
		},
	}
	eHot := &entry.Entry{
		ID: "e-hot-ctx", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
		Text: "新到的书要夹书签和借阅卡", Rejected: "只把书堆在柜台上", Status: entry.Stable, Origin: entry.Behavior,
		First: "2026-12-01", Last: "2026-12-01", Count: 1, Tagged: true,
		Flags: []string{"fast_hot:2026-12-01"},
		Evidence: []entry.Evidence{
			{Source: entry.SrcAssistant, Ref: "chat/1201", Day: "2026-12-01", Who: entry.WhoSelf, Quote: "借阅卡都没夹"},
		},
	}
	st := state(e1, eHot)
	s := newState()
	s.Patterns["ov:c1"] = &Pattern{
		ID: "ov:c1", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Polarity: PolarityAct, Hard: true, ViolationCount: 3, Text: "登记过的书直接上架，不再重复盖章",
		EvidenceIDs: []string{"e-no-reconfirm"},
	}
	s.Patterns["ov:sens"] = &Pattern{
		ID: "ov:sens", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Categories: []string{entry.CatFinance}, Text: "敏感契约", EvidenceIDs: []string{"e-no-reconfirm"},
	}

	got := ContractViolations(st, s, "2026-11-26", "2026-12-10", 50)
	if len(got) != 2 {
		t.Fatalf("expected 2 stats (1 contract + 1 unabsorbed fast_hot, excluding sensitive), got %+v", got)
	}
	if got[0].ID != "ov:c1" || got[0].Recurrences != 2 || len(got[0].Days) != 2 || got[0].Per100Cards != 4.0 {
		t.Fatalf("unexpected contract stat: %+v", got[0])
	}
	if got[1].ID != "e-hot-ctx" || got[1].Kind != "fast_hot" || got[1].Recurrences != 1 || got[1].Per100Cards != 2.0 {
		t.Fatalf("unexpected fast_hot stat: %+v", got[1])
	}
}

func TestContractViolations_IgnoresNonCorrectionWithRejectedField(t *testing.T) {
	eRejOnly := &entry.Entry{
		ID:       "e-rej-only",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Type:     "rule",
		Text:     "Always dry painted bookends on wire racks",
		Rejected: "lay wet bookends flat on newspaper",
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		First:    "2026-11-28",
		Last:     "2026-12-03",
		Count:    2,
		Tagged:   true,
		Evidence: []entry.Evidence{
			{Source: entry.SrcAssistant, Ref: "chats/craft-1", Day: "2026-11-28", Who: entry.WhoSelf, Quote: "dry bookends on wire racks"},
			{Source: entry.SrcAssistant, Ref: "chats/craft-2", Day: "2026-12-03", Who: entry.WhoSelf, Quote: "use wire racks for wet bookends"},
		},
	}
	eCorr := &entry.Entry{
		ID:     "e-corr-only",
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "correction",
		Text:   "Always close varnish tins tightly after brushing",
		Status: entry.Stable,
		Origin: entry.Behavior,
		First:  "2026-12-02",
		Last:   "2026-12-02",
		Count:  1,
		Tagged: true,
		Evidence: []entry.Evidence{
			{Source: entry.SrcAssistant, Ref: "chats/craft-3", Day: "2026-12-02", Who: entry.WhoSelf, Quote: "you left the varnish tin open again"},
		},
	}
	st := state(eRejOnly, eCorr)
	s := newState()
	s.Patterns["ov:c-rej"] = &Pattern{
		ID:          "ov:c-rej",
		Facet:       string(entry.Interaction),
		Kind:        KindContract,
		Lifecycle:   Core,
		Text:        "Always dry painted bookends on wire racks",
		EvidenceIDs: []string{eRejOnly.ID},
	}
	s.Patterns["ov:c-corr"] = &Pattern{
		ID:          "ov:c-corr",
		Facet:       string(entry.Interaction),
		Kind:        KindContract,
		Lifecycle:   Core,
		Text:        "Always close varnish tins tightly after brushing",
		EvidenceIDs: []string{eCorr.ID},
	}

	got := ContractViolations(st, s, "2026-11-26", "2026-12-10", 50)
	if len(got) != 2 {
		t.Fatalf("expected 2 contract stats, got %+v", got)
	}
	if got[0].ID != "ov:c-corr" || got[0].Recurrences != 1 || len(got[0].Days) != 1 {
		t.Fatalf("expected explicit correction contract ov:c-corr with recurrences=1, got %+v", got[0])
	}
	if got[1].ID != "ov:c-rej" || got[1].Recurrences != 0 || len(got[1].Days) != 0 {
		t.Fatalf("expected non-correction Rejected-only contract ov:c-rej with recurrences=0, got %+v", got[1])
	}
}
