package exitline

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func synthAboutGlobalEntry(id, body string) *entry.Entry {
	return &entry.Entry{
		ID:     id,
		Facet:  entry.Workflow,
		Status: entry.Stable,
		Origin: entry.SelfReport,
		Choice: body,
		Count:  1,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/garden-notes",
			Day:    "2026-11-10",
			N:      1,
		}},
	}
}

func synthProjectEntry(id, body, project, sit, exc string) *entry.Entry {
	return &entry.Entry{
		ID:        id,
		Facet:     entry.Workflow,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Choice:    body,
		Situation: sit,
		Exception: exc,
		Count:     1,
		Scopes:    []entry.Scope{{Kind: entry.ScopeProject, Name: project}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/log-" + id,
			Day:          "2026-11-12",
			N:            1,
			Workspace:    project,
			SessionClass: entry.SessionDirectHuman,
		}},
	}
}

func synthUnstatedEntry(id, body, space, project, sit, exc string) *entry.Entry {
	return &entry.Entry{
		ID:        id,
		Facet:     entry.Workflow,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Choice:    body,
		Situation: sit,
		Exception: exc,
		Count:     1,
		Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/log-" + id,
			Day:          "2026-11-15",
			N:            1,
			Space:        space,
			Workspace:    project,
			SessionClass: entry.SessionCodingAgent,
		}},
	}
}

func TestFormatLinePartsAndOrder(t *testing.T) {
	e := synthUnstatedEntry(
		"garden-1",
		"浇水前先读湿度计刻度",
		"garden",
		"greenhouse-a",
		"晴天午后巡检时",
		"刚移栽的幼苗盆除外",
	)
	e.Leverage = &entry.Leverage{Horizon: entry.HorizonWeeks}
	e.Vt = &entry.ValidTime{F: "2026-11-20", T: "2026-12-31"}
	r := ReadingFromEntry(e, settle.ClaimsContext{})

	res := FormatLine(Item{
		ID:              e.ID,
		Prefix:          "[硬] ",
		Body:            e.Choice,
		Situation:       e.Situation,
		Exception:       e.Exception,
		ExceptionOrigin: "greenhouse-a",
		Poles: []Pole{
			{Context: "土壤干燥", Choice: "缓慢喷雾"},
			{Context: "土壤湿润", Choice: "暂停浇水"},
		},
		SideBySideNote: "花房备忘录另记：冬季改为隔日检查",
		Reading:        &r,
	}, Options{
		Now: "2026-12-01",
	})

	if res.Dropped {
		t.Fatalf("unexpected drop: %s", res.DropReason)
	}
	if !res.Cite {
		t.Fatalf("expected citation tail for unstated entry, got Text=%q", res.Text)
	}

	// Verify strict ordering: prefix -> body -> protected clauses -> citation tail at the very end.
	idxPrefix := strings.Index(res.Text, "[硬] ")
	idxBody := strings.Index(res.Text, "浇水前先读湿度计刻度")
	idxApplies := strings.Index(res.Text, "适用：")
	idxPoles := strings.Index(res.Text, "两端：土壤干燥时→缓慢喷雾；土壤湿润时→暂停浇水")
	idxExc := strings.Index(res.Text, "例外：刚移栽的幼苗盆除外〔此例外出自greenhouse-a〕")
	idxNote := strings.Index(res.Text, "并排：花房备忘录另记：冬季改为隔日检查")
	idxTail := strings.Index(res.Text, "〔出自")

	if idxPrefix != 0 || idxBody <= idxPrefix || idxApplies <= idxBody || idxPoles <= idxApplies ||
		idxExc <= idxPoles || idxNote <= idxExc || idxTail <= idxNote {
		t.Fatalf("parts out of order in %q", res.Text)
	}
	if !strings.HasSuffix(res.Text, "〕") {
		t.Fatalf("citation tail must be last in %q", res.Text)
	}
	if !strings.Contains(res.Text, "2026-11-20至2026-12-31前") {
		t.Fatalf("expected time window in %q", res.Text)
	}
	if !strings.Contains(res.Text, "短期（数周）") {
		t.Fatalf("expected rough horizon wording in %q", res.Text)
	}

	// English copy check.
	en := FormatLine(Item{
		ID:             "lib-1",
		Body:           "Sort returned books by call number",
		Situation:      "during evening shelving",
		Exception:      "oversize atlases go on the flat cart",
		SideBySideNote: "basement stacks keep periodicals separate",
		Reading:        &r,
	}, Options{
		Now:  "2026-12-01",
		Lang: "en",
	})
	if en.Dropped || !strings.Contains(en.Text, "Applies:") || !strings.Contains(en.Text, "Except:") ||
		!strings.Contains(en.Text, "Note:") || !strings.Contains(en.Text, " [From ") {
		t.Fatalf("unexpected en formatting: dropped=%v text=%q", en.Dropped, en.Text)
	}
}

func TestCitationTailOnlyForUnstated(t *testing.T) {
	globalEntry := synthAboutGlobalEntry("kitchen-global", "关火后顺手检查燃气阀")
	globalReading := ReadingFromEntry(globalEntry, settle.ClaimsContext{})

	limitedEntry := synthProjectEntry("kitchen-limited", "烘焙前称量面粉克数", "bakery", "制作法棍时", "")
	limitedReading := ReadingFromEntry(limitedEntry, settle.ClaimsContext{KnownProjects: []string{"bakery"}})

	unstatedEntry := synthUnstatedEntry("kitchen-unstated", "煮汤盖子留一条缝", "kitchen", "soup-pot", "", "")
	unstatedReading := ReadingFromEntry(unstatedEntry, settle.ClaimsContext{})

	patioSession := &settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona, Space: "kitchen", Project: "patio-grill"},
		Actor: settle.ActorWorker,
		Now:   "2026-12-05",
	}
	soupSession := &settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona, Space: "kitchen", Project: "soup-pot"},
		Actor: settle.ActorWorker,
		Now:   "2026-12-05",
	}
	bakerySession := &settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona, Project: "bakery"},
		Actor: settle.ActorWorker,
		Now:   "2026-12-05",
	}

	// Unlimited ("everywhere") NEVER adds a citation tail (static or session-bound).
	for _, opts := range []Options{{Now: "2026-12-05"}, {Session: patioSession}} {
		got := FormatLine(Item{ID: globalEntry.ID, Body: globalEntry.Choice, Reading: &globalReading}, opts)
		if got.Dropped || got.Cite || strings.Contains(got.Text, "〔出自") {
			t.Fatalf("unlimited entry must never get citation tail: %+v", got)
		}
	}

	// Limited NEVER adds a citation tail; it states its place bound in the condition clause.
	for _, opts := range []Options{{Now: "2026-12-05"}, {Session: bakerySession}} {
		got := FormatLine(Item{ID: limitedEntry.ID, Body: limitedEntry.Choice, Situation: limitedEntry.Situation, Reading: &limitedReading}, opts)
		if got.Dropped || got.Cite || strings.Contains(got.Text, "〔出自") {
			t.Fatalf("limited entry must never get citation tail: %+v", got)
		}
		if !strings.Contains(got.Text, "仅限bakery") {
			t.Fatalf("expected place bound in condition clause: %q", got.Text)
		}
	}

	// Unstated adds a citation tail in static mode and at an unrelated session,
	// and suppresses the tail when evidenced at the current session.
	staticUnstated := FormatLine(Item{ID: unstatedEntry.ID, Body: unstatedEntry.Choice, Reading: &unstatedReading}, Options{Now: "2026-12-05"})
	if staticUnstated.Dropped || !staticUnstated.Cite || !strings.Contains(staticUnstated.Text, "〔出自") {
		t.Fatalf("static unstated entry must carry citation tail: %+v", staticUnstated)
	}
	elsewhereUnstated := FormatLine(Item{ID: unstatedEntry.ID, Body: unstatedEntry.Choice, Reading: &unstatedReading}, Options{Session: patioSession})
	if elsewhereUnstated.Dropped || !elsewhereUnstated.Cite || !strings.Contains(elsewhereUnstated.Text, "〔出自") {
		t.Fatalf("unstated entry outside its origin must carry citation tail: %+v", elsewhereUnstated)
	}
	hereUnstated := FormatLine(Item{ID: unstatedEntry.ID, Body: unstatedEntry.Choice, Reading: &unstatedReading}, Options{Session: soupSession})
	if hereUnstated.Dropped || hereUnstated.Cite || strings.Contains(hereUnstated.Text, "〔出自") {
		t.Fatalf("unstated entry evidenced at current session must suppress tail: %+v", hereUnstated)
	}
}

func TestBudgetTrimsTailFirstNeverTruncatesConditionOrException(t *testing.T) {
	c1 := settle.Citation{System: settle.SystemPersona, Place: settle.Place{System: settle.SystemPersona, Space: "library", Project: "east-wing"}, Day: "2026-11-01", Ref: "chats/east-1"}
	c2 := settle.Citation{System: settle.SystemPersona, Place: settle.Place{System: settle.SystemPersona, Space: "library", Project: "west-wing"}, Day: "2026-11-02", Ref: "chats/west-2"}

	item := Item{
		ID:                "lib-budget",
		Body:              "借阅登记表按索书号升序排列",
		Situation:         "闭馆前盘点借还柜台时",
		Exception:         "古籍善本室单独手写登记簿",
		SideBySideNote:    "期刊阅览室周末不并入总表",
		UnstatedCitations: []settle.Citation{c1, c2},
	}

	full := FormatLine(item, Options{})
	if full.Dropped || !full.Cite {
		t.Fatalf("expected full line with tail: %+v", full)
	}
	tailIdx := strings.Index(full.Text, "〔出自")
	if tailIdx <= 0 {
		t.Fatalf("missing citation tail in %q", full.Text)
	}
	core := full.Text[:tailIdx]

	// 1. Budget smaller than full line but large enough for core + 1 complete citation -> tail trimmed first.
	oneCiteTail := formatCitationTail([]string{renderCitationParts([]settle.Citation{c1, c2})[0]}, true, "zh")
	coreRunes := utf8.RuneCountInString(core)
	trimCap := coreRunes + utf8.RuneCountInString(oneCiteTail) + 2
	trimmed, statsTrim := FormatLines([]Item{item}, Options{MaxBytes: trimCap})
	if len(trimmed) != 1 || trimmed[0].Dropped || !trimmed[0].TailTrimmed || trimmed[0].TailDropped {
		t.Fatalf("expected tail-trimmed line: res=%+v stats=%+v", trimmed, statsTrim)
	}
	if !strings.HasPrefix(trimmed[0].Text, core) {
		t.Fatalf("core was altered during tail trim: got=%q want prefix=%q", trimmed[0].Text, core)
	}
	if utf8.RuneCountInString(trimmed[0].Text) > trimCap {
		t.Fatalf("trimmed line exceeded MaxBytes runes (%d > %d): %q", utf8.RuneCountInString(trimmed[0].Text), trimCap, trimmed[0].Text)
	}
	if statsTrim.TailTrimmed != 1 || statsTrim.OverBudgetDropped != 0 {
		t.Fatalf("unexpected trim audit stats: %+v", statsTrim)
	}

	// 2. Budget fits core alone (not even one complete citation) -> tail dropped, core untouched.
	dropTailCap := coreRunes + 4
	droppedTail, statsDropTail := FormatLines([]Item{item}, Options{MaxBytes: dropTailCap})
	if len(droppedTail) != 1 || droppedTail[0].Dropped || !droppedTail[0].TailDropped {
		t.Fatalf("expected tail-dropped line: res=%+v stats=%+v", droppedTail, statsDropTail)
	}
	if droppedTail[0].Text != core {
		t.Fatalf("core must remain intact when tail drops: got=%q want=%q", droppedTail[0].Text, core)
	}
	if statsDropTail.TailDropped != 1 || statsDropTail.OverBudgetDropped != 0 {
		t.Fatalf("unexpected tail-drop audit stats: %+v", statsDropTail)
	}

	// 3. Budget smaller than core -> NEVER truncate condition/exception; omit whole line and count for exit audit.
	overCap := coreRunes - 1
	omitted, statsOver := FormatLines([]Item{item}, Options{MaxBytes: overCap})
	if len(omitted) != 1 || !omitted[0].Dropped || omitted[0].DropReason != DropOverBudget || omitted[0].Text != "" {
		t.Fatalf("over-budget core must omit whole line: res=%+v", omitted)
	}
	if statsOver.OverBudgetDropped != 1 || statsOver.Emitted != 0 {
		t.Fatalf("expected OverBudgetDropped=1 Emitted=0, got %+v", statsOver)
	}
	if len(statsOver.DroppedIDs) != 1 || statsOver.DroppedIDs[0] != "lib-budget" {
		t.Fatalf("expected DroppedIDs=[lib-budget], got %v", statsOver.DroppedIDs)
	}
}

func TestSameBodyMergeSuppressesTailWhenAnyActiveNeedsNoCite(t *testing.T) {
	// Case A: Unlimited + Unstated with same normalized body (different trailing punctuation / tag) -> 1 line, NO tail.
	globalE := synthAboutGlobalEntry("g-1", "浇花后擦干窗台水渍。")
	globalR := ReadingFromEntry(globalE, settle.ClaimsContext{})
	unstatedE := synthUnstatedEntry("u-1", "浇花后擦干窗台水渍", "garden", "balcony", "", "")
	unstatedR := ReadingFromEntry(unstatedE, settle.ClaimsContext{})

	mergedA, statsA := FormatLines([]Item{
		{ID: unstatedE.ID, Body: unstatedE.Choice, Reading: &unstatedR},
		{ID: globalE.ID, Prefix: "[硬] ", Body: globalE.Choice, Reading: &globalR},
	}, Options{Now: "2026-12-05"})
	if len(mergedA) != 1 || mergedA[0].Dropped {
		t.Fatalf("expected 1 merged line, got %+v", mergedA)
	}
	if mergedA[0].Cite || strings.Contains(mergedA[0].Text, "〔出自") {
		t.Fatalf("merged line with unlimited member must not carry citation tail: %+v", mergedA[0])
	}
	if !strings.HasPrefix(mergedA[0].Text, "[硬] ") {
		t.Fatalf("expected higher-priority prefix preserved: %q", mergedA[0].Text)
	}
	if statsA.MergedGroups != 1 || statsA.MergedItems != 2 {
		t.Fatalf("unexpected merge stats: %+v", statsA)
	}

	// Case B: Limited(greenhouse) + Unstated(shed) with same body, checked across three sessions.
	limE := synthProjectEntry("lim-1", "种子袋开封后标上日期", "greenhouse", "播种育苗时", "")
	limR := ReadingFromEntry(limE, settle.ClaimsContext{KnownProjects: []string{"greenhouse"}})
	unE := synthUnstatedEntry("un-1", "种子袋开封后标上日期", "garden", "shed", "整理工具架时", "")
	unR := ReadingFromEntry(unE, settle.ClaimsContext{})
	pair := []Item{
		{ID: limE.ID, Body: limE.Choice, Situation: limE.Situation, Reading: &limR},
		{ID: unE.ID, Body: unE.Choice, Situation: unE.Situation, Reading: &unR},
	}

	// At greenhouse: limited item is active and needs no cite -> merged line has NO tail, both conditions side-by-side.
	atGH, _ := FormatLines(pair, Options{Session: &settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona, Space: "garden", Project: "greenhouse"},
		Actor: settle.ActorWorker,
		Now:   "2026-12-05",
	}})
	if len(atGH) != 1 || atGH[0].Dropped || atGH[0].Cite || strings.Contains(atGH[0].Text, "〔出自") {
		t.Fatalf("at greenhouse: expected merged line without tail, got %+v", atGH)
	}
	if !strings.Contains(atGH[0].Text, "播种育苗时") || !strings.Contains(atGH[0].Text, "整理工具架时") {
		t.Fatalf("at greenhouse: expected both active conditions side-by-side, got %q", atGH[0].Text)
	}

	// At patio (unrelated): limited item is hidden; only unstated(shed) is active -> carries shed citation tail!
	atPatio, _ := FormatLines(pair, Options{Session: &settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona, Space: "garden", Project: "patio"},
		Actor: settle.ActorWorker,
		Now:   "2026-12-05",
	}})
	if len(atPatio) != 1 || atPatio[0].Dropped || !atPatio[0].Cite || !strings.Contains(atPatio[0].Text, "shed") {
		t.Fatalf("at patio: expected shed citation tail, got %+v", atPatio)
	}
	if strings.Contains(atPatio[0].Text, "播种育苗时") {
		t.Fatalf("at patio: hidden greenhouse condition must not appear: %q", atPatio[0].Text)
	}

	// At shed: limited item is hidden; unstated(shed) is evidenced here -> NO citation tail!
	atShed, _ := FormatLines(pair, Options{Session: &settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona, Space: "garden", Project: "shed"},
		Actor: settle.ActorWorker,
		Now:   "2026-12-05",
	}})
	if len(atShed) != 1 || atShed[0].Dropped || atShed[0].Cite || strings.Contains(atShed[0].Text, "〔出自") {
		t.Fatalf("at shed: evidenced unstated item must suppress tail, got %+v", atShed)
	}

	// Case C: Two unstated items both needing citations -> merged into 1 line with unioned citations.
	uA := synthUnstatedEntry("ov-a", "烤箱预热十分钟", "kitchen", "oven-east", "", "")
	uB := synthUnstatedEntry("ov-b", "烤箱预热十分钟", "kitchen", "oven-west", "", "")
	rA, rB := ReadingFromEntry(uA, settle.ClaimsContext{}), ReadingFromEntry(uB, settle.ClaimsContext{})
	mergedC, _ := FormatLines([]Item{
		{ID: uA.ID, Body: uA.Choice, Reading: &rA},
		{ID: uB.ID, Body: uB.Choice, Reading: &rB},
	}, Options{Session: &settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona, Space: "kitchen", Project: "pantry"},
		Actor: settle.ActorWorker,
		Now:   "2026-12-05",
	}})
	if len(mergedC) != 1 || !mergedC[0].Cite || !strings.Contains(mergedC[0].Text, "oven-east") || !strings.Contains(mergedC[0].Text, "oven-west") {
		t.Fatalf("expected unioned citation tail for two unstated items, got %+v", mergedC)
	}
}

func TestSameBodyMergeKeepsDifferingConditionsSideBySide(t *testing.T) {
	e1 := synthProjectEntry("tea-1", "先测水温再冲泡茶叶", "tearoom", "冲泡绿茶时", "冷泡茶除外")
	e2 := synthProjectEntry("tea-2", "先测水温再冲泡茶叶", "pavilion", "冲泡岩茶时", "煮老茶除外")
	ctx := settle.ClaimsContext{KnownProjects: []string{"tearoom", "pavilion"}}
	r1, r2 := ReadingFromEntry(e1, ctx), ReadingFromEntry(e2, ctx)

	out, stats := FormatLines([]Item{
		{ID: e1.ID, Body: e1.Choice, Situation: e1.Situation, Exception: e1.Exception, Reading: &r1},
		{ID: e2.ID, Body: e2.Choice, Situation: e2.Situation, Exception: e2.Exception, Reading: &r2},
	}, Options{
		Session: &settle.SessionFacts{
			Place:            settle.Place{System: settle.SystemPersona},
			MainConversation: true,
			Actor:            settle.ActorMain,
			Now:              "2026-12-05",
		},
	})

	if len(out) != 1 || out[0].Dropped || out[0].Cite {
		t.Fatalf("expected 1 merged line without tail, got %+v", out)
	}
	if stats.MergedGroups != 1 || stats.Emitted != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	line := out[0].Text
	for _, want := range []string{"先测水温再冲泡茶叶", "仅限tearoom", "冲泡绿茶时", "冷泡茶除外", "仅限pavilion", "冲泡岩茶时", "煮老茶除外", " ｜ "} {
		if !strings.Contains(line, want) {
			t.Fatalf("merged side-by-side line missing %q: %q", want, line)
		}
	}
}

func TestMultiGroupClaimsReadingAdapterAndDirectClaims(t *testing.T) {
	ev := []entry.Evidence{
		{Source: entry.SrcAssistant, Ref: "chats/g1", Day: "2026-11-10", N: 1, Workspace: "greenhouse", SessionClass: entry.SessionDirectHuman},
		{Source: entry.SrcAssistant, Ref: "chats/g2", Day: "2026-11-12", N: 1, Workspace: "nursery", SessionClass: entry.SessionCodingAgent},
	}
	e := &entry.Entry{
		ID:       "multi-1",
		Facet:    entry.Workflow,
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Choice:   "阴雨天调低滴灌流量",
		Count:    2,
		Evidence: ev,
	}

	// Build a two-group persisted Claims store: group 1 limited to greenhouse (deadline 2026-12-20),
	// group 2 unstated from nursery (deadline 2026-12-31).
	claims := entry.NewClaims()
	obs1, err := entry.NewClaimObs(
		entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "greenhouse"}},
			Ss: entry.ClaimStated,
			D:  true,
			T:  &entry.ClaimTime{U: "2026-12-20"},
			C:  entry.ClaimCond("连阴超过两天时", ""),
		},
		"连阴超过两天时", "", "chats/g1", "2026-11-10", false,
		[]entry.ClaimCoord{{S: entry.SrcAssistant, Ws: "greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	)
	if err != nil {
		t.Fatalf("NewClaimObs 1: %v", err)
	}
	if _, err := claims.Observe(obs1); err != nil {
		t.Fatalf("Observe 1: %v", err)
	}
	obs2, err := entry.NewClaimObs(
		entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}},
			Ss: entry.ClaimDefaulted,
			T:  &entry.ClaimTime{U: "2026-12-31"},
			C:  entry.ClaimCond("湿度高于八成时", "育苗箱除外"),
		},
		"湿度高于八成时", "育苗箱除外", "chats/g2", "2026-11-12", false,
		[]entry.ClaimCoord{{S: entry.SrcAssistant, Ws: "nursery", Cls: string(entry.SessionCodingAgent), Ro: "user"}},
	)
	if err != nil {
		t.Fatalf("NewClaimObs 2: %v", err)
	}
	if _, err := claims.Observe(obs2); err != nil {
		t.Fatalf("Observe 2: %v", err)
	}
	claims.SetSeen(ev)

	ctx := settle.ClaimsContext{KnownProjects: []string{"greenhouse"}}

	// Legacy adapter (c=nil) records Fallback="absent".
	legacyR := ReadingFromEntry(e, ctx)
	if legacyR.Fallback != entry.ClaimsUnreadableAbsent {
		t.Fatalf("expected legacy fallback absent, got %q", legacyR.Fallback)
	}

	// Direct claims reading (c=claims) has zero fallback and preserves both groups' conditions side-by-side.
	directR := ReadingFromEntryWithClaims(e, claims, ctx)
	if directR.Fallback != "" || len(directR.Groups) != 2 {
		t.Fatalf("expected 2 direct groups with empty fallback, got fallback=%q groups=%d", directR.Fallback, len(directR.Groups))
	}

	staticLine := FormatLine(Item{ID: e.ID, Body: e.Choice, Reading: &directR}, Options{Now: "2026-12-05"})
	if staticLine.Dropped || !staticLine.Cite {
		t.Fatalf("expected static line with unstated citation tail: %+v", staticLine)
	}
	for _, want := range []string{"仅限greenhouse", "截至2026-12-20前", "连阴超过两天时", "截至2026-12-31前", "湿度高于八成时", "育苗箱除外", "nursery"} {
		if !strings.Contains(staticLine.Text, want) {
			t.Fatalf("multi-group line missing %q: %q", want, staticLine.Text)
		}
	}
	if strings.Contains(staticLine.Text, "\x00") {
		t.Fatalf("internal sentinel leaked into formatted line: %q", staticLine.Text)
	}

	// At greenhouse session, the limited group counts (!Cite), suppressing the unstated group's citation tail!
	atGH := FormatLine(Item{ID: e.ID, Body: e.Choice, Reading: &directR}, Options{Session: &settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona, Project: "greenhouse"},
		Actor: settle.ActorWorker,
		Now:   "2026-12-05",
	}})
	if atGH.Dropped || atGH.Cite || strings.Contains(atGH.Text, "〔出自") {
		t.Fatalf("at greenhouse, limited group should suppress citation tail: %+v", atGH)
	}
}

func TestExpiredAndExcludedHidden(t *testing.T) {
	exp := synthAboutGlobalEntry("exp-1", "秋收前清理晒场排水沟")
	exp.Vt = &entry.ValidTime{F: "2026-09-01", T: "2026-10-01"}
	expR := ReadingFromEntry(exp, settle.ClaimsContext{})

	res, stats := FormatLines([]Item{{ID: exp.ID, Body: exp.Choice, Reading: &expR}}, Options{Now: "2026-12-05"})
	if len(res) != 1 || !res[0].Dropped || res[0].DropReason != string(settle.HideExpired) || stats.Hidden != 1 {
		t.Fatalf("expired item should be hidden: res=%+v stats=%+v", res, stats)
	}

	// Place-excluded by user correction.
	corr := settle.ClaimsCorrection{
		Event: settle.ApplicabilityCorrection{
			ID:    "c-1",
			Type:  settle.ApplicabilityNotHere,
			Place: &settle.Place{System: settle.SystemPersona, Project: "shed"},
			At:    "2026-12-01",
		},
	}
	exE := synthAboutGlobalEntry("ex-1", "工具用完挂回墙板")
	exR := ReadingFromEntry(exE, settle.ClaimsContext{Corrections: []settle.ClaimsCorrection{corr}})
	atShed := FormatLine(Item{ID: exE.ID, Body: exE.Choice, Reading: &exR}, Options{Session: &settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona, Project: "shed"},
		Actor: settle.ActorWorker,
		Now:   "2026-12-05",
	}})
	if !atShed.Dropped || atShed.DropReason != string(settle.HidePlaceCorrected) {
		t.Fatalf("corrected-out item should be hidden at shed: %+v", atShed)
	}
}

func TestReadingFromEntriesUsesReadClaimsMembers(t *testing.T) {
	aboutE := synthAboutGlobalEntry("m-about", "温室夜间保持通风口半开")
	projE := synthProjectEntry("m-proj", "温室夜间保持通风口半开", "greenhouse", "秋季晴夜时", "")
	ctx := settle.ClaimsContext{KnownProjects: []string{"greenhouse"}}

	// ClaimsContextForEntry must not auto-populate PersonFact.
	coreE := &entry.Entry{
		ID:          "pf-1",
		Facet:       entry.Persona,
		MemoryClass: entry.ClassCoreProfile,
		Status:      entry.Stable,
		Origin:      entry.Behavior,
		Choice:      "常备备用温室钥匙",
		Count:       1,
	}
	if gotCtx := ClaimsContextForEntry(coreE, settle.ClaimsContext{}); gotCtx.PersonFact {
		t.Fatalf("ClaimsContextForEntry must not compute PersonFact, got true")
	}

	got := ReadingFromEntries("combo", []*entry.Entry{aboutE, projE}, ctx)
	want := settle.ReadClaimsMembers([]settle.ClaimsMember{
		{Entry: aboutE, Born: entry.ClaimBirthChannel(aboutE)},
		{Entry: projE, Born: entry.ClaimBirthChannel(projE)},
	}, settle.ClaimsContext{ID: "combo", KnownProjects: []string{"greenhouse"}})

	if len(got.Groups) != len(want.Groups) || len(got.Groups) != 2 {
		t.Fatalf("ReadingFromEntries groups mismatch: got=%d want=%d", len(got.Groups), len(want.Groups))
	}
	for i := range want.Groups {
		if got.Groups[i].App.Place.Value != want.Groups[i].App.Place.Value {
			t.Fatalf("group %d place mismatch: got=%s want=%s", i, got.Groups[i].App.Place.Value, want.Groups[i].App.Place.Value)
		}
	}
}

func TestSameBodyMergeRespectsLaneAndStrongestIdentity(t *testing.T) {
	// Verify canonical IdentityStronger ordering: Hard > Guardrail > Normal; Active > Proposed.
	hard := Identity{Tier: IdentityHard, Status: StatusActive}
	guard := Identity{Tier: IdentityGuardrail, Status: StatusActive}
	normalActive := Identity{Tier: IdentityNormal, Status: StatusActive}
	normalProposed := Identity{Tier: IdentityNormal, Status: StatusProposed}
	if !IdentityStronger(hard, guard) || !IdentityStronger(guard, normalActive) || !IdentityStronger(normalActive, normalProposed) {
		t.Fatalf("IdentityStronger ordering broken")
	}

	// 1. Different lanes with identical body must NOT merge.
	diffLane, statsDiff := FormatLines([]Item{
		{ID: "c-1", Lane: "contract", Identity: hard, Prefix: "[硬] ", Body: "离开花房前关闭滴灌总阀"},
		{ID: "p-1", Lane: "principle", Identity: normalActive, Prefix: "[原] ", Body: "离开花房前关闭滴灌总阀"},
	}, Options{})
	if len(diffLane) != 2 || statsDiff.MergedGroups != 0 {
		t.Fatalf("different lanes must not merge: len=%d stats=%+v", len(diffLane), statsDiff)
	}

	// 2. Same lane: normal item listed before Hard item -> Hard wins primary and keeps [硬] prefix.
	sameHard, statsHard := FormatLines([]Item{
		{ID: "n-1", Lane: "contract", Identity: normalActive, Body: "离开花房前关闭滴灌总阀", Situation: "冬季巡检时"},
		{ID: "h-1", Lane: "contract", Identity: hard, Prefix: "[硬] ", Body: "离开花房前关闭滴灌总阀", Exception: "自动喷淋测试除外"},
	}, Options{})
	if len(sameHard) != 1 || statsHard.MergedGroups != 1 {
		t.Fatalf("expected same-lane merge: len=%d stats=%+v", len(sameHard), statsHard)
	}
	if sameHard[0].ID != "h-1" || sameHard[0].Identity.Tier != IdentityHard || !strings.HasPrefix(sameHard[0].Text, "[硬] ") {
		t.Fatalf("hard rule must win primary identity and prefix: %+v", sameHard[0])
	}

	// 3. Same lane: Proposed listed before Active -> Active wins primary.
	sameStatus, _ := FormatLines([]Item{
		{ID: "prop-1", Lane: "rule", Identity: normalProposed, Body: "图书归还先消磁再上架"},
		{ID: "act-1", Lane: "rule", Identity: normalActive, Body: "图书归还先消磁再上架"},
	}, Options{})
	if len(sameStatus) != 1 || sameStatus[0].ID != "act-1" || sameStatus[0].Identity.Status != StatusActive {
		t.Fatalf("active rule must beat proposed on merge: %+v", sameStatus)
	}
}

func TestUnknownReadingDoesNotSuppressCitationTail(t *testing.T) {
	unstatedE := synthUnstatedEntry("u-kitchen", "烤盘出炉先置冷却架五分钟", "kitchen", "bakery-east", "", "")
	unstatedR := ReadingFromEntry(unstatedE, settle.ClaimsContext{})

	// Item with nil Reading and no UnstatedCitations must NOT suppress the citation tail of its same-body peer.
	out, _ := FormatLines([]Item{
		{ID: "unknown-1", Lane: "rule", Body: "烤盘出炉先置冷却架五分钟"},
		{ID: "u-kitchen", Lane: "rule", Body: "烤盘出炉先置冷却架五分钟", Reading: &unstatedR},
	}, Options{Now: "2026-12-05"})
	if len(out) != 1 || out[0].Dropped {
		t.Fatalf("expected 1 merged line, got %+v", out)
	}
	if !out[0].Cite || !strings.Contains(out[0].Text, "〔出自") || !strings.Contains(out[0].Text, "bakery-east") {
		t.Fatalf("item without reading must not suppress peer citation tail: %+v", out[0])
	}
}

func TestExceptionDedupNeverDropsUnrelatedCueOverlap(t *testing.T) {
	// Counterexample: body contains cue "除非" and substring "夜间", but "夜间" does NOT follow "除非".
	// The exception "夜间" must NOT be suppressed.
	res1 := FormatLine(Item{
		ID:        "exc-counterexample",
		Body:      "除非霜冻，不在夜间打开温室顶窗",
		Exception: "夜间",
	}, Options{})
	if !strings.Contains(res1.Text, "例外：夜间") {
		t.Fatalf("unrelated cue+substring overlap must not drop exception: %q", res1.Text)
	}

	// Partial match directly after cue without clause boundary must also be kept.
	res2 := FormatLine(Item{
		ID:        "exc-partial",
		Body:      "除非夜间结霜，才开启暖风机",
		Exception: "夜间",
	}, Options{})
	if !strings.Contains(res2.Text, "例外：夜间") {
		t.Fatalf("non-boundary match after cue must not drop exception: %q", res2.Text)
	}

	// Exact exception immediately following cue and ending on clause boundary is safely deduped.
	res3 := FormatLine(Item{
		ID:        "exc-exact-cue",
		Body:      "浇水前先查湿度计（例外：幼苗盆除外）",
		Exception: "幼苗盆除外",
	}, Options{})
	if strings.Count(res3.Text, "幼苗盆除外") != 1 {
		t.Fatalf("exact exception following cue should not duplicate: %q", res3.Text)
	}

	// Whole-sentence equality is safely deduped.
	res4 := FormatLine(Item{
		ID:        "exc-whole",
		Body:      "幼苗盆除外",
		Exception: "幼苗盆除外",
	}, Options{})
	if strings.Contains(res4.Text, "例外：") {
		t.Fatalf("whole-sentence equal exception should not duplicate: %q", res4.Text)
	}
}

func TestHumanScopeLabelStripsInternalPrefixes(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"global", ""},
		{"GLOBAL", ""},
		{"project:orchard-east", "orchard-east"},
		{"PROJECT:Bakery", "Bakery"},
		{"runtime:greenhouse-cli", "greenhouse-cli"},
		{"space:library", "library"},
		{"system:persona", "persona"},
		{"task:pruning-check", "pruning-check"},
		{"workspace:west-wing", "west-wing"},
		{"scene:tea-room", "tea-room"},
		{"project:", ""},
		{"project:global", ""},
		{"温室北翼", "温室北翼"},
	}
	for _, tc := range cases {
		if got := HumanScopeLabel(tc.in); got != tc.want {
			t.Fatalf("HumanScopeLabel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSynthesizedCarrierDeBloatGolden100Groups(t *testing.T) {
	groups := make([]settle.ClaimGroupReading, 0, 100)
	for i := 0; i < 100; i++ {
		groups = append(groups, settle.ClaimGroupReading{
			Group: entry.ClaimGroup{
				Sit: fmt.Sprintf("子场景编号%03d检查流水线状态", i),
			},
			App: settle.Applicability{
				Place: settle.PlaceApplicability{Value: settle.TriUnlimited},
				Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
				Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
			},
		})
	}
	r := settle.ClaimsReading{
		ID:     "lr-g1",
		Groups: groups,
	}

	res := FormatLine(Item{
		ID:                   "lr-g1",
		Prefix:               "[硬] ",
		Body:                 "对外发送前先核对口径",
		Situation:            "对客户汇报",
		Exception:            "紧急故障除外",
		Poles:                []Pole{{Context: "评审", Choice: "先结论后依据"}},
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
		IsConfirmedHard:      true,
		Reading:              &r,
	}, Options{Now: "2026-12-10"})

	if res.Dropped {
		t.Fatalf("unexpected drop: %+v", res)
	}
	if res.MissingCarrierSituation {
		t.Fatalf("carrier with explicit Situation must not set MissingCarrierSituation")
	}
	want := "[硬] 对外发送前先核对口径（适用：对客户汇报；两端：评审时→先结论后依据；例外：紧急故障除外）"
	if res.Text != want {
		t.Fatalf("golden line mismatch:\ngot:  %q\nwant: %q", res.Text, want)
	}
	if strings.Count(res.Text, "评审时→先结论后依据") != 1 {
		t.Fatalf("poles must appear exactly once: %q", res.Text)
	}
	if strings.Count(res.Text, "紧急故障除外") != 1 {
		t.Fatalf("exception must appear exactly once: %q", res.Text)
	}
	if strings.Contains(res.Text, "子场景编号") {
		t.Fatalf("member group situations must not leak when carrier Situation is set: %q", res.Text)
	}
	if n := utf8.RuneCountInString(res.Text); n >= 100 {
		t.Fatalf("golden line rune length = %d, want < 100: %q", n, res.Text)
	}
}

func TestCarrierEmptySituationFallbackAndMissingFlag(t *testing.T) {
	memberSits := []string{
		"跨集群配置变更审批时",
		"排障",
		"夜间巡检值班时",
		"发布",
		"排障", // duplicate should be deduped before counting
		"季度容灾切换测试时",
	}
	groups := make([]settle.ClaimGroupReading, 0, len(memberSits))
	for _, s := range memberSits {
		groups = append(groups, settle.ClaimGroupReading{
			Group: entry.ClaimGroup{Sit: s},
			App: settle.Applicability{
				Place: settle.PlaceApplicability{Value: settle.TriUnlimited},
				Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
				Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
			},
		})
	}
	r := settle.ClaimsReading{ID: "lr-empty-sit", Groups: groups}

	results, stats := FormatLines([]Item{{
		ID:                   "lr-empty-sit",
		Prefix:               "[硬] ",
		Body:                 "变更上线前先备份配置快照",
		Situation:            "",
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
		IsConfirmedHard:      true,
		Reading:              &r,
	}}, Options{Now: "2026-12-10"})
	if len(results) != 1 || results[0].Dropped {
		t.Fatalf("unexpected result: %+v", results)
	}
	res := results[0]
	if !res.MissingCarrierSituation {
		t.Fatalf("expected MissingCarrierSituation=true for confirmed-hard carrier with empty own situation")
	}
	if strings.Contains(res.Text, "种情形") {
		t.Fatalf("protected confirmed-hard carrier must not silently fold member situations into summary count: got %q", res.Text)
	}
	if strings.Count(res.Text, "排障") != 1 {
		t.Fatalf("duplicate member situation must be deduplicated: got %q", res.Text)
	}
	for _, want := range []string{"跨集群配置变更审批时", "排障", "夜间巡检值班时", "发布", "季度容灾切换测试时"} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("protected confirmed-hard carrier lost member situation %q: got %q", want, res.Text)
		}
	}
	if !slices.Equal(stats.MissingCarrierSituationIDs, []string{"lr-empty-sit"}) {
		t.Fatalf("MissingCarrierSituationIDs = %v, want [lr-empty-sit]", stats.MissingCarrierSituationIDs)
	}

	// Non-protected carriers without own Situation retain the shortest-2 lexicographic fallback.
	nonProtResults, _ := FormatLines([]Item{{
		ID:                   "lr-empty-sit-nonprot",
		Prefix:               "[契约] ",
		Body:                 "变更上线前先备份配置快照",
		Situation:            "",
		IsSynthesizedCarrier: true,
		ProtectedCore:        false,
		IsConfirmedHard:      false,
		Reading:              &r,
	}}, Options{Now: "2026-12-10"})
	if len(nonProtResults) != 1 || nonProtResults[0].Dropped {
		t.Fatalf("unexpected non-protected result: %+v", nonProtResults)
	}
	wantSit := "适用：发布；排障 等 5 种情形"
	if !strings.Contains(nonProtResults[0].Text, wantSit) {
		t.Fatalf("non-protected carrier fallback situation must match exact shortest-2 lexicographic order %q: got %q", wantSit, nonProtResults[0].Text)
	}
	for _, omitted := range []string{"夜间巡检值班时", "季度容灾切换测试时", "跨集群配置变更审批时"} {
		if strings.Contains(nonProtResults[0].Text, omitted) {
			t.Fatalf("longer member situation %q should not appear on non-protected carrier: %q", omitted, nonProtResults[0].Text)
		}
	}

	// Auto-hard and confirmed/active guardrail carriers also set MissingCarrierSituation=true,
	// whereas identity_stage, proposed guardrails, and pinned/basic-identity carriers must NOT.
	scopeCases := []struct {
		name     string
		item     Item
		wantFlag bool
	}{
		{
			name: "auto_hard_carrier",
			item: Item{
				ID:                   "lr-auto-hard-nosit",
				Identity:             Identity{Tier: IdentityHard, Status: StatusActive},
				Body:                 "变更上线前先备份配置快照",
				IsSynthesizedCarrier: true,
				ProtectedCore:        true,
				Reading:              &r,
			},
			wantFlag: true,
		},
		{
			name: "active_guardrail_carrier",
			item: Item{
				ID:                   "lg-active-nosit",
				Identity:             Identity{Tier: IdentityGuardrail, Status: StatusActive},
				Body:                 "变更上线前先备份配置快照",
				IsSynthesizedCarrier: true,
				ProtectedCore:        true,
				Reading:              &r,
			},
			wantFlag: true,
		},
		{
			name: "proposed_guardrail_carrier",
			item: Item{
				ID:                   "lg-proposed-nosit",
				Identity:             Identity{Tier: IdentityGuardrail, Status: StatusProposed},
				Body:                 "变更上线前先备份配置快照",
				IsSynthesizedCarrier: true,
				ProtectedCore:        true,
				Reading:              &r,
			},
			wantFlag: false,
		},
		{
			name: "portrait_identity_stage_carrier",
			item: Item{
				ID:                   "pc-identity-nosit",
				Identity:             Identity{Tier: IdentityNormal, Status: StatusActive},
				Body:                 "变更上线前先备份配置快照",
				IsSynthesizedCarrier: true,
				ProtectedCore:        true,
				Reading:              &r,
			},
			wantFlag: false,
		},
		{
			name: "l1_pinned_or_basic_identity_carrier",
			item: Item{
				ID:                   "l1-pinned-nosit",
				Identity:             Identity{Tier: IdentityNormal, Status: StatusActive},
				Body:                 "变更上线前先备份配置快照",
				IsSynthesizedCarrier: true,
				ProtectedCore:        true,
				Reading:              &r,
			},
			wantFlag: false,
		},
	}
	for _, tc := range scopeCases {
		t.Run(tc.name, func(t *testing.T) {
			gotRes, gotStats := FormatLines([]Item{tc.item}, Options{Now: "2026-12-10"})
			if len(gotRes) != 1 || gotRes[0].Dropped {
				t.Fatalf("unexpected drop: %+v", gotRes)
			}
			if gotRes[0].MissingCarrierSituation != tc.wantFlag {
				t.Fatalf("%s: MissingCarrierSituation = %v, want %v", tc.name, gotRes[0].MissingCarrierSituation, tc.wantFlag)
			}
			hasID := slices.Contains(gotStats.MissingCarrierSituationIDs, tc.item.ID)
			if hasID != tc.wantFlag {
				t.Fatalf("%s: MissingCarrierSituationIDs=%v, want contains=%v", tc.name, gotStats.MissingCarrierSituationIDs, tc.wantFlag)
			}
		})
	}

	// Non-protected carrier still summarizes shortest 2 + count without setting MissingCarrierSituation.
	nonProt := FormatLine(Item{
		ID:                   "ov-empty-sit",
		Body:                 "变更上线前先备份配置快照",
		IsSynthesizedCarrier: true,
		ProtectedCore:        false,
		Reading:              &r,
	}, Options{Now: "2026-12-10"})
	if nonProt.MissingCarrierSituation {
		t.Fatalf("non-protected carrier must not set MissingCarrierSituation")
	}
	if !strings.Contains(nonProt.Text, "等 5 种情形") {
		t.Fatalf("non-protected carrier must still include count suffix: %q", nonProt.Text)
	}

	// Non-synthesized item caps its own multi-clause Situation at shortest 2 + count.
	ownCapped := FormatLine(Item{
		ID:                   "l0-multi-sit",
		Body:                 "发布前检查构建产物哈希",
		Situation:            "跨区域同步部署；热修；灰度；常规周发版",
		IsSynthesizedCarrier: false,
	}, Options{Now: "2026-12-10"})
	if ownCapped.MissingCarrierSituation {
		t.Fatalf("non-carrier item must not set MissingCarrierSituation")
	}
	for _, want := range []string{"热修", "灰度", "等 4 种情形"} {
		if !strings.Contains(ownCapped.Text, want) {
			t.Fatalf("non-carrier capped situation missing %q: %q", want, ownCapped.Text)
		}
	}
}

func TestMaxBytesCountsRunesAndMaxUTF8BytesCapsStanding(t *testing.T) {
	// 1. 2,000 CJK runes = 6,000 UTF-8 bytes (> 4,096 bytes) yet < 4,096 runes -> emits intact when only MaxBytes (runes) is set.
	body2000 := strings.Repeat("检", 2000)
	c1 := settle.Citation{System: settle.SystemPersona, Place: settle.Place{System: settle.SystemPersona, Space: "工程区", Project: "流水线甲"}, Day: "2026-12-01", Ref: "chats/pipe-1"}
	c2 := settle.Citation{System: settle.SystemPersona, Place: settle.Place{System: settle.SystemPersona, Space: "工程区", Project: "流水线乙"}, Day: "2026-12-02", Ref: "chats/pipe-2"}

	res2000 := FormatLine(Item{
		ID:                   "lr-cjk-2000",
		Prefix:               "[硬] ",
		Body:                 body2000,
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
		IsConfirmedHard:      true,
		UnstatedCitations:    []settle.Citation{c1, c2},
	}, Options{MaxBytes: 4096})
	if res2000.Dropped || res2000.HardLineCompacted || !res2000.Cite {
		t.Fatalf("2,000-rune CJK hard rule must emit intact under rune-only MaxBytes=4096: dropped=%v compacted=%v cite=%v", res2000.Dropped, res2000.HardLineCompacted, res2000.Cite)
	}
	if len(res2000.Text) <= 4096 {
		t.Fatalf("expected byte length > 4096 for 2,000 CJK runes, got %d", len(res2000.Text))
	}

	// 1b. With MaxUTF8Bytes=4096 also set (standing compilation path), compact to <= 4,096 valid UTF-8 bytes.
	res2000Byte := FormatLine(Item{
		ID:                   "lr-cjk-2000",
		Prefix:               "[硬] ",
		Body:                 body2000,
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
		IsConfirmedHard:      true,
		UnstatedCitations:    []settle.Citation{c1, c2},
	}, Options{MaxBytes: 4096, MaxUTF8Bytes: 4096})
	if res2000Byte.Dropped || !res2000Byte.HardLineCompacted || !res2000Byte.TailDropped {
		t.Fatalf("2,000-rune CJK hard rule must compact under MaxUTF8Bytes=4096: dropped=%v compacted=%v tailDropped=%v", res2000Byte.Dropped, res2000Byte.HardLineCompacted, res2000Byte.TailDropped)
	}
	if len(res2000Byte.Text) > 4096 || !utf8.ValidString(res2000Byte.Text) {
		t.Fatalf("compacted CJK line violated UTF-8 byte cap: len=%d valid=%v", len(res2000Byte.Text), utf8.ValidString(res2000Byte.Text))
	}

	// 2. fitCitationTail measures runes; fitCitationTailCaps additionally enforces UTF-8 bytes.
	parts := renderCitationParts([]settle.Citation{c1, c2})
	oneTail := formatCitationTail(parts[:1], true, "zh")
	runeBudget := utf8.RuneCountInString(oneTail)
	if len(oneTail) <= runeBudget {
		t.Fatalf("test fixture bug: expected CJK tail byte len (%d) > rune len (%d)", len(oneTail), runeBudget)
	}
	if got := fitCitationTail(parts, runeBudget, "zh"); got != oneTail {
		t.Fatalf("fitCitationTail must budget in runes: got=%q want=%q (budget=%d runes)", got, oneTail, runeBudget)
	}
	if got := fitCitationTailCaps(parts, runeBudget, runeBudget, "zh"); got != "" {
		t.Fatalf("fitCitationTailCaps must reject tail exceeding byte budget: got=%q (len=%d > budget=%d)", got, len(got), runeBudget)
	}

	// 3. MaxBytes <= 0 disables the cap completely (pins pre-render uncapped semantics for 5,000-rune lines).
	body5000 := strings.Repeat("规", 5000)
	res5000 := FormatLine(Item{
		ID:                   "lr-cjk-5000",
		Prefix:               "[硬] ",
		Body:                 body5000,
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
		IsConfirmedHard:      true,
	}, Options{MaxBytes: 0})
	if res5000.Dropped || res5000.HardLineCompacted || res5000.HardLineProtectedTrimmed {
		t.Fatalf("MaxBytes=0 must emit 5,000-rune line untouched: %+v", res5000)
	}
	if res5000.Text != "[硬] "+body5000 {
		t.Fatalf("MaxBytes=0 altered 5,000-rune output (got %d runes)", utf8.RuneCountInString(res5000.Text))
	}
}

func TestLevel2DegradationBranchesAndOverBudgetBuckets(t *testing.T) {
	// Branch A: Body 4,500 runes + carrier Exception + user exclusion, ProtectedCore=true -> compact Body, keep protected intact.
	t.Run("branch_a_body_over_cap_keeps_protected_intact", func(t *testing.T) {
		r := settle.ClaimsReading{
			ID: "lr-branch-a",
			Groups: []settle.ClaimGroupReading{{
				App: settle.Applicability{
					Place: settle.PlaceApplicability{
						Value:           settle.TriUnlimited,
						NotApplicableAt: []settle.Place{{System: settle.SystemPersona, Project: "sandbox-archive"}},
					},
					Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
					Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
				},
			}},
		}
		res := FormatLine(Item{
			ID:                   "lr-branch-a",
			Prefix:               "[硬] ",
			Body:                 strings.Repeat("核", 4500),
			Exception:            "紧急止损回滚窗口除外",
			IsSynthesizedCarrier: true,
			ProtectedCore:        true,
			IsConfirmedHard:      true,
			Reading:              &r,
		}, Options{MaxBytes: 4096})
		if res.Dropped || !res.HardLineCompacted || res.HardLineProtectedTrimmed || res.OmittedProtectedCount != 0 {
			t.Fatalf("Branch A unexpected flags: dropped=%v compacted=%v trimmed=%v omitted=%d", res.Dropped, res.HardLineCompacted, res.HardLineProtectedTrimmed, res.OmittedProtectedCount)
		}
		if n := utf8.RuneCountInString(res.Text); n > 4096 || !utf8.ValidString(res.Text) {
			t.Fatalf("Branch A exceeded 4096 runes or split rune: len=%d valid=%v", n, utf8.ValidString(res.Text))
		}
		for _, want := range []string{"[已截断]", "紧急止损回滚窗口除外", "不适用于sandbox-archive"} {
			if !strings.Contains(res.Text, want) {
				t.Fatalf("Branch A missing %q", want)
			}
		}
	})

	// Branch B: Protected clauses alone exceed 4,096 runes (2 user exclusions + 3 carrier exceptions, ~4,800 runes) + IsConfirmedHard=true.
	t.Run("branch_b_confirmed_hard_protected_exceeds_cap_packs_whole_clauses", func(t *testing.T) {
		uExcl1 := "排除区域甲-" + strings.Repeat("甲", 880)
		uExcl2 := "排除区域乙-" + strings.Repeat("乙", 880)
		cExc1 := "载体例外一-" + strings.Repeat("一", 980)
		cExc2 := "载体例外二-" + strings.Repeat("二", 980)
		cExc3 := "载体例外三-" + strings.Repeat("三", 980)

		r := settle.ClaimsReading{
			ID: "lr-branch-b",
			Groups: []settle.ClaimGroupReading{{
				App: settle.Applicability{
					Place: settle.PlaceApplicability{
						Value: settle.TriUnlimited,
						NotApplicableAt: []settle.Place{
							{System: settle.SystemPersona, Project: uExcl1},
							{System: settle.SystemPersona, Project: uExcl2},
						},
					},
					Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
					Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
				},
			}},
		}

		items := []Item{{
			ID:                   "lr-branch-b",
			Prefix:               "[硬] ",
			Body:                 "生产配置发布前必须执行双人校验并归档变更单",
			Exception:            strings.Join([]string{cExc1, cExc2, cExc3}, "；"),
			IsSynthesizedCarrier: true,
			ProtectedCore:        true,
			IsConfirmedHard:      true,
			Reading:              &r,
		}}
		results, stats := FormatLines(items, Options{MaxBytes: 4096})

		if len(results) != 1 {
			t.Fatalf("expected 1 result, got %d", len(results))
		}
		res := results[0]
		if res.Dropped || !res.HardLineCompacted || !res.HardLineProtectedTrimmed || res.OmittedProtectedCount != 1 {
			t.Fatalf("Branch B unexpected flags: dropped=%v compacted=%v trimmed=%v omitted=%d", res.Dropped, res.HardLineCompacted, res.HardLineProtectedTrimmed, res.OmittedProtectedCount)
		}
		if n := utf8.RuneCountInString(res.Text); n > 4096 || !utf8.ValidString(res.Text) {
			t.Fatalf("Branch B exceeded 4096 runes or split rune: len=%d valid=%v", n, utf8.ValidString(res.Text))
		}
		// Short body stays intact without truncation marker; user exclusions packed whole first, then whole carrier exceptions; cExc3 omitted completely.
		for _, want := range []string{items[0].Body, "不适用于" + uExcl1, "不适用于" + uExcl2, cExc1, cExc2, "另有 1 条例外未列，完整内容见规则页"} {
			if !strings.Contains(res.Text, want) {
				t.Fatalf("Branch B missing expected whole clause/marker %q", want)
			}
		}
		if strings.Contains(res.Text, "[已截断]") {
			t.Fatalf("Branch B must not append truncation marker when short body fits intact")
		}
		if strings.Contains(res.Text, "载体例外三") || strings.Contains(res.Text, "三三三") {
			t.Fatalf("Branch B must not include partial or truncated omitted clause cExc3")
		}
		if !slices.Equal(stats.HardProtectedTrimmedIDs, []string{"lr-branch-b"}) {
			t.Fatalf("HardProtectedTrimmedIDs = %v, want [lr-branch-b]", stats.HardProtectedTrimmedIDs)
		}
	})

	// Branch B boundary 1: non-monotonic final step where cand(total-1) + omitTail > maxRunes
	// yet cand(total) without omitTail <= maxRunes must pack all clauses with omitted=0.
	t.Run("branch_b_non_monotonic_final_step_packs_all_clauses", func(t *testing.T) {
		const maxRunes = 160
		exc1 := strings.Repeat("甲", 100)
		exc2 := "短"
		body := strings.Repeat("正", 100)
		excs := []carrierException{{text: exc1 + "；" + exc2}}

		head, ok := formatConfirmedHardHead("[硬] ", body, "[已截断]", confirmedHardMinBodyRunes, 0, true, false)
		if !ok {
			t.Fatalf("fixture invariant broken: head formatting failed")
		}
		fullBlock := renderTrimmedProtectedClauses([]protectedClause{
			{kind: clauseCarrierException, text: exc1},
			{kind: clauseCarrierException, text: exc2},
		}, "zh")
		cand1 := head + renderTrimmedProtectedClauses([]protectedClause{{kind: clauseCarrierException, text: exc1}}, "zh") + formatOmittedProtectedTail(1, "zh")
		cand2 := head + fullBlock
		if utf8.RuneCountInString(cand1) <= maxRunes || utf8.RuneCountInString(cand2) > maxRunes {
			t.Fatalf("fixture invariant broken: cand1=%d cand2=%d", utf8.RuneCountInString(cand1), utf8.RuneCountInString(cand2))
		}

		got, omitted := compactConfirmedHardProtected("[硬] ", body, "[已截断]", maxRunes, 0, nil, nil, nil, excs, nil, false, false, "zh")
		if omitted != 0 {
			t.Fatalf("expected all clauses packed (omitted=0), got omitted=%d text=%q", omitted, got)
		}
		if n := utf8.RuneCountInString(got); n > maxRunes || !utf8.ValidString(got) {
			t.Fatalf("output exceeded maxRunes or split rune: len=%d > %d valid=%v", n, maxRunes, utf8.ValidString(got))
		}
		if !strings.Contains(got, exc1) || !strings.Contains(got, exc2) || strings.Contains(got, "另有") {
			t.Fatalf("expected both clauses intact without omission marker, got %q", got)
		}
	})

	// Branch B boundary 2: single protected clause > 4,096 runes and tiny MaxBytes (availBody < 0)
	// must stay strictly <= MaxBytes runes without panicking or cutting a clause in half.
	t.Run("branch_b_extreme_single_clause_and_tiny_cap", func(t *testing.T) {
		hugeExc := "超长单条特例-" + strings.Repeat("特", 4500)
		resHuge := FormatLine(Item{
			ID:                   "lr-huge-single",
			Prefix:               "[硬] ",
			Body:                 "发布变更前先核对回滚预案",
			Exception:            hugeExc,
			IsSynthesizedCarrier: true,
			ProtectedCore:        true,
			IsConfirmedHard:      true,
		}, Options{MaxBytes: 4096})
		if resHuge.Dropped || !resHuge.HardLineCompacted || !resHuge.HardLineProtectedTrimmed || resHuge.OmittedProtectedCount != 1 {
			t.Fatalf("huge single clause unexpected flags: %+v", resHuge)
		}
		if n := utf8.RuneCountInString(resHuge.Text); n > 4096 || !utf8.ValidString(resHuge.Text) {
			t.Fatalf("huge single clause exceeded 4096 runes or split rune: len=%d valid=%v", n, utf8.ValidString(resHuge.Text))
		}
		if strings.Contains(resHuge.Text, "[已截断]") {
			t.Fatalf("huge single clause must not append truncation marker to untruncated short body: %q", resHuge.Text)
		}
		if strings.Contains(resHuge.Text, "超长单条特例") {
			t.Fatalf("huge single clause must be omitted whole, never cut in half")
		}
		if !strings.Contains(resHuge.Text, "另有 1 条例外未列，完整内容见规则页") {
			t.Fatalf("huge single clause missing omission marker: %q", resHuge.Text)
		}

		resTiny := FormatLine(Item{
			ID:                   "lr-tiny-cap",
			Prefix:               "[硬] ",
			Body:                 "发布变更前先核对回滚预案",
			Exception:            "紧急止损回滚窗口除外；沙箱环境除外",
			IsSynthesizedCarrier: true,
			ProtectedCore:        true,
			IsConfirmedHard:      true,
		}, Options{MaxBytes: 12})
		if resTiny.Dropped || !resTiny.HardLineCompacted || !resTiny.HardLineProtectedTrimmed {
			t.Fatalf("tiny cap confirmed-hard unexpected flags: %+v", resTiny)
		}
		if n := utf8.RuneCountInString(resTiny.Text); n > 12 || !utf8.ValidString(resTiny.Text) {
			t.Fatalf("tiny cap confirmed-hard exceeded MaxBytes=12 runes or split rune: got len=%d valid=%v (%q)", n, utf8.ValidString(resTiny.Text), resTiny.Text)
		}
	})

	// Branch C & D: ProtectedCore && !IsConfirmedHard drops into hard/guardrail/pinned_identity buckets; !ProtectedCore drops into other.
	t.Run("branch_c_and_d_over_budget_bucket_routing", func(t *testing.T) {
		longProtected := strings.Repeat("例", 4200)
		items := []Item{
			{
				ID:                   "lr-auto-hard",
				Lane:                 "contract",
				Identity:             Identity{Tier: IdentityHard, Status: StatusActive},
				Body:                 "自动硬规矩正文",
				Exception:            longProtected,
				IsSynthesizedCarrier: true,
				ProtectedCore:        true,
				IsConfirmedHard:      false,
			},
			{
				ID:                   "lg-guard",
				Lane:                 "guardrail",
				Identity:             Identity{Tier: IdentityGuardrail, Status: StatusActive},
				Body:                 "防误读护栏正文",
				Exception:            longProtected,
				IsSynthesizedCarrier: true,
				ProtectedCore:        true,
				IsConfirmedHard:      false,
			},
			{
				ID:                   "pin-id-1",
				Lane:                 "hot",
				Identity:             Identity{Tier: IdentityNormal, Status: StatusActive},
				Body:                 "钉选条目正文",
				Exception:            longProtected,
				IsSynthesizedCarrier: false,
				ProtectedCore:        true,
				IsConfirmedHard:      false,
			},
			{
				ID:                   "norm-other",
				Lane:                 "principle",
				Identity:             Identity{Tier: IdentityNormal, Status: StatusActive},
				Body:                 strings.Repeat("普", 4500),
				IsSynthesizedCarrier: false,
				ProtectedCore:        false,
				IsConfirmedHard:      false,
			},
		}

		results, stats := FormatLines(items, Options{MaxBytes: 4096})
		if len(results) != 4 {
			t.Fatalf("expected 4 results, got %d", len(results))
		}
		for _, r := range results {
			if !r.Dropped || r.DropReason != DropOverBudget || r.Text != "" {
				t.Fatalf("item %s must drop over_budget: %+v", r.ID, r)
			}
		}
		if stats.OverBudgetDropped != 4 {
			t.Fatalf("OverBudgetDropped = %d, want 4", stats.OverBudgetDropped)
		}
		if !slices.Equal(stats.OverBudgetHardIDs, []string{"lr-auto-hard"}) {
			t.Fatalf("OverBudgetHardIDs = %v, want [lr-auto-hard]", stats.OverBudgetHardIDs)
		}
		if !slices.Equal(stats.OverBudgetGuardrailIDs, []string{"lg-guard"}) {
			t.Fatalf("OverBudgetGuardrailIDs = %v, want [lg-guard]", stats.OverBudgetGuardrailIDs)
		}
		if !slices.Equal(stats.OverBudgetPinnedIDs, []string{"pin-id-1"}) {
			t.Fatalf("OverBudgetPinnedIDs = %v, want [pin-id-1]", stats.OverBudgetPinnedIDs)
		}
		if !slices.Equal(stats.OverBudgetOtherIDs, []string{"norm-other"}) {
			t.Fatalf("OverBudgetOtherIDs = %v, want [norm-other]", stats.OverBudgetOtherIDs)
		}
	})
}
