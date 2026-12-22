package app

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The fake hub of these tests holds an invented history: no real message, person, group, project or address.
// Every name below is made up for the tests ("Alex Example" is the owner, "Riley Sample" a colleague).

var testNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func at(day string, hour int) time.Time {
	t, err := time.Parse(time.DateOnly, day)
	if err != nil {
		panic(err)
	}
	return t.Add(time.Duration(hour) * time.Hour)
}

// Texts the owner did not type, or facts: none of them may reach a model, a draft or the evidence.
var (
	voiceText     = "以后都用英文回复我"               // a voice call passed it on (via voice)
	pastedPart    = "panic: invented failure" // the pasted part of a message
	purePasted    = "func purePastedSnippet() {}"
	copiedReply   = "这是助手上一条回复里的一长段说明文字，原样复制回来当成主人自己的话发了出去，不能算主人的风格。"
	aiLine        = "这是模型替主人代写并发出去的回复，语气很客气，辛苦了"
	aiEdited      = "这是模型写好、主人改过一点再发的回复"
	footerLine    = "周四可以提测 🤖 AI 代答"
	forwardLine   = "[转发] 一条转发来的通知全文"
	voiceMsgLine  = "[语音] 下午三点开会"
	noProvLine    = "这一天的来源核对不了"
	agentConvMsg  = "这是 /agent 会话里的话"
	unknownLine   = "周五前我把方案发出来" // from the chat whose setting is unknown
	smallTalkLine = "嗯 收到哈"      // a third day in the direct chat
)

var secrets = []string{"Alex Example", "Riley Sample", "示例项目群", "Bluebird", "me@example.com", "13800000000", "3000"}

type world struct {
	t  *testing.T
	mu sync.Mutex

	convs   []wire.AssistantConversation
	msgs    map[string][]wire.AssistantMessage
	chats   []wire.KBEntry
	days    map[string]map[string]wire.KBDayResult // chat → day → kb.day answer
	set     wire.StyleSet
	history map[int64]wire.StyleSet

	proposed   []wire.StyleProposal
	approvals  map[string]wire.StyleProposalState
	modelCalls []wire.ModelCompleteParams
	calls      map[string]int
	noStyle    bool
	gate       chan struct{} // when set, model calls wait for it to close
	kbDown     bool          // kb.list answers kb_unavailable
	config     string        // the extension's settings
	proposeErr *ext.Error    // style.propose refuses with it
	onPropose  func()        // optional hook run inside style.propose before recording
	members    map[string]int
	places     []wire.StylePlace
	gets       []wire.KBGetParams
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, msgs: map[string][]wire.AssistantMessage{}, days: map[string]map[string]wire.KBDayResult{},
		history: map[int64]wire.StyleSet{}, approvals: map[string]wire.StyleProposalState{}, calls: map[string]int{},
		// The owner says their Lark chats are all colleagues: only those can be familiar.
		config:  `{"internal_sources":["lark"]}`,
		members: map[string]int{"chat-group": 40, "chat-small": 4, "chat-unknown": 6}}
	w.set = wire.StyleSet{Revision: 0, Cards: []wire.StyleCard{}, Bindings: []wire.StyleBinding{}}
	w.history[0] = w.set
	w.convs = []wire.AssistantConversation{
		{ID: "conv-main", Title: "", Main: true, Origin: "user", Updated: at("2026-12-09", 9)},
		{ID: "conv-agent", Title: "", Origin: "lark_agent", Updated: at("2026-12-09", 9)},
	}
	seq := 0
	msg := func(conv, day string, hour int, role, text string, adjust func(*wire.AssistantMessage)) {
		seq++
		m := wire.AssistantMessage{Seq: seq, At: at(day, hour), Role: role, Text: text}
		if adjust != nil {
			adjust(&m)
		}
		w.msgs[conv] = append(w.msgs[conv], m)
	}
	reply := "好的，下面是今天的安排，一共分三部分，每部分都有详细的说明和背景，供你参考。"
	msg("conv-main", "2026-11-02", 9, "assistant", reply, nil)
	msg("conv-main", "2026-11-02", 9, "user", "太长了，说重点", nil)
	msg("conv-main", "2026-11-20", 9, "assistant", reply, nil)
	msg("conv-main", "2026-11-20", 9, "user", "又啰嗦了，太长了", nil)
	msg("conv-main", "2026-11-25", 9, "assistant", "这是一张表格……", nil)
	msg("conv-main", "2026-11-25", 9, "user", "以后别用表格，Riley Sample 看不惯", nil)
	msg("conv-main", "2026-11-28", 9, "assistant", reply, nil)
	msg("conv-main", "2026-11-28", 9, "user", "烦死了，又是这么长的废话", nil)
	msg("conv-main", "2026-11-29", 9, "user", voiceText, func(m *wire.AssistantMessage) {
		m.Via, m.Spoken = wire.AssistantMessageViaVoice, []string{"以后都用英文"}
	})
	msg("conv-main", "2026-11-30", 9, "user", "帮我看看这个报错，记住以后报错先说结论\n"+pastedPart, func(m *wire.AssistantMessage) {
		m.Pasted, m.OwnText = []string{wire.AssistantPastedKindLog}, "帮我看看这个报错，记住以后报错先说结论"
	})
	msg("conv-main", "2026-11-30", 10, "user", "```go\n"+purePasted+"\n```", func(m *wire.AssistantMessage) {
		m.Pasted = []string{wire.AssistantPastedKindCode}
	})
	msg("conv-main", "2026-12-01", 9, "assistant", copiedReply, nil)
	msg("conv-main", "2026-12-01", 9, "user", "以后注意："+copiedReply, nil)
	msg("conv-main", "2026-12-02", 9, "user", "这个总结写得好，预算 3000 那段尤其清楚", nil)
	msg("conv-agent", "2026-12-02", 9, "user", agentConvMsg+"，以后别用表格", nil)

	w.chats = []wire.KBEntry{
		{Kind: "chats", ID: "chat-dm", Name: "Riley Sample", Extra: "dm", Source: "lark", Updated: at("2026-12-05", 10), Relevance: 50},
		{Kind: "chats", ID: "chat-group", Name: "示例项目群", Extra: "group", Source: "lark", Updated: at("2026-12-04", 10), Relevance: 50},
		{Kind: "chats", ID: "chat-bot", Name: "Some bot", Extra: "bot", Source: "lark", Updated: at("2026-12-04", 10), Relevance: 10},
		// A small internal group the owner writes in often: familiar.
		{Kind: "chats", ID: "chat-small", Name: "Small team", Extra: "group", Source: "lark", Updated: at("2026-12-04", 9), Relevance: 40},
		// A chat whose setting the hub cannot resolve: its lines count as formal.
		{Kind: "chats", ID: "chat-unknown", Name: "Another group", Extra: "group", Source: "wechat", Updated: at("2026-12-06", 10), Relevance: 30},
	}
	line := func(n int, text string, adjust func(*wire.KBDayMessage)) wire.KBDayMessage {
		m := wire.KBDayMessage{N: n, Text: text}
		if adjust != nil {
			adjust(&m)
		}
		return m
	}
	ai := func(m *wire.KBDayMessage) {
		m.SentBy, m.SentLedgerID, m.Authored, m.ToneCard, m.ToneCardVersion = "assistant", 7, "model", "tc_0000000000000001", 1
	}
	aiEd := func(m *wire.KBDayMessage) {
		m.SentBy, m.SentLedgerID, m.Authored, m.ToneCard, m.ToneCardVersion = "assistant", 8, "model_edited", "tc_0000000000000001", 2
	}
	w.day("chat-dm", "2026-12-05", "2026-12-04", "", "available",
		line(1, "10:00 Riley Sample: 那份接口文档你看了吗", nil),
		line(2, "10:01 我: 看了 有两处要改 我晚点标出来", nil),
		line(3, "10:02 我: "+aiLine, ai),
		line(4, "10:03 我: "+footerLine, nil),
		line(5, "10:04 我: 好的我看下哈", nil),
	)
	w.day("chat-dm", "2026-12-04", "2026-12-03", "2026-12-05", "available",
		line(1, "20:00 我: "+smallTalkLine, nil),
	)
	w.day("chat-dm", "2026-12-03", "2026-12-01", "2026-12-04", "available",
		line(1, "09:00 Riley Sample: 明天的会还开吗", nil),
		line(2, "09:01 我: 开 改到下午了", nil),
		line(3, "09:02 我: "+aiEdited, aiEd),
		line(4, "09:03 我: "+voiceMsgLine, nil),
		line(5, "09:04 我: 行吧 我看下哈", nil),
	)
	w.day("chat-dm", "2026-12-01", "", "2026-12-03", "unavailable",
		line(1, "09:00 我: "+noProvLine, nil),
	)
	w.day("chat-group", "2026-12-04", "2026-12-02", "", "available",
		line(1, "15:00 我: 登录联调完了 支付还差回调", nil),
		line(2, "15:01 我: "+forwardLine, nil),
		line(3, "15:02 Riley Sample: 收到", nil),
		line(4, "15:03 我: Thanks, merged. Will follow up on the cache task.", nil),
		line(5, "15:04 我: 有问题打 13800000000 或者发 me@example.com 找 Alex Example", nil),
	)
	w.day("chat-small", "2026-12-04", "2026-12-03", "", "available", line(1, "09:00 我: 这个周四前搞定", nil))
	w.day("chat-small", "2026-12-03", "2026-12-02", "2026-12-04", "available", line(1, "09:00 我: 好 我来跟", nil))
	w.day("chat-small", "2026-12-02", "", "2026-12-03", "available", line(1, "09:00 我: 先这样 有问题再说", nil))
	w.day("chat-unknown", "2026-12-06", "", "", "available",
		line(1, "16:00 我: "+unknownLine, nil),
	)
	w.day("chat-group", "2026-12-02", "", "2026-12-04", "available",
		line(1, "11:00 我: 这个我晚点看 先合了", nil),
		line(2, "11:01 我: Bluebird 那边周四再说", nil),
	)
	return w
}

func (w *world) day(chat, day, prev, next, origin string, msgs ...wire.KBDayMessage) {
	if w.days[chat] == nil {
		w.days[chat] = map[string]wire.KBDayResult{}
	}
	if msgs == nil {
		msgs = []wire.KBDayMessage{}
	}
	w.days[chat][day] = wire.KBDayResult{Day: day, Messages: msgs, Prev: prev, Next: next, SentOrigin: origin}
}

func (w *world) count(method string) {
	w.mu.Lock()
	w.calls[method]++
	w.mu.Unlock()
}

// answer wires the world into the host's answers.
func (w *world) answer(h *exttest.Host) {
	h.Answer("assistant.conversations", func(raw json.RawMessage) (any, error) {
		w.count("assistant.conversations")
		return wire.AssistantConversationsResult{Items: w.convs, Total: len(w.convs)}, nil
	})
	h.Answer("assistant.messages", func(raw json.RawMessage) (any, error) {
		w.count("assistant.messages")
		var p wire.AssistantMessagesParams
		_ = json.Unmarshal(raw, &p)
		w.mu.Lock()
		defer w.mu.Unlock()
		since, _ := time.Parse(time.RFC3339, p.Since)
		out := []wire.AssistantMessage{}
		for _, m := range w.msgs[p.ID] {
			if !m.At.Before(since) {
				out = append(out, m)
			}
		}
		return wire.AssistantMessagesResult{Messages: out}, nil
	})
	h.Answer("assistant.memory", func(json.RawMessage) (any, error) {
		w.count("assistant.memory")
		return wire.AssistantMemoryResult{Entries: []wire.AssistantMemoryEntry{{Name: "dreaming.md", Size: 40, Modified: at("2026-12-01", 0),
			Content: "- 偏好：回答先给结论。Riley Sample 是同事。"}}}, nil
	})
	h.Answer("kb.owner", func(json.RawMessage) (any, error) {
		return wire.KBOwner{Name: "Alex Example", Aliases: []string{"Alex"}, Handles: []wire.KBHandle{{Kind: "email", Value: "me@example.com"}}}, nil
	})
	h.Answer("kb.list", func(raw json.RawMessage) (any, error) {
		w.count("kb.list")
		if w.kbDown {
			return nil, &ext.Error{Code: "kb_unavailable", Message: "the knowledge base is not open yet"}
		}
		var p wire.KBListParams
		_ = json.Unmarshal(raw, &p)
		switch p.Kind {
		case "chats":
			return wire.KBListResult{Items: w.chats, Tags: []string{}, Total: len(w.chats)}, nil
		case "people":
			return wire.KBListResult{Items: []wire.KBEntry{{Kind: "people", ID: "p1", Name: "Riley Sample", Updated: at("2026-12-01", 0)}}, Tags: []string{}, Total: 1}, nil
		case "projects":
			return wire.KBListResult{Items: []wire.KBEntry{{Kind: "projects", ID: "pr1", Name: "Bluebird", Updated: at("2026-12-01", 0)}}, Tags: []string{}, Total: 1}, nil
		}
		return wire.KBListResult{Items: []wire.KBEntry{}, Tags: []string{}}, nil
	})
	h.Answer("kb.day", func(raw json.RawMessage) (any, error) {
		w.count("kb.day")
		var p wire.KBDayParams
		_ = json.Unmarshal(raw, &p)
		w.mu.Lock()
		defer w.mu.Unlock()
		if d, ok := w.days[p.ID][p.Day]; ok {
			return d, nil
		}
		// A day without messages points at the newest earlier day that has some.
		prev := ""
		for d := range w.days[p.ID] {
			if d < p.Day && d > prev {
				prev = d
			}
		}
		return wire.KBDayResult{Day: p.Day, Messages: []wire.KBDayMessage{}, Prev: prev, Next: "", SentOrigin: "available"}, nil
	})
	h.Answer("kb.get", func(raw json.RawMessage) (any, error) {
		w.count("kb.get")
		var p wire.KBGetParams
		_ = json.Unmarshal(raw, &p)
		w.mu.Lock()
		w.gets = append(w.gets, p)
		w.mu.Unlock()
		members := make([]string, w.members[p.ID])
		for i := range members {
			members[i] = fmt.Sprintf("person-%d", i)
		}
		meta, _ := json.Marshal(map[string]any{"name": p.ID, "type": "group", "members": members})
		return wire.KBGetResult{Detail: wire.KBDetail{Kind: "chats", ID: p.ID, Path: "chats/" + p.ID, Meta: meta}}, nil
	})
	// style.resolve derives the setting as the hub does: only a chat known to be internal can be familiar (a direct
	// chat on 3 of the last 30 days, a group of at most 10 members on 3 days); an unknown reach is public_professional.
	h.Answer("style.resolve", func(raw json.RawMessage) (any, error) {
		w.count("style.resolve")
		var p wire.StylePlace
		_ = json.Unmarshal(raw, &p)
		w.mu.Lock()
		w.places = append(w.places, p)
		w.mu.Unlock()
		if p.Channel == "wechat" {
			return nil, &ext.Error{Code: "assistant_offline", Message: "the manager is away"}
		}
		res := wire.StyleResolution{Revision: w.set.Revision, Surface: string(p.Surface), Speaker: "as_owner", Level: "none", AssistantName: "Nova"}
		if p.Surface == "main_chat" {
			res.Speaker = "persona_to_owner"
			return res, nil
		}
		res.Audience = p.Audience
		sig := p.Signals
		if sig == nil {
			sig = &wire.StyleSignals{}
		}
		days := -1
		if sig.OwnerDays != nil {
			days = *sig.OwnerDays
		}
		switch {
		case sig.Reach != "internal":
			res.Setting = "public_professional"
		case sig.Chat == "group" && (sig.Members == nil || *sig.Members > 10):
			res.Setting = "large_group"
		case days >= 3:
			res.Setting = "familiar"
		default:
			res.Setting = "large_group"
		}
		return res, nil
	})
	h.Answer("style.current", func(raw json.RawMessage) (any, error) {
		w.count("style.current")
		var q wire.StyleCurrentQuery
		_ = json.Unmarshal(raw, &q)
		w.mu.Lock()
		defer w.mu.Unlock()
		if q.Revision == 0 {
			return w.set, nil
		}
		s, ok := w.history[q.Revision]
		if !ok {
			return nil, fmt.Errorf("no revision %d", q.Revision)
		}
		return s, nil
	})
	h.Answer("style.propose", func(raw json.RawMessage) (any, error) {
		w.count("style.propose")
		w.mu.Lock()
		onPropose := w.onPropose
		proposeErr := w.proposeErr
		w.mu.Unlock()
		if onPropose != nil {
			onPropose()
		}
		if proposeErr != nil {
			return nil, proposeErr
		}
		var p wire.StyleProposal
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := checkFakeProposalCards(p.Cards); err != nil {
			return nil, err
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		w.proposed = append(w.proposed, p)
		id := fmt.Sprintf("ix_tone_proposal_%d", len(w.proposed))
		w.approvals[id] = "pending"
		return wire.StyleProposalStatus{ApprovalID: wire.StyleApprovalID(id), Status: "pending"}, nil
	})
	h.Answer("style.proposal", func(raw json.RawMessage) (any, error) {
		w.count("style.proposal")
		var q wire.StyleProposalQuery
		_ = json.Unmarshal(raw, &q)
		w.mu.Lock()
		defer w.mu.Unlock()
		st, ok := w.approvals[string(q.ApprovalID)]
		if !ok {
			return nil, &ext.Error{Code: "not_found", Message: "no such approval"}
		}
		res := wire.StyleProposalStatus{ApprovalID: q.ApprovalID, Status: st}
		if st == "applied" {
			res.Revision = w.set.Revision
		}
		return res, nil
	})
	h.Answer("model.complete", func(raw json.RawMessage) (any, error) {
		var p wire.ModelCompleteParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		w.mu.Lock()
		w.modelCalls = append(w.modelCalls, p)
		gate := w.gate
		w.mu.Unlock()
		if gate != nil {
			<-gate
		}
		return fakeModel(w.t, p)
	})
}

// allow answers the owner's confirmation: the proposal's change becomes the next revision.
func (w *world) allow(t *testing.T, i int) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.proposed[i]
	next := wire.StyleSet{Revision: w.set.Revision + 1, At: testNow, Cards: append([]wire.StyleCard{}, w.set.Cards...), Bindings: append([]wire.StyleBinding{}, w.set.Bindings...)}
	if p.RollbackTo > 0 {
		old := w.history[p.RollbackTo]
		next.Cards, next.Bindings = old.Cards, old.Bindings
	}
	for _, c := range p.Cards {
		found := false
		for j, old := range next.Cards {
			if old.ID == c.ID && c.ID != "" {
				next.Cards[j] = wire.StyleCard{ID: c.ID, Version: old.Version + 1, Name: c.Name, Rules: c.Rules, Examples: c.Examples, Source: c.Source, DefaultUse: c.DefaultUse}
				found = true
			}
		}
		if !found {
			id := wire.StyleCardID(fmt.Sprintf("tc_%016x", len(next.Cards)+1))
			next.Cards = append(next.Cards, wire.StyleCard{ID: id, Version: 1, Name: c.Name, Rules: c.Rules, Examples: c.Examples, Source: c.Source, DefaultUse: c.DefaultUse})
		}
	}
	if p.Bindings != nil {
		next.Bindings = p.Bindings.Bindings
	} else if len(w.set.Bindings) == 0 && len(w.set.Cards) == 0 && len(next.Cards) > 0 {
		for _, c := range next.Cards {
			switch c.DefaultUse {
			case "owner":
				next.Bindings = append(next.Bindings, wire.StyleBinding{Audience: "owner", Card: c.ID})
			case "outward":
				for _, s := range []wire.StyleSetting{"familiar", "large_group", "public_professional"} {
					next.Bindings = append(next.Bindings, wire.StyleBinding{Setting: s, Card: c.ID})
				}
			case "outward_casual":
				next.Bindings = append(next.Bindings, wire.StyleBinding{Setting: "familiar", Card: c.ID})
			case "outward_formal":
				for _, s := range []wire.StyleSetting{"large_group", "public_professional"} {
					next.Bindings = append(next.Bindings, wire.StyleBinding{Setting: s, Card: c.ID})
				}
			}
		}
		next.Bindings = append(next.Bindings, wire.StyleBinding{Audience: "agent"})
	}
	w.set = next
	w.history[next.Revision] = next
	w.approvals[fmt.Sprintf("ix_tone_proposal_%d", i+1)] = "applied"
}

// modelInputs is everything the models were sent, for leak checks.
func (w *world) modelInputs() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var b strings.Builder
	for _, p := range w.modelCalls {
		b.WriteString(p.System)
		for _, m := range p.Messages {
			b.WriteString(m.Content)
		}
	}
	return b.String()
}

// ownerInputs are the owner's words the models were sent: classify's "said", group's statements, voice's lines.
func (w *world) ownerInputs(t *testing.T) string {
	var b strings.Builder
	for _, p := range w.callsLabelled("persona.classify") {
		var in []classifyIn
		_ = json.Unmarshal([]byte(p.Messages[0].Content), &in)
		for _, c := range in {
			b.WriteString(c.Said + "\n")
		}
	}
	for _, p := range w.callsLabelled("persona.group") {
		var in struct {
			Statements []groupIn `json:"statements"`
		}
		_ = json.Unmarshal([]byte(p.Messages[0].Content), &in)
		for _, c := range in.Statements {
			b.WriteString(c.Said + "\n")
		}
	}
	for _, p := range w.callsLabelled("persona.voice") {
		var in struct {
			Messages []sampleIn `json:"messages"`
		}
		_ = json.Unmarshal([]byte(p.Messages[0].Content), &in)
		for _, c := range in.Messages {
			b.WriteString(c.Text + "\n")
		}
	}
	if b.Len() == 0 {
		t.Fatal("no owner input reached a model")
	}
	return b.String()
}

// voiceLines are the lines each setting's voice call was sent, by setting.
func (w *world) voiceLines(t *testing.T) map[string]string {
	out := map[string]string{}
	for _, p := range w.callsLabelled("persona.voice") {
		var in struct {
			Setting  string     `json:"setting"`
			Messages []sampleIn `json:"messages"`
		}
		if err := json.Unmarshal([]byte(p.Messages[0].Content), &in); err != nil {
			t.Fatal(err)
		}
		for _, m := range in.Messages {
			out[in.Setting] += m.Text + "\n"
		}
	}
	return out
}

func (w *world) callsLabelled(label string) []wire.ModelCompleteParams {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []wire.ModelCompleteParams
	for _, p := range w.modelCalls {
		if p.Label == label {
			out = append(out, p)
		}
	}
	return out
}

// started is a program on a fake hub with a data directory the test can read.
type started struct {
	h    *exttest.Host
	w    *world
	pl   *Plugin
	data string
}

func manifestBytes(t testing.TB) []byte {
	raw, err := os.ReadFile(filepath.Join("..", "..", "persona-extension.json"))
	if err != nil {
		t.Fatal(err)
	}
	return pluginkit.PackagedManifest(raw)
}

// manifestVersion is the version m declares, the one the program answers initialize with in production (main.go).
func manifestVersion(t testing.TB, m []byte) string {
	var v struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(m, &v); err != nil || v.Version == "" {
		t.Fatalf("manifest version: %v", err)
	}
	return v.Version
}

func start(t *testing.T, w *world, adjust ...func(*wire.InitializeParams)) *started {
	t.Helper()
	m := manifestBytes(t)
	pl := New(log.New(testWriter{t}, "", 0))
	pl.now = func() time.Time { return testNow }
	data := t.TempDir()
	h := exttest.StartWith(t, m, exttest.Serve(t, Program(manifestVersion(t, m), m, pl)), func(p *wire.InitializeParams) {
		p.Extension.DataDir, p.Plugin.DataDir = data, data
		p.Hub.Locale = "zh-Hans"
		p.Config = json.RawMessage(w.config)
		if w.noStyle {
			p.Hub.Capabilities = nil
		}
		for _, a := range adjust {
			a(p)
		}
	})
	w.answer(h)
	return &started{h: h, w: w, pl: pl, data: data}
}

type testWriter struct{ t *testing.T }

func (tw testWriter) Write(b []byte) (int, error) {
	tw.t.Log(strings.TrimSpace(string(b)))
	return len(b), nil
}

// call runs a tool and returns its text, failing on an error.
func (s *started) call(t *testing.T, tool string, args any) string {
	t.Helper()
	text, err := s.try(tool, args)
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return text
}

func (s *started) try(tool string, args any) (string, error) {
	raw, _ := json.Marshal(args)
	var res wire.MCPToolCallResult
	err := s.h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: wire.MCPToolName(tool), Args: wire.MCPToolArguments(raw)}, &res)
	return res.Text, err
}

func (s *started) load(t *testing.T, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.data, filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func (s *started) file(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.data, filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return string(raw)
}

// corePlain is a verbatim copy of core plain() from nwverse/persona commit b02ec7bf,
// server/internal/assistant/tonecard/tonecardadapt/tonecardadapt.go:249-271.
func corePlain(s string, lines bool) bool {
	if !utf8.ValidString(s) {
		return false
	}
	prev := rune(-1)
	for _, r := range s {
		switch {
		case lines && (r == '\n' || r == '\t' || r == '\r'):
		case unicode.IsControl(r), unicode.In(r, unicode.Zl, unicode.Zp), r >= 0xE0100 && r <= 0xE01EF:
			return false
		case r == 0x034F, r == 0x115F, r == 0x1160, r == 0x17B4, r == 0x17B5, r == 0x2800, r == 0x3164, r == 0xFFA0:
			return false
		case unicode.Is(unicode.Variation_Selector, r):
			if prev < 0 || unicode.Is(unicode.Variation_Selector, prev) || unicode.IsSpace(prev) || unicode.IsControl(prev) {
				return false
			}
		case unicode.Is(unicode.Cf, r) && r != 0x200C && r != 0x200D:
			return false
		}
		prev = r
	}
	return true
}

// checkFakeProposalCards enforces core's tone_invalid text and limit checks on proposed cards.
func checkFakeProposalCards(cs []wire.StyleCardDraft) error {
	for _, c := range cs {
		switch {
		case strings.TrimSpace(c.Name) == "", utf8.RuneCountInString(c.Name) > cards.MaxNameRunes, !corePlain(c.Name, false):
			return &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "invalid card name"}
		case strings.TrimSpace(c.Rules) == "", utf8.RuneCountInString(c.Rules) > cards.MaxRulesRunes, !corePlain(c.Rules, true):
			return &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "invalid card rules"}
		case len(c.Examples) > cards.MaxExamples:
			return &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "too many examples"}
		}
		for _, e := range c.Examples {
			if strings.TrimSpace(e.Text) == "" || utf8.RuneCountInString(e.Text) > cards.MaxExampleRunes || !corePlain(e.Text, true) {
				return &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "invalid example text"}
			}
		}
	}
	return nil
}
