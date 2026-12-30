package bot

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func sendParams(ref, text, replyTo string) wire.ChannelSendParams {
	return wire.ChannelSendParams{
		Contribution: "feishu", Ref: ref, Text: text, Kind: "answer", ReplyTo: replyTo,
	}
}

func TestSendTextToOwnerAndReplaySameRef(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})

	res, err := s.send(context.Background(), sendParams("ref-1", "hello", ""))
	if err != nil {
		t.Fatal(err)
	}
	if res.MessageID != "om_sent_1" {
		t.Fatalf("message id = %q", res.MessageID)
	}
	sends, _, _, _, _ := feishu.counts()
	if sends != 1 {
		t.Fatalf("platform calls = %d, want 1", sends)
	}

	// Host retry with the same ref returns the stored id without another platform call.
	res2, err := s.send(context.Background(), sendParams("ref-1", "hello", ""))
	if err != nil {
		t.Fatal(err)
	}
	if res2.MessageID != res.MessageID {
		t.Fatalf("replay id %q != %q", res2.MessageID, res.MessageID)
	}
	sends, _, _, _, _ = feishu.counts()
	if sends != 1 {
		t.Fatalf("platform calls after replay = %d, want 1", sends)
	}

	raw := recs.get(receiptCollection, receiptKeyOf("ref-1"))
	var doc receiptDoc
	if err := jsonUnmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.State != segSent || doc.MessageID != "om_sent_1" {
		t.Fatalf("receipt = %+v", doc)
	}
}

func TestSendRepliesToAnchor(t *testing.T) {
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	if _, err := s.send(context.Background(), sendParams("ref-r", "answer", "om_question_1")); err != nil {
		t.Fatal(err)
	}
	_, replies, _, _, _ := feishu.counts()
	if replies != 1 {
		t.Fatalf("reply calls = %d", replies)
	}
}

func TestSendWithoutOwnerCannotSend(t *testing.T) {
	feishu := newFeishuFake(t)
	id := &fakeIdentity{owner: "", groups: map[string]bool{}}
	s := newService(config{
		appID: testAppID, domain: feishu.server.URL, contribution: "feishu",
		platform: nil, host: &fakeHost{}, identity: id.read,
		httpClient: feishu.server.Client(), records: newFakeRecords(),
		now: time.Now, logf: func(string, ...any) {},
	})
	_, err := s.send(context.Background(), sendParams("ref-n", "hi", ""))
	if err == nil || !errors.Is(err, errNoOwner) {
		t.Fatalf("want no-owner error, got %v", err)
	}
	sends, _, _, _, _ := feishu.counts()
	if sends != 0 {
		t.Fatalf("platform called %d times without owner", sends)
	}
}

func TestSameRefConcurrentSendsCallPlatformOnce(t *testing.T) {
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})

	const n = 12
	var wg sync.WaitGroup
	results := make([]wire.ChannelSendResult, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = s.send(context.Background(), sendParams("ref-concurrent", "same body", ""))
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d: %v", i, err)
		}
		if results[i].MessageID != "om_sent_1" {
			t.Fatalf("goroutine %d id %q", i, results[i].MessageID)
		}
	}
	sends, _, _, _, _ := feishu.counts()
	if sends != 1 {
		t.Fatalf("platform sends = %d, want exactly 1", sends)
	}
}

func TestUnknownOutcomeIsNeverRetried(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.setMode("500")
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})

	_, err := s.send(context.Background(), sendParams("ref-unknown", "hi", ""))
	if err == nil {
		t.Fatal("expected failure on 5xx")
	}
	raw := recs.get(receiptCollection, receiptKeyOf("ref-unknown"))
	var doc receiptDoc
	if err := jsonUnmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.State != segUnknown {
		t.Fatalf("state = %q, want unknown", doc.State)
	}

	// Host retries with the same ref; plugin must not call the platform again.
	_, err = s.send(context.Background(), sendParams("ref-unknown", "hi", ""))
	if err == nil {
		t.Fatal("unknown must still surface as error")
	}
	sends, _, _, _, _ := feishu.counts()
	if sends != 1 {
		t.Fatalf("platform sends = %d, want 1 (no resend)", sends)
	}
}

func TestResponseLostMarksUnknownAndSurvivesRestart(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.setMode("malformed")
	recs := newFakeRecords()

	first := buildService(t, feishu, recs, &fakeHost{})
	if _, err := first.send(context.Background(), sendParams("ref-lost", "hi", "")); err == nil {
		t.Fatal("malformed success response must be an error")
	}

	// A new process (restart) shares the durable record but has fresh in-memory locks.
	second := buildService(t, feishu, recs, &fakeHost{})
	_, err := second.send(context.Background(), sendParams("ref-lost", "hi", ""))
	if err == nil {
		t.Fatal("restart must not resend an unknown intent")
	}
	sends, _, _, _, _ := feishu.counts()
	if sends != 1 {
		t.Fatalf("platform sends = %d, want 1 across restart", sends)
	}
}

func TestCrashAfterClaimBlocksResend(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	// Simulate a process that crashed after persisting "sending" but before any response.
	recs.seed(receiptCollection, receiptKeyOf("ref-crash"), mustJSON(receiptDoc{
		Ref: "ref-crash", Fingerprint: mustFingerprint(t, sendParams("ref-crash", "hi", "")),
		State: segSending, At: time.Now(),
	}))
	s := buildService(t, feishu, recs, &fakeHost{})
	_, err := s.send(context.Background(), sendParams("ref-crash", "hi", ""))
	if err == nil {
		t.Fatal("stale sending intent must be treated as unknown")
	}
	sends, _, _, _, _ := feishu.counts()
	if sends != 0 {
		t.Fatalf("platform sends = %d, want 0", sends)
	}
}

func TestDefinitiveRejectionCanRetry(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.setMode("400")
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})

	_, err := s.send(context.Background(), sendParams("ref-retry", "hi", ""))
	if err == nil {
		t.Fatal("400 must fail")
	}
	raw := recs.get(receiptCollection, receiptKeyOf("ref-retry"))
	var doc receiptDoc
	_ = jsonUnmarshal(raw, &doc)
	if doc.State != segFailed {
		t.Fatalf("state = %q, want failed", doc.State)
	}

	feishu.setMode("ok")
	res, err := s.send(context.Background(), sendParams("ref-retry", "hi", ""))
	if err != nil {
		t.Fatalf("retry after definitive rejection: %v", err)
	}
	if res.MessageID != "om_sent_1" {
		t.Fatalf("id %q", res.MessageID)
	}
	sends, _, _, _, _ := feishu.counts()
	if sends != 2 {
		t.Fatalf("calls = %d, want 2 (first rejected, retry accepted)", sends)
	}
}

func TestSameRefDifferentBodyConflicts(t *testing.T) {
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	if _, err := s.send(context.Background(), sendParams("ref-x", "first", "")); err != nil {
		t.Fatal(err)
	}
	_, err := s.send(context.Background(), sendParams("ref-x", "second", ""))
	if err == nil || !errors.Is(err, errFingerprintConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
	sends, _, _, _, _ := feishu.counts()
	if sends != 1 {
		t.Fatalf("platform calls = %d", sends)
	}
}

func TestImagesAndFilesSentUnderRef(t *testing.T) {
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	p := sendParams("ref-media", "caption", "")
	p.Images = []wire.ChannelBlob{{Mime: "image/jpeg", Data: b64([]byte("JPEGDATA"))}}
	_, err := s.send(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, images, _ := feishu.counts()
	if images != 1 {
		t.Fatalf("image uploads = %d", images)
	}

	feishu2 := newFeishuFake(t)
	s2 := buildService(t, feishu2, newFakeRecords(), &fakeHost{})
	p2 := sendParams("ref-file", "see file", "")
	p2.Images = []wire.ChannelBlob{{Name: "a.pdf", Mime: "application/pdf", Data: b64([]byte("PDFDATA"))}}
	if _, err := s2.send(context.Background(), p2); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, files := feishu2.counts()
	if files != 1 {
		t.Fatalf("file uploads = %d", files)
	}
}

func TestEditTextAndCard(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})

	textP := sendParams("ref-edit-text", "old", "")
	res, err := s.send(context.Background(), textP)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.edit(context.Background(), wire.ChannelEditParams{
		Contribution: "feishu", MessageID: res.MessageID, Text: "new",
	}); err != nil {
		t.Fatal(err)
	}
	_, _, updates, _, _ := feishu.counts()
	if updates != 1 {
		t.Fatalf("updates = %d", updates)
	}

	feishu2 := newFeishuFake(t)
	s2 := buildService(t, feishu2, newFakeRecords(), &fakeHost{})
	cardP := sendParams("ref-edit-card", "question", "")
	cardP.Kind = "ask"
	cardP.Ask = &wire.ChannelAsk{Token: "tok1", Actions: []wire.MessagingAction{
		{ID: "allow", Title: "Allow"}, {ID: "deny", Title: "Deny", Destructive: true},
	}}
	res2, err := s2.send(context.Background(), cardP)
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.edit(context.Background(), wire.ChannelEditParams{
		Contribution: "feishu", MessageID: res2.MessageID, Text: "resolved",
	}); err != nil {
		t.Fatal(err)
	}
	_, _, updates2, _, _ := feishu2.counts()
	if updates2 != 1 {
		t.Fatalf("card updates = %d", updates2)
	}
}
