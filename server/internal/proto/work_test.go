package proto

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

var (
	_ WorkPhase             = WorkState{}.Phase
	_ wireids.InteractionID = WorkState{}.InteractionID
	_ wireids.MachineID     = WorkAgent{}.MachineID
	_ wireids.SessionID     = WorkAgent{}.SessionID
	_ CloseoutStatus        = Closeout{}.Status
	_ WorkArtifactKind      = WorkArtifact{}.Kind
	_ time.Time             = WorkState{}.WakeAt
	_ time.Time             = WorkState{}.ResetsAt
	_ time.Time             = WorkState{}.RetiredAt
	_ time.Time             = WorkState{}.RetiredTurnAt
	_ time.Time             = WorkLink{}.ExpiresAt
)

func TestWorkFieldTypeLocks(t *testing.T) {
	work := WorkState{}
	if got := reflect.TypeOf(work.Phase); got != reflect.TypeFor[WorkPhase]() {
		t.Fatalf("WorkState.Phase = %v, want WorkPhase", got)
	}
	if got := reflect.TypeOf(work.InteractionID); got != reflect.TypeFor[wireids.InteractionID]() {
		t.Fatalf("WorkState.InteractionID = %v, want wireids.InteractionID", got)
	}
	agent := WorkAgent{}
	if got := reflect.TypeOf(agent.MachineID); got != reflect.TypeFor[wireids.MachineID]() {
		t.Fatalf("WorkAgent.MachineID = %v, want wireids.MachineID", got)
	}
	if got := reflect.TypeOf(agent.SessionID); got != reflect.TypeFor[wireids.SessionID]() {
		t.Fatalf("WorkAgent.SessionID = %v, want wireids.SessionID", got)
	}
	closeout := Closeout{}
	if got := reflect.TypeOf(closeout.Status); got != reflect.TypeFor[CloseoutStatus]() {
		t.Fatalf("Closeout.Status = %v, want CloseoutStatus", got)
	}
	artifact := WorkArtifact{}
	if got := reflect.TypeOf(artifact.Kind); got != reflect.TypeFor[WorkArtifactKind]() {
		t.Fatalf("WorkArtifact.Kind = %v, want WorkArtifactKind", got)
	}
	timeType := reflect.TypeFor[time.Time]()
	for name, got := range map[string]reflect.Type{
		"WorkState.WakeAt":        reflect.TypeOf(work.WakeAt),
		"WorkState.ResetsAt":      reflect.TypeOf(work.ResetsAt),
		"WorkState.RetiredAt":     reflect.TypeOf(work.RetiredAt),
		"WorkState.RetiredTurnAt": reflect.TypeOf(work.RetiredTurnAt),
		"WorkLink.ExpiresAt":      reflect.TypeOf((WorkLink{}).ExpiresAt),
	} {
		if got != timeType {
			t.Fatalf("%s = %v, want time.Time", name, got)
		}
	}
}

func TestWorkEnumsValidAndUnknownValuesPassThrough(t *testing.T) {
	for _, phase := range WorkPhases {
		if !phase.Valid() {
			t.Errorf("known WorkPhase %q reported invalid", phase)
		}
	}
	for _, status := range CloseoutStatuses {
		if !status.Valid() {
			t.Errorf("known CloseoutStatus %q reported invalid", status)
		}
	}
	for _, kind := range WorkArtifactKinds {
		if !kind.Valid() {
			t.Errorf("known WorkArtifactKind %q reported invalid", kind)
		}
	}
	for _, unknown := range []WorkPhase{"", "paused", "DONE"} {
		if unknown.Valid() {
			t.Errorf("unknown WorkPhase %q reported valid", unknown)
		}
	}
	for _, unknown := range []CloseoutStatus{"", "cancelled", "Done"} {
		if unknown.Valid() {
			t.Errorf("unknown CloseoutStatus %q reported valid", unknown)
		}
	}
	for _, unknown := range []WorkArtifactKind{"", "file", "PR"} {
		if unknown.Valid() {
			t.Errorf("unknown WorkArtifactKind %q reported valid", unknown)
		}
	}
	raw := []byte(`{
		"phase":"future_phase",
		"closeout":{"status":"future_status"},
		"artifacts":[{"kind":"future_kind","ref":"r1"}]
	}`)
	var work WorkState
	if err := json.Unmarshal(raw, &work); err != nil {
		t.Fatal(err)
	}
	if work.Phase != "future_phase" || work.Phase.Valid() {
		t.Fatalf("unknown phase = %q, valid=%v", work.Phase, work.Phase.Valid())
	}
	if work.Closeout == nil || work.Closeout.Status != "future_status" || work.Closeout.Status.Valid() {
		t.Fatalf("unknown closeout status = %+v", work.Closeout)
	}
	if got := work.Artifacts[0].Kind; got != "future_kind" || got.Valid() {
		t.Fatalf("unknown artifact kind = %q, valid=%v", got, got.Valid())
	}
	encoded, err := json.Marshal(work)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"phase":"future_phase"`, `"status":"future_status"`, `"kind":"future_kind"`} {
		if !bytes.Contains(encoded, []byte(want)) {
			t.Fatalf("marshaled work lost %q: %s", want, encoded)
		}
	}
}

func TestWorkTimestampsOmitZeroAndRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 2, 3, 4, 5, 0, time.UTC)
	work := WorkState{
		Phase:         WorkBlocked,
		WakeAt:        at,
		ResetsAt:      at.Add(time.Minute),
		RetiredAt:     at.Add(2 * time.Minute),
		RetiredTurnAt: at.Add(3 * time.Minute),
		Link:          &WorkLink{URL: "https://example.invalid/open", ExpiresAt: at.Add(4 * time.Minute)},
	}
	raw, err := json.Marshal(work)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"wake_at", "resets_at", "retired_at", "retired_turn_at"} {
		if _, ok := fields[name]; !ok {
			t.Fatalf("non-zero field %q omitted: %s", name, raw)
		}
	}
	var linkFields map[string]json.RawMessage
	if err := json.Unmarshal(fields["link"], &linkFields); err != nil {
		t.Fatal(err)
	}
	if _, ok := linkFields["expires_at"]; !ok {
		t.Fatalf("non-zero link expiry omitted: %s", fields["link"])
	}
	var decoded WorkState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]time.Time{
		"wake_at":         decoded.WakeAt,
		"resets_at":       decoded.ResetsAt,
		"retired_at":      decoded.RetiredAt,
		"retired_turn_at": decoded.RetiredTurnAt,
	} {
		if !got.Equal(work.WakeAt) && name == "wake_at" || !got.Equal(work.ResetsAt) && name == "resets_at" ||
			!got.Equal(work.RetiredAt) && name == "retired_at" || !got.Equal(work.RetiredTurnAt) && name == "retired_turn_at" {
			t.Fatalf("%s round trip = %v", name, got)
		}
	}
	if decoded.Link == nil || !decoded.Link.ExpiresAt.Equal(work.Link.ExpiresAt) {
		t.Fatalf("expires_at round trip = %+v", decoded.Link)
	}
	zeroRaw, err := json.Marshal(WorkState{Phase: WorkWorking, Link: &WorkLink{URL: "https://example.invalid/open"}})
	if err != nil {
		t.Fatal(err)
	}
	var zeroFields map[string]json.RawMessage
	if err := json.Unmarshal(zeroRaw, &zeroFields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"wake_at", "resets_at", "retired_at", "retired_turn_at"} {
		if _, ok := zeroFields[name]; ok {
			t.Fatalf("zero field %q was encoded: %s", name, zeroRaw)
		}
	}
	var zeroLinkFields map[string]json.RawMessage
	if err := json.Unmarshal(zeroFields["link"], &zeroLinkFields); err != nil {
		t.Fatal(err)
	}
	if _, ok := zeroLinkFields["expires_at"]; ok {
		t.Fatalf("zero expires_at was encoded: %s", zeroFields["link"])
	}
}

func TestWorkTimestampReusedUnmarshalNullAbsentAndDuplicateKeys(t *testing.T) {
	at := time.Date(2026, 12, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name string
		raw  string
		set  func(*WorkState)
	}{
		{"wake null", `{"wake_at":null}`, func(w *WorkState) { w.WakeAt = time.Time{} }},
		{"reset null", `{"resets_at":null}`, func(w *WorkState) { w.ResetsAt = time.Time{} }},
		{"retired null", `{"retired_at":null}`, func(w *WorkState) { w.RetiredAt = time.Time{} }},
		{"retired turn null", `{"retired_turn_at":null}`, func(w *WorkState) { w.RetiredTurnAt = time.Time{} }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			work := WorkState{WakeAt: at, ResetsAt: at, RetiredAt: at, RetiredTurnAt: at}
			if err := json.Unmarshal([]byte(tc.raw), &work); err != nil {
				t.Fatal(err)
			}
			want := WorkState{WakeAt: at, ResetsAt: at, RetiredAt: at, RetiredTurnAt: at}
			tc.set(&want)
			if !reflect.DeepEqual(work, want) {
				t.Fatalf("null unmarshal = %+v, want %+v", work, want)
			}
		})
	}
	t.Run("whole-object null preserves the reused struct", func(t *testing.T) {
		work := WorkState{Phase: WorkBlocked, WakeAt: at, ResetsAt: at, RetiredAt: at, RetiredTurnAt: at}
		if err := json.Unmarshal([]byte(" null "), &work); err != nil {
			t.Fatal(err)
		}
		if work.Phase != WorkBlocked || !work.WakeAt.Equal(at) || !work.ResetsAt.Equal(at) ||
			!work.RetiredAt.Equal(at) || !work.RetiredTurnAt.Equal(at) {
			t.Fatalf("whole WorkState null changed the reused struct: %+v", work)
		}
		link := WorkLink{URL: "u", ExpiresAt: at}
		if err := json.Unmarshal([]byte("null"), &link); err != nil {
			t.Fatal(err)
		}
		if link.URL != "u" || !link.ExpiresAt.Equal(at) {
			t.Fatalf("whole WorkLink null changed the reused struct: %+v", link)
		}
	})
	t.Run("link null", func(t *testing.T) {
		link := WorkLink{URL: "u", ExpiresAt: at}
		if err := json.Unmarshal([]byte(`{"expires_at":null}`), &link); err != nil {
			t.Fatal(err)
		}
		if link.URL != "u" || !link.ExpiresAt.IsZero() {
			t.Fatalf("null expiry = %+v", link)
		}
	})
	t.Run("absent values are preserved", func(t *testing.T) {
		work := WorkState{WakeAt: at, ResetsAt: at, RetiredAt: at, RetiredTurnAt: at}
		if err := json.Unmarshal([]byte(`{"phase":"working"}`), &work); err != nil {
			t.Fatal(err)
		}
		if work.Phase != WorkWorking || !work.WakeAt.Equal(at) || !work.ResetsAt.Equal(at) ||
			!work.RetiredAt.Equal(at) || !work.RetiredTurnAt.Equal(at) {
			t.Fatalf("absent fields changed: %+v", work)
		}
		link := WorkLink{URL: "u", ExpiresAt: at}
		if err := json.Unmarshal([]byte(`{"url":"next"}`), &link); err != nil {
			t.Fatal(err)
		}
		if link.URL != "next" || !link.ExpiresAt.Equal(at) {
			t.Fatalf("absent expiry changed: %+v", link)
		}
	})
	t.Run("case insensitive, duplicate keys, and explicit null for every timestamp", func(t *testing.T) {
		fields := []struct {
			name, tag string
			get       func(*WorkState) time.Time
		}{
			{"WakeAt", "wake_at", func(w *WorkState) time.Time { return w.WakeAt }},
			{"ResetsAt", "resets_at", func(w *WorkState) time.Time { return w.ResetsAt }},
			{"RetiredAt", "retired_at", func(w *WorkState) time.Time { return w.RetiredAt }},
			{"RetiredTurnAt", "retired_turn_at", func(w *WorkState) time.Time { return w.RetiredTurnAt }},
		}
		for _, field := range fields {
			t.Run(field.name, func(t *testing.T) {
				var work WorkState
				first := at
				second := at.Add(time.Minute)
				raw := []byte(`{"` + strings.ToUpper(field.tag) + `":"` + first.Format(time.RFC3339Nano) +
					`","` + field.tag + `":null,"` + field.tag + `":"` + second.Format(time.RFC3339Nano) + `","` +
					field.tag + `":null}`)
				if err := json.Unmarshal(raw, &work); err != nil {
					t.Fatal(err)
				}
				if !field.get(&work).IsZero() {
					t.Fatalf("last duplicate null did not clear %s: %v", field.name, field.get(&work))
				}
			})
		}
		var link WorkLink
		raw := []byte(`{"ExPiReS_At":"` + at.Format(time.RFC3339Nano) + `","expires_at":null,"expires_at":"` +
			at.Add(time.Minute).Format(time.RFC3339Nano) + `","expires_at":null}`)
		if err := json.Unmarshal(raw, &link); err != nil {
			t.Fatal(err)
		}
		if !link.ExpiresAt.IsZero() {
			t.Fatalf("last duplicate null did not clear ExpiresAt: %v", link.ExpiresAt)
		}
	})
	t.Run("json v2 applies the same null and duplicate-key contract", func(t *testing.T) {
		work := WorkState{WakeAt: at, ResetsAt: at, RetiredAt: at, RetiredTurnAt: at}
		raw := []byte(`{"wake_at":null,"reSeTs_AT":"` + at.Add(time.Minute).Format(time.RFC3339Nano) +
			`","resets_at":null}`)
		if err := jsonv2.Unmarshal(raw, &work); err != nil {
			t.Fatal(err)
		}
		if !work.WakeAt.IsZero() || !work.ResetsAt.IsZero() || !work.RetiredAt.Equal(at) ||
			!work.RetiredTurnAt.Equal(at) {
			t.Fatalf("json v2 contract mismatch: %+v", work)
		}
	})
}

func TestWorkUnmarshalErrorLeavesReceiverUnchanged(t *testing.T) {
	at := time.Date(2026, 12, 2, 3, 4, 5, 0, time.UTC)

	for _, tc := range []struct {
		name      string
		unmarshal func([]byte, any) error
	}{
		{"json v1", json.Unmarshal},
		{"json v2", func(b []byte, v any) error { return jsonv2.Unmarshal(b, v) }},
	} {
		t.Run(tc.name+"/WorkState", func(t *testing.T) {
			origLink := &WorkLink{URL: "https://old.invalid", ExpiresAt: at}
			work := WorkState{
				Phase:     WorkBlocked,
				Line:      "waiting",
				WakeAt:    at,
				Link:      origLink,
				Artifacts: []WorkArtifact{{Kind: WorkArtifactPR, Ref: "1"}},
			}
			want := WorkState{
				Phase:     WorkBlocked,
				Line:      "waiting",
				WakeAt:    at,
				Link:      &WorkLink{URL: "https://old.invalid", ExpiresAt: at},
				Artifacts: []WorkArtifact{{Kind: WorkArtifactPR, Ref: "1"}},
			}
			raw := []byte(`{"phase":"done","line":"changed","link":{"url":"https://new.invalid"},"artifacts":[{"kind":"commit","ref":"2"}],"wake_at":"not-a-time"}`)
			if err := tc.unmarshal(raw, &work); err == nil {
				t.Fatal("expected error for invalid wake_at, got nil")
			}
			if !reflect.DeepEqual(work, want) {
				t.Fatalf("failed unmarshal mutated WorkState:\ngot  %+v (link=%+v)\nwant %+v (link=%+v)", work, work.Link, want, want.Link)
			}
			if origLink.URL != "https://old.invalid" || !origLink.ExpiresAt.Equal(at) {
				t.Fatalf("failed unmarshal mutated original Link pointer: %+v", origLink)
			}
		})
		t.Run(tc.name+"/WorkLink", func(t *testing.T) {
			link := WorkLink{URL: "https://old.invalid", ExpiresAt: at}
			want := link
			raw := []byte(`{"url":"https://new.invalid","expires_at":"not-a-time"}`)
			if err := tc.unmarshal(raw, &link); err == nil {
				t.Fatal("expected error for invalid expires_at, got nil")
			}
			if !reflect.DeepEqual(link, want) {
				t.Fatalf("failed unmarshal mutated WorkLink: got %+v, want %+v", link, want)
			}
		})
	}
}
