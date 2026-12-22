package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/clean"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestConformance(t *testing.T) {
	m := manifestBytes(t)
	exttest.Check(t, m, exttest.Serve(t, Program(manifestVersion(t, m), m, New(nil))))
}

// TestMCPToolsConformance holds the tools to exttest.CheckMCPTools's rules on a host that has data to answer the
// hub reads the tools make (CheckMCPTools's own host answers them with nothing, which the schemas refuse): an
// unknown tool is no_contribution; every read tool answers {} with a result or a coded refusal; describe and do are
// refused for read tools.
func TestMCPToolsConformance(t *testing.T) {
	s := start(t, newWorld(t))
	codeOf := func(err error) string {
		var e *ext.Error
		if errors.As(err, &e) {
			return e.Code
		}
		return ""
	}
	if err := s.h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: "no_such_tool"}, nil); codeOf(err) != wire.ErrorCodeNoContribution {
		t.Errorf("unknown tool: %v", err)
	}
	for _, tool := range []string{ToolGet, ToolScan, ToolPreview, ToolSave, ToolProposals} {
		var res wire.MCPToolCallResult
		err := s.h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: wire.MCPToolName(tool), Args: wire.MCPToolArguments(json.RawMessage(`{}`))}, &res)
		if err != nil {
			if c := codeOf(err); c == "" || c == wire.ErrorCodeUnknownMethod || c == wire.ErrorCodeNoContribution {
				t.Errorf("%s {}: a refusal needs its own code: %v", tool, err)
			}
		} else if strings.TrimSpace(res.Text) == "" {
			t.Errorf("%s {}: empty answer", tool)
		}
		if err := s.h.Call("mcp_tools.describe", wire.MCPToolCallParams{Contribution: wire.MCPToolName(tool)}, nil); codeOf(err) != "unsupported" {
			t.Errorf("%s is a read tool: describe answers %v", tool, err)
		}
	}
}

func TestManifest(t *testing.T) {
	var m struct {
		ID          string `json:"id"`
		Permissions struct {
			Hub []string `json:"hub"`
		} `json:"permissions"`
		Contributes struct {
			MCPTools []struct {
				ID     string `json:"id"`
				Access string `json:"access"`
			} `json:"mcp_tools"`
			Skills    []struct{ Dir string } `json:"skills"`
			Schedules []struct{ ID string }  `json:"schedules"`
			UI        []struct {
				ID, Placement string
			} `json:"ui"`
		} `json:"contributes"`
		Configuration struct {
			Properties map[string]struct {
				Default json.RawMessage `json:"default"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(manifestBytes(t), &m); err != nil {
		t.Fatal(err)
	}
	if def := strings.TrimSpace(string(m.Configuration.Properties["internal_sources"].Default)); def != "" && def != "[]" {
		t.Errorf("internal_sources must default to empty, got %s", def)
	}
	want := []string{"assistant.read", "kb.read", "sent.read", "assistant.memory.read", "models", "style.read", "style.write"}
	if !slices.Equal(m.Permissions.Hub, want) {
		t.Errorf("scopes %v, want %v", m.Permissions.Hub, want)
	}
	var tools []string
	for _, tl := range m.Contributes.MCPTools {
		tools = append(tools, tl.ID)
		if tl.Access != "read" {
			t.Errorf("%s is %s: every write goes through the hub's own phone confirmation, not a second card", tl.ID, tl.Access)
		}
	}
	if !slices.Equal(tools, []string{ToolGet, ToolScan, ToolPreview, ToolSave, ToolProposals}) {
		t.Errorf("tools %v", tools)
	}
	if len(m.Contributes.UI) != 1 || m.Contributes.UI[0].Placement != "extension_page" || m.Contributes.UI[0].ID != Page {
		t.Errorf("one read-only extension page: %+v", m.Contributes.UI)
	}
	if len(m.Contributes.Schedules) != 1 || m.Contributes.Schedules[0].ID != WeeklyJob {
		t.Errorf("one weekly job: %+v", m.Contributes.Schedules)
	}
	skill, err := os.ReadFile(filepath.Join("..", "..", m.Contributes.Skills[0].Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if !strings.Contains(string(skill), tool) {
			t.Errorf("the skill never mentions %s", tool)
		}
	}
	// Every language's l10n translates every tool, the page, the job and the settings.
	for _, lang := range []string{"en", "ja", "zh-Hans"} {
		var l struct {
			Name          string                       `json:"name"`
			Description   string                       `json:"description"`
			MCPTools      map[string]map[string]string `json:"mcp_tools"`
			UI            map[string]string            `json:"ui"`
			Schedules     map[string]string            `json:"schedules"`
			Configuration map[string]map[string]string `json:"configuration"`
		}
		raw, err := os.ReadFile(filepath.Join("..", "..", "l10n", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &l); err != nil {
			t.Fatalf("%s: %v", lang, err)
		}
		if l.Name == "" || l.Description == "" || l.UI[Page] == "" || l.Schedules[WeeklyJob] == "" {
			t.Errorf("%s: name, description, page or job missing", lang)
		}
		for _, tool := range tools {
			if l.MCPTools[tool]["description"] == "" {
				t.Errorf("%s: %s untranslated", lang, tool)
			}
		}
		for _, k := range []string{"months", "read_chats", "internal_sources", "max_chats", "max_batches", "cheap_models", "strong_models"} {
			if l.Configuration[k]["title"] == "" {
				t.Errorf("%s: setting %s untranslated", lang, k)
			}
		}
		if strings.Contains(string(raw), "http") {
			t.Errorf("%s: a link makes the hub drop the file", lang)
		}
	}
}

// scanned is a started program that has drafted the three cards from the invented history.
func scanned(t *testing.T) *started {
	t.Helper()
	s := start(t, newWorld(t))
	text := s.call(t, ToolScan, map[string]any{"action": "start"})
	for _, name := range []string{"对我", "我的语气·熟人", "我的语气·正式"} {
		if !strings.Contains(text, name) {
			t.Fatalf("the scan answers with the %s draft:\n%s", name, text)
		}
	}
	return s
}

func TestScanDraftsThreeCardsWithEvidence(t *testing.T) {
	s := scanned(t)
	var toMe, casual, formal cards.Draft
	s.load(t, store.Card(cards.ToOwner), &toMe)
	s.load(t, store.Card(cards.AsOwnerCasual), &casual)
	s.load(t, store.Card(cards.AsOwnerFormal), &formal)

	rules := rulesByText(toMe.Rules)
	if _, ok := rules["不要用表格"]; !ok {
		t.Errorf("an explicit long-term instruction is a rule: %+v", toMe.Rules)
	}
	if _, ok := rules["回答短一点，先说结论"]; !ok {
		t.Errorf("corrections on two days are a rule: %+v", toMe.Rules)
	}
	if _, ok := rules["报错先说结论"]; !ok {
		t.Errorf("the owner's own words of a message with a paste count: %+v", toMe.Rules)
	}
	watching := map[string]string{}
	for _, w := range toMe.Watching {
		watching[w.Text] = w.Why
	}
	if watching["别说废话"] != "one_day_emotional" {
		t.Errorf("a one-day emotional statement waits on the watching list: %+v", toMe.Watching)
	}
	for _, d := range []cards.Draft{toMe, casual, formal} {
		if len(d.Rules) > cards.MaxRules {
			t.Errorf("%s: %d rules", d.Key, len(d.Rules))
		}
		for _, r := range d.Rules {
			if len(r.Quotes) < 1 || len(r.Quotes) > cards.MaxQuotes {
				t.Errorf("%s %q: %d quotes", d.Key, r.Text, len(r.Quotes))
			}
			for _, q := range r.Quotes {
				if utf8.RuneCountInString(q.Text) > cards.MaxQuoteRunes || q.Date == "" || q.Source == "" {
					t.Errorf("%s %q: quote %+v", d.Key, r.Text, q)
				}
			}
		}
	}
	if n := len(toMe.Questions) + len(casual.Questions) + len(formal.Questions); n > cards.MaxQuestions {
		t.Errorf("at most 3 questions over the three cards: %d", n)
	}
	if toMe.DefaultUse != "owner" || casual.DefaultUse != "outward_casual" || formal.DefaultUse != "outward_formal" || toMe.Source != "from_history" {
		t.Errorf("default uses and source: %q %q %q %q", toMe.DefaultUse, casual.DefaultUse, formal.DefaultUse, toMe.Source)
	}

	// Each outward card learns from its own setting only: quotes, days and examples.
	casualRules, formalRules := rulesByText(casual.Rules), rulesByText(formal.Rules)
	if _, ok := casualRules["熟人面前句尾带“哈”"]; !ok {
		t.Errorf("casual rules: %+v", casual.Rules)
	}
	if r := casualRules["句子短，常不加标点，用空格断开"]; r.Days != 2 || r.Strength != "repeated" {
		t.Errorf("counted by day within the setting: %+v", r)
	}
	if _, ok := casualRules["同步进度一句话说完"]; ok {
		t.Error("a line written in a formal setting is no evidence for the casual card")
	}
	if _, ok := formalRules["句尾爱带“哈”"]; ok {
		t.Error("a line written among people the owner knows well is no evidence for the formal card")
	}
	if r, ok := formalRules["群里同步进度一句话说完，不加客套"]; !ok || r.Days != 2 {
		t.Errorf("formal rule from the large group and the chat of unknown setting: %+v", formal.Rules)
	}
	for key, d := range map[string]cards.Draft{"familiar": casual, "formal": formal} {
		for _, r := range d.Rules {
			for _, q := range r.Quotes {
				if q.Setting != key || !strings.HasPrefix(q.Source, "chat:") {
					t.Errorf("%s %q: quote from %q (%s)", d.Key, r.Text, q.Setting, q.Source)
				}
			}
		}
		if !d.Baseline {
			t.Errorf("%s carries its baseline", d.Key)
		}
	}
	if !strings.Contains(casual.Text(), "熟人场合写法底线") || strings.Contains(casual.Text(), "正式场合写法底线") ||
		!strings.Contains(formal.Text(), "正式场合写法底线") || !strings.Contains(formal.Text(), "英文一律正式") {
		t.Errorf("each card has its own baseline:\n%s\n---\n%s", casual.Text(), formal.Text())
	}
	sent := s.w.voiceLines(t)
	for _, line := range []string{"好的我看下哈", "开 改到下午了", "行吧 我看下哈", smallTalkLine, "好 我来跟", "这个周四前搞定"} {
		if !strings.Contains(sent["familiar"], line) || strings.Contains(sent["formal"], line) {
			t.Errorf("a familiar line (internal direct chat or small group) goes to the casual card's call only: %q", line)
		}
	}
	// The places resolved: reach internal only for the owner's internal source, a group's size from its members.
	for _, pl := range s.w.places {
		if pl.Surface != "inbox_draft" {
			continue
		}
		if (pl.Channel == "lark") != (pl.Signals.Reach == "internal") {
			t.Errorf("reach internal for lark only: %+v %+v", pl, *pl.Signals)
		}
		if pl.Signals.Chat == "group" && pl.Signals.Members == nil {
			t.Errorf("a group's member count is passed: %+v", *pl.Signals)
		}
	}
	for _, g := range s.w.gets {
		if g.RecentChars == nil || *g.RecentChars != 0 {
			t.Errorf("kb.get reads the meta only: %+v", g)
		}
	}
	for _, line := range []string{"登录联调完了", "Thanks, merged.", unknownLine} {
		if !strings.Contains(sent["formal"], line) || strings.Contains(sent["familiar"], line) {
			t.Errorf("a large-group or unknown-setting line goes to the formal card's call only: %q", line)
		}
	}
	for _, d := range []cards.Draft{casual, formal} {
		for _, e := range d.Examples {
			for _, line := range []string{"好的我看下哈", "开 改到下午了", "行吧 我看下哈", "登录联调完了", unknownLine} {
				if strings.Contains(e.Text, line) {
					t.Errorf("%s: an example that copies the owner's line is refused: %q", d.Key, e.Text)
				}
			}
		}
	}
	if s.file(t, store.Evidence(cards.AsOwnerCasual)) == "" || strings.Contains(s.file(t, store.Evidence(cards.AsOwnerCasual)), "登录联调完了") ||
		strings.Contains(s.file(t, store.Evidence(cards.AsOwnerFormal)), "我看下哈") {
		t.Error("each card's evidence holds its own setting's lines only")
	}

	// About one line in ten is held out of the drafting for the blind test, the same every run, with its setting.
	var hold holdout
	s.load(t, store.Holdout, &hold)
	if len(hold.Lines) != 1 || hold.Lines[0].Text != "看了 有两处要改 我晚点标出来" || hold.Lines[0].Prev == "" || hold.Lines[0].Setting != "familiar" {
		t.Errorf("held out: %+v", hold.Lines)
	}
	if strings.Contains(s.file(t, store.Evidence(cards.AsOwnerCasual)), "有两处要改") || strings.Contains(s.w.modelInputs(), "有两处要改") {
		t.Error("a held-out line takes no part in the drafting")
	}
}

func rulesByText(rs []cards.Rule) map[string]cards.Rule {
	out := map[string]cards.Rule{}
	for _, r := range rs {
		out[r.Text] = r
	}
	return out
}

// Nothing the owner did not type, and no fact, reaches a model, a draft, the evidence or the held-out lines.
func TestScanTakesStyleOnlyFromTheOwnersOwnWords(t *testing.T) {
	s := scanned(t)
	excluded := []string{voiceText, pastedPart, purePasted, "以后注意：", aiLine, aiEdited, footerLine, forwardLine, voiceMsgLine, noProvLine, agentConvMsg}
	// What the owner said goes to the models as "said" (classify), statements (group) and lines (voice); Persona's
	// own previous reply goes along only as context ("prev"), as the design's prompt has it.
	inputs := s.w.ownerInputs(t)
	stored := ""
	for _, f := range []string{store.Card(cards.ToOwner), store.Card(cards.AsOwnerCasual), store.Card(cards.AsOwnerFormal),
		store.Evidence(cards.ToOwner), store.Evidence(cards.AsOwnerCasual), store.Evidence(cards.AsOwnerFormal), store.Holdout} {
		stored += s.file(t, f)
	}
	for _, x := range excluded {
		probe := firstRunes(x, 12)
		if strings.Contains(inputs, probe) {
			t.Errorf("a model was sent %q", probe)
		}
		if strings.Contains(stored, probe) {
			t.Errorf("the data directory keeps %q", probe)
		}
	}
	all := s.w.modelInputs()
	for _, x := range secrets {
		if strings.Contains(all, x) {
			t.Errorf("a model was sent the fact %q", x)
		}
		if strings.Contains(stored, x) {
			t.Errorf("the data directory keeps the fact %q", x)
		}
	}
	var rep scanReport
	s.load(t, store.Scan, &rep)
	for _, k := range []string{"dropped_voice", "dropped_pasted", "dropped_ai_written", "dropped_ai_footer", "dropped_forward", "dropped_copied_back", "days_without_provenance", "conversations_skipped_origin", "chats_skipped_kind"} {
		if rep.Counts[k] == 0 {
			t.Errorf("report: %s = 0 (%v)", k, rep.Counts)
		}
	}
	if rep.Counts["dropped_ai_written"] != 2 {
		t.Errorf("both model-written lines (model and model_edited) are left out: %d", rep.Counts["dropped_ai_written"])
	}
	if rep.Phase != "done" {
		t.Errorf("phase %s: %s", rep.Phase, rep.Error)
	}
}

func TestSaveAsksTheOwnerOnThePhone(t *testing.T) {
	s := scanned(t)
	text := s.call(t, ToolSave, map[string]any{"drafts": []string{"to_owner", "as_owner"}, "reason": "从历史起草的三张卡"})
	if !strings.Contains(text, "手机") {
		t.Fatalf("the answer says it waits for the phone: %s", text)
	}
	if len(s.w.proposed) != 1 {
		t.Fatalf("one proposal, one confirmation on the phone: %d", len(s.w.proposed))
	}
	p := s.w.proposed[0]
	if p.Base != 0 || p.Bindings != nil || len(p.Cards) != 3 || p.RollbackTo != 0 {
		t.Fatalf("first save: base 0, three new cards, the hub's default bindings: %+v", p)
	}
	var casual, formal cards.Draft
	s.load(t, store.Card(cards.AsOwnerCasual), &casual)
	s.load(t, store.Card(cards.AsOwnerFormal), &formal)
	if p.Cards[0].DefaultUse != "owner" || p.Cards[1].DefaultUse != "outward_casual" || p.Cards[2].DefaultUse != "outward_formal" ||
		p.Cards[1].Rules != casual.Text() || p.Cards[2].Rules != formal.Text() || p.Cards[1].Name != "我的语气·熟人" || p.Cards[2].Source != "from_history" {
		t.Fatalf("cards: %+v", p.Cards)
	}
	// Nothing changed yet: the hub still has revision 0, and the save is listed as waiting.
	if s.w.set.Revision != 0 {
		t.Fatal("nothing is saved before the owner allows it")
	}
	if got := s.call(t, ToolGet, map[string]any{}); !strings.Contains(got, "等你在手机上确认") {
		t.Fatalf("personacards_get lists the waiting save:\n%s", got)
	}
	// The owner allows it: the version is logged, the drafts learn their card ids, the default bindings show.
	s.w.allow(t, 0)
	got := s.call(t, ToolGet, map[string]any{})
	for _, want := range []string{"第 1 版", "对我 → 对我", "熟人 → 我的语气·熟人", "大群 → 我的语气·正式", "对外和正式场合 → 我的语气·正式", "给 Agent → 不用卡"} {
		if !strings.Contains(got, want) {
			t.Fatalf("after Allow, %q:\n%s", want, got)
		}
	}
	var versions []versionEntry
	s.load(t, store.Versions, &versions)
	if len(versions) != 1 || versions[0].Revision != 1 || versions[0].How != "save" || len(versions[0].Cards) != 3 {
		t.Fatalf("version log: %+v", versions)
	}
	var toMe cards.Draft
	s.load(t, store.Card(cards.ToOwner), &toMe)
	if toMe.Saved == "" {
		t.Fatal("the draft knows its saved card")
	}

	// A plain-language edit of the saved card is its next version.
	s.call(t, ToolSave, map[string]any{"cards": []map[string]any{{"id": "to_owner", "rules": "- 更短，一两句就停"}}, "reason": "主人说再短一点"})
	if c := s.w.proposed[1].Cards; len(c) != 1 || string(c[0].ID) != toMe.Saved || c[0].Rules != "- 更短，一两句就停" {
		t.Fatalf("edit: %+v", c)
	}
	s.w.allow(t, 1)
	// A rollback comes alone and goes to an earlier revision.
	if _, err := s.try(ToolSave, map[string]any{"rollback_to": 1, "drafts": []string{"to_owner"}, "reason": "x"}); err == nil {
		t.Fatal("rollback_to with anything else is refused")
	}
	s.call(t, ToolSave, map[string]any{"rollback_to": 1, "reason": "回到上一个版本"})
	if p := s.w.proposed[2]; p.RollbackTo != 1 || p.Base != 2 || len(p.Cards) != 0 || p.Bindings != nil {
		t.Fatalf("rollback: %+v", p)
	}
	s.w.allow(t, 2)
	s.call(t, ToolGet, map[string]any{})
	s.load(t, store.Versions, &versions)
	if len(versions) != 3 || versions[2].How != "rollback" {
		t.Fatalf("versions after rollback: %+v", versions)
	}
	// Turning the persona off keeps the cards: no bindings at all.
	s.call(t, ToolSave, map[string]any{"bindings": []any{}, "reason": "先关掉人设"})
	if p := s.w.proposed[3]; p.Bindings == nil || len(p.Bindings.Bindings) != 0 || len(p.Cards) != 0 {
		t.Fatalf("off: %+v", p)
	}
}

func TestUnboundNoteWhenBindingsClearedWithExistingCards(t *testing.T) {
	w := newWorld(t)
	w.set = wire.StyleSet{
		Revision: 2,
		Cards:    []wire.StyleCard{{ID: "tc_0000000000000099", Version: 1, Name: "旧卡", Rules: "- 旧规则", Source: "hand_written"}},
		Bindings: []wire.StyleBinding{},
	}
	w.history[2] = w.set
	s := start(t, w)
	note := s.call(t, ToolSave, map[string]any{"cards": []map[string]any{{"id": "to_owner", "name": "临时卡", "rules": "- 简短"}}, "reason": "加张新卡"})
	if len(w.proposed) != 1 || w.proposed[0].Cards[0].ID != "" {
		t.Fatalf("expected a new card proposal: %+v", w.proposed)
	}
	if !strings.Contains(note, "临时卡") || !strings.Contains(note, "绑定") {
		t.Fatalf("expected unbound note when cards exist with empty bindings:\n%s", note)
	}
	w.allow(t, 0)
	if len(w.set.Bindings) != 0 {
		t.Fatalf("clearing bindings keeps no default bindings on later new cards: %+v", w.set.Bindings)
	}
}

func TestSaveWithoutToneCardsOnTheHub(t *testing.T) {
	w := newWorld(t)
	w.noStyle = true
	s := start(t, w)
	if _, err := s.try(ToolSave, map[string]any{"drafts": []string{"to_owner"}, "reason": "x"}); err == nil || !strings.Contains(err.Error(), "style") {
		t.Fatalf("an older hub cannot save: %v", err)
	}
	if len(w.proposed) != 0 {
		t.Fatal("nothing proposed")
	}
}

func TestInterviewCardIsSavedAsHandWritten(t *testing.T) {
	s := start(t, newWorld(t))
	s.call(t, ToolSave, map[string]any{"cards": []map[string]any{{"id": "to_owner", "name": "搭档", "rules": "- 干脆利落\n- 不用表情",
		"examples": []map[string]string{{"lang": "zh", "text": "好，十点见。"}}}}, "reason": "采访写的卡"})
	p := s.w.proposed[0]
	if len(p.Cards) != 1 || p.Cards[0].Name != "搭档" || p.Cards[0].Source != "hand_written" || p.Cards[0].DefaultUse != "owner" ||
		len(p.Cards[0].Examples) != 1 || p.Cards[0].Examples[0].Lang != "zh-Hans" {
		t.Fatalf("interview card: %+v", p.Cards)
	}
}

func TestPreviewAnswersEachPromptInACleanContext(t *testing.T) {
	s := scanned(t)
	text := s.call(t, ToolPreview, map[string]any{"card": "to_owner", "compare": true})
	calls := s.w.callsLabelled("persona.preview")
	if len(calls) != 10 {
		t.Fatalf("5 prompts with and 5 without the card: %d calls", len(calls))
	}
	with, english := 0, false
	for _, c := range calls {
		if len(c.Messages) != 1 {
			t.Fatalf("a clean context is one user turn: %+v", c.Messages)
		}
		if strings.Contains(c.System, "<tone-card") {
			with++
			if !strings.Contains(c.System, "不要用表格") {
				t.Errorf("the card's rules are in the harness:\n%s", c.System)
			}
		}
		if strings.Contains(c.Messages[0].Content, "mutex") {
			english = true
		}
		if !strings.Contains(c.System, "Nova") {
			t.Errorf("the assistant's own name is used: %s", c.System)
		}
	}
	if with != 5 || !english {
		t.Fatalf("with card %d, English prompt %v", with, english)
	}
	if !strings.Contains(text, "不用卡") || !strings.Contains(text, "早报的一段") {
		t.Fatalf("side by side:\n%s", text)
	}

	// "My voice" previews both settings on the same five prompts, each with its own card.
	text = s.call(t, ToolPreview, map[string]any{"card": "as_owner"})
	out := s.w.callsLabelled("persona.preview")[10:]
	if len(out) != 10 {
		t.Fatalf("5 outward prompts for each of the two settings: %d", len(out))
	}
	prompts := map[string][]string{}
	for _, c := range out {
		tier := ""
		switch {
		case strings.Contains(c.System, "我的语气·熟人") && strings.Contains(c.System, "熟人场合写法底线") && strings.Contains(c.System, "场合：熟人"):
			tier = "familiar"
		case strings.Contains(c.System, "我的语气·正式") && strings.Contains(c.System, "正式场合写法底线") && strings.Contains(c.System, "场合：大群"):
			tier = "formal"
		default:
			t.Fatalf("a preview with neither setting's card:\n%s", c.System)
		}
		prompts[tier] = append(prompts[tier], c.Messages[0].Content)
		for _, lesson := range []string{"不加解释性或客套的尾巴", "因果不要讲得太顺", "大小写、标点和格式永远规范", "先一句结论，再列要点"} {
			if !strings.Contains(c.System, lesson) {
				t.Errorf("the outward harness lacks %q", lesson)
			}
		}
	}
	slices.Sort(prompts["familiar"])
	slices.Sort(prompts["formal"])
	if len(prompts["familiar"]) != 5 || !slices.Equal(prompts["familiar"], prompts["formal"]) {
		t.Fatalf("the same prompts for both settings: %v / %v", prompts["familiar"], prompts["formal"])
	}
	if !strings.Contains(text, "【熟人（私聊、小群）】") || !strings.Contains(text, "【正式（大群、对外）】") {
		t.Fatalf("both settings in the answer:\n%s", text)
	}
	// A plain-language edit is tried on one setting's card.
	if _, err := s.try(ToolPreview, map[string]any{"card": "as_owner", "rules": "- 很短"}); err == nil {
		t.Fatal("an edit names the one card it changes")
	}
	s.call(t, ToolPreview, map[string]any{"card": "as_owner_formal", "rules": "- 很短\n- 不用感叹号"})
	last := s.w.callsLabelled("persona.preview")[20:]
	if len(last) != 5 || !strings.Contains(last[0].System, "- 很短") || !strings.Contains(last[0].System, "场合：大群") {
		t.Fatalf("one setting's edit: %d calls", len(last))
	}
}

func TestBlindTestPerSetting(t *testing.T) {
	s := scanned(t)
	// The invented history holds out one line; a larger one holds out up to ten per setting. Invented ones here:
	// two from familiar settings, two from formal ones.
	hold := holdout{Lines: []holdLine{
		{Text: "行 我看看", Kind: "dm", Setting: "familiar", Lang: "zh", Date: "2026-12-05", Prev: "能帮忙看个东西吗"},
		{Text: "好嘞 晚点回你", Kind: "dm", Setting: "familiar", Lang: "zh", Date: "2026-12-03"},
		{Text: "收到，周四前给初版", Kind: "group", Setting: "formal", Lang: "zh", Date: "2026-12-04"},
		{Text: "Merged. The follow-up is tracked separately.", Kind: "group", Setting: "formal", Lang: "en", Date: "2026-12-02"},
	}}
	raw, _ := json.Marshal(hold)
	if err := os.WriteFile(filepath.Join(s.data, "evidence", "holdout.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.try(ToolPreview, map[string]any{"card": "to_owner", "blind": true}); err == nil {
		t.Fatal("the blind test is for my voice only")
	}
	text := s.call(t, ToolPreview, map[string]any{"card": "as_owner", "blind": true, "count": 2})
	ids := regexp.MustCompile(`bt_[0-9a-f]+`).FindAllString(text, -1)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) != 2 {
		t.Fatalf("one test per setting:\n%s", text)
	}
	realOf := map[string][]string{"familiar": {"行 我看看", "好嘞 晚点回你"}, "formal": {"收到，周四前给初版", "Merged. The follow-up is tracked separately."}}
	settings := map[string]bool{}
	for _, id := range ids {
		var bt blindTest
		s.load(t, store.Blind(id), &bt)
		settings[bt.Setting] = true
		var picks []int
		for i, it := range bt.Items {
			if it.Real {
				picks = append(picks, i+1)
				if !slices.Contains(realOf[bt.Setting], it.Text) {
					t.Errorf("%s test holds a real line from another setting: %q", bt.Setting, it.Text)
				}
			}
		}
		if len(bt.Items) != 2*len(picks) || len(picks) != 2 {
			t.Fatalf("as many generated as real: %+v", bt.Items)
		}
		res := s.call(t, ToolPreview, map[string]any{"blind_check": map[string]any{"test": id, "picks": picks}})
		if !strings.Contains(res, "100%") {
			t.Fatalf("all picked right: %s", res)
		}
		if _, err := os.Stat(filepath.Join(s.data, "blind", id+".json")); !os.IsNotExist(err) {
			t.Fatal("a checked test is removed")
		}
	}
	if !settings["familiar"] || !settings["formal"] {
		t.Fatalf("both settings tested: %v", settings)
	}
	blind := s.w.callsLabelled("persona.blind")
	familiar := 0
	for _, c := range blind {
		if strings.Contains(c.System, "场合：熟人") && strings.Contains(c.System, "我的语气·熟人") {
			familiar++
		}
	}
	if len(blind) != 4 || familiar != 2 {
		t.Fatalf("each setting's lines are written by its own card: %d calls, %d familiar", len(blind), familiar)
	}

	// A setting with fewer than two held-out lines is skipped and said so.
	hold.Lines = hold.Lines[:3]
	raw, _ = json.Marshal(hold)
	if err := os.WriteFile(filepath.Join(s.data, "evidence", "holdout.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	text = s.call(t, ToolPreview, map[string]any{"card": "as_owner", "blind": true})
	if !strings.Contains(text, "正式（大群、对外）：留出的真话不到 2 句") || len(regexp.MustCompile(`bt_[0-9a-f]+`).FindAllString(text, -1)) == 0 {
		t.Fatalf("formal skipped, familiar tested:\n%s", text)
	}
}

func TestWeeklyProposalsNeverEditSilently(t *testing.T) {
	s := scanned(t)
	s.call(t, ToolSave, map[string]any{"drafts": []string{"to_owner", "as_owner"}, "reason": "保存"})
	s.w.allow(t, 0)
	s.call(t, ToolGet, map[string]any{})
	rev := s.w.set.Revision

	// New evidence after the scan: the same new instruction on two days.
	s.w.mu.Lock()
	for i, day := range []string{"2026-12-11", "2026-12-12"} {
		s.w.msgs["conv-main"] = append(s.w.msgs["conv-main"], wire.AssistantMessage{Seq: 900 + i, At: at(day, 9), Role: "user", Text: "以后别加表情"})
	}
	s.w.mu.Unlock()
	s.pl.now = func() time.Time { return testNow.AddDate(0, 0, 7) }

	var res wire.ScheduleRunResult
	if err := s.h.Call("schedule.run", wire.ScheduleRunParams{Contribution: WeeklyJob, Run: "r1", Due: testNow, Attempt: 1, Language: "zh-Hans", TimeZone: "UTC"}, &res); err != nil {
		t.Fatal(err)
	}
	if s.w.set.Revision != rev || len(s.w.proposed) != 1 {
		t.Fatal("the weekly job changes nothing and asks nothing by itself")
	}
	list := s.call(t, ToolProposals, map[string]any{"action": "list"})
	if !strings.Contains(list, "不用表情") || !strings.Contains(list, "以后别加表情") {
		t.Fatalf("the proposal with its evidence:\n%s", list)
	}
	if strings.Contains(list, "不要用表格") {
		t.Fatalf("what the card already says is not proposed again:\n%s", list)
	}
	all := loadProposals(s.pl.st)
	if len(all.Items) != 1 {
		t.Fatalf("one proposal: %+v", all.Items)
	}
	id := all.Items[0].ID

	// Accepting asks the owner on the phone for the card's next version.
	s.call(t, ToolProposals, map[string]any{"action": "accept", "ids": []string{id}, "scope": "手机上"})
	p := s.w.proposed[1]
	var toMe cards.Draft
	s.load(t, store.Card(cards.ToOwner), &toMe)
	if len(p.Cards) != 1 || string(p.Cards[0].ID) != toMe.Saved || !strings.Contains(p.Cards[0].Rules, "不用表情（只在手机上）") ||
		!strings.Contains(p.Cards[0].Rules, "不要用表格") {
		t.Fatalf("accept: %+v", p.Cards)
	}
	if got := loadProposals(s.pl.st).Items[0]; got.Status != "accepted" {
		t.Fatalf("accepted, waiting for the phone: %+v", got)
	}
	s.w.allow(t, 1)
	s.call(t, ToolProposals, map[string]any{"action": "list"})
	if got := loadProposals(s.pl.st).Items[0]; got.Status != "applied" {
		t.Fatalf("applied once allowed: %+v", got)
	}
}

func TestDeclinedProposalStaysQuietFor30Days(t *testing.T) {
	all := proposals{}
	r := cards.Rule{Text: "不用表情"}
	if !addProposal(&all, proposal{Card: cards.ToOwner, Rule: r, Status: "pending"}, testNow) {
		t.Fatal("first time")
	}
	if addProposal(&all, proposal{Card: cards.ToOwner, Rule: r, Status: "pending"}, testNow) {
		t.Fatal("not twice while pending")
	}
	all.Items[0].Status, all.Items[0].Decided = "declined", testNow
	if addProposal(&all, proposal{Card: cards.ToOwner, Rule: r, Status: "pending"}, testNow.AddDate(0, 0, 10)) {
		t.Fatal("quiet within 30 days")
	}
	if !addProposal(&all, proposal{Card: cards.ToOwner, Rule: r, Status: "pending", LongTerm: true}, testNow.AddDate(0, 0, 10)) {
		t.Fatal("a new explicit instruction brings it back")
	}
	all.Items = all.Items[:1]
	if !addProposal(&all, proposal{Card: cards.ToOwner, Rule: r, Status: "pending"}, testNow.AddDate(0, 0, 31)) {
		t.Fatal("after 30 days it may come back")
	}
}

func TestWeeklyReadsNothingForSomeoneWhoNeverStarted(t *testing.T) {
	s := start(t, newWorld(t))
	var res wire.ScheduleRunResult
	if err := s.h.Call("schedule.run", wire.ScheduleRunParams{Contribution: WeeklyJob, Run: "r1", Due: testNow, Attempt: 1, Language: "zh-Hans", TimeZone: "UTC"}, &res); err != nil {
		t.Fatal(err)
	}
	if n := s.w.calls["assistant.messages"] + s.w.calls["kb.day"]; n != 0 {
		t.Fatalf("installing the extension reads no history on its own: %d calls", n)
	}
	if len(s.w.modelCalls) != 0 {
		t.Fatal("no model call")
	}
}

func TestPageIsReadOnly(t *testing.T) {
	s := scanned(t)
	s.call(t, ToolSave, map[string]any{"drafts": []string{"to_owner", "as_owner"}, "reason": "保存"})
	s.w.allow(t, 0)
	var raw json.RawMessage
	if err := s.h.Call("ui.render", wire.UIParams{Contribution: Page, Placement: "extension_page", Locale: "en"}, &raw); err != nil {
		t.Fatal(err)
	}
	if err := exttest.CheckView(raw, false); err != nil {
		t.Fatalf("view: %v", err)
	}
	var v wire.View
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, sec := range v.Sections {
		keys[sec.Key] = true
		for _, c := range sec.Items {
			if c.Action != nil || c.Type == "button" || c.Type == "field" {
				t.Errorf("a read-only page has no controls: %+v", c)
			}
		}
	}
	for _, k := range []string{"cards", "bindings", "versions", "drafts"} {
		if !keys[k] {
			t.Errorf("section %s missing", k)
		}
	}
	text, _ := json.Marshal(v)
	if !strings.Contains(string(text), "Current cards") || !strings.Contains(string(text), "to me") {
		t.Errorf("the page follows the caller's language: %s", text)
	}
}

func TestToolsRefuseUnknownArguments(t *testing.T) {
	s := start(t, newWorld(t))
	for _, tool := range []string{ToolGet, ToolScan, ToolPreview, ToolSave, ToolProposals} {
		if _, err := s.try(tool, map[string]any{"nope": 1}); err == nil || !strings.Contains(err.Error(), "nope") {
			t.Errorf("%s accepted an unknown field: %v", tool, err)
		}
	}
}

func TestScanStatusWhileRunning(t *testing.T) {
	old := scanWait
	scanWait = 50 * time.Millisecond
	t.Cleanup(func() { scanWait = old })
	w := newWorld(t)
	w.gate = make(chan struct{})
	s := start(t, w)
	if text := s.call(t, ToolScan, map[string]any{"action": "start"}); !strings.Contains(text, "还在整理") {
		t.Fatalf("a running scan answers with its phase: %s", text)
	}
	// Status calls while the scan counts (run with -race: the counts are published only at the end).
	for i := 0; i < 3; i++ {
		if text := s.call(t, ToolScan, map[string]any{"action": "status"}); !strings.Contains(text, "还在整理") {
			t.Fatalf("still running: %s", text)
		}
	}
	if text := s.call(t, ToolScan, map[string]any{"action": "start"}); !strings.Contains(text, "还在整理") {
		t.Fatalf("start joins the running scan: %s", text)
	}
	close(w.gate)
	scanWait = 5 * time.Second
	text := s.call(t, ToolScan, map[string]any{"action": "status"})
	if !strings.Contains(text, "完成") || !strings.Contains(text, "对我") {
		t.Fatalf("done: %s", text)
	}
	if n := len(w.callsLabelled("persona.voice")); n != 2 {
		t.Fatalf("one scan ran (one voice call per setting), not two: %d voice calls", n)
	}
}

func TestOneCardFailingKeepsTheOther(t *testing.T) {
	w := newWorld(t)
	w.kbDown = true
	s := start(t, w)
	text := s.call(t, ToolScan, map[string]any{"action": "start"})
	if !strings.Contains(text, "对我") || !strings.Contains(text, "kb_unavailable") && !strings.Contains(text, "not open") {
		t.Fatalf("to me is drafted and the failure is said: %s", text)
	}
	if d, _ := loadDraft(s.pl.st, cards.ToOwner); d == nil || len(d.Rules) == 0 {
		t.Fatal("to me is kept")
	}
	for _, k := range cards.Outward {
		if d, _ := loadDraft(s.pl.st, k); d != nil {
			t.Fatalf("no %s draft without the archive", k)
		}
	}
}

func TestAtMostThreeQuestionsOverAllCards(t *testing.T) {
	toMe := &cards.Draft{Key: cards.ToOwner, Questions: []cards.Question{{ID: "q1", Kind: "conflict"}, {ID: "q2", Kind: "conflict"}}}
	casual := &cards.Draft{Key: cards.AsOwnerCasual}
	formal := &cards.Draft{Key: cards.AsOwnerFormal}
	askQuestions([]*cards.Draft{toMe, casual, formal}, "zh-Hans", false)
	n := len(toMe.Questions) + len(casual.Questions) + len(formal.Questions)
	if n != cards.MaxQuestions || toMe.Questions[0].Kind != "conflict" || toMe.Questions[1].Kind != "conflict" {
		t.Fatalf("conflicts first, then gaps, three in all: %+v %+v %+v", toMe.Questions, casual.Questions, formal.Questions)
	}
	empty := &cards.Draft{Key: cards.AsOwnerFormal}
	askQuestions([]*cards.Draft{{Key: cards.ToOwner, Rules: []cards.Rule{{Dimension: "address"}, {Dimension: "emoji"}}}, {Key: cards.AsOwnerCasual}, empty}, "zh-Hans", false)
	if len(empty.Questions) != 1 || empty.Questions[0].ID != "gap_as_owner_formal" {
		t.Fatalf("a setting with no rule gets its gap question: %+v", empty.Questions)
	}
}

func TestWithoutInternalSourcesEverythingIsFormal(t *testing.T) {
	w := newWorld(t)
	w.config = `{}`
	s := start(t, w)
	s.call(t, ToolScan, map[string]any{"action": "start"})
	var casual, formal cards.Draft
	s.load(t, store.Card(cards.AsOwnerCasual), &casual)
	s.load(t, store.Card(cards.AsOwnerFormal), &formal)
	if len(casual.Rules) != 0 {
		t.Fatalf("nothing is known to be internal, so nothing is familiar: %+v", casual.Rules)
	}
	if len(casual.Questions) != 1 || casual.Questions[0].ID != "gap_internal_sources" || !strings.Contains(casual.Questions[0].Text, "内部的消息来源") {
		t.Fatalf("the owner is asked which sources are internal: %+v", casual.Questions)
	}
	sent := w.voiceLines(t)
	if sent["familiar"] != "" || !strings.Contains(sent["formal"], "好的我看下哈") || !strings.Contains(sent["formal"], "登录联调完了") {
		t.Fatalf("every line goes to the formal card: %v", sent)
	}
	for _, pl := range w.places {
		if pl.Signals != nil && pl.Signals.Reach != "" {
			t.Fatalf("no reach is claimed without the owner's word: %+v", *pl.Signals)
		}
	}
}

func TestSaveRefusalsInPlainWords(t *testing.T) {
	cases := map[string]string{
		"tone_busy":      "2 个保存在等确认",
		"tone_too_large": "确认卡放不下",
		"tone_invalid":   "看不见的控制字符",
		"tone_conflict":  "两条绑定会落到同一个地方",
	}
	for code, want := range cases {
		w := newWorld(t)
		w.proposeErr = &ext.Error{Code: code, Message: "invented reason"}
		s := start(t, w)
		_, err := s.try(ToolSave, map[string]any{"cards": []map[string]any{{"id": "to_owner", "rules": "- 短"}}, "reason": "x"})
		var e *ext.Error
		if !errors.As(err, &e) || e.Code != code || !strings.Contains(e.Message, want) {
			t.Errorf("%s: %v", code, err)
		}
	}
	// Two saves already waiting: the third is refused here, before the hub is asked.
	w := newWorld(t)
	s := start(t, w)
	for i := 0; i < 2; i++ {
		s.call(t, ToolSave, map[string]any{"cards": []map[string]any{{"id": "to_owner", "rules": fmt.Sprintf("- 短 %d", i)}}, "reason": "x"})
	}
	_, err := s.try(ToolSave, map[string]any{"cards": []map[string]any{{"id": "to_owner", "rules": "- 更短"}}, "reason": "x"})
	var e *ext.Error
	if !errors.As(err, &e) || e.Code != "tone_busy" || len(w.proposed) != 2 {
		t.Fatalf("a third waiting save: %v, %d proposed", err, len(w.proposed))
	}
}

func TestInvisibleCharactersAreStripped(t *testing.T) {
	s := start(t, newWorld(t))
	s.call(t, ToolSave, map[string]any{"cards": []map[string]any{{"id": "to_owner",
		"name":  "搭\u200b\u2028\u3164\n档\t",
		"rules": "\uFE0F- 短\u202e一点\u2066\u2028\u2029\n- 不用\U000E0041\U000E0100\u2800\u034F表情",
		"examples": []map[string]string{
			{"lang": "zh-Hans", "text": "好\ufeff\u3164的"},
			{"lang": "en", "text": "\u2800\u3164\u200b"},
		}}}, "reason": "x"})
	c := s.w.proposed[0].Cards[0]
	if c.Name != "搭 档" || c.Rules != "- 短一点\n- 不用表情" || len(c.Examples) != 1 || c.Examples[0].Text != "好的" {
		t.Fatalf("invisible characters stripped: %q %q %+v", c.Name, c.Rules, c.Examples)
	}
}

func TestRenameSavedCardPreservesRulesAndExamplesVerbatim(t *testing.T) {
	w := newWorld(t)
	origRules := "- 用简短句 👨‍👩‍👧 🏳️‍🌈\r\n- می‌خواهم क्‍ष"
	origExamples := []wire.StyleExample{
		{Lang: "zh-Hans", Text: "好 👨‍👩‍👧 🏳️‍🌈\r\nمی‌خواهم क्‍ष"},
	}
	w.set = wire.StyleSet{
		Revision: 1,
		Cards: []wire.StyleCard{{
			ID: "tc_0000000000000042", Version: 1, Name: "旧名字",
			Rules: origRules, Examples: origExamples, Source: "hand_written", DefaultUse: "owner",
		}},
		Bindings: []wire.StyleBinding{{Audience: "owner", Card: "tc_0000000000000042"}},
	}
	w.history[1] = w.set
	s := start(t, w)
	s.call(t, ToolSave, map[string]any{
		"cards":  []map[string]any{{"id": "tc_0000000000000042", "name": "新名字 👨‍👩‍👧"}},
		"reason": "改卡名",
	})
	if len(w.proposed) != 1 || len(w.proposed[0].Cards) != 1 {
		t.Fatalf("proposed: %+v", w.proposed)
	}
	c := w.proposed[0].Cards[0]
	if c.Name != "新名字 👨‍👩‍👧" {
		t.Fatalf("name = %q, want %q", c.Name, "新名字 👨‍👩‍👧")
	}
	if c.Rules != origRules {
		t.Fatalf("rules changed on rename:\ngot:  %q\nwant: %q", c.Rules, origRules)
	}
	if !slices.Equal(c.Examples, origExamples) {
		t.Fatalf("examples changed on rename:\ngot:  %+v\nwant: %+v", c.Examples, origExamples)
	}
}

type futureViaCaller struct {
	convs []wire.AssistantConversation
	msgs  []wire.AssistantMessage
}

func (f *futureViaCaller) Call(_ context.Context, method string, _ any, out any) error {
	switch method {
	case "assistant.conversations":
		*out.(*wire.AssistantConversationsResult) = wire.AssistantConversationsResult{Items: f.convs, Total: len(f.convs)}
		return nil
	case "assistant.messages":
		*out.(*wire.AssistantMessagesResult) = wire.AssistantMessagesResult{Messages: f.msgs}
		return nil
	default:
		return fmt.Errorf("unexpected method %s", method)
	}
}

func TestCollectToOwnerDropsUnknownVia(t *testing.T) {
	// ownerWords drops any non-empty via: voice under clean.Voice, future values under clean.Via.
	if text, why := ownerWords(wire.AssistantMessage{Text: "以后别用项目符号", Via: "delegated"}); text != "" || why != clean.Via {
		t.Fatalf("ownerWords(via=delegated) = (%q, %q), want (\"\", %q)", text, why, clean.Via)
	}
	if text, why := ownerWords(wire.AssistantMessage{Text: "以后别用项目符号", Via: wire.AssistantMessageViaVoice}); text != "" || why != clean.Voice {
		t.Fatalf("ownerWords(via=voice) = (%q, %q), want (\"\", %q)", text, why, clean.Voice)
	}

	unknownViaText := "这是一条来自未来渠道标记的改写内容，以后别用项目符号"
	fc := &futureViaCaller{
		convs: []wire.AssistantConversation{{ID: "conv-main", Main: true, Origin: "user", Updated: at("2026-12-02", 12)}},
		msgs: []wire.AssistantMessage{
			{Seq: 1, At: at("2026-12-02", 9), Role: "user", Text: "以后回答短一点"},
			{Seq: 2, At: at("2026-12-02", 10), Role: "user", Text: voiceText, Via: wire.AssistantMessageViaVoice},
			{Seq: 3, At: at("2026-12-02", 11), Role: "user", Text: unknownViaText, Via: "delegated"},
		},
	}
	s := state{hub: fc, tz: time.UTC}
	wm := watermarks{Assistant: map[string]time.Time{}}
	rep := &scanReport{}
	got, err := collectToOwner(context.Background(), s, at("2026-11-01", 0), &wm, false, rep)
	if err != nil {
		t.Fatalf("collectToOwner: %v", err)
	}
	if len(got) != 1 || got[0].Text != "以后回答短一点" {
		t.Fatalf("kept messages = %+v, want only the owner's direct message", got)
	}
	if rep.Counts["dropped_via"] != 1 || rep.Counts["dropped_voice"] != 1 {
		t.Fatalf("counts = %v, want dropped_via=1 and dropped_voice=1", rep.Counts)
	}
}

func TestConcurrentSaveHoldsPendingLock(t *testing.T) {
	w := newWorld(t)
	w.onPropose = func() { time.Sleep(25 * time.Millisecond) }
	s := start(t, w)
	const n = 5
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = s.try(ToolSave, map[string]any{
				"cards":  []map[string]any{{"id": "to_owner", "rules": fmt.Sprintf("- 规则 %d", i)}},
				"reason": fmt.Sprintf("并发保存 %d", i),
			})
		}(i)
	}
	wg.Wait()
	okCount, busyCount := 0, 0
	for _, err := range errs {
		if err == nil {
			okCount++
			continue
		}
		var e *ext.Error
		if errors.As(err, &e) && e.Code == wire.StyleErrorCodeToneBusy {
			busyCount++
		} else {
			t.Errorf("unexpected error: %v", err)
		}
	}
	if okCount != maxWaiting || busyCount != n-maxWaiting {
		t.Fatalf("ok=%d busy=%d, want ok=%d busy=%d", okCount, busyCount, maxWaiting, n-maxWaiting)
	}
	if len(w.proposed) != maxWaiting {
		t.Fatalf("hub received %d proposals, want %d", len(w.proposed), maxWaiting)
	}
	if got := len(waiting(loadPending(s.pl.st))); got != maxWaiting {
		t.Fatalf("pending store holds %d waiting saves, want %d", got, maxWaiting)
	}
}

type fakePagerCaller struct {
	calls int
}

func (f *fakePagerCaller) Call(_ context.Context, method string, _ any, out any) error {
	if method != "assistant.messages" {
		return fmt.Errorf("unexpected method %s", method)
	}
	f.calls++
	if f.calls > 10 {
		return fmt.Errorf("pager did not stop on empty page after %d calls", f.calls-1)
	}
	res := out.(*wire.AssistantMessagesResult)
	next := f.calls + 1
	if f.calls == 1 {
		*res = wire.AssistantMessagesResult{
			Messages: []wire.AssistantMessage{{Seq: 1, At: at("2026-12-01", 9), Role: "user", Text: "第一条"}},
			NextSeq:  &next,
		}
		return nil
	}
	// Empty page with an advancing next_seq: pager must stop instead of looping.
	*res = wire.AssistantMessagesResult{Messages: []wire.AssistantMessage{}, NextSeq: &next}
	return nil
}

func TestMessagesPagerStopsOnEmptyPage(t *testing.T) {
	fc := &fakePagerCaller{}
	got, err := messages(context.Background(), fc, "conv-1", at("2026-11-01", 0))
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	if fc.calls != 2 {
		t.Fatalf("calls = %d, want 2 (stop on empty page even when next_seq advances)", fc.calls)
	}
	if len(got) != 1 || got[0].Text != "第一条" {
		t.Fatalf("got %+v", got)
	}
}

func TestWeeklyAcceptPreservesSavedCardNameAndExamples(t *testing.T) {
	addWeeklyRule := func(t *testing.T, s *started) string {
		t.Helper()
		s.w.mu.Lock()
		for i, day := range []string{"2026-12-11", "2026-12-12"} {
			s.w.msgs["conv-main"] = append(s.w.msgs["conv-main"], wire.AssistantMessage{
				Seq: 900 + i, At: at(day, 9), Role: "user", Text: "以后别加表情",
			})
		}
		s.w.mu.Unlock()
		s.pl.now = func() time.Time { return testNow.AddDate(0, 0, 7) }
		var res wire.ScheduleRunResult
		if err := s.h.Call("schedule.run", wire.ScheduleRunParams{
			Contribution: WeeklyJob, Run: "r1", Due: testNow, Attempt: 1, Language: "zh-Hans", TimeZone: "UTC",
		}, &res); err != nil {
			t.Fatal(err)
		}
		all := loadProposals(s.pl.st)
		if len(all.Items) != 1 {
			t.Fatalf("expected 1 proposal, got %+v", all.Items)
		}
		return all.Items[0].ID
	}

	t.Run("after_rename_and_example_edit", func(t *testing.T) {
		s := scanned(t)
		s.call(t, ToolSave, map[string]any{"drafts": []string{"to_owner", "as_owner"}, "reason": "初始保存"})
		s.w.allow(t, 0)
		s.call(t, ToolGet, map[string]any{})
		var toMe cards.Draft
		s.load(t, store.Card(cards.ToOwner), &toMe)
		if toMe.Saved == "" {
			t.Fatal("draft did not record saved card id")
		}

		// Simulate the owner renaming the saved card and changing its examples on the hub (local draft stays stale).
		hubName := "搭档自定义 👨‍👩‍👧"
		hubExamples := []wire.StyleExample{
			{Lang: "zh-Hans", Text: "自定义例句 👨‍👩‍👧 🏳️‍🌈\r\nمی‌خواهم क्‍ष"},
		}
		s.w.mu.Lock()
		for i := range s.w.set.Cards {
			if string(s.w.set.Cards[i].ID) == toMe.Saved {
				s.w.set.Cards[i].Name = hubName
				s.w.set.Cards[i].Examples = slices.Clone(hubExamples)
			}
		}
		s.w.set.Revision++
		s.w.history[s.w.set.Revision] = s.w.set
		s.w.mu.Unlock()

		pid := addWeeklyRule(t, s)
		s.call(t, ToolProposals, map[string]any{"action": "accept", "ids": []string{pid}})
		p := s.w.proposed[len(s.w.proposed)-1]
		if len(p.Cards) != 1 || string(p.Cards[0].ID) != toMe.Saved {
			t.Fatalf("expected edit on saved card %s, got %+v", toMe.Saved, p.Cards)
		}
		c := p.Cards[0]
		if c.Name != hubName {
			t.Fatalf("weekly accept overwrote renamed card: got %q, want %q", c.Name, hubName)
		}
		if !slices.Equal(c.Examples, hubExamples) {
			t.Fatalf("weekly accept overwrote hub examples: got %+v, want %+v", c.Examples, hubExamples)
		}
		if !strings.Contains(c.Rules, "不用表情") || !strings.Contains(c.Rules, "不要用表格") {
			t.Fatalf("rules should keep hub rules and add accepted proposal: %q", c.Rules)
		}

		// Also verify personacards_save with draft key ("to_owner") resolves to the saved hub card and preserves hub fields.
		s.w.allow(t, len(s.w.proposed)-1)
		s.call(t, ToolGet, map[string]any{})
		s.call(t, ToolSave, map[string]any{
			"cards":  []map[string]any{{"id": "to_owner", "rules": "- 只要一行结论"}},
			"reason": "改规则但保留卡名和示例",
		})
		editCard := s.w.proposed[len(s.w.proposed)-1].Cards[0]
		if string(editCard.ID) != toMe.Saved || editCard.Name != hubName || !slices.Equal(editCard.Examples, hubExamples) || editCard.Rules != "- 只要一行结论" {
			t.Fatalf("personacards_save via draft key did not preserve hub fields verbatim: %+v", editCard)
		}
	})

	t.Run("after_rollback", func(t *testing.T) {
		s := scanned(t)
		s.call(t, ToolSave, map[string]any{"drafts": []string{"to_owner", "as_owner"}, "reason": "初始保存"})
		s.w.allow(t, 0)
		s.call(t, ToolGet, map[string]any{})
		var toMe cards.Draft
		s.load(t, store.Card(cards.ToOwner), &toMe)

		// Capture revision 1's hub card name and examples before editing and rolling back.
		var rev1Card wire.StyleCard
		for _, c := range s.w.set.Cards {
			if string(c.ID) == toMe.Saved {
				rev1Card = c
			}
		}

		// Revision 2: edit via draft key (mutates local draft too), then allow.
		s.call(t, ToolSave, map[string]any{
			"cards": []map[string]any{{
				"id":       "to_owner",
				"name":     "第二版名字",
				"rules":    "- 临时第二版规则",
				"examples": []map[string]string{{"lang": "zh-Hans", "text": "第二版示例"}},
			}},
			"reason": "试改第二版",
		})
		s.w.allow(t, 1)
		s.call(t, ToolGet, map[string]any{})

		// Revision 3: roll back to revision 1 on the hub (local draft still holds revision 2's edits).
		s.call(t, ToolSave, map[string]any{"rollback_to": 1, "reason": "回滚到第一版"})
		s.w.allow(t, 2)
		s.call(t, ToolGet, map[string]any{})

		// Accept a weekly proposal: hub's rolled-back name, examples and rules must win over stale local draft.
		pid := addWeeklyRule(t, s)
		s.call(t, ToolProposals, map[string]any{"action": "accept", "ids": []string{pid}})
		c := s.w.proposed[len(s.w.proposed)-1].Cards[0]
		if string(c.ID) != toMe.Saved {
			t.Fatalf("expected saved card id %s, got %q", toMe.Saved, c.ID)
		}
		if c.Name != rev1Card.Name {
			t.Fatalf("weekly accept after rollback overwrote name: got %q, want %q", c.Name, rev1Card.Name)
		}
		if !slices.Equal(c.Examples, rev1Card.Examples) {
			t.Fatalf("weekly accept after rollback overwrote examples: got %+v, want %+v", c.Examples, rev1Card.Examples)
		}
		if !strings.Contains(c.Rules, "不用表情") || !strings.Contains(c.Rules, "不要用表格") || strings.Contains(c.Rules, "临时第二版规则") {
			t.Fatalf("weekly accept after rollback used wrong rules: %q", c.Rules)
		}
	})
}

func TestSaveTimeoutAndNonBlockingReadOnlyRefresh(t *testing.T) {
	oldTimeout := saveTimeout
	saveTimeout = 500 * time.Millisecond
	t.Cleanup(func() { saveTimeout = oldTimeout })

	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)

	w := newWorld(t)
	var enteredOnce sync.Once
	w.onPropose = func() {
		enteredOnce.Do(func() { close(entered) })
		<-release
	}
	s := start(t, w)

	saveDone := make(chan error, 1)
	go func() {
		_, err := s.try(ToolSave, map[string]any{
			"cards":  []map[string]any{{"id": "to_owner", "rules": "- 简短"}},
			"reason": "测试超时",
		})
		saveDone <- err
	}()

	<-entered

	// Read-only paths must skip refreshPending via TryLock and return immediately while save holds pendingMu.
	readDone := make(chan error, 1)
	go func() {
		var raw json.RawMessage
		if err := s.h.Call("ui.render", wire.UIParams{Contribution: Page, Placement: "extension_page", Locale: "en"}, &raw); err != nil {
			readDone <- fmt.Errorf("ui.render: %w", err)
			return
		}
		if _, err := s.try(ToolGet, map[string]any{}); err != nil {
			readDone <- fmt.Errorf("personacards_get: %w", err)
			return
		}
		if _, err := s.try(ToolProposals, map[string]any{"action": "list"}); err != nil {
			readDone <- fmt.Errorf("personacards_proposals: %w", err)
			return
		}
		readDone <- nil
	}()

	select {
	case err := <-readDone:
		if err != nil {
			t.Fatalf("read-only paths failed while save in flight: %v", err)
		}
	case err := <-saveDone:
		t.Fatalf("save finished (%v) before read-only paths completed", err)
	case <-time.After(350 * time.Millisecond):
		t.Fatal("read-only paths blocked behind an in-flight save")
	}

	// The stalled save must hit saveTimeout, warn that the outcome is unknown, and release pendingMu.
	select {
	case err := <-saveDone:
		var e *ext.Error
		if !errors.As(err, &e) || e.Code != "timeout" || !strings.Contains(e.Message, "结果未知") || !strings.Contains(e.Message, "确认卡") || strings.Contains(e.Message, "没能发起保存") {
			t.Fatalf("stalled save = %v, want timeout error asking owner to check phone before retrying", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stalled save did not time out")
	}

	// After clearing the stall, pendingMu is free and a new save succeeds.
	w.mu.Lock()
	w.onPropose = nil
	w.mu.Unlock()
	unblock()
	if _, err := s.try(ToolSave, map[string]any{
		"cards":  []map[string]any{{"id": "to_owner", "rules": "- 恢复正常"}},
		"reason": "超时后再次保存",
	}); err != nil {
		t.Fatalf("save after timeout failed: %v", err)
	}
}

func TestSaveProposeDeadlineAndCancelReportUnknownOutcome(t *testing.T) {
	// Deadline exceeded on style.propose: outcome is unknown (the request may still land on the hub),
	// so the owner must be told to check their phone before retrying, not told "could not ask to save".
	oldTimeout := saveTimeout
	saveTimeout = 150 * time.Millisecond
	t.Cleanup(func() { saveTimeout = oldTimeout })

	release := make(chan struct{})
	proposeFinished := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)

	w := newWorld(t)
	w.onPropose = func() {
		<-release
		close(proposeFinished)
	}
	s := start(t, w)

	_, err := s.try(ToolSave, map[string]any{
		"cards":  []map[string]any{{"id": "to_owner", "rules": "- 简短"}},
		"reason": "测试提案超时提示",
	})
	var e *ext.Error
	if !errors.As(err, &e) || e.Code != "timeout" {
		t.Fatalf("deadline error = %v, want *ext.Error with code timeout", err)
	}
	if !strings.Contains(e.Message, "结果未知") || !strings.Contains(e.Message, "确认卡") || strings.Contains(e.Message, "没能发起保存") {
		t.Fatalf("deadline message = %q, want unknown-outcome warning asking to check phone", e.Message)
	}

	// Unblock the stalled handler and wait for it to finish so the goroutine exits cleanly.
	unblock()
	<-proposeFinished

	// Context cancellation on style.propose also reports unknown outcome (all locales).
	for _, tc := range []struct {
		lang       string
		wantSubstr string
		forbid     string
	}{
		{"zh-Hans", "结果未知", "没能发起保存"},
		{"en", "outcome is unknown", "Could not ask to save"},
		{"ja", "結果は不明", "保存を依頼できませんでした"},
	} {
		st := state{lang: i18n.Resolve(tc.lang)}
		for _, ctxErr := range []struct {
			err  error
			code string
		}{
			{context.DeadlineExceeded, "timeout"},
			{context.Canceled, "canceled"},
		} {
			got := refusal(st, fmt.Errorf("rpc: %w", ctxErr.err))
			var re *ext.Error
			if !errors.As(got, &re) || re.Code != ctxErr.code {
				t.Errorf("lang=%s err=%v: got %v, want code %s", tc.lang, ctxErr.err, got, ctxErr.code)
				continue
			}
			if !strings.Contains(re.Message, tc.wantSubstr) || strings.Contains(re.Message, tc.forbid) {
				t.Errorf("lang=%s err=%v: message = %q, want %q and not %q", tc.lang, ctxErr.err, re.Message, tc.wantSubstr, tc.forbid)
			}
		}
	}
}

func TestPreviewByDraftKeyAfterAcceptingProposal(t *testing.T) {
	s := scanned(t)
	s.call(t, ToolSave, map[string]any{"drafts": []string{"to_owner", "as_owner"}, "reason": "初始保存"})
	s.w.allow(t, 0)
	s.call(t, ToolGet, map[string]any{})

	var toMe cards.Draft
	s.load(t, store.Card(cards.ToOwner), &toMe)
	if toMe.Saved == "" {
		t.Fatal("draft did not record saved card id")
	}

	// Rename the saved card on the hub so we verify accept-by-id keeps hub fields while syncing draft rules.
	hubName := "搭档自定义"
	s.w.mu.Lock()
	for i := range s.w.set.Cards {
		if string(s.w.set.Cards[i].ID) == toMe.Saved {
			s.w.set.Cards[i].Name = hubName
		}
	}
	s.w.set.Revision++
	s.w.history[s.w.set.Revision] = s.w.set
	for i, day := range []string{"2026-12-11", "2026-12-12"} {
		s.w.msgs["conv-main"] = append(s.w.msgs["conv-main"], wire.AssistantMessage{
			Seq: 950 + i, At: at(day, 9), Role: "user", Text: "以后别加表情",
		})
	}
	s.w.mu.Unlock()

	s.pl.now = func() time.Time { return testNow.AddDate(0, 0, 7) }
	var res wire.ScheduleRunResult
	if err := s.h.Call("schedule.run", wire.ScheduleRunParams{
		Contribution: WeeklyJob, Run: "r1", Due: testNow, Attempt: 1, Language: "zh-Hans", TimeZone: "UTC",
	}, &res); err != nil {
		t.Fatal(err)
	}
	all := loadProposals(s.pl.st)
	if len(all.Items) != 1 {
		t.Fatalf("expected 1 proposal, got %+v", all.Items)
	}
	pid := all.Items[0].ID

	// A refused accept must not mutate the local draft.
	s.w.mu.Lock()
	s.w.proposeErr = &ext.Error{Code: wire.StyleErrorCodeToneBusy, Message: "busy"}
	s.w.mu.Unlock()
	if _, err := s.try(ToolProposals, map[string]any{"action": "accept", "ids": []string{pid}}); err == nil {
		t.Fatal("expected busy error on refused accept")
	}
	var afterRefusal cards.Draft
	s.load(t, store.Card(cards.ToOwner), &afterRefusal)
	if strings.Contains(afterRefusal.Text(), "不用表情") {
		t.Fatalf("refused accept should not mirror rules into local draft: %q", afterRefusal.Text())
	}

	// Now accept succeeds: targets saved card id, keeps hub name, and mirrors accepted rules into local draft.
	s.w.mu.Lock()
	s.w.proposeErr = nil
	s.w.mu.Unlock()
	s.call(t, ToolProposals, map[string]any{"action": "accept", "ids": []string{pid}})

	prop := s.w.proposed[len(s.w.proposed)-1]
	if len(prop.Cards) != 1 || string(prop.Cards[0].ID) != toMe.Saved || prop.Cards[0].Name != hubName {
		t.Fatalf("expected accept-by-id preserving hub name, got %+v", prop.Cards)
	}
	s.load(t, store.Card(cards.ToOwner), &toMe)
	if !strings.Contains(toMe.Text(), "不用表情") || !strings.Contains(toMe.Text(), "不要用表格") {
		t.Fatalf("local draft was not synced with accepted rules: %q", toMe.Text())
	}

	// Previewing by draft key ("to_owner") must send the accepted rule in every preview prompt,
	// both while the proposal is pending and after the owner allows it.
	checkPreview := func(phase string) {
		t.Helper()
		s.w.mu.Lock()
		before := len(s.w.modelCalls)
		s.w.mu.Unlock()
		s.call(t, ToolPreview, map[string]any{"card": "to_owner"})
		s.w.mu.Lock()
		calls := append([]wire.ModelCompleteParams(nil), s.w.modelCalls[before:]...)
		s.w.mu.Unlock()
		if len(calls) != len(ownerTests) {
			t.Fatalf("%s: expected %d preview calls, got %d", phase, len(ownerTests), len(calls))
		}
		for i, mc := range calls {
			if !strings.Contains(mc.System, "不用表情") || !strings.Contains(mc.System, "不要用表格") {
				t.Fatalf("%s: preview call %d system prompt missing accepted rule:\n%s", phase, i, mc.System)
			}
		}
	}

	checkPreview("pending")
	s.w.allow(t, len(s.w.proposed)-1)
	s.call(t, ToolGet, map[string]any{})
	checkPreview("applied")
}
