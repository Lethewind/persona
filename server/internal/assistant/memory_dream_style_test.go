package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memorydream"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

type dreamStyleLedgerStore struct {
	*inboxMemStore
	mu        sync.Mutex
	rows      []db.SentAsUser
	fail      bool
	spaces    map[string]string
	spacesErr error
}

func (st *dreamStyleLedgerStore) NoteConversationSpaces(_ context.Context, rows []db.ConversationSpace) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.spaces == nil {
		st.spaces = map[string]string{}
	}
	for _, r := range rows {
		st.spaces[r.SessionID] = r.Space
	}
	return nil
}

func (st *dreamStyleLedgerStore) ConversationSpaces(_ context.Context, sessions []string) (map[string]string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.spacesErr != nil {
		return nil, st.spacesErr
	}
	out := make(map[string]string, len(sessions))
	for _, sid := range sessions {
		if sp, ok := st.spaces[sid]; ok {
			out[sid] = sp
		}
	}
	return out, nil
}

func (st *dreamStyleLedgerStore) add(rows ...db.SentAsUser) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.rows = append(st.rows, rows...)
}

func (st *dreamStyleLedgerStore) SentAsUsers(_ context.Context, before int64, limit int, conn string) ([]db.SentAsUser, int64, error) {
	st.mu.Lock()
	fail := st.fail
	rows := slices.Clone(st.rows)
	st.mu.Unlock()
	if fail {
		return nil, 0, errors.New("sent_as_user unavailable")
	}
	if limit < 1 {
		limit = db.SentAsUserDefault
	}
	limit = min(limit, db.SentAsUserMost)
	slices.SortFunc(rows, func(a, b db.SentAsUser) int {
		if a.ID > b.ID {
			return -1
		}
		if a.ID < b.ID {
			return 1
		}
		return 0
	})
	var filtered []db.SentAsUser
	for _, r := range rows {
		if before > 0 && r.ID >= before {
			continue
		}
		if conn != "" && r.Connector != conn {
			continue
		}
		filtered = append(filtered, r)
	}
	var next int64
	if len(filtered) > limit {
		filtered = filtered[:limit]
		next = filtered[limit-1].ID
	}
	return filtered, next, nil
}

type dreamStyleTestEnv struct {
	s      *Service
	f      *fakeHub
	h      *dreamTestHub
	in     *fakeInbox
	st     *dreamStyleLedgerStore
	e      *kb.Engine
	nextID int64
}

func newDreamStyleTestEnv(t *testing.T) *dreamStyleTestEnv {
	t.Helper()
	f := newFakeHub().withMachine()
	f.devices = []Device{{ID: "server", Online: true, Home: "/home/example"}}
	f.sessions["server"] = []proto.Session{{SessionID: "main", Assistant: true, Status: proto.StatusDone}}
	f.hello.Assistant.MemoryDreaming = true
	f.hello.KB = &KBSettings{}
	f.hello.Owner = "Alex"
	f.hello.Locale = "zh-Hans"
	in := newFakeInbox()
	f.inbox = in
	h := &dreamTestHub{Hub: f}
	st := &dreamStyleLedgerStore{inboxMemStore: newInboxMemStore()}
	s := withSettings(t, f, New(Options{
		Hub:   &hubOver{Hub: f, deviceCall: h.deviceCall},
		Store: func() Store { return st },
		Logf:  testLogf(t),
		KB:    &knowledge.Options{Dir: t.TempDir()},
	}))
	t.Cleanup(func() {
		waitNeedsYouIdle(t, s)
		s.knowledge.End()
	})
	in.svc = s
	s.inbox.init()
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MainMachineID, v.MachineID = "main", "server", "server"
	})
	e := kbEng(t, s)
	return &dreamStyleTestEnv{s: s, f: f, h: h, in: in, st: st, e: e}
}

func (env *dreamStyleTestEnv) nextRowID() int64 {
	env.nextID++
	return env.nextID
}

func (env *dreamStyleTestEnv) addEditedCard(id int64, conn, chat, before, after string) db.SentAsUser {
	if id == 0 {
		id = env.nextRowID()
	}
	row := db.SentAsUser{
		ID:         id,
		At:         time.Now().UTC().Add(-time.Hour),
		Connector:  conn,
		Action:     "message_send",
		Text:       after,
		Target:     mustMarshalDreamJSON(map[string]string{"chat": chat, "identity": "user", "connector": conn}),
		Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"}),
		LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": before}),
		OriginKind: connectorwire.SentOriginMain,
	}
	env.st.add(row)
	return row
}

func (env *dreamStyleTestEnv) ageCheckedAt(t *testing.T) {
	t.Helper()
	var p memorydream.StyleProgress
	if _, err := env.st.Setting(context.Background(), memorydream.DreamStyleCheckpointKey, &p); err != nil {
		t.Fatal(err)
	}
	p.CheckedAt = time.Now().UTC().Add(-25 * time.Hour)
	if err := env.st.PutSetting(context.Background(), memorydream.DreamStyleCheckpointKey, p); err != nil {
		t.Fatal(err)
	}
}

func (env *dreamStyleTestEnv) progress(t *testing.T) memorydream.StyleProgress {
	t.Helper()
	var p memorydream.StyleProgress
	if _, err := env.st.Setting(context.Background(), memorydream.DreamStyleCheckpointKey, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func serveDreamStyleHTTP(t *testing.T, s *Service, method, path, role string) (int, []byte) {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w.Code, w.Body.Bytes()
}

func (env *dreamStyleTestEnv) pendingProposals(t *testing.T) assistantwire.MemoryDreamProposalsResponse {
	t.Helper()
	code, body := serveDreamStyleHTTP(t, env.s, http.MethodGet, "/api/v1/assistant/memory/dreams/proposals", "")
	if code != http.StatusOK {
		t.Fatalf("GET proposals = %d: %s", code, body)
	}
	var resp assistantwire.MemoryDreamProposalsResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func mustMarshalDreamJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func writeDreamStyleCrosswalk(t *testing.T, st *kb.Store, walk map[string]string) {
	t.Helper()
	walkPath := filepath.Join(st.Dir, kb.KindChat, ".crosswalk.json")
	if err := os.MkdirAll(filepath.Dir(walkPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(walkPath, mustMarshalDreamJSON(walk), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryDreamStyleFourWayRoutingProposalApproveRejectAndUndo(t *testing.T) {
	ctx := t.Context()
	env := newDreamStyleTestEnv(t)

	groupChatID := kb.ChatID("lark", "f_team")
	if err := env.e.Store.PutChat(&kb.Chat{ID: groupChatID, Source: "lark", SourceID: "f_team", Kind: "group", Name: "Release Chat"}); err != nil {
		t.Fatal(err)
	}
	cwGW := kb.ChatID("lark", "f_cw")
	cwSync := kb.ChatID("larksync", "oc_cw")
	if err := env.e.Store.PutChat(&kb.Chat{ID: cwGW, Source: "lark", SourceID: "f_cw", Kind: "group", Name: "Crosswalk Group"}); err != nil {
		t.Fatal(err)
	}
	if err := env.e.Store.PutChat(&kb.Chat{ID: cwSync, Source: "larksync", SourceID: "oc_cw", Connector: "larksync", Kind: "group", Name: "Crosswalk Group"}); err != nil {
		t.Fatal(err)
	}
	writeDreamStyleCrosswalk(t, env.e.Store, map[string]string{cwSync: cwGW})
	personID := kb.PersonID("lark", "ou_lin")
	if err := env.e.Store.PutPerson(&kb.Person{ID: personID, Source: "lark", SourceID: "ou_lin", Name: "Lin Chen"}); err != nil {
		t.Fatal(err)
	}
	mailPersonID := kb.PersonID("mail", "alice@example.com")
	if err := env.e.Store.PutPerson(&kb.Person{ID: mailPersonID, Source: "mail", SourceID: "alice@example.com", Name: "Alice"}); err != nil {
		t.Fatal(err)
	}

	// 1. 0 edits and 1 tone edit -> 0 proposals and 0 KB writes (threshold >= 2).
	env.s.memoryDreams().DreamStyleNow(ctx)
	if resp := env.pendingProposals(t); len(resp.Proposals) != 0 {
		t.Fatalf("0 edits created proposals: %+v", resp.Proposals)
	}
	env.addEditedCard(10, "lark", "f_team", "您好，我已经帮您确认了进度。", "收到，我看下") // i18n-ignore: test fixture
	env.s.memoryDreams().DreamStyleNow(ctx)
	if resp := env.pendingProposals(t); len(resp.Proposals) != 0 {
		t.Fatalf("1 tone edit created proposals: %+v", resp.Proposals)
	}

	// 2. Fact/polarity fix + action boundary + new info added + 2nd ZH tone edit (via RecordNodeSent) + 1 EN tone edit.
	env.st.add(db.SentAsUser{
		ID:         15,
		At:         time.Now().UTC().Add(-40 * time.Minute),
		Connector:  "lark",
		Action:     "message_send",
		Text:       "deviceModel 存的是设备型号，不是电话号码", // i18n-ignore: test fixture
		Target:     mustMarshalDreamJSON(map[string]string{"chat": "f_team", "identity": "user"}),
		Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"}),
		LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "deviceModel 存的是设备型号，电话号码"}), // i18n-ignore: test fixture
		OriginKind: connectorwire.SentOriginInboxAgent,
		EditReason: proto.VoiceLintEditReasonFactError,
	})
	env.addEditedCard(18, "lark", "f_team", "收到，我看下。要不我先帮你把文档改了？", "收到，我看下") // i18n-ignore: test fixture
	env.addEditedCard(19, "lark", "f_team", "Please review the plan.", "Please review the plan: https://example.com/p/1")
	// 1 EN tone edit in bilingual chat must NOT merge with ZH tone edits.
	env.addEditedCard(20, "lark", "f_team", "Dear team, please find attached the update.", "Hi team, update below.")
	// 2nd ZH tone edit via node gate proxy RecordNodeSent format -> triggers ZH entity_style proposal!
	env.st.add(db.SentAsUser{
		ID:         30,
		At:         time.Now().UTC().Add(-10 * time.Minute),
		Connector:  connector.Lark,
		Action:     "POST /conversations/f_team/messages",
		Text:       "行，按这个走", // i18n-ignore: test fixture
		Target:     mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/f_team/messages", "conversation": "f_team"}),
		Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"}),
		LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "interaction_id": "ix_1", "edited_from": "非常感谢，我们就按照这个方案推进。"}), // i18n-ignore: test fixture
	})

	env.s.memoryDreams().DreamStyleNow(ctx)

	// Zero LLM calls and ZERO automatic KB writes without human confirmation!
	if env.f.judged != 0 {
		t.Fatalf("deterministic pipeline made %d LLM calls, want 0", env.f.judged)
	}
	if c, _ := env.e.Store.Chat(groupChatID); c.CommunicationStyle != "" {
		t.Fatalf("KB written without human approval: %q", c.CommunicationStyle)
	}

	// Verify regression pool captured the fact/polarity fix (and NOT tone edits).
	regCases, err := memorydream.RegressionPoolAt(env.st).List(ctx)
	if err != nil || len(regCases) != 1 || regCases[0].OriginKind != assistantwire.MemoryDreamRegressionOriginKindInboxAgent {
		t.Fatalf("regression pool = (%+v, %v), want 1 inbox_agent case", regCases, err)
	}

	// Verify GET proposals returns 1 entity_style (ZH) + 1 global_boundary (unprompted_commitment), regression_count=1.
	resp := env.pendingProposals(t)
	if resp.RegressionCount != 1 {
		t.Fatalf("regression_count = %d, want 1", resp.RegressionCount)
	}
	var entityProp, boundaryProp *assistantwire.MemoryDreamProposal
	for i := range resp.Proposals {
		p := &resp.Proposals[i]
		if p.Scope == assistantwire.MemoryDreamProposalScopeEntityStyle {
			entityProp = p
		} else if p.Scope == assistantwire.MemoryDreamProposalScopeGlobalBoundary {
			boundaryProp = p
		}
	}
	if entityProp == nil || entityProp.EntityKey != kb.KindChat+":"+groupChatID || entityProp.Lang != assistantwire.MemoryDreamProposalLangZh || len(entityProp.Pairs) != 2 {
		t.Fatalf("unexpected entity proposal: %+v", entityProp)
	}
	if utf8.RuneCountInString(entityProp.After) > kb.CommunicationStyleMaxRunes || len(entityProp.After) > kb.CommunicationStyleMaxBytes {
		t.Fatalf("entity proposal exceeded KB limits: %q", entityProp.After)
	}
	if boundaryProp == nil || boundaryProp.EntityKey != memorydream.GlobalBoundaryEntityKey || boundaryProp.BoundaryPattern != assistantwire.MemoryDreamBoundaryPatternUnpromptedCommitment {
		t.Fatalf("unexpected global boundary proposal: %+v", boundaryProp)
	}

	// Non-owner authorization check: all 3 proposal routes must return 403!
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/assistant/memory/dreams/proposals"},
		{http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/" + string(entityProp.ID) + "/approve"},
		{http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/" + string(entityProp.ID) + "/reject"},
	} {
		code, _ := serveDreamStyleHTTP(t, env.s, route.method, route.path, roleExtension)
		if code != http.StatusForbidden {
			t.Fatalf("non-owner %s %s = %d, want 403", route.method, route.path, code)
		}
	}

	// Approve entity_style proposal -> writes KB, records in MemoryDreamStatus.History, supports 1-click atomic Undo!
	code, body := serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/"+string(entityProp.ID)+"/approve", "")
	if code != http.StatusOK {
		t.Fatalf("approve entity proposal = %d: %s", code, body)
	}
	var approvedEntity assistantwire.MemoryDreamProposalDecisionResponse
	if err := json.Unmarshal(body, &approvedEntity); err != nil {
		t.Fatal(err)
	}
	if approvedEntity.Proposal.Status != assistantwire.MemoryDreamProposalStatusApproved || approvedEntity.AppliedRun == nil {
		t.Fatalf("unexpected approve response: %+v", approvedEntity)
	}
	c, ok := env.e.Store.Chat(groupChatID)
	if !ok || c.CommunicationStyle != entityProp.After {
		t.Fatalf("KB communication_style after approve = %q (ok=%v), want %q", c.CommunicationStyle, ok, entityProp.After)
	}
	if len(c.LockedFields) != 0 {
		t.Fatalf("approve locked fields unexpectedly: %+v", c.LockedFields)
	}
	// Double-approve returns 409 Conflict.
	if dupCode, _ := serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/"+string(entityProp.ID)+"/approve", ""); dupCode != http.StatusConflict {
		t.Fatalf("double approve = %d, want 409", dupCode)
	}
	// 1-click Undo reverts KB back to ""!
	undoCode, undoBody := serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/"+string(approvedEntity.AppliedRun.ID)+"/undo", "")
	if undoCode != http.StatusOK {
		t.Fatalf("undo entity style = %d: %s", undoCode, undoBody)
	}
	if cAfterUndo, _ := env.e.Store.Chat(groupChatID); cAfterUndo.CommunicationStyle != "" {
		t.Fatalf("KB style after undo = %q, want empty", cAfterUndo.CommunicationStyle)
	}

	// Approve global_boundary proposal -> persists in assistant.outbound_global_boundaries & supports 1-click Undo!
	code, body = serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/"+string(boundaryProp.ID)+"/approve", "")
	if code != http.StatusOK {
		t.Fatalf("approve global boundary = %d: %s", code, body)
	}
	var approvedBoundary assistantwire.MemoryDreamProposalDecisionResponse
	if err := json.Unmarshal(body, &approvedBoundary); err != nil {
		t.Fatal(err)
	}
	active, err := memorydream.GlobalBoundariesAt(env.st).ActiveGuidance(ctx)
	if err != nil || len(active) != 1 {
		t.Fatalf("active global boundaries = (%v, %v), want 1", active, err)
	}
	if undoCode, _ := serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/"+string(approvedBoundary.AppliedRun.ID)+"/undo", ""); undoCode != http.StatusOK {
		t.Fatalf("undo global boundary = %d, want 200", undoCode)
	}
	if activeAfter, _ := memorydream.GlobalBoundariesAt(env.st).ActiveGuidance(ctx); len(activeAfter) != 0 {
		t.Fatalf("global boundaries after undo = %v, want empty", activeAfter)
	}

	// Crosswalk + Person fallback + Reject flow: rejected proposal advances watermark and is NEVER re-proposed!
	env.ageCheckedAt(t)
	env.addEditedCard(40, "lark", "f_cw", "您好，麻烦看下这个方案。", "看下这个方案")           // i18n-ignore: test fixture
	env.addEditedCard(42, "larkcli", "oc_cw", "非常感谢您的支持，辛苦了！", "收到，谢了")       // i18n-ignore: test fixture
	env.addEditedCard(50, "larkcli", "ou_lin", "您好，请问今天方便对齐吗？", "今天啥时候方便碰一下") // i18n-ignore: test fixture
	env.addEditedCard(51, "lark", "ou_lin", "好的，我已经帮您更新完毕。", "改好了")           // i18n-ignore: test fixture
	for i, pair := range [][2]string{
		{"Dear Alice, please find attached the updated proposal.", "Hi Alice, updated proposal below."},
		{"Please do not hesitate to reach out if you have any questions.", "Let me know if anything looks off."},
	} {
		env.st.add(db.SentAsUser{
			ID:         int64(60 + i),
			At:         time.Now().UTC().Add(-20 * time.Minute),
			Connector:  "mail",
			Action:     "message_send",
			Text:       pair[1],
			Target:     mustMarshalDreamJSON(map[string]any{"to": []string{"alice@example.com"}, "account_id": "acct1", "identity": "user"}),
			Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"}),
			LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": pair[0]}),
		})
	}
	env.s.memoryDreams().DreamStyleNow(ctx)
	pending := env.pendingProposals(t).Proposals
	if len(pending) != 3 {
		t.Fatalf("crosswalk + lark person + mail person pending = %d, want 3 (%+v)", len(pending), pending)
	}
	// Reject crosswalk proposal and approve the two person proposals.
	for _, p := range pending {
		if p.EntityKey == kb.KindChat+":"+cwGW {
			if rc, rb := serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/"+string(p.ID)+"/reject", ""); rc != http.StatusOK {
				t.Fatalf("reject crosswalk = %d: %s", rc, rb)
			}
		} else {
			if ac, ab := serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/"+string(p.ID)+"/approve", ""); ac != http.StatusOK {
				t.Fatalf("approve person %s = %d: %s", p.EntityKey, ac, ab)
			}
		}
	}
	if cGW, _ := env.e.Store.Chat(cwGW); cGW.CommunicationStyle != "" {
		t.Fatalf("rejected crosswalk proposal wrote KB: %q", cGW.CommunicationStyle)
	}
	if pLin, _ := env.e.Store.Person(personID); pLin.CommunicationStyle == "" {
		t.Fatal("approved lark person did not write KB")
	}
	if pMail, _ := env.e.Store.Person(mailPersonID); pMail.CommunicationStyle == "" {
		t.Fatal("approved mail person did not write KB")
	}
	// Next day re-run must NOT re-propose the rejected crosswalk edits!
	env.ageCheckedAt(t)
	env.s.memoryDreams().DreamStyleNow(ctx)
	if afterReRun := env.pendingProposals(t).Proposals; len(afterReRun) != 0 {
		t.Fatalf("rejected proposal was re-proposed: %+v", afterReRun)
	}
}

func TestMemoryDreamStyleFilteringRules(t *testing.T) {
	ctx := t.Context()
	env := newDreamStyleTestEnv(t)

	chatID := kb.ChatID("lark", "f_filter")
	if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_filter", Kind: "group", Name: "Filter Chat"}); err != nil {
		t.Fatal(err)
	}

	recalledAt := time.Now().UTC().Add(-5 * time.Minute)
	origin := mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"})
	userTarget := mustMarshalDreamJSON(map[string]string{"chat": "f_filter", "identity": "user"})
	botTarget := mustMarshalDreamJSON(map[string]string{"chat": "f_filter", "identity": "bot"})
	noIdentityTarget := mustMarshalDreamJSON(map[string]string{"chat": "f_filter"})

	env.st.add(
		db.SentAsUser{ID: 1, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "pending", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 2, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "failed_or_unknown", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 3, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "refused", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 4, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "already_delivered", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 5, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 6, At: time.Now(), Connector: "larkcli", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 7, At: time.Now(), Connector: "larkcli", Text: "收到", Target: botTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 28, At: time.Now(), Connector: "larkcli", Text: "好滴，这就看下", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "selected_sender": "larkcli:bot", "edited_from": "您好，我马上确认"})},                                                                                           // i18n-ignore: test fixture
		db.SentAsUser{ID: 29, At: time.Now(), Connector: "larkcli", Text: "下午同步你", Target: mustMarshalDreamJSON(map[string]string{"chat": "f_filter", "identity": "user", "chat_scope": "bot_dm"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "您好，下午给您同步"})},                                 // i18n-ignore: test fixture
		db.SentAsUser{ID: 30, At: time.Now(), Connector: connector.Lark, Text: "行，按这个走", Target: mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/f_filter/messages", "conversation": "f_filter", "identity": "bot"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "非常感谢，按此推进"})}, // i18n-ignore: test fixture
		db.SentAsUser{ID: 8, At: time.Now(), Connector: "larkcli", Text: "收到", Target: noIdentityTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 9, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "standing_authorization", "outcome": "sent", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 10, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "user_direct", "outcome": "sent", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 11, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "answered_by": "assistant", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 12, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, RecalledAt: &recalledAt, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 13, At: time.Now(), Connector: "lark", Text: "收到，我看下", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent"})},
		db.SentAsUser{ID: 14, At: time.Now(), Connector: "lark", Text: "收到，我看下", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "收到，我看下"})},
		db.SentAsUser{ID: 15, At: time.Now(), Connector: "lark", Text: "  收到，\n\t我看下  ", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "收到， 我看下"})},
		db.SentAsUser{ID: 16, At: time.Now(), Connector: "lark", Text: "收到 [图片]", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "收到 [附件]"})},
		db.SentAsUser{ID: 17, At: time.Now(), Connector: "lark", Text: strings.Repeat("今天下午三点开会，请大家准时参加，", 35) + "议题如下", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": strings.Repeat("今天下午三点开会，请大家准时参加，", 35) + "…"})},
		db.SentAsUser{ID: 18, At: time.Now(), Connector: "lark", Text: "收到，我看下", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "[Message truncated]"})},
		db.SentAsUser{ID: 22, At: time.Now(), Connector: "lark", Text: "Hello team please review the summary below", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "Hello team please review the summary" + strings.Repeat("   ", connector.SentTextMost/3) + "…"})},
		db.SentAsUser{ID: 23, At: time.Now(), Connector: connector.Lark, Text: "Short edit", Target: mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/f_filter/reactions", "conversation": "f_filter"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "Formal draft"})},
		db.SentAsUser{ID: 24, At: time.Now(), Connector: connector.Lark, Text: "Short edit", Target: mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/f_filter/files", "conversation": "f_filter"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "Formal draft"})},
		db.SentAsUser{ID: 25, At: time.Now(), Connector: connector.Lark, Text: "Short edit", Target: mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/*/messages/m1/replies", "conversation": "f_filter"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "Formal draft"})},
		db.SentAsUser{ID: 26, At: time.Now(), Connector: connector.Lark, Text: "Short edit", Target: mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/f_filter/messages/*/replies", "conversation": "f_filter"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "Formal draft"})},
		db.SentAsUser{ID: 27, At: time.Now(), Connector: connector.Lark, Text: "Short edit", Target: mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/f_other/messages/m1/replies", "conversation": "f_filter"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "Formal draft"})},
		db.SentAsUser{ID: 19, At: time.Now(), Connector: "lark", Text: "收到", Target: json.RawMessage(`{bad`), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "您好"})},
		db.SentAsUser{ID: 20, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: json.RawMessage(`{bad`), LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "您好"})},
		db.SentAsUser{ID: 21, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: json.RawMessage(`{bad`)},
	)

	env.s.memoryDreams().DreamStyleNow(ctx)
	if resp := env.pendingProposals(t); len(resp.Proposals) != 0 || resp.RegressionCount != 0 {
		t.Fatalf("filtered-out rows leaked proposals/regressions: %+v", resp)
	}
}

func TestMemoryDreamStyleWatermarksAndCaps(t *testing.T) {
	ctx := t.Context()
	env := newDreamStyleTestEnv(t)

	chatA := kb.ChatID("lark", "f_a")
	chatB := kb.ChatID("lark", "f_b")
	for _, c := range []*kb.Chat{
		{ID: chatA, Source: "lark", SourceID: "f_a", Kind: "group", Name: "Chat A"},
		{ID: chatB, Source: "lark", SourceID: "f_b", Kind: "group", Name: "Chat B"},
	} {
		if err := env.e.Store.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}

	// Entity A has 2 edits (10, 50); Entity B has 1 edit at EARLIER ID 40.
	env.addEditedCard(10, "lark", "f_a", "您好，已经确认。", "确认了")    // i18n-ignore: test fixture
	env.addEditedCard(40, "lark", "f_b", "您好，请查收文档。", "文档放这了") // i18n-ignore: test fixture
	env.addEditedCard(50, "lark", "f_a", "非常感谢，稍后跟进。", "回头看")  // i18n-ignore: test fixture

	env.s.memoryDreams().DreamStyleNow(ctx)
	resp := env.pendingProposals(t)
	if len(resp.Proposals) != 1 || resp.Proposals[0].EntityKey != kb.KindChat+":"+chatA {
		t.Fatalf("run 1 proposals = %+v, want only Entity A", resp.Proposals)
	}
	if code, _ := serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/"+string(resp.Proposals[0].ID)+"/approve", ""); code != http.StatusOK {
		t.Fatalf("approve Entity A = %d", code)
	}
	wmKeyA := memorydream.StyleLangWatermarkKey(kb.KindChat+":"+chatA, assistantwire.MemoryDreamProposalLangZh)
	if env.progress(t).Entities[wmKeyA].LastProcessedID != 50 {
		t.Fatalf("Entity A watermark = %d, want 50", env.progress(t).Entities[wmKeyA].LastProcessedID)
	}

	// Add 2nd edit for Entity B at ID=60: earlier ID 40 must NOT have been swallowed by Entity A's 50!
	env.addEditedCard(60, "lark", "f_b", "非常感谢您的配合。", "多谢") // i18n-ignore: test fixture
	env.ageCheckedAt(t)
	env.s.memoryDreams().DreamStyleNow(ctx)
	resp2 := env.pendingProposals(t)
	if len(resp2.Proposals) != 1 || resp2.Proposals[0].EntityKey != kb.KindChat+":"+chatB || len(resp2.Proposals[0].Pairs) != 2 {
		t.Fatalf("Entity B 2nd edit proposals = %+v", resp2.Proposals)
	}

	// Verify per-run proposal cap (<= 5).
	envCap := newDreamStyleTestEnv(t)
	rowID := int64(100)
	for i := range memorydream.DreamStyleMaxEntities + 2 {
		fid := fmt.Sprintf("f_cap_%d", i)
		if err := envCap.e.Store.PutChat(&kb.Chat{ID: kb.ChatID("lark", fid), Source: "lark", SourceID: fid, Kind: "group", Name: fid}); err != nil {
			t.Fatal(err)
		}
		for j := range 2 {
			rowID++
			envCap.addEditedCard(rowID, "lark", fid, fmt.Sprintf("Dear team, please review formal draft %d-%d.", i, j), fmt.Sprintf("Short edit %d-%d", i, j))
		}
	}
	envCap.s.memoryDreams().DreamStyleNow(ctx)
	if got := len(envCap.pendingProposals(t).Proposals); got != memorydream.DreamStyleMaxEntities {
		t.Fatalf("per-run entity proposal cap = %d, want %d", got, memorydream.DreamStyleMaxEntities)
	}

}

func TestMemoryDreamStyleLockConflictsAndEntityGuards(t *testing.T) {
	ctx := t.Context()

	t.Run("user-locked communication_style skips proposal and advances watermark", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_locked")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_locked", Kind: "group", Name: "Locked Chat"}); err != nil {
			t.Fatal(err)
		}
		lockedStyle := "Manual user style"
		if _, err := env.e.Apply(kb.KindChat, chatID, kb.Update{CommunicationStyle: &lockedStyle}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_locked", "Dear team, formal draft one.", "Casual edit one")
		env.addEditedCard(20, "lark", "f_locked", "Dear team, formal draft two.", "Casual edit two")
		env.s.memoryDreams().DreamStyleNow(ctx)
		if len(env.pendingProposals(t).Proposals) != 0 {
			t.Fatal("locked entity unexpectedly created proposal")
		}
		if wm := env.progress(t).Entities[kb.KindChat+":"+chatID].LastProcessedID; wm != 20 {
			t.Fatalf("locked entity watermark = %d, want 20", wm)
		}
	})

	t.Run("concurrent lock, visibility exclusion, or style edit returns 409 on approve", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_race")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_race", Kind: "group", Name: "Race Chat"}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_race", "Dear team, formal draft one.", "Casual edit one")
		env.addEditedCard(20, "lark", "f_race", "Dear team, formal draft two.", "Casual edit two")
		env.s.memoryDreams().DreamStyleNow(ctx)
		props := env.pendingProposals(t).Proposals
		if len(props) != 1 {
			t.Fatalf("proposals = %d, want 1", len(props))
		}
		// User edits and locks communication_style before clicking Approve.
		pinned := "User locked mid-flight"
		if _, err := env.e.Apply(kb.KindChat, chatID, kb.Update{CommunicationStyle: &pinned}); err != nil {
			t.Fatal(err)
		}
		if code, _ := serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/"+string(props[0].ID)+"/approve", ""); code != http.StatusConflict {
			t.Fatalf("approve on concurrently locked chat = %d, want 409", code)
		}
		if c, _ := env.e.Store.Chat(chatID); c.CommunicationStyle != pinned {
			t.Fatalf("locked style overwritten: %q", c.CommunicationStyle)
		}
	})

	t.Run("entity mapping guards: unknown, bot, and multi-recipient mail never propose or create KB entities", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		botChatID := kb.ChatID("lark", "f_bot")
		if err := env.e.Store.PutChat(&kb.Chat{ID: botChatID, Source: "lark", SourceID: "f_bot", Kind: "bot", Name: "Helper Bot"}); err != nil {
			t.Fatal(err)
		}
		botPersonID := kb.PersonID("lark", "ou_bot_peer")
		if err := env.e.Store.PutPerson(&kb.Person{ID: botPersonID, Source: "lark", SourceID: "ou_bot_peer", Name: "Bot Peer", Chats: []string{botChatID}}); err != nil {
			t.Fatal(err)
		}
		mailPersonID := kb.PersonID("mail", "bob@example.com")
		if err := env.e.Store.PutPerson(&kb.Person{ID: mailPersonID, Source: "mail", SourceID: "bob@example.com", Name: "Bob"}); err != nil {
			t.Fatal(err)
		}
		for i := range 2 {
			env.addEditedCard(int64(10+i), "larkcli", "oc_nonexistent", "Dear team, formal draft", "Short reply")
			env.addEditedCard(int64(20+i), "larkcli", "ou_nonexistent", "Dear team, formal draft", "Short reply")
			env.addEditedCard(int64(30+i), "lark", "f_bot", "Dear team, formal draft", "Short reply")
			env.addEditedCard(int64(40+i), "lark", "ou_bot_peer", "Dear team, formal draft", "Short reply")
			env.st.add(db.SentAsUser{
				ID:         int64(60 + i),
				At:         time.Now().UTC(),
				Connector:  "mail",
				Action:     "message_send",
				Text:       "Short reply",
				Target:     mustMarshalDreamJSON(map[string]any{"to": []string{"bob@example.com"}, "cc": []string{"carol@example.com"}, "identity": "user"}),
				Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"}),
				LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "Dear Bob, formal draft"}),
			})
		}
		env.s.memoryDreams().DreamStyleNow(ctx)
		if len(env.pendingProposals(t).Proposals) != 0 {
			t.Fatal("forbidden entity mappings created proposals")
		}
		if _, ok := env.e.Store.Chat(kb.ChatID("larkcli", "oc_nonexistent")); ok {
			t.Fatal("hallucinated kb.Chat was created")
		}
	})
}

func TestMemoryDreamStylePrivacyVisibilitySensitivityAndOriginIsolation(t *testing.T) {
	ctx := t.Context()

	t.Run("visibility chats, direct_chats, quarantine, sensitivity, and corrupt meta fail closed", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		gExcl := kb.ChatID("lark", "f_excl")
		dmChat := kb.ChatID("lark", "f_dm")
		gQuar := kb.ChatID("lark", "f_quar")
		gHealth := kb.ChatID("lark", "f_health")
		gSensProj := kb.ChatID("lark", "f_sens_proj")
		dmSensPeer := kb.ChatID("lark", "f_dm_sens_peer")
		sensPersonID := kb.PersonID("lark", "ou_sens")
		gClean := kb.ChatID("lark", "f_clean")

		if err := env.e.Store.PutProject(&kb.Project{Slug: "health-proj", Name: "Health Proj", Kind: "short", Status: "active", Tagging: kb.Tagging{Tags: []string{"健康"}}}); err != nil { // i18n-ignore: test fixture
			t.Fatal(err)
		}
		if err := env.e.Store.PutPerson(&kb.Person{ID: sensPersonID, Source: "lark", SourceID: "ou_sens", Name: "Doctor", Tagging: kb.Tagging{Tags: []string{"medical"}}}); err != nil {
			t.Fatal(err)
		}
		for _, c := range []*kb.Chat{
			{ID: gExcl, Source: "lark", SourceID: "f_excl", Kind: "group", Name: "Excluded"},
			{ID: dmChat, Source: "lark", SourceID: "f_dm", Kind: "dm", Name: "Private DM"},
			{ID: gQuar, Source: "lark", SourceID: "f_quar", Kind: "group", Name: "Quarantined"},
			{ID: gHealth, Source: "lark", SourceID: "f_health", Kind: "group", Name: "Health Chat", Tagging: kb.Tagging{Tags: []string{"health"}}},
			{ID: gSensProj, Source: "lark", SourceID: "f_sens_proj", Kind: "group", Name: "Proj Chat", Projects: []string{"health-proj"}},
			{ID: dmSensPeer, Source: "lark", SourceID: "f_dm_sens_peer", Kind: "dm", Name: "Sens Peer DM", People: []string{sensPersonID}},
			{ID: gClean, Source: "lark", SourceID: "f_clean", Kind: "group", Name: "Clean Group"},
		} {
			if err := env.e.Store.PutChat(c); err != nil {
				t.Fatal(err)
			}
		}
		corruptDir := env.e.Store.Path(kb.KindChat, kb.ChatID("lark", "f_corrupt"))
		if err := os.MkdirAll(corruptDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(corruptDir, "meta.json"), []byte(`{corrupt`), 0o600); err != nil {
			t.Fatal(err)
		}

		env.in.cfg.Visibility = &assistantwire.InboxVisibilityConfig{Chats: []string{"f_excl"}, DirectChats: true}
		env.s.inbox.mu.Lock()
		env.s.inbox.items["it_quar"] = &InboxItem{ID: "it_quar", Source: "lark", Kind: KindGroup, VisibilityExcluded: true, Lark: &InboxLark{FeedID: "f_quar", IsGroup: true}}
		env.s.inbox.loaded.Store(true)
		env.s.inbox.mu.Unlock()

		for idx, feed := range []string{"f_excl", "f_dm", "f_quar", "f_health", "f_sens_proj", "f_dm_sens_peer", "f_corrupt", "f_clean"} {
			for j := range 2 {
				env.addEditedCard(int64(100+idx*10+j), "lark", feed, fmt.Sprintf("Dear team, formal draft %d", j), fmt.Sprintf("Casual edit %d", j))
			}
		}

		env.s.memoryDreams().DreamStyleNow(ctx)
		props := env.pendingProposals(t).Proposals
		if len(props) != 1 || props[0].EntityKey != kb.KindChat+":"+gClean {
			t.Fatalf("only gClean should propose; got %+v", props)
		}
	})

	t.Run("origin isolation blocks health, noted, guest, unknown, infoTagWaiting, and kbWriteCheck", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_origin_test")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_origin_test", Kind: "group", Name: "Origin Test"}); err != nil {
			t.Fatal(err)
		}
		env.f.sessions["server"] = append(env.f.sessions["server"],
			proto.Session{SessionID: "sess_health", Assistant: true, Space: SpaceHealth, Status: proto.StatusDone},
		)
		env.s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "server", SessionID: "sess_noted", Space: SpaceHealth}})
		if err := env.s.guestSet(ctx, "server", "sess_guest", []string{"lark_send"}); err != nil {
			t.Fatal(err)
		}
		env.s.originSet(ctx, "server", "sess_ext", OriginExtension, "", "thirdparty")

		addWithOrigin := func(id int64, mach, sess, before, after string) {
			env.st.add(db.SentAsUser{
				ID:         id,
				At:         time.Now().UTC(),
				Connector:  "lark",
				Action:     "message_send",
				Text:       after,
				Target:     mustMarshalDreamJSON(map[string]string{"chat": "f_origin_test", "identity": "user"}),
				Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": mach, "session_id": sess}),
				LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": before}),
			})
		}
		for i := range 2 {
			addWithOrigin(int64(10+i), "server", "sess_health", "Dear team, formal draft", "Casual edit")
			addWithOrigin(int64(20+i), "server", "sess_noted", "Dear team, formal draft", "Casual edit")
			addWithOrigin(int64(30+i), "server", "sess_guest", "Dear team, formal draft", "Casual edit")
			addWithOrigin(int64(40+i), "server", "sess_ext", "Dear team, formal draft", "Casual edit")
			addWithOrigin(int64(50+i), "server", "sess_unknown", "Dear team, formal draft", "Casual edit")
			addWithOrigin(int64(60+i), "other-machine", "main", "Dear team, formal draft", "Casual edit")
		}
		// Add 1 clean + 1 sensitive diff on main -> only 1 survives (< 2).
		addWithOrigin(70, "server", "main", "Dear team, formal draft 1", "Casual edit 1")
		addWithOrigin(71, "server", "main", "Dear team, formal draft 2", "SENSITIVE_MARKER casual edit 2")

		checkedCtx := kb.WithWriteCheck(ctx, func(text string) error {
			if strings.Contains(text, "SENSITIVE_MARKER") {
				return errors.New("sensitive blocked")
			}
			return nil
		})
		env.s.memoryDreams().DreamStyleNow(checkedCtx)
		if len(env.pendingProposals(t).Proposals) != 0 {
			t.Fatal("isolated/sensitive origins created proposals")
		}
	})
}

func TestMemoryDreamTickStyleIndependentOfQuietMainSession(t *testing.T) {
	ctx := t.Context()
	env := newDreamStyleTestEnv(t)

	mainBefore := memorydream.Progress{
		Machine: "server", Session: "main", Seq: 10, History: "h1",
		CheckedAt: time.Now().UTC().Add(-25 * time.Hour),
	}
	if err := env.st.PutSetting(ctx, memorydream.ProgressKey, mainBefore); err != nil {
		t.Fatal(err)
	}
	env.f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{
			"history": "h1",
			"items": []proto.Item{
				{Seq: 10, Role: "user", Kind: proto.KindText, Text: "Already processed"},
				{Seq: 11, Role: "user", Kind: proto.KindText, Text: "Wake prompt", Wake: true},
			},
		}, nil
	})

	chatID := kb.ChatID("lark", "f_indep")
	if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_indep", Kind: "group", Name: "Independent Chat"}); err != nil {
		t.Fatal(err)
	}
	env.addEditedCard(10, "lark", "f_indep", "您好，麻烦查收一下", "发你了")    // i18n-ignore: test fixture
	env.addEditedCard(20, "lark", "f_indep", "非常感谢，随时沟通", "收到，回头聊") // i18n-ignore: test fixture

	env.s.memoryDreams().DreamTickNow(ctx)

	if env.h.reads != 0 || len(env.h.writes) != 0 {
		t.Fatalf("main preferences pass unexpectedly ran: reads=%d writes=%d", env.h.reads, len(env.h.writes))
	}
	var mainAfter memorydream.Progress
	if _, err := env.st.Setting(ctx, memorydream.ProgressKey, &mainAfter); err != nil {
		t.Fatal(err)
	}
	if mainAfter != mainBefore {
		t.Fatalf("main progress mutated: got %+v, want %+v", mainAfter, mainBefore)
	}
	props := env.pendingProposals(t).Proposals
	if len(props) != 1 || props[0].EntityKey != kb.KindChat+":"+chatID {
		t.Fatalf("style dream tick proposals = %+v, want 1 for %s", props, chatID)
	}
	if c, _ := env.e.Store.Chat(chatID); c.CommunicationStyle != "" {
		t.Fatalf("KB written before approval: %q", c.CommunicationStyle)
	}
}

func TestMemoryDreamStylePass1Regressions(t *testing.T) {
	ctx := t.Context()

	t.Run("concurrent approve and reject never split-brain", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_race_ar")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_race_ar", Kind: "group", Name: "Race AR"}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_race_ar", "Dear team, formal draft one.", "Short edit one")
		env.addEditedCard(20, "lark", "f_race_ar", "Dear team, formal draft two.", "Short edit two")
		env.s.memoryDreams().DreamStyleNow(ctx)
		props := env.pendingProposals(t).Proposals
		if len(props) != 1 {
			t.Fatalf("proposals = %d, want 1", len(props))
		}
		propID := props[0].ID

		start := make(chan struct{})
		var approveCode, rejectCode int
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			approveCode, _ = serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/"+string(propID)+"/approve", "")
		}()
		go func() {
			defer wg.Done()
			<-start
			rejectCode, _ = serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/"+string(propID)+"/reject", "")
		}()
		close(start)
		wg.Wait()

		okCount := 0
		conflictCount := 0
		for _, c := range []int{approveCode, rejectCode} {
			if c == http.StatusOK {
				okCount++
			} else if c == http.StatusConflict {
				conflictCount++
			}
		}
		if okCount != 1 || conflictCount != 1 {
			t.Fatalf("concurrent approve/reject codes = (%d, %d), want one 200 and one 409", approveCode, rejectCode)
		}
		rec, found, err := memorydream.ProposalsAt(env.st).Get(ctx, propID)
		if err != nil || !found {
			t.Fatalf("Get proposal = (%v, %v)", found, err)
		}
		c, _ := env.e.Store.Chat(chatID)
		if rejectCode == http.StatusOK {
			if rec.Status != assistantwire.MemoryDreamProposalStatusRejected || c.CommunicationStyle != "" {
				t.Fatalf("reject won but split-brain occurred: status=%q kb=%q", rec.Status, c.CommunicationStyle)
			}
		} else {
			if rec.Status != assistantwire.MemoryDreamProposalStatusApproved || c.CommunicationStyle != rec.After {
				t.Fatalf("approve won but state diverged: status=%q kb=%q want=%q", rec.Status, c.CommunicationStyle, rec.After)
			}
		}
	})

	t.Run("concurrent approve and approve returns one 200 one 409 with single history entry", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_race_aa")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_race_aa", Kind: "group", Name: "Race AA"}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_race_aa", "Dear team, formal draft one.", "Short edit one")
		env.addEditedCard(20, "lark", "f_race_aa", "Dear team, formal draft two.", "Short edit two")
		env.s.memoryDreams().DreamStyleNow(ctx)
		propID := env.pendingProposals(t).Proposals[0].ID

		start := make(chan struct{})
		codes := make([]int, 2)
		var wg sync.WaitGroup
		wg.Add(2)
		for i := range 2 {
			go func(idx int) {
				defer wg.Done()
				<-start
				codes[idx], _ = serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/"+string(propID)+"/approve", "")
			}(i)
		}
		close(start)
		wg.Wait()

		if !((codes[0] == http.StatusOK && codes[1] == http.StatusConflict) || (codes[1] == http.StatusOK && codes[0] == http.StatusConflict)) {
			t.Fatalf("concurrent approve/approve codes = %v, want {200, 409}", codes)
		}
		status, err := memorydream.At(env.st).Status(ctx, true, "", time.Now())
		if err != nil || len(status.History) != 1 || status.History[0].State != assistantwire.MemoryDreamStateChanged {
			t.Fatalf("history = %+v (err=%v), want 1 changed entry and zero failed entries", status.History, err)
		}
	})

	t.Run("crash after KB apply settles both history and proposal on recovery", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_crash")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_crash", Kind: "group", Name: "Crash Chat"}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_crash", "Dear team, formal draft one.", "Short edit one")
		env.addEditedCard(20, "lark", "f_crash", "Dear team, formal draft two.", "Short edit two")
		env.s.memoryDreams().DreamStyleNow(ctx)
		propID := env.pendingProposals(t).Proposals[0].ID

		now := time.Now().UTC()
		runID := memorydream.NewOperationID(now, "crash1234567")
		rec, err := memorydream.ProposalsAt(env.st).ClaimApplying(ctx, propID, runID)
		if err != nil {
			t.Fatalf("ClaimApplying: %v", err)
		}
		run, err := memorydream.At(env.st).BeginWithID(ctx, assistantwire.MemoryDreamKindCommunicationStyle, runID, now)
		if err != nil {
			t.Fatalf("BeginWithID: %v", err)
		}
		rev, err := env.e.CommunicationStyleDreamRevision(string(assistantwire.MemoryDreamStyleChat), chatID, "")
		if err != nil {
			t.Fatalf("rev: %v", err)
		}
		change := memorydream.Change{
			Before: "", After: rec.After, Summary: rec.Summary, Sources: rec.Sources,
			StyleKind: assistantwire.MemoryDreamStyleChat, StyleID: assistantwire.MemoryDreamStyleEntityID(chatID), StyleRevision: rev,
			ProposalID: propID, StyleWatermarkKey: memorydream.StyleLangWatermarkKey(rec.EntityKey, rec.Lang), StyleWatermark: rec.MaxRowID,
		}
		if err := env.s.memoryDreams().PrepareDreamChangeNow(ctx, run, change); err != nil {
			t.Fatalf("prepare: %v", err)
		}
		if state, err := env.e.ApplyCommunicationStyleDream(string(assistantwire.MemoryDreamStyleChat), chatID, string(runID), rev, "", rec.After); err != nil || state != kb.CommunicationStyleDreamApplied {
			t.Fatalf("Apply = (%q, %v)", state, err)
		}

		// Simulate restart before finishMemoryDreamRun ran.
		env.s.memoryDreams().RecoverDreamRunsNow(ctx)

		got, ok, err := memorydream.ProposalsAt(env.st).Get(ctx, propID)
		if err != nil || !ok || got.Status != assistantwire.MemoryDreamProposalStatusApproved || got.AppliedRunID != runID || got.ApplyingRunID != "" {
			t.Fatalf("recovered proposal = (%+v, ok=%v, err=%v), want approved with runID", got, ok, err)
		}
		if len(env.pendingProposals(t).Proposals) != 0 {
			t.Fatal("recovered proposal still listed as pending")
		}
		status, err := memorydream.At(env.st).Status(ctx, true, "", time.Now())
		if err != nil || len(status.History) != 1 || status.History[0].ID != runID || status.History[0].State != assistantwire.MemoryDreamStateChanged {
			t.Fatalf("recovered history = %+v (err=%v)", status.History, err)
		}
	})

	t.Run("bilingual chat isolates ZH and EN watermarks across approve and reject", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_bi")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_bi", Kind: "group", Name: "Bilingual Chat"}); err != nil {
			t.Fatal(err)
		}
		// 1 held ZH edit (id=10) + 2 EN edits (id=20, 30).
		env.addEditedCard(10, "lark", "f_bi", "您好，非常感谢您的支持。", "多谢") // i18n-ignore: test fixture
		env.addEditedCard(20, "lark", "f_bi", "Dear team, formal draft one.", "Short edit one")
		env.addEditedCard(30, "lark", "f_bi", "Dear team, formal draft two.", "Short edit two")
		env.s.memoryDreams().DreamStyleNow(ctx)

		props := env.pendingProposals(t).Proposals
		if len(props) != 1 || props[0].Lang != assistantwire.MemoryDreamProposalLangEn {
			t.Fatalf("expected 1 EN proposal, got %+v", props)
		}
		// Rejecting EN proposal advances ONLY the EN language watermark (not ZH).
		if code, _ := serveDreamStyleHTTP(t, env.s, http.MethodPost, "/api/v1/assistant/memory/dreams/proposals/"+string(props[0].ID)+"/reject", ""); code != http.StatusOK {
			t.Fatalf("reject EN = %d, want 200", code)
		}

		// Adding 2nd ZH edit (id=40) must combine with held id=10 -> ZH proposal created!
		env.addEditedCard(40, "lark", "f_bi", "好的，麻烦您查收一下！", "发你了") // i18n-ignore: test fixture
		env.ageCheckedAt(t)
		env.s.memoryDreams().DreamStyleNow(ctx)
		props2 := env.pendingProposals(t).Proposals
		if len(props2) != 1 || props2[0].Lang != assistantwire.MemoryDreamProposalLangZh || len(props2[0].Pairs) != 2 {
			t.Fatalf("expected 1 ZH proposal combining id=10 and id=40, got %+v", props2)
		}
	})

	t.Run("post-hoc visibility hide, inbox config fail-closed, and locked-entity dismissal", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_vis")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_vis", Kind: "group", Name: "Vis Chat"}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_vis", "Dear team, formal draft one.", "Short edit one")
		env.addEditedCard(20, "lark", "f_vis", "Dear team, formal draft two.", "Short edit two")
		env.s.memoryDreams().DreamStyleNow(ctx)
		if len(env.pendingProposals(t).Proposals) != 1 {
			t.Fatal("expected initial pending proposal")
		}

		// Post-hoc visibility exclusion hides proposal immediately on GET.
		env.in.cfg.Visibility = &assistantwire.InboxVisibilityConfig{Chats: []string{"f_vis"}}
		if got := len(env.pendingProposals(t).Proposals); got != 0 {
			t.Fatalf("post-hoc hidden chat still leaked %d proposals", got)
		}
		env.in.cfg.Visibility = nil

		// Failing inbox config fails closed with 503.
		env.in.configErr = errors.New("inbox unreachable")
		if code, _ := serveDreamStyleHTTP(t, env.s, http.MethodGet, "/api/v1/assistant/memory/dreams/proposals", ""); code != http.StatusServiceUnavailable {
			t.Fatalf("GET proposals with inbox error = %d, want 503", code)
		}
		env.in.configErr = nil

		// Deleting the source conversation drops the proposal from GET /proposals.
		env.f.setSessions("server",
			proto.Session{SessionID: "main", Assistant: true, Status: proto.StatusDone},
			proto.Session{SessionID: "main2", Assistant: true, Status: proto.StatusDone},
		)
		setSettings(t, env.s, func(v *Settings) { v.Main = "main2" })
		if w := serve(env.s, http.MethodDelete, "/api/v1/assistant/conversations/main", `{"machine_id":"server"}`); w.Code != http.StatusOK {
			t.Fatalf("delete main conversation: HTTP %d: %s", w.Code, w.Body.String())
		}
		if got := len(env.pendingProposals(t).Proposals); got != 0 {
			t.Fatalf("proposal derived from deleted conversation still returned (%d)", got)
		}

		// Locking the entity dismisses the stale pending proposal on the next dream pass.
		pinned := "Owner pinned style"
		if _, err := env.e.Apply(kb.KindChat, chatID, kb.Update{CommunicationStyle: &pinned}); err != nil {
			t.Fatal(err)
		}
		env.ageCheckedAt(t)
		env.s.memoryDreams().DreamStyleNow(ctx)
		if pending, err := memorydream.ProposalsAt(env.st).ListPending(ctx); err != nil || len(pending) != 0 {
			t.Fatalf("stale proposal not dismissed for locked entity: pending=%d err=%v", len(pending), err)
		}
	})
}

func TestServiceSharesSingleMemoryDreamComponent(t *testing.T) {
	var literal Service
	if literal.memoryDreams() == nil || literal.memoryDreams() != literal.memoryDreams() {
		t.Fatal("Service.memoryDreams() must cache one shared Component per Service")
	}
}
