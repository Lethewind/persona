package curate

// Extract v2 schema tests — 40 fully synthetic golden units.
//
// Every fixture here is invented: names use the "synth-" prefix or the Chinese
// "合成" (synthetic) marker, sentences are fictional short phrases, and no actual
// person, project, account or event appears. The tests are fully offline: they
// drive the parse -> context filter -> observation verification -> entry
// projection path with raw answer JSON and a temp store, and never call a model.
//
// Coverage map (counts asserted at the end of TestExtractV2Golden40):
//   A01-A08  whole-window self-repair / retracted half-sentences / multi-turn
//            same-speaker correction / different-speaker contrast / consolidation
//   B01-B10  five non-literal ctx tags hard-filtered (hypothetical, quote, test,
//            joke, fiction) plus explicit-literal, absent-default and mixed controls
//   C01-C08  all six envelope kinds + vt{f,t,p,b}: stated statement-day vs
//            effective-day separation, day/month/year precision, qual verbatim
//   D01-D08  recording lexicon builder: deterministic order/dedup, <=1024 cap,
//            UTF-8-safe truncation, digestRequest injection only for recording
//            units (chats/docs/meetings/events zero injection), unc + ASR channel
//            floor linkage, chg passthrough
//   E01-E06  legacy answer without v2 fields, invalid enum/date tolerance, and
//            JSON Schema conformance of the upgraded schema

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/prompts"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

// --- synthetic fixture builders -------------------------------------------

type gLine struct {
	n       int
	speaker string // "我" is the synthetic owner; anything else is a synthetic other speaker
	body    string
	who     string // optional resolved who override
}

type gUnitSpec struct {
	ref    string
	entity string
	kind   string
	id     string
	lines  []gLine
	people []string
}

func gL(n int, body string) gLine { return gLine{n: n, speaker: "我", body: body} }

func gChatUnit(id, kind string, lines ...gLine) gUnitSpec {
	return gUnitSpec{ref: "chats/" + id, entity: "chats", kind: kind, id: id, lines: lines}
}

func gRecUnit(id string, lines ...gLine) gUnitSpec {
	return gUnitSpec{ref: "recordings/" + id, entity: "recordings", kind: "recording", id: id, lines: lines}
}

func buildGoldenUnit(s gUnitSpec) (*Unit, triage.Decision) {
	u := &Unit{
		Ref:    s.ref,
		Entity: s.entity,
		Day:    "2026-12-05", // fixed statement day for statement-day vs effective-day assertions
		Meta:   kbsrc.Meta{ID: s.id, Kind: s.kind, Name: s.id, People: s.people},
		Who:    map[int]string{},
	}
	d := triage.Decision{Chat: s.ref, Shown: map[int]bool{}, Tier: triage.TierOwn}
	for _, l := range s.lines {
		sp := l.speaker
		if sp == "我" {
			sp = norm.Me
		}
		u.Lines = append(u.Lines, norm.Line{N: l.n, Speaker: sp, Body: l.body})
		d.Shown[l.n] = true
		switch {
		case l.who != "":
			u.Who[l.n] = l.who
		case l.speaker == "我":
			u.Who[l.n] = entry.WhoSelf
		}
	}
	return u, d
}

// goldenV2Known is the synthetic knowledge table shared by the golden units.
func goldenV2Known() *known {
	k := &known{
		people: map[string]string{
			"synth-pa": "合成甲",
			"synth-pb": "合成乙",
			"synth-pc": "合成丙",
			"synth-pq": "合成覃",
		},
		projects: map[string]string{"synth-proj-a": "合成项目阿尔法"},
		byName:   map[string][]string{},
	}
	for id, n := range k.people {
		k.byName[norm.Q(n)] = append(k.byName[norm.Q(n)], "people/"+id)
	}
	k.byName[norm.Q("合成项目阿尔法")] = []string{"projects/synth-proj-a"}
	return k
}

// gObs builds one observation JSON map with the schema-required base fields;
// fields override or add v2 observation keys.
func gObs(fields map[string]any) map[string]any {
	base := map[string]any{
		"facet":      "persona",
		"domain":     "work",
		"confidence": "high",
		"impact":     map[string]any{"moment": "every_turn", "action": "合成助手动作：按该黄金单元的口径处理后续事项"},
		"evidence":   []any{map[string]any{"n": 1, "quote": "合成引文锚点"}},
	}
	for k, v := range fields {
		base[k] = v
	}
	return base
}

func gEv(n int, quote string) []any {
	return []any{map[string]any{"n": n, "quote": quote}}
}

func gImpact(moment, action, object string) map[string]any {
	m := map[string]any{"moment": moment, "action": action}
	if object != "" {
		m["object"] = object
	}
	return m
}

func gAnswer(obs ...map[string]any) string {
	b, err := json.Marshal(map[string]any{
		"summary":      []any{},
		"facts":        []any{},
		"mentions":     []any{},
		"assertions":   []any{},
		"observations": obs,
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// --- the 40 golden units ---------------------------------------------------

type goldenCase struct {
	id    string
	group string
	title string

	unit  gUnitSpec
	known *known
	setup func(*store.State)

	obs          []map[string]any
	raw          string // optional full raw answer (schema-contract case)
	strictSchema bool   // default true; false only for intentionally invalid-enum fixtures

	// common outcome assertions on the marker entry
	marker      string // entry.Text that must exist
	noMarker    string // entry.Text that must not exist
	rejectCode  string // a rejection with this code must be logged
	filterCount int    // run.Counts["obs_filtered_ctx"]
	wantKind    entry.EntryKind
	wantVT      *entry.ValidTime
	wantQual    string
	wantChg     bool
	wantUnc     bool
	wantEvRows  int
	check       func(t *testing.T, c *Curator, run *store.Run, u *Unit)
}

func goldenCases() []goldenCase {
	return []goldenCase{
		// ===== Category A: whole-window self-repair (8) =================
		{
			id: "G-A01", group: "A", title: "single-speaker on-the-spot repair keeps final wording only",
			unit: gChatUnit("synth-a01", "dm",
				gL(1, "我之前说职级是 synth-level-m……哎不对，是 synth-level-n，以这个为准")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "用户当前职业职级为 synth-level-n", "type": "role", "kind": "state", "chg": true,
				"evidence": gEv(1, "不对，是 synth-level-n"),
			})},
			marker: "用户当前职业职级为 synth-level-n", noMarker: "用户当前职业职级为 synth-level-m",
			wantKind: entry.KindState, wantChg: true,
		},
		{
			id: "G-A02", group: "A", title: "multi-turn same-speaker correction chain synth-level-l>synth-level-m>synth-level-n",
			unit: gChatUnit("synth-a02", "dm",
				gL(1, "我现在职级是 synth-level-l"),
				gL(2, "等等，上个月刚晋升，应该是 synth-level-m"),
				gL(3, "不对，HR 系统里是 synth-level-n，以 synth-level-n 为准")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "用户当前职业职级为 synth-level-n", "type": "role", "kind": "state", "chg": true,
				"evidence": gEv(3, "HR 系统里是 synth-level-n"),
			})},
			marker: "用户当前职业职级为 synth-level-n", wantKind: entry.KindState, wantChg: true,
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				e := entryWith(c, "用户当前职业职级为 synth-level-n")
				if e == nil || len(e.Evidence) != 1 || e.Evidence[0].N != 3 {
					t.Fatalf("A02: final entry must cite line 3 only, got %+v", e)
				}
			},
		},
		{
			id: "G-A03", group: "A", title: "restarted sentence repairs a project codename",
			unit: gChatUnit("synth-a03", "dm",
				gL(1, "那个项目代号叫 synth-阿尔法……不对，叫 synth-贝塔")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "用户在推进的项目代号为 synth-贝塔", "type": "current_work", "kind": "state", "chg": true,
				"evidence": gEv(1, "叫 synth-贝塔"),
			})},
			marker: "用户在推进的项目代号为 synth-贝塔", wantKind: entry.KindState, wantChg: true,
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				if entryWith(c, "用户在推进的项目代号为 synth-阿尔法") != nil {
					t.Fatal("A03: retracted codename must not become an entry")
				}
			},
		},
		{
			id: "G-A04", group: "A", title: "different speakers contrasted: self and a named other",
			unit: gUnitSpec{ref: "chats/synth-a04", entity: "chats", kind: "dm", id: "synth-a04",
				people: []string{"synth-pa", "synth-pb"},
				lines: []gLine{
					gL(1, "我负责 synth-伽马 项目的后端"),
					{n: 2, speaker: "合成甲", body: "synth-伽马 的前端是合成乙负责", who: "person:synth-pa"},
				}},
			obs: []map[string]any{
				gObs(map[string]any{
					"text": "用户负责 synth-伽马 项目后端", "kind": "relation",
					"evidence": gEv(1, "我负责 synth-伽马 项目的后端"),
				}),
				gObs(map[string]any{
					"facet": "people", "person": "合成乙", "part": "fact",
					"text":     "synth-伽马 项目前端由合成乙负责",
					"impact":   gImpact("kb_lookup", "查询合成乙卡片时带出其负责的合成项目", "合成乙"),
					"evidence": gEv(2, "synth-伽马 的前端是合成乙负责"),
				}),
			},
			marker: "用户负责 synth-伽马 项目后端", wantKind: entry.KindRelation,
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				e := entryWith(c, "synth-伽马 项目前端由合成乙负责")
				if e == nil {
					t.Fatal("A04: other-speaker people entry missing")
				}
				if e.Person != "person:synth-pb" {
					t.Errorf("A04: person=%q want person:synth-pb", e.Person)
				}
				if !e.ReportedOnly || len(e.Evidence) != 1 || !e.Evidence[0].Reported {
					t.Errorf("A04: expected reported-only evidence, got %+v", e.Evidence)
				}
			},
		},
		{
			id: "G-A05", group: "A", title: "self-repaired standing interaction rule keeps final constraint",
			unit: gChatUnit("synth-a05", "assistant",
				gL(1, "以后包饺子别捏花边……算了，还是保留三褶边，别改了"),
				gLine{n: 2, speaker: "助手", body: "好的，饺子保留三褶边"}),
			obs: []map[string]any{gObs(map[string]any{
				"facet": "interaction", "type": "rule",
				"text": "包饺子保留三褶边造型", "situation": "在厨房包饺子",
				"choice": "包饺子时保留三褶边",
				"impact": gImpact("report", "包饺子时按三褶边捏合", ""),
				"kind":   "rule", "chg": true,
				"evidence": gEv(1, "还是保留三褶边"),
			})},
			marker: "包饺子保留三褶边造型", wantKind: entry.KindRule, wantChg: true,
		},
		{
			id: "G-A06", group: "A", title: "recording window name repair carries unc and stays ASR",
			unit: gRecUnit("synth-a06",
				gL(1, "联系人名字是合成秦……不对，是合成覃")),
			obs: []map[string]any{gObs(map[string]any{
				"facet": "people", "person": "合成覃", "part": "fact",
				"text": "合成覃是用户的合成联系人", "kind": "relation", "chg": true, "unc": true,
				"impact":   gImpact("kb_lookup", "查询合成覃卡片时带出该联系人事实", "合成覃"),
				"evidence": gEv(1, "不对，是合成覃"),
			})},
			marker: "合成覃是用户的合成联系人", wantKind: entry.KindRelation, wantChg: true, wantUnc: true,
			check: func(t *testing.T, c *Curator, _ *store.Run, u *Unit) {
				e := entryWith(c, "合成覃是用户的合成联系人")
				if e == nil || len(e.Evidence) != 1 {
					t.Fatalf("A06: marker entry/evidence missing: %+v", e)
				}
				ev := e.Evidence[0]
				if ev.Authority == entry.AuthDirectSelfCorrection {
					t.Fatal("A06: recording repair must not earn direct-self-correction authority")
				}
				if ch := entry.ChannelOf(ev, entry.UnitMeta{Kind: u.Entity}); ch != entry.ChannelASR {
					t.Fatalf("A06: channel=%q want asr", ch)
				}
			},
		},
		{
			id: "G-A07", group: "A", title: "two speakers each repair in one window; final values separate",
			unit: gUnitSpec{ref: "chats/synth-a07", entity: "chats", kind: "dm", id: "synth-a07",
				people: []string{"synth-pc"},
				lines: []gLine{
					gL(1, "我今天用 synth-工具甲 的默认配置……不对，要用 synth-工具乙"),
					{n: 2, speaker: "合成丙", body: "我负责的模块是 synth-模块一……口误，是 synth-模块二", who: "person:synth-pc"},
				}},
			obs: []map[string]any{
				gObs(map[string]any{
					"facet": "tools", "object": "synth-工具乙",
					"text": "使用 synth-工具乙 的配置", "choice": "配置时选用 synth-工具乙",
					"impact": gImpact("use_object", "操作该工具时使用修正后的名称", "synth-工具乙"),
					"kind":   "state", "chg": true,
					"evidence": gEv(1, "要用 synth-工具乙"),
				}),
				gObs(map[string]any{
					"facet": "people", "person": "合成丙", "part": "fact",
					"text":     "合成丙负责 synth-模块二",
					"impact":   gImpact("kb_lookup", "查询合成丙卡片时带出其负责模块", "合成丙"),
					"evidence": gEv(2, "是 synth-模块二"),
				}),
			},
			marker: "使用 synth-工具乙 的配置", wantKind: entry.KindState, wantChg: true,
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				if entryWith(c, "合成丙负责 synth-模块二") == nil {
					t.Fatal("A07: second speaker's final entry missing")
				}
				if entryWith(c, "使用 synth-工具甲 的配置") != nil {
					t.Fatal("A07: retracted tool name must not be an entry")
				}
			},
		},
		{
			id: "G-A08", group: "A", title: "consolidated answer emits exactly the two final observations",
			unit: gChatUnit("synth-a08", "dm",
				gL(1, "我之前常用合成语乙"),
				gL(2, "不对，主力语言是合成语甲"),
				gL(3, "对，主力语言是合成语甲"),
				gL(4, "另外我在合成市办公")),
			obs: []map[string]any{
				gObs(map[string]any{
					"text": "用户的主力语言为合成语甲", "kind": "state",
					"evidence": gEv(2, "主力语言是合成语甲"),
				}),
				gObs(map[string]any{
					"text": "用户所在城市为合成市", "kind": "state",
					"evidence": gEv(4, "我在合成市办公"),
				}),
			},
			check: func(t *testing.T, c *Curator, run *store.Run, _ *Unit) {
				if len(c.St.S.Entries) != 2 {
					t.Fatalf("A08: entries=%d want 2: %+v", len(c.St.S.Entries), c.St.S.Entries)
				}
				if run.Counts["obs_kept"] != 2 {
					t.Fatalf("A08: obs_kept=%d want 2", run.Counts["obs_kept"])
				}
			},
		},

		// ===== Category B: context isolation (10) ==========================
		{
			id: "G-B01", group: "B", title: "hypothetical scenario is filtered",
			unit: gChatUnit("synth-b01", "dm", gL(1, "假设我明年换到合成城，通勤会变长")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "假设用户明年换到合成城", "ctx": "hypothetical",
				"evidence": gEv(1, "假设我明年换到合成城"),
			})},
			noMarker: "假设用户明年换到合成城", rejectCode: obsNonRealContext, filterCount: 1,
		},
		{
			id: "G-B02", group: "B", title: "quoted other person's words are filtered",
			unit: gChatUnit("synth-b02", "dm", gL(1, "合成甲说他下周要去合成港出差")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "合成甲称其下周去合成港出差", "ctx": "quote",
				"evidence": gEv(1, "合成甲说他下周要去合成港出差"),
			})},
			noMarker: "合成甲称其下周去合成港出差", rejectCode: obsNonRealContext, filterCount: 1,
		},
		{
			id: "G-B03", group: "B", title: "test/demo instruction is filtered",
			unit: gChatUnit("synth-b03", "assistant", gL(1, "这是一条测试指令：请验证合成测试夹具是否正常")),
			obs: []map[string]any{gObs(map[string]any{
				"facet": "interaction", "type": "test",
				"text": "合成测试指令不应写入长期记忆", "choice": "测试指令只在当次验证中使用",
				"impact":   gImpact("every_turn", "识别到测试语境时不沉淀为用户规矩", ""),
				"ctx":      "test",
				"evidence": gEv(1, "这是一条测试指令"),
			})},
			noMarker: "合成测试指令不应写入长期记忆", rejectCode: obsNonRealContext, filterCount: 1,
		},
		{
			id: "G-B04", group: "B", title: "joke is filtered",
			unit: gChatUnit("synth-b04", "dm", gL(1, "哈哈我要是能把 bug 都笑话没就好了")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "用户开玩笑说能把 bug 笑话没", "ctx": "joke",
				"evidence": gEv(1, "把 bug 都笑话没"),
			})},
			noMarker: "用户开玩笑说能把 bug 笑话没", rejectCode: obsNonRealContext, filterCount: 1,
		},
		{
			id: "G-B05", group: "B", title: "fiction/plot character line is filtered",
			unit: gChatUnit("synth-b05", "dm", gL(1, "剧情里合成侠说他要守护合成城")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "虚构角色合成侠守护合成城", "ctx": "fiction",
				"evidence": gEv(1, "剧情里合成侠说他要守护合成城"),
			})},
			noMarker: "虚构角色合成侠守护合成城", rejectCode: obsNonRealContext, filterCount: 1,
		},
		{
			id: "G-B06", group: "B", title: "explicit real context passes",
			unit: gChatUnit("synth-b06", "dm", gL(1, "我确认从下周起每周三做合成复盘")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "用户每周三做合成复盘", "ctx": "real", "kind": "plan",
				"evidence": gEv(1, "每周三做合成复盘"),
			})},
			marker: "用户每周三做合成复盘", wantKind: entry.KindPlan,
		},
		{
			id: "G-B07", group: "B", title: "absent ctx defaults to real and keeps legacy behavior",
			unit: gChatUnit("synth-b07", "dm", gL(1, "我习惯先洗菜再切菜下锅")),
			obs: []map[string]any{gObs(map[string]any{
				"text":     "用户习惯先洗菜再切菜下锅",
				"evidence": gEv(1, "先洗菜再切菜下锅"),
			})},
			marker: "用户习惯先洗菜再切菜下锅",
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				e := entryWith(c, "用户习惯先洗菜再切菜下锅")
				if e == nil || e.Kind != "" {
					t.Fatalf("B07: legacy-default entry must have empty kind, got %+v", e)
				}
			},
		},
		{
			id: "G-B08", group: "B", title: "hypothetical filter emits per-context telemetry label",
			unit: gChatUnit("synth-b08", "dm", gL(1, "假如预算翻倍，我想把合成巡检频率提到每天两次")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "假设预算翻倍时提高合成巡检频率", "ctx": "hypothetical",
				"evidence": gEv(1, "假如预算翻倍"),
			})},
			rejectCode: obsNonRealContext, filterCount: 1,
			check: func(t *testing.T, c *Curator, run *store.Run, _ *Unit) {
				if run.Counts["obs_filtered_ctx:hypothetical"] != 1 {
					t.Fatalf("B08: labeled count=%v", run.Counts)
				}
			},
		},
		{
			id: "G-B09", group: "B", title: "quote filter runs before people resolution gates",
			unit: gUnitSpec{ref: "chats/synth-b09", entity: "chats", kind: "dm", id: "synth-b09",
				people: []string{"synth-pb"},
				lines:  []gLine{{n: 1, speaker: "合成乙", body: "我转述一句：合成项目截止日是合成月底", who: "person:synth-pb"}}},
			obs: []map[string]any{gObs(map[string]any{
				"facet": "people", "person": "合成乙", "part": "fact",
				"text": "合成乙转述合成项目截止日", "ctx": "quote",
				"impact":   gImpact("kb_lookup", "查询合成乙卡片时带出转述内容", "合成乙"),
				"evidence": gEv(1, "我转述一句"),
			})},
			noMarker: "合成乙转述合成项目截止日", rejectCode: obsNonRealContext, filterCount: 1,
		},
		{
			id: "G-B10", group: "B", title: "mixed real+joke answer keeps only the real observation",
			unit: gChatUnit("synth-b10", "dm",
				gL(1, "我每天早上先去合成菜园浇水；哈哈，我还能把番茄苗笑醒")),
			obs: []map[string]any{
				gObs(map[string]any{
					"text": "用户每天早上先去合成菜园浇水", "ctx": "real",
					"evidence": gEv(1, "每天早上先去合成菜园浇水"),
				}),
				gObs(map[string]any{
					"text": "用户开玩笑说能把番茄苗笑醒", "ctx": "joke",
					"evidence": gEv(1, "把番茄苗笑醒"),
				}),
			},
			marker: "用户每天早上先去合成菜园浇水", rejectCode: obsNonRealContext, filterCount: 1,
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				if entryWith(c, "用户开玩笑说能把番茄苗笑醒") != nil {
					t.Fatal("B10: joke observation must not become an entry")
				}
				if len(c.St.S.Entries) != 1 {
					t.Fatalf("B10: entries=%d want 1", len(c.St.S.Entries))
				}
			},
		},

		// ===== Category C: six kinds + valid-time + qual (8) ================
		{
			id: "G-C01", group: "C", title: "state + stated day precision: statement day != effective day",
			unit: gChatUnit("synth-c01", "dm",
				gL(1, "从 2027-03-01 起我调到合成市团队，职级定 synth-level-o")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "用户职业职级为 synth-level-o 并调入合成市团队", "type": "role", "kind": "state",
				"vt":       map[string]any{"f": "2027-03-01", "p": "day", "b": "stated"},
				"qual":     "按公司职级口径",
				"evidence": gEv(1, "从 2027-03-01 起我调到合成市团队"),
			})},
			marker: "用户职业职级为 synth-level-o 并调入合成市团队", wantKind: entry.KindState,
			wantVT:   &entry.ValidTime{F: "2027-03-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
			wantQual: "按公司职级口径",
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				e := entryWith(c, "用户职业职级为 synth-level-o 并调入合成市团队")
				if e == nil || len(e.Evidence) == 0 || e.Evidence[0].Day != "2026-12-05" {
					t.Fatalf("C01: evidence day must stay the statement day 2026-12-05, got %+v", e)
				}
			},
		},
		{
			id: "G-C02", group: "C", title: "event + month precision with event basis",
			unit: gChatUnit("synth-c02", "dm", gL(1, "2026 年 11 月我们办了合成发布周")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "合成发布周于 2026 年 11 月举办", "type": "situation", "kind": "event",
				"vt":       map[string]any{"f": "2026-11", "p": "month", "b": "event"},
				"evidence": gEv(1, "2026 年 11 月我们办了合成发布周"),
			})},
			marker: "合成发布周于 2026 年 11 月举办", wantKind: entry.KindEvent,
			wantVT: &entry.ValidTime{F: "2026-11", P: entry.VTPrecMonth, B: entry.VTBasisEvent},
		},
		{
			id: "G-C03", group: "C", title: "plan with deadline in vt.t at month precision",
			unit: gChatUnit("synth-c03", "dm", gL(1, "我计划 2027 年 1 月前完成 synth-路线图 第一版")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "synth-路线图第一版计划于 2027 年 1 月前完成", "type": "goal", "kind": "plan",
				"vt":       map[string]any{"t": "2027-01", "p": "month", "b": "stated"},
				"evidence": gEv(1, "2027 年 1 月前完成"),
			})},
			marker: "synth-路线图第一版计划于 2027 年 1 月前完成", wantKind: entry.KindPlan,
			wantVT: &entry.ValidTime{T: "2027-01", P: entry.VTPrecMonth, B: entry.VTBasisStated},
		},
		{
			id: "G-C04", group: "C", title: "rule with yearly review date in vt.t",
			unit: gChatUnit("synth-c04", "assistant",
				gL(1, "以后每年 1 月复核一次这套合成轮作说明")),
			obs: []map[string]any{gObs(map[string]any{
				"facet": "interaction", "type": "rule",
				"text": "合成轮作说明每年 1 月复核一次", "situation": "年度规矩复核",
				"choice":   "每年 1 月复核合成轮作说明",
				"impact":   gImpact("report", "每年 1 月提醒并执行合成轮作说明复核", ""),
				"kind":     "rule",
				"vt":       map[string]any{"t": "2027", "p": "year", "b": "stated"},
				"evidence": gEv(1, "每年 1 月复核一次这套合成轮作说明"),
			})},
			marker: "合成轮作说明每年 1 月复核一次", wantKind: entry.KindRule,
			wantVT: &entry.ValidTime{T: "2027", P: entry.VTPrecYear, B: entry.VTBasisStated},
		},
		{
			id: "G-C05", group: "C", title: "trait with explicit change flag",
			unit: gChatUnit("synth-c05", "dm",
				gL(1, "我现在更看重先给菜地施肥再播种，以前我是先撒种子")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "用户偏好先给菜地施肥再播种", "type": "preference", "kind": "trait", "chg": true,
				"evidence": gEv(1, "更看重先给菜地施肥再播种"),
			})},
			marker: "用户偏好先给菜地施肥再播种", wantKind: entry.KindTrait, wantChg: true,
		},
		{
			id: "G-C06", group: "C", title: "relation with yearly interval start",
			unit: gUnitSpec{ref: "chats/synth-c06", entity: "chats", kind: "dm", id: "synth-c06",
				people: []string{"synth-pb"},
				lines:  []gLine{gL(1, "我和合成乙的合作关系从 2025 年开始")}},
			obs: []map[string]any{gObs(map[string]any{
				"facet": "people", "person": "合成乙", "part": "fact",
				"text": "用户与合成乙的合作关系自 2025 年起存续", "kind": "relation",
				"vt":       map[string]any{"f": "2025", "p": "year", "b": "stated"},
				"impact":   gImpact("kb_lookup", "查询合成乙卡片时带出合作区间", "合成乙"),
				"evidence": gEv(1, "我和合成乙的合作关系从 2025 年开始"),
			})},
			marker: "用户与合成乙的合作关系自 2025 年起存续", wantKind: entry.KindRelation,
			wantVT: &entry.ValidTime{F: "2025", P: entry.VTPrecYear, B: entry.VTBasisStated},
		},
		{
			id: "G-C07", group: "C", title: "qualifier kept verbatim with unknown precision",
			unit: gChatUnit("synth-c07", "dm",
				gL(1, "这个口径只算合成业务线，不含外包，2026 年的数都按这个来")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "合成业务线口径下的年度统计", "kind": "state",
				"vt":       map[string]any{"f": "2026", "p": "unknown", "b": "observed"},
				"qual":     "口径：仅统计合成业务线，不含外包",
				"evidence": gEv(1, "只算合成业务线，不含外包"),
			})},
			marker: "合成业务线口径下的年度统计", wantKind: entry.KindState,
			wantVT:   &entry.ValidTime{F: "2026", P: entry.VTPrecUnknown, B: entry.VTBasisObserved},
			wantQual: "口径：仅统计合成业务线，不含外包",
		},
		{
			id: "G-C08", group: "C", title: "full f+t day interval preserved",
			unit: gChatUnit("synth-c08", "dm",
				gL(1, "我在合成项目组的任期是 2026-01-01 到 2026-06-30")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "用户在合成项目组的任期区间为 2026 年上半年", "type": "role", "kind": "state",
				"vt":       map[string]any{"f": "2026-01-01", "t": "2026-06-30", "p": "day", "b": "stated"},
				"qual":     "任期口径",
				"evidence": gEv(1, "2026-01-01 到 2026-06-30"),
			})},
			marker: "用户在合成项目组的任期区间为 2026 年上半年", wantKind: entry.KindState,
			wantVT:   &entry.ValidTime{F: "2026-01-01", T: "2026-06-30", P: entry.VTPrecDay, B: entry.VTBasisStated},
			wantQual: "任期口径",
		},

		// ===== Category D: recording lexicon + flags (8) =======================
		{
			id: "G-D01", group: "D", title: "lexicon collects contacts/aliases/projects in deterministic weight order",
			unit: gChatUnit("synth-d01", "dm", gL(1, "合成单元 D01 的合成台词")),
			setup: func(s *store.State) {
				s.Contacts["person:synth-d01-a"] = &entry.Contact{Person: "person:synth-d01-a", Name: "合成甲", Score: 10, Aliases: []string{"synth甲"}}
				s.Contacts["person:synth-d01-b"] = &entry.Contact{Person: "person:synth-d01-b", Name: "合成乙", Score: 5}
				s.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "synth-proj-a", Name: "合成项目阿尔法", Aliases: []string{"synth-alpha"}}}}
			},
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				lex := buildRecordingLexicon(c.St.S, DefaultRecordingLexiconBytes)
				for _, want := range []string{"合成甲", "synth甲", "合成乙", "合成项目阿尔法", "synth-alpha"} {
					if !strings.Contains(lex, want) {
						t.Errorf("D01: lexicon %q missing term %q", lex, want)
					}
				}
				iA := strings.Index(lex, "合成甲")
				iB := strings.Index(lex, "合成乙")
				iP := strings.Index(lex, "合成项目阿尔法")
				if !(iA >= 0 && iB > iA && iP > iB) {
					t.Fatalf("D01: weight order wrong: %q (idx %d/%d/%d)", lex, iA, iB, iP)
				}
				if lex2 := buildRecordingLexicon(c.St.S, DefaultRecordingLexiconBytes); lex2 != lex {
					t.Fatal("D01: lexicon build is not deterministic")
				}
			},
		},
		{
			id: "G-D02", group: "D", title: "lexicon hard-caps at 1024 bytes with valid UTF-8 under a large state",
			unit: gChatUnit("synth-d02", "dm", gL(1, "合成单元 D02")),
			setup: func(s *store.State) {
				for i := 0; i < 60; i++ {
					id := "person:synth-d02-" + strconv.Itoa(i)
					s.Contacts[id] = &entry.Contact{Person: id, Name: "合成联系人编号" + strconv.Itoa(i) + "甲乙丙", Score: i + 1}
				}
			},
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				lex := buildRecordingLexicon(c.St.S, 1024)
				if n := len([]byte(lex)); n > 1024 {
					t.Fatalf("D02: lexicon bytes=%d > 1024", n)
				}
				if !utf8.ValidString(lex) {
					t.Fatal("D02: lexicon is not valid UTF-8")
				}
				if def := buildRecordingLexicon(c.St.S, 0); def != buildRecordingLexicon(c.St.S, DefaultRecordingLexiconBytes) {
					t.Fatal("D02: non-positive budget must default to 1024")
				}
			},
		},
		{
			id: "G-D03", group: "D", title: "budget packing stops at a whole-term boundary (no half word, UTF-8 safe)",
			unit: gChatUnit("synth-d03", "dm", gL(1, "合成单元 D03")),
			setup: func(s *store.State) {
				// Short high-priority term sorts first; the long term would cross
				// the 20-byte budget together with its separator and must be skipped
				// as a whole rather than cut into a半截残词.
				s.Contacts["person:synth-d03-a"] = &entry.Contact{Person: "person:synth-d03-a", Name: "合成甲", Score: 10}
				s.Contacts["person:synth-d03-b"] = &entry.Contact{Person: "person:synth-d03-b", Name: "合成联系人名称甲乙丙丁", Score: 1}
			},
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				lex := buildRecordingLexicon(c.St.S, 20)
				if len([]byte(lex)) > 20 || !utf8.ValidString(lex) {
					t.Fatalf("D03: budget violation lex=%q bytes=%d valid=%v", lex, len([]byte(lex)), utf8.ValidString(lex))
				}
				if lex != "合成甲" {
					t.Fatalf("D03: expected only the whole first term %q, got %q", "合成甲", lex)
				}
				if strings.Contains(lex, "联系人") {
					t.Fatalf("D03: long term must not appear even as a fragment: %q", lex)
				}
			},
		},
		{
			id: "G-D04", group: "D", title: "equal-weight terms sort by text and normalized duplicates collapse",
			unit: gChatUnit("synth-d04", "dm", gL(1, "合成单元 D04")),
			setup: func(s *store.State) {
				s.Contacts["person:synth-d04-a"] = &entry.Contact{Person: "person:synth-d04-a", Name: "Synth 锚点", Score: 7, Aliases: []string{"synth-anchor"}}
				s.Contacts["person:synth-d04-b"] = &entry.Contact{Person: "person:synth-d04-b", Name: "synth锚点", Score: 7}
			},
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				lex := buildRecordingLexicon(c.St.S, 1024)
				terms := strings.Split(lex, recordingLexSeparator)
				seen := map[string]bool{}
				for _, tm := range terms {
					q := norm.Q(tm)
					if seen[q] {
						t.Fatalf("D04: duplicate normalized term %q in %q", tm, lex)
					}
					seen[q] = true
				}
				if buildRecordingLexicon(c.St.S, 1024) != lex {
					t.Fatal("D04: nondeterministic order")
				}
			},
		},
		{
			id: "G-D05", group: "D", title: "digestRequest injects the lexicon block for a recording unit",
			unit: gRecUnit("synth-d05", gL(1, "这是一段合成录音转写，提到合成词表锚点")),
			setup: func(s *store.State) {
				s.Contacts["person:synth-d05"] = &entry.Contact{Person: "person:synth-d05", Name: "合成词表锚点", Score: 99}
			},
			check: func(t *testing.T, c *Curator, _ *store.Run, u *Unit) {
				req, _ := c.digestRequest(c.builder(u.Day, nil), u,
					triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}, nil, goldenV2Known())
				if !strings.Contains(req.User, `"recording_lexicon"`) {
					t.Fatalf("D05: recording request missing recording_lexicon: %s", req.User)
				}
				if !strings.Contains(req.User, "合成词表锚点") {
					t.Fatalf("D05: lexicon term missing from request: %s", req.User)
				}
				if len(req.Schema) == 0 {
					t.Fatal("D05: request must carry the daily schema")
				}
			},
		},
		{
			id: "G-D06", group: "D", title: "chats/docs/meetings/events get zero lexicon injection; recording control injects",
			unit: gChatUnit("synth-d06", "dm", gL(1, "合成单元 D06")),
			setup: func(s *store.State) {
				s.Contacts["person:synth-d06"] = &entry.Contact{Person: "person:synth-d06", Name: "合成词表锚点", Score: 99}
			},
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				specs := []gUnitSpec{
					gChatUnit("synth-d06-chat", "dm", gL(1, "聊天合成台词")),
					{ref: "docs/synth-d06-doc", entity: "docs", kind: "doc", id: "synth-d06-doc", lines: []gLine{gL(1, "文档合成内容")}},
					{ref: "meetings/synth-d06-mtg", entity: "meetings", kind: "meeting", id: "synth-d06-mtg", lines: []gLine{gL(1, "会议合成内容")}},
					{ref: "events/synth-d06-evt", entity: "events", kind: "event", id: "synth-d06-evt", lines: []gLine{gL(1, "事件合成内容")}},
					gRecUnit("synth-d06-rec", gL(1, "录音合成内容，提到合成词表锚点")),
				}
				for i, sp := range specs {
					u, d := buildGoldenUnit(sp)
					req, _ := c.digestRequest(c.builder(u.Day, nil), u, d, nil, goldenV2Known())
					has := strings.Contains(req.User, `"recording_lexicon"`)
					if i < 4 && has {
						t.Errorf("D06: non-recording unit %s must have zero lexicon injection", sp.ref)
					}
					if i == 4 && !has {
						t.Error("D06: recording control must inject the lexicon")
					}
				}
			},
		},
		{
			id: "G-D07", group: "D", title: "recording unc=true persists and the ASR channel floor holds",
			unit: gRecUnit("synth-d07", gL(1, "那个专名听着像合成覃，不太确定")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "录音中的合成专名待核条目", "unc": true,
				"evidence": gEv(1, "那个专名听着像合成覃"),
			})},
			marker: "录音中的合成专名待核条目", wantUnc: true,
			check: func(t *testing.T, c *Curator, _ *store.Run, u *Unit) {
				e := entryWith(c, "录音中的合成专名待核条目")
				if e == nil || len(e.Evidence) != 1 || !e.Evidence[0].Unc {
					t.Fatalf("D07: unc flag not persisted: %+v", e)
				}
				ev := e.Evidence[0]
				if ev.Authority == entry.AuthDirectSelfCorrection {
					t.Fatal("D07: recording evidence must not be C1 correction")
				}
				if ch := entry.ChannelOf(ev, entry.UnitMeta{Kind: u.Entity}); ch != entry.ChannelASR {
					t.Fatalf("D07: channel=%q want asr", ch)
				}
			},
		},
		{
			id: "G-D08", group: "D", title: "recording chg=true passthrough and lexicon request coexist",
			unit: gRecUnit("synth-d08", gL(1, "不是合成甲，是合成乙，这个变更以合成乙为准")),
			setup: func(s *store.State) {
				s.Contacts["person:synth-d08-a"] = &entry.Contact{Person: "person:synth-d08-a", Name: "合成甲", Score: 9}
				s.Contacts["person:synth-d08-b"] = &entry.Contact{Person: "person:synth-d08-b", Name: "合成乙", Score: 9}
			},
			obs: []map[string]any{gObs(map[string]any{
				"text": "录音中最终说法为合成乙", "kind": "state", "chg": true,
				"evidence": gEv(1, "是合成乙"),
			})},
			marker: "录音中最终说法为合成乙", wantKind: entry.KindState, wantChg: true,
			check: func(t *testing.T, c *Curator, _ *store.Run, u *Unit) {
				req, _ := c.digestRequest(c.builder(u.Day, nil), u,
					triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}, nil, goldenV2Known())
				if !strings.Contains(req.User, `"recording_lexicon"`) || !strings.Contains(req.User, "合成乙") {
					t.Fatalf("D08: recording request should carry lexicon with 合成乙: %s", req.User)
				}
			},
		},

		// ===== Category E: backward compatibility and tolerance (6) ============
		{
			id: "G-E01", group: "E", title: "legacy answer without any v2 field ingests with zero new fields",
			unit: gChatUnit("synth-e01", "dm", gL(1, "我习惯先洗菜再切菜下锅")),
			obs: []map[string]any{gObs(map[string]any{
				"text":     "旧版应答中的用户厨房习惯",
				"evidence": gEv(1, "先洗菜再切菜下锅"),
			})},
			marker: "旧版应答中的用户厨房习惯",
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				e := entryWith(c, "旧版应答中的用户厨房习惯")
				if e == nil {
					t.Fatal("E01: legacy entry missing")
				}
				if e.Kind != "" || e.Vt != nil || e.Qual != "" {
					t.Fatalf("E01: legacy entry must carry no v2 envelope: kind=%q vt=%+v qual=%q", e.Kind, e.Vt, e.Qual)
				}
				for i, ev := range e.Evidence {
					if ev.Chg || ev.Unc {
						t.Fatalf("E01: legacy evidence[%d] must have chg/unc false", i)
					}
				}
			},
		},
		{
			id: "G-E02", group: "E", title: "invalid kind enum degrades to empty without dropping the entry",
			unit: gChatUnit("synth-e02", "dm", gL(1, "合成 E02 的一句普通陈述")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "非法 kind 降级条目", "kind": "career_legend",
				"evidence": gEv(1, "合成 E02 的一句普通陈述"),
			})},
			marker: "非法 kind 降级条目",
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				e := entryWith(c, "非法 kind 降级条目")
				if e == nil || e.Kind != "" {
					t.Fatalf("E02: entry kept with normalized empty kind, got %+v", e)
				}
			},
		},
		{
			id: "G-E03", group: "E", title: "invalid ctx defaults to real and is not filtered",
			unit: gChatUnit("synth-e03", "dm", gL(1, "合成 E03 的一句普通陈述")),
			obs: []map[string]any{gObs(map[string]any{
				"text": "非法 ctx 默认真实条目", "ctx": "maybe",
				"evidence": gEv(1, "合成 E03 的一句普通陈述"),
			})},
			marker: "非法 ctx 默认真实条目",
			check: func(t *testing.T, c *Curator, run *store.Run, _ *Unit) {
				if entryWith(c, "非法 ctx 默认真实条目") == nil {
					t.Fatal("E03: invalid ctx must fail open to real")
				}
				if run.Counts["obs_filtered_ctx"] != 0 {
					t.Fatalf("E03: invalid ctx must not be filtered: %v", run.Counts)
				}
				for _, r := range c.St.S.Rejections {
					if r.Code == obsNonRealContext {
						t.Fatal("E03: invalid ctx must not log NON_REAL_CONTEXT")
					}
				}
			},
		},
		{
			id: "G-E04", group: "E", title: "invalid vt.p/vt.b normalize; precision inferred from valid bound",
			unit: gChatUnit("synth-e04", "dm", gL(1, "2026 年 3 月的合成口径陈述")),
			obs: []map[string]any{gObs(map[string]any{
				"text":     "非法精度口径降级条目",
				"vt":       map[string]any{"f": "2026-03", "p": "century", "b": "guess"},
				"evidence": gEv(1, "2026 年 3 月的合成口径陈述"),
			})},
			marker: "非法精度口径降级条目",
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				e := entryWith(c, "非法精度口径降级条目")
				if e == nil || e.Vt == nil {
					t.Fatalf("E04: entry with normalized vt expected, got %+v", e)
				}
				if e.Vt.F != "2026-03" || e.Vt.P != entry.VTPrecMonth || e.Vt.B != "" {
					t.Fatalf("E04: vt normalized wrong: %+v", e.Vt)
				}
			},
		},
		{
			id: "G-E05", group: "E", title: "malformed date bounds and enums drop the whole vt block safely",
			unit: gChatUnit("synth-e05", "dm", gL(1, "合成 E05 的一句普通陈述")),
			obs: []map[string]any{gObs(map[string]any{
				"text":     "畸形时间块降级条目",
				"vt":       map[string]any{"f": "not-a-date", "t": "2026-99", "p": "weird", "b": "nope"},
				"evidence": gEv(1, "合成 E05 的一句普通陈述"),
			})},
			marker: "畸形时间块降级条目",
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				e := entryWith(c, "畸形时间块降级条目")
				if e == nil {
					t.Fatal("E05: entry must still be kept")
				}
				if e.Vt != nil {
					t.Fatalf("E05: all-invalid vt must normalize to nil, got %+v", e.Vt)
				}
			},
		},
		{
			id: "G-E06", group: "E", title: "schema accepts full v2 and legacy answers; rejects bad enums while parser tolerates",
			unit:         gChatUnit("synth-e06", "dm", gL(1, "合成 E06")),
			strictSchema: false,
			check: func(t *testing.T, c *Curator, _ *store.Run, _ *Unit) {
				full := gAnswer(gObs(map[string]any{
					"text": "schema 全字段条目", "kind": "state",
					"vt":   map[string]any{"f": "2026-01", "t": "2026-12", "p": "month", "b": "stated"},
					"qual": "合成口径", "ctx": "real", "chg": true, "unc": false,
					"evidence": gEv(1, "合成引文锚点"),
				}))
				if errs := verify.Conforms(prompts.DailySchema, full, 10); len(errs) != 0 {
					t.Fatalf("E06: full v2 answer must conform: %v", errs)
				}
				legacy := gAnswer(gObs(map[string]any{"text": "schema 旧版条目"}))
				if errs := verify.Conforms(prompts.DailySchema, legacy, 10); len(errs) != 0 {
					t.Fatalf("E06: legacy answer must conform: %v", errs)
				}
				badEnum := gAnswer(gObs(map[string]any{
					"text": "schema 非法枚举条目", "kind": "bogus-enum", "ctx": "dream",
				}))
				if errs := verify.Conforms(prompts.DailySchema, badEnum, 10); len(errs) == 0 {
					t.Fatal("E06: schema must flag invalid kind/ctx enums")
				}
				// The tolerant parser still accepts the text and degrades the bad values.
				norms := parseExtractV2Observations(badEnum, 1)
				if len(norms) != 1 || norms[0].Kind != "" || norms[0].NonReal || norms[0].Ctx != "" {
					t.Fatalf("E06: tolerant parse of bad enums wrong: %+v", norms)
				}
				// A type-mismatched flag must not sink the batch either.
				mixed := `{"observations":[{"facet":"persona","text":"x","chg":"yes","unc":1,"kind":42}]}`
				n2 := parseExtractV2Observations(mixed, 1)
				if len(n2) != 1 {
					t.Fatalf("E06: type-mismatch parse returned %d norms", len(n2))
				}
			},
		},
	}
}

// TestExtractV2Golden40 runs all 40 synthetic golden units through the real
// offline ingest path and asserts the category coverage counts.
func TestExtractV2Golden40(t *testing.T) {
	cases := goldenCases()
	if len(cases) != 40 {
		t.Fatalf("golden unit count = %d, want exactly 40", len(cases))
	}
	wantGroups := map[string]int{"A": 8, "B": 10, "C": 8, "D": 8, "E": 6}
	gotGroups := map[string]int{}
	seenIDs := map[string]bool{}
	for _, tc := range cases {
		gotGroups[tc.group]++
		if seenIDs[tc.id] {
			t.Fatalf("duplicate golden id %s", tc.id)
		}
		seenIDs[tc.id] = true
		t.Run(tc.id+"_"+tc.title, func(t *testing.T) {
			c, _ := newCurator(t, nil, "review")
			if tc.setup != nil {
				tc.setup(c.St.S)
			}
			u, d := buildGoldenUnit(tc.unit)
			k := goldenV2Known()
			raw := tc.raw
			if raw == "" {
				raw = gAnswer(tc.obs...)
			}
			if tc.strictSchema {
				if errs := verify.Conforms(prompts.DailySchema, raw, 10); len(errs) > 0 {
					t.Fatalf("%s: golden answer fails schema conformance: %v\nraw=%s", tc.id, errs, raw)
				}
			}
			run := &store.Run{ID: "golden-" + tc.id, Counts: map[string]int{}}
			done := &store.Done{Key: "golden-key-" + tc.id, Step: "daily", Prompt: schema.DailyPrompt, Day: u.Day}
			c.ingest(c.builder(u.Day, nil), u, d, []string{"合成Owner"}, k, raw, done, run, nil)

			if tc.check != nil {
				tc.check(t, c, run, u)
			}
			if tc.marker != "" {
				e := entryWith(c, tc.marker)
				if e == nil {
					t.Fatalf("%s: expected marker entry %q; rejections=%+v", tc.id, tc.marker, c.St.S.Rejections)
				}
				if tc.wantKind != "" && e.Kind != tc.wantKind {
					t.Errorf("%s: kind=%q want %q", tc.id, e.Kind, tc.wantKind)
				}
				if tc.wantVT != nil && !reflect.DeepEqual(e.Vt, tc.wantVT) {
					t.Errorf("%s: vt=%+v want %+v", tc.id, e.Vt, tc.wantVT)
				}
				if tc.wantQual != "" && e.Qual != tc.wantQual {
					t.Errorf("%s: qual=%q want %q", tc.id, e.Qual, tc.wantQual)
				}
				if tc.wantChg || tc.wantUnc {
					if len(e.Evidence) == 0 {
						t.Fatalf("%s: marker entry has no evidence rows", tc.id)
					}
					for i, ev := range e.Evidence {
						if ev.Chg != tc.wantChg {
							t.Errorf("%s: evidence[%d].Chg=%v want %v", tc.id, i, ev.Chg, tc.wantChg)
						}
						if ev.Unc != tc.wantUnc {
							t.Errorf("%s: evidence[%d].Unc=%v want %v", tc.id, i, ev.Unc, tc.wantUnc)
						}
					}
				}
				if tc.wantEvRows > 0 && len(e.Evidence) != tc.wantEvRows {
					t.Errorf("%s: evidence rows=%d want %d", tc.id, len(e.Evidence), tc.wantEvRows)
				}
			}
			if tc.noMarker != "" && entryWith(c, tc.noMarker) != nil {
				t.Errorf("%s: entry %q must not exist", tc.id, tc.noMarker)
			}
			if tc.rejectCode != "" {
				found := false
				for _, r := range c.St.S.Rejections {
					if r.Code == tc.rejectCode {
						found = true
					}
				}
				if !found {
					t.Errorf("%s: expected rejection code %q; rejections=%+v", tc.id, tc.rejectCode, c.St.S.Rejections)
				}
			}
			if tc.filterCount > 0 && run.Counts["obs_filtered_ctx"] != tc.filterCount {
				t.Errorf("%s: obs_filtered_ctx=%d want %d counts=%v", tc.id, run.Counts["obs_filtered_ctx"], tc.filterCount, run.Counts)
			}
		})
	}
	for g, n := range wantGroups {
		if gotGroups[g] != n {
			t.Errorf("category %s has %d golden units, want %d", g, gotGroups[g], n)
		}
	}
}

// TestExtractV2ParseToleranceDirectly pins the pure normalization contract for
// hand-written edge payloads (the table covers the ingest path).
func TestExtractV2ParseToleranceDirectly(t *testing.T) {
	raw := `{"observations":[
		{"kind":"state","vt":{"f":"2026","t":"2027-01","p":"year","b":"stated"},"qual":"q","ctx":"real","chg":true,"unc":false},
		{"kind":"nope","vt":{"f":"bad","p":"??","b":"??"},"ctx":"dream","chg":"x"}
	]}`
	norms := parseExtractV2Observations(raw, 2)
	if len(norms) != 2 {
		t.Fatalf("norms len=%d", len(norms))
	}
	if norms[0].Kind != entry.KindState || norms[0].Vt == nil || norms[0].Vt.F != "2026" || norms[0].Vt.T != "2027-01" ||
		norms[0].Vt.P != entry.VTPrecYear || norms[0].Vt.B != entry.VTBasisStated || !norms[0].Chg || norms[0].NonReal {
		t.Fatalf("norm0 wrong: %+v", norms[0])
	}
	if norms[1].Kind != "" || norms[1].Vt != nil || norms[1].Ctx != "" || norms[1].NonReal || norms[1].Chg {
		t.Fatalf("norm1 should degrade to zero/safe: %+v", norms[1])
	}
	// Legacy/empty answer: all-zero norms, no panic.
	if z := parseExtractV2Observations(`{"observations":[{"facet":"persona","text":"old"}]}`, 1); z[0].Kind != "" || z[0].NonReal {
		t.Fatalf("legacy norm must be zero: %+v", z[0])
	}
	if z := parseExtractV2Observations(`not json`, 3); len(z) != 3 {
		t.Fatalf("unparseable text must return n zero norms, got %d", len(z))
	}
}

// TestExtractV2EnvelopePropagatesOnUpdate covers the "updated Entry" half of
// envelope passthrough: a legacy sighting creates the entry without envelope
// fields; a later sighting of the same EntryID carrying kind/vt/qual back-fills
// them conservatively (first-writer-wins). A conflicting later envelope is not
// overwritten here: supersession and fuse decisions belong to settle_v2.
func TestExtractV2EnvelopePropagatesOnUpdate(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	u, d := buildGoldenUnit(gChatUnit("synth-update-01", "dm", gL(1, "我在合成市的团队做合成网关")))
	k := goldenV2Known()
	marker := "用户在合成市团队负责合成网关"
	ingestAnswer := func(key, raw string) {
		t.Helper()
		run := &store.Run{ID: key + "-run", Counts: map[string]int{}}
		done := &store.Done{Key: key, Step: "daily", Prompt: schema.DailyPrompt, Day: u.Day}
		c.ingest(c.builder(u.Day, nil), u, d, []string{"合成Owner"}, k, raw, done, run, nil)
	}

	legacy := gAnswer(gObs(map[string]any{
		"text":     marker,
		"evidence": gEv(1, "我在合成市的团队做合成网关"),
	}))
	ingestAnswer("golden-update-key-1", legacy)
	e := entryWith(c, marker)
	if e == nil {
		t.Fatal("legacy first sighting must create the entry")
	}
	if e.Kind != "" || e.Vt != nil || e.Qual != "" {
		t.Fatalf("legacy entry must have no envelope: kind=%q vt=%+v qual=%q", e.Kind, e.Vt, e.Qual)
	}

	v2 := gAnswer(gObs(map[string]any{
		"text":     marker,
		"kind":     "state",
		"vt":       map[string]any{"f": "2026-12-01", "p": "day", "b": "stated"},
		"qual":     "合成口径",
		"evidence": gEv(1, "我在合成市的团队做合成网关"),
	}))
	ingestAnswer("golden-update-key-2", v2)
	e2 := entryWith(c, marker)
	if e2 == nil {
		t.Fatal("entry must still exist after the second sighting")
	}
	if e2.Kind != entry.KindState {
		t.Errorf("update: kind=%q want state", e2.Kind)
	}
	wantVT := &entry.ValidTime{F: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated}
	if !reflect.DeepEqual(e2.Vt, wantVT) {
		t.Errorf("update: vt=%+v want %+v", e2.Vt, wantVT)
	}
	if e2.Qual != "合成口径" {
		t.Errorf("update: qual=%q want 合成口径", e2.Qual)
	}
	if len(e2.Evidence) != 1 {
		t.Errorf("evidence rows=%d want 1 (same coordinate dedup)", len(e2.Evidence))
	}

	// A third sighting carrying a different envelope must not overwrite the
	// first one (conflict resolution is handled by settlement).
	v3 := gAnswer(gObs(map[string]any{
		"text":     marker,
		"kind":     "trait",
		"qual":     "另一个口径",
		"evidence": gEv(1, "我在合成市的团队做合成网关"),
	}))
	ingestAnswer("golden-update-key-3", v3)
	e3 := entryWith(c, marker)
	if e3.Kind != entry.KindState || e3.Qual != "合成口径" {
		t.Fatalf("existing envelope must not be overwritten by a later sighting: kind=%q qual=%q", e3.Kind, e3.Qual)
	}
}
