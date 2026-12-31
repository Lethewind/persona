package history

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHistoryTimestampZeroOmissionAndRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 30, 15, 4, 5, 0, time.UTC)

	t.Run("zero timestamps omitted", func(t *testing.T) {
		msgRaw, err := json.Marshal(SourceMessage{
			ID: "msg-1",
			Reactions: []SourceReaction{{
				Key:       "heart",
				Operators: []ReactionOperator{{UserID: "u-1", UserName: "Alice"}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(msgRaw), `"at"`) || strings.Contains(string(msgRaw), "0001-01-01") {
			t.Fatalf("zero SourceMessage/ReactionOperator.At leaked into JSON: %s", msgRaw)
		}

		stopRaw, err := json.Marshal(KBHistoryStop{Code: "auth_required"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(stopRaw), `"at"`) || strings.Contains(string(stopRaw), "0001-01-01") {
			t.Fatalf("zero KBHistoryStop.At leaked into JSON: %s", stopRaw)
		}
	})

	t.Run("non-zero timestamps round-trip", func(t *testing.T) {
		msg := SourceMessage{
			ID:   "msg-2",
			Text: "hello",
			At:   at,
			Reactions: []SourceReaction{{
				Key:       "thumbs_up",
				Count:     1,
				Operators: []ReactionOperator{{UserID: "u-2", UserName: "Bob", At: at}},
			}},
		}
		raw, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"at":"2026-12-30T15:04:05Z"`) {
			t.Fatalf("expected RFC3339 timestamp in %s", raw)
		}
		var decoded SourceMessage
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		if !decoded.At.Equal(at) || !decoded.Reactions[0].Operators[0].At.Equal(at) {
			t.Fatalf("round-trip timestamps mismatch: got %+v", decoded)
		}

		stop := KBHistoryStop{At: at, Code: "rate_limited", Source: "conn-1"}
		stopRaw, err := json.Marshal(stop)
		if err != nil {
			t.Fatal(err)
		}
		var decodedStop KBHistoryStop
		if err := json.Unmarshal(stopRaw, &decodedStop); err != nil {
			t.Fatal(err)
		}
		if !decodedStop.At.Equal(at) {
			t.Fatalf("KBHistoryStop.At round-trip = %v, want %v", decodedStop.At, at)
		}
	})
}

func TestHistoryMatchesWireConnectorArchiveJSONTags(t *testing.T) {
	assertJSONTagParity(t, reflect.TypeOf(SourceMessage{}), reflect.TypeOf(wire.ConnectorArchiveMessage{}))
	assertJSONTagParity(t, reflect.TypeOf(SourceReaction{}), reflect.TypeOf(wire.ConnectorMessageReaction{}))
	assertJSONTagParity(t, reflect.TypeOf(ReactionOperator{}), reflect.TypeOf(wire.ConnectorReactionOperator{}))
}

func assertJSONTagParity(t *testing.T, gotType, wantType reflect.Type) {
	t.Helper()
	gotTags := structJSONTags(gotType)
	wantTags := structJSONTags(wantType)
	if !reflect.DeepEqual(gotTags, wantTags) {
		t.Fatalf("JSON tag parity mismatch between %s and %s:\n got  %v\nwant %v", gotType.Name(), wantType.Name(), gotTags, wantTags)
	}
}

func structJSONTags(rt reflect.Type) map[string]string {
	out := make(map[string]string, rt.NumField())
	for i := range rt.NumField() {
		f := rt.Field(i)
		out[f.Name] = f.Tag.Get("json")
	}
	return out
}
