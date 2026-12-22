package curate

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

// Synthetic seeds only (work-type placeholders): what an import keeps, merges and leaves out, and that a seed starts
// a candidate and goes out only once the user's own records bear it out.
func TestSeedImport(t *testing.T) {
	m := &funcModel{answer: func(step string, in map[string]any) any {
		var out []any
		for _, it := range in["items"].([]any) {
			x := it.(map[string]any)
			cat := ""
			if strings.Contains(x["text"].(string), "占位私事") {
				cat = "health" // the model's reading: the third filter
			}
			out = append(out, map[string]any{"i": x["i"], "category": cat})
		}
		return map[string]any{"items": out}
	}}
	c, _ := newCurator(t, m, "review")
	c.St.Lock()
	own := c.create(&entry.Entry{Facet: entry.Interaction, Grain: entry.Class, Text: "浇花先浇根部再浇叶面", Status: entry.Stable}, "t")
	c.St.Unlock()
	f := SeedFormat{Source: "notes", Items: []SeedItem{
		{ID: "r1", Kind: "rule", Text: "修剪月季时直接剪，不留残桩", Hard: true, Confirmed: "2026-03-01"},
		{ID: "r2", Kind: "rule", Text: "浇花先浇根部再浇叶面", Confirmed: "2026-03-01"},                       // the curator has it: merged
		{ID: "f1", Kind: "fact", Text: "在推进占位项目的发布流程", Confirmed: "2026-03-01", Expiring: "recent"}, // new
		{ID: "f2", Kind: "fact", Text: "打算明年买房", Confirmed: "2026-03-01"},                           // keyword: tagged finance
		{ID: "f3", Kind: "fact", Text: "每周固定剪草", Category: "健康", Confirmed: "2026-03-01"},           // category: tagged health
		{ID: "f4", Kind: "fact", Text: "占位私事的安排", Confirmed: "2026-03-01"},                          // the model: tagged health
		{ID: "f5", Kind: "fact", Text: "没有确认过的一条", Confirmed: ""},                                   // unconfirmed
		{ID: "f6", Kind: "fact", Text: "护照下月到期要续", Confirmed: "2026-03-01"},                         // keyword: tagged legal_id
		{ID: "r1", Kind: "rule", Text: "同一个编号又来一次", Confirmed: "2026-03-01"},                        // duplicate id
	}}
	ctx := context.Background()
	r, err := c.ImportSeeds(ctx, f, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.New != 6 || r.Merged != 1 || r.Skipped[SeedSensitive] != 0 || r.Skipped[SeedUnconfirmed] != 1 || r.Skipped[SeedDuplicate] != 1 {
		t.Fatalf("preview: %+v", r)
	}
	if len(c.St.S.Entries) != 1 {
		t.Fatalf("a preview wrote: %d entries", len(c.St.S.Entries))
	}
	if r, err = c.ImportSeeds(ctx, f, true, 0); err != nil || !r.Applied || r.New != 6 {
		t.Fatalf("apply: %+v %v", r, err)
	}
	if !slices.Contains(own.Flags, seedMark("notes", "r2")) {
		t.Fatalf("merged entry not marked: %v", own.Flags)
	}
	var seed *entry.Entry
	for _, e := range c.St.S.Entries {
		if e.Origin == entry.Seed && e.Seed.ID == "r1" {
			seed = e
		}
		// E9: an item in a category comes in tagged, never untagged; the resident exits keep it out (K22 off).
		want := map[string][]string{"f2": {entry.CatFinance}, "f3": {entry.CatHealth}, "f4": {entry.CatHealth}, "f6": {entry.CatLegalID}}
		if e.Origin == entry.Seed && e.Seed != nil {
			if w, ok := want[e.Seed.ID]; ok && (!slices.Equal(e.Cats(), w) || e.Resident(c.St.S.Switches)) {
				t.Fatalf("seed %s: categories %v (want %v)", e.Seed.ID, e.Cats(), w)
			} else if !ok && e.IsSensitive() {
				t.Fatalf("a general seed tagged: %+v", e)
			}
		}
	}
	if seed == nil || seed.Status != entry.Stable || !export.Usable(c.St.S, seed) || seed.LedgerRef == "" {
		t.Fatalf("a user_confirmed seed takes effect immediately and links ledger: %+v", seed)
	}
	// Settle keeps user_confirmed seeds Stable; K21 off still blocks export.Usable.
	c.St.Lock()
	d, _ := Settle(c.St.S, seed, tally(c.St.S, seed), "2026-03-15")
	if d.Status != entry.Stable || !export.Usable(c.St.S, seed) {
		t.Fatalf("settled user_confirmed seed: %+v", d)
	}
	c.St.S.Switches = map[string]entry.SwitchSetting{entry.K21Seeds: {Value: "off", By: "user"}}
	if export.Usable(c.St.S, seed) {
		t.Fatal("K21 off: a seed still goes out")
	}
	c.St.S.Switches = nil
	c.St.Unlock()
	// The same source again: the same items are the same, a changed text is updated.
	f.Items[0].Text = "修剪月季时直接剪，剪完再施肥"
	if r, err = c.ImportSeeds(ctx, f, true, 0); err != nil || r.Updated != 1 || r.Same != 5 || r.New != 0 {
		t.Fatalf("again: %+v %v", r, err)
	}
	if seed.Text != "修剪月季时直接剪，剪完再施肥" {
		t.Fatalf("not updated: %q", seed.Text)
	}
	st := c.Seeds(export.Usable)
	if !st.On || st.BySource["notes"]["stable"] != 6 || st.Merged != 1 || len(st.Imports) != 2 {
		t.Fatalf("status: %+v", st)
	}
}

// Without a model the sensitive check cannot run: nothing is imported, nothing written.
func TestSeedImportNeedsModel(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Model = nil
	_, err := c.ImportSeeds(context.Background(), SeedFormat{Source: "notes", Items: []SeedItem{{ID: "a", Kind: "rule", Text: "占位规则", Confirmed: "2026-03-01"}}}, true, 0)
	if err == nil || len(c.St.S.Entries) != 0 {
		t.Fatalf("imported unchecked: %v", err)
	}
}

// The general format is strict: unknown fields, no source or too many items are refused.
func TestParseSeeds(t *testing.T) {
	if _, err := ParseSeeds([]byte(`{"source":"notes","items":[{"id":"a","kind":"rule","text":"x","confirmed":"2026-03-01"}]}`)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"source":"","items":[{"id":"a"}]}`, `{"source":"a b","items":[{"id":"a"}]}`, `{"source":"n","items":[],"x":1}`, `{"source":"n","items":[]}`} {
		if _, err := ParseSeeds([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// The tool's schema no longer lists "" for expiring (Gemini refuses an empty enum value), but a caller that still
// sends it imports as before: no expiry.
func TestParseSeedsTakesAnEmptyExpiring(t *testing.T) {
	f, err := ParseSeeds([]byte(`{"source":"notes","items":[{"id":"a","kind":"rule","text":"x","confirmed":"2026-03-01","expiring":""}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if f.Items[0].Expiring != "" {
		t.Fatalf("expiring = %q", f.Items[0].Expiring)
	}
}

// module core test 2: two-tier controlled seed import.
//   - user_confirmed guardrail/rule immediately enter ledger-state.json as Active/Hard and ExportResident(),
//     and pure guardrails receive GuardrailExempt=true;
//   - hypothesis seeds stay Candidate / StatusProposed with 0 resident injection until user confirmation,
//     and enqueue Tier 2 confirmation proposals;
//   - secret-bearing seeds are 100% rejected regardless of TrustLevel;
//   - person_note attaches to a LocalOnly Focus contact.
func TestTwoTierSeedsConfirmedAndHypothesis(t *testing.T) {
	m := &funcModel{answer: func(_ string, in map[string]any) any {
		var out []any
		for _, it := range in["items"].([]any) {
			x := it.(map[string]any)
			out = append(out, map[string]any{"i": x["i"], "category": ""})
		}
		return map[string]any{"items": out}
	}}
	c, _ := newCurator(t, m, "review")
	ctx := context.Background()

	f := SeedFormat{
		Source: "migrated",
		Items: []SeedItem{
			{
				ID:         "g-confirmed",
				Kind:       "guardrail",
				Text:       "不要把刚浇过水的盆栽误判为积水烂根",
				TrustLevel: entry.SeedTrustUserConfirmed,
				Confirmed:  "2026-11-01",
				Provenance: "notes/guardrails.md#L1",
			},
			{
				ID:         "r-hard",
				Kind:       "rule",
				Text:       "嫁接苹果枝时必须用同龄砧木，不要用生虫的枝条",
				Hard:       true,
				Scope:      "runtime:assistant",
				TrustLevel: entry.SeedTrustUserConfirmed,
				Confirmed:  "2026-11-01",
			},
			{
				ID:          "f-confirmed",
				Kind:        "fact",
				Text:        "当前处于从合成角色甲转向合成角色乙的转型期",
				TrustLevel:  entry.SeedTrustUserConfirmed,
				PortraitDim: entry.PortraitDimIdentityStage,
				Confirmed:   "2026-11-01",
			},
			{
				ID:           "pn-1",
				Kind:         "person_note",
				TargetPerson: "Lumen Mockel",
				Text:         "擅长辨认庭院花草，也会修剪葡萄藤",
				TrustLevel:   entry.SeedTrustUserConfirmed,
				Confirmed:    "2026-11-01",
			},
			{
				ID:         "g-hyp",
				Kind:       "guardrail",
				Text:       "历史假设护栏：雨天绝不能给草坪施肥",
				TrustLevel: entry.SeedTrustHypothesis,
			},
			{
				ID:         "r-hyp",
				Kind:       "rule",
				Text:       "历史假设硬规矩：霜冻前要把柠檬树搬进温室",
				Hard:       true,
				TrustLevel: entry.SeedTrustHypothesis,
			},
			{
				ID:         "f-hyp",
				Kind:       "fact",
				Text:       "历史假设自述：院子里种着三棵老梨树",
				TrustLevel: entry.SeedTrustHypothesis,
			},
			{
				ID:         "sec-1",
				Kind:       "rule",
				Text:       "测试机令牌 ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdef123456 绝不入库",
				TrustLevel: entry.SeedTrustUserConfirmed,
				Confirmed:  "2026-11-01",
			},
		},
	}

	// Preview writes nothing (no entries, no contacts, no ledger file, no proposals).
	prev, err := c.ImportSeeds(ctx, f, false, 0)
	if err != nil {
		t.Fatalf("preview failed: %v", err)
	}
	if prev.New != 7 || prev.Skipped[SeedSecret] != 1 {
		t.Fatalf("preview counts wrong: %+v", prev)
	}
	if len(c.St.S.Entries) != 0 || len(c.St.S.Proposals) != 0 {
		t.Fatalf("preview mutated state: entries=%d proposals=%d", len(c.St.S.Entries), len(c.St.S.Proposals))
	}

	// Apply writes two-tier seeds atomically.
	rep, err := c.ImportSeeds(ctx, f, true, 0)
	if err != nil || !rep.Applied || rep.New != 7 || rep.Skipped[SeedSecret] != 1 {
		t.Fatalf("apply failed: rep=%+v err=%v", rep, err)
	}

	bySeedID := map[string]*entry.Entry{}
	for _, e := range c.St.S.Entries {
		if e.Origin == entry.Seed && e.Seed != nil {
			bySeedID[e.Seed.ID] = e
		}
	}

	// Confirmed guardrail: Stable, Clock A, GuardrailExempt=true, Usable=true, Active in ledger ExportResident().
	gConf := bySeedID["g-confirmed"]
	if gConf == nil || gConf.Status != entry.Stable || !entry.IsGuardrailExempt(gConf) || gConf.Clock != entry.ClockGuardrail || !export.Usable(c.St.S, gConf) {
		t.Fatalf("confirmed guardrail wrong: %+v", gConf)
	}
	// Confirmed hard rule: Stable, Clock A, Hard in ledger ExportResident().
	rHard := bySeedID["r-hard"]
	if rHard == nil || rHard.Status != entry.Stable || rHard.Clock != entry.ClockGuardrail || rHard.LedgerRef == "" || !export.Usable(c.St.S, rHard) {
		t.Fatalf("confirmed hard rule wrong: %+v", rHard)
	}
	// Confirmed fact: Stable, Clock B, PortraitDim flag, immediately Usable for profile_core.
	fConf := bySeedID["f-confirmed"]
	if fConf == nil || fConf.Status != entry.Stable || fConf.Clock != entry.ClockDeclaration || !export.Usable(c.St.S, fConf) || !slices.Contains(fConf.Flags, "portrait_dim:identity_stage") {
		t.Fatalf("confirmed fact wrong: %+v", fConf)
	}
	// person_note: created LocalOnly Focus contact.
	pn := bySeedID["pn-1"]
	if pn == nil || pn.Facet != entry.People || pn.Person == "" || pn.Status != entry.Stable {
		t.Fatalf("person_note wrong: %+v", pn)
	}
	if ct := c.St.S.Contacts[pn.Person]; ct == nil || !ct.LocalOnly || !entry.IsFocusContact(ct) || ct.Name != "Lumen Mockel" {
		t.Fatalf("person_note contact wrong: %+v", ct)
	}

	// Hypothesis seeds: Candidate, Seed.Hard=false, 0 resident injection (export.Usable == false).
	for _, hid := range []string{"g-hyp", "r-hyp", "f-hyp"} {
		he := bySeedID[hid]
		if he == nil || he.Status != entry.Candidate || he.TrustLevel != entry.SeedTrustHypothesis || export.Usable(c.St.S, he) {
			t.Fatalf("hypothesis %s must stay Candidate with 0 injection: %+v", hid, he)
		}
	}

	// Ledger state verification: confirmed rules appear in ExportResident; hypothesis rules stay StatusProposed (0 injection).
	ls, err := ledger.LoadState(c.St.Dir)
	if err != nil {
		t.Fatalf("load ledger: %v", err)
	}
	resItems := ledger.ExportResident(ls)
	resByID := map[string]entry.ResidentLedgerItem{}
	for _, it := range resItems {
		resByID[it.ID] = it
	}
	if gi, ok := resByID[gConf.LedgerRef]; !ok || gi.Status != entry.LedgerStatusActive || !gi.GuardrailExempt {
		t.Fatalf("confirmed guardrail missing from ledger ExportResident: %+v", resByID)
	}
	if ri, ok := resByID[rHard.LedgerRef]; !ok || ri.Status != entry.LedgerStatusHard || ri.Scope != "runtime:assistant" {
		t.Fatalf("confirmed hard rule missing from ledger ExportResident: %+v", resByID)
	}
	if _, leaked := resByID[bySeedID["g-hyp"].LedgerRef]; leaked {
		t.Fatalf("hypothesis guardrail leaked into ledger ExportResident")
	}
	if _, leaked := resByID[bySeedID["r-hyp"].LedgerRef]; leaked {
		t.Fatalf("hypothesis rule leaked into ledger ExportResident")
	}

	// Confirming the hypothesis guardrail via Tier 2 proposal promotes it into Active & ExportResident.
	var gHypPropID string
	for _, p := range c.St.S.Proposals {
		if p.Kind == "guardrail_new" && strings.Contains(p.Title, "历史假设护栏") {
			gHypPropID = p.ID
			break
		}
	}
	if gHypPropID == "" {
		t.Fatalf("expected guardrail_new Tier 2 proposal for hypothesis guardrail, got %+v", c.St.S.Proposals)
	}
	if _, err := c.Decide(ctx, gHypPropID, "accept", ""); err != nil {
		t.Fatalf("accept hypothesis guardrail proposal: %v", err)
	}
	if bySeedID["g-hyp"].Status != entry.Stable || !export.Usable(c.St.S, bySeedID["g-hyp"]) {
		t.Fatalf("accepted hypothesis guardrail did not activate: %+v", bySeedID["g-hyp"])
	}
	ls2, err := ledger.LoadState(c.St.Dir)
	if err != nil {
		t.Fatalf("reload ledger after accept: %v", err)
	}
	if r := ls2.Resolve(bySeedID["g-hyp"].LedgerRef); r == nil || r.Status != ledger.StatusActive {
		t.Fatalf("accepted hypothesis guardrail not active in ledger: %+v", r)
	}
}

// Blank 0-seed new user cold start works cleanly with zero regression.
func TestZeroSeedColdStart(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	st := c.Seeds(export.Usable)
	if !st.On || st.Usable != 0 || st.Merged != 0 || len(st.BySource) != 0 || len(st.Imports) != 0 {
		t.Fatalf("unexpected zero-seed status: %+v", st)
	}
	if !strings.Contains(st.Text(), "No seeds imported.") {
		t.Fatalf("unexpected zero-seed text: %s", st.Text())
	}
	ls, err := ledger.LoadState(c.St.Dir)
	if err != nil || len(ls.Rules) != 0 || ls.Digest(80) != "" || len(ledger.ExportResident(ls)) != 0 {
		t.Fatalf("zero-seed ledger should initialize cleanly empty: ls=%+v err=%v", ls, err)
	}
}
