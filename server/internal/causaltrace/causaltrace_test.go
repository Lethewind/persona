package causaltrace_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/errreport"
)

func TestTraceparentAndLineageValidation(t *testing.T) {
	ctx, slot := causaltrace.BeginRequest(context.Background())
	tp := causaltrace.TraceparentOf(ctx)
	snap := slot.Snapshot()
	gotTID, gotSID, flags, ok := causaltrace.ParseTraceparent(tp)
	if !ok || gotTID != snap.TraceID() || gotSID != snap.SpanID() || flags != 1 {
		t.Fatalf("ParseTraceparent(%q) = (%q,%q,%d,%v)", tp, gotTID, gotSID, flags, ok)
	}
	for _, bad := range []string{
		"", "00-00000000000000000000000000000000-00f067aa0ba902b7-01",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01",
		"01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01",
	} {
		if _, _, _, ok := causaltrace.ParseTraceparent(bad); ok {
			t.Errorf("ParseTraceparent(%q) = ok, want false", bad)
		}
	}
	for _, good := range []string{"lin_1234abcd", "wf:2026-12-19.step_1", strings.Repeat("a", 64)} {
		if !causaltrace.ValidLineageID(good) {
			t.Errorf("ValidLineageID(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", strings.Repeat("a", 65), "bad space", "bad\nline", `bad"quote`, "bad/slash"} {
		if causaltrace.ValidLineageID(bad) {
			t.Errorf("ValidLineageID(%q) = true, want false", bad)
		}
	}
}

func TestNilContextGuardsNeverPanic(t *testing.T) {
	ring := causaltrace.NewRing(8)
	var nilCtx context.Context
	ctx1 := causaltrace.WithContext(nilCtx, causaltrace.TraceContext{})
	if ctx1 == nil {
		t.Fatal("WithContext(nil) returned nil")
	}
	ctx2, slot := causaltrace.BeginRequest(nilCtx)
	if ctx2 == nil || slot == nil || !causaltrace.ValidTraceID(slot.Snapshot().TraceID()) {
		t.Fatalf("BeginRequest(nil) failed: ctx=%v slot=%v", ctx2, slot)
	}
	ctx3, end1 := causaltrace.StartSpan(nilCtx, ring, causaltrace.ProcessHub, "h", "http", "op1", "", "")
	end1(nil, "")
	ctx4, end2 := causaltrace.StartLinkedSpan(nilCtx, ring, causaltrace.ProcessHub, "h", "bus", "op2", nil, "")
	end2(nil, "")
	if causaltrace.TraceIDOf(ctx3) == "" || causaltrace.TraceIDOf(ctx4) == "" {
		t.Fatal("StartSpan/StartLinkedSpan with nil ctx produced empty trace_id")
	}
}

func TestRingBoundedEvictionAndQuery(t *testing.T) {
	ring := causaltrace.NewRing(4)
	t0 := time.Now().UTC().Add(-10 * time.Second)
	traceA := "4bf92f3577b34da6a3ce929d0e0e4736"
	traceB := "5bf92f3577b34da6a3ce929d0e0e4737"
	for i := range 6 {
		tid := traceA
		lin := "lin_a"
		if i%2 == 1 {
			tid = traceB
			lin = "lin_b"
		}
		sid := fmt.Sprintf("000000000000000%d", i+1)
		ring.Record(causaltrace.NewSpan(tid, sid, "", lin, nil, causaltrace.ProcessHub, "hub-1", "http", fmt.Sprintf("op-%d", i), t0.Add(time.Duration(i)*time.Millisecond), int64(i), causaltrace.StatusOK, "", nil))
	}
	capN, count, evicted := ring.Stats()
	if capN != 4 || count != 4 || evicted != 2 {
		t.Fatalf("Stats() = (%d, %d, %d), want (4, 4, 2)", capN, count, evicted)
	}
	// Oldest 2 (op-0, op-1) evicted; remaining are op-2, op-3, op-4, op-5.
	gotA, trunc := ring.Query(traceA, 10)
	if trunc || len(gotA) != 2 || gotA[0].Method() != "op-2" || gotA[1].Method() != "op-4" {
		t.Fatalf("Query(traceA) = %d trunc=%v, want op-2 & op-4", len(gotA), trunc)
	}
	gotLin, trunc := ring.Query("lin_b", 1)
	if !trunc || len(gotLin) != 1 || gotLin[0].Method() != "op-3" {
		t.Fatalf("Query(lin_b, limit=1) = %d trunc=%v", len(gotLin), trunc)
	}
	// Query("", limit) must report truncated=true when ring holds more than limit spans.
	gotEmpty, truncEmpty := ring.Query("", 2)
	if !truncEmpty || len(gotEmpty) != 2 || gotEmpty[0].Method() != "op-5" || gotEmpty[1].Method() != "op-4" {
		t.Fatalf("Query(\"\", 2) = len=%d trunc=%v first=%q, want 2 true op-5", len(gotEmpty), truncEmpty, gotEmpty[0].Method())
	}
	gotEmptyAll, truncAll := ring.Query("", 4)
	if truncAll || len(gotEmptyAll) != 4 {
		t.Fatalf("Query(\"\", 4) = len=%d trunc=%v, want 4 false", len(gotEmptyAll), truncAll)
	}
	recent := ring.Recent(2)
	if len(recent) != 2 || recent[0].Method() != "op-5" || recent[1].Method() != "op-4" {
		t.Fatalf("Recent(2) = %+v, want op-5 then op-4", recent)
	}
}

func TestStartSpanAndLinkedSpanCorrelation(t *testing.T) {
	ring := causaltrace.NewRing(16)
	ctx, endRoot := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessHub, "hub-1", "http", "POST /api/v1/send", "", "")
	rootTP := causaltrace.TraceparentOf(ctx)
	rootTID, rootSID, _, ok := causaltrace.ParseTraceparent(rootTP)
	lineage := causaltrace.LineageOf(ctx)
	if !ok || !causaltrace.ValidLineageID(lineage) {
		t.Fatalf("invalid auto-generated root context: tp=%q lin=%q", rootTP, lineage)
	}

	childCtx, endChild := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessManager, "mgr-1", "bus", "devices.call", rootTP, lineage)
	endChild(nil, "")
	endRoot(nil, "")
	// Idempotent end should not record twice.
	endRoot(errors.New("duplicate"), "dup")

	// Long-lived async hop: fresh trace_id + span_id, same lineage_id, span link back to root.
	link, ok := causaltrace.LinkFromTraceparent(rootTP)
	if !ok {
		t.Fatalf("LinkFromTraceparent(%q) failed", rootTP)
	}
	asyncCtx, endAsync := causaltrace.StartLinkedSpan(context.Background(), ring, causaltrace.ProcessHub, "hub-1", "broadcast", "ws.broadcast", []causaltrace.Link{link}, lineage)
	if causaltrace.TraceIDOf(asyncCtx) == rootTID {
		t.Fatalf("StartLinkedSpan reused trace_id %q; want fresh trace_id", rootTID)
	}
	if causaltrace.LineageOf(asyncCtx) != lineage {
		t.Fatalf("StartLinkedSpan lineage = %q, want %q", causaltrace.LineageOf(asyncCtx), lineage)
	}
	if causaltrace.TraceIDOf(childCtx) != rootTID {
		t.Fatalf("child trace_id = %q, want %q", causaltrace.TraceIDOf(childCtx), rootTID)
	}
	endAsync(context.DeadlineExceeded, "timeout")

	byTrace, _ := ring.Query(rootTID, 10)
	if len(byTrace) != 2 {
		t.Fatalf("Query by root trace_id returned %d spans, want 2", len(byTrace))
	}
	byLineage, _ := ring.Query(lineage, 10)
	if len(byLineage) != 3 {
		t.Fatalf("Query by lineage_id returned %d spans, want 3 (root + child + linked async)", len(byLineage))
	}
	var linked causaltrace.Span
	for _, s := range byLineage {
		if s.Method() == "ws.broadcast" {
			linked = s
		}
	}
	if linked.Status() != causaltrace.StatusTimeout || len(linked.Links()) != 1 || linked.Links()[0].TraceID() != rootTID || linked.Links()[0].SpanID() != rootSID {
		t.Fatalf("linked span mismatch: status=%s links=%+v", linked.Status(), linked.Links())
	}
}

func TestRingConcurrentRaceSafety(t *testing.T) {
	ring := causaltrace.NewRing(64)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 200 {
				_, end := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessNode, "n1", "rpc", fmt.Sprintf("m-%d-%d", id, i), "", "lin_race")
				end(nil, "")
				if i%20 == 0 {
					_, _ = ring.Query("lin_race", 32)
					_ = ring.Recent(16)
				}
			}
		}(g)
	}
	wg.Wait()
	capN, count, evicted := ring.Stats()
	if capN != 64 || count != 64 || evicted != 8*200-64 {
		t.Fatalf("concurrent Stats() = (%d, %d, %d)", capN, count, evicted)
	}
}

func TestSlogRedactionGroupsValueScrubbingAndErrreport(t *testing.T) {
	var buf bytes.Buffer
	logger := causaltrace.NewLogger(&buf, "bus")

	const (
		traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		spanID  = "00f067aa0ba902b7"
		linID   = "lin_4bf92f3577b34da6"
		jwtTok  = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcDEF123456"
	)

	longVal := strings.Repeat("x", 400)
	logger.Info("reconnect scheduled\nwith Bearer inlineBearerSecret999",
		slog.String("X-Api-Key", "hyp-api-key-val"),
		slog.String("private-key", "hyp-priv-key-val"),
		slog.String("Access-Token", "hyp-access-tok"),
		slog.String("passphrase", "my-pass-phrase"),
		slog.String("session_key", "sess-key-val"),
		slog.String("prompt", "tell me my bank password"),
		slog.Group("auth_secret", slog.String("time", "nested-secret-time"), slog.String("msg", "nested-secret-msg")),
		slog.Group("nested", slog.String("api-key", "nested-api-key-val"), slog.String("note", "jwt="+jwtTok+" prefix=pext_extSecret12345")),
		slog.Any("reason", errors.New("failed with Authorization: Bearer errBearer12345 sk-liveSecret98765 jb_busTok12345 jd_devTok12345 ghp_gitTok12345 AKIA1234567890ABCDEF token=inlineTokVal "+longVal)),
		slog.String("trace_id", traceID),
		slog.String("span_id", spanID),
		slog.String("lineage_id", linID),
	)
	infoLine := strings.TrimSpace(buf.String())
	if strings.Contains(infoLine, "\n") {
		t.Fatalf("slog output spanned multiple lines: %q", infoLine)
	}
	for _, secret := range []string{
		"inlineBearerSecret999", "hyp-api-key-val", "hyp-priv-key-val", "hyp-access-tok",
		"my-pass-phrase", "sess-key-val", "bank password", "nested-secret-time", "nested-secret-msg",
		"nested-api-key-val", jwtTok, "pext_extSecret12345", "errBearer12345", "sk-liveSecret98765",
		"jb_busTok12345", "jd_devTok12345", "ghp_gitTok12345", "AKIA1234567890ABCDEF", "inlineTokVal",
	} {
		if strings.Contains(infoLine, secret) {
			t.Fatalf("slog output leaked sensitive value %q:\n%s", secret, infoLine)
		}
	}
	for _, preserved := range []string{traceID, spanID, linID} {
		if !strings.Contains(infoLine, preserved) {
			t.Fatalf("slog output corrupted trace identifier %q:\n%s", preserved, infoLine)
		}
	}
	if strings.Contains(infoLine, strings.Repeat("x", 260)) {
		t.Fatalf("long attribute was not clamped to <= 256 bytes: %s", infoLine)
	}
	if errreport.IsErrorLine(infoLine) {
		t.Errorf("errreport.IsErrorLine misclassified slog INFO line: %s", infoLine)
	}

	// Verify WithGroup sensitive ancestor redaction + NewTag hyphenated redaction & value scrubbing.
	buf.Reset()
	logger.WithGroup("user_credentials").Info("checked", slog.String("raw", "must-not-leak"))
	if strings.Contains(buf.String(), "must-not-leak") {
		t.Fatalf("WithGroup sensitive ancestor leaked value: %s", buf.String())
	}
	if _, ok := causaltrace.NewTag("X-Api-Key", "abc"); ok {
		t.Fatal("NewTag accepted hyphenated sensitive key X-Api-Key")
	}
	if tg, ok := causaltrace.NewTag("detail", "Bearer secretTagVal999"); !ok || strings.Contains(tg.Value(), "secretTagVal999") {
		t.Fatalf("NewTag leaked Bearer value: ok=%v val=%q", ok, tg.Value())
	}

	// Verify LogfAdapter with timestamp + component prefix AND ERROR classification.
	var lines []string
	adapted := causaltrace.NewLogfAdapter(func(format string, args ...any) {
		lines = append(lines, "2026/12/19 22:40:00 "+fmt.Sprintf(format, args...))
	}, "devices")
	adapted.Info("reconnected with transient error", slog.String("reason", "network error 100% ok"))
	adapted.Error("fatal handshake failed", slog.String("secret", "top-secret"))
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	if errreport.IsErrorLine(lines[0]) {
		t.Errorf("adapted INFO line misclassified as error: %s", lines[0])
	}
	if !strings.Contains(lines[0], "100% ok") {
		t.Errorf("percent sign corrupted in adapted log line: %s", lines[0])
	}
	if !errreport.IsErrorLine(lines[1]) {
		t.Errorf("adapted ERROR line not classified as error: %s", lines[1])
	}
	if strings.Contains(lines[1], "top-secret") {
		t.Errorf("adapted logger leaked secret: %s", lines[1])
	}
}

func TestSlogRedactionQueryColonAndJSONInlineSecrets(t *testing.T) {
	const (
		traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		spanID  = "00f067aa0ba902b7"
		linID   = "lin_4bf92f3577b34da6"
	)

	cases := []struct {
		name      string
		msg       string
		leaked    []string
		preserved []string
	}{
		{
			name:      "query string parameters",
			msg:       "GET https://hub.example/ws?foo=bar&token=qsSecretTok123&api_key=qsApiKey456&x=sk-queryPrefixed98765&trace_id=" + traceID,
			leaked:    []string{"qsSecretTok123", "qsApiKey456", "sk-queryPrefixed98765"},
			preserved: []string{"https://hub.example/ws?foo=bar", traceID},
		},
		{
			name:      "colon inline without space including base64 padding",
			msg:       "token:colonSecret123 password:colonPass456 token:YWJjZA== Authorization:Bearer colonBearer789 info:sk-colonPrefixed12345 wf:2026-12-19.step_1",
			leaked:    []string{"colonSecret123", "colonPass456", "YWJjZA", "colonBearer789", "sk-colonPrefixed12345"},
			preserved: []string{"wf:2026-12-19.step_1"},
		},
		{
			name:      "json double-quoted key-value pairs",
			msg:       `{"token":"jsonSecret123","password": "jsonPass456","authorization":"Bearer jsonBearer789","trace_id":"` + traceID + `","span_id":"` + spanID + `"}`,
			leaked:    []string{"jsonSecret123", "jsonPass456", "jsonBearer789"},
			preserved: []string{traceID, spanID},
		},
		{
			name:      "single-quoted key-value pairs",
			msg:       `{'api_key':'singleQuoteSecret123','lineage_id':'` + linID + `'}`,
			leaked:    []string{"singleQuoteSecret123"},
			preserved: []string{linID},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := causaltrace.NewLogger(&buf, "http")
			logger.Warn("request failed", slog.String("detail", tc.msg))
			out := buf.String()
			for _, secret := range tc.leaked {
				if strings.Contains(out, secret) {
					t.Errorf("slog output leaked %q:\n%s", secret, out)
				}
			}
			for _, keep := range tc.preserved {
				if !strings.Contains(out, keep) {
					t.Errorf("slog output corrupted %q:\n%s", keep, out)
				}
			}
		})
	}

	if tg, ok := causaltrace.NewTag("detail", `{"token":"tagJsonSecret999"}`); !ok || strings.Contains(tg.Value(), "tagJsonSecret999") {
		t.Fatalf("NewTag leaked JSON inline secret: ok=%v val=%q", ok, tg.Value())
	}
}

func TestRequestSlotTrustPolicy(t *testing.T) {
	ctx, slot := causaltrace.BeginRequest(context.Background())
	snap := slot.Snapshot()
	autoTID := snap.TraceID()
	autoLin := snap.LineageID()
	if snap.ClientObserved() || !causaltrace.ValidTraceID(autoTID) || !causaltrace.ValidLineageID(autoLin) {
		t.Fatalf("bad initial slot: tid=%q lin=%q obs=%v", autoTID, autoLin, snap.ClientObserved())
	}
	if causaltrace.TraceIDOf(ctx) != autoTID {
		t.Fatalf("TraceIDOf(ctx) = %q, want %q", causaltrace.TraceIDOf(ctx), autoTID)
	}

	const trustedTP = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	gotTID := slot.AdoptTrusted(trustedTP, "lin_custom_wf", "GET /api/v1/sessions")
	snap = slot.Snapshot()
	if gotTID != "4bf92f3577b34da6a3ce929d0e0e4736" || !snap.ClientObserved() || snap.TraceID() != gotTID || snap.ParentSpanID() != "00f067aa0ba902b7" || snap.LineageID() != "lin_custom_wf" || snap.Route() != "GET /api/v1/sessions" {
		t.Fatalf("AdoptTrusted failed: snap=%+v", snap)
	}
	if causaltrace.TraceIDOf(ctx) != gotTID {
		t.Fatalf("FromContext did not observe adopted trace ID")
	}
}

func TestBusCountersBoundedSaturatedAndConcurrent(t *testing.T) {
	c := causaltrace.NewBusCounters(4)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := range 50 {
				c.Record(idx%2 == 0, "method", fmt.Sprintf("m.%d\nline", idx), 100+j)
			}
		}(i)
	}
	wg.Wait()
	snap := c.Snapshot()
	if snap.TotalFrames() != 400 {
		t.Fatalf("TotalFrames = %d, want 400", snap.TotalFrames())
	}
	if snap.Overflowed() == 0 {
		t.Fatalf("expected overflowed > 0 when >4 unique buckets recorded")
	}
	if len(snap.Buckets()) > 6 {
		t.Fatalf("too many buckets: %d", len(snap.Buckets()))
	}
	for _, b := range snap.Buckets() {
		if strings.ContainsAny(b.Name(), "\r\n") {
			t.Fatalf("unsanitized bucket name: %q", b.Name())
		}
	}
}
