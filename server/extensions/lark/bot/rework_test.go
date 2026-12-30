package bot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func mediaParams(ref string) wire.ChannelSendParams {
	p := sendParams(ref, "body", "")
	p.Images = []wire.ChannelBlob{
		{Name: "a.jpg", Mime: "image/jpeg", Data: b64([]byte("IMG"))},
		{Name: "a.pdf", Mime: "application/pdf", Data: b64([]byte("PDF"))},
	}
	return p
}

func TestSegmentUUIDsAreDistinctStableAndBounded(t *testing.T) {
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	if _, err := s.send(context.Background(), mediaParams("ref-uuid")); err != nil {
		t.Fatal(err)
	}
	sends, _, _, _, _ := feishu.counts()
	if sends != 3 {
		t.Fatalf("sends = %d, want text+image+file", sends)
	}
	seen := map[string]bool{}
	for _, rec := range feishu.sendCalls {
		uuid, _ := rec.body["uuid"].(string)
		if len(uuid) > 50 {
			t.Fatalf("uuid %q longer than 50", uuid)
		}
		if seen[uuid] {
			t.Fatalf("segment uuid reused across segments: %q", uuid)
		}
		seen[uuid] = true
	}
	if len(seen) != 3 {
		t.Fatalf("distinct uuids = %d", len(seen))
	}

	// A full retry sends nothing new; the platform dedup sees no repeated uuid either.
	if _, err := s.send(context.Background(), mediaParams("ref-uuid")); err != nil {
		t.Fatal(err)
	}
	sends2, _, _, _, _ := feishu.counts()
	if sends2 != 3 || feishu.dedupCount() != 0 {
		t.Fatalf("retry sent again: calls=%d dedup=%d", sends2, feishu.dedupCount())
	}
}

func TestUploadsFinishBeforeAnyMessageSend(t *testing.T) {
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	if _, err := s.send(context.Background(), mediaParams("ref-order")); err != nil {
		t.Fatal(err)
	}
	order := feishu.eventOrder()
	firstSend := -1
	for i, e := range order {
		if strings.HasPrefix(e, "send:") {
			firstSend = i
			break
		}
	}
	if firstSend < 0 {
		t.Fatal("no send event")
	}
	for _, e := range order[:firstSend] {
		if !strings.HasPrefix(e, "upload:") {
			t.Fatalf("first event before all uploads: %v", order)
		}
	}
}

func TestPartialSuccessRetriesOnlyFailedSegment(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.failImageSend = true
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})

	p := mediaParams("ref-partial")
	p.Images = p.Images[:1] // text + one image
	if _, err := s.send(context.Background(), p); err == nil {
		t.Fatal("image rejection must fail the send")
	}
	// text succeeded; image is failed; nothing else sent.
	var doc receiptDoc
	raw := recs.get(receiptCollection, receiptKeyOf("ref-partial"))
	if err := jsonUnmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Segments) != 2 || doc.Segments[0].State != segSent || doc.Segments[1].State != segFailed {
		t.Fatalf("segment states = %+v", doc.Segments)
	}

	feishu.failImageSend = false
	if _, err := s.send(context.Background(), p); err != nil {
		t.Fatalf("retry: %v", err)
	}
	var types []string
	for _, rec := range feishu.sendCalls {
		types = append(types, toString(rec.body["msg_type"]))
	}
	// text, rejected image, retried image — the text segment is not sent again.
	if len(types) != 3 || types[0] != "text" || types[1] != "image" || types[2] != "image" {
		t.Fatalf("send sequence = %v", types)
	}
}

type tokenFailPlatform struct {
	*fakePlatform
}

func (t *tokenFailPlatform) TenantToken(context.Context) (string, int64, error) {
	return "", 0, errors.New("token endpoint unavailable")
}

func TestTokenFailureIsDefiniteNotSentAndRetryable(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	id := &fakeIdentity{owner: testOwnerOpenID}
	s := newService(config{
		appID: testAppID, domain: feishu.server.URL, contribution: "feishu",
		platform: &tokenFailPlatform{fakePlatform: &fakePlatform{bot: testBotOpenID}},
		host:     &fakeHost{}, identity: id.read, httpClient: feishu.server.Client(),
		records: recs, now: time.Now, logf: func(string, ...any) {},
	})
	_, err := s.send(context.Background(), sendParams("ref-token", "hi", ""))
	if err == nil {
		t.Fatal("token failure must error")
	}
	raw := recs.get(receiptCollection, receiptKeyOf("ref-token"))
	var doc receiptDoc
	if err := jsonUnmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, seg := range doc.Segments {
		if seg.State != segFailed {
			t.Fatalf("token failure must be failed (retryable), got %q", seg.State)
		}
	}
	sends, _, _, _, _ := feishu.counts()
	if sends != 0 {
		t.Fatalf("platform sends = %d after token failure", sends)
	}
}

func TestUploadFailureIsRetryableBeforeMessages(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.uploadFail = true
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})
	p := mediaParams("ref-upload-fail")
	if _, err := s.send(context.Background(), p); err == nil {
		t.Fatal("upload failure must error")
	}
	feishu.uploadFail = false
	if _, err := s.send(context.Background(), p); err != nil {
		t.Fatalf("retry after upload failure: %v", err)
	}
	sends, _, _, _, _ := feishu.counts()
	if sends != 3 {
		t.Fatalf("sends = %d after successful retry, want 3", sends)
	}
}

func TestCancelBeforeDispatchIsDefinite(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.send(ctx, sendParams("ref-cancel", "hi", ""))
	if err == nil {
		t.Fatal("canceled context must error")
	}
	raw := recs.get(receiptCollection, receiptKeyOf("ref-cancel"))
	var doc receiptDoc
	if err := jsonUnmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Segments[0].State != segFailed {
		t.Fatalf("pre-dispatch cancel must be failed, got %q", doc.Segments[0].State)
	}
}

func TestNoOwnerFailureIsRetryableAfterPairing(t *testing.T) {
	feishu := newFeishuFake(t)
	id := &fakeIdentity{owner: ""}
	recs := newFakeRecords()
	s := newService(config{
		appID: testAppID, domain: feishu.server.URL, contribution: "feishu",
		platform: &fakePlatform{bot: testBotOpenID}, host: &fakeHost{}, identity: id.read,
		httpClient: feishu.server.Client(), records: recs, now: time.Now, logf: func(string, ...any) {},
	})
	if _, err := s.send(context.Background(), sendParams("ref-owner", "hi", "")); err == nil {
		t.Fatal("missing owner must error")
	}
	id.owner = testOwnerOpenID
	if _, err := s.send(context.Background(), sendParams("ref-owner", "hi", "")); err != nil {
		t.Fatalf("retry after pairing: %v", err)
	}
	sends, _, _, _, _ := feishu.counts()
	if sends != 1 {
		t.Fatalf("sends = %d, want 1", sends)
	}
}

func TestTextEditUsesPutWithMsgTypeCardUsesPatch(t *testing.T) {
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})

	textP := sendParams("ref-edit-text2", "old", "")
	res, err := s.send(context.Background(), textP)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.edit(context.Background(), wire.ChannelEditParams{MessageID: res.MessageID, Text: "new"}); err != nil {
		t.Fatal(err)
	}
	ups := feishu.updates()
	if len(ups) != 1 || ups[0].method != "PUT" || ups[0].msgType != "text" {
		t.Fatalf("text update must PUT msg_type=text, got %+v", ups)
	}

	feishu2 := newFeishuFake(t)
	s2 := buildService(t, feishu2, newFakeRecords(), &fakeHost{})
	cardP := sendParams("ref-edit-card2", "q", "")
	cardP.Kind = "ask"
	cardP.Ask = &wire.ChannelAsk{Token: "t", Actions: []wire.MessagingAction{{ID: "ok", Title: "OK"}}}
	res2, err := s2.send(context.Background(), cardP)
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.edit(context.Background(), wire.ChannelEditParams{MessageID: res2.MessageID, Text: "done"}); err != nil {
		t.Fatal(err)
	}
	ups2 := feishu2.updates()
	if len(ups2) != 1 || ups2[0].method != "PATCH" || ups2[0].msgType != "" {
		t.Fatalf("card update must PATCH without msg_type, got %+v", ups2)
	}
	if strings.Contains(ups2[0].content, `"tag":"button"`) {
		t.Fatal("edited card must not keep buttons")
	}
}

func TestFingerprintIsStructuredNotConcatenated(t *testing.T) {
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	p1 := sendParams("ref-fp", "ab", "c")
	if _, err := s.send(context.Background(), p1); err != nil {
		t.Fatal(err)
	}
	// Concatenated text+reply_to ("abc") collides with p1; JSON boundaries differ.
	p2 := sendParams("ref-fp", "a", "bc")
	_, err := s.send(context.Background(), p2)
	if !errors.Is(err, errFingerprintConflict) {
		t.Fatalf("structured fingerprint must conflict, got %v", err)
	}
}

type blockingPressHost struct {
	started chan struct{}
}

func (h *blockingPressHost) ChannelReceive(context.Context, string, wire.ChannelMessage) error {
	return nil
}
func (h *blockingPressHost) ChannelPress(ctx context.Context, _ wire.ChannelPressParams) (wire.ChannelPressResult, error) {
	close(h.started)
	<-ctx.Done()
	return wire.ChannelPressResult{}, ctx.Err()
}

func TestPressHasTimeout(t *testing.T) {
	host := &blockingPressHost{started: make(chan struct{})}
	s := buildService(t, newFeishuFake(t), newFakeRecords(), host)
	s.cfg.pressTimeout = 30 * time.Millisecond
	data, err := s.handlePayload(context.Background(), cardEvent(
		map[string]any{"token": "t", "action": "allow"}, testOwnerOpenID, "om_1"))
	if err != nil {
		t.Fatalf("timed-out press must be acked normally, got error %v", err)
	}
	if !strings.Contains(string(data), "Persona App") {
		t.Fatalf("expected App-check toast, got %s", data)
	}
	select {
	case <-host.started:
	case <-time.After(time.Second):
		t.Fatal("press host was not called")
	}
}

func TestCardRenderFailureSendsNothingLeavesNoReceiptAndRetries(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})
	s.cfg.renderCard = func(string, *wire.ChannelAsk) (string, error) {
		return "", errors.New("card render failed")
	}

	p := mediaParams("ref-render-fail")
	p.Kind = "ask"
	p.Ask = &wire.ChannelAsk{Token: "tok", Actions: []wire.MessagingAction{{ID: "ok", Title: "OK"}}}

	if _, err := s.send(context.Background(), p); err == nil {
		t.Fatal("render failure must fail the send")
	}
	if sends, _, _, _, _ := feishu.counts(); sends != 0 {
		t.Fatalf("platform requests = %d, want 0", sends)
	}
	if raw := recs.get(receiptCollection, receiptKeyOf("ref-render-fail")); len(raw) != 0 {
		t.Fatalf("no receipt may be occupied after render failure: %s", raw)
	}

	// Same ref is retryable once rendering works.
	s.cfg.renderCard = renderCard
	res, err := s.send(context.Background(), p)
	if err != nil {
		t.Fatalf("retry after render failure: %v", err)
	}
	if res.MessageID == "" {
		t.Fatal("retry should return the sent message id")
	}
	if sends, _, _, _, _ := feishu.counts(); sends != 3 {
		t.Fatalf("requests after retry = %d, want card+image+file (3)", sends)
	}
}

func TestFingerprintEncodeFailureReturnsErrorWithoutReceipt(t *testing.T) {
	old := fingerprintMarshal
	fingerprintMarshal = func(any) ([]byte, error) { return nil, errors.New("cannot encode") }
	t.Cleanup(func() { fingerprintMarshal = old })

	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})
	_, err := s.send(context.Background(), sendParams("ref-fp-fail", "hi", ""))
	if err == nil {
		t.Fatal("fingerprint encode failure must be returned")
	}
	if sends, _, _, _, _ := feishu.counts(); sends != 0 {
		t.Fatalf("platform requests = %d, want 0", sends)
	}
	if raw := recs.get(receiptCollection, receiptKeyOf("ref-fp-fail")); len(raw) != 0 {
		t.Fatalf("no receipt may be occupied after fingerprint failure: %s", raw)
	}
}

func mustFingerprint(t *testing.T, p wire.ChannelSendParams) string {
	t.Helper()
	fp, err := fingerprintOf(p)
	if err != nil {
		t.Fatal(err)
	}
	return fp
}
