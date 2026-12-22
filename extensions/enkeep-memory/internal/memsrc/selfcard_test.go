package memsrc

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// selfCardTestCurrent builds one settled CurrentValue for self-card projection tests.
func selfCardTestCurrent(slot, value, qual, day string, ch entry.Channel, confirmed bool) settle.CurrentValue {
	cv := settle.CurrentValue{
		Slot:      "self|" + slot,
		Value:     value,
		Qual:      qual,
		Channel:   ch,
		Confirmed: confirmed,
	}
	if day != "" {
		cv.Vt = &entry.ValidTime{F: day, P: entry.VTPrecMonth}
		cv.Sources = []settle.EvidenceCoord{{Source: "chat", Ref: "ref-" + slot, Day: day}}
	}
	return cv
}

func selfCardTestSlotInput(slot string, cvs ...settle.CurrentValue) SelfCardSlotInput {
	spec, ok := settle.CoreSlot(slot)
	if !ok {
		panic("unknown core slot " + slot)
	}
	return SelfCardSlotInput{Spec: spec, Decision: settle.Decision{Current: cvs}}
}

// allProjectedSelfCardInputs builds one confirmed current per projected core slot
// with short synthetic English values and complete qual/source labels.
func allProjectedSelfCardInputs() []SelfCardSlotInput {
	values := map[string]string{
		"identity.name":           "Theta Fixturely",
		"identity.aliases":        "Thetty, T. Fixturely",
		"bio.birth_year":          "1901",
		"bio.hometown":            "Synth Town A",
		"edu.highest":             "synth-degree-a",
		"career.employer":         "Synth Employer A",
		"career.level":            "synth-level-e",
		"career.role":             "synth-role-a",
		"career.team":             "Synth Team A",
		"loc.city":                "Synthville",
		"lang.primary":            "English",
		"work.primary_project":    "Synth Project A",
		"contact.primary_channel": "encrypted chat",
	}
	inputs := make([]SelfCardSlotInput, 0, len(settle.CoreSlots))
	for _, spec := range settle.CoreSlots {
		if !spec.ProjectToSelfCard {
			continue
		}
		v := values[spec.Slot]
		inputs = append(inputs, selfCardTestSlotInput(spec.Slot,
			selfCardTestCurrent(spec.Slot, v, "synthetic caliber for "+spec.Slot, "2026-11", entry.ChannelTyped, true)))
	}
	return inputs
}

func TestBuildSelfCardCapsAndLabels(t *testing.T) {
	card := BuildSelfCard(allProjectedSelfCardInputs(), "en")
	if card.LineCount > SelfCardMaxLines {
		t.Fatalf("self card lines %d exceed cap %d", card.LineCount, SelfCardMaxLines)
	}
	if card.Bytes > SelfCardMaxBytes {
		t.Fatalf("self card bytes %d exceed cap %d", card.Bytes, SelfCardMaxBytes)
	}
	if len(card.Lines) != card.LineCount {
		t.Fatalf("LineCount %d != len(Lines) %d", card.LineCount, len(card.Lines))
	}
	// The locked table has 13 projected rows but the line cap is 12: the
	// lowest-priority table-order tail (contact.primary_channel) is dropped.
	if len(card.Lines) != 12 {
		t.Fatalf("expected 12 lines under the line cap, got %d (dropped=%v)", len(card.Lines), card.DroppedSlots)
	}
	if len(card.DroppedSlots) != 1 || card.DroppedSlots[0] != "contact.primary_channel" {
		t.Fatalf("expected only contact.primary_channel dropped, got %v", card.DroppedSlots)
	}
	wantSlots := []string{
		"identity.name", "identity.aliases", "bio.birth_year", "bio.hometown", "edu.highest",
		"career.employer", "career.level", "career.role", "career.team", "loc.city",
		"lang.primary", "work.primary_project",
	}
	prevRank := SelfCardRankBase + 1
	for i, l := range card.Lines {
		if l.Slot != wantSlots[i] {
			t.Errorf("line %d slot = %q, want %q", i, l.Slot, wantSlots[i])
		}
		if strings.TrimSpace(l.Qual) == "" {
			t.Errorf("line %s missing qual", l.Slot)
		}
		if strings.TrimSpace(l.SourceLabel) == "" {
			t.Errorf("line %s missing source label", l.Slot)
		}
		if !strings.Contains(l.SourceLabel, "typed") || !strings.Contains(l.SourceLabel, "2026-11") {
			t.Errorf("line %s source label %q want channel + year-month", l.Slot, l.SourceLabel)
		}
		if l.Rank >= prevRank {
			t.Errorf("ranks not descending at %s: rank %d after %d", l.Slot, l.Rank, prevRank)
		}
		prevRank = l.Rank
		if !strings.Contains(l.Text, l.Value) {
			t.Errorf("line %s text %q does not contain value %q", l.Slot, l.Text, l.Value)
		}
	}
	// The top line carries the projected name.
	if !strings.Contains(card.Lines[0].Text, "Theta Fixturely") {
		t.Fatalf("top self-card line = %q, want the name", card.Lines[0].Text)
	}
}

func TestBuildSelfCardZhWording(t *testing.T) {
	card := BuildSelfCard(allProjectedSelfCardInputs()[:3], "zh-Hans")
	if len(card.Lines) != 3 {
		t.Fatalf("got %d lines", len(card.Lines))
	}
	if card.Lines[0].Label != "姓名" || !strings.Contains(card.Lines[0].Text, "姓名：") {
		t.Fatalf("zh name line = %+v text=%q", card.Lines[0], card.Lines[0].Text)
	}
	if !strings.Contains(card.Lines[2].Text, "出生年") {
		t.Fatalf("zh birth line = %q", card.Lines[2].Text)
	}
}

func TestBuildSelfCardExcludesDisputedAndUnconfirmed(t *testing.T) {
	// A disputed challenger lives in Decision.Disputed and must never appear;
	// a C3-only unconfirmed current is a candidate but must not project.
	in := selfCardTestSlotInput("career.level",
		selfCardTestCurrent("career.level", "synth-level-e", "confirmed caliber", "2026-11", entry.ChannelTyped, true),
	)
	in.Decision.Disputed = []settle.DisputedValue{{Slot: "self|career.level", Value: "synth-level-g-rumor", Reason: "fuse_not_met"}}
	asrOnly := selfCardTestSlotInput("loc.city",
		selfCardTestCurrent("loc.city", "Synth ASR Town", "speech candidate", "2026-11", entry.ChannelASR, false),
	)
	card := BuildSelfCard([]SelfCardSlotInput{in, asrOnly}, "en")
	if len(card.Lines) != 1 || card.Lines[0].Slot != "career.level" {
		t.Fatalf("expected only the confirmed career.level line, got %+v", card.Lines)
	}
	if strings.Contains(card.Lines[0].Text, "synth-level-g-rumor") {
		t.Fatalf("disputed value leaked into self card: %q", card.Lines[0].Text)
	}
	if strings.Contains(card.Lines[0].Text, "Synth ASR Town") {
		t.Fatalf("unconfirmed ASR candidate leaked into self card")
	}
}

func TestBuildSelfCardBirthYearAnchorNotDerived(t *testing.T) {
	in := selfCardTestSlotInput("bio.birth_year",
		selfCardTestCurrent("bio.birth_year", "1901", "stated birth year anchor", "1901", entry.ChannelConfirm, true),
	)
	card1 := BuildSelfCard([]SelfCardSlotInput{in}, "en")
	card2 := BuildSelfCard([]SelfCardSlotInput{in}, "en")
	if len(card1.Lines) != 1 {
		t.Fatalf("got %d lines", len(card1.Lines))
	}
	line := card1.Lines[0]
	if !strings.Contains(line.Text, "1901") {
		t.Fatalf("birth anchor missing from %q", line.Text)
	}
	// The card renders the anchor, never a derived age.
	if strings.Contains(line.Text, "125") || strings.Contains(line.Text, "age") || strings.Contains(line.Text, "岁") {
		t.Fatalf("self card must render the anchor not a derived age: %q", line.Text)
	}
	if card1.Lines[0].Text != card2.Lines[0].Text {
		t.Fatal("self-card projection not deterministic")
	}
}

func TestBuildSelfCardBudgetAlwaysHolds(t *testing.T) {
	inputs := allProjectedSelfCardInputs()
	// Inflate every value and qualifier with long synthetic runs.
	for i := range inputs {
		for j := range inputs[i].Decision.Current {
			inputs[i].Decision.Current[j].Value = strings.Repeat("v", 220)
			inputs[i].Decision.Current[j].Qual = strings.Repeat("q", 220)
		}
	}
	card := BuildSelfCard(inputs, "en")
	if card.LineCount > SelfCardMaxLines {
		t.Fatalf("line cap violated: %d", card.LineCount)
	}
	if card.Bytes > SelfCardMaxBytes {
		t.Fatalf("byte cap violated: %d > %d", card.Bytes, SelfCardMaxBytes)
	}
	for _, l := range card.Lines {
		// Under adversarial inflation, the full caliber and source suffix must
		// survive in Text (only the middle value is truncated). The per-line 240 B
		// target bounds the value region when the suffix is normally sized; the
		// segment caps above remain the hard outer limits.
		if !strings.Contains(l.Text, l.Qual) {
			t.Errorf("line %s lost its full qualifier in Text (%d bytes)", l.Slot, len(l.Text))
		}
		if l.SourceLabel != "" && !strings.Contains(l.Text, l.SourceLabel) {
			t.Errorf("line %s lost its source label in Text", l.Slot)
		}
	}
}

func TestCoreSlotSignatureCoversNonProjectedSlots(t *testing.T) {
	base := allProjectedSelfCardInputs()
	sig1 := CoreSlotSignature(base)
	sig2 := CoreSlotSignature(allProjectedSelfCardInputs())
	if sig1 != sig2 {
		t.Fatal("same inputs must give the same core signature")
	}
	// Change a NON-projected sensitive slot (family.partner_status): the freeze
	// break signal must still move.
	changed := allProjectedSelfCardInputs()
	changed = append(changed, selfCardTestSlotInput("family.partner_status",
		selfCardTestCurrent("family.partner_status", "partnered", "user confirmed", "2026-11", entry.ChannelConfirm, true)))
	if CoreSlotSignature(changed) == sig1 {
		t.Fatal("signature must include non-projected core slot changes")
	}
}

// The narrow freeze signature tracks only C0/C1 currents; a change between
// two ordinary C2 typed values must not move it, while a C1 correction or
// C0 confirmation must.
func TestCoreCorrectionSignatureOnlyTracksC0C1(t *testing.T) {
	mk := func(ch entry.Channel, value string) []SelfCardSlotInput {
		return []SelfCardSlotInput{selfCardTestSlotInput("loc.city",
			selfCardTestCurrent("loc.city", value, "q", "2026-11", ch, true))}
	}
	c2a := CoreCorrectionSignature(mk(entry.ChannelTyped, "Synthville"))
	c2b := CoreCorrectionSignature(mk(entry.ChannelTyped, "Synth Town B"))
	if c2a != c2b {
		t.Fatal("C2 typed value changes must not move the C0/C1 freeze signature")
	}
	if c1 := CoreCorrectionSignature(mk(entry.ChannelCorrect, "Synth Town B")); c1 == c2a {
		t.Fatal("a C1 correction must move the C0/C1 freeze signature")
	}
	if c0 := CoreCorrectionSignature(mk(entry.ChannelConfirm, "Synthville")); c0 == c2a {
		t.Fatal("a C0 confirmation must move the C0/C1 freeze signature")
	}
}

func TestBuildSelfCardExcludesHistoryEraCurrents(t *testing.T) {
	histCV := selfCardTestCurrent("bio.hometown", "Synth Archive Town", "", "2019-05", entry.ChannelTyped, true)
	histCV.Era = entry.EraHistory
	histIn := selfCardTestSlotInput("bio.hometown", histCV)

	histDepCV := selfCardTestCurrent("family.dependents", "Synth Dependent Alpha", "", "2019-05", entry.ChannelTyped, true)
	histDepCV.Era = entry.EraHistory
	histDepIn := selfCardTestSlotInput("family.dependents", histDepCV)

	emptyHometown := selfCardTestSlotInput("bio.hometown")
	emptyDep := selfCardTestSlotInput("family.dependents")

	liveCV := selfCardTestCurrent("identity.name", "Theta Fixturely", "stated", "2026-11", entry.ChannelConfirm, true)
	liveIn := selfCardTestSlotInput("identity.name", liveCV)

	// History-only empty stable slot must not enter the self card or standing surface.
	cardOnlyHist := BuildSelfCard([]SelfCardSlotInput{histIn}, "en")
	if len(cardOnlyHist.Lines) != 0 || cardOnlyHist.Bytes != 0 {
		t.Fatalf("history-era current must not reach self card: %+v", cardOnlyHist)
	}
	cardZh := BuildSelfCard([]SelfCardSlotInput{histIn}, "zh-Hans")
	if len(cardZh.Lines) != 0 {
		t.Fatalf("history-era current must not reach zh self card: %+v", cardZh)
	}

	// Normal live values remain unaffected when history-only slots are present,
	// while the atlas leak-defense set still guards ALL confirmed values
	// (including history-filled sensitive stable slots such as family.dependents).
	atlasIn := AtlasInput{
		Entities: []AtlasEntityDir{
			{Name: "Synth Archive Town", Kind: "org"},
			{Name: "Synth Dependent Alpha", Kind: "person"},
			{Name: "Synth Safe Entity", Kind: "person"},
		},
	}
	surfLive := CompileSelfCardSurface(SurfaceCompileInput{
		AsOfDay:    "2026-12-15",
		Lang:       "en",
		SlotInputs: []SelfCardSlotInput{liveIn, emptyHometown, emptyDep},
		Atlas:      atlasIn,
	})
	surfWithHist := CompileSelfCardSurface(SurfaceCompileInput{
		AsOfDay:    "2026-12-15",
		Lang:       "en",
		SlotInputs: []SelfCardSlotInput{liveIn, histIn, histDepIn},
		Atlas:      atlasIn,
	})
	if len(surfWithHist.SelfCard.Lines) != 1 || surfWithHist.SelfCard.Lines[0].Slot != "identity.name" {
		t.Fatalf("expected only live identity.name on self card, got %+v", surfWithHist.SelfCard.Lines)
	}
	for _, e := range surfWithHist.Entries {
		if e.ID == "w2:selfcard:bio.hometown" ||
			strings.Contains(e.Text, "Synth Archive Town") ||
			strings.Contains(e.Text, "Synth Dependent Alpha") {
			t.Fatalf("history-era value leaked into standing surface entry: %+v", e)
		}
	}
	// Both history-filled confirmed values must remain in the leak-defense set and
	// block matching atlas lines.
	hasHometownGuard, hasDepGuard := false, false
	for _, cv := range surfWithHist.CoreValues {
		if cv.Slot == "bio.hometown" && cv.Value == "Synth Archive Town" {
			hasHometownGuard = true
		}
		if cv.Slot == "family.dependents" && cv.Value == "Synth Dependent Alpha" {
			hasDepGuard = true
		}
	}
	if !hasHometownGuard || !hasDepGuard {
		t.Fatalf("history-era confirmed values must stay in CoreValues leak-defense set, got %+v", surfWithHist.CoreValues)
	}
	if len(surfWithHist.Atlas.BlockedLeaks) < 2 {
		t.Fatalf("atlas must block lines containing history-era core values, blocked=%+v", surfWithHist.Atlas.BlockedLeaks)
	}
	gate := RunExitGate(surfWithHist)
	if !gate.Pass || gate.MapSlotValueLeaks != 0 {
		t.Fatalf("exit gate must pass with 0 leaks after blocking history-era values: %+v", gate)
	}
	if surfWithHist.CoreSig != surfLive.CoreSig {
		t.Fatalf("history-era fill on an empty slot must not change CoreSlotSignature: %q vs %q", surfWithHist.CoreSig, surfLive.CoreSig)
	}
	histConfirm := histCV
	histConfirm.Channel = entry.ChannelConfirm
	if CoreCorrectionSignature([]SelfCardSlotInput{liveIn, selfCardTestSlotInput("bio.hometown", histConfirm), emptyDep}) !=
		CoreCorrectionSignature([]SelfCardSlotInput{liveIn, emptyHometown, emptyDep}) {
		t.Fatal("history-era fill on an empty slot must not change CoreCorrectionSignature")
	}

	// A live bio.hometown value projects normally.
	liveHometown := selfCardTestSlotInput("bio.hometown",
		selfCardTestCurrent("bio.hometown", "Synth Live Town", "stated", "2026-11", entry.ChannelTyped, true),
	)
	cardLive := BuildSelfCard([]SelfCardSlotInput{liveHometown}, "en")
	if len(cardLive.Lines) != 1 || cardLive.Lines[0].Slot != "bio.hometown" || cardLive.Lines[0].Value != "Synth Live Town" {
		t.Fatalf("live bio.hometown must project normally, got %+v", cardLive.Lines)
	}
}

// TestCoreSignaturesPureLiveGoldenAndHistoryInvariance locks the exact 15-slot
// SHA-256 signature prefix against the pre-history-isolation algorithm so pure
// live upgrades never break same-day FrozenCoreSig reuse, while verifying that
// history-era fills on empty stable slots leave both signatures unchanged.
func TestCoreSignaturesPureLiveGoldenAndHistoryInvariance(t *testing.T) {
	empty15 := make([]SelfCardSlotInput, 0, len(settle.CoreSlots))
	for _, spec := range settle.CoreSlots {
		empty15 = append(empty15, SelfCardSlotInput{Spec: spec})
	}
	if got := CoreSlotSignature(empty15); got != "ab5cae382d460b8d" {
		t.Fatalf("empty 15-slot CoreSlotSignature = %q, want golden %q", got, "ab5cae382d460b8d")
	}
	if got := CoreCorrectionSignature(empty15); got != "ab5cae382d460b8d" {
		t.Fatalf("empty 15-slot CoreCorrectionSignature = %q, want golden %q", got, "ab5cae382d460b8d")
	}

	live15 := make([]SelfCardSlotInput, 0, len(settle.CoreSlots))
	withHist15 := make([]SelfCardSlotInput, 0, len(settle.CoreSlots))
	for _, spec := range settle.CoreSlots {
		var liveIn SelfCardSlotInput
		switch spec.Slot {
		case "identity.name":
			liveIn = selfCardTestSlotInput(spec.Slot,
				selfCardTestCurrent(spec.Slot, "Theta Fixturely", "confirmed", "2026-11", entry.ChannelConfirm, true))
		case "loc.city":
			liveIn = selfCardTestSlotInput(spec.Slot,
				selfCardTestCurrent(spec.Slot, "Synthville", "corrected", "2026-11", entry.ChannelCorrect, true))
		case "career.level":
			liveIn = selfCardTestSlotInput(spec.Slot,
				selfCardTestCurrent(spec.Slot, "synth-level-e", "stated", "2026-11", entry.ChannelTyped, true))
		default:
			liveIn = SelfCardSlotInput{Spec: spec}
		}
		live15 = append(live15, liveIn)

		histIn := liveIn
		if spec.Slot == "bio.hometown" {
			hcv := selfCardTestCurrent("bio.hometown", "Synth Archive Town", "", "2019-05", entry.ChannelConfirm, true)
			hcv.Era = entry.EraHistory
			histIn = selfCardTestSlotInput("bio.hometown", hcv)
		}
		withHist15 = append(withHist15, histIn)
	}

	const wantLiveSlotSig = "7887723c3174e034"
	const wantLiveCorrSig = "07eb3d7384f4e640"
	if got := CoreSlotSignature(live15); got != wantLiveSlotSig {
		t.Fatalf("pure-live 15-slot CoreSlotSignature = %q, want golden %q", got, wantLiveSlotSig)
	}
	if got := CoreCorrectionSignature(live15); got != wantLiveCorrSig {
		t.Fatalf("pure-live 15-slot CoreCorrectionSignature = %q, want golden %q", got, wantLiveCorrSig)
	}
	if got := CoreSlotSignature(withHist15); got != wantLiveSlotSig {
		t.Fatalf("15-slot CoreSlotSignature shifted on history fill: %q vs %q", got, wantLiveSlotSig)
	}
	if got := CoreCorrectionSignature(withHist15); got != wantLiveCorrSig {
		t.Fatalf("15-slot CoreCorrectionSignature shifted on history fill: %q vs %q", got, wantLiveCorrSig)
	}
}

// TestBuildSelfCardIncludesMixedEraEntry verifies that an entry carrying both
// history and live evidence settles on the live lane (Era == "") and projects
// onto the standing self card normally.
func TestBuildSelfCardIncludesMixedEraEntry(t *testing.T) {
	spec, ok := settle.CoreSlot("bio.hometown")
	if !ok {
		t.Fatal("missing bio.hometown core slot")
	}
	d := settle.Settle(settle.Input{
		Slot: "self|bio.hometown",
		Spec: spec,
		AsOf: "2026-12-15",
		Records: []settle.Record{{
			ID:    "mixed-hometown",
			Slot:  "self|bio.hometown",
			Value: "Synth Mixed Town",
			Kind:  entry.KindState,
			Qual:  "stated",
			Vt:    &entry.ValidTime{F: "2026-11", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evs: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/synth-hist", Day: "2019-05-01", N: 1, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory},
				{Source: entry.SrcChat, Ref: "chats/synth-live", Day: "2026-11-10", N: 2, Who: entry.WhoSelf, Role: "user"},
			},
		}},
	})
	if len(d.Current) != 1 || d.Current[0].Era != "" || !d.Current[0].Confirmed {
		t.Fatalf("mixed-era entry must settle as live confirmed current: %+v", d.Current)
	}
	in := SelfCardSlotInput{Spec: spec, Decision: d}
	card := BuildSelfCard([]SelfCardSlotInput{in}, "en")
	if len(card.Lines) != 1 || card.Lines[0].Slot != "bio.hometown" || card.Lines[0].Value != "Synth Mixed Town" {
		t.Fatalf("mixed-era entry must project onto self card, got %+v", card.Lines)
	}
	surf := CompileSelfCardSurface(SurfaceCompileInput{
		AsOfDay:    "2026-12-15",
		Lang:       "en",
		SlotInputs: []SelfCardSlotInput{in},
	})
	if len(surf.SelfCard.Lines) != 1 || surf.SelfCard.Lines[0].Value != "Synth Mixed Town" {
		t.Fatalf("mixed-era entry missing from compiled surface: %+v", surf.SelfCard.Lines)
	}
}
