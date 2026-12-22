//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A node's lark.sent goes to the extensions' ledger with the machine of the connection it came in on, never a machine
// the params name; without extensions there is no ledger and the node hears so.
func TestNodeRequestLarkSent(t *testing.T) {
	ft := newFleetTest(t)
	s := ft.s // the nodes' requests are the fleet's
	ctx := context.Background()
	params := json.RawMessage(`{"method":"POST","path":"/conversations/oc_1/messages","machine_id":"laptop","session_id":"s_main","let_through":{"kind":"conversation_always"}}`)
	if _, handled, err := s.NodeRequest(ctx, "mac", proto.MethodLarkSent, params); !handled || err == nil {
		t.Fatalf("without extensions: handled %v, err %v", handled, err)
	}
	ext := &guestExt{}
	s.SetExtensions(ext)
	out, handled, err := s.NodeRequest(ctx, "mac", proto.MethodLarkSent, params)
	if err != nil || !handled || out == nil {
		t.Fatalf("handled %v, out %v, err %v", handled, out, err)
	}
	if len(ext.Sent) != 1 || !strings.HasPrefix(ext.Sent[0], "mac {") || !strings.Contains(ext.Sent[0], `"path":"/conversations/oc_1/messages"`) {
		t.Fatalf("the ledger was told %q", ext.Sent)
	}
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MainMachineID, v.MachineID, v.Leaders = "s_main", "mac", "mac", []string{"s_lead"}
	})
	if meta, ok := connectorwire.NodeSentContextFrom(nodeSentCtx(s, ctx, "mac", params)); !ok || meta.OriginKind != connectorwire.SentOriginMain || !meta.SkipVoiceLint {
		t.Fatalf("main default-off nodeSentCtx = %+v ok=%v", meta, ok)
	}
	setSettings(t, s, func(v *Settings) { m := proto.OutboundVoiceGateModeAdvisory; v.OutboundVoiceGate = &m })
	if meta, ok := connectorwire.NodeSentContextFrom(nodeSentCtx(s, ctx, "mac", json.RawMessage(`{"session_id":"s_lead"}`))); !ok || meta.OriginKind != connectorwire.SentOriginLeader || meta.SkipVoiceLint {
		t.Fatalf("leader advisory nodeSentCtx = %+v ok=%v", meta, ok)
	}
	yes := true
	_ = ft.st.InsertResolvedInteraction(ctx, proto.Interaction{ID: "ix_ed", MachineID: "mac", SessionID: "s_main", EditableText: "a\r\nb"}, &proto.Resolution{Allow: &yes, EditedText: "edited", EditReason: proto.VoiceLintEditReasonTone})
	if meta, ok := connectorwire.NodeSentContextFrom(nodeSentCtx(s, ctx, "mac", json.RawMessage(`{"session_id":"s_main","let_through":{"kind":"card","interaction_id":"ix_ed"}}`))); !ok || !meta.HasCardRecord || meta.EditReason != proto.VoiceLintEditReasonTone {
		t.Fatalf("attested edited nodeSentCtx = %+v ok=%v", meta, ok)
	}
	_ = ft.st.InsertResolvedInteraction(ctx, proto.Interaction{ID: "ix_cr", MachineID: "mac", SessionID: "s_main", EditableText: "a\r\nb"}, &proto.Resolution{Allow: &yes, EditedText: "a\nb", EditReason: proto.VoiceLintEditReasonTone})
	if meta, ok := connectorwire.NodeSentContextFrom(nodeSentCtx(s, ctx, "mac", json.RawMessage(`{"session_id":"s_main","let_through":{"kind":"card","interaction_id":"ix_cr"}}`))); !ok || !meta.HasCardRecord || meta.EditReason != "" {
		t.Fatalf("crlf-only nodeSentCtx leaked EditReason = %+v ok=%v", meta, ok)
	}
}
