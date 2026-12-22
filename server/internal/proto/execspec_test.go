package proto

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"testing"
)

func TestChannelEndpointUnmarshalJSON(t *testing.T) {
	t.Parallel()

	t.Run("string and object forms", func(t *testing.T) {
		t.Parallel()
		var ep ChannelEndpoint
		if err := json.Unmarshal([]byte(`"openai_responses"`), &ep); err != nil {
			t.Fatalf("string form: %v", err)
		}
		if ep != (ChannelEndpoint{Protocol: ProtocolOpenAIResponses}) {
			t.Fatalf("string form = %+v", ep)
		}
		if err := json.Unmarshal([]byte(`{"protocol":"openai_chat","base_url":"https://gw.invalid","api":true}`), &ep); err != nil {
			t.Fatalf("object form: %v", err)
		}
		want := ChannelEndpoint{Protocol: ProtocolOpenAIChat, BaseURL: "https://gw.invalid", API: true}
		if ep != want {
			t.Fatalf("object form = %+v, want %+v", ep, want)
		}
	})

	for _, tc := range []struct {
		name      string
		unmarshal func([]byte, any) error
	}{
		{"json v1", json.Unmarshal},
		{"json v2", func(b []byte, v any) error { return jsonv2.Unmarshal(b, v) }},
	} {
		t.Run(tc.name+"/null preserves receiver", func(t *testing.T) {
			t.Parallel()
			want := ChannelEndpoint{Protocol: ProtocolAnthropicMessages, BaseURL: "https://gw.invalid", API: true}
			ep := want
			if err := tc.unmarshal([]byte(" null "), &ep); err != nil {
				t.Fatalf("null unmarshal: %v", err)
			}
			if ep != want {
				t.Fatalf("null unmarshal mutated ChannelEndpoint: got %+v, want %+v", ep, want)
			}
		})

		t.Run(tc.name+"/error preserves receiver", func(t *testing.T) {
			t.Parallel()
			want := ChannelEndpoint{Protocol: ProtocolAnthropicMessages, BaseURL: "https://gw.invalid", API: true}
			ep := want
			if err := tc.unmarshal([]byte(`{"protocol":"openai_chat","base_url":"https://new.invalid","api":"bad"}`), &ep); err == nil {
				t.Fatal("expected error for invalid api field, got nil")
			}
			if ep != want {
				t.Fatalf("failed unmarshal mutated ChannelEndpoint: got %+v, want %+v", ep, want)
			}
		})
	}
}
