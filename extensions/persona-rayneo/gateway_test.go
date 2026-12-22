package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-rayneo/transport"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type gatewayHub struct {
	*testHub
	bad bool
}

func (h *gatewayHub) KBPutDoc(ctx context.Context, d wire.KBPutDocParams) (wire.KBPutDocResult, error) {
	if _, ok := ctx.Deadline(); !ok || !d.Sensitive || !strings.HasPrefix(string(d.ID), "rayneo-gateway-") || d.Category != "rayneo" || d.Summary != "" || wire.Validate("KBPutDocParams", d) != nil {
		h.t.Fatal("unsafe document")
	}
	h.putCalls++
	h.docs[d.ID] = d
	return wire.KBPutDocResult{ID: d.ID, Sensitive: !h.bad, Revision: int64(h.putCalls)}, nil
}
func gateSetup(t *testing.T) (*importer, *gatewayHub, int64) {
	t.Helper()
	s, h := fixture(t)
	k := &gatewayHub{testHub: h}
	s.dir = t.TempDir()
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	s.cfg = config{Gateway: true, GatewayPeriodic: true, GatewaySince: start.Format(time.RFC3339), Review: true, Summarize: true}
	s.host = k
	s.models, s.rayneoActive, s.timelineActive = true, true, true
	s.portal.kb, s.portal.scheduled, s.portal.since = true, true, start.UnixMilli()
	return s, k, s.portal.since
}
func syntheticItem(rec, clip, body string, ms int64) json.RawMessage {
	return encode(map[string]any{"type": "lifelog", "record_id": rec, "clip_id": clip, "content": body, "start_ms": ms, "end_ms": ms + 1})
}
func syntheticPage(next string, xs ...json.RawMessage) transport.Page {
	if xs == nil {
		xs = []json.RawMessage{}
	}
	p := transport.Page{Window: encode(map[string]int64{"start_ms": time.Now().Add(-7 * 24 * time.Hour).UnixMilli(), "end_ms": time.Now().UnixMilli()}), Items: xs}
	if next != "" {
		p.NextCursor = &next
	}
	return p
}
func installPages(t *testing.T, s *importer, ps ...transport.Page) *int {
	t.Helper()
	calls := 0
	s.portal.client = func(ctx context.Context, n int, cursor *string) (transport.Page, *ext.Error) {
		if _, ok := ctx.Deadline(); !ok || calls >= len(ps) || n != 50 {
			t.Fatal("unexpected list")
		}
		if (calls == 0 && cursor != nil) || (calls > 0 && (cursor == nil || ps[calls-1].NextCursor == nil || *cursor != *ps[calls-1].NextCursor)) {
			t.Fatal("invalid cursor")
		}
		calls++
		return ps[calls-1], nil
	}
	return &calls
}
func gateRun(t *testing.T, s *importer) gatewayStatus {
	t.Helper()
	if _, e := s.gatewayScheduled(t.Context(), nil, wire.ScheduleRunParams{}); e != nil {
		t.Fatal(e)
	}
	st, ok := s.loadHealth()
	if !ok || st.Last.IsZero() || st.Failures != 0 || st.Blocked {
		t.Fatal("bad health")
	}
	return st
}
func TestGatewaySetupAndOptIn(t *testing.T) {
	var m wire.Manifest
	if json.Unmarshal(program().Manifest, &m) != nil || len(m.Secrets) != 1 || m.Secrets[0].Name != "gateway_token" || m.Secrets[0].Required || len(m.Secrets[0].Hint) > 0 || strings.Join(m.ActivationEvents, ",") != "on_startup,on_call" || strings.Join(m.OffByDefault, ",") != "schedules/gateway" {
		t.Fatal("secret settings")
	}
	for _, at := range []string{"", "2026-12-01", "2026-12-01T10:00:00", "2026-12-01T10:00:00-00:00", "2026-12-01T10:00:00.0001Z", "2026-12-01T10:00:00.001+08:00"} {
		var s importer
		good := strings.HasSuffix(at, "+08:00")
		cfg := config{Gateway: true, GatewayPeriodic: true, GatewaySince: at}
		in := &ext.Init{InitializeParams: wire.InitializeParams{Config: encode(cfg), Extension: &wire.ExtensionInfo{DataDir: t.TempDir()}, Granted: wire.Permissions{Network: []string{gatewayHost}, Hub: []string{"kb.write"}}, Secrets: map[string]string{"gateway_token": "synthetic-placeholder"}, Active: map[string][]string{"ui": {"rayneo", "journal"}, "schedules": {"sync"}}}}
		if _, e := s.initialize(t.Context(), in, nil); e != nil {
			t.Fatal(e)
		}
		_, s.host = fixture(t)
		if s.portal.client == nil || (s.gatewayReady(false) == "") != good || s.portal.scheduled {
			t.Fatal("bad init")
		}
		s.portal.client = func(context.Context, int, *string) (transport.Page, *ext.Error) {
			t.Fatal("implicit network")
			return transport.Page{}, nil
		}
		v, e := s.render(t.Context(), nil)
		if e != nil || wire.CheckView(v) != nil || strings.Contains(string(encode(v)), "synthetic-placeholder") {
			t.Fatal("unsafe settings UI")
		}
		for _, opt := range [][3]bool{{true, true, false}, {true, false, true}, {false, true, true}} {
			s.cfg.Gateway, s.cfg.GatewayPeriodic, s.portal.scheduled = opt[0], opt[1], opt[2]
			if _, e := s.gatewayScheduled(t.Context(), nil, wire.ScheduleRunParams{}); e != nil {
				t.Fatal(e)
			}
		}
		for _, r := range []wire.UIParams{{Contribution: "journal", Placement: "nav_page"}, {Contribution: "rayneo", Placement: "extension_page", Values: map[string]string{"extra": "unexpected"}}} {
			r.Action = "gateway_check"
			if _, e := s.action(t.Context(), &ext.UIRequest{UIParams: r}); e == nil {
				t.Fatal("untrusted action")
			}
		}
		in.Granted.Network = nil
		s.setupGateway(in)
		if s.portal.client != nil || s.gatewayReady(true) == "" {
			t.Fatal("access without network grant")
		}
		in.Granted.Network = []string{gatewayHost}
		in.Secrets = nil
		s.setupGateway(in)
		if s.portal.client != nil {
			t.Fatal("access without secret")
		}
	}
}
func TestGatewayReplayAndLateEdits(t *testing.T) {
	s, h, at := gateSetup(t)
	a := syntheticItem("recA", "same", "first", at)
	earlier := syntheticItem("recA", "old", "before-boundary", at-1)
	later := syntheticItem("recA", "b", "second", at+500)
	b := syntheticItem("recB", "same", "different", at)
	calls := installPages(t, s, syntheticPage("a", earlier, a, a), syntheticPage("b"), syntheticPage("", a, later, b))
	st := gateRun(t, s)
	if *calls != 3 || st.Records != 2 || st.Clips != 3 || len(h.docs) != 2 || h.putCalls != 3 || st.Partial {
		t.Fatal("wrong distinct counts")
	}
	for _, d := range h.docs {
		if strings.Contains(d.Body, "before-boundary") || strings.Contains(d.Body, "recA") {
			t.Fatal("out of scope")
		}
	}
	installPages(t, s, syntheticPage("a", a, later), syntheticPage("", a, b))
	if gateRun(t, s).Records != 0 || h.putCalls != 3 {
		t.Fatal("replay wrote")
	}
	fixed := syntheticItem("recA", "same", "corrected", at+10)
	late := syntheticItem("recA", "late", "late", at+22)
	installPages(t, s, syntheticPage("", fixed, late))
	if st = gateRun(t, s); st.Records != 1 || st.Clips != 2 {
		t.Fatal("missing correction")
	}
	other, _, _ := gateSetup(t)
	other.dir, other.host, other.portal.since = s.dir, h, at
	installPages(t, other, syntheticPage("", a, b, later, late))
	if gateRun(t, other).Records != 0 || h.putCalls != 4 {
		t.Fatal("stale replay after restart")
	}
	body := h.docs[wire.KBDocID("rayneo-gateway-"+hashID("rayneo/lifelog/v1/recA"))].Body
	if strings.Contains(body, "first") || strings.Count(body, "corrected") != 1 || !strings.Contains(body, "late") || !strings.Contains(body, "second") {
		t.Fatal("lost update")
	}
	if len(h.trace) > 0 || h.ackCalls != 0 || h.pullCalls != 0 {
		t.Fatal("device side effect")
	}
}
func TestGatewayPendingReceiptAndTimeZones(t *testing.T) {
	s, h, at := gateSetup(t)
	p := syntheticPage("", syntheticItem("rec", "x", "one", at))
	installPages(t, s, p)
	h.bad = true
	if _, e := s.gatewayRun(t.Context(), nil, false, true); e == nil || e.Code != "gateway_kb" {
		t.Fatal("bad receipt accepted")
	}
	z := zoneOf("Asia/Singapore")
	day, _ := time.ParseInLocation(time.DateOnly, localDay(at, z), z)
	if gs, e := s.readerDay(day); e != nil || len(gs) > 0 {
		t.Fatal("uncommitted data visible")
	}
	s2, _, _ := gateSetup(t)
	s2.dir, s2.host, s2.portal.since = s.dir, h, at
	h.bad = false
	if writePrivate(s2.statusPath(), gatewayStatus{}) != nil {
		t.Fatal("reset mock clock")
	}
	installPages(t, s2, syntheticPage("", syntheticItem("rec", "y", "two", at+1)))
	gateRun(t, s2)
	gs, e := s2.readerDay(day)
	if e != nil || len(gs) != 1 || len(gs[0].Lines) != 2 || len(h.docs) != 1 {
		t.Fatal("lost pending write")
	}
	entries, _ := os.ReadDir(s2.gatewayBase())
	if len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".json") {
		t.Fatal("bad commit")
	}
	info, _ := entries[0].Info()
	if info.Mode().Perm() != 0600 {
		t.Fatal("permissions")
	}
	if s2.expireGateway(time.Now().Add(31*24*time.Hour)) != nil {
		t.Fatal("expiry")
	}
	if gs, e = s2.readerDay(day); e != nil || len(gs) != 0 || len(h.docs) != 1 {
		t.Fatal("expiry side effects")
	}
}

func TestGatewayLocalRecordFourMiBLimitAndConsumers(t *testing.T) {
	s, h, at := gateSetup(t)
	rec := "rec-large-local"
	id := hashID("rayneo/lifelog/v1/" + rec)
	r := gatewayRecord{Clips: map[string]gatewayClip{}}
	for i := 0; i < 3000; i++ {
		k := hashID(id + "/seed/" + fmt.Sprint(i))
		r.Clips[k] = gatewayClip{Row: line{Key: k, Session: id, At: at, End: at + 1, Text: "合成短句", Speaker: "unknown"}}
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	doc := gatewayDoc(id, r)
	if len(raw) <= 512<<10 || len(raw) > gatewayRecordLimit || len(doc.Body) > gatewayBodyLimit {
		t.Fatalf("fixture sizes raw=%d body=%d", len(raw), len(doc.Body))
	}
	path := filepath.Join(s.gatewayBase(), id+".json")
	if err := writePrivate(path, r); err != nil {
		t.Fatal(err)
	}
	var unrelated gatewayRecord
	if readPrivate(path, &unrelated) {
		t.Fatal("unrelated readPrivate accepted a gateway record over 512 KiB")
	}
	if _, ok, err := loadGatewayRecord(path, id); err != nil || !ok {
		t.Fatal("gateway record over 512 KiB unreadable")
	}
	fresh := syntheticItem(rec, "new", "明天需要提交测试报告", at+1)
	installPages(t, s, syntheticPage("", fresh))
	st := gateRun(t, s)
	if st.Records != 1 || st.Clips != 1 || st.Oversized != 0 || st.Quarantined != 0 || st.Failures != 0 {
		t.Fatalf("large record merge status: %+v", st)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() <= 512<<10 || info.Size() > gatewayRecordLimit {
		t.Fatalf("stored size %v err=%v", info, err)
	}
	body := h.docs[wire.KBDocID("rayneo-gateway-"+id)].Body
	if len(body) > 512<<10 || !strings.Contains(body, "合成短句") || !strings.Contains(body, "明天需要提交测试报告") || strings.Contains(body, "截断") {
		t.Fatal("KB body cap or completeness failed")
	}
	// Replay/restart and journal day reader read the exact large record.
	s2, _, _ := gateSetup(t)
	s2.dir, s2.host, s2.portal.since = s.dir, h, at
	installPages(t, s2, syntheticPage(""))
	if st2 := gateRun(t, s2); st2.Records != 0 || st2.Oversized != 0 || st2.Failures != 0 {
		t.Fatalf("replay status: %+v", st2)
	}
	z := zoneOf("Asia/Shanghai")
	day, _ := time.ParseInLocation(time.DateOnly, localDay(at, z), z)
	gs, err := s2.readerDay(day)
	if err != nil || len(gs) == 0 {
		t.Fatalf("journal reader failed: %v", err)
	}
	seeds, foundFresh := 0, false
	for _, seg := range gs {
		for _, l := range seg.Lines {
			if l.Text == "合成短句" {
				seeds++
			}
			if l.Text == "明天需要提交测试报告" {
				foundFresh = true
			}
		}
	}
	if seeds != 3000 || !foundFresh {
		t.Fatalf("journal read incomplete seeds=%d fresh=%v", seeds, foundFresh)
	}
}

func TestGatewayIsolatesOversizeRecordAndRetriesPending(t *testing.T) {
	s, h, at := gateSetup(t)
	recBig, recSmall := "rec-big-oversize", "rec-small-ok"
	idBig, idSmall := hashID("rayneo/lifelog/v1/"+recBig), hashID("rayneo/lifelog/v1/"+recSmall)
	kBig := hashID(idBig + "/seed")
	committedRec := gatewayRecord{Clips: map[string]gatewayClip{kBig: {Row: line{Key: kBig, Session: idBig, At: at, End: at + 1, Text: "原有智记", Speaker: "unknown"}}}}
	pendingRec := gatewayRecord{Clips: map[string]gatewayClip{kBig: {Row: line{Key: kBig, Session: idBig, At: at, End: at + 1, Text: "待恢复智记", Speaker: "unknown"}}}}
	committedPath := filepath.Join(s.gatewayBase(), idBig+".json")
	pendingPath := filepath.Join(s.gatewayBase(), idBig+".pending")
	if err := writePrivate(committedPath, committedRec); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(pendingPath, pendingRec); err != nil {
		t.Fatal(err)
	}
	beforeCommitted, _ := os.ReadFile(committedPath)
	beforePending, _ := os.ReadFile(pendingPath)
	var items []json.RawMessage
	for i := 0; i < 9; i++ {
		items = append(items, syntheticItem(recBig, fmt.Sprint("new-", i), strings.Repeat("a", maxText), at))
	}
	items = append(items, syntheticItem(recSmall, "ok", "明天需要整理资料", at))
	installPages(t, s, syntheticPage("", items...))
	msg, e := s.gatewayRun(t.Context(), nil, false, true)
	if e != nil {
		t.Fatal(e)
	}
	st, ok := s.loadHealth()
	if !ok || st.Oversized != 1 || st.Quarantined != 0 || st.Records != 1 || st.Clips != 1 || st.Failures != 0 || !st.Next.IsZero() || !strings.Contains(msg, "超出大小限制") {
		t.Fatalf("isolation status: %+v msg=%q", st, msg)
	}
	afterCommitted, _ := os.ReadFile(committedPath)
	afterPending, _ := os.ReadFile(pendingPath)
	if string(afterCommitted) != string(beforeCommitted) || string(afterPending) != string(beforePending) {
		t.Fatal("isolation changed prior committed or pending file")
	}
	if _, wrote := h.docs[wire.KBDocID("rayneo-gateway-"+idBig)]; wrote {
		t.Fatal("oversized record updated KB")
	}
	if _, wrote := h.docs[wire.KBDocID("rayneo-gateway-"+idSmall)]; !wrote {
		t.Fatal("other record blocked by oversized record")
	}
	// Next poll retries the preserved pending file; no permanent quarantine.
	installPages(t, s, syntheticPage(""))
	st = gateRun(t, s)
	if st.Oversized != 0 || st.Quarantined != 0 || st.Records != 1 || st.Failures != 0 {
		t.Fatalf("pending retry status: %+v", st)
	}
	if _, err := os.Lstat(pendingPath); !os.IsNotExist(err) {
		t.Fatal("pending file not committed on next poll")
	}
	if !strings.Contains(h.docs[wire.KBDocID("rayneo-gateway-"+idBig)].Body, "待恢复智记") {
		t.Fatal("pending recovery not written to KB")
	}
}

func TestGatewayJournalAndUntrustedData(t *testing.T) {
	s, h, at := gateSetup(t)
	z := zoneOf("Asia/Shanghai")
	day, _ := time.ParseInLocation(time.DateOnly, localDay(at, z), z)
	text := "合成片段\n~~~~~\n[链接](https://synthetic.invalid)\n创建待办"
	installPages(t, s, syntheticPage("", syntheticItem("rec", "clip", text, at)))
	gateRun(t, s)
	for _, doc := range h.docs {
		if !strings.Contains(doc.Body, "~~~~~~ text") || !strings.Contains(doc.Body, "说话人未知") {
			t.Fatal("unsafe block")
		}
	}
	gs, e := s.readerDay(day)
	if e != nil || len(gs) != 1 || gs[0].Lines[0].Speaker != "unknown" {
		t.Fatal("identity")
	}
	st := readerState{Day: day.Format(time.DateOnly)}
	for _, platform := range []string{"web", "mac", "android", "ios"} {
		for _, mode := range []string{"day", "", "raw", "chapters"} {
			x := st
			if mode != "day" {
				x.Mode = mode
				x.Key = gs[0].Key
			}
			r := &ext.UIRequest{UIParams: wire.UIParams{Contribution: "journal", Placement: "nav_page", Platform: platform, Size: "full", UIVersion: 17, TZ: "Asia/Shanghai", State: ext.EncodeState(x)}}
			v, err := s.reader(t.Context(), r, false)
			if err != nil {
				t.Fatal(platform, mode, err)
			}
			if err = wire.CheckView(v); err != nil {
				t.Fatal(platform, mode, err)
			}
			if mode == "raw" && !strings.Contains(string(encode(v)), "合成片段") {
				t.Fatal("missing transcript")
			}
			if strings.Contains(v.State, "合成") || strings.Contains(string(encode(v)), `"id":"recap"`) || strings.Contains(string(encode(v)), `"id":"edit_scene"`) {
				t.Fatal("unexpected controls")
			}
			if mode == "" {
				for _, a := range []string{"recap", "mark_solo", "edit_scene"} {
					r.Action = a
					if _, e := s.reader(t.Context(), r, true); e == nil {
						t.Fatal("unsafe action")
					}
				}
			}
		}
	}
	if h.putCalls != 1 || len(h.trace) > 0 || strings.Contains(string(encode(s.inbox(time.Now()))), "合成片段") {
		t.Fatal("unwanted automation")
	}
	s.cfg.Gateway = false
	if s.readerArchive() == s.gatewayBase() {
		t.Fatal("disabled")
	}
}
func TestGatewayAuthStopBackoffAndRecovery(t *testing.T) {
	for _, errCode := range []string{"http_401", "http_403", "tool_scope_denied", "tool_token_expired", "tool_unauthorized", "tool_invalid_token"} {
		s, h, at := gateSetup(t)
		hits := 0
		s.portal.client = func(context.Context, int, *string) (transport.Page, *ext.Error) {
			hits++
			return transport.Page{}, gatewayFaultCode(errCode)
		}
		if _, e := s.gatewayRun(t.Context(), nil, false, true); e == nil || e.Code != "gateway_auth" {
			t.Fatal("not halted")
		}
		s.portal.halt = false // simulate process restart
		if _, e := s.gatewayRun(t.Context(), nil, false, false); e == nil || e.Code != "gateway_auth" || hits != 1 {
			t.Fatal("authorization retried")
		}
		s.portal.client = func(_ context.Context, n int, c *string) (transport.Page, *ext.Error) {
			if n != 1 || c != nil {
				t.Fatal("check scope")
			}
			return syntheticPage("", syntheticItem("check", "x", "preview-private", at)), nil
		}
		r := &ext.UIRequest{UIParams: wire.UIParams{Action: "gateway_check", Contribution: "rayneo", Placement: "extension_page"}}
		got, e := s.action(t.Context(), r)
		if e != nil || !strings.Contains(got.Toast, "已验证") || len(h.docs) > 0 {
			t.Fatal("check wrote to KB")
		}
		files, err := os.ReadDir(s.dir)
		if err != nil || len(files) != 1 {
			t.Fatal("stored preview")
		}
		raw, _ := os.ReadFile(s.statusPath())
		if strings.Contains(string(raw), "preview-private") {
			t.Fatal("preview leakage")
		}
		installPages(t, s, syntheticPage(""))
		gateRun(t, s)
	}
	s, _, _ := gateSetup(t)
	hits := 0
	s.portal.client = func(context.Context, int, *string) (transport.Page, *ext.Error) {
		hits++
		return transport.Page{}, gatewayFaultCode("tool_rate_limited")
	}
	for i := 0; i < 8; i++ {
		if _, e := s.gatewayRun(t.Context(), nil, false, true); e == nil || e.Code != "gateway_rate" {
			t.Fatal("rate")
		}
		st, ok := s.loadHealth()
		if !ok || time.Until(st.Next).Round(time.Minute) != time.Duration(min(120, 5<<i))*time.Minute {
			t.Fatal("wrong backoff")
		}
		if _, e := s.gatewayRun(t.Context(), nil, false, true); e == nil || e.Code != "gateway_wait" || hits != i+1 {
			t.Fatal("ignored retry delay")
		}
		st.Next = time.Time{}
		if writePrivate(s.statusPath(), st) != nil {
			t.Fatal("mock clock")
		}
	}
}
func TestGatewayCursorRecoveryAndBounds(t *testing.T) {
	s, _, at := gateSetup(t)
	n := 0
	s.portal.client = func(_ context.Context, _ int, c *string) (transport.Page, *ext.Error) {
		n++
		switch n {
		case 1:
			return syntheticPage("invalid"), nil
		case 2:
			return transport.Page{}, gatewayFaultCode("tool_invalid_cursor")
		case 3:
			if c != nil {
				t.Fatal("expected restart")
			}
			return syntheticPage("", syntheticItem("rec", "x", "late", at)), nil
		default:
			t.Fatal("loop")
			return transport.Page{}, nil
		}
	}
	if gateRun(t, s).Records != 1 || n != 3 {
		t.Fatal("no recovery")
	}
	installPages(t, s, syntheticPage("a"), syntheticPage("a"))
	if _, e := s.gatewayRun(t.Context(), nil, false, true); e == nil || e.Code != "gateway_cursor" {
		t.Fatal("cursor loop")
	}
	s, _, at = gateSetup(t)
	i := 0
	s.portal.client = func(_ context.Context, _ int, c *string) (transport.Page, *ext.Error) {
		i++
		if i == gatewayPages+1 && c != nil {
			t.Fatal("no head refresh")
		}
		if i == gatewayPages+2 {
			if c == nil || *c != "page-12" {
				t.Fatal("lost continuation")
			}
			return syntheticPage("", syntheticItem("r", "x", "late", at)), nil
		}
		return syntheticPage(fmt.Sprintf("page-%d", i)), nil
	}
	if !gateRun(t, s).Partial || i != gatewayPages {
		t.Fatal("unbounded")
	}
	raw, _ := os.ReadFile(s.statusPath())
	if strings.Contains(string(raw), "page-") {
		t.Fatal("persisted cursor")
	}
	st := gateRun(t, s)
	if st.Partial || st.Clips != 1 {
		t.Fatal("no resume")
	}
}
func TestGatewayRejectsCorruptAndOversize(t *testing.T) {
	s, h, at := gateSetup(t)
	for _, p := range []transport.Page{{}, syntheticPage("", syntheticItem("r", "", "x", at)), syntheticPage("", syntheticItem("r", "x", "\u202E", at)), syntheticPage("", json.RawMessage(`{"type":"task"}`)), syntheticPage("", syntheticItem("r", "x", strings.Repeat("x", maxText+1), at))} {
		if _, e := decodeGateway(p, at); e == nil {
			t.Fatal("invalid page")
		}
	}
	xs := []json.RawMessage{}
	for i := 0; i < 9; i++ {
		xs = append(xs, syntheticItem("rec", fmt.Sprint(i), strings.Repeat("a", maxText), at))
	}
	installPages(t, s, syntheticPage("", xs...))
	msg, e := s.gatewayRun(t.Context(), nil, false, true)
	if e != nil || len(h.docs) > 0 {
		t.Fatal("truncation")
	}
	st, ok := s.loadHealth()
	if !ok || st.Oversized != 1 || st.Quarantined != 0 || st.Records != 0 || st.Failures != 0 || !strings.Contains(msg, "超出大小限制") {
		t.Fatalf("size isolation status wrong: %+v msg=%q", st, msg)
	}
	for _, code := range []string{"tool_too_large", "response_too_large"} {
		if f := gatewayFaultCode(code); f == nil || f.Code != "gateway_size" {
			t.Fatal("transport oversize code changed")
		}
	}
	if os.WriteFile(s.statusPath(), []byte("{"), 0600) != nil {
		t.Fatal("fixture")
	}
	if _, e := s.gatewayRun(t.Context(), nil, false, true); e == nil || e.Code != "gateway_state" {
		t.Fatal("corrupt health")
	}
	s, _, _ = gateSetup(t)
	if os.Symlink(t.TempDir(), filepath.Join(s.dir, "gateway-v1")) != nil {
		t.Fatal("fixture")
	}
	if s.expireGateway(time.Now()) == nil {
		t.Fatal("unsafe directory")
	}
}
