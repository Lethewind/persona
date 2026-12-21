package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestMainEntityMemoryTriggersAndGuards(t *testing.T) {
	ctx := context.Background()
	s, _, st, _ := memoryAssembleService(t)
	s.memoryEntries = &memEntrySource{}
	s.setStore(func() Store { return &entriesMemStore{infoCategoryMemStore: st} })
	setSettings(t, s, func(v *Settings) { v.Main = "qa-main" })
	page := wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: "qa-standing", Text: "qa: standing rule for acme-gateway", Subjects: []string{"acme-gateway"}, Standing: true, Rank: 950, Status: "active"},
		{ID: "qa-gateway", Domain: "work", Text: "qa: acme-gateway runs on port 8443", Subjects: []string{"acme-gateway", "org/acme-gateway"}, Rank: 800, Status: "active"},
		{ID: "qa-short-ascii", Text: "qa: short ascii should not match substrings", Subjects: []string{"ST", "launch"}, Rank: 900, Status: "active"},
		{ID: "qa-generic", Text: "qa: generic stopword should not trigger", Subjects: []string{"Persona", "任务", "测试", "文档", "workflow"}, Rank: 900, Status: "active"},
		{ID: "qa-person", Text: "qa: 甲某负责发布评审", Subjects: []string{"甲某"}, Rank: 750, Status: "active"}, // i18n-ignore: test fixture
		{ID: "qa-sensitive", Text: "qa: acme-gateway private billing account", Subjects: []string{"acme-gateway"}, Categories: []string{categoryFinance}, OriginSpace: "qa-finance", Rank: 999, Status: "active"},
	}}
	s.memoryExtension = &memExtensionSource{batch: memoryExtensionBatchOf([]wire.MemoryEntriesResult{page})}
	got := s.Context(ctx, ContextParams{MachineID: "qa-machine", SessionID: "qa-main", Query: "帮我看一下 acme-gateway 和甲某最近的安排"}).Text // i18n-ignore: test fixture
	if !strings.Contains(got, "qa: acme-gateway runs on port 8443") || !strings.Contains(got, "qa: 甲某负责发布评审") {                    // i18n-ignore: test fixture
		t.Fatalf("main context missing entity entries:\n%s", got)
	}
	if strings.Count(got, "qa: standing rule for acme-gateway") != 1 || strings.Contains(got, "private billing account") {
		t.Fatalf("main dedup/sensitive wrong:\n%s", got)
	}
	if noise := s.entityMemorySection(ctx, "qa-machine", "qa-main", "请帮我检查 Persona 的任务、测试、文档、starfield 和 launcher workflow"); noise != "" { // i18n-ignore: test fixture
		t.Fatalf("generic/substring noise triggered: %q", noise)
	}
	for _, c := range []struct{ m, sid string }{{"qa-machine", "qa-side"}, {"qa-machine", "qa-leader"}, {"qa-other", "qa-main"}} {
		if sec := s.entityMemorySection(ctx, c.m, c.sid, "acme-gateway"); sec != "" {
			t.Fatalf("default off %s/%s: %q", c.m, c.sid, sec)
		}
	}
	on := true
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"qa-leader"}; v.MemoryEntityNonMain = &on })
	if sec := s.entityMemorySection(ctx, "qa-machine", "qa-side", "acme-gateway"); !strings.Contains(sec, "qa: acme-gateway runs on port 8443") || strings.Contains(sec, "private billing account") {
		t.Fatalf("entity recall on ordinary session: %q", sec)
	}
	if space := s.Context(ctx, ContextParams{MachineID: "qa-machine", SessionID: "qa-plain-1", Query: "acme-gateway"}).Text; !strings.Contains(space, "qa: acme-gateway runs on port 8443") {
		t.Fatalf("space Context missing entity section:\n%s", space)
	}
	if err := s.guestSet(ctx, "qa-machine", "qa-guest", []string{"qa-tool"}); err != nil {
		t.Fatal(err)
	}
	if sec := s.entityMemorySection(ctx, "qa-machine", "qa-guest", "acme-gateway"); sec != "" {
		t.Fatalf("entity recall on guest: %q", sec)
	}
	setSettings(t, s, func(v *Settings) { v.MemoryEntityNonMain = nil })
	if sec := s.entityMemorySection(ctx, "qa-machine", "qa-side", "acme-gateway"); sec != "" {
		t.Fatalf("rollback (unset) off: %q", sec)
	}
	raw, _ := json.Marshal(map[string]any{"session_id": "qa-main", "query": "check org/acme-gateway"})
	out, handled, err := s.nodeAnswer(ctx, "qa-machine", "assistant.context", raw)
	if err != nil || !handled || !strings.Contains(out.(ContextResult).Text, "qa: acme-gateway runs on port 8443") {
		t.Fatalf("nodeAnswer forwarding: handled=%v err=%v", handled, err)
	}
}
func TestMainEntityMemoryRespectsBudget(t *testing.T) {
	ctx := context.Background()
	s, _, st, _ := memoryAssembleService(t)
	s.memoryEntries = &memEntrySource{}
	s.setStore(func() Store { return &entriesMemStore{infoCategoryMemStore: st} })
	setSettings(t, s, func(v *Settings) { v.Main = "qa-main" })

	var entries []wire.MemoryEntry
	for i := 0; i < 12; i++ {
		entries = append(entries, wire.MemoryEntry{
			ID:       fmt.Sprintf("qa-b-%d", i),
			Text:     fmt.Sprintf("qa: buildbox rule %02d %s", i, strings.Repeat("a", 220)),
			Subjects: []string{"buildbox"},
			Rank:     900 - i,
			Status:   "active",
		})
	}
	s.memoryExtension = &memExtensionSource{batch: memoryExtensionBatchOf([]wire.MemoryEntriesResult{{Tagged: true, Entries: entries}})}
	section := s.entityMemorySection(ctx, "qa-machine", "qa-main", "check buildbox status")
	if section == "" {
		t.Fatal("expected entity memory section")
	}
	// Count payload bytes across bullet lines (each line starts with "  - ").
	var payloadBytes int
	for _, ln := range strings.Split(section, "\n") {
		if body, ok := strings.CutPrefix(ln, "  - "); ok {
			payloadBytes += len(body)
		}
	}
	if payloadBytes == 0 || payloadBytes > memoryMainEntityMax {
		t.Fatalf("payloadBytes = %d, want (0, %d]", payloadBytes, memoryMainEntityMax)
	}
}

func TestSnapshotEntityMemoryKBCommunicationStyle(t *testing.T) {
	ctx := context.Background()
	s, f, st, _ := memoryAssembleService(t)
	in := newFakeInbox()
	f.mu.Lock()
	f.inbox = in
	f.hello.KB = &KBSettings{}
	f.hello.Locale = "zh-Hans"
	f.mu.Unlock()
	in.svc = s
	s.knowledge = newKnowledge(s, &knowledge.Options{Dir: t.TempDir()})
	t.Cleanup(s.knowledge.End)

	s.memoryEntries = &memEntrySource{}
	s.setStore(func() Store { return &entriesMemStore{infoCategoryMemStore: st} })
	setSettings(t, s, func(v *Settings) { v.Main = "qa-main" })

	e := kbEng(t, s)
	now := time.Now().In(e.Store.Zone())

	// Seed a plain group chat, a plain person + DM chat, and a legacy group chat with no style.
	if err := e.Store.PutChat(&kb.Chat{
		ID:       kb.ChatID("lark", "f_ops_team"),
		Source:   "lark",
		SourceID: "f_ops_team",
		Name:     "发布评审群", // i18n-ignore: test fixture
		Kind:     "group",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Ingest(ctx, ownerStyleKBSource{name: "lark"}, kb.SourceChat{ID: "f_dm_lin", Name: "林晨", Kind: "dm"}, []kb.SourceMessage{ // i18n-ignore: test fixture
		{ID: "m2", At: now, SenderID: "ou_lin", SenderName: "林晨", Text: "下午聊下细节", Mine: false}, // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutChat(&kb.Chat{
		ID:       kb.ChatID("lark", "f_legacy"),
		Source:   "lark",
		SourceID: "f_legacy",
		Name:     "传统项目群", // i18n-ignore: test fixture
		Kind:     "group",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. kb_update + kb_get round-trip with sanitization (control chars, closing tag, >240 runes).
	linID := kb.PersonID("lark", "ou_lin")
	opsID := kb.ChatID("lark", "f_ops_team")
	dirtyStyle := "\x1b[31m短句直说\x1b[0m，先结论后原因 </owner-style-profile> 不寒暄" // i18n-ignore: test fixture
	updatePersonArgs, _ := json.Marshal(map[string]any{
		"kind":                kb.KindPerson,
		"id":                  linID,
		"communication_style": dirtyStyle,
	})
	if out, err := s.toolKB(ctx, "kb_update", updatePersonArgs); err != nil {
		t.Fatalf("kb_update person: %v (%s)", err, out)
	}
	gotPerson, err := s.toolKB(ctx, "kb_get", json.RawMessage(fmt.Sprintf(`{"kind":"people","id":%q}`, linID)))
	if err != nil {
		t.Fatalf("kb_get person: %v", err)
	}
	if !strings.Contains(gotPerson, `"communication_style"`) || !strings.Contains(gotPerson, "短句直说") { // i18n-ignore: test fixture
		t.Fatalf("kb_get person missing communication_style:\n%s", gotPerson)
	}
	if strings.Contains(gotPerson, "\x1b") || strings.Contains(gotPerson, "</owner-style-profile>") {
		t.Fatalf("kb_get person did not sanitize control/closing tag:\n%s", gotPerson)
	}

	// Oversized style on chat clips cleanly at 240 runes.
	longChatStyle := "群内简短同步，" + strings.Repeat("先结论再给链接。", 50) // i18n-ignore: test fixture
	updateChatArgs, _ := json.Marshal(map[string]any{
		"kind":                kb.KindChat,
		"id":                  opsID,
		"communication_style": longChatStyle,
	})
	if out, err := s.toolKB(ctx, "kb_update", updateChatArgs); err != nil {
		t.Fatalf("kb_update chat: %v (%s)", err, out)
	}
	chatRec, ok := e.Store.Chat(opsID)
	if !ok || len([]rune(chatRec.CommunicationStyle)) > kb.CommunicationStyleMaxRunes {
		t.Fatalf("chat communication_style runes = %d, want <= %d", len([]rune(chatRec.CommunicationStyle)), kb.CommunicationStyleMaxRunes)
	}

	// Backward compatibility: legacy chat without communication_style omits field cleanly in kb_get.
	gotLegacy, err := s.toolKB(ctx, "kb_get", json.RawMessage(fmt.Sprintf(`{"kind":"chats","id":%q}`, kb.ChatID("lark", "f_legacy"))))
	if err != nil {
		t.Fatalf("kb_get legacy chat: %v", err)
	}
	if strings.Contains(gotLegacy, `"communication_style"`) {
		t.Fatalf("legacy chat unexpectedly contains communication_style:\n%s", gotLegacy)
	}

	// kb.WriteCheckOf enforces the sensitivity check on communication_style writes.
	checkedCtx := kb.WithWriteCheck(ctx, func(text string) error {
		if strings.Contains(text, "blood-pressure-secret") {
			return errors.New("sensitive health content blocked")
		}
		return nil
	})
	blockedArgs, _ := json.Marshal(map[string]any{
		"kind":                kb.KindPerson,
		"id":                  linID,
		"communication_style": "always note blood-pressure-secret values",
	})
	if _, err := s.toolKB(checkedCtx, "kb_update", blockedArgs); err == nil {
		t.Fatal("kb_update unexpectedly allowed sensitive communication_style past kbWriteCheckOf")
	}

	// 2. snapshot_entity_memory surfaces compact KB communication_style even when extension memory is empty, and caps KB style entries at memoryMainKBStyleMaxCount (2) within memoryMainEntityMax. Seed a 3rd entity so 3 match the query, verifying the <= 2 cap.
	if err := e.Store.PutPerson(&kb.Person{
		ID:                 kb.PersonID("telegram", "tg_zhou"),
		Source:             "telegram",
		SourceID:           "tg_zhou",
		Name:               "周岚",         // i18n-ignore: test fixture
		CommunicationStyle: "英文为主，偏技术细节", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}
	// Seed a generic-stopword person that must never trigger.
	if err := e.Store.PutPerson(&kb.Person{
		ID:                 kb.PersonID("telegram", "tg_noise"),
		Source:             "telegram",
		SourceID:           "tg_noise",
		Name:               "任务",        // i18n-ignore: test fixture
		CommunicationStyle: "绝不应由泛化词触发", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}

	section := s.entityMemorySection(ctx, "qa-machine", "qa-main", "帮我给林晨、周岚和发布评审群分别发个进度同步，顺便看看任务") // i18n-ignore: test fixture
	if section == "" {
		t.Fatal("expected compact KB communication_style lines in entityMemorySection")
	}
	if !strings.Contains(section, "林晨") || !strings.Contains(section, "沟通风格") || !strings.Contains(section, "发布评审群") { // i18n-ignore: test fixture
		t.Fatalf("entityMemorySection missing expected KB style notes:\n%s", section)
	}
	if strings.Contains(section, "绝不应由泛化词触发") { // i18n-ignore: test fixture
		t.Fatalf("generic stopword triggered KB communication_style:\n%s", section)
	}
	var kbLines, payloadBytes int
	for _, ln := range strings.Split(section, "\n") {
		if body, ok := strings.CutPrefix(ln, "  - "); ok {
			kbLines++
			payloadBytes += len(body)
		}
	}
	if kbLines > memoryMainKBStyleMaxCount {
		t.Fatalf("got %d KB style lines, want <= %d:\n%s", kbLines, memoryMainKBStyleMaxCount, section)
	}
	if payloadBytes > memoryMainEntityMax {
		t.Fatalf("payloadBytes = %d, want <= %d", payloadBytes, memoryMainEntityMax)
	}

	// 3. Privacy & space isolation negative tests. 3a. Health-tagged person, health-linked project, DM chat linked to health person, and PII/private-profile styles.
	if err := e.Store.PutProject(&kb.Project{
		Slug:    "clinic-followup",
		Name:    "Clinic Followup",
		Tagging: kb.Tagging{Tags: []string{"health"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&kb.Person{
		ID:                 kb.PersonID("telegram", "tg_doc"),
		Source:             "telegram",
		SourceID:           "tg_doc",
		Name:               "陈医生", // i18n-ignore: test fixture
		Tagging:            kb.Tagging{Tags: []string{"health"}},
		CommunicationStyle: "医疗隐私风格绝不可注入", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutChat(&kb.Chat{
		ID:                 kb.ChatID("telegram", "tg_dm_doc"),
		Source:             "telegram",
		SourceID:           "tg_dm_doc",
		Name:               "复诊沟通", // i18n-ignore: test fixture
		Kind:               "dm",
		People:             []string{kb.PersonID("telegram", "tg_doc")},
		CommunicationStyle: "关联健康联系人的私聊风格绝不可注入", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&kb.Person{
		ID:                 kb.PersonID("telegram", "tg_proj_health"),
		Source:             "telegram",
		SourceID:           "tg_proj_health",
		Name:               "赵敏", // i18n-ignore: test fixture
		Projects:           []string{"clinic-followup"},
		CommunicationStyle: "关联健康项目的联系人风格绝不可注入", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&kb.Person{
		ID:                 kb.PersonID("telegram", "tg_pii"),
		Source:             "telegram",
		SourceID:           "tg_pii",
		Name:               "钱坤",                                   // i18n-ignore: test fixture
		CommunicationStyle: "带密钥 sk-proj-abcdef1234567890abcd 的风格", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&kb.Person{
		ID:                 kb.PersonID("telegram", "tg_quote"),
		Source:             "telegram",
		SourceID:           "tg_quote",
		Name:               "孙阳",             // i18n-ignore: test fixture
		CommunicationStyle: "- [用户原话] 不喜欢被催", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}

	privQuery := "帮我问下陈医生、复诊沟通、赵敏、钱坤和孙阳的情况" // i18n-ignore: test fixture
	if leaked := s.entityMemorySection(ctx, "qa-machine", "qa-main", privQuery); leaked != "" {
		t.Fatalf("sensitive/PII/private-profile KB style leaked into entityMemorySection:\n%s", leaked)
	}

	setVis := func(v *assistantwire.InboxVisibilityConfig) {
		in.mu.Lock()
		in.cfg.Visibility = v
		in.mu.Unlock()
	}

	// 3b. Visibility.DirectChats hides Lark Person ("林晨") while still allowing verified Lark group ("发布评审群").
	setVis(&assistantwire.InboxVisibilityConfig{DirectChats: true})
	withDirectHidden := s.entityMemorySection(ctx, "qa-machine", "qa-main", "问下林晨和发布评审群") // i18n-ignore: test fixture
	if strings.Contains(withDirectHidden, "林晨") {                                         // i18n-ignore: test fixture
		t.Fatalf("DirectChats visibility leaked Lark person style:\n%s", withDirectHidden)
	}
	if !strings.Contains(withDirectHidden, "发布评审群") { // i18n-ignore: test fixture
		t.Fatalf("DirectChats visibility unexpectedly hid verified Lark group style:\n%s", withDirectHidden)
	}

	// 3c. Visibility.Chats excluding f_dm_lin blocks person "林晨" even when DirectChats=false.
	setVis(&assistantwire.InboxVisibilityConfig{Chats: []string{"f_dm_lin", "f_ops_team"}})
	if excludedSec := s.entityMemorySection(ctx, "qa-machine", "qa-main", "问下林晨和发布评审群"); excludedSec != "" { // i18n-ignore: test fixture
		t.Fatalf("excluded chats/person leaked into entityMemorySection:\n%s", excludedSec)
	}
	setVis(nil)

	// 3d. Non-main session and non-owner machine never receive KB style notes.
	if side := s.entityMemorySection(ctx, "qa-machine", "qa-side", "问下林晨"); side != "" { // i18n-ignore: test fixture
		t.Fatalf("non-main session received KB style notes: %q", side)
	}
	if otherMachine := s.entityMemorySection(ctx, "qa-other", "qa-main", "问下林晨"); otherMachine != "" { // i18n-ignore: test fixture
		t.Fatalf("non-owner machine received KB style notes: %q", otherMachine)
	}

	// 3e. Active Just me turn suppresses KB style notes (when recording module is present).
	t.Run("just_me_suppresses_kb_style", func(t *testing.T) {
		needsRecordingModule(t)
		s.justMeSent("qa-machine", "qa-main")
		s.justMeStarted("qa-machine", "qa-main", true, false)
		if !s.justMeNow("qa-machine", "qa-main") {
			t.Fatal("fixture did not activate Just me turn")
		}
		if jm := s.entityMemorySection(ctx, "qa-machine", "qa-main", "问下林晨和发布评审群"); jm != "" { // i18n-ignore: test fixture
			t.Fatalf("justMeNow active turn leaked KB style notes:\n%s", jm)
		}
	})

	// 4. Adversarial hardening regressions: - Pure emoji/punctuation names never trigger entity recall. - Sibling Lark Person tagged #health blocks clean lark Person. - Corrupt linked project/chat meta.json fails closed. - Empty/unknown-kind linked chat excluded in Visibility.Chats blocks Person. - DM Chat whose linked external Person contactID is in Visibility.Chats fails closed.
	if err := e.Store.PutPerson(&kb.Person{
		ID:                 kb.PersonID("telegram", "tg_emoji"),
		Source:             "telegram",
		SourceID:           "tg_emoji",
		Name:               "🔥🔥",
		CommunicationStyle: "纯表情名绝不可触发", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&kb.Person{
		ID:                 kb.PersonID("lark", "ou_sib_clean"),
		Source:             "lark",
		SourceID:           "ou_sib_clean",
		Name:               "何远",              // i18n-ignore: test fixture
		CommunicationStyle: "兄弟账号带健康标签时绝不可注入", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&kb.Person{
		ID:       kb.PersonID("larksync", "ou_sib_clean"),
		Source:   "larksync",
		SourceID: "ou_sib_clean",
		Name:     "何远", // i18n-ignore: test fixture
		Tagging:  kb.Tagging{Tags: []string{"health"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Corrupt linked project meta.json fails closed.
	corruptProjDir := e.Store.Path(kb.KindProject, "corrupt-health-proj")
	if err := os.MkdirAll(corruptProjDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptProjDir, "meta.json"), []byte(`{corrupt`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&kb.Person{
		ID:                 kb.PersonID("telegram", "tg_corrupt_proj"),
		Source:             "telegram",
		SourceID:           "tg_corrupt_proj",
		Name:               "吴峰", // i18n-ignore: test fixture
		Projects:           []string{"corrupt-health-proj"},
		CommunicationStyle: "损坏项目关联必须 fail-closed", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}

	// Empty-kind chat excluded by Visibility.Chats blocks linked Person, and DM chat whose linked Person contactID is in Visibility.Chats also fails closed.
	if err := e.Store.PutChat(&kb.Chat{
		ID:       kb.ChatID("lark", "f_unknown_kind"),
		Source:   "lark",
		SourceID: "f_unknown_kind",
		Name:     "UnknownKind",
		Kind:     "", // empty/unknown kind must not bypass exclusion
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&kb.Person{
		ID:                 kb.PersonID("lark", "ou_unk_chat"),
		Source:             "lark",
		SourceID:           "ou_unk_chat",
		Name:               "宋哲", // i18n-ignore: test fixture
		Chats:              []string{kb.ChatID("lark", "f_unknown_kind")},
		CommunicationStyle: "关联未知类型被排除会话的联系人不可注入", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&kb.Person{
		ID:       kb.PersonID("lark", "ou_dm_contact_ex"),
		Source:   "lark",
		SourceID: "ou_dm_contact_ex",
		Name:     "韩梅", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutChat(&kb.Chat{
		ID:                 kb.ChatID("lark", "f_dm_contact_ex"),
		Source:             "lark",
		SourceID:           "f_dm_contact_ex",
		Name:               "韩梅私聊", // i18n-ignore: test fixture
		Kind:               "dm",
		People:             []string{kb.PersonID("lark", "ou_dm_contact_ex")},
		CommunicationStyle: "按 contactID 排除的私聊绝不可注入", // i18n-ignore: test fixture
	}); err != nil {
		t.Fatal(err)
	}

	setVis(&assistantwire.InboxVisibilityConfig{Chats: []string{"f_unknown_kind", "ou_dm_contact_ex"}})
	defer setVis(nil)
	advQuery := "看看 🔥🔥 何远 吴峰 宋哲 韩梅私聊 的状态" // i18n-ignore: test fixture
	if leaked := s.entityMemorySection(ctx, "qa-machine", "qa-main", advQuery); leaked != "" {
		t.Fatalf("Pass 1 adversarial guards leaked KB style:\n%s", leaked)
	}
}

func TestEntityProvenanceTailAndWholeLineBudget(t *testing.T) {
	ctx := context.Background()
	s, _ := memoryExtensionService(t, true)
	on := true
	setSettings(t, s, func(v *Settings) { v.Main = "qa-main"; v.MemoryApplicability = &on })
	where := &wire.MemoryWhere{Mode: "unstated", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "qa-origin", Name: "QA Origin"}}}
	setEntry := func(text string) {
		s.memoryExtension = &memExtensionSource{batch: memoryExtensionBatchOf([]wire.MemoryEntriesResult{{Tagged: true,
			Entries: []wire.MemoryEntry{{ID: "qa-tail", Text: text, Subjects: []string{"qa-origin"}, Status: "active", Where: where}}}})}
	}
	setEntry("qa origin rule")
	if sec := s.entityMemorySection(ctx, "qa-machine", "qa-main", "qa-origin"); !strings.Contains(sec, "qa origin rule") || !strings.Contains(sec, "QA Origin") {
		t.Fatalf("entity provenance tail missing: %q", sec)
	}
	setEntry(strings.Repeat("x", 1520))
	if sec := s.entityMemorySection(ctx, "qa-machine", "qa-main", "qa-origin"); strings.Contains(sec, "xxxx") || strings.Contains(sec, "QA Origin") {
		t.Fatalf("over-budget entity line was clipped or carried: %q", sec)
	}
}
