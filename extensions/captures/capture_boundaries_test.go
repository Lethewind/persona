package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func rpcCode(err error) string {
	var rpcErr *ext.Error
	if errors.As(err, &rpcErr) {
		return rpcErr.Code
	}
	return ""
}

func TestNormalizeCreateFieldBoundaries(t *testing.T) {
	valid := CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: "hello"}
	if _, err := normalizeCreate(valid); err != nil {
		t.Fatalf("baseline rejected: %v", err)
	}
	for _, source := range []Source{SourceShareIOS, SourceShareAndroid, SourceWatch, SourceSiri, SourceWeb, SourceFeishu, SourceShortcut} {
		in := valid
		in.Source = string(source)
		if _, err := normalizeCreate(in); err != nil {
			t.Fatalf("source %q rejected: %v", source, err)
		}
	}
	for _, kind := range []Kind{KindText, KindURL, KindVoice} {
		in := valid
		in.Kind = string(kind)
		if kind == KindURL {
			in.URL = "https://example.com"
		}
		if _, err := normalizeCreate(in); err != nil {
			t.Fatalf("kind %q rejected: %v", kind, err)
		}
	}

	longURL := "https://example.com/" + strings.Repeat("a", urlMost-len("https://example.com/"))
	longHint := strings.Repeat("h", 128)
	text32K := strings.Repeat("a", textMost)
	multibyte32K := strings.Repeat("\U0001F600", textMost/4)

	for _, tc := range []struct {
		name  string
		in    CreateInput
		field string
	}{
		{"operation too short", CreateInput{ClientOperationID: "1234567", Source: "web", Kind: "text", Text: "x"}, "client_operation_id"},
		{"operation too long", CreateInput{ClientOperationID: strings.Repeat("a", 129), Source: "web", Kind: "text", Text: "x"}, "client_operation_id"},
		{"operation slash", CreateInput{ClientOperationID: "op/12345", Source: "web", Kind: "text", Text: "x"}, "client_operation_id"},
		{"operation space", CreateInput{ClientOperationID: "op 12345", Source: "web", Kind: "text", Text: "x"}, "client_operation_id"},
		{"operation unicode", CreateInput{ClientOperationID: "op-\u00e9-1234", Source: "web", Kind: "text", Text: "x"}, "client_operation_id"},
		{"unknown source", CreateInput{ClientOperationID: "op-12345", Source: "Web", Kind: "text", Text: "x"}, "source"},
		{"empty source", CreateInput{ClientOperationID: "op-12345", Kind: "text", Text: "x"}, "source"},
		{"unknown kind", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "image", Text: "x"}, "kind"},
		{"empty kind", CreateInput{ClientOperationID: "op-12345", Source: "web", Text: "x"}, "kind"},
		{"text too large", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: text32K + "a"}, "text"},
		{"text multibyte too large", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: multibyte32K + "\U0001F600"}, "text"},
		{"text invalid utf8", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: string([]byte{0xff, 'a'})}, "text"},
		{"whitespace text without url", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: " \t\n"}, "text_or_url"},
		{"control text without url", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: "\x01\x02"}, "text_or_url"},
		{"url kind without url", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "url", Text: "note"}, "url_required"},
		{"url too large", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "url", URL: longURL + "a"}, "url"},
		{"url invalid utf8", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "url", URL: "https://example.com/\xff"}, "url"},
		{"url ftp", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "url", URL: "ftp://example.com/x"}, "url"},
		{"url missing host", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "url", URL: "https://"}, "url"},
		{"url space in host", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "url", URL: "https://exa mple.com"}, "url"},
		{"url control char", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "url", URL: "https://example.com/\x01"}, "url"},
		{"url relative", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "url", URL: "//example.com/x"}, "url"},
		{"space hint too long", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: "x", SpaceHint: longHint + "h"}, "space_hint"},
		{"space hint control", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: "x", SpaceHint: "a\nb"}, "space_hint"},
		{"space hint invalid utf8", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: "x", SpaceHint: "a\xffb"}, "space_hint"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := normalizeCreate(tc.in)
			if !errors.Is(err, ErrInvalidCapture) || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("err = %v, want ErrInvalidCapture(%s)", err, tc.field)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		in    CreateInput
		check func(t *testing.T, out normalizedCreate)
	}{
		{"operation length 8", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: "x"}, func(t *testing.T, out normalizedCreate) {}},
		{"operation length 128", CreateInput{ClientOperationID: strings.Repeat("a", 128), Source: "web", Kind: "text", Text: "x"}, func(t *testing.T, out normalizedCreate) {}},
		{"operation punctuation", CreateInput{ClientOperationID: "A_z.0:-9", Source: "web", Kind: "text", Text: "x"}, func(t *testing.T, out normalizedCreate) {}},
		{"text exact byte limit", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: text32K}, func(t *testing.T, out normalizedCreate) {
			if len(out.Text) != textMost {
				t.Fatalf("text bytes = %d", len(out.Text))
			}
		}},
		{"text multibyte exact byte limit", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: multibyte32K}, func(t *testing.T, out normalizedCreate) {
			if len(out.Text) != textMost {
				t.Fatalf("multibyte text bytes = %d", len(out.Text))
			}
		}},
		{"whitespace text with url", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: "  ", URL: "https://example.com/x"}, func(t *testing.T, out normalizedCreate) {
			if out.Text != "" || out.URL != "https://example.com/x" {
				t.Fatalf("out = %+v", out)
			}
		}},
		{"control text with url", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: "\x01", URL: "https://example.com/x"}, func(t *testing.T, out normalizedCreate) {}},
		{"url exact limit", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "url", URL: longURL}, func(t *testing.T, out normalizedCreate) {
			if len(out.URL) != urlMost {
				t.Fatalf("url bytes = %d", len(out.URL))
			}
		}},
		{"url uppercase scheme", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "url", URL: "HTTP://EXAMPLE.COM/x"}, func(t *testing.T, out normalizedCreate) {}},
		{"url ipv6", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "url", URL: "https://[::1]:443/x"}, func(t *testing.T, out normalizedCreate) {}},
		{"text with url and hint", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: "  note  ", URL: " https://example.com/x ", SpaceHint: " home "}, func(t *testing.T, out normalizedCreate) {
			if out.Text != "note" || out.URL != "https://example.com/x" || out.SpaceHint != "home" {
				t.Fatalf("out = %+v", out)
			}
		}},
		{"space hint exact limit", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: "x", SpaceHint: longHint}, func(t *testing.T, out normalizedCreate) {
			if len(out.SpaceHint) != 128 {
				t.Fatalf("hint bytes = %d", len(out.SpaceHint))
			}
		}},
		{"space hint whitespace", CreateInput{ClientOperationID: "op-12345", Source: "web", Kind: "text", Text: "x", SpaceHint: "   "}, func(t *testing.T, out normalizedCreate) {
			if out.SpaceHint != "" {
				t.Fatalf("hint = %q", out.SpaceHint)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := normalizeCreate(tc.in)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			tc.check(t, out)
		})
	}

	// Service.Create rejects without storing and never echoes the rejected text in the error.
	store := newFixtureStore()
	service := newTestService(t, store)
	secret := strings.Repeat("secret", 6000)
	_, err := service.Create(t.Context(), validCreate("operation-redaction-1", secret))
	if !errors.Is(err, ErrInvalidCapture) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("oversized Create err = %v", err)
	}
	if store.count(testScope) != 0 {
		t.Fatalf("rejected Create stored %d rows", store.count(testScope))
	}
	targets := targetFunc(func(context.Context, string) (bool, error) { return false, nil })
	targetService := newTestService(t, store, WithCaptureTargets(targets))
	denied := validCreate("operation-target-0001", "note")
	denied.SpaceHint = "work"
	if _, err := targetService.Create(t.Context(), denied); !errors.Is(err, ErrInvalidCapture) {
		t.Fatalf("denied space hint err = %v", err)
	}
	if store.count(testScope) != 0 {
		t.Fatal("denied space hint stored a row")
	}
}

func TestQuickActionEnvelopeAndInputBoundaries(t *testing.T) {
	ctx := t.Context()
	fixedClock := time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)
	store := newFixtureStore()
	service := newTestService(t, store, WithClock(func() time.Time { return fixedClock }))

	validCaller := func() *wire.QuickCaller {
		return &wire.QuickCaller{
			DeviceID: "phone-1", Role: wire.QuickAudienceFull, Source: wire.QuickSourceShortcut,
			Installation: "installation-a", Owner: "owner-a",
		}
	}
	request := func(mode, operation, text string) *ext.ShortcutRequest {
		req := captureQuickRequest(mode, operation, text, wire.QuickAudienceFull)
		req.Quick.Caller = validCaller()
		return req
	}

	if _, err := service.quickSave(ctx, nil); rpcCode(err) != "permission_denied" {
		t.Fatalf("nil request err = %v", err)
	}
	for name, mutate := range map[string]func(*wire.QuickCaller){
		"empty device":        func(c *wire.QuickCaller) { c.DeviceID = "" },
		"empty installation":  func(c *wire.QuickCaller) { c.Installation = "" },
		"empty owner":         func(c *wire.QuickCaller) { c.Owner = "" },
		"answer role":         func(c *wire.QuickCaller) { c.Role = wire.QuickAudienceAnswer },
		"notification source": func(c *wire.QuickCaller) { c.Source = wire.QuickSourceNotification },
		"watch source":        func(c *wire.QuickCaller) { c.Source = wire.QuickSourceWatch },
	} {
		t.Run("caller "+name, func(t *testing.T) {
			req := request(wire.QuickModeSnapshot, "", "")
			mutate(req.Quick.Caller)
			if _, err := service.quickSummary(ctx, req); rpcCode(err) != "permission_denied" {
				t.Fatalf("err = %v, want permission_denied", err)
			}
		})
	}

	var nilService *Service
	if _, err := nilService.quickSave(ctx, request(wire.QuickModeExecute, "operation-nil-svc-01", "note")); rpcCode(err) != "invalid" {
		t.Fatalf("nil service quickSave err = %v", err)
	}
	if _, err := nilService.quickSummary(ctx, request(wire.QuickModeSnapshot, "", "")); rpcCode(err) != "invalid" {
		t.Fatalf("nil service quickSummary err = %v", err)
	}

	t.Run("snapshot envelope", func(t *testing.T) {
		for name, mutate := range map[string]func(*wire.QuickRequest){
			"wrong mode":   func(q *wire.QuickRequest) { q.Mode = wire.QuickModePrepare },
			"operation id": func(q *wire.QuickRequest) { q.OperationID = "operation-snapshot-1" },
			"ticket":       func(q *wire.QuickRequest) { q.Ticket = "ticket-0123456789abcdef" },
			"occurrence":   func(q *wire.QuickRequest) { q.OccurrenceRef = "occurrence-0001" },
			"input":        func(q *wire.QuickRequest) { q.Input = &wire.QuickInput{Text: "x"} },
		} {
			t.Run(name, func(t *testing.T) {
				req := request(wire.QuickModeSnapshot, "", "")
				mutate(req.Quick)
				if _, err := service.quickSummary(ctx, req); rpcCode(err) != "invalid" {
					t.Fatalf("err = %v, want invalid", err)
				}
			})
		}
		req := request(wire.QuickModeSnapshot, "", "")
		req.Quick.Input = nil
		req.Quick.OperationID = ""
		req.Quick.Ticket = ""
		req.Quick.OccurrenceRef = ""
		res, err := service.quickSummary(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		snapshot := res.Quick.Snapshot
		if snapshot == nil || !snapshot.ObservedAt.Equal(fixedClock) || !snapshot.ValidUntil.Equal(fixedClock.Add(5*time.Minute)) {
			t.Fatalf("snapshot = %+v", snapshot)
		}
		if snapshot.Options == nil || len(snapshot.Options) != 0 || len(snapshot.Metrics) != 4 {
			t.Fatalf("snapshot options/metrics = %+v", snapshot)
		}
		raw, _ := json.Marshal(res)
		if err := wire.ValidateJSON("ShortcutResult", raw); err != nil {
			t.Fatalf("invalid ShortcutResult: %v\n%s", err, raw)
		}
	})

	t.Run("receipt envelope", func(t *testing.T) {
		for name, mutate := range map[string]func(*wire.QuickRequest){
			"input":      func(q *wire.QuickRequest) { q.Input = &wire.QuickInput{Text: "x"} },
			"ticket":     func(q *wire.QuickRequest) { q.Ticket = "ticket-0123456789abcdef" },
			"occurrence": func(q *wire.QuickRequest) { q.OccurrenceRef = "occurrence-0001" },
		} {
			t.Run(name, func(t *testing.T) {
				req := request(wire.QuickModeReceipt, "operation-receipt-01", "")
				mutate(req.Quick)
				if _, err := service.quickSave(ctx, req); rpcCode(err) != "invalid" {
					t.Fatalf("err = %v, want invalid", err)
				}
			})
		}
		if _, err := service.quickSave(ctx, request(wire.QuickModeReceipt, "short", "")); rpcCode(err) != "invalid" {
			t.Fatalf("short receipt id err = %v", err)
		}
		if _, err := service.quickSave(ctx, request(wire.QuickModeReceipt, "operation-receipt-01", "")); rpcCode(err) != "not_found" {
			t.Fatalf("unknown receipt err = %v", err)
		}
	})

	t.Run("prepare and execute input", func(t *testing.T) {
		for name, mutate := range map[string]func(*wire.QuickRequest){
			"missing input": func(q *wire.QuickRequest) { q.Input = nil },
			"option input":  func(q *wire.QuickRequest) { q.Input = &wire.QuickInput{OptionID: "opt_1"} },
			"integer input": func(q *wire.QuickRequest) { n := int64(1); q.Input = &wire.QuickInput{Integer: &n} },
			"occurrence":    func(q *wire.QuickRequest) { q.OccurrenceRef = "occurrence-0001" },
			"prepare ticket": func(q *wire.QuickRequest) {
				q.Mode = wire.QuickModePrepare
				q.Ticket = "ticket-0123456789abcdef"
			},
		} {
			t.Run(name, func(t *testing.T) {
				req := request(wire.QuickModeExecute, "operation-input-0001", "note")
				mutate(req.Quick)
				if _, err := service.quickSave(ctx, req); rpcCode(err) != "invalid" {
					t.Fatalf("err = %v, want invalid", err)
				}
			})
		}
		for _, text := range []string{"", "   ", "\x01\x02", string([]byte{0xff, 'a'}), strings.Repeat("a", quickSaveTextMost+1)} {
			if _, err := service.quickSave(ctx, request(wire.QuickModeExecute, "operation-input-0002", text)); rpcCode(err) != "invalid" {
				t.Fatalf("text %d bytes err = %v, want invalid", len(text), err)
			}
		}
		if _, err := service.quickSave(ctx, request("other", "operation-input-0003", "note")); rpcCode(err) != "invalid" {
			t.Fatalf("unknown mode err = %v", err)
		}
		if _, err := service.quickSave(ctx, request(wire.QuickModePrepare, "short", "note")); rpcCode(err) != "invalid" {
			t.Fatalf("short operation id err = %v", err)
		}
		if _, err := service.quickSave(ctx, request(wire.QuickModePrepare, strings.Repeat("a", 129), "note")); rpcCode(err) != "invalid" {
			t.Fatalf("long operation id err = %v", err)
		}
		if store.count(testScope) != 0 {
			t.Fatalf("rejected quick actions stored %d rows", store.count(testScope))
		}

		// Exact byte limit is accepted; surrounding whitespace is normalized before storage and comparison.
		maxText := strings.Repeat("a", quickSaveTextMost)
		prepared, err := service.quickSave(ctx, request(wire.QuickModePrepare, "operation-max-text-1", maxText))
		if err != nil || prepared.Quick == nil || prepared.Quick.Snapshot != nil || prepared.Quick.Ticket != nil || prepared.Quick.Receipt != nil {
			t.Fatalf("prepare max text = %+v err=%v", prepared, err)
		}
		if store.count(testScope) != 0 {
			t.Fatal("prepare stored a capture")
		}
		execute := request(wire.QuickModeExecute, "operation-padded-0001", "  padded note  ")
		execute.Quick.Ticket = "ticket-0123456789abcdef"
		res, err := service.quickSave(ctx, execute)
		if err != nil {
			t.Fatal(err)
		}
		receipt := res.Quick.Receipt
		if receipt == nil || receipt.Duplicate || receipt.Status != "committed" || receipt.ReceiptID == "" {
			t.Fatalf("receipt = %+v", receipt)
		}
		raw, _ := json.Marshal(res)
		if err := wire.ValidateJSON("ShortcutResult", raw); err != nil {
			t.Fatalf("invalid execute ShortcutResult: %v\n%s", err, raw)
		}
		stored, ok := store.get(testScope, CaptureID(receipt.ReceiptID))
		if !ok || stored.Text != "padded note" || stored.Source != SourceShortcut || stored.Kind != KindText {
			t.Fatalf("stored capture = %+v ok=%v", stored, ok)
		}
		prepSame, err := service.quickSave(ctx, request(wire.QuickModePrepare, "operation-padded-0001", "padded note"))
		if err != nil || prepSame.Quick == nil {
			t.Fatalf("prepare matching existing err = %v", err)
		}
		_, err = service.quickSave(ctx, request(wire.QuickModePrepare, "operation-padded-0001", "different note"))
		if rpcCode(err) != "conflict" || strings.Contains(err.Error(), "different note") {
			t.Fatalf("conflicting prepare err = %v", err)
		}
		replay, err := service.quickSave(ctx, request(wire.QuickModeExecute, "operation-padded-0001", "padded note"))
		if err != nil || !replay.Quick.Receipt.Duplicate || replay.Quick.Receipt.ReceiptID != receipt.ReceiptID {
			t.Fatalf("replay = %+v err=%v", replay, err)
		}
		_, err = service.quickSave(ctx, request(wire.QuickModeExecute, "operation-padded-0001", "changed note"))
		if rpcCode(err) != "conflict" || strings.Contains(err.Error(), "changed note") {
			t.Fatalf("conflicting execute err = %v", err)
		}
		receiptLookup, err := service.quickSave(ctx, request(wire.QuickModeReceipt, "operation-padded-0001", ""))
		if err != nil {
			t.Fatal(err)
		}
		if got := receiptLookup.Quick.Receipt; got == nil || !got.Duplicate || got.ReceiptID != receipt.ReceiptID || !got.ConfirmedAt.Equal(stored.CreatedAt.UTC()) {
			t.Fatalf("receipt lookup = %+v", got)
		}
		raw, _ = json.Marshal(receiptLookup)
		if err := wire.ValidateJSON("ShortcutResult", raw); err != nil {
			t.Fatalf("invalid receipt ShortcutResult: %v\n%s", err, raw)
		}
	})
}

func TestQuickActionConcurrentExecuteSameOperation(t *testing.T) {
	ctx := t.Context()
	base := time.Date(2026, 12, 28, 16, 0, 0, 0, time.UTC)
	request := func(operation, text string) *ext.ShortcutRequest {
		return captureQuickRequest(wire.QuickModeExecute, operation, text, wire.QuickAudienceFull)
	}

	t.Run("same text", func(t *testing.T) {
		hub := newStatefulRecordHub()
		store := newStatefulStore(t, hub)
		service := newStatefulService(t, store, WithClock(func() time.Time { return base }))
		const workers = 16
		start := make(chan struct{})
		receipts := make([]*wire.QuickReceipt, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				res, err := service.quickSave(ctx, request("operation-concurrent-same", "same note"))
				errs[i] = err
				if err == nil {
					receipts[i] = res.Quick.Receipt
				}
			}(i)
		}
		close(start)
		wg.Wait()
		first := 0
		duplicates := 0
		id := ""
		for i := range workers {
			if errs[i] != nil {
				t.Fatalf("worker %d err = %v", i, errs[i])
			}
			if receipts[i] == nil {
				t.Fatalf("worker %d missing receipt", i)
			}
			if id == "" {
				id = receipts[i].ReceiptID
			}
			if receipts[i].ReceiptID != id {
				t.Fatalf("worker %d id = %s, want %s", i, receipts[i].ReceiptID, id)
			}
			if receipts[i].Duplicate {
				duplicates++
			} else {
				first++
			}
		}
		if first != 1 || duplicates != workers-1 {
			t.Fatalf("first=%d duplicates=%d", first, duplicates)
		}
		if hub.count(recordCollectionCaptures) != 1 || hub.count(recordCollectionActive) != 1 ||
			hub.count(recordCollectionPending) != 1 || hub.count(recordCollectionOperations) != 1 {
			t.Fatalf("rows after concurrent quick saves: captures=%d active=%d pending=%d operations=%d",
				hub.count(recordCollectionCaptures), hub.count(recordCollectionActive),
				hub.count(recordCollectionPending), hub.count(recordCollectionOperations))
		}
	})

	t.Run("different texts", func(t *testing.T) {
		hub := newStatefulRecordHub()
		store := newStatefulStore(t, hub)
		service := newStatefulService(t, store, WithClock(func() time.Time { return base }))
		const perGroup = 8
		start := make(chan struct{})
		type outcome struct {
			receipt *wire.QuickReceipt
			err     error
		}
		results := make([][]outcome, 2)
		texts := []string{"first note", "second note"}
		var wg sync.WaitGroup
		for group := range 2 {
			results[group] = make([]outcome, perGroup)
			for i := range perGroup {
				wg.Add(1)
				go func(group, i int) {
					defer wg.Done()
					<-start
					res, err := service.quickSave(ctx, request("operation-concurrent-diff", texts[group]))
					if err == nil {
						results[group][i] = outcome{receipt: res.Quick.Receipt}
					} else {
						results[group][i] = outcome{err: err}
					}
				}(group, i)
			}
		}
		close(start)
		wg.Wait()
		successGroup := -1
		winnerID := ""
		for group := range 2 {
			successes := 0
			for i := range perGroup {
				out := results[group][i]
				if out.err != nil {
					if rpcCode(out.err) != "conflict" {
						t.Fatalf("group %d worker %d err = %v, want conflict", group, i, out.err)
					}
					continue
				}
				successes++
				if winnerID == "" {
					winnerID = out.receipt.ReceiptID
				} else if out.receipt.ReceiptID != winnerID {
					t.Fatalf("receipt id mismatch: %s vs %s", out.receipt.ReceiptID, winnerID)
				}
			}
			if successes != 0 && successes != perGroup {
				t.Fatalf("group %d had mixed outcomes: %d successes", group, successes)
			}
			if successes == perGroup {
				if successGroup != -1 {
					t.Fatal("both text groups succeeded for one operation")
				}
				successGroup = group
			}
		}
		if successGroup == -1 {
			t.Fatal("neither text group succeeded")
		}
		stored, ok, err := store.GetByOperation(ctx, testRecordScope(), "operation-concurrent-diff")
		if err != nil || !ok || stored.Text != texts[successGroup] || string(stored.ID) != winnerID {
			t.Fatalf("stored = %+v ok=%v err=%v, want text %q", stored, ok, err, texts[successGroup])
		}
		if hub.count(recordCollectionCaptures) != 1 || hub.count(recordCollectionActive) != 1 || hub.count(recordCollectionPending) != 1 {
			t.Fatalf("rows after conflicting quick saves: captures=%d active=%d pending=%d",
				hub.count(recordCollectionCaptures), hub.count(recordCollectionActive), hub.count(recordCollectionPending))
		}
	})

	t.Run("distinct operations and receipts", func(t *testing.T) {
		hub := newStatefulRecordHub()
		store := newStatefulStore(t, hub)
		service := newStatefulService(t, store, WithClock(func() time.Time { return base }))
		const workers = 12
		start := make(chan struct{})
		ids := make([]string, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				res, err := service.quickSave(ctx, request(fmt.Sprintf("operation-distinct-%02d", i), fmt.Sprintf("note %d", i)))
				errs[i] = err
				if err == nil {
					ids[i] = res.Quick.Receipt.ReceiptID
				}
			}(i)
		}
		close(start)
		wg.Wait()
		seen := map[string]bool{}
		for i := range workers {
			if errs[i] != nil {
				t.Fatalf("worker %d err = %v", i, errs[i])
			}
			if ids[i] == "" || seen[ids[i]] {
				t.Fatalf("worker %d id = %q duplicate=%v", i, ids[i], seen[ids[i]])
			}
			seen[ids[i]] = true
		}
		if hub.count(recordCollectionCaptures) != workers {
			t.Fatalf("captures = %d, want %d", hub.count(recordCollectionCaptures), workers)
		}
		active, err := service.Active(ctx)
		if err != nil || active.Waiting != workers || active.New != workers || active.Sensitive != workers || active.Safe != 0 {
			t.Fatalf("active = %+v err=%v", active, err)
		}
		start = make(chan struct{})
		lookups := make([]*wire.QuickReceipt, workers)
		for i := range workers {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				res, err := service.quickSave(ctx, captureQuickRequest(wire.QuickModeReceipt, "operation-distinct-00", "", wire.QuickAudienceFull))
				if err == nil {
					lookups[i] = res.Quick.Receipt
				}
			}(i)
		}
		close(start)
		wg.Wait()
		for i := range workers {
			if lookups[i] == nil || !lookups[i].Duplicate || lookups[i].ReceiptID != ids[0] {
				t.Fatalf("lookup %d = %+v", i, lookups[i])
			}
		}
	})
}

func TestFilerDocumentAndErrorBoundaries(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
		ok   bool
	}{
		{"health", "health", true},
		{" Health ", "health", true},
		{"A1_b-2", "a1_b-2", true},
		{"9", "9", true},
		{strings.Repeat("a", 40), strings.Repeat("a", 40), true},
		{"", "", false},
		{"   ", "", false},
		{"_a", "", false},
		{"a_", "", false},
		{"-a", "", false},
		{"a-", "", false},
		{"a b", "", false},
		{"a.b", "", false},
		{"a/b", "", false},
		{"a\u00e9", "", false},
		{strings.Repeat("a", 41), "", false},
	} {
		got, ok := normalizeKBCategory(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("normalizeKBCategory(%q) = %q, %v; want %q, %v", tc.raw, got, ok, tc.want, tc.ok)
		}
	}

	created := time.Date(2026, 12, 28, 17, 0, 0, 0, time.UTC)
	full := Capture{
		ID: "cap_doc_1", Text: "note body", URL: "https://example.com/x", SpaceHint: "home", CreatedAt: created,
		Classification: Classification{
			Tagged: true, Title: "  Title\nHere  ", Track: "Work",
			Categories: []Category{{Name: "health"}},
		},
	}
	doc := captureDocument(full, "en")
	if doc.ID != wire.KBDocID("captures-cap_doc_1") || doc.Title != "Title Here" || doc.Body != "note body\n\nhttps://example.com/x\n\nSpace: home" {
		t.Fatalf("full doc = %+v", doc)
	}
	if !doc.Sensitive || doc.Category != "health" || !doc.At.Equal(created) || doc.ExpectedRevision == nil || *doc.ExpectedRevision != 0 {
		t.Fatalf("full doc metadata = %+v", doc)
	}

	placeholder := full
	placeholder.SpaceHint = "{space}"
	if doc := captureDocument(placeholder, "en"); doc.Body != "note body\n\nhttps://example.com/x\n\nSpace: {space}" {
		t.Fatalf("placeholder was rescanned: %q", doc.Body)
	}
	zh := captureDocument(placeholder, "zh-Hans")
	if zh.Body != "note body\n\nhttps://example.com/x\n\n\u7a7a\u95f4\uff1a{space}" {
		t.Fatalf("zh doc body = %q", zh.Body)
	}

	for _, tc := range []struct {
		name      string
		capture   Capture
		locale    string
		wantTitle string
		wantBody  string
		wantCat   string
		sensitive bool
	}{
		{
			name:      "empty content falls back to localized title",
			capture:   Capture{ID: "cap_empty", CreatedAt: created},
			locale:    "en",
			wantTitle: "Quick capture",
			wantBody:  "Quick capture",
			sensitive: true,
		},
		{
			name:      "empty locale uses default language",
			capture:   Capture{ID: "cap_empty", CreatedAt: created},
			locale:    "",
			wantTitle: "\u901f\u8bb0",
			wantBody:  "\u901f\u8bb0",
			sensitive: true,
		},
		{
			name: "control-only title and text",
			capture: Capture{
				ID: "cap_ctrl", Text: "\x01\x02", CreatedAt: created,
				Classification: Classification{Tagged: true, Title: "\x00"},
			},
			locale:    "ja",
			wantTitle: "\u30af\u30a4\u30c3\u30af\u30e1\u30e2",
			wantBody:  "\x01\x02",
		},
		{
			name: "single invalid slug stays sensitive without category",
			capture: Capture{
				ID: "cap_bad_cat", Text: "private", CreatedAt: created,
				Classification: Classification{Tagged: true, Title: "Private", Categories: []Category{{Name: "Personal Finance"}}},
			},
			locale:    "en",
			wantTitle: "Private",
			wantBody:  "private",
			sensitive: true,
		},
		{
			name: "several categories stay sensitive without category",
			capture: Capture{
				ID: "cap_two_cat", Text: "private", CreatedAt: created,
				Classification: Classification{Tagged: true, Title: "Private", Categories: []Category{{Name: "health"}, {Name: "finance"}}},
			},
			locale:    "en",
			wantTitle: "Private",
			wantBody:  "private",
			sensitive: true,
		},
		{
			name: "removed category is not sensitive",
			capture: Capture{
				ID: "cap_removed", Text: "plain", CreatedAt: created,
				Classification: Classification{Tagged: true, Title: "Plain", Categories: []Category{{Name: "health", RemovedByUser: true}}},
			},
			locale:    "en",
			wantTitle: "Plain",
			wantBody:  "plain",
		},
		{
			name: "url only uses url as title and body",
			capture: Capture{
				ID: "cap_url", URL: "https://example.com/a", CreatedAt: created,
				Classification: Classification{Tagged: true},
			},
			locale:    "en",
			wantTitle: "https://example.com/a",
			wantBody:  "https://example.com/a",
		},
		{
			name: "space only body",
			capture: Capture{
				ID: "cap_space", SpaceHint: "home", CreatedAt: created,
				Classification: Classification{Tagged: true},
			},
			locale:    "en",
			wantTitle: "Quick capture",
			wantBody:  "Space: home",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := captureDocument(tc.capture, tc.locale)
			if doc.Title != tc.wantTitle || doc.Body != tc.wantBody || doc.Category != tc.wantCat || doc.Sensitive != tc.sensitive {
				t.Fatalf("doc = %+v; want title=%q body=%q category=%q sensitive=%v", doc, tc.wantTitle, tc.wantBody, tc.wantCat, tc.sensitive)
			}
			raw, _ := json.Marshal(doc)
			if err := wire.ValidateJSON("KBPutDocParams", raw); err != nil {
				t.Fatalf("invalid KBPutDocParams: %v\n%s", err, raw)
			}
		})
	}
	if doc := captureDocument(Capture{ID: "cap_long_title", CreatedAt: created, Classification: Classification{Tagged: true, Title: strings.Repeat("\u9577", 100)}}, "en"); len([]rune(doc.Title)) > briefTitleMost {
		t.Fatalf("long title runes = %d, want at most %d (ellipsis counts)", len([]rune(doc.Title)), briefTitleMost)
	}

	t.Run("file errors and idempotency", func(t *testing.T) {
		ctx := t.Context()
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		kb := newMemoryKB()
		filer := &kbFiler{kb: kb, locale: "en"}
		if _, err := filer.File(canceled, full); !errors.Is(err, context.Canceled) || kb.count() != 0 {
			t.Fatalf("canceled File err=%v calls=%d", err, kb.count())
		}

		kb = newMemoryKB()
		filer = &kbFiler{kb: kb, locale: "en"}
		docID := wire.KBDocID("captures-cap_doc_1")
		kb.docs[docID] = doc
		kb.revisions[docID] = 1
		ref, err := filer.File(ctx, full)
		if err != nil || ref != "docs/"+string(docID) || kb.docs[docID].Body != doc.Body {
			t.Fatalf("conflict File ref=%q err=%v doc=%+v", ref, err, kb.docs[docID])
		}

		for _, tc := range []struct {
			name string
			err  error
			want bool
		}{
			{"closed", fmt.Errorf("wrapped: %w", ext.ErrClosed), true},
			{"assistant offline", &ext.Error{Code: wire.KBErrorCodeAssistantOffline}, true},
			{"kb unavailable", &ext.Error{Code: wire.KBErrorCodeKbUnavailable}, true},
			{"read only", &ext.Error{Code: "kb_read_only"}, true},
			{"disabled", &ext.Error{Code: "kb_disabled"}, true},
			{"permission with scope", &ext.Error{Code: wire.ErrorCodePermissionDenied, Data: json.RawMessage(`{"scope":"kb.write"}`)}, true},
			{"permission without scope", &ext.Error{Code: wire.ErrorCodePermissionDenied}, false},
			{"permission bad data", &ext.Error{Code: wire.ErrorCodePermissionDenied, Data: json.RawMessage(`{`)}, false},
			{"invalid params", &ext.Error{Code: wire.KBErrorCodeInvalidParams}, false},
			{"plain", errors.New("disk full"), false},
			{"nil", nil, false},
		} {
			if got := filerUnavailable(tc.err); got != tc.want {
				t.Fatalf("filerUnavailable(%s) = %v, want %v", tc.name, got, tc.want)
			}
			kb := newMemoryKB()
			kb.err = tc.err
			_, err := (&kbFiler{kb: kb, locale: "en"}).File(ctx, full)
			if tc.err == nil {
				if err != nil {
					t.Fatalf("%s: unexpected err %v", tc.name, err)
				}
				continue
			}
			if errors.Is(err, errFilerUnavailable) != tc.want {
				t.Fatalf("%s: File err = %v, unavailable=%v", tc.name, err, errors.Is(err, errFilerUnavailable))
			}
		}
	})

	t.Run("service filing boundaries", func(t *testing.T) {
		ctx := t.Context()
		base := time.Date(2026, 12, 28, 17, 30, 0, 0, time.UTC)
		hub := newStatefulRecordHub()
		store := newStatefulStore(t, hub)
		scope := testRecordScope()
		var filerCalls int
		filer := filerFunc(func(callCtx context.Context, c Capture) (string, error) {
			filerCalls++
			if c.Text == "unavailable" {
				return "", errFilerUnavailable
			}
			if c.Text == "fails" {
				return "", errors.New("write refused")
			}
			return "docs/captures-" + string(c.ID), nil
		})
		service := newStatefulService(t, store, WithFiler(filer))
		if filed, err := service.FilePending(ctx, 0); err != nil || filed != 0 || filerCalls != 0 {
			t.Fatalf("limit 0 filed=%d err=%v calls=%d", filed, err, filerCalls)
		}
		if filed, err := service.FilePending(ctx, -1); err != nil || filed != 0 || filerCalls != 0 {
			t.Fatalf("limit -1 filed=%d err=%v calls=%d", filed, err, filerCalls)
		}

		addSorted := func(id, text string, created time.Time) CaptureID {
			capture := testRecordCapture(id, "op-"+id, created)
			capture.Text = text
			if _, _, err := store.Insert(ctx, scope, capture); err != nil {
				t.Fatal(err)
			}
			if _, err := store.SaveClassification(ctx, scope, CaptureID(id), Classification{Tagged: true, Title: text}, false, created); err != nil {
				t.Fatal(err)
			}
			return CaptureID(id)
		}

		first := addSorted("cap_first", "fails", base)
		second := addSorted("cap_second", "ok two", base.Add(time.Minute))
		third := addSorted("cap_third", "ok three", base.Add(2*time.Minute))
		filerCalls = 0
		filed, err := service.FilePending(ctx, sortBatchMost)
		if err != nil || filed != 2 || filerCalls != 3 {
			t.Fatalf("ordered filing filed=%d err=%v calls=%d", filed, err, filerCalls)
		}
		row, _, _ := store.GetByOperation(ctx, scope, OperationID("op-"+string(first)))
		if row.Status != StatusSorted || row.FileAttempts != 1 {
			t.Fatalf("failed first row = %+v", row)
		}
		for _, id := range []CaptureID{second, third} {
			row, _, _ := store.GetByOperation(ctx, scope, OperationID("op-"+string(id)))
			if row.Status != StatusFiled || row.FiledTo == nil || row.FiledTo.Ref != "docs/captures-"+string(id) {
				t.Fatalf("filed row %s = %+v", id, row)
			}
		}

		unavailHub := newStatefulRecordHub()
		unavailStore := newStatefulStore(t, unavailHub)
		for i := range 3 {
			id := fmt.Sprintf("cap_unavail_%d", i)
			capture := testRecordCapture(id, "op-"+id, base.Add(time.Duration(i)*time.Minute))
			capture.Text = "unavailable"
			if _, _, err := unavailStore.Insert(ctx, scope, capture); err != nil {
				t.Fatal(err)
			}
			if _, err := unavailStore.SaveClassification(ctx, scope, CaptureID(id), Classification{Tagged: true, Title: "u"}, false, base); err != nil {
				t.Fatal(err)
			}
		}
		unavailCalls := 0
		unavailService := newStatefulService(t, unavailStore, WithFiler(filerFunc(func(context.Context, Capture) (string, error) {
			unavailCalls++
			return "", errFilerUnavailable
		})))
		if filed, err := unavailService.FilePending(ctx, sortBatchMost); err != nil || filed != 0 || unavailCalls != 1 {
			t.Fatalf("unavailable batch filed=%d err=%v calls=%d", filed, err, unavailCalls)
		}
		for i := range 3 {
			row, _, _ := unavailStore.GetByOperation(ctx, scope, OperationID("op-cap_unavail_"+fmt.Sprint(i)))
			if row.Status != StatusSorted || row.FileAttempts != 0 {
				t.Fatalf("row %d after unavailable = %+v", i, row)
			}
		}

		// A context cancelled while the filer runs stops before settling, so no attempt is recorded and the next
		// round can file the capture normally.
		cancelHub := newStatefulRecordHub()
		cancelStore := newStatefulStore(t, cancelHub)
		capture := testRecordCapture("cap_cancel", "op-cap_cancel", base)
		capture.Text = "cancel-after"
		if _, _, err := cancelStore.Insert(ctx, scope, capture); err != nil {
			t.Fatal(err)
		}
		if _, err := cancelStore.SaveClassification(ctx, scope, "cap_cancel", Classification{Tagged: true, Title: "cancel"}, false, base); err != nil {
			t.Fatal(err)
		}
		cancelCtx, cancelFunc := context.WithCancel(ctx)
		var cancelOnce sync.Once
		filerSvc := newStatefulService(t, cancelStore, WithFiler(filerFunc(func(callCtx context.Context, c Capture) (string, error) {
			cancelOnce.Do(cancelFunc)
			return "docs/captures-" + string(c.ID), nil
		})))
		if filed, err := filerSvc.FilePending(cancelCtx, sortBatchMost); filed != 0 || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled filing filed=%d err=%v", filed, err)
		}
		row, _, _ = cancelStore.GetByOperation(ctx, scope, "op-cap_cancel")
		if row.Status != StatusSorted || row.FileAttempts != 0 {
			t.Fatalf("row after canceled filing = %+v", row)
		}
		if filed, err := filerSvc.FilePending(ctx, sortBatchMost); err != nil || filed != 1 {
			t.Fatalf("retry filing filed=%d err=%v", filed, err)
		}
	})
}

func TestNoticeLocaleAndRoutineFactsBoundaries(t *testing.T) {
	for _, tc := range []struct {
		locale string
		want   string
	}{
		{"", "zh-Hans"},
		{"*", "zh-Hans"},
		{"zh", "zh-Hans"},
		{"zh-Hans", "zh-Hans"},
		{"zh-Hans-CN", "zh-Hans"},
		{"zh_TW", "zh-Hans"},
		{"ZH-hans;q=0.9,en;q=0.8", "zh-Hans"},
		{"ja", "ja"},
		{"ja-JP", "ja"},
		{"JA_jp", "ja"},
		{"en", "en"},
		{"en-US", "en"},
		{"fr", "en"},
		{"de-DE,en;q=0.5", "en"},
	} {
		if got := languageFor(tc.locale); got != tc.want {
			t.Fatalf("languageFor(%q) = %q, want %q", tc.locale, got, tc.want)
		}
	}
	if got := wordsFor("en").format("doc_space", "{space}", "{space}"); got != "Space: {space}" {
		t.Fatalf("format rescanned placeholder: %q", got)
	}
	if got := wordsFor("en").count("brief_count", 3); got != "Private captures: 3" {
		t.Fatalf("count = %q", got)
	}

	sensitiveTitle := "secret diagnosis title"
	sensitiveTrack := "secret-track"
	for _, tc := range []struct {
		name    string
		capture Capture
		locale  string
		want    string
	}{
		{"filed safe", Capture{Status: StatusFiled, Classification: Classification{Tagged: true, Title: "Title"}}, "en", "Saved to your knowledge base: Title"},
		{"filed safe zh", Capture{Status: StatusFiled, Classification: Classification{Tagged: true, Title: "Title"}}, "zh-Hans", "\u5df2\u5b58\u5230\u77e5\u8bc6\u5e93\uff1aTitle"},
		{"filed safe ja", Capture{Status: StatusFiled, Classification: Classification{Tagged: true, Title: "Title"}}, "ja", "\u30ca\u30ec\u30c3\u30b8\u30d9\u30fc\u30b9\u306b\u4fdd\u5b58\u3057\u307e\u3057\u305f\uff1aTitle"},
		{"filed private", Capture{Status: StatusFiled, Text: "secret body", Classification: Classification{Tagged: true, Title: sensitiveTitle, Categories: []Category{{Name: "health"}}}}, "en", "Private captures saved to your knowledge base: 1"},
		{"filed categorized", Capture{Status: StatusFiled, Text: "secret body", Classification: Classification{Tagged: true, Title: sensitiveTitle, Categories: []Category{{Name: "health"}}}}, "en", "Private captures saved to your knowledge base: 1"},
		{"sorted private", Capture{Status: StatusSorted, Text: "secret body", Classification: Classification{Tagged: true, Title: sensitiveTitle, Categories: []Category{{Name: "health"}}}}, "en", "Private captures: 1"},
		{"untagged", Capture{Status: StatusNew, Text: "secret body", Classification: Classification{Title: sensitiveTitle}}, "ja", "1 \u4ef6\u306e\u30e1\u30e2"},
		{"sorted safe title", Capture{Status: StatusSorted, Classification: Classification{Tagged: true, Title: "Buy milk"}}, "en", "Buy milk"},
		{"sorted safe track", Capture{Status: StatusSorted, Classification: Classification{Tagged: true, Title: "Buy milk", Track: "Home"}}, "en", "Buy milk \u00b7 Home"},
	} {
		title, body := noticeText(tc.capture, tc.locale)
		if body != tc.want || title != wordsFor(tc.locale).text("title") {
			t.Fatalf("%s: notice = %q / %q, want %q", tc.name, title, body, tc.want)
		}
		for _, secret := range []string{"secret body", sensitiveTitle, sensitiveTrack} {
			if strings.Contains(body, secret) || strings.Contains(title, secret) {
				t.Fatalf("%s leaked %q: %q / %q", tc.name, secret, title, body)
			}
		}
	}
	sensitiveCapture := Capture{
		Status: StatusFiled, Text: "secret body", URL: "https://example.com/secret",
		Classification: Classification{
			Tagged: true, Title: sensitiveTitle, Track: sensitiveTrack,
			Categories: []Category{{Name: "health"}},
		},
	}
	for _, locale := range []string{"en", "zh-Hans", "ja", "zh-CN", "fr", ""} {
		if _, body := noticeText(sensitiveCapture, locale); strings.Contains(body, "secret") {
			t.Fatalf("%s leaked sensitive capture into notice: %q", locale, body)
		}
	}

	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"closed wrapped", fmt.Errorf("x: %w", ext.ErrClosed), true},
		{"permission denied", &ext.Error{Code: wire.ErrorCodePermissionDenied}, true},
		{"other rpc", &ext.Error{Code: "invalid"}, false},
		{"http forbidden", &ext.HubHTTPError{StatusCode: http.StatusForbidden}, true},
		{"http unavailable", &ext.HubHTTPError{StatusCode: http.StatusServiceUnavailable}, true},
		{"http unauthorized", &ext.HubHTTPError{StatusCode: http.StatusUnauthorized}, false},
		{"http not found", &ext.HubHTTPError{StatusCode: http.StatusNotFound}, false},
		{"http server error", &ext.HubHTTPError{StatusCode: http.StatusInternalServerError}, false},
		{"plain", errors.New("offline"), false},
		{"nil", nil, false},
	} {
		if got := noticeUnavailable(tc.err); got != tc.want {
			t.Fatalf("noticeUnavailable(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	candidates := func(raw string) error {
		return &ext.Error{Code: wire.ModelErrorCodeModelCandidatesFailed, Data: json.RawMessage(raw)}
	}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"closed", ext.ErrClosed, true},
		{"wrapped closed", fmt.Errorf("wrap: %w", ext.ErrClosed), true},
		{"paused", &ext.Error{Code: wire.ModelErrorCodeModelPaused}, true},
		{"unavailable", &ext.Error{Code: wire.ModelErrorCodeModelUnavailable}, true},
		{"assistant offline", &ext.Error{Code: wire.ModelErrorCodeAssistantOffline}, true},
		{"permission", &ext.Error{Code: wire.ErrorCodePermissionDenied}, true},
		{"failed", &ext.Error{Code: wire.ModelErrorCodeModelFailed}, false},
		{"timeout", &ext.Error{Code: wire.ModelErrorCodeTimeout}, false},
		{"refused", &ext.Error{Code: wire.ModelErrorCodeModelRefused}, false},
		{"candidates all unavailable", candidates(`{"attempts":[{"code":"model_paused"},{"code":"assistant_offline"}]}`), true},
		{"candidates mixed", candidates(`{"attempts":[{"code":"model_paused"},{"code":"model_failed"}]}`), false},
		{"candidates empty", candidates(`{"attempts":[]}`), false},
		{"candidates bad json", candidates(`{`), false},
		{"plain", errors.New("boom"), false},
		{"nil", nil, false},
	} {
		if got := modelUnavailable(tc.err); got != tc.want {
			t.Fatalf("modelUnavailable(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	t.Run("routine facts window and timezone boundaries", func(t *testing.T) {
		ctx := t.Context()
		scope := testRecordScope()
		now := time.Date(2026, 12, 28, 18, 0, 0, 0, time.UTC)
		since := now.Add(-briefWindow)
		hub := newStatefulRecordHub()
		hub.pageSize = 2
		store := newStatefulStore(t, hub)

		addFiled := func(id, title string, categories []Category, filedAt time.Time) {
			capture := testRecordCapture(id, "op-"+id, filedAt.Add(-time.Hour))
			capture.Text = "body " + id
			if _, _, err := store.Insert(ctx, scope, capture); err != nil {
				t.Fatal(err)
			}
			if _, err := store.SaveClassification(ctx, scope, CaptureID(id), Classification{
				Tagged: true, Title: title, Categories: categories,
			}, false, filedAt.Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
			if err := store.SettleFiling(ctx, scope, CaptureID(id), &FiledTo{Ref: "docs/captures-" + id}, filedAt); err != nil {
				t.Fatal(err)
			}
		}
		addFiled("cap_since_exact", "Exact Boundary", nil, since)
		addFiled("cap_since_before", "Before Window", nil, since.Add(-time.Nanosecond))
		addFiled("cap_inside", "Inside Window", nil, now.Add(-time.Hour))
		addFiled("cap_private", "Secret Title", []Category{{Name: "health"}}, now.Add(-30*time.Minute))
		old := testRecordCapture("cap_zero_since", "op-cap_zero_since", now.Add(-48*time.Hour))
		old.Text = "old body"
		if _, _, err := store.Insert(ctx, scope, old); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SaveClassification(ctx, scope, "cap_zero_since", Classification{Tagged: true, Title: "Very Old"}, false, now.Add(-48*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := store.SettleFiling(ctx, scope, "cap_zero_since", &FiledTo{Ref: "docs/captures-cap_zero_since"}, now.Add(-47*time.Hour)); err != nil {
			t.Fatal(err)
		}

		serviceUTC := newStatefulService(t, store, WithClock(func() time.Time { return now }))
		facts, err := serviceUTC.RoutineFacts(ctx, wire.RoutineFactsParams{Contribution: routineFactsID, Language: "en"})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(facts)
		if err := wire.ValidateResult("routine_facts.collect", raw); err != nil {
			t.Fatalf("invalid routine facts: %v\n%s", err, raw)
		}
		if len(facts.Facts) != 1 || facts.Facts[0] != wordsFor("en").count("brief_count", 1) {
			t.Fatalf("facts = %+v", facts)
		}
		if len(facts.Sections) != 1 {
			t.Fatalf("sections = %+v", facts.Sections)
		}
		body := facts.Sections[0].Body
		for _, want := range []string{"Inside Window", "Exact Boundary"} {
			if !strings.Contains(body, want) {
				t.Fatalf("section body missing %q:\n%s", want, body)
			}
		}
		for _, unwanted := range []string{"Before Window", "Very Old", "Secret Title", "cap_since", "body cap"} {
			if strings.Contains(body, unwanted) || strings.Contains(string(raw), unwanted) {
				t.Fatalf("routine facts leaked %q:\n%s", unwanted, raw)
			}
		}

		// The window is an absolute instant, so the service clock's timezone does not move the boundary.
		plus8 := time.FixedZone("UTC+8", 8*60*60)
		minus7 := time.FixedZone("UTC-7", -7*60*60)
		servicePlus := newStatefulService(t, store, WithClock(func() time.Time { return now.In(plus8) }))
		serviceMinus := newStatefulService(t, store, WithClock(func() time.Time { return now.In(minus7) }))
		factsPlus, err := servicePlus.RoutineFacts(ctx, wire.RoutineFactsParams{Language: "zh-CN"})
		if err != nil {
			t.Fatal(err)
		}
		factsMinus, err := serviceMinus.RoutineFacts(ctx, wire.RoutineFactsParams{Language: "zh-Hans"})
		if err != nil {
			t.Fatal(err)
		}
		rawPlus, _ := json.Marshal(factsPlus)
		rawMinus, _ := json.Marshal(factsMinus)
		if string(rawPlus) != string(rawMinus) {
			t.Fatalf("timezone shifted routine facts:\n%s\n%s", rawPlus, rawMinus)
		}

		briefAll, err := serviceUTC.Brief(ctx, time.Time{})
		if err != nil || len(briefAll.Entries) != 4 || briefAll.Sensitive != 1 {
			t.Fatalf("zero-since brief = %+v err=%v", briefAll, err)
		}
		briefFuture, err := serviceUTC.Brief(ctx, now.Add(time.Hour))
		if err != nil || len(briefFuture.Entries) != 0 || briefFuture.Sensitive != 0 {
			t.Fatalf("future brief = %+v err=%v", briefFuture, err)
		}

		emptyService := newStatefulService(t, newStatefulStore(t, newStatefulRecordHub()), WithClock(func() time.Time { return now }))
		empty, err := emptyService.RoutineFacts(ctx, wire.RoutineFactsParams{Language: "en"})
		if err != nil || len(empty.Facts) != 0 || len(empty.Sections) != 0 {
			t.Fatalf("empty routine facts = %+v err=%v", empty, err)
		}
		var nilService *Service
		if none, err := nilService.RoutineFacts(ctx, wire.RoutineFactsParams{Language: "en"}); err != nil || len(none.Facts) != 0 || len(none.Sections) != 0 {
			t.Fatalf("nil service routine facts = %+v err=%v", none, err)
		}
	})
}

func TestViewDraftStateAndEntryKeyBoundaries(t *testing.T) {
	longID := CaptureID("cap_" + strings.Repeat("x", 160))
	used := map[string]struct{}{}
	first := entryRowKey(longID, used)
	second := entryRowKey(longID, used)
	empty := entryRowKey("", used)
	if first == second || first == empty || second == empty {
		t.Fatalf("duplicate entry keys: %q %q %q", first, second, empty)
	}
	for _, key := range []string{first, second, empty} {
		if len(key) == 0 || len([]rune(key)) > 128 {
			t.Fatalf("entry key length = %d (%q)", len([]rune(key)), key)
		}
	}
	// An identifier that would itself produce the hashed key of a long identifier still receives a unique suffix.
	hashed := strings.TrimPrefix(first, "capture-entry-")
	colliding := entryRowKey(CaptureID(hashed), used)
	if colliding == first {
		t.Fatalf("colliding identifier reused key %q", colliding)
	}
	boundary := CaptureID(strings.Repeat("b", 128-len("capture-entry-")))
	boundaryKey := entryRowKey(boundary, used)
	if boundaryKey != "capture-entry-"+string(boundary) {
		t.Fatalf("boundary key = %q", boundaryKey)
	}
	tooLong := CaptureID(strings.Repeat("b", 129-len("capture-entry-")))
	if key := entryRowKey(tooLong, used); key == "capture-entry-"+string(tooLong) || len([]rune(key)) > 128 {
		t.Fatalf("over-boundary key = %q", key)
	}

	words := wordsFor("en")
	section := activeSection(words, ActiveList{
		Waiting: 4, New: 1, Sorted: 2, Failed: 1, Safe: 4,
		Entries: []ActiveEntry{
			{ID: "cap_1", Title: "One", Track: "work", Status: StatusNew},
			{ID: "cap_2", Title: "Two", Track: "", Status: StatusSorted},
			{ID: "cap_3", Title: "Three", Track: "home", Status: StatusFailed},
			{ID: "cap_4", Title: "Four", Track: "", Status: Status("unknown")},
			{ID: "cap_5", Title: "Five", Track: "work", Status: StatusSorted},
			{ID: "cap_6", Title: "Six", Track: "work", Status: StatusSorted},
		},
		More: true,
	})
	view := &wire.View{Title: "Quick capture", NoCache: true, Sections: []wire.Section{section}}
	assertValidView(t, view)
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow && strings.HasSuffix(item.Subtitle, " \u00b7 ") {
			t.Fatalf("dangling subtitle separator: %q", item.Subtitle)
		}
	}
	if section.Footer != "More safe entries not shown: 1 Counts cover the newest 200 active entries." {
		t.Fatalf("footer = %q", section.Footer)
	}
	unknown := activeSection(words, ActiveList{Waiting: 1, Safe: 1, Entries: []ActiveEntry{{ID: "cap_u", Title: "U", Track: "work", Status: Status("unknown")}}})
	for _, item := range unknown.Items {
		if item.Type == wire.ComponentRow && item.Title == "U" && item.Subtitle != "work" {
			t.Fatalf("unknown status subtitle = %q", item.Subtitle)
		}
	}

	if lines := BriefLines(Brief{}, "en"); len(lines) != 0 {
		t.Fatalf("empty brief lines = %q", lines)
	}
	lines := BriefLines(Brief{
		Waiting: 2, Sensitive: 1, More: 3,
		Entries: []BriefEntry{{Title: "A", Track: "work"}, {Title: "B"}},
	}, "en")
	wantLines := []string{
		"Captures waiting to be sorted: 2",
		"A \u00b7 work",
		"B",
		"Additional filed captures: 3",
		"Private captures: 1",
	}
	if strings.Join(lines, "\n") != strings.Join(wantLines, "\n") {
		t.Fatalf("brief lines = %q\nwant %q", lines, wantLines)
	}

	t.Run("state parsing", func(t *testing.T) {
		p := newPage(nil)
		for _, raw := range []string{"", "not-json", "null", "[]", `{}`, `{"operation":"short"}`, `{"operation":"bad/op/id"}`} {
			state, had, err := p.state(raw)
			if err != nil {
				t.Fatalf("state(%q) err = %v", raw, err)
			}
			if had || !clientOperationIDPattern.MatchString(state.Operation) {
				t.Fatalf("state(%q) = %+v had=%v, want freshly minted", raw, state, had)
			}
		}
		state, had, err := p.state(`{"operation":"ui_preserved_operation_0001"}`)
		if err != nil || !had || state.Operation != "ui_preserved_operation_0001" {
			t.Fatalf("preserved state = %+v had=%v err=%v", state, had, err)
		}
	})

	t.Run("draft and action boundaries", func(t *testing.T) {
		store := newFixtureStore()
		service := newTestService(t, store)
		program := programWithService(service)
		initial := renderPage(t, program, InboxPage, "en", "")
		note2000 := strings.Repeat("a", fieldValueMost)
		linkPrefix := "https://example.com/"
		link2000 := linkPrefix + strings.Repeat("b", fieldValueMost-len(linkPrefix))
		for _, tc := range []struct {
			name        string
			note        string
			link        string
			wantNote    bool
			wantLink    bool
			wantWarning bool
		}{
			{"exact limits kept", note2000, link2000, true, true, false},
			{"over limit omitted", note2000 + "a", link2000 + "b", false, false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				failing := newFixtureStore()
				failing.insertErr = errFixtureUnavailable
				svc := newTestService(t, failing)
				prog := programWithService(svc)
				start := renderPage(t, prog, InboxPage, "en", "")
				result, err := prog.UI[InboxPage].Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: InboxPage, Action: actionSave, Locale: "en", State: start.State, UIVersion: 3,
					Values: map[string]string{"note": tc.note, "link": tc.link},
				}})
				if err != nil {
					t.Fatal(err)
				}
				if result.View == nil || result.View.State != start.State {
					t.Fatalf("failed save view/state = %+v", result.View)
				}
				assertValidView(t, result.View)
				gotNote, _ := fieldValue(result.View, "note")
				gotLink, _ := fieldValue(result.View, "link")
				if tc.wantNote && gotNote != note2000 {
					t.Fatalf("note value = %d runes, want kept", len([]rune(gotNote)))
				}
				if tc.wantLink && gotLink != link2000 {
					t.Fatalf("link value = %d runes, want kept", len([]rune(gotLink)))
				}
				if !tc.wantNote && (gotNote != "" || gotLink != "") {
					t.Fatalf("oversized drafts kept: note=%d link=%d", len([]rune(gotNote)), len([]rune(gotLink)))
				}
				raw, _ := json.Marshal(result.View)
				if tc.wantWarning != strings.Contains(string(raw), wordsFor("en").text("draft_too_large")) {
					t.Fatalf("draft_too_large warning presence mismatch: %s", raw)
				}
			})
		}

		unknown, err := program.UI[InboxPage].Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: InboxPage, Action: "other", Locale: "en", State: initial.State,
			Values: map[string]string{"note": "draft stays", "link": ""},
		}})
		if err != nil || unknown.View == nil || unknown.Toast != "" {
			t.Fatalf("unknown action result = %+v err=%v", unknown, err)
		}
		if got, _ := fieldValue(unknown.View, "note"); got != "draft stays" {
			t.Fatalf("unknown action dropped draft: %q", got)
		}
		if unknown.View.State != initial.State {
			t.Fatalf("unknown action changed state: %q", unknown.View.State)
		}
		if store.count(testScope) != 0 {
			t.Fatal("unknown action stored a capture")
		}

		linkOnly, err := program.UI[InboxPage].Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: InboxPage, Action: actionSave, Locale: "en", State: initial.State,
			Values: map[string]string{"note": "   ", "link": " https://example.com/x "},
		}})
		if err != nil || linkOnly.View == nil || linkOnly.Toast != wordsFor("en").text("saved") {
			t.Fatalf("link-only save = %+v err=%v", linkOnly, err)
		}
		rows, err := store.List(t.Context(), testScope, Filter{Limit: 10})
		if err != nil || len(rows) != 1 || rows[0].Kind != KindURL || rows[0].Text != "" || rows[0].URL != "https://example.com/x" {
			t.Fatalf("link-only rows = %+v err=%v", rows, err)
		}

		nextState := linkOnly.View.State
		both, err := program.UI[InboxPage].Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: InboxPage, Action: actionSave, Locale: "en", State: nextState,
			Values: map[string]string{"note": " note text ", "link": "https://example.com/y"},
		}})
		if err != nil || both.Toast != wordsFor("en").text("saved") {
			t.Fatalf("note+link save = %+v err=%v", both, err)
		}
		rows, _ = store.List(t.Context(), testScope, Filter{Limit: 10})
		if len(rows) != 2 || rows[0].Kind != KindText || rows[0].Text != "note text" || rows[0].URL != "https://example.com/y" {
			t.Fatalf("note+link rows = %+v", rows)
		}

		invalid, err := program.UI[InboxPage].Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: InboxPage, Action: actionSave, Locale: "en", State: both.View.State,
			Values: map[string]string{"note": "", "link": "ftp://example.com/x"},
		}})
		if err != nil || invalid.View == nil || invalid.View.State != both.View.State || invalid.Toast != "" {
			t.Fatalf("invalid link result = %+v err=%v", invalid, err)
		}
		raw, _ := json.Marshal(invalid.View)
		if !strings.Contains(string(raw), wordsFor("en").text("invalid")) {
			t.Fatalf("invalid message missing: %s", raw)
		}
		if store.count(testScope) != 2 {
			t.Fatalf("invalid link stored a row: %d", store.count(testScope))
		}

		oversized := strings.Repeat("z", textMost+1)
		tooBig, err := program.UI[InboxPage].Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: InboxPage, Action: actionSave, Locale: "en", State: initial.State, UIVersion: 3,
			Values: map[string]string{"note": oversized},
		}})
		if err != nil || tooBig.View == nil || tooBig.Toast != "" {
			t.Fatalf("oversized save = %+v err=%v", tooBig, err)
		}
		raw, _ = json.Marshal(tooBig.View)
		if strings.Contains(string(raw), oversized[:100]) || !strings.Contains(string(raw), wordsFor("en").text("draft_too_large")) ||
			!strings.Contains(string(raw), wordsFor("en").text("invalid")) {
			t.Fatalf("oversized view leaked or missed warning: %s", raw)
		}

		partial, err := program.UI[InboxPage].Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: InboxPage, Action: actionSave, Locale: "en", State: both.View.State, UIVersion: 5,
			Values: map[string]string{"note": oversized},
		}})
		if err != nil || partial.View != nil || len(partial.Items) != 1 || partial.Items[0].Key != "capture-problem" {
			t.Fatalf("partial error result = %+v err=%v", partial, err)
		}
		raw, _ = json.Marshal(partial)
		if strings.Contains(string(raw), oversized[:100]) {
			t.Fatalf("partial error echoed draft: %s", raw)
		}
		if err := wire.ValidateJSON("ActionResult", raw); err != nil {
			t.Fatalf("invalid partial ActionResult: %v\n%s", err, raw)
		}

		cardEmpty := renderPage(t, programWithService(newTestService(t, newFixtureStore())), ActiveCard, "en", "")
		raw, _ = json.Marshal(cardEmpty)
		if !strings.Contains(string(raw), wordsFor("en").text("card_empty")) {
			t.Fatalf("empty card = %s", raw)
		}
		card := renderPage(t, program, ActiveCard, "en", "")
		raw, _ = json.Marshal(card)
		if !strings.Contains(string(raw), wordsFor("en").count("card_private", 2)) {
			t.Fatalf("card with private rows = %s", raw)
		}

		unavailable := Program()
		unavailView := renderPage(t, unavailable, InboxPage, "en", "")
		raw, _ = json.Marshal(unavailView)
		if !strings.Contains(string(raw), wordsFor("en").text("unavailable")) || unavailView.State == "" {
			t.Fatalf("unavailable view = %s", raw)
		}
	})
}

func TestServiceStageCancellationBoundaries(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	base := time.Date(2026, 12, 28, 19, 0, 0, 0, time.UTC)

	newStoreWithCapture := func(t *testing.T, id, op, text string) (*statefulRecordHub, *hubRecordStore, Capture) {
		t.Helper()
		hub := newStatefulRecordHub()
		store := newStatefulStore(t, hub)
		capture := testRecordCapture(id, op, base)
		capture.Text = text
		if _, _, err := store.Insert(ctx, scope, capture); err != nil {
			t.Fatal(err)
		}
		return hub, store, capture
	}

	t.Run("classify pending cancellation", func(t *testing.T) {
		hub, store, capture := newStoreWithCapture(t, "cap_classify_cancel", "op-classify-cancel", "note")
		var cancelFunc context.CancelFunc
		cancelCtx, cancel := context.WithCancel(ctx)
		cancelFunc = cancel
		service := newStatefulService(t, store, WithClassifier(classifierFunc(func(context.Context, Capture) (Classification, error) {
			cancelFunc()
			return Classification{Tagged: true, Title: "Late"}, nil
		})))
		batch, err := service.ClassifyPending(cancelCtx, sortBatchMost)
		if !errors.Is(err, context.Canceled) || batch.Classified != 0 {
			t.Fatalf("canceled classification batch=%+v err=%v", batch, err)
		}
		row, _, _ := store.GetByOperation(ctx, scope, capture.ClientOperationID)
		if row.Status != StatusNew || row.Classification.Tagged {
			t.Fatalf("row saved after cancellation: %+v", row)
		}
		if hub.count(recordCollectionPending) != 1 {
			t.Fatalf("pending index changed: %d", hub.count(recordCollectionPending))
		}

		// Cancellation while handling an error also stops without recording a failed attempt.
		hub2, store2, capture2 := newStoreWithCapture(t, "cap_classify_err_cancel", "op-classify-errcancel", "note")
		cancelCtx2, cancel2 := context.WithCancel(ctx)
		service2 := newStatefulService(t, store2, WithClassifier(classifierFunc(func(context.Context, Capture) (Classification, error) {
			cancel2()
			return Classification{}, errors.New("failed while canceling")
		})))
		if batch, err := service2.ClassifyPending(cancelCtx2, sortBatchMost); !errors.Is(err, context.Canceled) || batch.Failed != 0 {
			t.Fatalf("error-cancel batch=%+v err=%v", batch, err)
		}
		row2, _, _ := store2.GetByOperation(ctx, scope, capture2.ClientOperationID)
		if row2.Status != StatusNew || row2.Attempts != 0 {
			t.Fatalf("row after error cancellation = %+v", row2)
		}
		_ = hub2

		// Unavailable classifier stops the batch after one call without counting an attempt.
		hub3 := newStatefulRecordHub()
		store3 := newStatefulStore(t, hub3)
		for i := range 2 {
			c := testRecordCapture(fmt.Sprintf("cap_unavail_%d", i), fmt.Sprintf("op-unavail-%06d", i), base)
			if _, _, err := store3.Insert(ctx, scope, c); err != nil {
				t.Fatal(err)
			}
		}
		calls := 0
		service3 := newStatefulService(t, store3, WithClassifier(classifierFunc(func(context.Context, Capture) (Classification, error) {
			calls++
			return Classification{}, errClassifierUnavailable
		})))
		batch, err = service3.ClassifyPending(ctx, sortBatchMost)
		if err != nil || batch.Taken != 2 || batch.Classified != 0 || batch.Failed != 0 || calls != 1 {
			t.Fatalf("unavailable batch=%+v err=%v calls=%d", batch, err, calls)
		}

		// The batch size is capped at sortBatchMost even when the caller asks for more.
		hub4 := newStatefulRecordHub()
		store4 := newStatefulStore(t, hub4)
		for i := range sortBatchMost + 2 {
			c := testRecordCapture(fmt.Sprintf("cap_cap_%d", i), fmt.Sprintf("op-batchcap-%04d", i), base.Add(time.Duration(i)*time.Second))
			if _, _, err := store4.Insert(ctx, scope, c); err != nil {
				t.Fatal(err)
			}
		}
		calls = 0
		service4 := newStatefulService(t, store4, WithClassifier(classifierFunc(func(context.Context, Capture) (Classification, error) {
			calls++
			return Classification{Tagged: true, Title: "Batch"}, nil
		})))
		batch, err = service4.ClassifyPending(ctx, 100)
		if err != nil || batch.Taken != sortBatchMost || batch.Classified != sortBatchMost || calls != sortBatchMost {
			t.Fatalf("batch cap = %+v err=%v calls=%d", batch, err, calls)
		}
	})

	t.Run("file pending cancellation and unavailable", func(t *testing.T) {
		_, store, capture := newStoreWithCapture(t, "cap_file_cancel", "op-file-cancel-0001", "note")
		if _, err := store.SaveClassification(ctx, scope, capture.ID, Classification{Tagged: true, Title: "Sorted"}, false, base); err != nil {
			t.Fatal(err)
		}
		cancelCtx, cancel := context.WithCancel(ctx)
		service := newStatefulService(t, store, WithFiler(filerFunc(func(callCtx context.Context, c Capture) (string, error) {
			cancel()
			return "docs/captures-" + string(c.ID), nil
		})))
		if filed, err := service.FilePending(cancelCtx, sortBatchMost); filed != 0 || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled filing filed=%d err=%v", filed, err)
		}
		row, _, _ := store.GetByOperation(ctx, scope, capture.ClientOperationID)
		if row.Status != StatusSorted || row.FileAttempts != 0 {
			t.Fatalf("row after canceled filing = %+v", row)
		}
		if filed, err := service.FilePending(ctx, sortBatchMost); err != nil || filed != 1 {
			t.Fatalf("retry filing filed=%d err=%v", filed, err)
		}
	})

	t.Run("deliver notices cancellation and unavailable", func(t *testing.T) {
		_, store, capture := newStoreWithCapture(t, "cap_notice_cancel", "op-notice-cancel-01", "note")
		if _, err := store.SaveClassification(ctx, scope, capture.ID, Classification{Tagged: true, Title: "Sorted"}, true, base); err != nil {
			t.Fatal(err)
		}
		cancelCtx, cancel := context.WithCancel(ctx)
		service := newStatefulService(t, store, WithNotifier(notifierFunc(func(context.Context, Capture) error {
			cancel()
			return nil
		})))
		if sent, err := service.DeliverNotices(cancelCtx, sortBatchMost); sent != 0 || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled notices sent=%d err=%v", sent, err)
		}
		row, _, _ := store.GetByOperation(ctx, scope, capture.ClientOperationID)
		if row.Notice == nil || row.Notice.Attempts != 0 {
			t.Fatalf("notice changed after cancellation: %+v", row)
		}
		if sent, err := service.DeliverNotices(ctx, sortBatchMost); err != nil || sent != 1 {
			t.Fatalf("retry notices sent=%d err=%v", sent, err)
		}
		row, _, _ = store.GetByOperation(ctx, scope, capture.ClientOperationID)
		if row.Notice != nil {
			t.Fatalf("notice still present after delivery: %+v", row)
		}

		hub := newStatefulRecordHub()
		store2 := newStatefulStore(t, hub)
		for i := range 2 {
			c := testRecordCapture(fmt.Sprintf("cap_notice_unavail_%d", i), fmt.Sprintf("op-notice-unavail-%d", i), base)
			if _, _, err := store2.Insert(ctx, scope, c); err != nil {
				t.Fatal(err)
			}
			if _, err := store2.SaveClassification(ctx, scope, c.ID, Classification{Tagged: true, Title: "N"}, true, base); err != nil {
				t.Fatal(err)
			}
		}
		calls := 0
		service2 := newStatefulService(t, store2, WithNotifier(notifierFunc(func(context.Context, Capture) error {
			calls++
			return errNoticeUnavailable
		})))
		if sent, err := service2.DeliverNotices(ctx, sortBatchMost); err != nil || sent != 0 || calls != 1 {
			t.Fatalf("unavailable notices sent=%d err=%v calls=%d", sent, err, calls)
		}
		for i := range 2 {
			row, _, _ := store2.GetByOperation(ctx, scope, OperationID(fmt.Sprintf("op-notice-unavail-%d", i)))
			if row.Notice == nil || row.Notice.Attempts != 0 {
				t.Fatalf("row %d notice after unavailable = %+v", i, row)
			}
		}
	})
}
