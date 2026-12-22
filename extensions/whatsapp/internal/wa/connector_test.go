package wa

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/kb"
	"github.com/nwverse/persona-extensions/pluginkit"
)

func setupSeededConn(t *testing.T, cfg Config) (*Conn, *fakeBackend, *Store, time.Time) {
	t.Helper()
	st, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	be := &fakeBackend{
		hasSession: true,
		connected:  true,
		account:    "Me (+12025550199)",
		jid:        "12025550199@s.whatsapp.net",
		lid:        "99990001@lid",
		avatars: map[string]*AvatarData{
			"12025550101@s.whatsapp.net": {ID: "av1", Mime: "image/jpeg", Data: []byte{0xff, 0xd8, 0xff, 0xd9}},
		},
	}
	conn := NewWithDeps(be, st, time.UTC, cfg)
	conn.now = func() time.Time { return now }
	conn.selfJID = be.jid
	conn.selfLID = be.lid
	conn.status = connector.Status{State: connector.StateOK, Account: be.account, Via: conn.viaLabel()}

	// Seed contacts and LID mapping.
	_ = st.UpsertContact(Contact{JID: "12025550101@s.whatsapp.net", LID: "11110001@lid", FullName: "Alice Chen", PushName: "Alice"})
	_ = st.UpsertContact(Contact{JID: "12025550102@s.whatsapp.net", PushName: "Bob"})

	// 1. Unread DM from Alice.
	_, _ = st.UpsertMessage(Message{
		ChatJID:    "12025550101@s.whatsapp.net",
		ID:         "DM1",
		SenderJID:  "12025550101@s.whatsapp.net",
		SenderName: "Alice Chen",
		Type:       "TEXT",
		Text:       "Hi, can you review the release checklist?",
		At:         now.Add(-10 * time.Minute),
	}, Chat{Kind: "dm", Name: "Alice Chen"}, true)
	_ = st.SetChatAvatar("12025550101@s.whatsapp.net", "av1", "https://pps.whatsapp.net/example")

	// 2. Group with an @mention.
	_, _ = st.UpsertMessage(Message{
		ChatJID:    "120363000000001@g.us",
		ID:         "GRP1",
		SenderJID:  "12025550102@s.whatsapp.net",
		SenderName: "Bob",
		Type:       "TEXT",
		Text:       "Regular chat message without mention",
		At:         now.Add(-20 * time.Minute),
	}, Chat{Kind: "group", Name: "Release Team", MemberCount: 8}, true)
	_, _ = st.UpsertMessage(Message{
		ChatJID:     "120363000000001@g.us",
		ID:          "GRP2",
		SenderJID:   "12025550101@s.whatsapp.net",
		SenderName:  "Alice Chen",
		Type:        "TEXT",
		Text:        "@me please confirm deployment window",
		At:          now.Add(-5 * time.Minute),
		MentionedMe: true,
	}, Chat{Kind: "group", Name: "Release Team", MemberCount: 8}, true)

	// 3. Group WITHOUT any @mention -> must NOT enter Inbox.
	_, _ = st.UpsertMessage(Message{
		ChatJID:    "120363000000002@g.us",
		ID:         "NOISY1",
		SenderJID:  "12025550102@s.whatsapp.net",
		SenderName: "Bob",
		Type:       "TEXT",
		Text:       "Random chatter",
		At:         now.Add(-3 * time.Minute),
	}, Chat{Kind: "group", Name: "Random Group"}, true)

	// 4. Muted DM -> must NOT enter Inbox.
	_, _ = st.UpsertMessage(Message{
		ChatJID:    "12025550103@s.whatsapp.net",
		ID:         "MUTE1",
		SenderJID:  "12025550103@s.whatsapp.net",
		SenderName: "Muted Contact",
		Type:       "TEXT",
		Text:       "Promo alert",
		At:         now.Add(-2 * time.Minute),
	}, Chat{Kind: "dm", Name: "Muted Contact"}, true)
	_ = st.SetChatMute("12025550103@s.whatsapp.net", -1)

	return conn, be, st, now
}

func TestInboxRulesTriageAndDirectReply(t *testing.T) {
	ctx := context.Background()

	// Without triage_rules: default TierAction + fallback RuleTier.
	conn, be, st, _ := setupSeededConn(t, DefaultConfig())
	things, err := conn.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := pluginkit.CheckThings(things, "", true); err != nil {
		t.Fatalf("CheckThings(no rules): %v", err)
	}
	if len(things) != 2 {
		t.Fatalf("expected 2 inbox things (1 DM + 1 mentioned group), got %d: %+v", len(things), things)
	}
	byThread := map[string]connector.InboxThing{}
	for _, th := range things {
		byThread[th.Thread] = th
	}
	dm := byThread["12025550101@s.whatsapp.net"]
	if dm.Kind != "dm" || dm.Tier != connector.TierAction || !dm.CanReply || dm.Read || dm.Done != "" || dm.OpenURL != "https://wa.me/12025550101" {
		t.Fatalf("unexpected DM inbox thing: %+v", dm)
	}
	grp := byThread["120363000000001@g.us"]
	if grp.Kind != "mention" || grp.Last != "GRP2" || !grp.CanReply || grp.Read {
		t.Fatalf("unexpected Group inbox thing: %+v", grp)
	}

	// With triage_rules: Tier cleared so hub model runs, Extra.RuleTier kept as fallback.
	rules := "工作群 @我 需要处理\n陌生私聊算噪音"
	conn2, _, _, _ := setupSeededConn(t, Config{QuietPresence: true, MaxStorageMB: 128, TriageRules: rules})
	things2, err := conn2.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := pluginkit.CheckThings(things2, rules, true); err != nil {
		t.Fatalf("CheckThings(with rules): %v", err)
	}
	for _, th := range things2 {
		if th.Tier != "" || th.Rules != rules || th.Extra == nil || th.Extra.RuleTier != string(connector.TierAction) {
			t.Fatalf("triage_rules stamping mismatch: %+v", th)
		}
	}

	// Inbox Reply sends once (deduplicated by ClientID), quotes in group, and marks DM replied.
	err = conn.Reply(ctx, connector.InboxReply{
		Thread:   "120363000000001@g.us",
		Last:     "GRP2",
		Text:     "Deployment window confirmed for 14:00 UTC.",
		ClientID: "req-inbox-1",
	})
	if err != nil {
		t.Fatalf("Inbox Reply: %v", err)
	}
	// Duplicate retry with same ClientID must be a no-op.
	if err := conn.Reply(ctx, connector.InboxReply{
		Thread:   "120363000000001@g.us",
		Last:     "GRP2",
		Text:     "Deployment window confirmed for 14:00 UTC.",
		ClientID: "req-inbox-1",
	}); err != nil {
		t.Fatalf("Inbox Reply retry: %v", err)
	}
	if len(be.sentTexts) != 1 || be.sentTexts[0].replyTo != "GRP2" {
		t.Fatalf("expected 1 quoted group reply, got %+v", be.sentTexts)
	}

	// Marking Alice's DM read elsewhere sets Read=true on next Collect.
	_ = st.SetChatRead("12025550101@s.whatsapp.net", true)
	thingsAfter, _ := conn.Collect(ctx)
	for _, th := range thingsAfter {
		if th.Thread == "12025550101@s.whatsapp.net" && !th.Read {
			t.Fatalf("expected Alice DM Read=true after SetChatRead, got %+v", th)
		}
	}
}

func TestArchiveThreadsAndMedia(t *testing.T) {
	ctx := context.Background()
	conn, _, _, _ := setupSeededConn(t, DefaultConfig())

	// 1. Archive streams batches with phone handles and advances cursor monotonically.
	batches, cur1, more, err := conn.Changes(ctx, "", 2)
	if err != nil || len(batches) != 2 || !more {
		t.Fatalf("Changes(page 1): len=%d more=%v err=%v", len(batches), more, err)
	}
	foundPhoneHandle := false
	for _, b := range batches {
		for _, m := range b.Messages {
			for _, h := range m.SenderHandles {
				if h.Kind == kb.HandlePhone && strings.HasPrefix(h.Value, "+1202") {
					foundPhoneHandle = true
				}
			}
		}
	}
	if !foundPhoneHandle {
		t.Fatalf("expected phone handle in archived messages: %+v", batches)
	}
	batches2, cur2, more2, err := conn.Changes(ctx, cur1, 10)
	if err != nil || len(batches2) == 0 || more2 {
		t.Fatalf("Changes(page 2): len=%d more=%v err=%v", len(batches2), more2, err)
	}
	// Third call with latest cursor returns zero new batches.
	batches3, _, _, err := conn.Changes(ctx, cur2, 10)
	if err != nil || len(batches3) != 0 {
		t.Fatalf("Changes(page 3): expected 0 batches, got %d (%v)", len(batches3), err)
	}

	// 2. Threads pagination and avatar Media fetch.
	page, err := conn.Thread(ctx, "120363000000001@g.us", "", 1)
	if err != nil {
		t.Fatalf("Thread(newest): %v", err)
	}
	if page.Chat.Reply != "whatsapp_send" || page.Chat.Members != 8 || len(page.Messages) != 1 || page.Messages[0].ID != "GRP2" || page.Before != "GRP2" {
		t.Fatalf("unexpected thread page 1: %+v", page)
	}
	older, err := conn.Thread(ctx, "120363000000001@g.us", page.Before, 5)
	if err != nil || len(older.Messages) != 1 || older.Messages[0].ID != "GRP1" || older.Before != "" {
		t.Fatalf("unexpected older thread page: %+v err=%v", older, err)
	}

	dmPage, err := conn.Thread(ctx, "12025550101@s.whatsapp.net", "", 10)
	if err != nil || dmPage.Chat.Avatar == "" {
		t.Fatalf("expected DM avatar ref, got %+v err=%v", dmPage.Chat, err)
	}
	media, err := conn.Media(ctx, dmPage.Chat.Avatar)
	if err != nil || media.Mime != "image/jpeg" || len(media.Data) != 4 {
		t.Fatalf("Media(avatar): got %+v err=%v", media, err)
	}
}

func TestReadToolsCatalogAndBackfill(t *testing.T) {
	ctx := context.Background()
	origWait := backfillWait
	backfillWait = 500 * time.Millisecond
	t.Cleanup(func() { backfillWait = origWait })

	conn, be, st, now := setupSeededConn(t, DefaultConfig())

	// 1. whatsapp_list_chats
	raw, err := conn.Call(ctx, "whatsapp_list_chats", json.RawMessage(`{"unread_only":true}`))
	if err != nil || !strings.Contains(raw, "12025550101@s.whatsapp.net") {
		t.Fatalf("list_chats: raw=%s err=%v", raw, err)
	}
	// Reject unknown fields strictly.
	if _, err := conn.Call(ctx, "whatsapp_list_chats", json.RawMessage(`{"bogus":true}`)); err == nil {
		t.Fatal("expected error on unknown field")
	}

	// 2. whatsapp_read_messages (accepts phone number or exact name)
	raw, err = conn.Call(ctx, "whatsapp_read_messages", json.RawMessage(`{"chat":"Alice Chen"}`))
	if err != nil || !strings.Contains(raw, "release checklist") {
		t.Fatalf("read_messages: raw=%s err=%v", raw, err)
	}

	// 3. whatsapp_search_messages
	raw, err = conn.Call(ctx, "whatsapp_search_messages", json.RawMessage(`{"query":"deployment"}`))
	if err != nil || !strings.Contains(raw, "GRP2") {
		t.Fatalf("search_messages: raw=%s err=%v", raw, err)
	}

	// 4. whatsapp_get_message
	raw, err = conn.Call(ctx, "whatsapp_get_message", json.RawMessage(`{"chat":"12025550101@s.whatsapp.net","id":"DM1"}`))
	if err != nil || !strings.Contains(raw, "DM1") {
		t.Fatalf("get_message: raw=%s err=%v", raw, err)
	}

	// 5. whatsapp_list_contacts
	raw, err = conn.Call(ctx, "whatsapp_list_contacts", json.RawMessage(`{"query":"Alice"}`))
	if err != nil || !strings.Contains(raw, "11110001@lid") {
		t.Fatalf("list_contacts: raw=%s err=%v", raw, err)
	}

	// 6. whatsapp_history_backfill (simulate primary phone responding asynchronously with ON_DEMAND batch)
	be.onBackfill = func(anchor BackfillAnchor, _ int) {
		go func() {
			_, _ = st.UpsertMessage(Message{
				ChatJID:    anchor.ChatJID,
				ID:         "DM0_OLD",
				SenderJID:  anchor.ChatJID,
				SenderName: "Alice Chen",
				Type:       "TEXT",
				Text:       "Older synced message from primary phone",
				At:         now.Add(-48 * time.Hour),
			}, Chat{Kind: "dm", Name: "Alice Chen"}, false)
			conn.signalBackfill(anchor.ChatJID, 1)
		}()
	}
	raw, err = conn.Call(ctx, "whatsapp_history_backfill", json.RawMessage(`{"chat":"12025550101@s.whatsapp.net","count":25}`))
	if err != nil || !strings.Contains(raw, `"status":"synced"`) || !strings.Contains(raw, `"fetched":1`) {
		t.Fatalf("history_backfill: raw=%s err=%v", raw, err)
	}

	// 7. Catalog lists only read-only tools and answers with unique <chat>:<id> item IDs.
	sources, err := conn.Catalog(ctx)
	if err != nil || len(sources) != 1 || len(sources[0].Tools) != 6 {
		t.Fatalf("Catalog: %+v err=%v", sources, err)
	}
	catOut, err := conn.CatalogCall(ctx, connector.CatalogQuery{
		Source: "whatsapp",
		Tool:   "read_messages",
		Args:   json.RawMessage(`{"chat":"12025550101@s.whatsapp.net"}`),
	})
	if err != nil || !strings.Contains(catOut, `"id":"12025550101@s.whatsapp.net:DM1"`) {
		t.Fatalf("CatalogCall(read_messages): %s err=%v", catOut, err)
	}
	if _, err := conn.CatalogCall(ctx, connector.CatalogQuery{Source: "whatsapp", Tool: "send", Args: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("CatalogCall must refuse write action 'send'")
	}
}

func TestWriteActionsApprovalGateAndExecution(t *testing.T) {
	ctx := context.Background()
	conn, be, _, _ := setupSeededConn(t, DefaultConfig())

	// 1. ConfirmAlways guarantees even a blanket allow rule still requires phone confirmation.
	allowAll := []connector.Rule{{Connector: "*", Action: "*", Decision: connector.Allow}}
	for _, action := range []string{"whatsapp_send", "whatsapp_react", "whatsapp_mark_read"} {
		if got := connector.Decide(allowAll, conn.Manifest(), conn.ID(), action, json.RawMessage(`{}`)); got != connector.Confirm {
			t.Fatalf("action %s: Decide with allow-all rule = %q, want %q", action, got, connector.Confirm)
		}
	}

	// 2. Write target validation refuses display names and surrounding spaces.
	if _, _, err := conn.Describe(ctx, "whatsapp_send", json.RawMessage(`{"chat":"Alice Chen","text":"hi"}`)); err == nil {
		t.Fatal("whatsapp_send must refuse ambiguous display name")
	}
	if _, _, err := conn.Describe(ctx, "whatsapp_send", json.RawMessage(`{"chat":" 12025550101@s.whatsapp.net ","text":"hi"}`)); err == nil {
		t.Fatal("whatsapp_send must refuse surrounding spaces")
	}

	// 3. Describe & Do for whatsapp_send (including quoted reply and numeric reply_to compatibility).
	sendArgs := json.RawMessage(`{"chat":"12025550101@s.whatsapp.net","text":"Looks great, shipping now.","reply_to":"DM1"}`)
	act, summary, err := conn.Describe(ctx, "whatsapp_send", sendArgs)
	if err != nil || act.Visible != "Alice Chen" || !strings.Contains(summary, "Looks great, shipping now.") || !strings.Contains(summary, "DM1") {
		t.Fatalf("Describe(whatsapp_send): act=%+v summary=%q err=%v", act, summary, err)
	}
	// Numeric reply_to from hub /thread/reply must also decode cleanly.
	if _, _, err := conn.Describe(ctx, "whatsapp_send", json.RawMessage(`{"chat":"12025550101@s.whatsapp.net","text":"ok","reply_to":12345}`)); err != nil {
		t.Fatalf("Describe(numeric reply_to): %v", err)
	}
	out, err := conn.Do(ctx, "whatsapp_send", sendArgs)
	if err != nil || !strings.Contains(out, `"chat":"12025550101@s.whatsapp.net"`) || len(be.sentTexts) != 1 || be.sentTexts[0].replyTo != "DM1" {
		t.Fatalf("Do(whatsapp_send): out=%s sent=%+v err=%v", out, be.sentTexts, err)
	}

	// 4. Describe & Do for whatsapp_react (uses group message sender JID from local store).
	reactArgs := json.RawMessage(`{"chat":"120363000000001@g.us","id":"GRP2","emoji":"👍"}`)
	act, summary, err = conn.Describe(ctx, "whatsapp_react", reactArgs)
	if err != nil || !strings.Contains(act.Visible, "Release Team") || !strings.Contains(summary, "👍") {
		t.Fatalf("Describe(whatsapp_react): act=%+v summary=%q err=%v", act, summary, err)
	}
	if _, err := conn.Do(ctx, "whatsapp_react", reactArgs); err != nil {
		t.Fatalf("Do(whatsapp_react): %v", err)
	}
	if len(be.sentReacts) != 1 || be.sentReacts[0].sender != "12025550101@s.whatsapp.net" || be.sentReacts[0].emoji != "👍" {
		t.Fatalf("unexpected react call: %+v", be.sentReacts)
	}

	// 5. Describe & Do for whatsapp_mark_read groups group messages by sender JID.
	readArgs := json.RawMessage(`{"chat":"120363000000001@g.us"}`)
	act, summary, err = conn.Describe(ctx, "whatsapp_mark_read", readArgs)
	if err != nil || !strings.Contains(act.Visible, "已读回执") || !strings.Contains(summary, "Release Team") {
		t.Fatalf("Describe(whatsapp_mark_read): act=%+v summary=%q err=%v", act, summary, err)
	}
	out, err = conn.Do(ctx, "whatsapp_mark_read", readArgs)
	if err != nil || !strings.Contains(out, `"marked":2`) {
		t.Fatalf("Do(whatsapp_mark_read): out=%s err=%v", out, err)
	}
	if len(be.sentReads) != 1 || len(be.sentReads[0].bySender) != 2 {
		t.Fatalf("expected MarkRead grouped across 2 distinct senders in group, got %+v", be.sentReads)
	}
}

func TestSessionCachesClearedOnLogoutAndAccountSwitch(t *testing.T) {
	ctx := context.Background()

	// 1. Local Logout must drop cached avatars and refuse Media while signed out.
	conn, _, _, _ := setupSeededConn(t, DefaultConfig())
	dmPage, err := conn.Thread(ctx, "12025550101@s.whatsapp.net", "", 10)
	if err != nil || dmPage.Chat.Avatar == "" {
		t.Fatalf("Thread: %+v err=%v", dmPage.Chat, err)
	}
	if _, err := conn.Media(ctx, dmPage.Chat.Avatar); err != nil {
		t.Fatalf("initial Media: %v", err)
	}
	if err := conn.Logout(ctx); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if got, err := conn.Media(ctx, dmPage.Chat.Avatar); err == nil {
		t.Fatalf("Media after Logout leaked %d cached avatar bytes", len(got.Data))
	}

	// 2. Remote OnLoggedOut must also clear cached avatars.
	conn2, be2, _, _ := setupSeededConn(t, DefaultConfig())
	if _, err := conn2.Media(ctx, dmPage.Chat.Avatar); err != nil {
		t.Fatalf("conn2 initial Media: %v", err)
	}
	be2.mu.Lock()
	be2.hasSession = false
	be2.connected = false
	be2.mu.Unlock()
	conn2.callbacks().OnLoggedOut("device_removed")
	if got, err := conn2.Media(ctx, dmPage.Chat.Avatar); err == nil {
		t.Fatalf("Media after OnLoggedOut leaked %d cached avatar bytes", len(got.Data))
	}

	// 3. Switching to a second WhatsApp account must clear both avatar and reply-dedup caches.
	conn3, be3, st3, _ := setupSeededConn(t, DefaultConfig())
	_ = st3.ResetForAccount("12025550199@s.whatsapp.net")
	if _, err := conn3.Media(ctx, dmPage.Chat.Avatar); err != nil {
		t.Fatalf("conn3 Account A Media: %v", err)
	}
	if err := conn3.Reply(ctx, connector.InboxReply{
		Thread:   "12025550101@s.whatsapp.net",
		Text:     "Reply from first account",
		ClientID: "shared-client-id-1",
	}); err != nil {
		t.Fatalf("Account A Reply: %v", err)
	}

	be3.mu.Lock()
	be3.account = "Second (+12025550188)"
	be3.jid = "12025550188@s.whatsapp.net"
	be3.lid = "99990002@lid"
	be3.avatars["12025550101@s.whatsapp.net"] = &AvatarData{
		ID:   "av1",
		Mime: "image/png",
		Data: []byte{0x89, 0x50, 0x4e, 0x47, 0x0d},
	}
	be3.mu.Unlock()

	conn3.callbacks().OnConnected("Second (+12025550188)", "12025550188@s.whatsapp.net", "99990002@lid")

	freshMedia, err := conn3.Media(ctx, dmPage.Chat.Avatar)
	if err != nil || freshMedia.Mime != "image/png" || len(freshMedia.Data) != 5 {
		t.Fatalf("Media after account switch returned stale cache: %+v err=%v", freshMedia, err)
	}
	if err := conn3.Reply(ctx, connector.InboxReply{
		Thread:   "12025550101@s.whatsapp.net",
		Text:     "Reply from second account",
		ClientID: "shared-client-id-1",
	}); err != nil {
		t.Fatalf("Account B Reply: %v", err)
	}
	if len(be3.sentTexts) != 2 || be3.sentTexts[1].text != "Reply from second account" {
		t.Fatalf("Account B reply suppressed by Account A dedup cache: sent=%+v", be3.sentTexts)
	}
}

// searchToolOut mirrors the whatsapp_search_messages JSON for assertions.
type searchToolOut struct {
	Query   string `json:"query"`
	Results []struct {
		Chat struct {
			ID              string `json:"id"`
			Name            string `json:"name"`
			LocalMessages   int    `json:"local_messages"`
			MayNeedBackfill bool   `json:"may_need_backfill"`
		} `json:"chat"`
		Message struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"message"`
	} `json:"results"`
	MatchedChats []struct {
		Chat struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Last *struct {
				ID string `json:"id"`
			} `json:"last"`
		} `json:"chat"`
		MatchedBy       []string `json:"matched_by"`
		LocalMessages   int      `json:"local_messages"`
		MayNeedBackfill bool     `json:"may_need_backfill"`
	} `json:"matched_chats"`
	BackfillHint string `json:"backfill_hint"`
}

func callSearch(t *testing.T, conn *Conn, args string) (searchToolOut, string) {
	t.Helper()
	raw, err := conn.Call(context.Background(), "whatsapp_search_messages", json.RawMessage(args))
	if err != nil {
		t.Fatalf("search %s: %v", args, err)
	}
	var out searchToolOut
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("search %s: bad JSON %s: %v", args, raw, err)
	}
	return out, raw
}

func TestSearchToolMatchesChatNamesAndFlagsSparseChats(t *testing.T) {
	conn, _, st, now := setupSeededConn(t, DefaultConfig())

	const sparseJID = "15550001234@s.whatsapp.net"
	// A business chat the index only holds a text-less invoice for.
	_, _ = st.UpsertMessage(Message{
		ChatJID: sparseJID, ID: "INV1", SenderJID: sparseJID, Type: "DOCUMENT",
		At:    now.Add(-30 * time.Minute),
		Media: &MediaMeta{Kind: "file", Mime: "application/pdf", Name: "invoice-0001.pdf"},
	}, Chat{Kind: "dm", Name: "Example Air Cleaning Services"}, false)
	// A busy chat whose name and text both match.
	for i := 0; i < SparseChatThreshold+1; i++ {
		text := fmt.Sprintf("routine note %d", i)
		if i == 0 {
			text = "cleaning crew arrives at ten"
		}
		_, _ = st.UpsertMessage(Message{
			ChatJID: "120363000000003@g.us", ID: fmt.Sprintf("CC%d", i), SenderJID: "12025550102@s.whatsapp.net",
			Type: "TEXT", Text: text, At: now.Add(-time.Hour + time.Duration(i)*time.Minute),
		}, Chat{Kind: "group", Name: "Cleaning Crew"}, false)
	}
	// A number-named chat known only by its contact's business name.
	_, _ = st.UpsertMessage(Message{
		ChatJID: "15550001235@s.whatsapp.net", ID: "B1", SenderJID: "15550001235@s.whatsapp.net",
		Type: "TEXT", Text: "Quote attached", At: now.Add(-2 * time.Hour),
	}, Chat{Kind: "dm", Name: "+15550001235"}, false)
	_ = st.UpsertContact(Contact{JID: "15550001235@s.whatsapp.net", BusinessName: "Example Coolant Supplies"})
	// Keep the bare number as the chat name so only the business name can match.
	if _, err := st.db.Exec(`UPDATE chats SET name = '+15550001235' WHERE jid = '15550001235@s.whatsapp.net'`); err != nil {
		t.Fatal(err)
	}

	// 1. "clean": the sparse chat by name only, the busy chat by name and text.
	out, raw := callSearch(t, conn, `{"query":"clean"}`)
	if len(out.Results) != 1 || out.Results[0].Message.ID != "CC0" {
		t.Fatalf("results: %s", raw)
	}
	if r := out.Results[0].Chat; r.ID != "120363000000003@g.us" || r.LocalMessages != SparseChatThreshold+1 || r.MayNeedBackfill {
		t.Fatalf("result chat: %s", raw)
	}
	if len(out.MatchedChats) != 2 {
		t.Fatalf("matched_chats: %s", raw)
	}
	sparse := out.MatchedChats[0]
	if sparse.Chat.ID != sparseJID || sparse.LocalMessages != 1 || !sparse.MayNeedBackfill ||
		fmt.Sprint(sparse.MatchedBy) != "[chat_name]" || sparse.Chat.Last == nil || sparse.Chat.Last.ID != "INV1" {
		t.Fatalf("sparse match: %s", raw)
	}
	busy := out.MatchedChats[1]
	if busy.Chat.ID != "120363000000003@g.us" || busy.LocalMessages != SparseChatThreshold+1 || busy.MayNeedBackfill {
		t.Fatalf("busy match: %s", raw)
	}
	if !strings.Contains(out.BackfillHint, "whatsapp_history_backfill") || !strings.Contains(out.BackfillHint, "Example Air Cleaning Services") ||
		strings.Contains(out.BackfillHint, "Cleaning Crew") {
		t.Fatalf("backfill_hint: %q", out.BackfillHint)
	}
	if strings.Contains(raw, `"may_need_backfill":false`) {
		t.Fatalf("may_need_backfill false must be omitted: %s", raw)
	}

	// 2. Business name on a number-named chat.
	out, raw = callSearch(t, conn, `{"query":"Coolant"}`)
	if len(out.Results) != 0 || len(out.MatchedChats) != 1 || out.MatchedChats[0].Chat.ID != "15550001235@s.whatsapp.net" ||
		fmt.Sprint(out.MatchedChats[0].MatchedBy) != "[business_name]" || out.BackfillHint == "" {
		t.Fatalf("business name: %s", raw)
	}

	// 3. Message-only match in a sparse chat flags it in results too.
	out, raw = callSearch(t, conn, `{"query":"quote attached"}`)
	if len(out.Results) != 1 || !out.Results[0].Chat.MayNeedBackfill || out.Results[0].Chat.LocalMessages != 1 ||
		len(out.MatchedChats) != 0 || out.BackfillHint == "" {
		t.Fatalf("sparse result chat: %s", raw)
	}

	// 4. Backward compatibility: a plain text hit keeps chat id/name and message fields;
	// its two-message chat is flagged as sparse.
	out, raw = callSearch(t, conn, `{"query":"deployment"}`)
	if len(out.Results) != 1 || out.Results[0].Chat.ID != "120363000000001@g.us" || out.Results[0].Chat.Name != "Release Team" ||
		out.Results[0].Message.ID != "GRP2" || out.MatchedChats == nil || len(out.MatchedChats) != 0 {
		t.Fatalf("plain hit: %s", raw)
	}
	if out.Results[0].Chat.LocalMessages != 2 || !out.Results[0].Chat.MayNeedBackfill {
		t.Fatalf("plain hit counts: %s", raw)
	}

	// 5. chat filter scopes both halves.
	out, raw = callSearch(t, conn, `{"query":"clean","chat":"Cleaning Crew"}`)
	if len(out.MatchedChats) != 1 || out.MatchedChats[0].Chat.ID != "120363000000003@g.us" || out.BackfillHint != "" {
		t.Fatalf("scoped: %s", raw)
	}

	// 6. Contact names: full name of an existing DM; CJK and special characters do not error.
	out, raw = callSearch(t, conn, `{"query":"alice chen"}`)
	if m := out.MatchedChats; len(m) == 0 || m[0].Chat.ID != "12025550101@s.whatsapp.net" || !strings.Contains(fmt.Sprint(m[0].MatchedBy), "full_name") {
		t.Fatalf("full name: %s", raw)
	}
	for _, q := range []string{`空调`, `\"clean\"`, `clean-up`, `100%`, `NEAR(`, `*`} {
		callSearch(t, conn, `{"query":"`+q+`"}`)
	}

	// 7. limit bounds matched_chats; empty query is rejected.
	out, raw = callSearch(t, conn, `{"query":"clean","limit":1}`)
	if len(out.MatchedChats) != 1 || out.MatchedChats[0].Chat.ID != sparseJID {
		t.Fatalf("limit: %s", raw)
	}
	if _, err := conn.Call(context.Background(), "whatsapp_search_messages", json.RawMessage(`{"query":"  "}`)); err == nil {
		t.Fatal("empty query must fail")
	}
}

func TestBackfillHintListsAtMostThreeChats(t *testing.T) {
	if backfillHint(nil) != "" {
		t.Fatal("no sparse chat, no hint")
	}
	var chats []Chat
	for i := 0; i < 5; i++ {
		chats = append(chats, Chat{JID: fmt.Sprintf("1555000120%d@s.whatsapp.net", i), Name: fmt.Sprintf("Example Shop %d", i)})
	}
	h := backfillHint(chats)
	if !strings.Contains(h, "Example Shop 2") || strings.Contains(h, "Example Shop 3") || !strings.Contains(h, "5 个会话") {
		t.Fatalf("hint = %q", h)
	}
}
