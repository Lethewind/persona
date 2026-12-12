package inboxcontext_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
)

type draftServiceMemStore struct {
	platformtest.MemStore
	mu       sync.Mutex
	inbox    map[string][]byte
	done     map[string]*time.Time
	sentRows []db.SentAsUser
	sentErr  error
}

type draftServiceNoLedgerStore struct {
	platformtest.MemStore
	mu    sync.Mutex
	inbox map[string][]byte
	done  map[string]*time.Time
}

func (s *draftServiceNoLedgerStore) PutInboxItem(_ context.Context, id string, data []byte, _ time.Time, doneAt *time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inbox[id] = append([]byte(nil), data...)
	if doneAt != nil {
		cp := *doneAt
		s.done[id] = &cp
	} else {
		s.done[id] = nil
	}
	return nil
}

func (s *draftServiceNoLedgerStore) InboxItems(_ context.Context, doneSince time.Time, each func(raw []byte) error) error {
	s.mu.Lock()
	var out [][]byte
	for id, raw := range s.inbox {
		if d := s.done[id]; d == nil || d.After(doneSince) {
			out = append(out, append([]byte(nil), raw...))
		}
	}
	s.mu.Unlock()
	for _, raw := range out {
		if err := each(raw); err != nil {
			return err
		}
	}
	return nil
}

func (s *draftServiceNoLedgerStore) InboxItem(_ context.Context, id string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.inbox[id]
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), raw...), true, nil
}

func (s *draftServiceNoLedgerStore) StoredInboxSources(context.Context) ([]string, error) {
	return nil, nil
}
func (s *draftServiceNoLedgerStore) StoredInboxSourceLabels(context.Context) ([]db.InboxSourceLabel, error) {
	return nil, nil
}
func (s *draftServiceNoLedgerStore) DeleteInboxSource(context.Context, string, []string) ([]string, error) {
	return nil, nil
}
func (s *draftServiceNoLedgerStore) DoneInboxItems(context.Context, db.InboxDoneQuery) ([]db.InboxRow, error) {
	return nil, nil
}
func (s *draftServiceNoLedgerStore) DoneInboxDays(context.Context, string, bool) ([]db.InboxDay, error) {
	return nil, nil
}
func (s *draftServiceNoLedgerStore) DoneInboxItemsByID(context.Context, []string) ([][]byte, error) {
	return nil, nil
}
func (s *draftServiceNoLedgerStore) PurgeInboxItems(context.Context, time.Time) (int64, error) {
	return 0, nil
}

func newDraftServiceMemStore() *draftServiceMemStore {
	return &draftServiceMemStore{
		inbox: map[string][]byte{},
		done:  map[string]*time.Time{},
	}
}

func (s *draftServiceMemStore) PutInboxItem(_ context.Context, id string, data []byte, _ time.Time, doneAt *time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inbox[id] = append([]byte(nil), data...)
	if doneAt != nil {
		cp := *doneAt
		s.done[id] = &cp
	} else {
		s.done[id] = nil
	}
	return nil
}

func (s *draftServiceMemStore) InboxItems(_ context.Context, doneSince time.Time, each func(raw []byte) error) error {
	s.mu.Lock()
	var out [][]byte
	for id, raw := range s.inbox {
		if d := s.done[id]; d == nil || d.After(doneSince) {
			out = append(out, append([]byte(nil), raw...))
		}
	}
	s.mu.Unlock()
	for _, raw := range out {
		if err := each(raw); err != nil {
			return err
		}
	}
	return nil
}

func (s *draftServiceMemStore) InboxItem(_ context.Context, id string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.inbox[id]
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), raw...), true, nil
}

func (s *draftServiceMemStore) StoredInboxSources(context.Context) ([]string, error) { return nil, nil }
func (s *draftServiceMemStore) StoredInboxSourceLabels(context.Context) ([]db.InboxSourceLabel, error) {
	return nil, nil
}
func (s *draftServiceMemStore) DeleteInboxSource(context.Context, string, []string) ([]string, error) {
	return nil, nil
}
func (s *draftServiceMemStore) DoneInboxItems(context.Context, db.InboxDoneQuery) ([]db.InboxRow, error) {
	return nil, nil
}
func (s *draftServiceMemStore) DoneInboxDays(context.Context, string, bool) ([]db.InboxDay, error) {
	return nil, nil
}
func (s *draftServiceMemStore) DoneInboxItemsByID(context.Context, []string) ([][]byte, error) {
	return nil, nil
}
func (s *draftServiceMemStore) PurgeInboxItems(context.Context, time.Time) (int64, error) {
	return 0, nil
}

func (s *draftServiceMemStore) SentAsUsersForArchive(_ context.Context, _ string, _, _ time.Time) ([]db.SentAsUser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sentErr != nil {
		return nil, s.sentErr
	}
	out := make([]db.SentAsUser, len(s.sentRows))
	copy(out, s.sentRows)
	return out, nil
}

type draftServiceHub struct {
	mu    sync.Mutex
	hello assistant.Hello
	cfg   w.InboxConfig
}

func (h *draftServiceHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello, nil
}

func (h *draftServiceHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == w.InboxConfigMethod {
		h.mu.Lock()
		cfg := h.cfg
		h.mu.Unlock()
		return json.Marshal(cfg)
	}
	return json.RawMessage(`{}`), nil
}

func (h *draftServiceHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (h *draftServiceHub) Tell(string, any) error                         { return nil }
func (h *draftServiceHub) Broadcast(context.Context, assistant.Broadcast) {}
func (h *draftServiceHub) InboxChanged(context.Context, w.InboxChanged)   {}
func (h *draftServiceHub) CredentialRevoked(context.Context, string) (bool, error) {
	return false, nil
}
func (h *draftServiceHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (h *draftServiceHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}

type capturedDraftLLM struct {
	mu        sync.Mutex
	maxTokens int
	system    string
	user      string
	calls     int
}

func newDraftServiceHarness(t *testing.T, owner, locale, reply string, cfg w.InboxConfig) (*assistant.Service, *kb.Store, *draftServiceMemStore, *capturedDraftLLM) {
	t.Helper()
	capLLM := &capturedDraftLLM{}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var req struct {
			MaxTokens int    `json:"max_tokens"`
			System    string `json:"system"`
			Messages  []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		capLLM.mu.Lock()
		capLLM.calls++
		capLLM.maxTokens = req.MaxTokens
		capLLM.system = req.System
		if len(req.Messages) > 0 {
			capLLM.user = req.Messages[0].Content
		}
		capLLM.mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"content": []map[string]any{{"type": "text", "text": reply}},
		})
	}))
	t.Cleanup(srv.Close)

	keyFile := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(keyFile, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	kbDir := t.TempDir()
	kbStore, err := kb.NewStore(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	st := newDraftServiceMemStore()
	hub := &draftServiceHub{
		hello: assistant.Hello{
			Owner:  owner,
			Locale: locale,
			KB:     &w.KBSettings{},
			Models: w.HubModels{AI: aiwire.Config{BaseURL: srv.URL, APIKeyFile: keyFile, Model: "synthetic-model"}},
		},
		cfg: cfg,
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	return svc, kbStore, st, capLLM
}

func seedInboxItem(t *testing.T, st *draftServiceMemStore, it *assistant.InboxItem) {
	t.Helper()
	raw, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutInboxItem(t.Context(), it.ID, raw, it.UpdatedAt, nil); err != nil {
		t.Fatal(err)
	}
}

func seedAndDraft(t *testing.T, svc *assistant.Service, st *draftServiceMemStore, timezone string, it *assistant.InboxItem, instruction string) (int, string) {
	t.Helper()
	seedInboxItem(t, st, it)
	if timezone != "" {
		tzReq := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"timezone":"`+timezone+`"}`))
		tzReq.Header.Set(assistant.RoleHeader, "full")
		tzRec := httptest.NewRecorder()
		svc.ServeHTTP(tzRec, tzReq)
		if tzRec.Code != http.StatusOK {
			t.Fatalf("PUT /api/v1/assistant timezone = %d: %s", tzRec.Code, tzRec.Body.String())
		}
	}
	body, _ := json.Marshal(map[string]string{"instruction": instruction})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+it.ID+"/draft", strings.NewReader(string(body)))
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func createTodoViaAPI(t *testing.T, svc *assistant.Service, title, notes, project string, markDone bool) {
	t.Helper()
	payload := map[string]any{"title": title, "notes": notes}
	if project != "" {
		payload["project"] = project
	}
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/todos", strings.NewReader(string(raw)))
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/todos = %d: %s", rec.Code, rec.Body.String())
	}
	if !markDone {
		return
	}
	var created struct {
		ID   string `json:"id"`
		Todo struct {
			ID string `json:"id"`
		} `json:"todo"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	id := created.ID
	if id == "" {
		id = created.Todo.ID
	}
	if id == "" {
		t.Fatalf("POST /api/v1/todos returned no id: %s", rec.Body.String())
	}
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/v1/todos/"+id, strings.NewReader(`{"done":true}`))
	patchReq.Header.Set(assistant.RoleHeader, "full")
	patchRec := httptest.NewRecorder()
	svc.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/todos/%s = %d: %s", id, patchRec.Code, patchRec.Body.String())
	}
}

func TestServiceDraftEnrichesWithKBPersonProjectsTasksTimezoneAndStyle(t *testing.T) {
	svc, kbStore, st, capLLM := newDraftServiceHarness(t, "Alex", "zh-Hans", "Jordan，最近主要在做图谱导出和环境构建。", w.InboxConfig{})

	now := time.Now().UTC().Truncate(time.Minute)
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	lt := now.In(shanghai)
	wantTime := lt.Format("2006-01-02 15:04") + " (" + [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}[lt.Weekday()] + ")"

	chatID := kb.ChatID("chatconn", "chat_1001")
	personID := kb.PersonID("chatconn", "user_1001")

	_ = kbStore.PutProject(&kb.Project{
		Slug: "search-index", Name: "search-index", Status: "active",
		Tagging: kb.Tagging{Importance: "P0", Relevance: 90}, OneLine: "region-a 全量导出收尾", Updated: now.Add(-2 * time.Hour),
	})
	_ = kbStore.PutSummary(kb.KindProject, "search-index", "# search-index\nregion-a PR 全量导出完成，正在整理收尾文档。")
	_ = kbStore.AppendLog("search-index", now.Add(-3*time.Hour), "Agent", "PR 全量导出对账通过 todo_e899f5a0014b9f86")

	_ = kbStore.PutProject(&kb.Project{
		Slug: "build-env", Name: "build-env 环境构建", Status: "active",
		Tagging: kb.Tagging{Importance: "P0", Relevance: 85}, OneLine: "Rust/Java 环境构建转化率与沙箱迁移", Updated: now.Add(-4 * time.Hour),
	})
	_ = kbStore.PutSummary(kb.KindProject, "build-env", "# build-env\n推进 Rust/Java 转化率与 sandbox-b 沙箱迁移。")

	_ = kbStore.PutPerson(&kb.Person{
		ID: personID, Source: "chatconn", SourceID: "user_1001", Name: "Jordan",
		Note: "上级（Jordan），关注图谱与环境构建", Projects: []string{"search-index", "build-env"},
		Tagging: kb.Tagging{Importance: "P0", Relevance: 85, Tags: []string{"上级", "周报"}},
	})
	chat := &kb.Chat{
		ID: chatID, Source: "chatconn", SourceID: "chat_1001", Kind: "dm", Name: "Jordan",
		People: []string{personID}, Projects: []string{"search-index", "build-env"}, LastAt: now,
	}
	_ = kbStore.PutChat(chat)
	_ = kbStore.PutSummary(kb.KindChat, chatID, "# Jordan\n\n## 这是什么\n与上级 Jordan 私聊同步项目进展。")
	_ = kbStore.AppendMessages(chat, []kb.Line{
		{At: now.Add(-48 * time.Hour), Sender: "我", Text: "Jordan，chat-ext 我发了一个 MR"},
		{At: now.Add(-47 * time.Hour), Sender: "我", Text: "[图片]"},
		{At: now.Add(-46 * time.Hour), Sender: "我", Text: "大家好 👋 我是 Alex 的 AI 助手，借用 Alex 的飞书账号打个招呼"},
		{At: now.Add(-24 * time.Hour), Sender: "我", Text: "目前主要在推进数据构建和图谱导出"},
	})

	it := &assistant.InboxItem{
		ID:        "chatconn:item_101",
		Source:    "chatconn",
		Kind:      assistant.KindDM,
		Title:     "Jordan",
		Sender:    "Jordan",
		Preview:   "你最近在做什么工作？我记得你有一个文档？",
		Context:   "飞书会话：Jordan\n[11-19 03:30] Jordan：我正在让 bot-1 去查\n[11-24 22:21] Jordan：你最近在做什么工作？我记得你有一个文档？",
		Last:      "m1",
		UpdatedAt: now,
		Tier:      assistant.TierAction,
		Connector: &assistant.InboxConnector{
			Thread:   "dm:chat_1001",
			ReplyTo:  "以你的身份回复 Jordan",
			CanReply: true,
			Tags:     []connector.Tag{{Key: connector.TagSender, Value: "user_1001", Name: "Jordan"}},
		},
	}
	seedInboxItem(t, st, it)
	createTodoViaAPI(t, svc, "region-a 三机房全表全量导出终测", "检查 session_id=abc12345 进度", "search-index", false)
	createTodoViaAPI(t, svc, "调研 sandbox-b 替代 sandbox-a 可行性", "", "build-env", true)

	code, body := seedAndDraft(t, svc, st, "Asia/Shanghai", it, "")
	if code != http.StatusOK {
		t.Fatalf("POST /draft = %d: %s", code, body)
	}

	capLLM.mu.Lock()
	maxTokens, gotSystem, gotUser := capLLM.maxTokens, capLLM.system, capLLM.user
	capLLM.mu.Unlock()

	if maxTokens != 4096 {
		t.Fatalf("max_tokens = %d, want 4096", maxTokens)
	}
	for _, want := range []string{
		"绝不自称 AI/助手/分身",
		"严禁把不适合当前对象或群聊知道的个人顾虑",
	} {
		if !strings.Contains(gotSystem, want) {
			t.Errorf("system prompt missing %q:\n%s", want, gotSystem)
		}
	}
	for _, want := range []string{
		wantTime,
		"要直接回应：Jordan：你最近在做什么工作？我记得你有一个文档？",
		"## 对方信息 · Jordan",
		"上级（Jordan）",
		"## 会话档案 · Jordan",
		"## 相关项目进展",
		"region-a PR 全量导出完成",
		"推进 Rust/Java 转化率",
		"## 进行中与近期任务",
		"region-a 三机房全表全量导出终测",
		"调研 sandbox-b 替代 sandbox-a 可行性",
		"Jordan，chat-ext 我发了一个 MR",
		"<owner-style-samples-",
	} {
		if !strings.Contains(gotUser, want) {
			t.Errorf("user prompt missing %q:\n%s", want, gotUser)
		}
	}
	// When ownerstyle already supplies nonce-tagged samples, Background.OwnerStyle must not duplicate them.
	if strings.Contains(gotUser, "## 用户在本会话的历史回复样本") {
		t.Errorf("user prompt duplicated owner style samples in both persona-context and owner-style-samples:\n%s", gotUser)
	}
	for _, unwanted := range []string{
		"todo_e899f5a0014b9f86",
		"session_id=abc12345",
		"我是 Alex 的 AI 助手",
		"[图片]",
	} {
		if strings.Contains(gotUser, unwanted) {
			t.Errorf("user prompt leaked filtered text %q:\n%s", unwanted, gotUser)
		}
	}
}

func TestServiceDraftSupplementsSameChatHistoryAndIsolatesOtherChats(t *testing.T) {
	svc, kbStore, st, capLLM := newDraftServiceHarness(t, "Alex", "zh-Hans", "可以参考之前发的文档，ray 项目权限之前也开了。", w.InboxConfig{})
	now := time.Date(2026, 11, 23, 13, 14, 0, 0, time.UTC)

	peerChatID := kb.ChatID("chatconn", "chat_1002")
	peerChat := &kb.Chat{ID: peerChatID, Source: "chatconn", SourceID: "chat_1002", Kind: "dm", Name: "Morgan", LastAt: now}
	_ = kbStore.PutChat(peerChat)
	_ = kbStore.PutSummary(kb.KindChat, peerChatID, "# Morgan\n11-09 给了 Ray 项目组权限，长尾仓库走 Ray。")
	_ = kbStore.AppendMessages(peerChat, []kb.Line{
		{At: now.Add(-14 * 24 * time.Hour), Sender: "我", Text: "另外这是我们的 ray 项目组，权限也给你加了"},
		{At: now.Add(-13 * 24 * time.Hour), Sender: "Morgan", Text: "95%仓库使用spark任务优先启动，剩余长尾仓库计划使用ray"},
		{At: now.Add(-11 * 24 * time.Hour), Sender: "Morgan", Text: "现在只有 cluster-a 可以用"},
	})

	otherChatID := kb.ChatID("chatconn", "chat_1003")
	otherChat := &kb.Chat{ID: otherChatID, Source: "chatconn", SourceID: "chat_1003", Kind: "dm", Name: "Casey", LastAt: now}
	_ = kbStore.PutChat(otherChat)
	_ = kbStore.PutSummary(kb.KindChat, otherChatID, "# Casey\n私下吐槽 Morgan 的表全是错的关系，担心年底评估。")
	_ = kbStore.AppendMessages(otherChat, []kb.Line{
		{At: now.Add(-10 * 24 * time.Hour), Sender: "Casey", Text: "Morgan 的 ray 表全是糊涂账"},
	})

	code, body := seedAndDraft(t, svc, st, "UTC", &assistant.InboxItem{
		ID:        "chatconn:item_102",
		Source:    "chatconn",
		Kind:      assistant.KindDM,
		Title:     "Morgan",
		Sender:    "Morgan",
		Preview:   "hi ray有推荐的skill吗",
		Context:   "飞书会话：Morgan\n[11-12 03:00] Morgan：现在只有 cluster-a 可以用\n[11-12 03:04] 我：代理文档链接\n[11-23 08:14] Morgan：hi ray有推荐的skill吗",
		Last:      "m2",
		UpdatedAt: now,
		Tier:      assistant.TierAction,
		Connector: &assistant.InboxConnector{Thread: "dm:chat_1002", CanReply: true},
	}, "")
	if code != http.StatusOK {
		t.Fatalf("POST /draft = %d: %s", code, body)
	}

	capLLM.mu.Lock()
	user := capLLM.user
	capLLM.mu.Unlock()

	for _, want := range []string{
		"## 本会话更早的相关记录（知识库）",
		"ray 项目组，权限也给你加了",
		"剩余长尾仓库计划使用ray",
	} {
		if !strings.Contains(user, want) {
			t.Errorf("missing earlier ray context %q:\n%s", want, user)
		}
	}
	for _, secret := range []string{"私下吐槽", "担心年底评估", "全是糊涂账"} {
		if strings.Contains(user, secret) {
			t.Errorf("cross-chat private content leaked %q:\n%s", secret, user)
		}
	}
}

func TestServiceDraftSparseGroupNoDMLeakAndCasualGroupSuppression(t *testing.T) {
	t.Run("sparse group isolates person summary DM", func(t *testing.T) {
		svc, kbStore, st, capLLM := newDraftServiceHarness(t, "Alex", "zh-Hans", "收到，改完配置后我们可以配合在 dc-1 复测下。", w.InboxConfig{})
		now := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)

		groupID := kb.ChatID("chatconn", "chat_3001")
		personID := kb.PersonID("chatconn", "user_3001")
		_ = kbStore.PutPerson(&kb.Person{
			ID: personID, Source: "chatconn", SourceID: "user_3001", Name: "Taylor",
			Note: "graph 内核分析，负责引擎侧排查",
		})
		_ = kbStore.PutSummary(kb.KindPerson, personID, "# Taylor\n\n## 和我的私聊\n私聊里的绝密内容不应泄露到群聊")

		group := &kb.Chat{ID: groupID, Source: "chatconn", SourceID: "chat_3001", Kind: "group", Name: "search-index 压测", People: []string{personID}, LastAt: now}
		_ = kbStore.PutChat(group)
		_ = kbStore.PutSummary(kb.KindChat, groupID, "# search-index 压测\n我负责业务复测，Riley 和 Taylor 负责内核。")
		_ = kbStore.AppendMessages(group, []kb.Line{
			{At: now.Add(-20 * time.Minute), Sender: "我", Text: "@Riley 拆分的建议我们在 dc-1 实测了，吞吐没有提高"},
		})

		code, body := seedAndDraft(t, svc, st, "UTC", &assistant.InboxItem{
			ID:        "chatconn:item_103",
			Source:    "chatconn",
			Kind:      "reply",
			Title:     "search-index 压测",
			Sender:    "Taylor",
			Preview:   "@Riley 感觉可能是网关单连接的问题，本地的读延迟很低，但是 connector 延迟很高",
			Context:   "飞书会话：search-index 压测\n[11-12 05:00] Taylor：@Riley 感觉可能是网关单连接的问题，本地的读延迟很低，但是 connector 延迟很高",
			Last:      "m3",
			UpdatedAt: now,
			Tier:      assistant.TierAction,
			Connector: &assistant.InboxConnector{
				Thread: "group:chat_3001:user_3001",
				Tags: []connector.Tag{
					{Key: connector.TagSender, Value: "user_3001", Name: "Taylor"},
					{Key: connector.TagChat, Value: "chat_3001", Name: "search-index 压测"},
				},
			},
		}, "")
		if code != http.StatusOK {
			t.Fatalf("POST /draft = %d: %s", code, body)
		}
		capLLM.mu.Lock()
		user := capLLM.user
		capLLM.mu.Unlock()
		for _, want := range []string{
			"graph 内核分析，负责引擎侧排查",
			"我负责业务复测，Riley 和 Taylor 负责内核",
			"拆分的建议我们在 dc-1 实测了",
		} {
			if !strings.Contains(user, want) {
				t.Errorf("sparse group draft missing %q:\n%s", want, user)
			}
		}
		if strings.Contains(user, "绝密内容不应泄露到群聊") {
			t.Fatalf("private DM content from person summary leaked into group draft:\n%s", user)
		}
	})

	t.Run("casual multi-project group suppresses unrelated projects and tasks", func(t *testing.T) {
		svc, kbStore, st, capLLM := newDraftServiceHarness(t, "Alex", "zh-Hans", "想得美，自己充去", w.InboxConfig{})
		now := time.Date(2026, 11, 25, 9, 27, 0, 0, time.UTC)

		chatID := kb.ChatID("chatconn", "chat_4001")
		slugs := []string{"proj-a", "proj-b", "proj-c", "proj-d"}
		for _, slug := range slugs {
			_ = kbStore.PutProject(&kb.Project{Slug: slug, Name: "业务项目-" + slug, Status: "active", Tagging: kb.Tagging{Importance: "P0", Relevance: 90}, Updated: now})
			_ = kbStore.PutSummary(kb.KindProject, slug, "内部机密架构细节-"+slug)
		}
		chat := &kb.Chat{ID: chatID, Source: "chatconn", SourceID: "chat_4001", Kind: "group", Name: "团队闲聊群", Projects: slugs, LastAt: now}
		_ = kbStore.PutChat(chat)
		_ = kbStore.PutSummary(kb.KindChat, chatID, "# 团队闲聊群\n同事日常闲聊群。")
		_ = kbStore.AppendMessages(chat, []kb.Line{
			{At: now.Add(-10 * time.Minute), Sender: "我", Text: "我们都可以是你的机器人"},
			{At: now.Add(-2 * time.Minute), Sender: "我", Text: "大家好 👋 我是 Alex 的 AI 助手（一个 Agent），借用 Alex 的飞书账号来跟大家打个招呼～"},
			{At: now.Add(-1 * time.Minute), Sender: "我", Text: "还钱的事它做不了主，得我本人来"},
		})

		createTodoViaAPI(t, svc, "申请生产白名单", "", "proj-a", false)

		code, body := seedAndDraft(t, svc, st, "UTC", &assistant.InboxItem{
			ID:        "chatconn:item_104",
			Source:    "chatconn",
			Kind:      assistant.KindMention,
			Title:     "团队闲聊群",
			Sender:    "Jamie",
			Preview:   "借我 1100 充个 max 会员",
			Context:   "飞书会话：团队闲聊群\n[11-25 04:26] Pat：活动日 今天有人活动么？\n[11-25 04:27] Jamie：借我 1100 充个 max 会员",
			Last:      "m4",
			UpdatedAt: now,
			Tier:      assistant.TierAction,
			Connector: &assistant.InboxConnector{Thread: "group:chat_4001:user_4001", CanReply: true},
		}, "")
		if code != http.StatusOK {
			t.Fatalf("POST /draft = %d: %s", code, body)
		}
		capLLM.mu.Lock()
		user := capLLM.user
		capLLM.mu.Unlock()
		for _, want := range []string{
			"要直接回应：Jamie：借我 1100 充个 max 会员",
			"我们都可以是你的机器人",
		} {
			if !strings.Contains(user, want) {
				t.Errorf("missing expected banter context %q:\n%s", want, user)
			}
		}
		for _, unwanted := range []string{"内部机密架构细节", "申请生产白名单", "我是 Alex 的 AI 助手", "得我本人来"} {
			if strings.Contains(user, unwanted) {
				t.Errorf("casual banter draft pulled in unwanted noise %q:\n%s", unwanted, user)
			}
		}
	})
}

func TestServiceDraftVisibilityExcludedFailsClosed(t *testing.T) {
	cfg := w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"chatconn"},
			Chats:   []string{"chat_secret"},
		},
	}
	svc, kbStore, st, capLLM := newDraftServiceHarness(t, "Alex", "en", "Should never run", cfg)
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)

	chatID := kb.ChatID("chatconn", "chat_secret")
	_ = kbStore.PutChat(&kb.Chat{ID: chatID, Source: "chatconn", SourceID: "chat_secret", Kind: "dm", Name: "Confidential", LastAt: now})
	_ = kbStore.PutSummary(kb.KindChat, chatID, "TOP_SECRET_EXCLUDED_CHAT")

	code, body := seedAndDraft(t, svc, st, "UTC", &assistant.InboxItem{
		ID:        "chatconn:item_105",
		Source:    "chatconn",
		Kind:      assistant.KindDM,
		Title:     "Confidential",
		Sender:    "Pat",
		Preview:   "Top secret ping",
		Context:   "Pat: Top secret ping",
		Last:      "m5",
		UpdatedAt: now,
		Tier:      assistant.TierAction,
		Connector: &assistant.InboxConnector{
			Thread:   "dm:chat_secret",
			CanReply: true,
			Tags:     []connector.Tag{{Key: connector.TagChat, Value: "chat_secret", Name: "Confidential"}},
		},
	}, "")
	if code != http.StatusForbidden {
		t.Fatalf("visibility-excluded chat must refuse draft with 403, got HTTP %d: %s", code, body)
	}
	capLLM.mu.Lock()
	calls := capLLM.calls
	capLLM.mu.Unlock()
	if calls != 0 {
		t.Fatalf("visibility-excluded chat invoked draft model %d times, want 0", calls)
	}
}

func TestServiceDraftUnreadSentLedgerFailsClosedOnHistoryAndStyle(t *testing.T) {
	svc, kbStore, st, capLLM := newDraftServiceHarness(t, "Alex", "en", "Sounds good.", w.InboxConfig{})
	st.mu.Lock()
	st.sentErr = errors.New("sent_as_user unavailable")
	st.mu.Unlock()

	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	chatID := kb.ChatID("chatconn", "chat_ledger_err")
	chat := &kb.Chat{ID: chatID, Source: "chatconn", SourceID: "chat_ledger_err", Kind: "dm", Name: "Sam", LastAt: now}
	_ = kbStore.PutChat(chat)
	_ = kbStore.PutSummary(kb.KindChat, chatID, "# Sam\nProject partner.")
	_ = kbStore.AppendMessages(chat, []kb.Line{
		{At: now.Add(-2 * time.Hour), Sender: "我", Text: "Potentially AI-sent turn that cannot be verified"},
	})

	code, body := seedAndDraft(t, svc, st, "UTC", &assistant.InboxItem{
		ID:        "chatconn:item_106",
		Source:    "chatconn",
		Kind:      assistant.KindDM,
		Title:     "Sam",
		Sender:    "Sam",
		Preview:   "Quick check?",
		Context:   "[10:00] Sam: Quick check?",
		Last:      "m6",
		UpdatedAt: now,
		Tier:      assistant.TierAction,
		Connector: &assistant.InboxConnector{Thread: "dm:chat_ledger_err", CanReply: true},
	}, "")
	if code != http.StatusOK {
		t.Fatalf("POST /draft = %d: %s", code, body)
	}
	capLLM.mu.Lock()
	user := capLLM.user
	capLLM.mu.Unlock()
	if !strings.Contains(user, "Project partner.") {
		t.Errorf("chat summary should still be present:\n%s", user)
	}
	if strings.Contains(user, "Potentially AI-sent turn") {
		t.Errorf("unverified history/style leaked when sent_as_user ledger errored:\n%s", user)
	}
}

func TestServiceDraftFallbackOwnerStyleWithoutLedger(t *testing.T) {
	capLLM := &capturedDraftLLM{}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		capLLM.mu.Lock()
		if len(req.Messages) > 0 {
			capLLM.user = req.Messages[0].Content
		}
		capLLM.mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"content": []map[string]any{{"type": "text", "text": "收到，我看一下。"}},
		})
	}))
	t.Cleanup(srv.Close)

	keyFile := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(keyFile, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	kbDir := t.TempDir()
	kbStore, err := kb.NewStore(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute)
	chatID := kb.ChatID("chatconn", "chat_fallback")
	chat := &kb.Chat{ID: chatID, Source: "chatconn", SourceID: "chat_fallback", Kind: "dm", Name: "Pat", LastAt: now}
	_ = kbStore.PutChat(chat)
	_ = kbStore.AppendMessages(chat, []kb.Line{
		{At: now.Add(-2 * time.Hour), Sender: "我", Text: "收到，下午我看下"},
		{At: now.Add(-1 * time.Hour), Sender: "我", Text: "我是 Alex 的 AI 助手，等我本人看到再说"},
	})

	st := &draftServiceNoLedgerStore{inbox: map[string][]byte{}, done: map[string]*time.Time{}}
	it := &assistant.InboxItem{
		ID:        "chatconn:item_fallback",
		Source:    "chatconn",
		Kind:      assistant.KindDM,
		Title:     "Pat",
		Sender:    "Pat",
		Preview:   "有空看下吗",
		Context:   "[10:00] Pat：有空看下吗",
		Last:      "m7",
		UpdatedAt: now,
		Tier:      assistant.TierAction,
		Connector: &assistant.InboxConnector{Thread: "dm:chat_fallback", CanReply: true},
	}
	raw, _ := json.Marshal(it)
	_ = st.PutInboxItem(t.Context(), it.ID, raw, now, nil)

	hub := &draftServiceHub{
		hello: assistant.Hello{
			Owner:  "Alex",
			Locale: "zh-Hans",
			KB:     &w.KBSettings{},
			Models: w.HubModels{AI: aiwire.Config{BaseURL: srv.URL, APIKeyFile: keyFile, Model: "synthetic-model"}},
		},
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+it.ID+"/draft", strings.NewReader(`{}`))
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /draft = %d: %s", rec.Code, rec.Body.String())
	}
	capLLM.mu.Lock()
	user := capLLM.user
	capLLM.mu.Unlock()
	if !strings.Contains(user, "## 用户在本会话的历史回复样本") || !strings.Contains(user, "收到，下午我看下") {
		t.Errorf("fallback owner style missing:\n%s", user)
	}
	if strings.Contains(user, "AI 助手") {
		t.Errorf("AI self-intro leaked into fallback owner style:\n%s", user)
	}
}
