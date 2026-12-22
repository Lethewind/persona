package sources

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// kb is a knowledge base with only what a test puts in it (recordings).
type kb struct {
	entries []wire.KBEntry
	meta    map[string]map[string]any
}

func (k *kb) List(context.Context, string) ([]wire.KBEntry, error) { return nil, nil }
func (k *kb) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	m, ok := k.meta[id]
	if !ok {
		return wire.KBDetail{}, kbsrc.ErrNotFound
	}
	raw, _ := json.Marshal(m)
	return wire.KBDetail{Kind: kind, ID: id, Meta: raw, Summary: "a recording summary"}, nil
}
func (k *kb) Day(context.Context, string, string) (wire.KBDayResult, error) {
	return wire.KBDayResult{}, kbsrc.ErrNotFound
}
func (k *kb) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return append([]wire.KBEntry(nil), k.entries...), nil
}
func (k *kb) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}
func (k *kb) Owner(context.Context) (wire.KBOwner, error) { return wire.KBOwner{}, nil }

var day3 = time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)

func at(d, h int) time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, time.UTC) }

// hub is a hub with placeholder sessions, cards, to-dos, "about me" and memory, recording the items queries.
type hub struct {
	hubapi.None
	queries     []hubapi.ItemsQuery
	items       []hubapi.Item
	sessions    []hubapi.Session
	memoryFiles []hubapi.MemoryFile
}

func (h *hub) Sessions(context.Context, time.Time) ([]hubapi.Session, error) {
	if h.sessions != nil {
		return h.sessions, nil
	}
	return []hubapi.Session{
		{Machine: "m1", ID: "s1", Title: "project-x", Started: at(3, 8), Updated: at(4, 12)},
		{Machine: "m1", ID: "s-health", Title: "health", Started: at(3, 8), Updated: at(4, 12), Assistant: true, Health: true},
		{Machine: "m1", ID: "s-main", Title: "main", Started: at(3, 8), Updated: at(4, 12), Assistant: true},
	}, nil
}

func (h *hub) Items(_ context.Context, machine, session string, q hubapi.ItemsQuery) ([]hubapi.Item, error) {
	h.queries = append(h.queries, q)
	var out []hubapi.Item
	for _, it := range h.items {
		if q.Through > 0 {
			if it.Seq >= q.From && it.Seq <= q.Through {
				out = append(out, it)
			}
		} else if it.Seq > q.After {
			out = append(out, it)
		}
	}
	if q.Fold && q.Through == 0 {
		out = hubapi.FoldWork(out, false)
	}
	return out, nil
}

func (h *hub) Interactions(_ context.Context, q hubapi.InteractionsQuery) ([]hubapi.Interaction, error) {
	all := []hubapi.Interaction{
		{ID: "c1", Machine: "m1", Session: "s1", At: at(3, 10), Question: "which port?", Options: []string{"8080", "9090"}, Answers: []string{"9090"}, AnsweredBy: "user"},
		{ID: "c2", Machine: "m1", Session: "s-main", At: at(3, 11), Question: "send it?", Answers: []string{"yes"}, AnsweredBy: "user"},
		{ID: "c3", Machine: "m1", Session: "s1", At: at(3, 12), Question: "a private one", Private: true},
	}
	var out []hubapi.Interaction
	for _, c := range all {
		if !c.At.Before(q.Since) && (q.Before.IsZero() || c.At.Before(q.Before)) {
			out = append(out, c)
		}
	}
	return out, &hubapi.WaitingHub{Change: "H3"}
}

func (h *hub) Todos(context.Context, time.Time) ([]hubapi.Todo, error) {
	return []hubapi.Todo{{ID: "t1", Title: "ship project-x", Created: at(3, 9), Updated: at(3, 18), Closed: at(3, 18), Done: true, Outcome: "done", Reason: "merged"}}, nil
}

func (h *hub) TodoDecisions(context.Context, string) ([]hubapi.Decision, error) {
	return []hubapi.Decision{hubapi.NewDecision(at(3, 12), "card", "which branch?", "main", "small", false)}, nil
}

func (h *hub) AboutMe(context.Context) (string, error) {
	return "I work on project-x.\nPlot B gets the afternoon sun.", nil
}

func (h *hub) Memories(context.Context, bool) ([]hubapi.MemoryFile, error) {
	if h.memoryFiles != nil {
		return h.memoryFiles, nil
	}
	return []hubapi.MemoryFile{
		{Name: "port.md", Description: "port of machine-a", Type: "reference", Created: at(3, 7), Modified: at(3, 7), Content: "machine-a uses 9090"},
		{Name: "later.md", Description: "later", Created: at(5, 7), Modified: at(5, 7), Content: "not yet"},
	}, nil
}

func sessionItems() []hubapi.Item {
	return []hubapi.Item{
		{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser, Text: "build project-x"},
		{Seq: 2, At: at(3, 9), Kind: hubapi.KindToolUse, Tool: "Bash", Text: `{"command":"make"}`, Call: "a"},
		{Seq: 3, At: at(3, 9), Kind: hubapi.KindToolResult, Tool: "Bash", Text: "error", Err: true, Call: "a"},
		{Seq: 4, At: at(3, 9), Kind: hubapi.KindToolUse, Tool: "Edit", Text: `{"file_path":"/r/project-x/a.go"}`, Call: "b"},
		{Seq: 5, At: at(3, 9), Kind: hubapi.KindToolResult, Tool: "Edit", Text: "ok", Call: "b"},
		{Seq: 6, At: at(3, 10), Kind: hubapi.KindAgent, Text: "fixed"},
		{Seq: 7, At: at(4, 9), Kind: hubapi.KindUser, Text: "now deploy"},
		{Seq: 8, At: at(4, 9), Kind: hubapi.KindToolUse, Tool: "Bash", Text: `{"command":"deploy"}`, Call: "c"},
		{Seq: 9, At: at(4, 9), Kind: hubapi.KindToolResult, Tool: "Bash", Text: "ok", Call: "c"},
	}
}

func dayLines(t *testing.T, s *Source, chat, day string) []string {
	t.Helper()
	r, err := s.Day(context.Background(), chat, day)
	if errors.Is(err, kbsrc.ErrNotFound) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range r.Messages {
		out = append(out, m.Text)
	}
	return out
}

func refs(es []wire.KBEntry) map[string]bool {
	out := map[string]bool{}
	for _, e := range es {
		out[e.Kind+"/"+e.ID] = true
	}
	return out
}

// Every source missing: the day runs, nothing fails, the card says why.
func TestMissingSourcesAreEmpty(t *testing.T) {
	s := With(&kb{}, hubapi.None{}, time.UTC)
	st := &store.State{}
	s.Begin(st, "2026-11-03")
	es, err := s.Recent(context.Background(), day3, time.Time{})
	if err != nil || len(es) != 0 {
		t.Fatalf("recent: %v %v", es, err)
	}
	if _, err := s.Day(context.Background(), "asks/2026-11-03", "2026-11-03"); !errors.Is(err, kbsrc.ErrNotFound) {
		t.Errorf("a missing source's day: %v", err)
	}
	s.End(st, "2026-11-03", 0)
	want := map[string]string{"S3/agents": "no_scope", "S2/asks": "no_scope", "S5/todos": "no_scope", "S7/about": "no_scope", "S6/memory": "waiting_hub"}
	for k, missing := range want {
		got := st.Sources[k]
		if got == nil || got.Available || got.Missing != missing {
			t.Errorf("%s: %+v, want missing %s", k, got, missing)
		}
	}
	if st.Sources["S6/memory"].Waiting != "H2" {
		t.Errorf("memory waits for H2: %+v", st.Sources["S6/memory"])
	}
	if len(st.ActiveDays) != 0 {
		t.Errorf("no data, no active day: %v", st.ActiveDays)
	}
	// Offline without copies: not connected.
	s = With(&kb{}, &hubapi.Offline{}, time.UTC)
	st = &store.State{}
	s.Begin(st, "2026-11-03")
	if _, err := s.Recent(context.Background(), day3, time.Time{}); err != nil {
		t.Fatal(err)
	}
	s.End(st, "2026-11-03", 0)
	for _, k := range []string{"S3/agents", "S2/asks", "S5/todos", "S7/about", "S6/memory"} {
		if st.Sources[k] == nil || st.Sources[k].Missing != "not_connected" {
			t.Errorf("%s offline without a copy: %+v", k, st.Sources[k])
		}
	}
}

// Daily reading asks only the folded page, and the next day only what came after the last seq read.
func TestAgentsReadFoldedIncrementally(t *testing.T) {
	h := &hub{items: sessionItems()}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	ctx := context.Background()

	s.Begin(st, "2026-11-03")
	es, _ := s.Recent(ctx, day3, time.Time{})
	got := refs(es)
	if !got["agents/m1/s1"] || got["agents/m1/s-health"] || got["agents/m1/s-main"] {
		t.Fatalf("listed: %v", got)
	}
	lines := dayLines(t, s, "agents/m1/s1", "2026-11-03")
	text := strings.Join(lines, "\n")
	for _, want := range []string{"我: build project-x", "工作: 2 次工具调用，报错数未知", "Agent: fixed", "卡片: 问「which port?」", "我: 选了：9090", "改了 project-x/a.go", "[seq 2-5]"} {
		if !strings.Contains(text, want) {
			t.Errorf("day 3 lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "deploy") || strings.Contains(text, "error") || strings.Contains(text, "private") {
		t.Errorf("day 3 has another day's items, a tool result or a private card:\n%s", text)
	}
	s.End(st, "2026-11-03", 1)
	if st.Cursors["S3/m1/s1"] != "6|2026-11-03" {
		t.Errorf("cursor: %v", st.Cursors)
	}

	s.Begin(st, "2026-11-04")
	_, _ = s.Recent(ctx, at(4, 0), time.Time{})
	lines = dayLines(t, s, "agents/m1/s1", "2026-11-04")
	if len(lines) != 2 || !strings.Contains(lines[0], "now deploy") {
		t.Errorf("day 4: %v", lines)
	}
	s.End(st, "2026-11-04", 1)
	if len(h.queries) != 2 {
		t.Fatalf("one folded page per pass: %+v", h.queries)
	}
	for i, q := range h.queries {
		if !q.Fold || q.Through != 0 || q.From != 0 {
			t.Errorf("query %d is not a folded page: %+v", i, q)
		}
	}
	if h.queries[0].After != 0 || h.queries[1].After != 6 {
		t.Errorf("after_seq: %d then %d, want 0 then 6", h.queries[0].After, h.queries[1].After)
	}
	if st.Sources["S3/agents"].Units != 2 || st.Sources["S3/agents"].Bytes == 0 {
		t.Errorf("S3 volumes: %+v", st.Sources["S3/agents"])
	}
	if a := st.Sources["S3/agents"]; !a.Available || a.Waiting != "H3" {
		t.Errorf("folds without error counts: S3 waits for hub fold metadata: %+v", a)
	}
	if strings.Join(st.ActiveDays, ",") != "2026-11-03,2026-11-04" {
		t.Errorf("active days: %v", st.ActiveDays)
	}
	// A rerun of a day already read reads its folded page from the start again, still folded.
	s.Begin(st, "2026-11-03")
	_, _ = s.Recent(ctx, day3, time.Time{})
	if lines := dayLines(t, s, "agents/m1/s1", "2026-11-03"); len(lines) == 0 {
		t.Error("a rerun day reads nothing")
	}
	if q := h.queries[len(h.queries)-1]; !q.Fold || q.After != 0 {
		t.Errorf("rerun query: %+v", q)
	}
}

func TestAgentsTrailingFoldCursorIncludesThrough(t *testing.T) {
	h := &hub{items: []hubapi.Item{
		{Seq: 1, At: at(3, 8), Kind: hubapi.KindUser, Text: "start"},
		{Seq: 2, At: at(3, 9), Kind: hubapi.KindToolUse, Tool: "Bash", Text: "first", Call: "a"},
		{Seq: 3, At: at(3, 10), Kind: hubapi.KindToolResult, Tool: "Bash", Text: "ok", Call: "a"},
	}}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	ctx := context.Background()
	s.Begin(st, "2026-11-03")
	if _, err := s.Recent(ctx, day3, time.Time{}); err != nil {
		t.Fatal(err)
	}
	_ = dayLines(t, s, "agents/m1/s1", "2026-11-03")
	s.End(st, "2026-11-03", 1)
	if got := st.Cursors["S3/m1/s1"]; got != "3|2026-11-03" {
		t.Errorf("a trailing fold left the cursor before its through sequence: %q", got)
	}

	h.items = append(h.items,
		hubapi.Item{Seq: 4, At: at(4, 8), Kind: hubapi.KindToolUse, Tool: "Bash", Text: "second", Call: "b"},
		hubapi.Item{Seq: 5, At: at(4, 9), Kind: hubapi.KindToolResult, Tool: "Bash", Text: "ok", Call: "b"},
		hubapi.Item{Seq: 6, At: at(4, 10), Kind: hubapi.KindAgent, Text: "done"},
	)
	s.Begin(st, "2026-11-04")
	if _, err := s.Recent(ctx, at(4, 0), time.Time{}); err != nil {
		t.Fatal(err)
	}
	text := strings.Join(dayLines(t, s, "agents/m1/s1", "2026-11-04"), "\n")
	if len(h.queries) != 2 || h.queries[1].After != 3 {
		t.Errorf("next query starts after the trailing fold: %+v", h.queries)
	}
	if !strings.Contains(text, "工作: 1 次工具调用") || !strings.Contains(text, "[seq 4-5]") || !strings.Contains(text, "Agent: done") {
		t.Errorf("the next day's tool work was folded into the previous day and lost:\n%s", text)
	}
	s.End(st, "2026-11-04", 1)
	if got := st.Cursors["S3/m1/s1"]; got != "6|2026-11-04" {
		t.Errorf("cursor after the next day: %q", got)
	}
}

// A session Persona started: with K20 on (the default, 0.2.0-beta.37) every user-role line is Persona's (task
// prompt, the supervisor's or the assistant's later messages); with K20 off only its first message is.
func TestByPersonaSessionSpeaker(t *testing.T) {
	for _, k20 := range []string{"on", "off"} {
		h := &hub{
			sessions: []hubapi.Session{{Machine: "m1", ID: "s-persona", Started: at(3, 8), Updated: at(4, 9), ByPersona: true}},
			items: []hubapi.Item{
				{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser, Text: "delegated task"},
				{Seq: 2, At: at(3, 10), Kind: hubapi.KindUser, Text: "my own follow-up"},
				{Seq: 3, At: at(4, 9), Kind: hubapi.KindUser, Text: "next day's user message"},
			},
		}
		s := With(&kb{}, h, time.UTC)
		st := &store.State{Switches: map[string]entry.SwitchSetting{entry.K20PersonaSession: {Value: k20, By: "user"}}}
		later := SpeakerUser
		if k20 == "on" {
			later = SpeakerPersona
		}
		ctx := context.Background()
		s.Begin(st, "2026-11-03")
		if _, err := s.Recent(ctx, day3, time.Time{}); err != nil {
			t.Fatal(err)
		}
		lines := dayLines(t, s, "agents/m1/s-persona", "2026-11-03")
		if len(lines) != 2 {
			t.Fatalf("K20 %s: day 3 lines: %v", k20, lines)
		}
		if !strings.Contains(lines[0], SpeakerPersona+": delegated task") {
			t.Errorf("K20 %s: the first message is not Persona's: %v", k20, lines[0])
		}
		if !strings.Contains(lines[1], later+": my own follow-up") {
			t.Errorf("K20 %s: follow-up speaker: %v", k20, lines[1])
		}
		s.End(st, "2026-11-03", 1)

		s.Begin(st, "2026-11-04")
		if _, err := s.Recent(ctx, at(4, 0), time.Time{}); err != nil {
			t.Fatal(err)
		}
		lines = dayLines(t, s, "agents/m1/s-persona", "2026-11-04")
		if len(lines) != 1 || !strings.Contains(lines[0], later+": next day's user message") {
			t.Errorf("K20 %s: an incremental page's user message speaker: %v", k20, lines)
		}
	}
}

// A session the user started: a test prompt, a relay marked as such and a pasted block are not the user's words;
// what the user typed beside a paste is.
func TestUserSessionNotTheUsersWords(t *testing.T) {
	h := &hub{
		sessions: []hubapi.Session{{Machine: "m1", ID: "s-own", Started: at(3, 8), Updated: at(3, 12)}},
		items: []hubapi.Item{
			{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser, Text: "部署验证：请只回复 OK，不要调用任何工具。"},
			{Seq: 2, At: at(3, 10), Kind: hubapi.KindUser, Text: "（占位主管经主对话转）把占位服务升级到最新"},
			{Seq: 3, At: at(3, 11), Kind: hubapi.KindUser, Text: "<pasted_content id=\"p1\">用粗盐腌，直接晒，不进冷库。</pasted_content id=\"p1\">"},
			{Seq: 4, At: at(3, 11), Kind: hubapi.KindUser, Text: "照这个做 <pasted_content id=\"p2\">占位材料</pasted_content id=\"p2\">"},
		},
	}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	s.Begin(st, "2026-11-03")
	if _, err := s.Recent(context.Background(), day3, time.Time{}); err != nil {
		t.Fatal(err)
	}
	lines := dayLines(t, s, "agents/m1/s-own", "2026-11-03")
	if len(lines) != 4 {
		t.Fatalf("lines: %v", lines)
	}
	for i, want := range []string{SpeakerTest + ": 部署验证", SpeakerPersona + ": （占位主管经主对话转）", SpeakerPaste + ": ", SpeakerUser + ": 照这个做 [粘贴材料"} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d: %q, want %q", i, lines[i], want)
		}
	}
	if strings.Contains(lines[3], "占位材料") {
		t.Errorf("pasted material kept as the user's words: %q", lines[3])
	}
}

// A segment of seqs gives back its tool calls and results, unfolded, paired, and counted under S4.
func TestSegment(t *testing.T) {
	h := &hub{items: sessionItems()}
	s := With(&kb{}, h, time.UTC)
	items, err := s.Segment(context.Background(), "agents/m1/s1", 2, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 4 || items[0].Seq != 2 || items[3].Seq != 5 {
		t.Fatalf("segment: %+v", items)
	}
	q := h.queries[len(h.queries)-1]
	if q.Fold || q.From != 2 || q.Through != 5 {
		t.Errorf("segment query: %+v", q)
	}
	calls := Calls(items)
	if len(calls) != 2 || calls[0].Tool != "Bash" || !calls[0].Err || calls[0].Result != "error" || calls[1].Result != "ok" {
		t.Errorf("calls: %+v", calls)
	}
	if st := s.Status()["S4/segments"]; st.Units != 1 || st.Bytes == 0 {
		t.Errorf("S4 ledger: %+v", st)
	}
}

// Cards: a private card is never read; the assistant's card goes to asks/<day>; a range without hub paging is noted.
func TestAsksAndPrivacy(t *testing.T) {
	h := &hub{items: sessionItems()}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	s.Begin(st, "2026-11-03")
	es, _ := s.Recent(context.Background(), day3, time.Time{})
	if !refs(es)["asks/2026-11-03"] {
		t.Fatalf("no asks unit: %v", refs(es))
	}
	lines := dayLines(t, s, "asks/2026-11-03", "2026-11-03")
	text := strings.Join(lines, "\n")
	if !strings.Contains(text, "send it?") || strings.Contains(text, "which port?") || strings.Contains(text, "private") {
		t.Errorf("asks day:\n%s", text)
	}
	s.End(st, "2026-11-03", 1)
	if a := st.Sources["S2/asks"]; a == nil || !a.Available || a.Waiting != "H3" {
		t.Errorf("S2: %+v", a)
	}
}

// To-dos, "about me" and memory: read on their day, the catalogs once until they change.
func TestTodosAboutMemory(t *testing.T) {
	h := &hub{}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	ctx := context.Background()
	s.Begin(st, "2026-11-03")
	es, _ := s.Recent(ctx, day3, time.Time{})
	got := refs(es)
	if !got["todos/t1"] || !got["about/me"] || !got["memory/port.md"] || got["memory/later.md"] {
		t.Fatalf("listed: %v", got)
	}
	todo := strings.Join(dayLines(t, s, "todos/t1", "2026-11-03"), "\n")
	for _, want := range []string{"待办: 新建「ship project-x」", "决定（card）: which branch? → main（small）", "结局: 完成「ship project-x」：merged"} {
		if !strings.Contains(todo, want) {
			t.Errorf("todo lacks %q:\n%s", want, todo)
		}
	}
	about := dayLines(t, s, "about/me", "2026-11-03")
	if len(about) != 2 || !strings.HasPrefix(about[0], "00:00 我: ") {
		t.Errorf("about: %v", about)
	}
	mem := dayLines(t, s, "memory/port.md", "2026-11-03")
	if len(mem) != 2 || !strings.Contains(mem[0], "07:00 助手记忆: port of machine-a（reference）") {
		t.Errorf("memory: %v", mem)
	}
	d, _ := s.Get(ctx, KindAbout, "me")
	m := kbsrc.DecodeMeta(d)
	if m.Code != entry.SrcAbout || m.Origin != string(entry.SelfReport) {
		t.Errorf("about meta: %+v", m)
	}
	d, _ = s.Get(ctx, KindMemory, "port.md")
	if m := kbsrc.DecodeMeta(d); m.Code != entry.SrcMemory || m.Origin != string(entry.OriginAssistantNote) {
		t.Errorf("memory meta: %+v", m)
	}
	d, _ = s.Get(ctx, KindAgents, "m1/s1")
	if m := kbsrc.DecodeMeta(d); m.Code != entry.SrcAgent || m.Origin != string(entry.Behavior) {
		t.Errorf("agents meta: %+v", m)
	}
	s.End(st, "2026-11-03", 3)
	s.Begin(st, "2026-11-04")
	es, _ = s.Recent(ctx, at(4, 0), time.Time{})
	got = refs(es)
	if got["about/me"] || got["memory/port.md"] {
		t.Errorf("unchanged catalogs listed again: %v", got)
	}
}

func TestTruncatedMemoryIsSkippedUntilComplete(t *testing.T) {
	h := &hub{memoryFiles: []hubapi.MemoryFile{
		{Name: "cut.md", Created: at(3, 7), Modified: at(3, 7), Content: "approved prefix", Truncated: true},
		{Name: "omitted.md", Description: "metadata only", Created: at(3, 7), Modified: at(3, 7), Truncated: true},
		{Name: "whole.md", Created: at(3, 7), Modified: at(3, 7), Content: "complete body"},
	}}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	ctx := context.Background()
	s.Begin(st, "2026-11-03")
	es, err := s.Recent(ctx, day3, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	got := refs(es)
	if !got["memory/whole.md"] || got["memory/cut.md"] || got["memory/omitted.md"] {
		t.Errorf("mixed complete and truncated memories: %v", got)
	}
	for _, name := range []string{"cut.md", "omitted.md"} {
		if d, err := s.Day(ctx, "memory/"+name, "2026-11-03"); !errors.Is(err, kbsrc.ErrNotFound) {
			t.Errorf("truncated %s returned content: %+v, %v", name, d, err)
		}
	}
	if text := strings.Join(dayLines(t, s, "memory/whole.md", "2026-11-03"), "\n"); !strings.Contains(text, "complete body") {
		t.Errorf("complete memory: %s", text)
	}
	s.End(st, "2026-11-03", 1)
	for _, name := range []string{"cut.md", "omitted.md"} {
		if st.Cursors["S6/"+name] != "" {
			t.Errorf("truncated %s committed a cursor: %v", name, st.Cursors)
		}
	}
	if st.Cursors["S6/whole.md"] == "" {
		t.Errorf("complete memory has no cursor: %v", st.Cursors)
	}

	h.memoryFiles[0].Content = "approved prefix\ncomplete suffix"
	h.memoryFiles[0].Modified = at(4, 7)
	h.memoryFiles[0].Truncated = false
	s.Begin(st, "2026-11-04")
	es, err = s.Recent(ctx, at(4, 0), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	got = refs(es)
	if !got["memory/cut.md"] || got["memory/omitted.md"] || got["memory/whole.md"] {
		t.Errorf("later complete memory: %v", got)
	}
	if text := strings.Join(dayLines(t, s, "memory/cut.md", "2026-11-04"), "\n"); !strings.Contains(text, "complete suffix") {
		t.Errorf("later complete memory lacks its suffix: %s", text)
	}
	s.End(st, "2026-11-04", 1)
	if st.Cursors["S6/cut.md"] == "" || st.Cursors["S6/omitted.md"] != "" {
		t.Errorf("cursors after the complete response: %v", st.Cursors)
	}
}

func TestDirectRecordingGetChecksPrivacy(t *testing.T) {
	k := &kb{meta: map[string]map[string]any{
		"r-private": {"id": "r-private", "private": true},
		"r-public":  {"id": "r-public"},
	}}
	s := With(k, hubapi.None{}, time.UTC)
	d, err := s.Get(context.Background(), "recordings", "r-private")
	if !errors.Is(err, kbsrc.ErrNotFound) {
		t.Fatalf("private recording returned without a preceding Recent: detail=%+v err=%v", d, err)
	}
	d, err = s.Get(context.Background(), "recordings", "r-public")
	if err != nil || d.Summary != "a recording summary" {
		t.Fatalf("public recording: detail=%+v err=%v", d, err)
	}
}

// Recordings: K11 off leaves them all out; a private one is never read.
func TestRecordingsSwitchAndPrivate(t *testing.T) {
	k := &kb{entries: []wire.KBEntry{{Kind: "recordings", ID: "r1", Updated: at(3, 9)}, {Kind: "recordings", ID: "r2", Updated: at(3, 9)}},
		meta: map[string]map[string]any{"r1": {"id": "r1"}, "r2": {"id": "r2", "private": true}}}
	s := With(k, hubapi.None{}, time.UTC)
	st := &store.State{}
	s.Begin(st, "2026-11-03")
	es, _ := s.Recent(context.Background(), day3, time.Time{})
	got := refs(es)
	if !got["recordings/r1"] || got["recordings/r2"] {
		t.Errorf("private recording: %v", got)
	}
	if _, err := s.Get(context.Background(), "recordings", "r2"); !errors.Is(err, kbsrc.ErrNotFound) {
		t.Errorf("a private recording's text was given: %v", err)
	}
	if _, err := s.Get(context.Background(), "recordings", "r1"); err != nil {
		t.Fatal(err)
	}
	s.End(st, "2026-11-03", 1)
	if r := st.Sources["S11/recordings"]; r == nil || r.Units != 1 {
		t.Errorf("S11 ledger: %+v", r)
	}
	st.Switches = map[string]entry.SwitchSetting{entry.K11Recordings: {Value: "off"}}
	s.Begin(st, "2026-11-04")
	es, _ = s.Recent(context.Background(), day3, time.Time{})
	if len(es) != 0 {
		t.Errorf("K11 off: %v", refs(es))
	}
	s.End(st, "2026-11-04", 0)
	if r := st.Sources["S11/recordings"]; r.Missing != "off" {
		t.Errorf("K11 off on the card: %+v", r)
	}
}

// diagHub implements hubapi.ItemsPagedHub for testing per-session ReadErr, Truncated, EmptyReason,
// SessionClass classification, and cross-day fold cache reuse.
type diagHub struct {
	hubapi.None
	sessions  []hubapi.Session
	bySession map[string]hubapi.ItemsPage
	errBySess map[string]error
	calls     map[string]int
}

func (d *diagHub) Sessions(context.Context, time.Time) ([]hubapi.Session, error) {
	return d.sessions, nil
}

func (d *diagHub) Items(ctx context.Context, machine, session string, q hubapi.ItemsQuery) ([]hubapi.Item, error) {
	p, err := d.ItemsPaged(ctx, machine, session, q)
	return p.Items, err
}

func (d *diagHub) ItemsPaged(_ context.Context, machine, session string, q hubapi.ItemsQuery) (hubapi.ItemsPage, error) {
	id := machine + "/" + session
	if d.calls == nil {
		d.calls = map[string]int{}
	}
	d.calls[id]++
	if err := d.errBySess[id]; err != nil {
		return hubapi.ItemsPage{}, err
	}
	return d.bySession[id], nil
}

func TestSeenSessionDiagnosticsAndCrossDayFoldCache(t *testing.T) {
	dh := &diagHub{
		sessions: []hubapi.Session{
			{Machine: "m1", ID: "s-fail", Title: "broken-session", Agent: "claude", Started: at(3, 8), Updated: at(4, 12)},
			{Machine: "m1", ID: "s-trunc", Title: "reflection-chat", Agent: "dsh", Project: "/workspace/notes-hub", Started: at(3, 8), Updated: at(4, 12)},
			{Machine: "m1", ID: "s-empty", Title: "archived-web", Agent: "dsh", Archived: true, Started: at(3, 8), Updated: at(4, 12)},
			{Machine: "m1", ID: "s-disp", Title: "task-worker", Agent: "codex", ByPersona: true, Started: at(3, 8), Updated: at(4, 12)},
		},
		errBySess: map[string]error{
			"m1/s-fail": errors.New("hub 504: timeout"),
		},
		bySession: map[string]hubapi.ItemsPage{
			"m1/s-trunc": {
				Truncated: true,
				Pages:     500,
				Items: []hubapi.Item{
					{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser, Text: "我最近在整理阳台花园的种植记录和换盆时间表，想把每盆情况理清楚。"},
					{Seq: 2, At: at(3, 10), Kind: hubapi.KindAgent, Text: "我们可以按花草种类与盆的大小分开整理。"},
					{Seq: 3, At: at(4, 9), Kind: hubapi.KindUser, Text: "对我来说记录要能对上每一次浇水，不要凭空补写，也不要把一次换盆当成每年都换。"},
				},
			},
			"m1/s-empty": {Items: nil},
			"m1/s-disp": {
				Items: []hubapi.Item{
					{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser, Text: "Execute dispatched task and call report_to_supervisor."},
				},
			},
		},
	}

	s := With(&kb{}, dh, time.UTC)
	st := &store.State{}
	ctx := context.Background()

	s.Begin(st, "2026-11-03")
	if _, err := s.Recent(ctx, day3, time.Time{}); err != nil {
		t.Fatal(err)
	}
	// Reading failed session does not abort the day, and healthy sessions still succeed.
	_ = dayLines(t, s, "agents/m1/s-fail", "2026-11-03")
	lines := dayLines(t, s, "agents/m1/s-trunc", "2026-11-03")
	if len(lines) == 0 {
		t.Fatal("expected lines from s-trunc")
	}
	_ = dayLines(t, s, "agents/m1/s-empty", "2026-11-03")
	_ = dayLines(t, s, "agents/m1/s-disp", "2026-11-03")

	// Get(KindAgents) exposes project/agent/workspace/session_class/by_persona metadata & tags.
	detail, err := s.Get(ctx, KindAgents, "m1/s-trunc")
	if err != nil {
		t.Fatal(err)
	}
	m := kbsrc.DecodeMeta(detail)
	if !strings.Contains(strings.Join(m.Tags, ","), "session_class:direct_human") ||
		!strings.Contains(strings.Join(m.Tags, ","), "workspace:notes-hub") {
		t.Errorf("s-trunc meta tags missing v0.5 metadata: %v", m.Tags)
	}
	dispDetail, _ := s.Get(ctx, KindAgents, "m1/s-disp")
	dispMeta := kbsrc.DecodeMeta(dispDetail)
	if !strings.Contains(strings.Join(dispMeta.Tags, ","), "by_persona") ||
		!strings.Contains(strings.Join(dispMeta.Tags, ","), "session_class:dispatched_task") {
		t.Errorf("s-disp meta tags missing dispatched metadata: %v", dispMeta.Tags)
	}

	s.End(st, "2026-11-03", 3)

	// Per-session diagnostics persisted cleanly (never silently swallowed by later healthy sessions).
	if fail := st.SeenSessions["m1/s-fail"]; fail == nil || !strings.Contains(fail.ReadErr, "504") || fail.ReadErrAt == "" || !fail.HasReadIssue() {
		t.Fatalf("s-fail ReadErr not recorded: %+v", fail)
	}
	if tr := st.SeenSessions["m1/s-trunc"]; tr == nil || !tr.Truncated || tr.ItemsRead != 3 || tr.SessionClass != entry.SessionDirectHuman || tr.ReadErr != "" {
		t.Fatalf("s-trunc diagnostics mismatch: %+v", tr)
	}
	if em := st.SeenSessions["m1/s-empty"]; em == nil || em.EmptyReason != "archived_empty" || !em.HasReadIssue() {
		t.Fatalf("s-empty EmptyReason not recorded: %+v", em)
	}
	if dp := st.SeenSessions["m1/s-disp"]; dp == nil || dp.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("s-disp SessionClass mismatch: %+v", dp)
	}

	// Cross-day fold cache: rerunning two days behind the committed cursor reuses the full folded page
	// without issuing duplicate hub fetches.
	st.Cursors["S3/m1/s-trunc"] = "3|2026-11-04"
	dh.calls["m1/s-trunc"] = 0
	s.Begin(st, "2026-11-03")
	_, _ = s.Recent(ctx, day3, time.Time{})
	_ = dayLines(t, s, "agents/m1/s-trunc", "2026-11-03")
	s.End(st, "2026-11-03", 1)
	s.Begin(st, "2026-11-04")
	_, _ = s.Recent(ctx, at(4, 0), time.Time{})
	linesDay4 := dayLines(t, s, "agents/m1/s-trunc", "2026-11-04")
	s.End(st, "2026-11-04", 1)
	if len(linesDay4) == 0 {
		t.Fatal("expected cached day 4 lines from s-trunc")
	}
	if dh.calls["m1/s-trunc"] != 1 {
		t.Errorf("expected cross-day fold cache to issue 1 fetch across 2 rerun days, got %d", dh.calls["m1/s-trunc"])
	}
}

type richKB struct {
	kb
	details map[string]wire.KBDetail
}

func (r *richKB) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	if d, ok := r.details[kind+"/"+id]; ok {
		return d, nil
	}
	return wire.KBDetail{}, kbsrc.ErrNotFound
}

// Verify countGet counts Minutes/Recap/Meta bytes for recordings/docs/meetings/events
// while excluding projects/people lookups so knownEntities alias reads never inflate S8/projects.
func TestCountGetMinutesRecapMetaAndExcludesProjects(t *testing.T) {
	rk := &richKB{details: map[string]wire.KBDetail{
		"recordings/rec-min": {
			Kind:    "recordings",
			ID:      "rec-min",
			Meta:    json.RawMessage(`{"id":"rec-min"}`),
			Minutes: json.RawMessage(`{"title":"weekly sync","markdown":"# Notes\n- Decision A"}`),
		},
		"recordings/rec-recap": {
			Kind:  "recordings",
			ID:    "rec-recap",
			Meta:  json.RawMessage(`{"id":"rec-recap"}`),
			Recap: json.RawMessage(`{"summary":"Daily recap summary text"}`),
		},
		"docs/doc-1": {
			Kind: "docs",
			ID:   "doc-1",
			Meta: json.RawMessage(`{"id":"doc-1","source":"lark","title":"Design Spec","content":"Detailed architecture notes"}`),
		},
		"projects/proj-1": {
			Kind:    "projects",
			ID:      "proj-1",
			Meta:    json.RawMessage(`{"id":"proj-1","aliases":["alpha"]}`),
			Summary: "Project alpha summary read during alias lookup",
		},
		"people/person-1": {
			Kind:    "people",
			ID:      "person-1",
			Meta:    json.RawMessage(`{"id":"person-1","aliases":["Kappa"]}`),
			Summary: "Person summary read during speaker lookup",
		},
	}}
	s := With(rk, hubapi.None{}, time.UTC)
	st := &store.State{}
	ctx := context.Background()
	s.Begin(st, "2026-11-29")
	for _, pair := range [][2]string{
		{"recordings", "rec-min"},
		{"recordings", "rec-recap"},
		{"docs", "doc-1"},
		{"projects", "proj-1"},
		{"people", "person-1"},
	} {
		if _, err := s.Get(ctx, pair[0], pair[1]); err != nil {
			t.Fatalf("Get %s/%s: %v", pair[0], pair[1], err)
		}
	}
	s.End(st, "2026-11-29", 3)

	if rec := st.Sources["S11/recordings"]; rec == nil || rec.Units != 2 || rec.Bytes == 0 {
		t.Fatalf("S11/recordings should count Minutes and Recap units/bytes: %+v", rec)
	}
	if lark := st.Sources["S8/lark"]; lark == nil || lark.Units != 1 || lark.Bytes == 0 {
		t.Fatalf("S8/lark should count docs Meta content bytes: %+v", lark)
	}
	if proj := st.Sources["S8/projects"]; proj != nil && proj.Units > 0 {
		t.Fatalf("S8/projects must not be inflated by projects Get lookups: %+v", proj)
	}
	if ppl := st.Sources["S8/people"]; ppl != nil && ppl.Units > 0 {
		t.Fatalf("S8/people must not be inflated by people Get lookups: %+v", ppl)
	}
}

type spyHub struct {
	hub
	sessionsCalls     int
	interactionsCalls int
	todosCalls        int
	aboutCalls        int
	memoriesCalls     int
	ledgerCalls       int
}

func (s *spyHub) Sessions(ctx context.Context, since time.Time) ([]hubapi.Session, error) {
	s.sessionsCalls++
	return s.hub.Sessions(ctx, since)
}

func (s *spyHub) Interactions(ctx context.Context, q hubapi.InteractionsQuery) ([]hubapi.Interaction, error) {
	s.interactionsCalls++
	return s.hub.Interactions(ctx, q)
}

func (s *spyHub) Todos(ctx context.Context, since time.Time) ([]hubapi.Todo, error) {
	s.todosCalls++
	return s.hub.Todos(ctx, since)
}

func (s *spyHub) AboutMe(ctx context.Context) (string, error) {
	s.aboutCalls++
	return s.hub.AboutMe(ctx)
}

func (s *spyHub) Memories(ctx context.Context, include bool) ([]hubapi.MemoryFile, error) {
	s.memoriesCalls++
	return s.hub.Memories(ctx, include)
}

func (s *spyHub) Ledger(ctx context.Context, q hubapi.LedgerQuery) ([]hubapi.LedgerEntry, error) {
	s.ledgerCalls++
	return nil, nil
}

// TestRecentForKindsSkipsUnrequestedSources verifies that RunFast's RecentForKinds(["chats", "agents"])
// only fetches chats and agent sessions without invoking asks, todos, about, assistant.memory, ledger,
// or recording privacy lookups.
func TestRecentForKindsSkipsUnrequestedSources(t *testing.T) {
	k := &kb{
		entries: []wire.KBEntry{
			{Kind: "chats", ID: "persona-1", Name: "Assistant", Updated: at(3, 10)},
			{Kind: "recordings", ID: "rec-1", Name: "Meeting", Updated: at(3, 11)},
			{Kind: "docs", ID: "doc-1", Name: "Notes", Updated: at(3, 12)},
		},
	}
	sh := &spyHub{}
	s := With(k, sh, time.UTC)
	s.Begin(&store.State{}, "2026-11-03")

	got, err := s.RecentForKinds(context.Background(), day3, time.Time{}, []string{"chats", KindAgents})
	if err != nil {
		t.Fatalf("RecentForKinds: %v", err)
	}
	r := refs(got)
	if !r["chats/persona-1"] || !r["agents/m1/s1"] {
		t.Fatalf("missing expected chats/agents in %v", r)
	}
	for ref := range r {
		if !strings.HasPrefix(ref, "chats/") && !strings.HasPrefix(ref, "agents/") {
			t.Fatalf("unexpected non-chat/agent entry %q returned by RecentForKinds", ref)
		}
	}
	if sh.sessionsCalls != 1 {
		t.Fatalf("Sessions calls = %d, want 1", sh.sessionsCalls)
	}
	if sh.interactionsCalls != 0 || sh.todosCalls != 0 || sh.aboutCalls != 0 || sh.memoriesCalls != 0 || sh.ledgerCalls != 0 {
		t.Fatalf("RecentForKinds unexpectedly queried skipped sources: asks=%d todos=%d about=%d mem=%d ledger=%d",
			sh.interactionsCalls, sh.todosCalls, sh.aboutCalls, sh.memoriesCalls, sh.ledgerCalls)
	}
}

// A5 regression: a runtime that omits ts on some records (a synthetic cursor-cli-like shape) must not
// have those items silently dropped. A zero-timestamp item inherits the previous valid item's timestamp so
// it stays in its day and keeps order; the line prefix carries the inherited time.
func TestAgentDayZeroTimestampInheritsPrevious(t *testing.T) {
	h := &hub{
		sessions: []hubapi.Session{{Machine: "m1", ID: "nots", Title: "no-ts runtime session", Agent: "cursor-cli",
			Started: at(3, 8), Updated: at(3, 11)}},
		items: []hubapi.Item{
			{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser, Text: "please fix the flaky retry test"},
			{Seq: 2, At: at(3, 9), Kind: hubapi.KindToolUse, Tool: "Bash", Text: `{"command":"go test ./..."}`, Call: "a"},
			{Seq: 3, At: time.Time{}, Kind: hubapi.KindAgent, Text: "the retry now backs off exponentially"},
			{Seq: 4, At: at(3, 10), Kind: hubapi.KindUser, Text: "thanks for the fix"},
		},
	}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	if got := agentRefs(t, s, st, "2026-11-03"); !got["agents/m1/nots"] {
		t.Fatalf("session not listed: %v", got)
	}
	lines := dayLines(t, s, "agents/m1/nots", "2026-11-03")
	var zeroReply string
	for _, l := range lines {
		if strings.Contains(l, "the retry now backs off exponentially") {
			zeroReply = l
		}
	}
	if zeroReply == "" {
		t.Fatalf("zero-timestamp agent reply was silently dropped:\n%v", lines)
	}
	if !strings.HasPrefix(zeroReply, "09:00") {
		t.Fatalf("zero-ts line should inherit the previous item's 09:00 timestamp, got %q", zeroReply)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "please fix the flaky retry test") || !strings.Contains(joined, "thanks for the fix") {
		t.Fatalf("neighboring turns missing:\n%s", joined)
	}
}

// A5: when the first item of a read has no timestamp and there is no previous item, the session's valid
// UpdatedAt is the fallback so the leading reply is still read and dated.
func TestAgentDayLeadingZeroUsesSessionUpdated(t *testing.T) {
	h := &hub{
		sessions: []hubapi.Session{{Machine: "m1", ID: "lead", Title: "leading zero ts session", Agent: "cursor-cli",
			Started: at(3, 8), Updated: at(3, 11)}},
		items: []hubapi.Item{
			{Seq: 1, At: time.Time{}, Kind: hubapi.KindAgent, Text: "leading zero timestamp reply text"},
			{Seq: 2, At: at(3, 12), Kind: hubapi.KindUser, Text: "got it"},
		},
	}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	if got := agentRefs(t, s, st, "2026-11-03"); !got["agents/m1/lead"] {
		t.Fatalf("session not listed: %v", got)
	}
	lines := dayLines(t, s, "agents/m1/lead", "2026-11-03")
	var lead string
	for _, l := range lines {
		if strings.Contains(l, "leading zero timestamp reply text") {
			lead = l
		}
	}
	if lead == "" {
		t.Fatalf("leading zero-ts reply dropped:\n%v", lines)
	}
	if !strings.HasPrefix(lead, "11:00") {
		t.Fatalf("leading zero-ts line should fall back to session UpdatedAt 11:00, got %q", lead)
	}
}

// A5: a zero-timestamp item with neither a previous valid timestamp nor a session UpdatedAt is the only case
// dropped (nothing can date it); the pass still returns no error.
func TestAgentDayZeroTimestampDroppedWhenNoTimeAtAll(t *testing.T) {
	h := &hub{items: []hubapi.Item{
		{Seq: 1, At: time.Time{}, Kind: hubapi.KindAgent, Text: "undatable ghost line"},
	}}
	s := With(&kb{}, h, time.UTC)
	s.sessions["m1/zero"] = hubapi.Session{Machine: "m1", ID: "zero"}
	lines, err := s.agentDay(context.Background(), "m1/zero", "2026-11-03")
	if err != nil {
		t.Fatalf("agentDay: %v", err)
	}
	for _, l := range lines {
		if strings.Contains(l, "undatable ghost line") {
			t.Fatalf("an undatable zero-ts item must be dropped, got line %q", l)
		}
	}
}
