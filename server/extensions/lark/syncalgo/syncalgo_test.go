package syncalgo

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestQueueOrderAndPageLimit(t *testing.T) {
	links := map[string]*PendingLink{
		"later":   {Token: "later", RetryAfter: 101, MessageAt: 50},
		"b":       {Token: "b", MessageAt: 20},
		"a":       {Token: "a", MessageAt: 20},
		"old":     {Token: "old", MessageAt: 10},
		"failed":  {Token: "failed", Status: LinkFailed, RetryAfter: 100, MessageAt: 30},
		"retry":   {Token: "retry", Attempts: 1, MessageAt: 25},
		"history": {Token: "history", MessageAt: 40, Backfill: true},
	}
	now := time.Unix(100, 0)
	first, capped := ReadyLinks(links, now, 3)
	if !capped || !slices.Equal(first, []string{"a", "b", "old"}) {
		t.Fatalf("first page = %v, capped = %v", first, capped)
	}
	for _, token := range first {
		delete(links, token)
	}
	second, capped := ReadyLinks(links, now, 3)
	if capped || !slices.Equal(second, []string{"failed", "retry", "history"}) {
		t.Fatalf("second page = %v, capped = %v", second, capped)
	}
	for i := range 5000 {
		token := fmt.Sprintf("item%04d", i)
		links[token] = &PendingLink{Token: token, Backfill: true, MessageAt: 1}
	}
	kept := CollectAndTrimPendingLinks(links)
	if len(kept) != 5000 {
		t.Fatalf("kept %d entries, want 5000", len(kept))
	}
	if kept[0].Token != "later" || kept[3].Token != "history" || kept[4999].Token != "item4995" {
		t.Fatalf("unexpected queue bounds: %d links, first %q, last %q", len(kept), kept[0].Token, kept[len(kept)-1].Token)
	}
}

func TestExternalLinksRespectLiveWindow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	cut := now.Add(-24 * time.Hour)
	tok := validDocxToken
	refs := ExternalLinks([]LinkReference{
		{URL: "https://tenant.feishu.cn/wiki/" + tok, At: cut},
		{URL: " https://tenant.feishu.cn/docx/" + tok + " ", At: cut.Add(-time.Hour)},
		{URL: "https://tenant.feishu.cn/minutes/defghijklmnopqrs", At: cut.Add(-time.Nanosecond)},
	})
	got, n := MergePendingLinks("", refs, now)
	want := `{"items":[{"token":"` + tok + `","obj_type":"wiki","url":"https://tenant.feishu.cn/docx/` + tok + `","message_at":1799913600},{"token":"defghijklmnopqrs","obj_type":"minutes","url":"https://tenant.feishu.cn/minutes/defghijklmnopqrs","message_at":1799913599,"backfill":true}]}`
	if n != 2 || got != want {
		t.Fatalf("added %d links: %s", n, got)
	}
}

func TestQueueCursorCompatibility(t *testing.T) {
	scopes := []string{"b", "", "a", "a"}
	epoch := AuthEpoch(time.Unix(1234, 0), scopes)
	if epoch != "5809b6b1bb544a76" || scopes[0] != "b" {
		t.Fatalf("epoch %q for scopes %q", epoch, scopes)
	}
	const raw = `{"auth_epoch":"5809b6b1bb544a76","items":[{"token":"a","obj_type":"docx","status":"scope_missing","attempts":3},{"token":"b","obj_type":"future","status":"future"}]}`
	st := ParsePendingLinksState(raw)
	if len(st.Items) != 2 || st.Items[1].ObjType.Valid() || st.Items[1].Status.Valid() {
		t.Fatalf("unexpected types or statuses: %+v", st.Items)
	}
	if got, err := MarshalPendingLinksState(epoch, st.Items); err != nil || got != raw {
		t.Fatalf("replay = %s, %v", got, err)
	}
	if got, err := MarshalPendingLinksState(epoch, nil); err != nil || got != "{}" {
		t.Fatalf("clear = %q, %v", got, err)
	}
}

func TestReservationDebtAndBackoff(t *testing.T) {
	now := time.Unix(100, 0)
	rate := FamilyRates()[FamDocSearch]
	// Preserve the original truncation of fractional seconds to nanoseconds.
	var bucket Bucket
	for i, step := range []struct{ delta, want time.Duration }{
		{0, 249_999_999 * time.Nanosecond},
		{0, 1_499_999_999 * time.Nanosecond},
		{-time.Second, 2750 * time.Millisecond},
		{time.Second, 3 * time.Second},
		{time.Minute, 249_999_999 * time.Nanosecond},
	} {
		if got := bucket.Reserve(now.Add(step.delta), rate); got != step.want {
			t.Fatalf("reservation %d: debt %v, want %v", i, got, step.want)
		}
	}
	var fallback Bucket
	if fallback.Reserve(now, 0) != 0 || fallback.Reserve(now, 0) != time.Second {
		t.Fatal("missing family must allow one request per second")
	}
	if got := Backoff(3, 0, func(d time.Duration) time.Duration { return d / 2 }); got != 9*time.Second {
		t.Fatal(got)
	}
	if got := Backoff(0, 2*time.Minute, nil); got != time.Minute {
		t.Fatal(got)
	}
	for i, want := range []time.Duration{time.Hour, 6 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		if got := LinkRetryDelay(i + 1); got != want {
			t.Fatalf("retry %d: %v", i+1, got)
		}
	}
}

func TestNamesProgressPageReplay(t *testing.T) {
	now := time.Unix(604900, 0)
	const raw = `{"scans":{"group":{"next":"p2","pages":1,"seen":["a","c"],"at":100},"past":{"done":true,"at":99},"bad":null},"contact":{"a":100,"old":99},"message":{"c":99},"mention":{"group\u00000":100}}`
	p := ParseNamesProgress(raw, now)
	scan := ScanFor(p, "group", []string{"c"})
	if scan == nil || scan.Next != "p2" || scan.Pages != 1 || ScanFor(p, "group", []string{"b"}) != nil {
		t.Fatalf("resume = %+v", scan)
	}
	KeepScan(p, "group", MemberScan{Pages: 2, Done: true, Seen: scan.Seen, At: scan.At})
	Mark(&p.Message, "c", now)
	const want = `{"scans":{"group":{"pages":2,"done":true,"seen":["a","c"],"at":100}},"contact":{"a":100},"message":{"c":604900},"mention":{"group\u00000":100}}`
	if got := EncodeNamesProgress(p); got != want {
		t.Fatalf("encoded %s", got)
	}
	next := ParseNamesProgress(want, now.Add(time.Second))
	if ScanFor(next, "group", []string{"a"}) != nil || Tried(next.Contact, "a") || !Tried(next.Message, "c") {
		t.Fatalf("expiry = %s", EncodeNamesProgress(next))
	}
}

func TestNamesProgressTrimTies(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	p := ParseNamesProgress("invalid", now)
	for i := range 5001 {
		id := fmt.Sprintf("%04d", i)
		Mark(&p.Contact, id, now)
		if i <= 500 {
			KeepScan(p, id, MemberScan{At: now.Unix()})
		}
	}
	Mark(&p.Contact, "5000", now.Add(time.Second))
	raw := EncodeNamesProgress(p)
	again := ParseNamesProgress(raw, now)
	if len(again.Contact) != 5000 || !Tried(again.Contact, "5000") || Tried(again.Contact, "4999") || len(again.Scans) != 500 || again.Scans["0500"] != nil || EncodeNamesProgress(again) != raw {
		t.Fatal("progress did not keep the newest entries with lexical tie-breaking")
	}
}

func TestRenderedMessageIdentity(t *testing.T) {
	const raw = `[
  {"block_id":"p","block_type":1,"children":["h","h","c"]},
  {"block_id":"h","parent_id":"p","block_type":3,"heading1":{"elements":[{"text_run":{"content":"Title"}}]}},
  {"block_id":"c","parent_id":"p","block_type":2,"text":{"elements":[
    {"mention_doc":{"title":"Doc","url":"https%3A%2F%2Ftenant.feishu.cn%2Fdocx%2FA1%3Fx%3Da+b"}}
  ]}}
]`
	var blocks []DocxBlock
	if err := json.Unmarshal([]byte(raw), &blocks); err != nil {
		t.Fatal(err)
	}
	const link = "https://tenant.feishu.cn/docx/A1?x=a+b"
	if got := RenderDocx("p", blocks); got != "# Title\n\n[Doc]("+link+")" {
		t.Fatalf("Markdown = %q", got)
	}
	if got := Bound("a"+strings.Repeat("é", 5), 9); got != "aé\n\n…" {
		t.Fatalf("cut = %q", got)
	}
	if kind, token := TokenFromURL(TrimLinkURL("https://tenant.feishu.cn/docx/" + validDocxToken + "?x=a+b).")); kind != "doc" || token != validDocxToken {
		t.Fatalf("link = %s, %s", kind, token)
	}
	if _, _, ok := DocLinkFromURL("https://feishu.cn.example.com/docx/A1"); ok {
		t.Fatal("accepted a foreign host")
	}
	if got := MessageFingerprint("  Team ", "ALEx", time.Unix(1_800_000_001, 0), "Hello\nWorld"); got != "67eb3fae522246424687e8630525c416235faf003b45888e16747244eebab8d6" {
		t.Fatalf("fingerprint = %s", got)
	}
}
