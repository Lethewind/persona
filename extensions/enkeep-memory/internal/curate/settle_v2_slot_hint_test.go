package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// Text-only weak hints must not turn narratives about other people, generic
// frameworks or supplementary details into mutually-exclusive self facts.
func TestWeakSlotHintRejectsForeignSubjectsAndNarrativeMentions(t *testing.T) {
	cases := []*entry.Entry{
		{
			ID: "synthetic-other-subject", Facet: entry.World, Subject: "person:synthetic-other",
			Text: "synthetic narrative about another person and their employer",
		},
		{
			ID: "synthetic-person-card", Facet: entry.Persona, Person: "person:synthetic-other",
			Text: "synthetic person card: their job level is synthetic-level-x",
		},
		{
			ID: "synthetic-level-framework", Facet: entry.World,
			Text: "合成行业报告讨论职级体系、岗位待遇与公司雇主品牌",
		},
		{
			ID: "synthetic-team-gossip", Facet: entry.Persona,
			Text: "合成团队讨论岗位调整与级别变化，没有给出当前归属",
		},
		{
			ID: "synthetic-city-narrative", Facet: entry.World,
			Text: "合成城市观察：住在合成海滨区域的人群与通勤路线",
		},
		{
			ID: "synthetic-colleague-role", Facet: entry.Persona,
			Text: "我的同事目前的职位是合成职位",
		},
		{
			ID: "synthetic-english-generic-employer", Facet: entry.World,
			Text: "The employer is discussed in the synthetic industry report",
		},
	}
	for _, e := range cases {
		if res, ok := ResolveEntrySlot(e); ok {
			t.Errorf("%s must not weakly bind a self core slot, got %+v", e.ID, res)
		}
	}

	// An explicit structured predicate remains authoritative even when the
	// subject is another entity: it is namespaced, never folded into self.
	explicit := &entry.Entry{
		ID: "synthetic-explicit-other", Facet: entry.World,
		Subject: "person:synthetic-other", Predicate: "career.level", Target: "synthetic-level-x",
	}
	res, ok := ResolveEntrySlot(explicit)
	if !ok || res.Slot != "person:synthetic-other|career.level" || res.Core {
		t.Fatalf("explicit other-subject predicate must stay isolated: ok=%v res=%+v", ok, res)
	}
}

func TestWeakSlotHintExtractsProfileValues(t *testing.T) {
	cases := []struct {
		text  string
		slot  string
		value string
	}{
		{"我的当前职级是 synth-level-a", "self|career.level", "synth-level-a"},
		{"当前所在团队是 合成团队甲", "self|career.team", "合成团队甲"},
		{"现居合成海滨城", "self|loc.city", "合成海滨城"},
		{"我的别名是 合成小码", "self|identity.aliases", "合成小码"},
		{"本人目前居住城市：合成城", "self|loc.city", "合成城"},
		{"My current job title is Synth Engineer", "self|career.role", "Synth Engineer"},
		{"我已婚", "self|family.partner_status", "已婚"},
	}
	for _, tc := range cases {
		e := &entry.Entry{ID: "synthetic-profile", Facet: entry.Persona, Text: tc.text}
		res, ok := ResolveEntrySlot(e)
		if !ok || res.Slot != tc.slot || !res.Core {
			t.Errorf("profile text %q should resolve %s: ok=%v res=%+v", tc.text, tc.slot, ok, res)
			continue
		}
		if res.Value != tc.value {
			t.Errorf("profile text %q value = %q, want %q", tc.text, res.Value, tc.value)
		}
	}

	// An explicit self Subject is already authoritative ownership; an unusual
	// prefix must not hide a well-formed profile value boundary.
	explicitSelf := &entry.Entry{
		ID: "synthetic-explicit-self", Facet: entry.World, Subject: "self",
		Text: "İ合成叙述前缀：职级是 synth-level-self",
	}
	resSelf, ok := ResolveEntrySlot(explicitSelf)
	if !ok || resSelf.Slot != "self|career.level" || resSelf.Value != "synth-level-self" {
		t.Fatalf("explicit self subject with a value boundary should resolve: ok=%v res=%+v", ok, resSelf)
	}

	// An explicit Target always wins over text extraction.
	withTarget := &entry.Entry{
		ID: "synthetic-target", Facet: entry.Persona, Target: "synth-target-value",
		Text: "我的职级是 synth-text-value",
	}
	res, ok := ResolveEntrySlot(withTarget)
	if !ok || res.Value != "synth-target-value" {
		t.Fatalf("explicit Target must win: ok=%v res=%+v", ok, res)
	}
}

// Real same-subject changes expressed as profile prose must still flip the
// single-value slot and close the old interval; the narrowing only removes
// unattributable mentions, not genuine contradictions.
func TestWeakSlotHintTrueChangeStillFlips(t *testing.T) {
	oldEntry := &entry.Entry{
		ID: "synthetic-old-level", Facet: entry.Persona, Kind: entry.KindState,
		Text: "我的当前职级是 synth-level-old", Status: entry.Stable,
		Vt: &entry.ValidTime{F: "2026-11-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
		Evidence: []entry.Evidence{wp14Evidence(entry.SrcAsk, "ask/synthetic-old", "2026-11-01", 0,
			entry.WhoSelf, "user", nil)},
	}
	newEntry := &entry.Entry{
		ID: "synthetic-new-level", Facet: entry.Persona, Kind: entry.KindState,
		Text: "我的当前职级是 synth-level-new", Status: entry.Candidate,
		Vt: &entry.ValidTime{F: "2026-12-05", P: entry.VTPrecDay, B: entry.VTBasisStated},
		Evidence: []entry.Evidence{wp14Evidence(entry.SrcChat, "chats/synthetic-new", "2026-12-05", 1,
			entry.WhoSelf, "user", func(ev *entry.Evidence) { ev.Chg = true })},
	}
	oldRes, ok := ResolveEntrySlot(oldEntry)
	if !ok {
		t.Fatal("old profile value did not resolve")
	}
	newRes, ok := ResolveEntrySlot(newEntry)
	if !ok || newRes.Slot != oldRes.Slot {
		t.Fatalf("new profile value did not resolve to the same slot: old=%+v new=%+v ok=%v", oldRes, newRes, ok)
	}
	if oldRes.Value != "synth-level-old" || newRes.Value != "synth-level-new" {
		t.Fatalf("unexpected extracted values: old=%q new=%q", oldRes.Value, newRes.Value)
	}

	d := settle.Settle(settle.Input{
		Slot: newRes.Slot, Spec: newRes.Spec, AsOf: "2026-12-06",
		Records: []settle.Record{
			EntryToSettleRecord(oldEntry, oldRes),
			EntryToSettleRecord(newEntry, newRes),
		},
	})
	if len(d.Current) != 1 || d.Current[0].Value != "synth-level-new" {
		t.Fatalf("true change must produce one new current value: %+v", d.Current)
	}
	if len(d.Closed) != 1 || d.Closed[0].ID != oldEntry.ID {
		t.Fatalf("old value interval must close once: %+v", d.Closed)
	}
	if len(d.Disputed) != 0 {
		t.Fatalf("a valid later change must not be reported as an unresolved dispute: %+v", d.Disputed)
	}
}

// Different wording of the same extracted value must join one value group
// instead of colliding as separate whole-sentence values.
func TestWeakSlotHintSameValueWordingsGroup(t *testing.T) {
	entries := []*entry.Entry{
		{
			ID: "synthetic-same-a", Facet: entry.Persona, Kind: entry.KindState,
			Text: "我的当前职级是 synth-level-same",
			Evidence: []entry.Evidence{wp14Evidence(entry.SrcChat, "chats/same-a", "2026-12-01", 1,
				entry.WhoSelf, "user", nil)},
		},
		{
			ID: "synthetic-same-b", Facet: entry.Persona, Kind: entry.KindState,
			Text: "用户目前的职级为 synth-level-same",
			Evidence: []entry.Evidence{wp14Evidence(entry.SrcChat, "chats/same-b", "2026-12-02", 1,
				entry.WhoSelf, "user", nil)},
		},
	}
	var records []settle.Record
	var res SlotResolution
	for _, e := range entries {
		var ok bool
		res, ok = ResolveEntrySlot(e)
		if !ok {
			t.Fatalf("%s did not resolve", e.ID)
		}
		records = append(records, EntryToSettleRecord(e, res))
	}
	d := settle.Settle(settle.Input{Slot: res.Slot, Spec: res.Spec, AsOf: "2026-12-06", Records: records})
	if len(d.Current) != 1 || d.Current[0].Value != "synth-level-same" {
		t.Fatalf("same extracted value must form one current group: %+v", d.Current)
	}
	if len(d.Disputed) != 0 {
		t.Fatalf("same value wordings must not dispute each other: %+v", d.Disputed)
	}
}

func TestWeakSlotHintEmptyAndDeterministic(t *testing.T) {
	if _, ok := ResolveEntrySlot(nil); ok {
		t.Fatal("nil entry must not resolve")
	}
	for _, e := range []*entry.Entry{
		{},
		{Facet: entry.Persona},
		{Facet: entry.Persona, Text: "   "},
		{Facet: entry.Persona, Inferred: true, Text: "我的职级是 synth-level-x"},
	} {
		if _, ok := ResolveEntrySlot(e); ok {
			t.Fatalf("empty/inferred entry must not resolve: %+v", e)
		}
	}
	e := &entry.Entry{ID: "synthetic-deterministic", Facet: entry.Persona, Text: "我的别名是 synth-alias"}
	first, ok := ResolveEntrySlot(e)
	if !ok {
		t.Fatal("deterministic fixture did not resolve")
	}
	for i := 0; i < 20; i++ {
		got, ok := ResolveEntrySlot(e)
		if !ok || got != first {
			t.Fatalf("resolution changed on iteration %d: first=%+v got=%+v ok=%v", i, first, got, ok)
		}
	}
}

func syntheticWeakTextEntry(text string) *entry.Entry {
	return &entry.Entry{ID: "synthetic-weak-boundary", Facet: entry.Persona, Text: text}
}

func TestWeakSlotHintChineseClauseDelimiters(t *testing.T) {
	for _, delim := range []string{"，", "。", "；", "！", "？", "、"} {
		text := "合成前半句" + delim + "我的当前职级是 synth-level-delim"
		res, ok := ResolveEntrySlot(syntheticWeakTextEntry(text))
		if !ok || res.Slot != "self|career.level" || res.Value != "synth-level-delim" {
			t.Errorf("delimiter %q must preserve UTF-8 clause start: ok=%v res=%+v", delim, ok, res)
		}
	}

	// A direct self predicate may omit the subject in a later clause when the
	// preceding clause contains no other person.
	for _, text := range []string{
		"刚搬家，现居合成海滨城",
		"刚搬家。现居合成海滨城",
		"已领证，我已婚",
	} {
		if _, ok := ResolveEntrySlot(syntheticWeakTextEntry(text)); !ok {
			t.Errorf("direct self predicate in later clause should resolve: %q", text)
		}
	}
}

func TestWeakSlotHintLaterClauseRequiresSelfAndStatusBoundary(t *testing.T) {
	rejected := []string{
		"朋友刚换了工作，雇主是合成公司乙",
		"同事刚换了工作，岗位是合成角色乙",
		"Colleague synth-a moved. Based in SynthCity",
		"朋友刚搬家，住在合成城乙",
		"已婚人士通常更注重稳定性",
		"当前已婚人群比例上升",
		"目前未婚员工补贴政策",
		"已婚率上升",
		"未婚青年活动安排",
		"我并非已婚",
		"我还没未婚",
	}
	for _, text := range rejected {
		if res, ok := ResolveEntrySlot(syntheticWeakTextEntry(text)); ok {
			t.Errorf("narrative/status-attributive text must not resolve: %q -> %+v", text, res)
		}
	}

	explicitOther := &entry.Entry{
		ID: "synthetic-explicit-self-other-prefix", Facet: entry.World, Subject: "self",
		Text: "我同事的雇主是合成公司乙",
	}
	if res, ok := ResolveEntrySlot(explicitOther); ok {
		t.Fatalf("explicit self Subject must not bypass other-person prefix guard: %+v", res)
	}
}

func TestWeakSlotHintConnectorAndNegationBoundaries(t *testing.T) {
	positive := []struct {
		text  string
		slot  string
		value string
	}{
		{"我的职级是：synth-level-colon", "self|career.level", "synth-level-colon"},
		{"我的职级为:synth-level-colon-b", "self|career.level", "synth-level-colon-b"},
		{"我的职位叫做合成角色甲", "self|career.role", "合成角色甲"},
		{"My job title is:Synth Role", "self|career.role", "Synth Role"},
		{"I was born in SynthBirthCity", "self|bio.birth_year", "SynthBirthCity"},
		{"I'm based in SynthCity", "self|loc.city", "SynthCity"},
		{"User is based in SynthCity", "self|loc.city", "SynthCity"},
	}
	for _, tc := range positive {
		res, ok := ResolveEntrySlot(syntheticWeakTextEntry(tc.text))
		if !ok || res.Slot != tc.slot || res.Value != tc.value {
			t.Errorf("connector positive %q: ok=%v res=%+v want slot=%s value=%q", tc.text, ok, res, tc.slot, tc.value)
		}
	}

	negative := []string{
		"我的职级是否正常",
		"我的职级是不是 synth-level-a",
		"我的职级为什么变化",
		"我的职级为何变化",
		"我的职级作为合成参照",
		"我的职级成为合成话题",
		"我的职级即将调整",
		"我的职级立即调整",
		"我的职级是：",
		"我的职级是-",
		"My employer is not synth-corp-a",
		"My employer is no longer synth-corp-a",
		"My employer was synth-old-corp",
	}
	for _, text := range negative {
		if res, ok := ResolveEntrySlot(syntheticWeakTextEntry(text)); ok {
			t.Errorf("non-copula/negated/past text must not resolve: %q -> %+v", text, res)
		}
	}
}

func TestWeakSlotHintValueShapes(t *testing.T) {
	cases := []struct {
		text  string
		value string
		ok    bool
	}{
		{"我的当前职级是 synth-6.5", "synth-6.5", true},
		{"我的职位是 (synth-role)", "synth-role", true},
		{"我的职位是 (synth-role", "(synth-role", true},
		{"我的岗位“synth-quoted-role”", "synth-quoted-role", true},
		{"我的岗位 synth-role", "synth-role", true},
		{"我的岗位 synth-role 后续中文长句", "", false},
		{"My job title is Sr. Engineer", "Sr. Engineer", true},
		{"My contact channel is synth.user@example.com", "synth.user@example.com", true},
	}
	for _, tc := range cases {
		res, got := ResolveEntrySlot(syntheticWeakTextEntry(tc.text))
		if got != tc.ok {
			t.Errorf("value shape %q ok=%v want %v res=%+v", tc.text, got, tc.ok, res)
			continue
		}
		if tc.ok && res.Value != tc.value {
			t.Errorf("value shape %q = %q want %q", tc.text, res.Value, tc.value)
		}
	}
}

func TestWeakSlotHintShownAndSeedFallback(t *testing.T) {
	edited := &entry.Entry{
		ID: "synthetic-user-edit", Facet: entry.Persona,
		Text: "合成叙述里没有可用的槽位边界",
		User: &entry.UserEdit{Text: "我的当前职级是 synth-user-edit"},
	}
	res, ok := ResolveEntrySlot(edited)
	if !ok || res.Value != "synth-user-edit" {
		t.Fatalf("user-edited Shown text must drive extraction and value: ok=%v res=%+v", ok, res)
	}

	seed := &entry.Entry{
		ID: "synthetic-seed-fallback", Facet: entry.Persona, Origin: entry.Seed,
		TrustLevel: entry.SeedTrustUserConfirmed,
		Text:       "合成种子档案里有职级信息但没有可用边界",
	}
	res, ok = ResolveEntrySlot(seed)
	if !ok || res.Slot != "self|career.level" || res.Value != settle.NormalizeValue(seed.Shown(), nil) {
		t.Fatalf("high-trust seed must retain full-text fallback: ok=%v res=%+v", ok, res)
	}
}

func TestWeakSlotHintSingleWeakChallengersStillDispute(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   entry.Evidence
	}{
		{
			name: "plain c2 without change cue",
			ev: wp14Evidence(entry.SrcChat, "chats/synth-weak-c2", "2026-12-05", 1,
				entry.WhoSelf, "user", nil),
		},
		{
			name: "single c3 asr",
			ev: wp14Evidence(entry.SrcRecording, "recordings/synth-weak-c3", "2026-12-05", 1,
				entry.WhoSelf, "user", nil),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldEntry := &entry.Entry{
				ID: "synthetic-fuse-old", Facet: entry.Persona, Kind: entry.KindState,
				Text: "我的当前职级是 synth-fuse-old", Status: entry.Stable,
				Vt:       &entry.ValidTime{F: "2026-11-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
				Evidence: []entry.Evidence{wp14Evidence(entry.SrcAsk, "ask/synth-fuse-old", "2026-11-01", 0, entry.WhoSelf, "user", nil)},
			}
			newEntry := &entry.Entry{
				ID: "synthetic-fuse-new", Facet: entry.Persona, Kind: entry.KindState,
				Text: "我的当前职级是 synth-fuse-new", Status: entry.Candidate,
				Vt:       &entry.ValidTime{F: "2026-12-05", P: entry.VTPrecDay, B: entry.VTBasisStated},
				Evidence: []entry.Evidence{tc.ev},
			}
			oldRes, oldOK := ResolveEntrySlot(oldEntry)
			newRes, newOK := ResolveEntrySlot(newEntry)
			if !oldOK || !newOK {
				t.Fatalf("fixture resolution failed: old=%v new=%v", oldOK, newOK)
			}
			d := settle.Settle(settle.Input{
				Slot: newRes.Slot, Spec: newRes.Spec, AsOf: "2026-12-06",
				Records: []settle.Record{
					EntryToSettleRecord(oldEntry, oldRes),
					EntryToSettleRecord(newEntry, newRes),
				},
			})
			if len(d.Disputed) != 1 {
				t.Fatalf("weak challenger must remain in Disputed, got %+v", d.Disputed)
			}
			if len(d.Current) != 1 || d.Current[0].Value != "synth-fuse-old" || len(d.Closed) != 0 {
				t.Fatalf("weak challenger must not close the incumbent: current=%+v closed=%+v", d.Current, d.Closed)
			}
		})
	}
}
