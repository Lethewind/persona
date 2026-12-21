package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

const rawMailPreview = "--part_example Content-Transfer-Encoding: quoted-printable Content-Type: text/plain; charset=utf-8 Act=20now"

func TestInboxMailStoredMultipartPreview(t *testing.T) {
	for _, tc := range []struct{ preview, want string }{
		{rawMailPreview, ""},
		{"--=_example_1 cOnTeNt-tYpE: text/html; charset=utf-8", ""},
		{"--part_example Content-Transfer-Encoding: quoted-pr", ""},
		{"Release --notes Content-Type: text/plain", "Release --notes Content-Type: text/plain"},
		{"--release The plan", "--release The plan"},
		{"Content-Type: text/plain", "Content-Type: text/plain"},
	} {
		it := assistant.InboxItem{Source: "mail", Kind: assistant.KindMail, Mail: &assistant.InboxMail{}, Preview: tc.preview,
			Chain: []assistant.InboxChainEntry{{Kind: assistant.ChainReceived, Via: "mail", Messages: []assistant.InboxChainMessage{{Text: tc.preview}, {Text: "Keep"}}}}}
		c := it.Listed()
		if c.Preview != tc.want || c.Chain[0].Messages[0].Text != tc.want || c.Chain[0].Messages[1].Text != "Keep" {
			t.Errorf("listed %q, received %q, want %q", c.Preview, c.Chain[0].Messages[0].Text, tc.want)
		}
		if it.Preview != tc.preview || it.Chain[0].Messages[0].Text != tc.preview {
			t.Error("listing changed stored mail")
		}
		it.Source, it.Kind, it.Mail = "chat", assistant.KindDM, nil
		it.Chain[0].Via = "chat"
		if c := it.Listed(); c.Preview != tc.preview || c.Chain[0].Messages[0].Text != tc.preview {
			t.Error("listing changed a non-mail preview")
		}
	}
}

func TestInboxMailArchivedMultipartPreview(t *testing.T) {
	st := openStore(t)
	at := time.Now().UTC().Add(-10 * 24 * time.Hour)
	it := assistant.InboxItem{ID: "mail:old", Source: "mail", Kind: assistant.KindMail, Mail: &assistant.InboxMail{UIDs: []uint32{1}},
		UpdatedAt: at, DoneAt: &at, Last: "1", BodyOf: "1", Preview: rawMailPreview, Title: "Saved subject"}
	seedItems(t, st, it)
	s := newService(st)
	page := request[struct{ Items []assistant.InboxItem }](t, s, "GET", "/api/v1/inbox/done", "", "", 200)
	if len(page.Items) != 1 || page.Items[0].ID != it.ID || page.Items[0].Preview != "" {
		t.Errorf("history must show the stored item without its MIME preview: %+v", page.Items)
	}
	got := request[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/"+it.ID, "", "", 200)
	if got.Title != it.Title || got.Preview != "" {
		t.Fatalf("stored mail: preview=%q title=%q", got.Preview, got.Title)
	}
	rows, err := st.DoneInboxItemsByID(t.Context(), []string{it.ID})
	if err != nil || len(rows) != 1 || json.Unmarshal(rows[0], &got) != nil || got.Preview != it.Preview {
		t.Fatalf("history changed stored mail: %v", err)
	}
}

type mailPreviewHub struct {
	testHub
	reads []uint32
}

func (h *mailPreviewHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method != w.InboxMailBody {
		return h.testHub.AppCall(ctx, call)
	}
	var ref w.InboxMailRef
	if err := json.Unmarshal(call.Params, &ref); err != nil {
		return nil, err
	}
	h.reads = append(h.reads, ref.UID)
	text := "Readable body"
	if ref.UID == 3 {
		text = rawMailPreview
	}
	return json.Marshal(w.InboxMailMessage{Text: text})
}

func TestInboxMailMultipartPreviewCollection(t *testing.T) {
	st := openStore(t)
	h := &mailPreviewHub{}
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	summary := func(uid uint32, ago time.Duration, snippet string) w.InboxMailSummary {
		return w.InboxMailSummary{Mailbox: "INBOX", UID: uid, Subject: "Notice",
			From: w.MailAddress{Name: "Example Sender", Email: "sender@example.com"}, To: []w.MailAddress{{Email: "me@example.com"}},
			Date: time.Now().Add(-ago).UTC().Format(time.RFC3339), Snippet: snippet}
	}
	a := w.InboxMailAccount{ID: "a1", Email: "me@example.com", Messages: []w.InboxMailSummary{
		summary(1, time.Hour, "Notice"), summary(2, time.Minute, rawMailPreview),
	}}
	collect := func() assistant.InboxItem {
		t.Helper()
		collectInbox(t, s, w.InboxRound{Round: w.RoundFull, Mail: &w.InboxMailRead{Accounts: []w.InboxMailAccount{a}}})
		page := request[struct{ Items []assistant.InboxItem }](t, s, "GET", "/api/v1/inbox", "", "", 200)
		for _, item := range page.Items {
			if item.Mail == nil || item.DoneAt != nil {
				continue
			}
			raw, ok := s.InboxItemJSON(t.Context(), item.ID)
			var got assistant.InboxItem
			if !ok || json.Unmarshal(raw, &got) != nil || got.Preview != item.Preview {
				t.Fatalf("stored and visible previews differ: stored=%q listed=%q", got.Preview, item.Preview)
			}
			return got
		}
		t.Fatal("no open mail in the inbox")
		return assistant.InboxItem{}
	}
	it := collect()
	if it.Preview != "Readable body" || it.BodyOf != it.Last {
		t.Fatalf("missing preview from the full message: %q reads=%v", it.Preview, h.reads)
	}
	if len(it.Chain) == 0 || len(it.Chain[0].Messages) != 2 || it.Chain[0].Messages[1].Text != "" {
		t.Errorf("incorrect received entry: %+v", it.Chain)
	}
	// The unread count changes but the newest UID stays the same.
	a.Messages[0].Seen = true
	it = collect()
	if it.Count != 1 || it.Preview != "Readable body" || len(h.reads) != 1 || h.reads[0] != 2 {
		t.Errorf("same latest mail: count=%d preview=%q body reads=%v", it.Count, it.Preview, h.reads)
	}
	if strings.Contains(it.Context, "Content-Transfer-Encoding:") {
		t.Error("mail context kept the raw snippet")
	}
	// An older extension's raw body must not replace the new list preview.
	a.Messages = append(a.Messages, summary(3, time.Second, "New summary"))
	it = collect()
	if it.Preview != "New summary" || it.MailBodyTruncated != nil || !strings.Contains(it.Context, it.Preview) || len(h.reads) != 2 || h.reads[1] != 3 {
		t.Errorf("malformed body displaced the new summary: preview=%q reads=%v", it.Preview, h.reads)
	}
}

// A chat can be the surviving row, and a mail member can supply its current preview.
func TestInboxMailMergedPreview(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	it := assistant.InboxItem{ID: "chat:current", Source: "chat", Kind: assistant.KindDM, Preview: rawMailPreview, UpdatedAt: now,
		MergedFrom: []assistant.InboxMergeRef{{ID: "mail:member", Source: "mail"}},
		Chain: []assistant.InboxChainEntry{
			{Kind: assistant.ChainReceived, Via: "chat", At: now.Add(-time.Minute), Messages: []assistant.InboxChainMessage{{Text: rawMailPreview}}},
			{Kind: assistant.ChainReceived, Via: "mail", At: now, Messages: []assistant.InboxChainMessage{{Text: rawMailPreview}, {Text: "Readable"}}},
		}}
	check := func(t *testing.T, got assistant.InboxItem) {
		t.Helper()
		if got.Preview != "" || len(got.Chain) != 2 || got.Chain[1].Messages[0].Text != "" || got.Chain[1].Messages[1].Text != "Readable" || got.Chain[0].Messages[0].Text != rawMailPreview {
			t.Errorf("wrong source filtering: preview=%q chain=%+v", got.Preview, got.Chain)
		}
	}
	check(t, it.Listed())
	if it.Chain[1].Messages[0].Text != rawMailPreview || it.Preview != rawMailPreview {
		t.Fatal("changed stored messages")
	}
	// A later chat message is not part of the mail even if it quotes a MIME example.
	current := it
	current.UpdatedAt = now.Add(time.Minute)
	current.Chain = append(current.Chain, assistant.InboxChainEntry{Kind: assistant.ChainReceived, Via: "chat", At: current.UpdatedAt})
	if listed := current.Listed(); listed.Preview != rawMailPreview || listed.Chain[1].Messages[0].Text != "" {
		t.Error("lost chat text or exposed older mail")
	}
	t.Run("stored row through HTTP", func(t *testing.T) {
		st := openStore(t)
		it.StartedAt = now.Add(-time.Hour)
		seedItems(t, st, it)
		s := newService(st)
		got := request[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/"+it.ID, "", "", 200)
		check(t, got)
	})
}

func TestInboxMailLegacyPreviewOnUnreadChange(t *testing.T) {
	st := openStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	it := assistant.InboxItem{ID: "mail:legacy", Source: "mail", Kind: assistant.KindMail, Title: "Notice", Account: "a1",
		Mail:  &assistant.InboxMail{AccountID: "a1", Mailbox: "INBOX", Thread: mailwire.ThreadKey("Notice", "sender@example.com"), UIDs: []uint32{1, 2}},
		Count: 2, Preview: "Previously fetched", Context: "Previously fetched body", Last: "2", BodyOf: "2",
		StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Minute)}
	seedItems(t, st, it)
	h := &mailPreviewHub{}
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	latest := w.InboxMailSummary{Mailbox: "INBOX", UID: 2, Subject: "Notice", Date: it.UpdatedAt.Format(time.RFC3339), From: w.MailAddress{Email: "sender@example.com"}, Snippet: rawMailPreview}
	a := w.InboxMailAccount{ID: "a1", Email: "me@example.com", Messages: []w.InboxMailSummary{latest}}
	collect := func() assistant.InboxItem {
		t.Helper()
		collectInbox(t, s, w.InboxRound{Round: w.RoundFull, Mail: &w.InboxMailRead{Accounts: []w.InboxMailAccount{a}}})
		return request[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/"+it.ID, "", "", 200)
	}
	got := collect()
	if got.Count != 1 || got.Preview != it.Preview || got.MailBodyTruncated != nil || len(h.reads) != 0 {
		t.Errorf("same UID changed previous body preview: count=%d preview=%q reads=%v", got.Count, got.Preview, h.reads)
	}
	next := latest
	next.UID, next.Snippet, next.Date = 3, "Updated summary", now.Format(time.RFC3339)
	a.Messages = []w.InboxMailSummary{next}
	got = collect()
	if got.Preview != next.Snippet || len(h.reads) != 1 || h.reads[0] != 3 {
		t.Errorf("new UID did not replace previous body: preview=%q reads=%v", got.Preview, h.reads)
	}
}

func TestInboxMailManualMergeKeepsChatAndCleansReceivedMail(t *testing.T) {
	st := openStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	chat := assistant.InboxItem{ID: "chat:one", Source: "chat", Kind: assistant.KindDM, StartedAt: now, UpdatedAt: now, Last: "1", Title: "Discussion", Preview: "Keep this"}
	earlier := now.Add(-time.Minute)
	mail := assistant.InboxItem{ID: "mail:one", Source: "mail", Kind: assistant.KindMail, Mail: &assistant.InboxMail{UIDs: []uint32{1}},
		StartedAt: earlier, UpdatedAt: earlier, Last: "1", Title: "Notice", Preview: rawMailPreview,
		Chain: []assistant.InboxChainEntry{{Kind: assistant.ChainReceived, At: earlier, Via: "mail", Messages: []assistant.InboxChainMessage{{Text: rawMailPreview}, {Text: "Readable"}}}}}
	seedItems(t, st, chat, mail)
	s := newService(st)
	got := request[struct{ Item assistant.InboxItem }](t, s, "POST", "/api/v1/inbox/merge", `{"items":[{"id":"chat:one"},{"id":"mail:one"}]}`, "", 200)
	if got.Item.ID != chat.ID || got.Item.Preview != chat.Preview || len(got.Item.MergedFrom) != 1 {
		t.Fatalf("wrong survivor: %q preview=%q", got.Item.ID, got.Item.Preview)
	}
	for _, e := range got.Item.Chain {
		if e.Kind == assistant.ChainReceived && e.Via == "mail" {
			if len(e.Messages) != 2 || e.Messages[0].Text != "" || e.Messages[1].Text != "Readable" {
				t.Fatalf("received mail on chat: %+v", e.Messages)
			}
			return
		}
	}
	t.Fatal("mail entry lost during merge")
}

// A member can update its survivor without changing the survivor's source.
// Older received batches identify mail by a source UID instead of Via.
func TestInboxMailPreviewUsesReceivedSource(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name    string
		mailRow bool
		via     string
		link    *assistant.InboxChainLink
		want    string
	}{
		{"chat on mail", true, "chat", nil, rawMailPreview},
		{"older chat on mail", true, "", &assistant.InboxChainLink{Type: assistant.LinkSource, Position: "123"}, rawMailPreview},
		{"older mail on chat", false, "", &assistant.InboxChainLink{Type: assistant.LinkSource, UID: 8}, ""},
		{"chat without provenance", false, "", nil, rawMailPreview},
		{"explicit chat wins", true, "chat", &assistant.InboxChainLink{Type: assistant.LinkSource, UID: 8}, rawMailPreview},
		{"mail on chat", false, "mail", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := assistant.InboxItem{ID: "chat:row", Source: "chat", Kind: assistant.KindDM, Title: "Thread", Preview: rawMailPreview, StartedAt: at.Add(-time.Hour), UpdatedAt: at, Last: "8",
				MergedFrom: []assistant.InboxMergeRef{{ID: "mail:other", Source: "mail"}},
				Chain: []assistant.InboxChainEntry{
					{Kind: assistant.ChainReceived, At: at, Via: tc.via, Link: tc.link, Messages: []assistant.InboxChainMessage{{Text: rawMailPreview}, {Text: "Notes"}}},
					{Kind: assistant.ChainReceived, At: at.Add(-time.Minute), Via: "mail"},
				}}
			if tc.mailRow {
				it.ID, it.Source, it.Kind, it.Mail = "mail:row", "mail", assistant.KindMail, &assistant.InboxMail{UIDs: []uint32{2}}
				it.MergedFrom = []assistant.InboxMergeRef{{ID: "chat:other", Source: "chat"}}
			}
			check := func(path string, got assistant.InboxItem) {
				t.Helper()
				if got.Preview != tc.want || len(got.Chain) != 2 || len(got.Chain[0].Messages) != 2 || got.Chain[0].Messages[0].Text != tc.want || got.Chain[0].Messages[1].Text != "Notes" {
					t.Errorf("%s preview=%q chain=%+v want %q", path, got.Preview, got.Chain, tc.want)
				}
			}
			check("listed", it.Listed())
			if it.Preview != rawMailPreview || it.Chain[0].Messages[0].Text != rawMailPreview {
				t.Fatal("mutated stored content")
			}
			st := openStore(t)
			seedItems(t, st, it)
			svc := newService(st)
			check("detail", request[assistant.InboxItem](t, svc, "GET", "/api/v1/inbox/"+it.ID, "", "", 200))
			page := request[struct{ Items []assistant.InboxItem }](t, svc, "GET", "/api/v1/inbox", "", "", 200)
			if len(page.Items) != 1 {
				t.Fatalf("listed %d items", len(page.Items))
			}
			check("list", page.Items[0])
			raw, ok := svc.InboxItemJSON(t.Context(), it.ID)
			var stored assistant.InboxItem
			if !ok || json.Unmarshal(raw, &stored) != nil || stored.Preview != rawMailPreview || len(stored.Chain) == 0 || len(stored.Chain[0].Messages) == 0 || stored.Chain[0].Messages[0].Text != rawMailPreview {
				t.Error("reading rewrote the original preview or messages")
			}
		})
	}
}
