package proto_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestContentTaintWireRoundTripAndBackwardsCompat(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	// Legacy payload omitting content_taint decodes to nil (100% N/N-1 backwards-compatible).
	var legacy struct {
		Text         string              `json:"text"`
		ContentTaint *proto.ContentTaint `json:"content_taint,omitzero"`
	}
	if err := json.Unmarshal([]byte(`{"text":"hello"}`), &legacy); err != nil {
		t.Fatalf("legacy unmarshal: %v", err)
	}
	if legacy.ContentTaint.Active() {
		t.Fatalf("expected nil/inactive taint on legacy payload, got %+v", legacy.ContentTaint)
	}
	rawLegacy, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("legacy marshal: %v", err)
	}
	if string(rawLegacy) != `{"text":"hello"}` {
		t.Fatalf("omitzero failed for nil ContentTaint: %s", rawLegacy)
	}

	// Active taint round-trips cleanly and advances monotonically across hops.
	hop1 := proto.NewContentTaint(proto.TaintSourceInbox, "inbox:item-42", rpc.LineageID("lin-1"), 1, false, now)
	hop2 := hop1.NextHop(rpc.LineageID("lin-ignored"), false, now.Add(time.Second))
	hop3 := hop2.NextHop(rpc.LineageID(""), true, now.Add(2*time.Second))
	if hop3.Hops != 3 || !hop3.SessionScoped || hop3.Lineage != "lin-1" || hop3.SourceClass != proto.TaintSourceInbox || !hop3.MarkedAt.Equal(now) {
		t.Fatalf("unexpected hop3: %+v", hop3)
	}

	raw, err := json.Marshal(hop3)
	if err != nil {
		t.Fatalf("marshal hop3: %v", err)
	}
	var decoded proto.ContentTaint
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal hop3: %v", err)
	}
	if decoded != *hop3 {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", decoded, *hop3)
	}

	// Monotonic merge keeps stronger source class, earliest timestamp, max hops, and sticky SessionScoped.
	other := proto.NewContentTaint(proto.TaintSourceWeb, "web:doc", rpc.LineageID("lin-2"), 4, false, now.Add(-time.Minute))
	merged := proto.MergeContentTaint(other, hop3)
	if merged.SourceClass != proto.TaintSourceInbox || merged.Hops != 4 || !merged.SessionScoped || !merged.MarkedAt.Equal(now.Add(-time.Minute)) {
		t.Fatalf("unexpected merge result: %+v", merged)
	}

	// Reason mapping covers inbox, webhook, web, external_message, and generic untrusted markers.
	for reason, want := range map[string]proto.TaintSourceClass{
		"":                           "",
		"inbox":                      proto.TaintSourceInbox,
		"inbox_item":                 proto.TaintSourceInbox,
		"webhook_payload":            proto.TaintSourceWebhook,
		"web_fetch":                  proto.TaintSourceWeb,
		"external_message":           proto.TaintSourceExternalMessage,
		"untrusted_external_content": proto.TaintSourceUntrustedData,
	} {
		if got := proto.TaintSourceClassFromReason(reason); got != want {
			t.Errorf("TaintSourceClassFromReason(%q) = %q, want %q", reason, got, want)
		}
	}
}
