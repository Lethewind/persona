//go:build !assistant_shard || assistant_tools_prompts

package assistant

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestRetireCallerFactsWiring drives the real Service.Tool kb_update entry, which installs the toolCaller (tools.go)
// and builds facts from live settings/directions (tools_apps.go). It kills the isMain mutant, the wrong leader-bound
// mutant and the removed withToolCaller-install mutant; the authorize matrix is covered in kbtools.
func TestRetireCallerFactsWiring(t *testing.T) {
	s, f := notesEnv(t) // conv_lead is bound to the committed 天气-app fixture project
	f.setSessions("server",
		proto.Session{SessionID: "conv_main", Title: "Main", Assistant: true},
		proto.Session{SessionID: "conv_lead", Title: "Weather", Assistant: true})
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "conv_main" })
	e := kbEng(t, s)
	const bound = "天气-app"
	for _, id := range []string{"w-m", "w-l", "w-o"} {
		if err := e.AppendProjectMemory(bound, kb.ProjectMemoryRecord{ID: id, Type: kb.ProjectMemoryPitfall, Conclusion: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	call := func(session, id string) (string, bool) {
		args := `{"kind":"projects","id":"` + bound + `","retire_memory":[{"id":"` + id + `"}]}`
		r := s.Tool(context.Background(), ToolCall{Name: "kb_update", MachineID: "server", SessionID: session, Arguments: json.RawMessage(args)})
		var b strings.Builder
		for _, c := range r.Content {
			b.WriteString(c.Text)
		}
		return b.String(), r.IsError
	}
	if out, isErr := call("conv_main", "w-m"); isErr || !strings.Contains(out, "Retired 1") {
		t.Fatalf("real main entry: isErr=%v out=%q", isErr, out)
	}
	if out, isErr := call("conv_lead", "w-l"); isErr || !strings.Contains(out, "Retired 1") {
		t.Fatalf("real bound-lead entry: isErr=%v out=%q", isErr, out)
	}
	if out, isErr := call("conv_other", "w-o"); !isErr || !strings.Contains(out, "only in the main conversation") {
		t.Fatalf("unbound lead must be denied at the real entry: isErr=%v out=%q", isErr, out)
	}
}

// ---- kb_* ----

// The app's PUT takes lock_lists and allow_*: a removal that does not lock, the detail naming what was removed, and
// allowing it again; an allow_* list the kind has no list for is said, not applied.
func TestKBRouteRemovesOneLinkAndAllowsItAgain(t *testing.T) {
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	_ = e.Store.PutPerson(&kb.Person{ID: "alice", Name: "alice", Projects: []string{"billing-migration"}})
	_ = e.Store.PutProject(&kb.Project{Slug: "billing-migration", Name: "billing-migration", Status: "active", People: []string{"alice"}})
	path := "/api/v1/kb/projects/billing-migration"
	if w := boardCall(s, "PUT", path, `{"remove_people":["alice"],"lock_lists":false}`, roleFull); w.Code != 200 {
		t.Fatalf("remove: HTTP %d %s", w.Code, w.Body)
	}
	w := boardCall(s, "GET", path, "", roleFull)
	var got struct {
		Detail struct {
			Meta    map[string]any `json:"meta"`
			Removed []kb.Entry     `json:"removed"`
		} `json:"detail"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Detail.Removed) != 1 || got.Detail.Removed[0].ID != "alice" || got.Detail.Meta["locked_fields"] != nil {
		t.Fatalf("detail: %v %s", err, w.Body)
	}
	w = boardCall(s, "PUT", path, `{"allow_people":["alice"],"allow_projects":["other"]}`, roleFull)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"field":"allow_projects"`) {
		t.Fatalf("allow: HTTP %d %s", w.Code, w.Body)
	}
	if p, _ := e.Store.Project("billing-migration"); len(p.Excluded) != 0 || len(p.People) != 0 {
		t.Fatalf("after allowing: people %v, excluded %v", p.People, p.Excluded)
	}
}

// The kb_* tools read the assistant's knowledge base and write what the model reads: defaults and caps of their
// arguments, the lines, the list, an entry with its meta.json as the file has it and dates in the user's zone.
func TestKBToolsFormatTheData(t *testing.T) {
	f := newFakeHub()
	s := newKBService(t, f)
	setSettings(t, s, func(v *Settings) { v.Zone = timezone.Named("Asia/Shanghai") })
	e := kbEng(t, s)
	dir := e.Store.Dir
	c := &kb.Chat{ID: kb.ChatID("lark", "f1"), Source: "lark", SourceID: "f1", Kind: "group", Name: "发布群", Created: time.Now()}
	_ = e.Store.PutChat(c)
	_ = e.Store.AppendMessages(c, []kb.Line{{At: time.Now(), Sender: "张三", Text: "周五灰度"}, {At: time.Now(), Sender: "李四", Text: "灰度名单"}})

	out, err := runTool(s, "c1", "kb_search", map[string]any{"query": "灰度"})
	if head, hits, _ := strings.Cut(out, "\n"); err != nil || !json.Valid([]byte(head)) || strings.Count(hits, "\n") != 2 || !strings.Contains(hits, "chats/lark-f1/messages/") || !strings.Contains(hits, ": - ") {
		t.Fatalf("search: %q %v", out, err)
	}
	out, err = runTool(s, "c1", "kb_search", map[string]any{"query": "灰度", "limit": 1})
	if head, hits, _ := strings.Cut(out, "\n"); err != nil || !json.Valid([]byte(head)) || strings.Count(hits, "\n") != 1 {
		t.Fatalf("search, one: %q %v", out, err)
	}
	out, err = runTool(s, "c1", "kb_search", map[string]any{"query": "灰度", "messages": false})
	if head, body, _ := strings.Cut(out, "\n"); err != nil || !json.Valid([]byte(head)) || body != "知识库里没有与「灰度」相关的内容。" || strings.Contains(out, dir) {
		t.Fatalf("search without the messages: %q %v", out, err)
	}

	if out, err := runTool(s, "c1", "kb_update", map[string]any{"kind": "projects", "id": "Persona 发布", "project_kind": "long", "importance": "P0",
		"relevance": 95, "tags": []string{"发布", "客户端"}, "log": "定了周五灰度", "chats": []string{"lark-f1"}}); err != nil || out != "Saved projects/persona-发布." {
		t.Fatalf("update: %q %v", out, err)
	}
	if _, err := runTool(s, "c1", "kb_update", map[string]any{"kind": "projects", "id": "别的"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(s, "c1", "kb_update", map[string]any{"kind": "projects", "id": "x", "relevance": "high"}); err == nil {
		t.Fatal("an update that does not parse was applied")
	}
	if _, ok := e.Store.Project("x"); ok {
		t.Fatal("an update that does not parse made a project")
	}

	out, err = runTool(s, "c1", "kb_list", map[string]any{"kind": "projects"})
	if err != nil || !strings.HasPrefix(out, "- persona-发布 · Persona 发布 ") || !strings.Contains(out, `"needs_review":`) || !strings.Contains(out, "\n- 别的 · 别的 [- 相关0] ") {
		t.Fatalf("list: %q %v", out, err)
	}
	if out, err := runTool(s, "c1", "kb_list", map[string]any{"kind": "projects", "limit": 1}); err != nil || strings.Count(out, "\n") != 1 {
		t.Fatalf("list, one: %q %v", out, err)
	}
	if out, err := runTool(s, "c1", "kb_list", map[string]any{"kind": "meetings"}); err != nil ||
		out != "知识库里还没有内容。" || strings.Contains(out, dir) {
		t.Fatalf("list, empty: %q %v", out, err)
	}
	// Unscored people omit the misleading "[- 相关0]" badge while scored people display their importance/relevance.
	_ = e.Store.PutPerson(&kb.Person{ID: "lark-u-unscored", Name: "Unscored Person"})
	_ = e.Store.PutPerson(&kb.Person{ID: "lark-u-scored", Name: "Scored Person", Tagging: kb.Tagging{Importance: "P1", Relevance: 80}})
	if out, err := runTool(s, "c1", "kb_list", map[string]any{"kind": "people"}); err != nil ||
		!strings.Contains(out, "- lark-u-scored · Scored Person [P1 相关80]") ||
		!strings.Contains(out, "- lark-u-unscored · Unscored Person ") ||
		strings.Contains(out, "Unscored Person [- 相关0]") {
		t.Fatalf("list people: %q %v", out, err)
	}

	// A project's Moments (company feed) posts, dated in the user's zone (20:00 UTC is the next day in Shanghai).
	if err := e.Store.PutMomentPost(&kb.MomentPost{ID: "p1", Author: "王五", Text: "发布了", CommentCount: 2,
		At: time.Date(2026, 11, 3, 20, 0, 0, 0, time.UTC)}, nil); err != nil {
		t.Fatal(err)
	}
	p, _ := e.Store.Project("persona-发布")
	p.Moments = []kb.ProjectMoment{{ID: "p1", Note: "讲发布"}}
	_ = e.Store.PutProject(p)
	_ = e.Store.PutSummary(kb.KindProject, "persona-发布", "在推发布")
	out, err = runTool(s, "c1", "kb_get", map[string]any{"kind": "projects", "id": "Persona 发布"})
	if err != nil || !strings.HasPrefix(out, "Path: "+dir+"/projects/persona-发布\n\nmeta.json:\n{\n  \"") ||
		!strings.Contains(out, "}\n\n\nsummary.md:\n在推发布\n") || !strings.Contains(out, "\nlog.md (latest):\n- ") || !strings.Contains(out, "定了周五灰度") ||
		!strings.Contains(out, "\n公司圈里关于它的帖子（全文：moments/posts/<id>.md）：\n- p1 2026-11-04 · 2 comments · 讲发布 — 发布了\n") {
		t.Fatalf("get:\n%s (%v)", out, err)
	}
	// A chat's latest messages; meta.json as the file has it.
	meta, _ := os.ReadFile(filepath.Join(dir, "chats", "lark-f1", "meta.json"))
	if out, err := runTool(s, "c1", "kb_get", map[string]any{"kind": "chats", "id": "lark-f1"}); err != nil ||
		!strings.Contains(out, "meta.json:\n"+strings.TrimSpace(string(meta))+"\n\n") || !strings.Contains(out, "\nMessages, last 7 days:\n") ||
		!strings.Contains(out, "周五灰度") {
		t.Fatalf("get chat: %q %v", out, err)
	}
	if _, err := runTool(s, "c1", "kb_get", map[string]any{"kind": "projects", "id": "nope"}); err == nil || err.Error() != "projects/nope: not found" {
		t.Fatalf("get, not found: %v", err)
	}
	// One edited by hand into something else reads as its text.
	_ = os.WriteFile(filepath.Join(dir, "chats", "lark-f1", "meta.json"), []byte("not json"), 0o600)
	if out, err := runTool(s, "c1", "kb_get", map[string]any{"kind": "chats", "id": "lark-f1"}); err != nil || !strings.Contains(out, "meta.json:\nnot json\n") {
		t.Fatalf("get, meta not JSON: %q %v", out, err)
	}
}

// Empty answers are neutral text in the user's language and never expose the store's disk directory; with data,
// hits carry only paths relative to the store.
func TestKBToolsEmptyAnswersAreLocalizedAndPathFree(t *testing.T) {
	want := map[i18n.Lang]struct{ search, searchNoQuery, list string }{
		i18n.ZhHans: {"知识库里没有与「发布会」相关的内容。", "知识库里没有相关内容。", "知识库里还没有内容。"},
		i18n.En:     {"Nothing in the knowledge base matches “发布会”.", "The knowledge base has no matching content.", "The knowledge base is empty so far."},
		i18n.Ja:     {"ナレッジベースに「发布会」に関連する内容はありません。", "ナレッジベースに該当する内容はありません。", "ナレッジベースにはまだ内容がありません。"},
	}
	for lang, w := range want {
		f := newFakeHub()
		f.mu.Lock()
		f.hello.Locale = string(lang)
		f.mu.Unlock()
		s := newKBService(t, f)
		dir := kbEng(t, s).Store.Dir
		out, err := runTool(s, "c1", "kb_search", map[string]any{"query": "发布会"})
		if head, body, _ := strings.Cut(out, "\n"); err != nil || !json.Valid([]byte(head)) || body != w.search || strings.Contains(out, dir) {
			t.Fatalf("%s search empty: %q %v", lang, out, err)
		}
		out, err = runTool(s, "c1", "kb_search", map[string]any{"query": "  "})
		if head, body, _ := strings.Cut(out, "\n"); err != nil || !json.Valid([]byte(head)) || body != w.searchNoQuery || strings.Contains(out, dir) {
			t.Fatalf("%s search without a query: %q %v", lang, out, err)
		}
		out, err = runTool(s, "c1", "kb_list", map[string]any{"kind": "projects"})
		if err != nil || out != w.list || strings.Contains(out, dir) {
			t.Fatalf("%s list empty: %q %v", lang, out, err)
		}
	}
	// With data, a hit that lives inside the store uses a store-relative path; the empty answers are the only place
	// the absolute disk directory used to leak.
	f := newFakeHub()
	s := newKBService(t, f)
	e := kbEng(t, s)
	dir := e.Store.Dir
	c := &kb.Chat{ID: kb.ChatID("lark", "f1"), Source: "lark", SourceID: "f1", Kind: "group", Name: "发布群", Created: time.Now()}
	_ = e.Store.PutChat(c)
	_ = e.Store.AppendMessages(c, []kb.Line{{At: time.Now(), Sender: "张三", Text: "周五灰度"}})
	out, err := runTool(s, "c1", "kb_search", map[string]any{"query": "灰度"})
	if err != nil || !strings.Contains(out, "chats/lark-f1/messages/") || strings.Contains(out, dir) {
		t.Fatalf("search hit: %q %v", out, err)
	}
}

// Without a knowledge base (manager.json kb.enabled false) the kb_* tools say it is off (and how to turn it on).
func TestKBToolsKnowledgeBaseOff(t *testing.T) {
	f := newFakeHub()
	f.hello.KB = &KBSettings{Off: true}
	s := withSettings(t, f, New(Options{Hub: f, Logf: testLogf(t), KB: &knowledge.Options{Dir: t.TempDir()}}))
	for _, name := range []string{"kb_search", "kb_list", "kb_get", "kb_update"} {
		if _, err := runTool(s, "c1", name, map[string]any{"kind": "projects", "id": "x", "query": "x"}); err == nil ||
			err.Error() != "the knowledge base is off (manager.json kb.enabled)" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if s.kbReady(context.Background()) || s.knowledge.Dir() == "" {
		t.Fatal("off, yet ready; or its directory forgotten (CLAUDE.md names it)")
	}
}

// ---- interaction_answer ----

// A question another agent asks is answered for the user: the hub gets the answers by the question's wording.
func TestInteractionAnswerAnswersAQuestion(t *testing.T) {
	s, f, q, ix := answerService(t)
	out, err := runTool(s, "conv-assistant", "interaction_answer", answerArgs(" "+ix.ID+" ", map[string]string{"发吗？": "发"}))
	if err != nil || !strings.Contains(out, "not as the user's own answer") || !strings.HasSuffix(out, "- 发吗？ → 发") {
		t.Fatalf("result: %q %v", out, err)
	}
	if q.answered[ix.ID]["发吗？"] != "发" {
		t.Fatalf("answered: %v", q.answered)
	}
	if p := f.appParams(AppInteractions, assistantwire.InteractionsAnswer); len(p) != 1 || p[0]["machine_id"] != "mac" ||
		p[0]["session_id"] != "abcdef12-agent" || p[0]["interaction_id"] != ix.ID || p[0]["source_session"] != "conv-assistant" {
		t.Fatalf("answer params: %v", p)
	}
}

// Only questions may be answered for the user; an approval not handed to this conversation as its task's supervisor is
// theirs alone.
func TestInteractionAnswerRefusesApprovals(t *testing.T) {
	for _, ix := range []proto.Interaction{
		{Kind: proto.IxPermission, ToolName: "Bash", Summary: "rm -rf"},
		{Kind: proto.IxPlan, Plan: "1. do it"},
		{Kind: proto.IxScreen},
		// Claude Code's Bypass Permissions confirmation read off the terminal: the user's choice, never the assistant's.
		{Kind: proto.IxScreen, Dialog: &dialogwire.Dialog{Question: "WARNING: Claude Code running in Bypass Permissions mode",
			Options: []dialogwire.Option{{Key: "1", Label: "No, exit", Keys: []string{"enter"}}, {Key: "2", Label: "Yes, I accept", Keys: []string{"down", "enter"}}}}},
	} {
		s, _, q, _ := answerService(t)
		ix.ID, ix.MachineID, ix.SessionID = "ix_"+ix.Kind, "mac", "abcdef12-agent"
		ix.CreatedAt, ix.ExpiresAt = time.Now().UTC(), time.Now().Add(time.Hour).UTC()
		q.pending[ix.ID] = ix
		_, err := runTool(s, "conv-assistant", "interaction_answer", answerArgs(ix.ID, map[string]string{"any": "yes"}))
		if err == nil || !strings.Contains(err.Error(), ix.Kind) || !strings.Contains(err.Error(), "only the user") {
			t.Fatalf("%s: %v", ix.Kind, err)
		}
		if len(q.answered) != 0 {
			t.Fatalf("%s answered", ix.Kind)
		}
	}
}

// The assistant never answers its own conversation's question, nor another assistant conversation's.
func TestInteractionAnswerRefusesAssistantConversation(t *testing.T) {
	s, _, q, ix := answerService(t)
	if _, err := runTool(s, ix.SessionID, "interaction_answer", answerArgs(ix.ID, map[string]string{"发吗？": "发"})); err == nil ||
		!strings.Contains(err.Error(), "assistant conversation") {
		t.Fatalf("own conversation: %v", err)
	}
	own := askOn("ix_ask_user", "发吗？", false, "发")
	own.SessionID = "conv-assistant"
	q.pending[own.ID] = own
	args := answerArgs(own.ID, map[string]string{"发吗？": "发"})
	args["session_id"] = "conv-assist"
	if _, err := runTool(s, "conv-other", "interaction_answer", args); err == nil || !strings.Contains(err.Error(), "assistant conversation") {
		t.Fatalf("ask_user: %v", err)
	}
	if len(q.answered) != 0 {
		t.Fatalf("answered: %v", q.answered)
	}
}

// The answers are checked against the question before anything is answered.
func TestInteractionAnswerValidatesAnswers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers any
		want    string
	}{
		{"no answers", nil, "answers is required"},
		{"a question left unanswered", map[string]any{}, "every question"},
		{"a key that is not the question", map[string]any{"another question": "发"}, "not a question"},
		{"an option that is not offered", map[string]any{"发吗？": "也许"}, "发, 不发"},
		{"an answer with no option at all", map[string]any{"发吗？": ""}, "发, 不发"},
		{"not a label", map[string]any{"发吗？": 1}, "takes an option label"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, q, ix := answerService(t)
			args := answerArgs(ix.ID, tc.answers)
			if tc.answers == nil {
				delete(args, "answers")
			}
			_, err := runTool(s, "conv-assistant", "interaction_answer", args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v", err)
			}
			if len(q.answered) != 0 {
				t.Fatal("a refused answer was given")
			}
		})
	}
}

// A single-choice question takes one label; a multi-select takes the labels the app shows, "A, B".
func TestInteractionAnswerSingleAndMultiSelect(t *testing.T) {
	s, _, q, ix := answerService(t)
	multi := askOn("ix_multi", "哪几个？", true, "A", "B", "C")
	q.pending[multi.ID] = multi
	if out, err := runTool(s, "conv-assistant", "interaction_answer", answerArgs(multi.ID, map[string]any{"哪几个？": []string{"A", "C"}})); err != nil ||
		!strings.Contains(out, "哪几个？ → A, C") {
		t.Fatalf("multi-select: %q %v", out, err)
	}
	if got := q.answered[multi.ID]["哪几个？"]; got != "A, C" {
		t.Fatalf("multi-select answer: %q", got)
	}
	if _, err := runTool(s, "conv-assistant", "interaction_answer", answerArgs(ix.ID, map[string]any{"发吗？": []string{"发", "不发"}})); err == nil ||
		!strings.Contains(err.Error(), "one option") {
		t.Fatalf("two labels on a single-choice question: %v", err)
	}
	if _, answered := q.answered[ix.ID]; answered {
		t.Fatal("a refused answer was given")
	}
}

// An expired question, one answered already (before it was read, or while the answer was on its way) and one that
// never existed each say which.
func TestInteractionAnswerExpiredAnsweredAndUnknown(t *testing.T) {
	s, _, q, _ := answerService(t)
	expired := askOn("ix_expired", "发吗？", false, "发")
	expired.CreatedAt, expired.ExpiresAt = time.Now().Add(-2*time.Hour).UTC(), time.Now().Add(-time.Hour).UTC()
	q.pending[expired.ID] = expired
	if _, err := runTool(s, "conv-assistant", "interaction_answer", answerArgs(expired.ID, map[string]string{"发吗？": "发"})); err == nil ||
		!strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired: %v", err)
	}

	for status, want := range map[string]string{"resolved": "was already answered", "dismissed": "was dismissed", "expired": "expired",
		"cancelled": "was cancelled", "": "no pending interaction ix_x_ (use agents_list)"} {
		id := "ix_x_" + status
		q.ended[id] = status
		if _, err := runTool(s, "conv-assistant", "interaction_answer", answerArgs(id, map[string]string{"发吗？": "发"})); err == nil ||
			!strings.Contains(err.Error(), want) {
			t.Fatalf("%q: %v", status, err)
		}
	}

	raced := askOn("ix_raced", "发吗？", false, "发")
	q.pending[raced.ID], q.raced[raced.ID] = raced, "resolved"
	if _, err := runTool(s, "conv-assistant", "interaction_answer", answerArgs(raced.ID, map[string]string{"发吗？": "发"})); err == nil ||
		err.Error() != "interaction ix_raced was already answered" {
		t.Fatalf("answered meanwhile: %v", err)
	}
}

// The machine and session named must be the interaction's own.
func TestInteractionAnswerKeepsToItsTarget(t *testing.T) {
	s, f, q, ix := answerService(t)
	args := answerArgs(ix.ID, map[string]string{"发吗？": "发"})
	args["machine"] = "another"
	if _, err := runTool(s, "conv-assistant", "interaction_answer", args); err == nil {
		t.Fatal("a different machine was accepted")
	}
	f.setSessions("box", proto.Session{SessionID: "99999999-agent", MachineID: "box", Title: "别的", Cwd: "/code/other", UpdatedAt: time.Now().UTC()})
	args["machine"], args["session_id"] = "box", "99999999"
	if _, err := runTool(s, "conv-assistant", "interaction_answer", args); err == nil || !strings.Contains(err.Error(), "belongs to another agent") {
		t.Fatalf("a session that is not the interaction's: %v", err)
	}
	if len(q.answered) != 0 {
		t.Fatal("a refused answer was given")
	}
}

// ---- inbox_draft ----

// inbox_draft's rules: a draft with text and no blank left to fill in, trimmed, the note clipped; it goes on the item
// whose AI twin runs in the conversation, and a change the item does not offer is refused.
func TestInboxDraftRules(t *testing.T) {
	h := newInboxHub(t)
	old := inboxDraftWait
	inboxDraftWait = 50 * time.Millisecond
	t.Cleanup(func() { inboxDraftWait = old })
	doc := &record.InboxItem{ID: "doc:1", Source: "lark", Kind: KindDoc, Last: "1", UpdatedAt: time.Now(),
		Doc:   &InboxDoc{NoticeID: "n1", Rows: []DocRow{{Ref: "r1", Status: []DocStatus{{Field: "状态", Options: []DocOption{{Name: "完成"}}}}}}},
		Agent: &record.InboxAgent{State: record.AgentRunning, SessionID: "s1"}}
	h.Service.inboxReady(context.Background())
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[doc.ID] = doc
	h.Service.inbox.Release()
	s := h.Service

	for _, args := range []map[string]any{{"text": "  "}, {"note": "n"}, {"text": "hi", "changes": "x"}} {
		if _, err := runTool(s, "s1", "inbox_draft", args); err == nil || err.Error() != "text is required" {
			t.Fatalf("%v: %v", args, err)
		}
	}
	for _, text := range []string{"修好了，【预计今晚 / 几点前】合进去", "MR 在 {{链接}}"} {
		if _, err := runTool(s, "s1", "inbox_draft", map[string]any{"text": text}); err == nil || !strings.Contains(err.Error(), "fill in") {
			t.Fatalf("%q: %v", text, err)
		}
	}
	if doc.Agent.State != record.AgentRunning || doc.Agent.Draft != "" {
		t.Fatalf("a refused draft went to the inbox: %+v", doc.Agent)
	}
	if outboundtext.DraftPlaceholder("【通知】 不算吗") == "" || outboundtext.DraftPlaceholder("周五前给你") != "" {
		t.Fatal("draftPlaceholder")
	}

	note := strings.Repeat("查", 700)
	out, err := runTool(s, "s1", "inbox_draft", map[string]any{"text": " 合了，MR 已经进主干 ", "note": " " + note + " ",
		"changes": []map[string]string{{"ref": "r1", "field": "状态", "value": "完成"}}})
	if err != nil || out != "The draft is in the user's inbox; they will send it. You're done." {
		t.Fatalf("draft: %q %v", out, err)
	}
	if a := doc.Agent; a.State != record.AgentDrafted || a.Draft != "合了，MR 已经进主干" || a.Note != strings.Repeat("查", 600)+"…" ||
		len(a.Changes) != 1 || a.Changes[0].Ref != "r1" {
		t.Fatalf("the draft on the item: %+v", a)
	}

	if _, err := runTool(s, "s9", "inbox_draft", map[string]any{"text": "hi"}); err == nil ||
		err.Error() != "this conversation was not started for an inbox item" {
		t.Fatalf("not an inbox agent: %v", err)
	}
	if _, err := runTool(s, "s1", "inbox_draft", map[string]any{"text": "hi", "changes": []map[string]string{{"ref": "r1", "field": "状态", "value": "作废"}}}); err == nil ||
		err.Error() != "change {Ref:r1 Field:状态 Value:作废} is not one the item lists (ref, field and one of its values)" {
		t.Fatalf("a change the item does not offer: %v", err)
	}
}
