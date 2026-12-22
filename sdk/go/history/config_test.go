package history

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestKBHistorySourceDeferChatsJSON(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		want  []string
		valid bool
	}{
		{`{}`, nil, true},
		{`{"defer_chats":null}`, nil, true},
		{`{"defer_chats":[]}`, []string{}, true},
		{`{"defer_chats":["chat-a"," chat-b ","","chat-a"]}`, []string{"chat-a", " chat-b ", "", "chat-a"}, true},
		{`{"defer_chats":"chat-a"}`, nil, false},
		{`{"defer_chats":[1]}`, nil, false},
		{`{"defer_chats":{"chat-a":true}}`, nil, false},
	} {
		var cfg KBHistory
		err := json.Unmarshal([]byte(`{"enabled":true,"sources":{"alpha":`+tc.raw+`}}`), &cfg)
		if (err == nil) != tc.valid {
			t.Fatalf("%s: err=%v, want valid=%v", tc.raw, err, tc.valid)
		}
		if tc.valid && (len(cfg.Sources) != 1 || !slices.Equal(cfg.Sources[0].DeferChats, tc.want)) {
			t.Fatalf("%s: got %#v, want %#v", tc.raw, cfg.Sources, tc.want)
		}
	}

	// Empty defer_chats is omitted for backward compatibility with older configs.
	b, err := json.Marshal(KBHistory{Enabled: true, Sources: []KBHistorySource{{Name: "alpha"}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "defer_chats") {
		t.Fatalf("empty defer_chats was serialized: %s", b)
	}

	// Non-empty defer_chats round-trips cleanly.
	withDefer := KBHistory{Enabled: true, Sources: []KBHistorySource{{Name: "alpha", DeferChats: []string{"chat-1", "chat-2"}}}}
	b, err = json.Marshal(withDefer)
	if err != nil {
		t.Fatal(err)
	}
	var back KBHistory
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Sources) != 1 || !slices.Equal(back.Sources[0].DeferChats, []string{"chat-1", "chat-2"}) {
		t.Fatalf("round-trip %+v", back.Sources)
	}
}

func TestHistoryStateZeroYieldRetriesJSON(t *testing.T) {
	// Legacy checkpoint JSON omitting zero_yield_retries decodes to zero.
	var legacy HistoryState
	if err := json.Unmarshal([]byte(`{"source":"chat","mode":"full","cursor":"42","retries":4,"stalls":1,"state":"running"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.ZeroYieldRetries != 0 || legacy.Retries != 4 || legacy.Stalls != 1 || legacy.Cursor != "42" {
		t.Fatalf("legacy state %+v", legacy)
	}
	b, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "zero_yield_retries") {
		t.Fatalf("zero zero_yield_retries was serialized: %s", b)
	}

	// Non-zero zero_yield_retries round-trips cleanly while preserving checkpoint fields.
	legacy.ZeroYieldRetries = 5
	b, err = json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"zero_yield_retries":5`) {
		t.Fatalf("expected zero_yield_retries in %s", b)
	}
	var decoded HistoryState
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.ZeroYieldRetries != 5 || decoded.Cursor != "42" || decoded.Retries != 4 {
		t.Fatalf("decoded %+v", decoded)
	}
}
