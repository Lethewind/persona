package kbwire

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// An item's signals cross the wire under "signals" and are left out when there are none.
func TestItemSignalsOnTheWire(t *testing.T) {
	at := time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		it   Item
		want string // the signals key's JSON, "" when absent
	}{
		{Item{Kind: "docs", ID: "d1", Title: "Example doc", Seen: at, Signals: []string{SignalCommentMentions, SignalViewed}},
			`["comment_mentions","viewed"]`},
		{Item{Kind: "docs", ID: "d2", Title: "Example doc", At: at, Seen: at}, ""},
	} {
		raw, err := json.Marshal(c.it)
		if err != nil {
			t.Fatal(err)
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(raw, &keys); err != nil {
			t.Fatal(err)
		}
		if got := string(keys["signals"]); got != c.want {
			t.Errorf("%s: signals on the wire %q, want %q", raw, got, c.want)
		}
		var back Item
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(back, c.it) {
			t.Errorf("back from the wire: %+v, want %+v", back, c.it)
		}
	}
}

// Signals lists each signal constant once.
func TestSignalsAreDistinct(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range Signals {
		if s == "" || seen[s] {
			t.Fatalf("signal %q empty or twice in %v", s, Signals)
		}
		seen[s] = true
	}
	if len(Signals) != 4 {
		t.Fatalf("Signals = %v, want mentions, comment_mentions, authored, viewed", Signals)
	}
}

// A chat's flags cross the wire and are left out when false.
func TestSourceChatFlagsOnTheWire(t *testing.T) {
	at := time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC)
	c := SourceChat{ID: "c1", Name: "Example team", Kind: "group", Bot: true, Muted: true, Collapsed: true, Done: true, UpdatedAt: at}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"id":"c1","name":"Example team","kind":"group","bot":true,"muted":true,"collapsed":true,"done":true,"updated_at":"2026-11-04T08:00:00Z"}`; string(raw) != want {
		t.Fatalf("got %s\nwant %s", raw, want)
	}
	// The bot flag decodes back (daily batches carry it exactly as history chats do).
	var back SourceChat
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Bot || back.Kind != "group" {
		t.Fatalf("round trip lost bot/kind: %+v", back)
	}
	raw, _ = json.Marshal(SourceChat{ID: "c2", Name: "Example A", Kind: "official", UpdatedAt: at})
	if want := `{"id":"c2","name":"Example A","kind":"official","updated_at":"2026-11-04T08:00:00Z"}`; string(raw) != want {
		t.Fatalf("got %s\nwant %s", raw, want)
	}
}

func TestBodyFieldsRollingUpgrade(t *testing.T) {
	var item Item
	if err := json.Unmarshal([]byte(`{"id":"doc","body_state":"pending_sync","body_bytes":4,"future":true}`), &item); err != nil || item.BodyState != "pending_sync" || item.BodyBytes != 4 {
		t.Fatal(item, err)
	}
	raw, err := json.Marshal(item)
	var old struct {
		ID string `json:"id"`
	}
	if err != nil || json.Unmarshal(raw, &old) != nil || old.ID != "doc" {
		t.Fatal(string(raw), err)
	}
}

func TestOptionalTimestampsOmitZeroAndRoundTrip(t *testing.T) {
	ts := time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC)

	// Zero optional timestamps must be omitted on SourceRef, SourceChat, and RetainProgress.
	// Note: Item.At stays aligned with kb.Item.At (server/internal/kb/store.go) via TestItemMatchesTheContract.
	zeroItemRaw, err := json.Marshal(Item{
		Kind:    "docs",
		ID:      "d-zero",
		Title:   "Zero",
		Seen:    ts,
		Sources: []SourceRef{{Channel: "feishu"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var itemKeys map[string]json.RawMessage
	if err := json.Unmarshal(zeroItemRaw, &itemKeys); err != nil {
		t.Fatal(err)
	}
	var zeroRefs []map[string]json.RawMessage
	if err := json.Unmarshal(itemKeys["sources"], &zeroRefs); err != nil {
		t.Fatal(err)
	}
	if _, ok := zeroRefs[0]["seen_at"]; ok {
		t.Fatalf("zero SourceRef.SeenAt serialized: %s", zeroItemRaw)
	}

	zeroChatRaw, err := json.Marshal(SourceChat{ID: "c-zero", Name: "Zero", Kind: "group"})
	if err != nil {
		t.Fatal(err)
	}
	var chatKeys map[string]json.RawMessage
	if err := json.Unmarshal(zeroChatRaw, &chatKeys); err != nil {
		t.Fatal(err)
	}
	if _, ok := chatKeys["updated_at"]; ok {
		t.Fatalf("zero SourceChat.UpdatedAt serialized: %s", zeroChatRaw)
	}

	zeroProgressRaw, err := json.Marshal(RetainProgress{EventID: "ev-1", NextRef: 1})
	if err != nil {
		t.Fatal(err)
	}
	var progKeys map[string]json.RawMessage
	if err := json.Unmarshal(zeroProgressRaw, &progKeys); err != nil {
		t.Fatal(err)
	}
	if _, ok := progKeys["retry_at"]; ok {
		t.Fatalf("zero RetainProgress.RetryAt serialized: %s", zeroProgressRaw)
	}

	// Non-zero optional timestamps round-trip byte-compatibly.
	fullItem := Item{
		Kind:    "docs",
		ID:      "d-full",
		Title:   "Full",
		Seen:    ts,
		Sources: []SourceRef{{Channel: "feishu", SeenAt: ts}},
	}
	fullItemRaw, err := json.Marshal(fullItem)
	if err != nil {
		t.Fatal(err)
	}
	var fullItemBack Item
	if err := json.Unmarshal(fullItemRaw, &fullItemBack); err != nil {
		t.Fatal(err)
	}
	if !fullItemBack.Sources[0].SeenAt.Equal(ts) {
		t.Fatalf("SourceRef.SeenAt non-zero round-trip mismatch: %+v", fullItemBack)
	}

	fullProg := RetainProgress{EventID: "ev-2", NextRef: 2, RetryAt: ts}
	fullProgRaw, err := json.Marshal(fullProg)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"event_id":"ev-2","next_ref":2,"retry_at":"2026-11-04T08:00:00Z"}`; string(fullProgRaw) != want {
		t.Fatalf("RetainProgress = %s, want %s", fullProgRaw, want)
	}
	var fullProgBack RetainProgress
	if err := json.Unmarshal(fullProgRaw, &fullProgBack); err != nil {
		t.Fatal(err)
	}
	if !fullProgBack.RetryAt.Equal(ts) {
		t.Fatalf("RetainProgress.RetryAt round-trip = %v, want %v", fullProgBack.RetryAt, ts)
	}
}
