package daemonalert_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	testTarget = "conv-direction-1"
	testMain   = "conv-main-1"
)

func validRequest() assistantwire.DaemonAlertRequest {
	return assistantwire.DaemonAlertRequest{
		ConversationID: wireids.ConversationID(testTarget), Key: "backup/42", Title: "Backup stopped",
		Source: "example-backup", Body: "last exit was nonzero", State: "failed",
	}
}

func eligibleTarget() assistantwire.DaemonAlertTarget {
	return assistantwire.DaemonAlertTarget{
		ID: testTarget, Machine: "machine-1", MainID: testMain, Allowed: []string{testTarget},
		Found: true, Assistant: true, SpaceKnown: true, DirectionSupervisor: true,
	}
}

func TestCheckRequestValidation(t *testing.T) {
	alert, rejection := daemonalert.CheckRequest(validRequest())
	if rejection != nil {
		t.Fatalf("valid request rejected: %v", rejection)
	}
	if alert.Severity != "warning" || alert.Source != "example-backup" || alert.Key != "backup/42" {
		t.Fatalf("unexpected normalized alert: %+v", alert)
	}

	cases := []struct {
		name   string
		mutate func(*assistantwire.DaemonAlertRequest)
		code   string
	}{
		{"missing id", func(r *assistantwire.DaemonAlertRequest) { r.ConversationID = "" }, "conversation_id_required"},
		{"blank id", func(r *assistantwire.DaemonAlertRequest) { r.ConversationID = "  " }, "conversation_id_required"},
		{"invalid id characters", func(r *assistantwire.DaemonAlertRequest) { r.ConversationID = "conv with space" }, "conversation_id_invalid"},
		{"missing key", func(r *assistantwire.DaemonAlertRequest) { r.Key = " " }, "key_required"},
		{"long key", func(r *assistantwire.DaemonAlertRequest) { r.Key = strings.Repeat("k", 129) }, "key_too_long"},
		{"missing title", func(r *assistantwire.DaemonAlertRequest) { r.Title = "" }, "title_required"},
		{"long title", func(r *assistantwire.DaemonAlertRequest) { r.Title = strings.Repeat("t", 201) }, "title_too_long"},
		{"long source", func(r *assistantwire.DaemonAlertRequest) { r.Source = strings.Repeat("s", 65) }, "source_too_long"},
		{"long state", func(r *assistantwire.DaemonAlertRequest) { r.State = strings.Repeat("x", 65) }, "state_too_long"},
		{"long body", func(r *assistantwire.DaemonAlertRequest) { r.Body = strings.Repeat("b", 4001) }, "body_too_long"},
		{"info severity is not offered", func(r *assistantwire.DaemonAlertRequest) { r.Severity = "info" }, "severity_invalid"},
		{"unknown severity", func(r *assistantwire.DaemonAlertRequest) { r.Severity = "emergency" }, "severity_invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := validRequest()
			tc.mutate(&req)
			_, rejection := daemonalert.CheckRequest(req)
			if rejection == nil || rejection.Code != tc.code || rejection.Status != assistantwire.DaemonAlertInvalid {
				t.Fatalf("rejection = %+v, want invalid/%s", rejection, tc.code)
			}
		})
	}
}

func TestAuthorizeTargetGuardsFailClosed(t *testing.T) {
	alert, _ := daemonalert.CheckRequest(validRequest())
	cases := []struct {
		name   string
		mutate func(*assistantwire.DaemonAlertTarget)
		code   string
	}{
		{"empty allowlist", func(t *assistantwire.DaemonAlertTarget) { t.Allowed = nil }, "not_whitelisted"},
		{"other target allowlisted", func(t *assistantwire.DaemonAlertTarget) { t.Allowed = []string{"conv-other"} }, "not_whitelisted"},
		{"main by profile id", func(t *assistantwire.DaemonAlertTarget) { t.ID = testMain; t.Allowed = []string{testMain} }, "main_not_allowed"},
		{"literal main alias", func(t *assistantwire.DaemonAlertTarget) { t.ID = "main"; t.Allowed = []string{"main"} }, "main_not_allowed"},
		{"missing session", func(t *assistantwire.DaemonAlertTarget) { t.Found = false }, "target_not_found"},
		{"missing machine", func(t *assistantwire.DaemonAlertTarget) { t.Machine = "" }, "target_not_found"},
		{"not assistant", func(t *assistantwire.DaemonAlertTarget) { t.Assistant = false }, "target_not_eligible"},
		{"pane", func(t *assistantwire.DaemonAlertTarget) { t.Pane = true }, "target_not_eligible"},
		{"deleted", func(t *assistantwire.DaemonAlertTarget) { t.Deleted = true }, "target_not_eligible"},
		{"archived row", func(t *assistantwire.DaemonAlertTarget) { t.Archived = true }, "target_not_eligible"},
		{"guest", func(t *assistantwire.DaemonAlertTarget) { t.Guest = true }, "target_not_eligible"},
		{"background", func(t *assistantwire.DaemonAlertTarget) { t.Background = true }, "target_not_eligible"},
		{"room", func(t *assistantwire.DaemonAlertTarget) { t.Room = true }, "target_not_eligible"},
		{"aside", func(t *assistantwire.DaemonAlertTarget) { t.Aside = true }, "target_not_eligible"},
		{"outside direction", func(t *assistantwire.DaemonAlertTarget) { t.Outside = true }, "target_not_eligible"},
		{"inactive placeholder", func(t *assistantwire.DaemonAlertTarget) { t.PlaceholderInactive = true }, "target_not_eligible"},
		{"space membership unknown", func(t *assistantwire.DaemonAlertTarget) { t.SpaceKnown = false }, "target_not_eligible"},
		{"space conversation", func(t *assistantwire.DaemonAlertTarget) { t.Space = true }, "target_not_eligible"},
		{"ordinary or inactive conversation", func(t *assistantwire.DaemonAlertTarget) { t.DirectionSupervisor = false }, "target_not_eligible"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := alert
			target := eligibleTarget()
			tc.mutate(&target)
			a.ConversationID = target.ID
			rejection := daemonalert.Authorize(a, target.MainID, target.Allowed, target)
			if rejection == nil || rejection.Code != tc.code {
				t.Fatalf("Authorize = %+v, want %s", rejection, tc.code)
			}
		})
	}
}

func TestBookPairAndGlobalWindows(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var book daemonalert.Book
	book.SetClock(func() time.Time { return now })
	for i := 0; i < daemonalert.PairMax; i++ {
		if _, retry, limited := book.Reserve("source-a", testTarget, now); limited {
			t.Fatalf("reservation %d limited after %d: %d", i, daemonalert.PairMax, retry)
		}
	}
	if _, retry, limited := book.Reserve("source-a", testTarget, now); !limited || retry < 1 {
		t.Fatalf("fourth same-pair alert: limited=%v retry=%d", limited, retry)
	}
	if _, _, limited := book.Reserve("source-b", testTarget, now); limited {
		t.Fatal("a different source should have its own pair window")
	}

	globalNow := now.Add(time.Minute)
	var global daemonalert.Book
	for i := 0; i < daemonalert.GlobalMax; i++ {
		target := "conv-target-" + strings.Repeat("x", 1) + string(rune('a'+i))
		if _, _, limited := global.Reserve("source", target, globalNow); limited {
			t.Fatalf("global reservation %d unexpectedly limited", i)
		}
	}
	if _, retry, limited := global.Reserve("source", "conv-overflow", globalNow); !limited || retry < 1 {
		t.Fatalf("global eleventh alert: limited=%v retry=%d", limited, retry)
	}

	now = now.Add(daemonalert.RateWindow + time.Nanosecond)
	if _, _, limited := book.Reserve("source-a", testTarget, now); limited {
		t.Fatal("expired pair window did not clear")
	}
}

func TestBookRefundAndCooldownUpgrade(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var book daemonalert.Book
	token, _, _ := book.Reserve("source", testTarget, now)
	book.Refund(token)
	for i := 0; i < daemonalert.PairMax; i++ {
		if _, _, limited := book.Reserve("source", testTarget, now); limited {
			t.Fatalf("refunded slot was not returned at %d", i)
		}
	}

	book.MarkDelivered(testTarget, "source", "key-1", "warning", now)
	if !book.Duplicate(testTarget, "source", "key-1", "warning", now.Add(time.Minute)) {
		t.Fatal("equal warning within cooldown was not deduplicated")
	}
	if !book.Duplicate(testTarget, "source", "key-1", "warning", now.Add(daemonalert.Cooldown-time.Second)) {
		t.Fatal("warning near cooldown boundary was deduplicated incorrectly")
	}
	if book.Duplicate(testTarget, "source", "key-1", "critical", now.Add(time.Minute)) {
		t.Fatal("critical upgrade did not break the cooldown")
	}
	book.MarkDelivered(testTarget, "source", "key-1", "critical", now.Add(time.Minute))
	if !book.Duplicate(testTarget, "source", "key-1", "critical", now.Add(2*time.Minute)) {
		t.Fatal("equal critical after upgrade was not deduplicated")
	}
	if book.Duplicate("other-target", "source", "key-1", "critical", now.Add(2*time.Minute)) {
		t.Fatal("cooldown leaked across targets")
	}
	if book.Duplicate(testTarget, "source", "key-1", "critical", now.Add(daemonalert.Cooldown+time.Minute)) {
		t.Fatal("expired cooldown still deduplicated")
	}
}

func TestEvaluateQueueReplacementAndCap(t *testing.T) {
	entries := []assistantwire.DaemonAlertQueueEntry{
		{Index: 0, Source: "source-a", Key: "same"},
		{Index: 1, Source: "source-b", Key: "other"},
	}
	decision := daemonalert.EvaluateQueue(entries, "source-a", "same", daemonalert.QueueMost, true)
	if decision.ReplaceIndex != 0 || decision.Full {
		t.Fatalf("untried replacement decision = %+v", decision)
	}
	entries[0].Tried = true
	if decision = daemonalert.EvaluateQueue(entries, "source-a", "same", daemonalert.QueueMost, true); decision.ReplaceIndex >= 0 {
		t.Fatalf("tried entry replaced: %+v", decision)
	}
	entries[0].Tried, entries[0].Head, entries[0].Draining = false, true, true
	if decision = daemonalert.EvaluateQueue(entries, "source-a", "same", daemonalert.QueueMost, true); decision.ReplaceIndex >= 0 {
		t.Fatalf("draining head replaced: %+v", decision)
	}

	full := make([]assistantwire.DaemonAlertQueueEntry, daemonalert.QueueMost)
	for i := range full {
		full[i] = assistantwire.DaemonAlertQueueEntry{Index: i, Source: "source", Key: "key-" + string(rune('a'+i))}
	}
	if decision = daemonalert.EvaluateQueue(full, "source", "new-key", daemonalert.QueueMost, true); !decision.Full || decision.Count != 5 {
		t.Fatalf("new key at cap: %+v", decision)
	}
	full[2] = assistantwire.DaemonAlertQueueEntry{Index: 2, Source: "source", Key: "same"}
	if decision = daemonalert.EvaluateQueue(full, "source", "same", daemonalert.QueueMost, true); decision.Full || decision.ReplaceIndex != 2 {
		t.Fatalf("same key at cap must replace: %+v", decision)
	}
	if decision = daemonalert.EvaluateQueue(full, "source", "same", daemonalert.QueueMost, false); !decision.Full {
		t.Fatalf("replace=false at cap must refuse: %+v", decision)
	}
}

type fakeHost struct {
	target   assistantwire.DaemonAlertTarget
	resolve  *assistantwire.DaemonAlertRejection
	deliver  assistantwire.DaemonAlertDelivery
	delivery *assistantwire.DaemonAlertRejection
	calls    int
	messages []assistantwire.DaemonAlertMessage
}

func (h *fakeHost) Resolve(context.Context, string) (assistantwire.DaemonAlertTarget, *assistantwire.DaemonAlertRejection) {
	return h.target, h.resolve
}

func (h *fakeHost) Deliver(_ context.Context, _ assistantwire.DaemonAlertTarget, msg assistantwire.DaemonAlertMessage) (assistantwire.DaemonAlertDelivery, *assistantwire.DaemonAlertRejection) {
	h.calls++
	h.messages = append(h.messages, msg)
	return h.deliver, h.delivery
}

func TestPostDeliveredDeduplicatesAndEnforcesRate(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var book daemonalert.Book
	book.SetClock(func() time.Time { return now })
	host := &fakeHost{target: eligibleTarget(), deliver: assistantwire.DaemonAlertDelivery{Status: assistantwire.DaemonAlertDelivered}}
	req := validRequest()

	first := daemonalert.Post(context.Background(), req, &book, host)
	if first.Status != assistantwire.DaemonAlertDelivered || first.ConversationID != testTarget || host.calls != 1 {
		t.Fatalf("first reply=%+v calls=%d", first, host.calls)
	}
	if len(host.messages) != 1 || !strings.Contains(host.messages[0].Text, "local daemon") {
		t.Fatalf("delivery did not receive the daemon envelope: %+v", host.messages)
	}
	second := daemonalert.Post(context.Background(), req, &book, host)
	if second.Status != assistantwire.DaemonAlertDeduplicated || !second.Deduplicated || host.calls != 1 {
		t.Fatalf("duplicate reply=%+v calls=%d", second, host.calls)
	}

	otherKey := req
	otherKey.Key = "another-key"
	for i := 1; i < daemonalert.PairMax; i++ { // one slot remains in this pair after the first accepted alert
		otherKey.Key = "key-" + string(rune('a'+i))
		if res := daemonalert.Post(context.Background(), otherKey, &book, host); !res.Status.Kept() {
			t.Fatalf("accepted alert %d rejected: %+v", i, res)
		}
	}
	otherKey.Key = "key-overflow"
	limited := daemonalert.Post(context.Background(), otherKey, &book, host)
	if limited.Status != assistantwire.DaemonAlertRateLimited || limited.Code != "rate_limited" || limited.RetryAfter < 1 {
		t.Fatalf("rate-limited reply = %+v", limited)
	}
}

func TestPostRejectionsAndDeliveryRefund(t *testing.T) {
	var book daemonalert.Book
	host := &fakeHost{target: eligibleTarget(), delivery: &assistantwire.DaemonAlertRejection{Status: assistantwire.DaemonAlertFailed, Code: "relay_unavailable", Reason: "unavailable"}}
	req := validRequest()
	for i := 0; i < daemonalert.PairMax+2; i++ {
		res := daemonalert.Post(context.Background(), req, &book, host)
		if res.Status != assistantwire.DaemonAlertFailed || res.Code != "relay_unavailable" {
			t.Fatalf("failed delivery %d = %+v", i, res)
		}
	}
	if host.calls != daemonalert.PairMax+2 {
		t.Fatalf("refunded failures consumed rate slots: calls=%d", host.calls)
	}

	denied := &fakeHost{target: eligibleTarget()}
	denied.target.Allowed = nil
	res := daemonalert.Post(context.Background(), req, &book, denied)
	if res.Status != assistantwire.DaemonAlertFailed || res.Code != "not_whitelisted" || denied.calls != 0 {
		t.Fatalf("denied target reply=%+v calls=%d", res, denied.calls)
	}

	invalid := daemonalert.Post(context.Background(), assistantwire.DaemonAlertRequest{}, &book, host)
	if invalid.Status != assistantwire.DaemonAlertInvalid || host.calls != daemonalert.PairMax+2 {
		t.Fatalf("invalid request = %+v calls=%d", invalid, host.calls)
	}
}

func TestPostQueuedDoesNotMarkDeliveredCooldown(t *testing.T) {
	var book daemonalert.Book
	host := &fakeHost{target: eligibleTarget(), deliver: assistantwire.DaemonAlertDelivery{Status: assistantwire.DaemonAlertQueued, QueuedCount: 1}}
	req := validRequest()
	if res := daemonalert.Post(context.Background(), req, &book, host); res.Status != assistantwire.DaemonAlertQueued {
		t.Fatalf("queued reply = %+v", res)
	}
	if res := daemonalert.Post(context.Background(), req, &book, host); res.Status != assistantwire.DaemonAlertQueued || host.calls != 2 {
		t.Fatalf("queued duplicate should reach replacement path: reply=%+v calls=%d", res, host.calls)
	}
}

func TestDeliveryRejectionQueueFull(t *testing.T) {
	err := errors.New("queue full")
	if r := daemonalert.DeliveryRejection(err); r.Status != assistantwire.DaemonAlertUnavailable || r.Code != "relay_unavailable" {
		t.Fatalf("generic error mapped to %+v, want unavailable/relay_unavailable", r)
	}
	full := daemonalert.DeliveryRejection(&rpc.Error{Code: assistantwire.CodeQueueFull, Message: "full"})
	if full.Status != assistantwire.DaemonAlertRateLimited || full.Code != "queue_full" || full.RetryAfter != 60 {
		t.Fatalf("queue-full error mapped to %+v", full)
	}
}

func TestParseTargetsValue(t *testing.T) {
	for _, raw := range []string{`["conv-a","conv-b"]`, `"conv-a, conv-b"`, "null", "[]"} {
		targets, err := daemonalert.ParseTargetsValue(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("ParseTargetsValue(%s): %v", raw, err)
		}
		if raw == `["conv-a","conv-b"]` && len(targets) != 2 {
			t.Fatalf("targets = %v", targets)
		}
	}
	if _, err := daemonalert.ParseTargetsValue(json.RawMessage(`["bad id"]`)); err == nil {
		t.Fatal("invalid target id accepted")
	}
}
