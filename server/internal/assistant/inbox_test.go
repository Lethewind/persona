//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInboxMailReplyTargetConflict(t *testing.T) {
	h := newInboxHub(t)
	mux := h.routes()
	item := &record.InboxItem{ID: "mail-item", Mail: &record.InboxMail{AccountID: "account", Mailbox: "INBOX", UIDs: []uint32{7}, MessageID: "original@example.com", From: MailAddress{Email: "sender@example.com"}}, HandedDrafts: []string{"Can we talk on Friday?"}}
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitNeedsYouIdle(t, h.Service)
	h.putItems(item)
	code, out := inboxCall(t, mux, http.MethodGet, "/api/v1/inbox/mail-item", "")
	target, _ := out["reply_target"].(map[string]any)
	version, _ := target["version"].(string)
	if code != http.StatusOK || target["uid"] != float64(7) || version == "" {
		t.Fatalf("target: %d %v", code, out)
	}
	item.Mail.UIDs = append(item.Mail.UIDs, 8)
	for _, body := range []string{
		`{"text":"reply","expected_uid":7}`,
		`{"text":"reply","expected_version":"` + version + `"}`,
	} {
		if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/mail-item/reply", body); code != 409 || out["code"] != "mail_reply_target_changed" || out["delivered"] != "none" || item.DoneAt != nil {
			t.Fatalf("conflict: %d %v", code, out)
		}
	}
	// Changing the recipient without changing the UID must invalidate the version too.
	item.Mail.UIDs = []uint32{7}
	item.Mail.From.Email = "other@example.com"
	if mailTarget(*item).Version == version {
		t.Fatal("recipient change retained version")
	}
	h.in.mail = &fakeMail{} // the hub's mail sends the reply (inbox.reply_mail)
	current := mailTarget(*item)
	body, _ := json.Marshal(map[string]any{"text": "reply", "expected_uid": current.UID, "expected_version": current.Version})
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/mail-item/reply", string(body)); code != http.StatusOK || len(h.in.mail.sent) != 1 || item.DoneBy != "replied" || item.HandedDrafts != nil {
		t.Fatalf("confirmed reply: %d %v, sends=%d, handed drafts kept past the send %q", code, out, len(h.in.mail.sent), item.HandedDrafts)
	}
	if s := h.in.mail.sent[0]; s["account_id"] != "account" || s["uid"] != float64(7) || s["mailbox"] != "INBOX" || s["text"] != "reply" || s["draft"] != nil {
		t.Fatalf("the reply asked of the hub: %v", s)
	}
	// Legacy callers send without target validation. With no reply policy a plain /reply of the suggestion (agent.draft) or of a draft POST
	// /draft handed the composer since the last send is still the model's (#28305); short words, or another answer under the same quote, are the owner's.
	ai, quote := "Thanks for the report, I will send the updated invoice tomorrow morning.", "> The invoice for November went to the old address and its date was wrong. Could you check?\n\n"
	// Each carries the tone card it was written with (#28985): the suggestion's, the handed draft's; "OK" was handed with none.
	for i, c := range [][2]string{{quote + ai, "map[authored:model surface:inbox_suggestion tone_card:tc_00000000000000f1 tone_card_version:3]"}, {"Thanks for the report! I'll send the updated invoice tomorrow.", "map[authored:model_edited surface:inbox_suggestion tone_card:tc_00000000000000f1 tone_card_version:3]"},
		{"Can we move the call to Friday afternoon?", "map[authored:model_edited surface:inbox_draft tone_card:tc_00000000000000f2]"}, {"Something else entirely.", "<nil>"}, {"OK", "<nil>"}, {quote + "Please hold the payment until I approve it.", "<nil>"}, {"Please hold the payment until I approve it.\n\nOn Mon, Dec 7, 2026 at 9:00 AM Billing <billing@example.com> wrote:\n" + ai, "<nil>"}} {
		h.Service.inbox.Hold() // the "Needs you" teller the last reply started reads the item on a goroutine of its own
		item.Suggestion, item.Agent = &record.InboxSuggestion{Version: 1, Kind: record.SuggestReply, Text: quote + ai, ToneCard: proto.ToneCardRef{ID: "tc_00000000000000f1", Version: 3}}, &record.InboxAgent{State: record.AgentDrafted, Draft: quote + ai}
		item.HandedDrafts, item.HandedCards = outboundvoice.HandDraftWith([]string{"OK"}, nil, "Can we move the call to Friday afternoon instead?", proto.ToneCardRef{ID: "tc_00000000000000f2"})
		h.Service.inbox.Release()
		if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/mail-item/reply", fmt.Sprintf(`{"text":%q}`, c[0])); code != http.StatusOK || len(h.in.mail.sent) != i+2 || fmt.Sprint(h.in.mail.sent[i+1]["draft"]) != c[1] {
			t.Fatalf("legacy reply %q: %d %v, sent %v", c[0], code, out, h.in.mail.sent[i+1:])
		}
	}
}

func TestInboxMailThreads(t *testing.T) {
	if source.MailThread("Re: 周报") != source.MailThread("周报") || source.MailThread("回复：[team] Fwd: 周报") != source.MailThread("周报") {
		t.Fatal("reply prefixes should join the thread")
	}
	if source.MailThread("周报") == source.MailThread("月报") {
		t.Fatal("different subjects")
	}
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, time.UTC)
	date := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	a := assistantwire.InboxMailAccount{ID: "a1", Email: "me@example.com"}
	msgs := []assistantwire.InboxMailSummary{
		{UID: 3, Subject: "Re: 周报", From: MailAddress{Name: "李四", Email: "li@x"}, To: []MailAddress{{Email: "me@example.com"}}, Date: date(-time.Hour)},
		{UID: 2, Subject: "周报", From: MailAddress{Email: "wang@x"}, Date: date(-2 * time.Hour)},
		{UID: 1, Subject: "已读的", Seen: true, Date: date(-3 * time.Hour)},
	}
	b := newInbox()
	ch := b.sources.Mail(a, msgs, now)
	if len(ch) != 1 {
		t.Fatalf("items = %d", len(ch))
	}
	it := b.liveItem(ch[0])
	if it.Count != 2 || it.Sender != "李四" || !it.Mail.Direct || it.Last != "3" || len(it.Mail.UIDs) != 2 || it.AccountName != "me@example.com" {
		t.Fatalf("item = %+v %+v", it, it.Mail)
	}
	if ch := b.sources.Mail(a, msgs, now); len(ch) != 0 {
		t.Fatal("unchanged mail changed")
	}
	// Read in another client: an FYI is done, something that needs me stays.
	it.Tier = record.TierFYI
	msgs[0].Seen, msgs[1].Seen = true, true
	if ch := b.sources.Mail(a, msgs, now); len(ch) != 1 || it.Open() || it.DoneBy != "read" {
		t.Fatalf("read elsewhere: %+v", it)
	}
}

func TestInboxMailReadKeepsConclusionUntilGotIt(t *testing.T) {
	now := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	a := assistantwire.InboxMailAccount{ID: "a1", Email: "me@example.com"}
	msgs := []assistantwire.InboxMailSummary{{UID: 88, Subject: "周报", Date: now.Add(-time.Hour).Format(time.RFC3339)}}
	b := newInbox()
	it := b.liveItem(b.sources.Mail(a, msgs, now)[0])
	it.Tier = record.TierFYI
	it.Suggestion = &record.InboxSuggestion{Version: 1, Kind: SuggestConclusion, Text: "只读结论", At: now}

	msgs[0].Seen = true // opening the embedded body marks it seen; the next collection must not file the conclusion
	changed := b.sources.Mail(a, msgs, now)
	if len(changed) != 1 || !it.Open() || !it.Read || it.DoneBy != "" || record.CurrentSuggestion(it) == nil {
		t.Fatalf("the conclusion was filed before Got it: %+v", it)
	}
}

// A round's mail: new mail becomes items, and the new ones' full text is read (once) into their preview and context.
func TestInboxMailRoundReadsTheText(t *testing.T) {
	h := newInboxHub(t)
	now := time.Now().UTC()
	h.in.mail = &fakeMail{
		accounts: []assistantwire.InboxMailAccount{{ID: "a1", Email: "me@example.com", Messages: []assistantwire.InboxMailSummary{
			{Mailbox: "INBOX", UID: 9, Subject: "示例周报", From: MailAddress{Name: "李四", Email: "li@example.com"},
				To: []MailAddress{{Email: "me@example.com"}}, Date: now.Add(-time.Hour).Format(time.RFC3339), Snippet: "<style>…"}}}},
		bodies: map[uint32]assistantwire.InboxMailMessage{9: {From: MailAddress{Name: "李四", Email: "li@example.com"},
			To: []MailAddress{{Email: "me@example.com"}}, Subject: "示例周报", Text: "这周做完了示例的上线"}},
	}
	h.collectInbox(context.Background(), roundFull)
	list := h.Service.inboxList(false)
	if len(list) != 1 || list[0].Preview != "这周做完了示例的上线" || list[0].Source != "mail" || !list[0].Mail.Direct {
		t.Fatalf("the list: %+v", list)
	}
	h.Service.inbox.Hold()
	it := h.Service.inbox.look().Items()[list[0].ID]
	bodyOf, context_ := it.BodyOf, it.Context
	h.Service.inbox.Release()
	if bodyOf != "9" || !strings.Contains(context_, "这周做完了示例的上线") || !strings.Contains(context_, "邮箱 me@example.com") {
		t.Fatalf("read into the item: body_of %q, context %q", bodyOf, context_)
	}
	h.collectInbox(context.Background(), roundFull)
	if h.in.mail.reads != 1 {
		t.Fatalf("the text was read %d times", h.in.mail.reads)
	}
	// A poll round does not read mail: the item stays as it is.
	h.collectInbox(context.Background(), roundPoll)
	if n := len(h.Service.inboxList(false)); n != 1 {
		t.Fatalf("%d items after a poll", n)
	}
}

// The inbox is kept across a restart of the manager: what it stored comes back, and the mutes with it; a database
// that does not answer leaves it to be read again (not an empty inbox for good), and until then the inbox takes and
// writes nothing: its routes answer 503 inbox_unavailable, a round is refused (the hub hands it again), the mutes are
// neither listed nor set, and what is stored is not overwritten.
func TestInboxKeptAcrossRestarts(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	h.Service.inboxReady(ctx)
	it := &record.InboxItem{ID: "example:1", Source: "example", Kind: "review_requested", Title: "示例", Last: "a", UpdatedAt: time.Now(),
		Connector: &InboxConnector{Thread: "t1"}}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()
	h.Service.inbox.Save(ctx, h.Service.inbox.inboxRefs([]*record.InboxItem{it}))
	if _, _, err := h.Service.inbox.AddMute(ctx, ledger.InboxMute{Source: "example", Tag: "repo", Value: "x", Name: "x"}); err != nil {
		t.Fatal(err)
	}

	h.st.fail = errMuteStoreDown
	again := New(Options{Hub: h.f, Store: func() Store { return h.st }, Logf: testLogf(t)})
	h.in.svc = again
	if n := len(again.inboxList(true)); n != 0 {
		t.Fatalf("%d items before it was read", n)
	}
	if err := again.inboxReady(ctx); !errors.Is(err, errInboxUnavailable) || again.inbox.Loaded() || again.inboxReport(ctx) != nil {
		t.Fatalf("a failed read counts as read: %v", err)
	}
	stored := string(h.st.rows["example:1"])
	round := assistantwire.InboxRound{Round: roundPoll, Sources: []assistantwire.InboxSource{{ID: "example", Name: "Example",
		Things: []connector.InboxThing{thing("b", time.Now())}}}}
	if err := again.InboxCollected(ctx, round); !errors.Is(err, errInboxUnavailable) || len(again.inboxList(true)) != 0 {
		t.Fatalf("a round taken before the inbox was read: %v", err)
	}
	for _, c := range []struct{ method, path, body string }{{"GET", "/api/v1/inbox", ""}, {"GET", "/api/v1/inbox/mutes", ""},
		{"POST", "/api/v1/inbox/mutes", `{"item_id":"example:1","tag":"repo"}`}, {"POST", "/api/v1/inbox/example:1/done", `{"done":true}`},
		{"POST", "/api/v1/inbox/done", `{"done":true,"items":[{"id":"example:1"}]}`}} {
		if code, out := inboxCall(t, again, c.method, c.path, c.body); code != http.StatusServiceUnavailable || out["code"] != assistantwire.CodeInboxUnavailable {
			t.Fatalf("%s %s before the inbox was read: %d %v", c.method, c.path, code, out)
		}
	}
	if _, err := again.InboxRepoMutes(ctx, assistantwire.InboxRepoMutes{Source: "github", Set: true, Repos: []string{}}); !errors.Is(err, errInboxUnavailable) {
		t.Fatalf("the mutes set before they were read: %v", err)
	}
	again.inbox.Save(ctx, again.inbox.inboxRefs([]*record.InboxItem{{ID: "example:1", Title: "覆盖"}}))
	if string(h.st.rows["example:1"]) != stored {
		t.Fatal("what is stored was overwritten before it was read")
	}
	h.st.fail = nil
	again.inboxReady(ctx)
	if list := again.inboxList(true); len(list) != 1 || list[0].ID != "example:1" || len(again.listedMutes()) != 1 {
		t.Fatalf("after the restart: %+v, mutes %+v", list, again.listedMutes())
	}
}

// A source's data deleted (inbox.forget): its items go, from memory and the database; the others stay. A source read
// with nothing (switched off for the inbox) keeps what it had.
func TestInboxForgetsASource(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	c := &inboxConnector{things: []connector.InboxThing{thing("a", time.Now())}}
	h.addConnector(c, false)
	h.in.mail = &fakeMail{accounts: []assistantwire.InboxMailAccount{{ID: "a1", Email: "me@example.com", Messages: []assistantwire.InboxMailSummary{
		{Mailbox: "INBOX", UID: 3, Subject: "示例", From: MailAddress{Email: "x@example.com"}, Date: time.Now().UTC().Format(time.RFC3339)}}}},
		bodies: map[uint32]assistantwire.InboxMailMessage{3: {Text: "示例正文"}}}
	h.collectInbox(ctx, roundFull)
	if n := len(h.Service.inboxList(true)); n != 2 {
		t.Fatalf("%d items", n)
	}
	h.in.off["example"] = true
	h.collectInbox(ctx, roundPoll)
	if n := len(h.Service.inboxList(true)); n != 2 {
		t.Fatalf("a source read with nothing lost its items: %d left", n)
	}
	h.Service.inbox.triaging.Lock() // the mail's triage pass runs in the background, writing the store and telling the apps: wait for it (#4236)
	h.Service.inbox.triaging.Unlock()
	before := len(h.in.changes())
	if n, err := h.Service.InboxForget(ctx, "example"); err != nil || n != 1 {
		t.Fatalf("forget: %d %v", n, err)
	}
	if list := h.Service.inboxList(true); len(list) != 1 || list[0].Source != "mail" || len(h.st.rows) != 1 || len(h.in.changes()) != before+1 {
		t.Fatalf("after forgetting: %+v, %d rows stored", list, len(h.st.rows))
	}
	if n, _ := h.Service.InboxForget(ctx, "example"); n != 0 {
		t.Fatalf("forgot %d again", n)
	}
}

// A round older than one applied of the hub's run is dropped (it was held up on the way): it would put back what a
// newer round moved on; a new run of the hub counts afresh.
func TestInboxDropsAStaleRound(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	round := func(epoch string, seq uint64, last string) assistantwire.InboxRound {
		return assistantwire.InboxRound{Epoch: epoch, Seq: seq, Round: roundPoll, Names: map[string]string{"example": "Example"},
			Sources: []assistantwire.InboxSource{{ID: "example", Name: "Example", Things: []connector.InboxThing{thing(last, time.Now())}}}}
	}
	last := func() string {
		h.Service.inbox.Hold()
		defer h.Service.inbox.Release()
		for _, it := range h.Service.inbox.look().Items() {
			if it.Source == "example" {
				return it.Last
			}
		}
		return ""
	}
	for _, c := range []struct {
		epoch string
		seq   uint64
		last  string
		want  string
	}{{"e1", 2, "b", "b"}, {"e1", 1, "a", "b"}, {"e1", 2, "a", "b"}, {"e1", 3, "c", "c"}, {"e2", 1, "d", "d"}} {
		if err := h.Service.InboxCollected(ctx, round(c.epoch, c.seq, c.last)); err != nil {
			t.Fatal(err)
		}
		if got := last(); got != c.want {
			t.Fatalf("after round %s/%d: the item is at %q, want %q", c.epoch, c.seq, got, c.want)
		}
	}
}

// From the manager's start on, the plugins' connectors are known from the hub's settings (before a round lists them):
// their items get no fallback tier (only a model sorts them), and neither does an item of a source not known yet; a
// built-in connector a round read gets its fallback.
func TestInboxKnowsThePluginsFromTheStart(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Extensions = []string{"telegram"} })
	if err := h.Service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	b := &h.Service.inbox
	for _, source := range []string{"telegram", "later"} {
		if got := b.sources.RuleTier(&record.InboxItem{Source: source, Connector: &InboxConnector{Thread: "t"}}); got != "" {
			t.Fatalf("%s's item without a model: %q", source, got)
		}
	}
	h.addConnector(&inboxConnector{}, false)
	h.collectInbox(ctx, roundPoll)
	if got := b.sources.RuleTier(&record.InboxItem{Source: "example", Connector: &InboxConnector{Thread: "t"}}); got != TierNoise {
		t.Fatalf("a built-in connector's item: %q", got)
	}
}

// A reply whose answer was cut off after it went out (the link to the hub dropped) is in doubt: 502
// assistant_in_doubt with delivered unknown, the item not filed. Asked again it carries the same send id, which the
// hub sent already: nothing goes twice, and the item is filed as replied.
func TestInboxReplyInDoubtIsSentOnce(t *testing.T) {
	h := newInboxHub(t)
	mux := h.routes()
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	item := &record.InboxItem{ID: "mail-item", Source: "mail", Kind: record.KindMail, Last: "7", Mail: &record.InboxMail{AccountID: "account", Mailbox: "INBOX", UIDs: []uint32{7}}}
	h.putItems(item)
	h.in.mail = &fakeMail{}
	h.in.inDoubt = true
	code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/mail-item/reply", `{"text":"收到"}`)
	if code != http.StatusBadGateway || out["code"] != assistantwire.CodeAssistantInDoubt || out["delivered"] != "unknown" || item.DoneAt != nil ||
		len(h.in.mail.sent) != 1 {
		t.Fatalf("a reply cut off: %d %v, %d sent", code, out, len(h.in.mail.sent))
	}
	code, out = inboxCall(t, mux, "POST", "/api/v1/inbox/mail-item/reply", `{"text":"收到"}`)
	if code != http.StatusOK || out["done_by"] != "replied" || len(h.in.mail.sent) != 1 {
		t.Fatalf("the same reply asked again: %d %v, %d sent", code, out, len(h.in.mail.sent))
	}
	// Derived: the item, the words and the moves (not the message answered: a retry after a new one came in is a
	// retry, #1828); the app's own id when it gave one.
	if replySendID("i", "收到", "", nil) != replySendID("i", "收到", "", nil) || replySendID("i", "收到", "", nil) == replySendID("i", "又一条", "", nil) {
		t.Fatal("the derived send id")
	}
	if a, b := replySendID("i", "收到", "00000000-0000-4000-8000-000000000001", nil), replySendID("i", "又一条", "00000000-0000-4000-8000-000000000001", nil); a != b {
		t.Fatal("the app's own send id was not taken")
	}
}

// The reply box's AI draft with nothing the hub can call for it: a coded 503 the apps can explain, saying where to set a
// model up, not a bare 502 whose text never reaches the screen. With a model the draft comes back; an unknown item is 404.
func TestInboxDraftRouteWithoutAModel(t *testing.T) {
	h := agentHub(t)
	it := actionItem("lark:f1:11", time.Now())
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()
	code, out := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/lark:f1:11/draft", `{}`)
	if msg, _ := out["error"].(string); code != http.StatusServiceUnavailable || out["code"] != assistantwire.CodeModelUnavailable ||
		!strings.Contains(msg, "设置 › 模型供应商") {
		t.Fatalf("a draft with no model: %d %v", code, out)
	}
	h.in.setPurposeModel(purposeDraft, fakeModel(t, "好的，周四给"))
	if code, out := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/lark:f1:11/draft", `{}`); code != http.StatusOK || out["text"] != "好的，周四给" {
		t.Fatalf("a draft: %d %v", code, out)
	}
	if code, _ := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/lark:f1:99/draft", `{}`); code != http.StatusNotFound {
		t.Fatalf("an unknown item: %d", code)
	}
}

// changedTo reports whether an inbox.changed announcement for id went out.
func changedTo(h *inboxHub, id string) bool {
	for _, c := range h.in.changes() {
		for _, x := range c.Items {
			if x.ID == id {
				return true
			}
		}
	}
	return false
}

// stateOf is the item's stored form, under the inbox lock.
func stateOf(h *inboxHub, it *record.InboxItem) string {
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	return string(record.StateOf(it))
}

// handlingItem is a Needs you item whose processing conversation s1 is looking into it.
func handlingItem(h *inboxHub, id string) *record.InboxItem {
	now := time.Now()
	it := actionItem(id, now)
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	h.Service.inbox.look().Items()[id] = it
	it.Agent = &record.InboxAgent{State: record.AgentRunning, MachineID: "server", SessionID: "s1", Of: it.Last, StartedAt: &now}
	h.Service.inbox.NoteHandlingLocked(it, "server", "s1")
	it.SetHandling(record.HandlingLooking, "", now)
	return it
}

// Runtime-only authorization fields are not part of the persisted snapshot. Rollback must leave them alone rather
// than reflecting their unexported values, which panics while the inbox lock is held.
func TestInboxRollbackIgnoresReplyPolicyRuntimeFields(t *testing.T) {
	h, st := newBulkFailHub(t)
	ctx := context.Background()
	it := &record.InboxItem{ID: "event", Title: "stored"}
	it.BeginReplyClassification()
	it.MarkReceived()
	h.Service.inbox.look().Items()["event"] = it
	w := ledger.BeginWrite(it)
	it.Title = "changed"
	serial := it.BeginReplyClassification()
	it.TakeReceived()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("rollback panicked on runtime-only fields: %v", r)
		}
	}()
	h.Service.inbox.Hold()
	h.Service.inbox.Settle(w)
	h.Service.inbox.Release()
	st.failAll = true
	failed := h.Service.inbox.SaveWrites(ctx, []*ledger.Write{w}, "rollback runtime fields")
	st.failAll = false
	if !failed["event"] {
		t.Fatalf("expected the row write to fail: %+v", failed)
	}
	if it.Title != "stored" || !it.IsNewestClassification(serial) || it.TakeReceived() {
		t.Fatalf("rollback runtime fields: %+v", it)
	}
}

// Every pass that writes inbox rows (#4366): with the store down the item gets back what its row holds (chain,
// handling, suggestion and filing included), no change event goes out, and the next pass converges once the store is
// back. The start is the exception: its conversation is live on a machine.
func TestInboxSaveFailureRollback(t *testing.T) {
	ctx := context.Background()
	t.Run("escalation", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		now := time.Now()
		it := actionItem("a", now)
		h.Service.inbox.look().Items()["a"] = it
		before := stateOf(h, it)
		st.failAll = true
		h.Service.inbox.SaveWrites(ctx, h.Service.inbox.escalate(now.Add(-time.Hour), now), "its escalation")
		if stateOf(h, it) != before || it.Agent != nil || it.Handling != nil || st.hasRow("a") || changedTo(h, "a") {
			t.Fatalf("the failed escalation stuck: agent %+v handling %+v chain %d", it.Agent, it.Handling, len(it.Chain))
		}
		st.failAll = false
		if ws := h.Service.inbox.escalate(now.Add(-time.Hour), now); len(ws) != 1 || len(h.Service.inbox.SaveWrites(ctx, ws, "")) != 0 || !st.hasRow("a") {
			t.Fatal("the next pass did not escalate it again")
		}
	})
	t.Run("adoption", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		h.enableTwin()
		it := actionItem("a", time.Now())
		it.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "t"}
		h.Service.inbox.look().Items()["a"] = it
		before := stateOf(h, it)
		h.Service.originSet(ctx, "server", "s-found", conversationhistory.OriginInbox, it.ID, "")
		h.f.setSessions("server", proto.Session{SessionID: "s-found", Status: proto.StatusIdle})
		st.failAll = true
		h.Service.startInboxAgents(ctx, InboxAgentConfig{Enabled: true})
		if stateOf(h, it) != before || it.Agent.SessionID != "" || h.f.made != 0 {
			t.Fatalf("the failed adoption stuck: %+v", it.Agent)
		}
		st.failAll = false
		h.Service.startInboxAgents(ctx, InboxAgentConfig{Enabled: true})
		if it.Agent.SessionID != "s-found" || !st.hasRow("a") || h.f.made != 0 {
			t.Fatalf("the next pass did not adopt it: %+v", it.Agent)
		}
	})
	t.Run("start keeps the live conversation", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		h.enableTwin()
		it := actionItem("a", time.Now())
		it.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "t"}
		h.Service.inbox.look().Items()["a"] = it
		st.failAll = true
		h.Service.startInboxAgents(ctx, InboxAgentConfig{Enabled: true})
		// Undone, the next pass would start a second conversation with a fresh attempt budget.
		if a := it.Agent; a.State != record.AgentRunning || a.SessionID == "" || a.Attempts != 1 || h.f.made != 1 || st.hasRow("a") {
			t.Fatalf("the failed start lost the live conversation: %+v (made %d)", a, h.f.made)
		}
		st.failAll = false
		h.Service.startInboxAgents(ctx, InboxAgentConfig{Enabled: true})
		if h.f.made != 1 {
			t.Fatalf("the next pass started another conversation: %d", h.f.made)
		}
	})
	t.Run("start refused for now", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		h.enableTwin()
		it := actionItem("a", time.Now())
		it.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "t"}
		h.Service.inbox.look().Items()["a"] = it
		h.f.mu.Lock()
		h.f.failAssistant = errors.New("network down") // an unknown result: a conversation may exist
		h.f.mu.Unlock()
		st.failAll = true
		h.Service.startInboxAgents(ctx, InboxAgentConfig{Enabled: true})
		// Its backoff and spent attempt survive the failed row: the attempt budget holds.
		if a := it.Agent; a.State != record.AgentQueued || a.RetryAfter == nil || a.Attempts != 1 {
			t.Fatalf("the temporary refusal lost its backoff: %+v", a)
		}
	})
	t.Run("sweep", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		it := handlingItem(h, "a")
		old := time.Now().Add(-time.Hour)
		it.Agent.StartedAt = &old
		before := stateOf(h, it)
		st.failAll = true
		h.Service.sweepInboxAgents(ctx, InboxAgentConfig{}, time.Now())
		if stateOf(h, it) != before || it.Handling.State != record.HandlingLooking || st.hasRow("a") {
			t.Fatalf("the failed timeout stuck: %+v %+v", it.Agent, it.Handling)
		}
		st.failAll = false
		h.Service.sweepInboxAgents(ctx, InboxAgentConfig{}, time.Now())
		if it.Handling.State != HandlingFailed || !st.hasRow("a") {
			t.Fatalf("the next sweep did not settle it: %+v", it.Handling)
		}
	})
	t.Run("suggestion", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		it := handlingItem(h, "a")
		agent := it.Agent
		before := stateOf(h, it)
		st.failAll = true
		if _, _, err := h.Service.suggest(ctx, "s1", assist.SuggestIn{Kind: record.SuggestReply, Text: "好的，周五前给"}); !errors.Is(err, ledger.ErrNotPersisted) {
			t.Fatalf("the conversation was not told the suggestion failed: %v", err)
		}
		if stateOf(h, it) != before || it.Suggestion != nil || it.Handling.State != record.HandlingLooking || it.Agent != agent || changedTo(h, "a") {
			t.Fatalf("the failed suggestion stuck: %+v %+v", it.Suggestion, it.Handling)
		}
		// The older inbox_draft says the same, not that the conversation is not an inbox one.
		if _, err := h.Service.runTool(ctx, "server", "s1", "inbox_draft", json.RawMessage(`{"text":"好的"}`)); err == nil ||
			strings.Contains(err.Error(), "not started for an inbox item") || stateOf(h, it) != before {
			t.Fatalf("inbox_draft with the store down: %v", err)
		}
		st.failAll = false
		if _, _, err := h.Service.suggest(ctx, "s1", assist.SuggestIn{Kind: record.SuggestReply, Text: "好的，周五前给"}); err != nil || it.Suggestion == nil || !st.hasRow("a") {
			t.Fatalf("handing it in again: %v %+v", err, it.Suggestion)
		}
	})
	t.Run("triage", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		h.in.setModel(fakeModel(t, `{"tier":"fyi","summary":"s","reason":"r"}`))
		it := actionItem("a", time.Now())
		it.Tier, it.TriagedAt, it.Read = "", "", true // read elsewhere: triage files it, and a failed save reopens it
		h.Service.inbox.look().Items()["a"] = it
		before := stateOf(h, it)
		st.failAll = true
		w := h.Service.triage(ctx, h.Service.inbox.inboxRef(it))
		h.Service.inbox.SaveWrites(ctx, []*ledger.Write{w}, "its triage")
		if w == nil || stateOf(h, it) != before || !it.Open() || it.TriagedAt != "" || st.hasRow("a") || changedTo(h, "a") {
			t.Fatalf("the failed triage stuck: %+v", it)
		}
		st.failAll = false
		h.Service.inbox.SaveWrites(ctx, []*ledger.Write{h.Service.triage(ctx, h.Service.inbox.inboxRef(it))}, "its triage")
		if it.Open() || !st.hasRow("a") {
			t.Fatalf("the next pass did not converge: open=%v", it.Open())
		}
	})
	t.Run("group keeps its events", func(t *testing.T) {
		// The batch is spent once its events are written: undone, they would never come back (and a connector with
		// meta would get stale meta). Memory keeps them; the row catches up at their next save.
		h, st := newBulkFailHub(t)
		now := time.Now()
		old := &record.InboxItem{ID: "example:th#m1", Source: "example", Kind: KindGroup, Tier: record.TierFYI, Last: "m0",
			TriagedAt: "m0", UpdatedAt: now, Context: "(m1)", Group: &InboxGroup{Connector: "example", Thread: "th"}}
		h.Service.inbox.look().Items()[old.ID] = old
		c := assistantwire.InboxSource{ID: "example", Name: "Example"}
		thing := connector.InboxThing{Kind: KindGroup, Thread: "th", At: now, Last: "batch",
			Group: &connector.ThingGroup{New: []string{"m1", "m2"}}, Context: "(m1)\n(m2)"}
		plan := source.ModelPlan(
			source.Plan("example:th#m1", "m1").Worded("T1", "", "r").Ranked(record.TierFYI, "", false),
			source.Plan("", "m2").Worded("T2", "", "r").Ranked(record.TierFYI, "", false),
		)
		st.failAll = true
		h.Service.writeGroup(ctx, c, thing, plan)
		if h.Service.inbox.look().Items()["example:th#m2"] == nil || old.Last != "batch" || st.hasRow("example:th#m1") {
			t.Fatalf("the events were undone: m2=%v old.Last=%q", h.Service.inbox.look().Items()["example:th#m2"], old.Last)
		}
		st.failAll = false
		h.Service.inbox.Save(ctx, h.Service.inbox.inboxRefs([]*record.InboxItem{old}))
		if !st.hasRow("example:th#m1") {
			t.Fatal("the next save did not catch the row up")
		}
	})
	t.Run("group racing a dismiss", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		mux := h.routes()
		now := time.Now()
		id := "example:th#m1"
		old := &record.InboxItem{ID: id, Source: "example", Kind: KindGroup, Tier: record.TierFYI, Last: "m0",
			TriagedAt: "m0", UpdatedAt: now, Context: "(m1)", Group: &InboxGroup{Connector: "example", Thread: "th"}}
		h.Service.inbox.look().Items()[id] = old
		c := assistantwire.InboxSource{ID: "example", Name: "Example"}
		thing := connector.InboxThing{Kind: KindGroup, Thread: "th", At: now, Last: "batch",
			Group: &connector.ThingGroup{New: []string{"m1", "m2"}}, Context: "(m1)\n(m2)"}
		plan := source.ModelPlan(source.Plan(id, "m1", "m2").Worded("T1", "", "r").Ranked(record.TierFYI, "", false))
		second := make(chan int, 1)
		st.failOnce = map[string]bool{id: true}
		st.failHook = func(failedID string) {
			go func() {
				code, _ := inboxCall(t, mux, "POST", "/api/v1/inbox/"+url.PathEscape(failedID)+"/done", `{"done":true,"dismiss":true}`)
				second <- code
			}()
			waitForItem(t, h, failedID, func(it *record.InboxItem) bool { return it.DoneBy == "dismissed" })
		}
		h.Service.writeGroup(ctx, c, thing, plan)
		if code := <-second; code != 200 {
			t.Fatalf("the concurrent dismiss: %d, want 200", code)
		}
		if it := h.Service.inbox.look().Items()[id]; it.Open() || it.DoneBy != "dismissed" || st.doneAt(id) == nil {
			t.Fatalf("the event's rollback rewound the dismissal: %+v", it)
		}
	})
	t.Run("mute", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		mux := h.routes()
		seedFailItems(h, "a")
		before := stateOf(h, h.Service.inbox.look().Items()["a"])
		st.failAll = true
		if code, _ := inboxCall(t, mux, "POST", "/api/v1/inbox/mutes", `{"item_id":"a","tag":"sender"}`); code != http.StatusInternalServerError {
			t.Fatalf("mute with the store down: %d, want 500", code)
		}
		if it := h.Service.inbox.look().Items()["a"]; !it.Open() || stateOf(h, it) != before || st.hasRow("a") {
			t.Fatalf("the failed mute filed the item in memory (chain %d) or wrote a row", len(it.Chain))
		}
		st.failAll = false
		if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/mutes", `{"item_id":"a","tag":"sender"}`); code != 200 || out["settled"] != float64(1) {
			t.Fatalf("the idempotent retry: %d %v", code, out)
		}
	})
	t.Run("mute in a round", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		seedFailItems(h, "a")
		it := h.Service.inbox.look().Items()["a"]
		o := record.MutesOf(it)[0]
		h.Service.inbox.look().SetMutes([]ledger.InboxMute{{ID: "m1", Source: it.Source, Tag: o.Tag, Value: o.Value, Name: "x"}})
		before := stateOf(h, it)
		st.failAll = true
		if err := h.Service.InboxCollected(ctx, assistantwire.InboxRound{Round: roundPoll}); err != nil {
			t.Fatal(err)
		}
		if !it.Open() || stateOf(h, it) != before || st.hasRow("a") {
			t.Fatalf("the round's failed mute filing stuck: done %v chain %d", it.DoneAt, len(it.Chain))
		}
		st.failAll = false
		if err := h.Service.InboxCollected(ctx, assistantwire.InboxRound{Round: roundPoll}); err != nil || it.Open() || !st.hasRow("a") {
			t.Fatalf("the next round did not file it: %v open=%v", err, it.Open())
		}
	})
	t.Run("task link joins the escalation", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		h.in.setModel(fakeModel(t, `{"task_id":"todo_1","evidence":"Fix the login crash"}`))
		now := time.Now()
		it := actionItem("a", now)
		h.Service.inbox.look().Items()["a"] = it
		before := stateOf(h, it)
		ws := h.Service.inbox.escalate(now.Add(-time.Hour), now)
		if len(ws) != 1 || !h.Service.linkTaskFor(ctx, h.Service.inbox.inboxRef(it), []prompts.InboxTask{{ID: "todo_1", Title: "Fix the login crash"}}, ws[0]) || it.Agent.TodoID != "" {
			t.Fatalf("unexpected judge link state: %+v", it.Agent)
		}
		st.failAll = true
		h.Service.inbox.SaveWrites(ctx, ws, "its escalation")
		if stateOf(h, it) != before || it.Agent != nil {
			t.Fatalf("the linked escalation was not undone: %+v", it.Agent)
		}
	})
	t.Run("mute racing a dismiss", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		mux := h.routes()
		seedFailItems(h, "a")
		second := make(chan int, 1)
		st.failOnce = map[string]bool{"a": true}
		st.failHook = func(id string) {
			go func() {
				code, _ := inboxCall(t, mux, "POST", "/api/v1/inbox/a/done", `{"done":true,"dismiss":true}`)
				second <- code
			}()
			waitForItem(t, h, id, func(it *record.InboxItem) bool { return it.DoneBy == "dismissed" })
		}
		if code, _ := inboxCall(t, mux, "POST", "/api/v1/inbox/mutes", `{"item_id":"a","tag":"sender"}`); code != http.StatusInternalServerError {
			t.Fatalf("the failed mute: %d, want 500", code)
		}
		if code := <-second; code != 200 {
			t.Fatalf("the concurrent dismiss: %d, want 200", code)
		}
		if it := h.Service.inbox.look().Items()["a"]; it.Open() || it.DoneBy != "dismissed" || st.doneAt("a") == nil {
			t.Fatalf("the rollback rewound the dismissal: %+v", it)
		}
	})
}

// restore gives back the stored form and keeps the agent and handling records the item had (code holding them, like
// deliverNotes, still finds them), with the in-memory note count of before.
func TestInboxWriteRestoreKeepsRecords(t *testing.T) {
	h, st := newBulkFailHub(t)
	ctx := context.Background()
	it := handlingItem(h, "a")
	agent, handling := it.Agent, it.Handling
	h.Service.inbox.Hold()
	w := ledger.BeginWrite(it)
	it.Tell(record.InboxNote{Name: "new_messages", Context: "x"}, true, time.Now())
	h.Service.inbox.FailHandlingLocked(it, "timeout", time.Now())
	h.Service.inbox.Settle(w)
	held := h.Service.inbox.Holds(w)
	h.Service.inbox.Release()
	st.failAll = true
	failed := h.Service.inbox.SaveWrites(ctx, []*ledger.Write{w}, "restore records")
	st.failAll = false
	if !failed["a"] {
		t.Fatalf("expected the row write to fail: %+v", failed)
	}
	if !held || it.Agent != agent || it.Handling != handling || it.Handling.State != record.HandlingLooking || len(it.Agent.Pending) != 0 || it.Agent.NotesTold() != 0 {
		t.Fatalf("restore: held=%v agent %+v handling %+v", held, it.Agent, it.Handling)
	}
	// Something else moved it since: it is not the change's to undo.
	h.Service.inbox.Hold()
	w = ledger.BeginWrite(it)
	it.Recap = "a"
	h.Service.inbox.Settle(w)
	it.Recap = "b"
	held = h.Service.inbox.Holds(w)
	h.Service.inbox.Release()
	if held {
		t.Fatal("a moved item still holds the change")
	}
}

// A new plugin item whose row could not be written is forgotten again (#4981): not listed, not announced, and no
// round is asked for at once, though more wait (it would only triage the same ones again). The connector hands it in
// again next round; with the store back it is triaged anew and comes in, stored.
func TestInboxAdmitRollsBackFailedRows(t *testing.T) {
	window, timeout := admitWindow, admitTimeout
	admitWindow, admitTimeout = 25*time.Millisecond, 5*time.Second
	t.Cleanup(func() { admitWindow, admitTimeout = window, timeout })
	model, client := newTriageModel(t, "slow", `{"tier":"action","summary":"示例","reason":"示例"}`)
	model.delay = 150 * time.Millisecond // six times the window, as 300 ms were to 50
	var things []connector.InboxThing
	for _, n := range []string{"21", "22", "23", "24", "25", "26"} {
		things = append(things, genericThing("example-org/example-repo#"+n, "a", "示例 "+n))
	}
	h, st := admitHub(t, client, &inboxConnector{things: things})
	listed := func() (n int) {
		for _, th := range things {
			if itemOf(h, "example", th.Thread) != nil {
				n++
			}
		}
		return n
	}

	inboxWriteFails(st, true)
	collectAndAdmit(h)
	if n := listed(); n != 0 || len(st.ids) != 0 || h.in.kicks != 0 {
		t.Fatalf("the failed admission stuck: %d listed, stored %v, %d kick(s)", n, st.ids, h.in.kicks)
	}
	for _, c := range h.in.changes() {
		if len(c.Items) != 0 {
			t.Fatalf("an item whose row failed was announced: %+v", c.Items)
		}
	}

	inboxWriteFails(st, false)
	asked := len(model.asked())
	collectAndAdmit(h)
	if n := len(model.asked()) - asked; n != triageConcurrency {
		t.Fatalf("the next round asked about %d, want %d", n, triageConcurrency)
	}
	if n := listed(); n != triageConcurrency || len(st.ids) != triageConcurrency || h.in.kicks == 0 {
		t.Fatalf("the next round: %d listed, stored %v, %d kick(s)", n, st.ids, h.in.kicks)
	}
}

// A translation whose row could not be written is undone exactly (#4981). The next pass stores it from the cache,
// without asking the model again.
func TestInboxTranslateRollsBackAFailedRow(t *testing.T) {
	h, en, _, translated := translateHub(t)
	ctx := context.Background()
	b := &h.Service.inbox
	b.Hold()
	before := string(record.StateOf(en))
	b.Release()
	inboxWriteFails(h.st, true)
	h.translateNow(ctx)
	b.Hold()
	after, kept := string(record.StateOf(en)), en.Translations["zh-Hans"]
	b.Release()
	if kept != nil || before != after || h.st.saved(en.ID) || changedTo(h, en.ID) || translated() != 1 {
		t.Fatalf("the failed translation did not restore the item: %+v (stored %v, %d asked)", kept, h.st.saved(en.ID), translated())
	}

	inboxWriteFails(h.st, false)
	h.translateNow(ctx)
	b.Hold()
	tr, last := en.Translations["zh-Hans"], en.Last
	b.Release()
	if tr == nil || tr.Of != last || !h.st.saved(en.ID) || !changedTo(h, en.ID) || translated() != 1 {
		t.Fatalf("the next pass: %+v (stored %v, %d asked)", tr, h.st.saved(en.ID), translated())
	}
}

// changedAfter reports whether an inbox.changed announcement for id went out after the first n.
func changedAfter(h *inboxHub, n int, id string) bool {
	for _, c := range h.in.changes()[n:] {
		for _, x := range c.Items {
			if x.ID == id {
				return true
			}
		}
	}
	return false
}

// announcedNothing reports whether every inbox.changed so far named no item.
func announcedNothing(h *inboxHub) bool {
	for _, c := range h.in.changes() {
		if len(c.Items) != 0 {
			return false
		}
	}
	return true
}

// storedItem is what the store's row of id holds (the zero item without one).
func storedItem(t *testing.T, st *inboxPutFailStore, id string) record.InboxItem {
	t.Helper()
	st.imu.Lock()
	raw := st.rows[id]
	st.imu.Unlock()
	var it record.InboxItem
	if raw != nil {
		if err := json.Unmarshal(raw, &it); err != nil {
			t.Fatal(err)
		}
	}
	return it
}

// mailItemsOf are the inbox's mail items.
func mailItemsOf(h *inboxHub) []*record.InboxItem {
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	var out []*record.InboxItem
	for _, it := range h.Service.inbox.look().Items() {
		if it.Mail != nil {
			out = append(out, it)
		}
	}
	return out
}

// roundHub is newBulkFailHub with the example connector (a plugin's when extension) holding things.
func roundHub(t *testing.T, extension bool, things ...connector.InboxThing) (*inboxHub, *inboxPutFailStore, *inboxConnector) {
	t.Helper()
	h, st := newBulkFailHub(t)
	c := &inboxConnector{things: things}
	h.addConnector(c, extension)
	return h, st, c
}

// round hands the inbox one round of the sources and waits for the passes it leaves running (triage, translation).
func (h *inboxHub) round(t *testing.T, kind string) {
	t.Helper()
	ctx := context.Background()
	if err := h.Service.InboxCollected(ctx, h.in.read(ctx, kind)); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.triaging.Lock()
	h.Service.inbox.triaging.Unlock()
	h.passOver()
}

// What a round changed in items whose rows then fail is undone (#91): the item holds what its row does and nothing is
// announced. The sources hand the same things in again, so the next round, with the store back, brings them in.
func TestInboxRoundRollsBackFailedRows(t *testing.T) {
	now := time.Now()
	thread := thing("a", now).Thread
	t.Run("a new item is forgotten", func(t *testing.T) {
		h, st, _ := roundHub(t, false, thing("a", now))
		st.failAll = true
		h.round(t, roundPoll)
		if it := itemOf(h, "example", thread); it != nil || !announcedNothing(h) {
			t.Fatalf("the failed new item stuck: %+v", it)
		}
		st.failAll = false
		h.round(t, roundPoll)
		if it := itemOf(h, "example", thread); it == nil || !st.hasRow(it.ID) || !changedTo(h, it.ID) {
			t.Fatalf("the next round did not bring it in: %+v", it)
		}
	})
	t.Run("a plugin's new item a rule tiered is forgotten", func(t *testing.T) {
		h, st, _ := roundHub(t, true, thing("a", now))
		st.failAll = true
		h.round(t, roundPoll)
		if it := itemOf(h, "example", thread); it != nil || !announcedNothing(h) {
			t.Fatalf("the failed new item stuck: %+v", it)
		}
		st.failAll = false
		h.round(t, roundPoll)
		if it := itemOf(h, "example", thread); it == nil || !st.hasRow(it.ID) {
			t.Fatalf("the next round did not bring it in: %+v", it)
		}
	})
	t.Run("a new move is undone", func(t *testing.T) {
		h, st, c := roundHub(t, false, thing("a", now.Add(-time.Minute)))
		h.round(t, roundPoll)
		it := itemOf(h, "example", thread)
		before, n := stateOf(h, it), len(h.in.changes())
		c.things = []connector.InboxThing{thing("b", now)}
		st.failAll = true
		h.round(t, roundPoll)
		if stateOf(h, it) != before || itemOf(h, "example", thread) != it || changedAfter(h, n, it.ID) {
			t.Fatalf("the failed move stuck: last %q, count %d, chain %d", it.Last, it.Count, len(it.Chain))
		}
		st.failAll = false
		h.round(t, roundPoll)
		if it.Last != "b" || it.Count != 2 || storedItem(t, st, it.ID).Last != "b" {
			t.Fatalf("the next round did not move it: last %q, count %d, stored %q", it.Last, it.Count, storedItem(t, st, it.ID).Last)
		}
	})
	t.Run("only the failed rows are undone", func(t *testing.T) {
		one, two := thing("a", now.Add(-time.Minute)), thing("a", now.Add(-time.Minute))
		two.Thread = "example-org/example-repo#13"
		h, st, c := roundHub(t, false, one, two)
		h.round(t, roundPoll)
		a, b := itemOf(h, "example", one.Thread), itemOf(h, "example", two.Thread)
		before := stateOf(h, a)
		one.Last, two.Last = "b", "b"
		c.things = []connector.InboxThing{one, two}
		st.fail = map[string]bool{a.ID: true}
		h.round(t, roundPoll)
		if stateOf(h, a) != before || b.Last != "b" || storedItem(t, st, b.ID).Last != "b" {
			t.Fatalf("failed row: last %q; written row: last %q, stored %q", a.Last, b.Last, storedItem(t, st, b.ID).Last)
		}
	})
	t.Run("a thing that is over leaves its item open", func(t *testing.T) {
		h, st, c := roundHub(t, false, thing("a", now))
		h.round(t, roundPoll)
		it := itemOf(h, "example", thread)
		before := stateOf(h, it)
		over := thing("a", now)
		over.Done = connector.DoneRead
		c.things = []connector.InboxThing{over}
		st.failAll = true
		h.round(t, roundPoll)
		if !it.Open() || stateOf(h, it) != before {
			t.Fatalf("the failed filing stuck: done by %q", it.DoneBy)
		}
		st.failAll = false
		h.round(t, roundPoll)
		if it.Open() || st.doneAt(it.ID) == nil {
			t.Fatalf("the next round did not file it: open %v", it.Open())
		}
	})
	t.Run("an item its connector settles stays open", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		h.addConnector(&settlingConnector{}, false)
		old := thing("a", now)
		old.Thread, old.Tier = "old:1", record.TierFYI
		h.Service.inbox.Hold()
		h.Service.inbox.bare().ApplyConnector("example", "Example", []connector.InboxThing{old}, now, false)
		h.Service.inbox.Release()
		it := itemOf(h, "example", old.Thread)
		before := stateOf(h, it)
		st.failAll = true
		h.round(t, roundPoll)
		if !it.Open() || stateOf(h, it) != before {
			t.Fatalf("the failed settling stuck: done by %q, reason %q", it.DoneBy, it.Reason)
		}
		st.failAll = false
		h.round(t, roundPoll)
		if it.Open() || it.Reason != "示例：按新规则合并" || st.doneAt(it.ID) == nil {
			t.Fatalf("the next round did not settle it: open %v, reason %q", it.Open(), it.Reason)
		}
	})
	t.Run("an item moved and muted in one round is undone once", func(t *testing.T) {
		tagged := func(last string, at time.Time) connector.InboxThing {
			th := thing(last, at)
			th.Tags = []connector.Tag{{Key: connector.TagSender, Value: "bob", Name: "bob"}}
			return th
		}
		h, st, c := roundHub(t, false, tagged("a", now.Add(-time.Minute)))
		h.round(t, roundPoll)
		it := itemOf(h, "example", thread)
		before := stateOf(h, it)
		h.Service.inbox.Hold()
		h.Service.inbox.look().SetMutes([]ledger.InboxMute{{ID: "m1", Source: "example", Tag: connector.TagSender, Value: "bob", Name: "bob"}})
		h.Service.inbox.Release()
		c.things = []connector.InboxThing{tagged("b", now)}
		st.failAll = true
		h.round(t, roundPoll)
		if !it.Open() || stateOf(h, it) != before {
			t.Fatalf("the failed move and filing stuck: last %q, done by %q", it.Last, it.DoneBy)
		}
		st.failAll = false
		h.round(t, roundPoll)
		if it.Open() || it.Last != "b" || st.doneAt(it.ID) == nil {
			t.Fatalf("the next round: open %v, last %q", it.Open(), it.Last)
		}
	})

	mail := func(uid uint32) assistantwire.InboxMailSummary {
		return assistantwire.InboxMailSummary{Mailbox: "INBOX", UID: uid, Subject: "示例", From: MailAddress{Email: "x@example.com"},
			Date: now.UTC().Format(time.RFC3339), Snippet: fmt.Sprintf("摘要 %d", uid)}
	}
	// mailHub is a hub whose mail account has had UID 3 read into an item, stored.
	mailHub := func(t *testing.T) (*inboxHub, *inboxPutFailStore, *record.InboxItem) {
		t.Helper()
		h, st := newBulkFailHub(t)
		h.in.mail = &fakeMail{
			accounts: []assistantwire.InboxMailAccount{{ID: "a1", Email: "me@example.com", Messages: []assistantwire.InboxMailSummary{mail(3)}}},
			bodies:   map[uint32]assistantwire.InboxMailMessage{3: {Text: "正文 3"}, 4: {Text: "正文 4"}},
		}
		h.round(t, roundFull)
		items := mailItemsOf(h)
		if len(items) != 1 || items[0].BodyOf != "3" || items[0].Preview != "正文 3" || !st.hasRow(items[0].ID) {
			t.Fatalf("the first round: %+v", items)
		}
		return h, st, items[0]
	}
	newMail := func(h *inboxHub) {
		h.in.mu.Lock()
		h.in.mail.accounts[0].Messages = []assistantwire.InboxMailSummary{mail(3), mail(4)}
		h.in.mu.Unlock()
	}
	t.Run("new mail and its text are forgotten", func(t *testing.T) {
		h, st := newBulkFailHub(t)
		h.in.mail = &fakeMail{
			accounts: []assistantwire.InboxMailAccount{{ID: "a1", Email: "me@example.com", Messages: []assistantwire.InboxMailSummary{mail(3)}}},
			bodies:   map[uint32]assistantwire.InboxMailMessage{3: {Text: "正文 3"}},
		}
		st.failAll = true
		h.round(t, roundFull)
		if items := mailItemsOf(h); len(items) != 0 || !announcedNothing(h) {
			t.Fatalf("the failed mail item stuck: %+v", items)
		}
		st.failAll = false
		h.round(t, roundFull)
		if items := mailItemsOf(h); len(items) != 1 || items[0].Preview != "正文 3" || !st.hasRow(items[0].ID) {
			t.Fatalf("the next round did not bring it in: %+v", items)
		}
	})
	t.Run("new mail in an open item is undone with its text", func(t *testing.T) {
		h, st, it := mailHub(t)
		before := stateOf(h, it)
		newMail(h)
		st.failAll = true
		h.round(t, roundFull)
		if stateOf(h, it) != before || it.Last != "3" || it.Preview != "正文 3" {
			t.Fatalf("the failed mail stuck: last %q, body of %q, preview %q", it.Last, it.BodyOf, it.Preview)
		}
		st.failAll = false
		h.round(t, roundFull)
		if it.Last != "4" || it.BodyOf != "4" || it.Preview != "正文 4" || storedItem(t, st, it.ID).Preview != "正文 4" {
			t.Fatalf("the next round: last %q, body of %q, preview %q", it.Last, it.BodyOf, it.Preview)
		}
	})
	t.Run("a move between two steps is the other's", func(t *testing.T) {
		// The owner dismisses the item while the round reads the new mail's text (b.mu let go), and that row is
		// written; the round's own row then fails. Undone, the item keeps the dismissal its row holds.
		h, st, it := mailHub(t)
		newMail(h)
		var dismissed string
		h.in.mu.Lock()
		h.in.mail.fetched = func(uint32) {
			if code, _ := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+url.PathEscape(it.ID)+"/done", `{"done":true,"dismiss":true}`); code != 200 {
				t.Errorf("dismiss: %d", code)
			}
			dismissed = stateOf(h, it)
			st.failAll = true
		}
		h.in.mu.Unlock()
		h.round(t, roundFull)
		if it.Open() || it.DoneBy != "dismissed" || st.doneAt(it.ID) == nil || stateOf(h, it) != dismissed {
			t.Fatalf("the round's undo rewound the dismissal: open %v, done by %q", it.Open(), it.DoneBy)
		}
	})
}

func readInboxStoredSources(t *testing.T, h *inboxHub, query string) (*assistantwire.InboxStoredSources, int) {
	t.Helper()
	w := httptest.NewRecorder()
	h.Service.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/inbox"+query, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", query, w.Code, w.Body.String())
	}
	var out struct {
		StoredSources *assistantwire.InboxStoredSources `json:"stored_sources"`
		Items         []json.RawMessage                 `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.StoredSources, len(out.Items)
}

func TestInboxStoredSourcesCoverAllRetainedHistory(t *testing.T) {
	h := newInboxHub(t)
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := h.st.PutInboxItem(context.Background(), "larkcli:old", []byte(`{"id":"larkcli:old","source":"larkcli","kind":"dm"}`), old, &old); err != nil {
		t.Fatal(err)
	}
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.Service.inbox.look().Items()) != 0 {
		t.Fatal("the completed item older than inboxForget is unexpectedly in memory")
	}
	stored, listed := readInboxStoredSources(t, h, "?sources=all")
	if listed != 0 || stored == nil || !stored.Lark || stored.Mail {
		t.Fatalf("listed %d, stored_sources %+v; want no listed items and Lark only", listed, stored)
	}

	now := time.Now()
	mail := &record.InboxItem{ID: "mail:open", Source: "mail", Kind: record.KindMail, UpdatedAt: now}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[mail.ID] = mail
	h.Service.inbox.Release()
	h.Service.inbox.Save(context.Background(), h.Service.inbox.inboxRefs([]*record.InboxItem{mail}))
	stored, _ = readInboxStoredSources(t, h, "?sources=all")
	if stored == nil || !stored.Lark || !stored.Mail {
		t.Fatalf("stored_sources %+v, want Lark and mail", stored)
	}

	for _, query := range []string{"?sources=all&since=0", "?sources=all&since=0&chain=last"} {
		stored, _ = readInboxStoredSources(t, h, query)
		if stored == nil || !stored.Lark || !stored.Mail {
			t.Fatalf("%s: stored_sources %+v, want Lark and mail", query, stored)
		}
	}
}

func TestInboxStoredSourcesEmptyAndUnknown(t *testing.T) {
	h := newInboxHub(t)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	stored, _ := readInboxStoredSources(t, h, "")
	if stored == nil || stored.Lark || stored.Mail {
		t.Fatalf("empty hub: stored_sources %+v, want known false/false", stored)
	}

	h.st.fail = errors.New("synthetic store failure")
	stored, _ = readInboxStoredSources(t, h, "")
	if stored != nil {
		t.Fatalf("failed source read: stored_sources %+v, want absent (unknown)", stored)
	}
}

// A source the round could not read keeps what it listed, and the inbox status says which one is behind and why, so
// the owner does not take the list for complete; the next round that reads it clears that (#4801).
func TestInboxSaysWhichSourceCouldNotBeRead(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	names := map[string]string{"example": "Example"}
	ok := assistantwire.InboxRound{Round: roundPoll, Names: names,
		Sources: []assistantwire.InboxSource{{ID: "example", Name: "Example", Things: []connector.InboxThing{thing("a", time.Now())}}}}
	if err := h.Service.InboxCollected(ctx, ok); err != nil {
		t.Fatal(err)
	}
	before := len(openItems(h))
	if before != 1 {
		t.Fatalf("%d items after the first round", before)
	}
	failed := assistantwire.InboxRound{Round: roundPoll, Names: names,
		Sources: []assistantwire.InboxSource{{ID: "example", Name: "Example", Things: []connector.InboxThing{}, ReadError: assistantwire.ReadFailed}}}
	if err := h.Service.InboxCollected(ctx, failed); err != nil {
		t.Fatal(err)
	}
	if n := len(openItems(h)); n != before {
		t.Fatalf("a source that could not be read lost its items: %d, had %d", n, before)
	}
	tr := h.Service.inboxTriage()
	if len(tr.Sources) != 1 || tr.Sources[0].Source != "example" || tr.Sources[0].ReadError != assistantwire.ReadFailed ||
		tr.Sources[0].ReadReason == "" || tr.Sources[0].Name != "Example" || tr.Waiting != 0 || tr.State != "ok" {
		t.Fatalf("triage after a failed read: %+v", tr)
	}
	if err := h.Service.InboxCollected(ctx, ok); err != nil {
		t.Fatal(err)
	}
	if tr := h.Service.inboxTriage(); len(tr.Sources) != 0 {
		t.Fatalf("a source read again still says it failed: %+v", tr)
	}
}

// Review of #4825: a held round over a failed read carries the earlier things together with read_error (mergeRounds).
// Those things are applied, so new items and Done markers are not lost when the hub then clears what it held; the
// failure still shows. An unknown code reads as failed, so no raw i18n key reaches the apps.
func TestInboxAppliesThingsAFailedSourceCarries(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	names := map[string]string{"example": "Example"}
	r := assistantwire.InboxRound{Round: roundPoll, Names: names, Sources: []assistantwire.InboxSource{{ID: "example", Name: "Example",
		Things: []connector.InboxThing{thing("a", time.Now())}, ReadError: assistantwire.ReadFailed}}}
	if err := h.Service.InboxCollected(ctx, r); err != nil {
		t.Fatal(err)
	}
	if n := len(openItems(h)); n != 1 {
		t.Fatalf("the things a failed source carried were dropped: %d items", n)
	}
	if tr := h.Service.inboxTriage(); len(tr.Sources) != 1 || tr.Sources[0].ReadError != assistantwire.ReadFailed {
		t.Fatalf("the failure does not show: %+v", tr)
	}
	r.Sources[0].Things, r.Sources[0].ReadError = []connector.InboxThing{}, "a_code_from_a_newer_hub"
	if err := h.Service.InboxCollected(ctx, r); err != nil {
		t.Fatal(err)
	}
	if tr := h.Service.inboxTriage(); len(tr.Sources) != 1 || tr.Sources[0].ReadError != assistantwire.ReadFailed ||
		tr.Sources[0].ReadReason == "" || tr.Sources[0].ReadReason == "assistant-inbox_admit.read_a_code_from_a_newer_hub" {
		t.Fatalf("an unknown code: %+v", tr.Sources)
	}
}

// failingCollectHub is the test hub's app calls (appCall), except that collecting the sources now (inbox.collect)
// fails with err while it is set.
type failingCollectHub struct {
	Hub Hub
	err error
}

func (h *failingCollectHub) appCall(ctx context.Context, p AppCall) (json.RawMessage, error) {
	if h.err != nil && p.AppID == AppInbox && p.Method == assistantwire.InboxCollect {
		return nil, h.err
	}
	return h.Hub.AppCall(ctx, p)
}

// A pull to refresh whose collect call fails says so (#1849): 502 inbox_refresh_failed with a sentence in the
// request's language and the collect error as the detail. It used to answer 200 with the list as it was, so the apps
// took it for a refresh that worked. One that collects lists what it read.
func TestInboxRefreshSaysWhenTheCollectFailed(t *testing.T) {
	h := newInboxHub(t)
	h.addConnector(&inboxConnector{things: []connector.InboxThing{thing("a", time.Now())}}, false)
	bridge := &failingCollectHub{Hub: h.Service.hub, err: errors.New("hand the round to the manager: context deadline exceeded")}
	setHub(h.Service, &hubOver{Hub: bridge.Hub, appCall: bridge.appCall})
	said := map[any]bool{}
	for _, l := range []i18n.Lang{i18n.En, i18n.Ja} {
		status, body := serveJSON(t, h.Service, "POST", "/api/v1/inbox/refresh?sources=all", string(l), `{}`)
		if status != http.StatusBadGateway || body["code"] != "inbox_refresh_failed" || body["error"] != i18n.T(l, "assistant-inbox.refresh_failed") ||
			body["detail"] != bridge.err.Error() || body["retryable"] != true || body["items"] != nil {
			t.Fatalf("%s, the collect failed: %d %v", l, status, body)
		}
		said[body["error"]] = true
	}
	if len(said) != 2 || said["assistant-inbox.refresh_failed"] {
		t.Fatalf("the failure is not said in each language: %v", said)
	}
	if n := len(openItems(h)); n != 0 {
		t.Fatalf("a failed refresh collected %d items", n)
	}
	bridge.err = nil
	status, body := serveJSON(t, h.Service, "POST", "/api/v1/inbox/refresh?sources=all", "en", `{}`)
	if items, _ := body["items"].([]any); status != http.StatusOK || len(items) != 1 || body["triage"] == nil {
		t.Fatalf("the collect worked: %d %v", status, body)
	}
}

// mailClippedDetail is GET /api/v1/inbox/{id} as a client reads it: the body's keys.
func mailClippedDetail(t *testing.T, h http.Handler, id string) map[string]json.RawMessage {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/inbox/"+id, nil))
	out := map[string]json.RawMessage{}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/inbox/%s: %d %s %v", id, w.Code, w.Body, err)
	}
	return out
}

// The item's own page says whether its stored mail text was clipped: true, false, or nothing when the hub does not
// know. The list never carries it, and nothing else the list leaves out comes back with it.
func TestInboxMailClippedReachesTheItemPage(t *testing.T) {
	yes, no := true, false
	mail := func() *record.InboxMail {
		return &record.InboxMail{AccountID: "a1", Mailbox: "INBOX", UIDs: []uint32{7}, MessageID: "m@example.com",
			From: MailAddress{Email: "sender@example.com"}}
	}
	for _, c := range []struct {
		name string
		edit func(*record.InboxItem)
		want string // the JSON value, "" when the key is absent
	}{
		{"clipped", func(it *record.InboxItem) { it.MailBodyTruncated = &yes }, "true"},
		{"whole", func(it *record.InboxItem) { it.MailBodyTruncated = &no }, "false"},
		{"not known: a row from before the flag", func(*record.InboxItem) {}, ""},
		{"not known: a newer mail's text is not read yet", func(it *record.InboxItem) { it.MailBodyTruncated, it.Last = &no, "8" }, ""},
		{"not known: a clipped flag for an older mail", func(it *record.InboxItem) { it.MailBodyTruncated, it.Last = &yes, "8" }, ""},
		{"not known: whole, but the text also holds merged members", func(it *record.InboxItem) {
			it.MailBodyTruncated, it.MergedFrom = &no, []InboxMergeRef{{ID: "example:member", Source: "example"}}
		}, ""},
		{"clipped and merged", func(it *record.InboxItem) {
			it.MailBodyTruncated, it.MergedFrom = &yes, []InboxMergeRef{{ID: "example:member", Source: "example"}}
		}, "true"},
		{"not a mail", func(it *record.InboxItem) { it.MailBodyTruncated, it.Mail = &yes, nil }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := time.Now().Add(-20 * 24 * time.Hour)
			item := func(id string) *record.InboxItem {
				it := &record.InboxItem{ID: id, Source: "mail", Kind: record.KindMail, Title: "Example", UpdatedAt: time.Now(),
					Context: "Example text", Last: "7", BodyOf: "7", Mail: mail(),
					// The neighbours listed() clears on the same line: they must stay out of every client view.
					ReplyPolicy:         &record.InboxReplyPolicySnapshot{},
					ReplyContentSources: []string{"mail"}, ReplyContextTruncated: true}
				c.edit(it)
				return it
			}
			h := newInboxHub(t)
			ctx := context.Background()
			// One item only the database holds (done long ago), one in memory: both answers of the item route.
			stored := item("mail:stored")
			stored.UpdatedAt, stored.DoneAt, stored.DoneBy = old, &old, "user"
			raw, _ := json.Marshal(stored)
			if err := h.st.PutInboxItem(ctx, stored.ID, raw, stored.UpdatedAt, stored.DoneAt); err != nil {
				t.Fatal(err)
			}
			if err := h.Service.inboxReady(ctx); err != nil {
				t.Fatal(err)
			}
			waitNeedsYouIdle(t, h.Service)
			live := item("mail:live")
			h.Service.inbox.Hold()
			h.Service.inbox.look().Items()[live.ID] = live
			h.Service.inbox.Release()
			mux := h.routes()
			for _, id := range []string{"mail:live", "mail:stored"} {
				out := mailClippedDetail(t, mux, id)
				if got := string(out["mail_body_truncated"]); got != c.want {
					t.Errorf("%s: mail_body_truncated = %q, want %q", id, got, c.want)
				}
				if string(out["context"]) != `"Example text"` {
					t.Errorf("%s: context = %s", id, out["context"])
				}
				for _, key := range []string{"reply_policy", "reply_content_sources", "reply_context_truncated", "body_of", "last"} {
					if _, ok := out[key]; ok {
						t.Errorf("%s: the item page carries %s", id, key)
					}
				}
			}
			// The list (whole and since a cursor) has no context, so it does not say whether that text was clipped.
			for _, path := range []string{"/api/v1/inbox?sources=all", "/api/v1/inbox?sources=all&since=0"} {
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"mail:live"`) {
					t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
				}
				for _, key := range []string{"mail_body_truncated", "reply_policy", "reply_content_sources", "reply_context_truncated", `"context"`} {
					if strings.Contains(w.Body.String(), key) {
						t.Errorf("GET %s carries %s: %s", path, key, w.Body)
					}
				}
			}
			if live.MailBodyTruncated != stored.MailBodyTruncated && (live.MailBodyTruncated == nil || stored.MailBodyTruncated == nil) {
				t.Error("the views changed the stored flag")
			}
		})
	}
}

// What readMailBody stores is what the page then says: a long text is clipped, a short one is whole, and a mail with
// no plain text leaves the mailbox's snippet in place, whose completeness is not known.
func TestInboxMailClippedFollowsTheBodyRead(t *testing.T) {
	for _, c := range []struct {
		name, text, want string
	}{
		{"clipped", strings.Repeat("x", 3001), "true"},
		{"whole", "A short body", "false"},
		{"no plain text", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newInboxHub(t)
			if err := h.Service.inboxReady(t.Context()); err != nil {
				t.Fatal(err)
			}
			waitNeedsYouIdle(t, h.Service)
			now := time.Now()
			account := assistantwire.InboxMailAccount{ID: "a1", Email: "owner@example.com"}
			from, to := MailAddress{Name: "Sender", Email: "sender@example.com"}, []MailAddress{{Email: account.Email}}
			summary := assistantwire.InboxMailSummary{Mailbox: "INBOX", UID: 9, Subject: "Example", From: from, To: to,
				Date: now.Add(-time.Hour).Format(time.RFC3339), Snippet: "A snippet"}
			h.in.mail = &fakeMail{bodies: map[uint32]assistantwire.InboxMailMessage{9: {From: from, To: to, Subject: "Example", Date: summary.Date, Text: c.text}}}
			items := h.Service.inbox.sources.Mail(account, []assistantwire.InboxMailSummary{summary}, now)
			if len(items) != 1 {
				t.Fatalf("%d items, want one", len(items))
			}
			it := h.Service.inbox.liveItem(items[0])
			// An earlier read's answer must not outlive a read that stored no text.
			stale := true
			it.MailBodyTruncated = &stale
			if !h.Service.inbox.sources.ReadMailBody(t.Context(), account, mailBodyOf(&h.Service.inbox, it)) {
				t.Fatal("the body was not read")
			}
			out := mailClippedDetail(t, h.routes(), it.ID)
			if got := string(out["mail_body_truncated"]); got != c.want {
				t.Errorf("mail_body_truncated = %q, want %q", got, c.want)
			}
		})
	}
}
