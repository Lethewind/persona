package history

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestHistoryImageAllowed(t *testing.T) {
	maxBuf := make([]byte, ArchiveMediaMost)
	overBuf := make([]byte, ArchiveMediaMost+1)

	cases := []struct {
		name  string
		media Media
		want  bool
	}{
		{name: "nil data", media: Media{Mime: "image/png"}, want: false},
		{name: "empty data", media: Media{Mime: "image/png", Data: []byte{}}, want: false},
		{name: "small png", media: Media{Mime: "image/png", Data: []byte{1}}, want: true},
		{name: "uppercase mime", media: Media{Mime: "IMAGE/JPEG", Data: []byte{1, 2}}, want: true},
		{name: "mixed case with parameter", media: Media{Mime: "Image/WebP; charset=binary", Data: []byte{1}}, want: true},
		{name: "exact max size", media: Media{Mime: "image/gif", Data: maxBuf}, want: true},
		{name: "one byte over max size", media: Media{Mime: "image/gif", Data: overBuf}, want: false},
		{name: "leading whitespace mime rejected", media: Media{Mime: " image/png", Data: []byte{1}}, want: false},
		{name: "non-image mime rejected", media: Media{Mime: "application/pdf", Data: []byte{1}}, want: false},
		{name: "empty mime rejected", media: Media{Mime: "", Data: []byte{1}}, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HistoryImageAllowed(tc.media); got != tc.want {
				t.Fatalf("HistoryImageAllowed(%q, len=%d) = %v, want %v", tc.media.Mime, len(tc.media.Data), got, tc.want)
			}
		})
	}
}

func TestArchiveDecisionsAndMessageJSON(t *testing.T) {
	at := time.Date(2026, 12, 8, 10, 30, 0, 0, time.UTC)

	src := ArchiveSource{
		ID:                  "conn-1",
		FenceVersion:        2,
		PollMS:              30_000,
		Sources:             []string{"sub-a", "sub-b"},
		Media:               true,
		History:             true,
		HistoryAnchors:      true,
		HistoryLocalAnchors: true,
		HistoryPageLimit:    120,
		HistoryFill:         "local",
	}
	roundTripArchiveJSON(t, src)

	minSrcRaw, err := json.Marshal(ArchiveSource{ID: "conn-min"})
	if err != nil || string(minSrcRaw) != `{"id":"conn-min"}` {
		t.Fatalf("minimal ArchiveSource = %s (%v)", minSrcRaw, err)
	}

	roundTripArchiveJSON(t, KBHistoryWidening{Changed: true, Count: 3, Unlisted: true})
	roundTripArchiveJSON(t, KBHistoryStop{
		At:     at,
		Code:   "source_stop",
		Args:   map[string]string{"source": "conn-1", "reason": "auth"},
		Text:   "sign in again",
		By:     "driver",
		Source: "conn-1",
	})
	minStopRaw, err := json.Marshal(KBHistoryStop{})
	if err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{"at", "code", "args", "text", "by", "source"} {
		if strings.Contains(string(minStopRaw), `"`+omitted+`"`) {
			t.Fatalf("empty KBHistoryStop unexpectedly serialized %q: %s", omitted, minStopRaw)
		}
	}

	minMsgRaw, err := json.Marshal(SourceMessage{
		ID:        "msg-min",
		Reactions: []SourceReaction{{Key: "ok", Operators: []ReactionOperator{{UserID: "u-1"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(minMsgRaw), `"at"`) {
		t.Fatalf("zero timestamps unexpectedly serialized in SourceMessage/ReactionOperator: %s", minMsgRaw)
	}
	if strings.Contains(string(minMsgRaw), "0001-01-01") {
		t.Fatalf("year-1 zero timestamp leaked in SourceMessage: %s", minMsgRaw)
	}
	var decodedMinMsg SourceMessage
	if err := json.Unmarshal(minMsgRaw, &decodedMinMsg); err != nil {
		t.Fatal(err)
	}
	if !decodedMinMsg.At.IsZero() || !decodedMinMsg.Reactions[0].Operators[0].At.IsZero() {
		t.Fatalf("decoded omitted timestamps must remain zero: %+v", decodedMinMsg)
	}

	msg := SourceMessage{
		ID:            "msg-1",
		Position:      "101",
		SenderID:      "u-1",
		SenderName:    "Bob",
		SenderType:    SourceSenderAgent,
		Mine:          false,
		Mentioned:     true,
		MentionedAll:  true,
		Type:          "TEXT",
		Text:          "hello @all",
		At:            at,
		Media:         []string{"att/1.png"},
		SenderHandles: []Handle{{Kind: "email", Value: "bob@example.com"}},
		Reactions: []SourceReaction{{
			Key:   "thumbs_up",
			Label: "Thumbs Up",
			Count: 2,
			Mine:  true,
			Operators: []ReactionOperator{{
				UserID:   "u-2",
				UserName: "Alice",
				At:       at,
			}},
		}},
		ReactionsUpdated: true,
	}
	roundTripArchiveJSON(t, msg)

	// Unknown SourceSenderType values decode and re-encode unchanged.
	var unknownSender SourceMessage
	if err := json.Unmarshal([]byte(`{"id":"m2","sender_type":"service_account"}`), &unknownSender); err != nil {
		t.Fatal(err)
	}
	if unknownSender.SenderType != SourceSenderType("service_account") {
		t.Fatalf("unknown sender type = %q", unknownSender.SenderType)
	}
	if SourceSenderUser != "user" || SourceSenderBot != "bot" || SourceSenderAgent != "agent" {
		t.Fatal("unexpected SourceSenderType constant")
	}
}

func TestKBHistoryMediaAndHelpers(t *testing.T) {
	if !KBHistoryMediaUnset.Allows() || !KBHistoryMediaOn.Allows() || KBHistoryMediaOff.Allows() {
		t.Fatal("unexpected KBHistoryMedia.Allows result")
	}
	if !KBHistoryMedia("future").Allows() {
		t.Fatal("non-off KBHistoryMedia must fail open")
	}

	for _, tc := range []struct {
		m       KBHistoryMedia
		want    string
		wantErr bool
	}{
		{KBHistoryMediaOn, "true", false},
		{KBHistoryMediaOff, "false", false},
		{KBHistoryMediaUnset, "null", false},
		{KBHistoryMedia("invalid"), "", true},
	} {
		raw, err := json.Marshal(tc.m)
		if (err != nil) != tc.wantErr {
			t.Fatalf("Marshal(%q) err=%v, wantErr=%v", tc.m, err, tc.wantErr)
		}
		if !tc.wantErr && string(raw) != tc.want {
			t.Fatalf("Marshal(%q) = %s, want %s", tc.m, raw, tc.want)
		}
	}

	for _, tc := range []struct {
		raw     string
		want    KBHistoryMedia
		wantErr bool
	}{
		{"true", KBHistoryMediaOn, false},
		{` "on" `, KBHistoryMediaOn, false},
		{"false", KBHistoryMediaOff, false},
		{`"off"`, KBHistoryMediaOff, false},
		{"null", KBHistoryMediaUnset, false},
		{`"yes"`, "", true},
		{"1", "", true},
	} {
		var m KBHistoryMedia
		err := json.Unmarshal([]byte(tc.raw), &m)
		if (err != nil) != tc.wantErr {
			t.Fatalf("Unmarshal(%s) err=%v, wantErr=%v", tc.raw, err, tc.wantErr)
		}
		if !tc.wantErr && m != tc.want {
			t.Fatalf("Unmarshal(%s) = %q, want %q", tc.raw, m, tc.want)
		}
	}

	var nilHist *KBHistory
	if nilHist.On() {
		t.Fatal("nil KBHistory.On() = true, want false")
	}
	if _, ok := nilHist.Source("a"); ok {
		t.Fatal("nil KBHistory.Source() found entry")
	}

	h := &KBHistory{Enabled: true, Sources: []KBHistorySource{{Name: "alpha", PageLimit: 25}}}
	if !h.On() {
		t.Fatal("enabled KBHistory.On() = false")
	}
	if src, ok := h.Source("alpha"); !ok || src.PageLimit != 25 {
		t.Fatalf("Source(alpha) = %+v, %v", src, ok)
	}
	if _, ok := h.Source("missing"); ok {
		t.Fatal("Source(missing) unexpectedly found")
	}

	tr, fa := true, false
	if !(KBHistorySource{}).SearchIndexNeeded() {
		t.Fatal("nil NeedsSearchIndex should default to true")
	}
	if !(KBHistorySource{NeedsSearchIndex: &tr}).SearchIndexNeeded() {
		t.Fatal("true NeedsSearchIndex should return true")
	}
	if (KBHistorySource{NeedsSearchIndex: &fa}).SearchIndexNeeded() {
		t.Fatal("false NeedsSearchIndex should return false")
	}
}

func TestKBRangeJSON(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		want    KBRange
		wantErr bool
	}{
		{"0", KBRange{0, 0}, false},
		{"3.5", KBRange{3.5, 3.5}, false},
		{"[1, 4.5]", KBRange{1, 4.5}, false},
		{"[2, 2]", KBRange{2, 2}, false},
		{"-1", KBRange{}, true},
		{"[-1, 2]", KBRange{}, true},
		{"[5, 2]", KBRange{}, true},
		{"[1]", KBRange{}, true},
		{"[1, 2, 3]", KBRange{}, true},
		{`"bad"`, KBRange{}, true},
	} {
		var r KBRange
		err := json.Unmarshal([]byte(tc.raw), &r)
		if (err != nil) != tc.wantErr {
			t.Fatalf("Unmarshal(%s) err=%v, wantErr=%v", tc.raw, err, tc.wantErr)
		}
		if !tc.wantErr && r != tc.want {
			t.Fatalf("Unmarshal(%s) = %v, want %v", tc.raw, r, tc.want)
		}
	}

	raw, err := json.Marshal(KBRange{1.5, 3})
	if err != nil || string(raw) != `[1.5,3]` {
		t.Fatalf("Marshal(KBRange) = %s (%v), want [1.5,3]", raw, err)
	}
}

func TestKBHistoryOrderAndValidation(t *testing.T) {
	// Source key order is preserved, duplicate keys update in place, and empty keys are ignored.
	input := `{
		"enabled": true,
		"sources": {
			"zeta": {"profile": "standard", "media": "on", "interval_seconds": [2, 5]},
			"": {"page_limit": 10},
			"alpha": {"profile": "careful", "media": false, "quiet_hours": 2, "slow_floor_ms": 500},
			"zeta": {"profile": "local", "page_limit": 40, "very_slow_ms": 60000, "slow_floor_ms": 60000, "slow_factor": 2.5}
		}
	}`
	var cfg KBHistory
	if err := json.Unmarshal([]byte(input), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled || len(cfg.Sources) != 2 {
		t.Fatalf("unexpected decoded config: %+v", cfg)
	}
	if cfg.Sources[0].Name != "zeta" || cfg.Sources[0].Profile != "local" || cfg.Sources[0].PageLimit != 40 || cfg.Sources[0].SlowFactor != 2.5 {
		t.Fatalf("first source = %+v", cfg.Sources[0])
	}
	if cfg.Sources[1].Name != "alpha" || cfg.Sources[1].Media != KBHistoryMediaOff || cfg.Sources[1].QuietHours == nil || *cfg.Sources[1].QuietHours != (KBRange{2, 2}) {
		t.Fatalf("second source = %+v", cfg.Sources[1])
	}

	// MarshalJSON preserves declared order and encodes media as legacy booleans.
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Index(s, `"zeta":`) < 0 || strings.Index(s, `"alpha":`) < 0 || strings.Index(s, `"zeta":`) > strings.Index(s, `"alpha":`) {
		t.Fatalf("MarshalJSON did not preserve source order: %s", s)
	}
	if !strings.Contains(s, `"media":false`) {
		t.Fatalf("expected boolean media in JSON: %s", s)
	}

	// Empty config marshals to {} and null sources decodes cleanly.
	if empty, err := json.Marshal(KBHistory{}); err != nil || string(empty) != `{}` {
		t.Fatalf("empty KBHistory = %s (%v)", empty, err)
	}
	var nullSources KBHistory
	if err := json.Unmarshal([]byte(`{"enabled":true,"sources":null}`), &nullSources); err != nil || !nullSources.Enabled || nullSources.Sources != nil {
		t.Fatalf("null sources = %+v (%v)", nullSources, err)
	}

	// Invalid media propagates error from KBHistory.MarshalJSON.
	if _, err := json.Marshal(KBHistory{Sources: []KBHistorySource{{Name: "bad", Media: KBHistoryMedia("bogus")}}}); err == nil {
		t.Fatal("expected error marshaling invalid KBHistoryMedia")
	}

	// Validation rules reject out-of-range settings and non-object sources.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"sources array", `{"sources":[]}`},
		{"very_slow_ms negative", `{"sources":{"a":{"very_slow_ms":-1}}}`},
		{"very_slow_ms over max", `{"sources":{"a":{"very_slow_ms":60001}}}`},
		{"slow_floor_ms negative", `{"sources":{"a":{"slow_floor_ms":-1}}}`},
		{"slow_floor_ms over max", `{"sources":{"a":{"slow_floor_ms":60001}}}`},
		{"slow_floor_ms exceeds very_slow_ms", `{"sources":{"a":{"very_slow_ms":1000,"slow_floor_ms":1001}}}`},
		{"slow_factor negative", `{"sources":{"a":{"slow_factor":-0.1}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h KBHistory
			if err := json.Unmarshal([]byte(tc.raw), &h); err == nil {
				t.Fatalf("expected error for %s, got %+v", tc.raw, h)
			}
		})
	}
}

func roundTripArchiveJSON[T any](t *testing.T, v T) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("Marshal(%T): %v", v, err)
	}
	var back T
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("Unmarshal(%T): %v", v, err)
	}
	if !reflect.DeepEqual(back, v) {
		t.Fatalf("round-trip %T mismatch:\n got %+v\nwant %+v", v, back, v)
	}
}
