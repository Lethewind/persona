package logread

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBoundPreservesNormalizedContentAndBoundsAllFields(t *testing.T) {
	base := proto.Item{ID: "block-1", Seq: 3, Role: "assistant", Kind: proto.KindToolResult, Text: "result"}
	for _, tc := range []struct {
		name     string
		item     proto.Item
		complete bool
	}{
		{"full", base, true},
		{"truncated", func() proto.Item { it := base; it.FullSize = 90000; return it }(), false},
		{"lazy attachment", proto.Item{ID: "image-1", Seq: 4, Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Lazy: true}}, false},
		{"large multibyte output", func() proto.Item { it := base; it.Text = strings.Repeat("界", logwire.MaxItemBytes); return it }(), false},
		{"large tool input", proto.Item{ID: "tool-1", Seq: 5, Kind: proto.KindToolUse, ToolInput: json.RawMessage(`{"value":"` + strings.Repeat("x", logwire.MaxItemBytes) + `"}`)}, false},
		{"large nested metadata", func() proto.Item {
			it := base
			it.Source = &proto.MessageSource{Kind: "conversation", Title: strings.Repeat("x", logwire.MaxItemBytes)}
			return it
		}(), false},
		{"escaped previews and metadata", func() proto.Item {
			it := base
			escaped := strings.Repeat("\x00", 512)
			it.Text = strings.Repeat("\x00", logwire.MaxItemBytes)
			it.ToolName = strings.Repeat("\x00", 256)
			it.ToolUseID, it.ClientMsgID, it.From = escaped, escaped, escaped
			it.Source = &proto.MessageSource{Kind: "conversation", ConversationID: escaped, Title: escaped}
			it.Injected = &proto.Injected{Kind: "context", Title: escaped, Machine: escaped, TodoID: escaped, Line: it.Text}
			return it
		}(), false},
		{"inline attachment", proto.Item{ID: "image-2", Seq: 6, Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Data: strings.Repeat("a", logwire.MaxItemBytes)}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, _ := json.Marshal(tc.item)
			got, err := Bound(tc.item)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(got.Item)
			if err != nil || len(raw) > logwire.MaxItemBytes || got.Complete != tc.complete || got.Item.ID != tc.item.ID || got.Item.Seq != tc.item.Seq || !utf8.ValidString(got.Item.Text) {
				t.Fatalf("bounded bytes=%d complete=%v reference=%s/%d err=%v", len(raw), got.Complete, got.Item.ID, got.Item.Seq, err)
			}
			after, _ := json.Marshal(tc.item)
			if string(before) != string(after) {
				t.Fatal("changed source item")
			}
			if got.Complete && string(raw) != string(before) {
				t.Fatal("changed a complete item")
			}
		})
	}
}

func TestCoverageDoesNotHideMissingRanges(t *testing.T) {
	ranges := MergeRanges(nil, logwire.Range{From: 10, Through: 20})
	ranges = MergeRanges(ranges, logwire.Range{From: 0, Through: 5})
	if Covers(ranges, 0, 20) {
		t.Fatal("gap is not covered")
	}
	ranges = MergeRanges(ranges, logwire.Range{From: 5, Through: 10})
	if len(ranges) != 1 || !Covers(ranges, 0, 20) {
		t.Fatalf("adjacent ranges: %+v", ranges)
	}
	ranges = MergeRanges(ranges, logwire.Range{From: 3, Through: 8})
	if len(ranges) != 1 || Covers(ranges, 0, 21) {
		t.Fatalf("overlap: %+v", ranges)
	}
	if !Covers(MergeRanges(nil, logwire.Range{From: 0, Through: 0}), 0, 0) {
		t.Fatal("successful empty history lost")
	}
}

// These are the bytes stored in the payload column, before any projection.
func TestHistoryPayloadGoldens(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		complete      bool
	}{
		{"legacy", `{"id":"line1#0","seq":1,"role":"user","kind":"text","text":"first"}`, true},
		{"withdrawn", `{"id":"u","seq":2,"ts":"2026-01-02T03:04:05.123456789Z","role":"user","kind":"text","text":"draft","client_msg_id":"c","withdrawn":true}`, true},
		{"injected", `{"id":"s","seq":3,"role":"user","kind":"text","injected":{"level":"info","kind":"system","state":"supervise","line":""},"source":{"kind":"supervision"}}`, true},
		{"tool input", `{"id":"t","seq":4,"role":"assistant","kind":"tool_use","tool_use_id":"call","tool_name":"read","tool_input":{"v":"\u0000\u003c\u0026"}}`, true},
		{"null input", `{"id":"n","seq":5,"role":"assistant","kind":"tool_use","tool_input":null}`, true},
		{"tool result", `{"id":"r","seq":6,"role":"user","kind":"tool_result","tool_use_id":"call","is_error":true,"tool_views":[{"sections":[],"fallback":"failed"}]}`, true},
		{"lazy image", `{"id":"i","seq":7,"role":"user","kind":"image","image":{"mime":"image/png","data":"","lazy":true}}`, false},
		{"fold", `{"id":"f","seq":8,"role":"assistant","kind":"fold","fold":{"items":2,"tools":1,"thoughts":1,"errors":0,"tool_names":null,"until":"0001-01-01T00:00:00Z","through_seq":9,"through_id":"last","changes":[]}}`, false},
		{"stored preview", `{"stored":{"complete":false,"source_bytes":80000,"machine_id":"m","session_id":"s","history":"h","item_id":"p"},"id":"p","seq":10,"role":"assistant","kind":"text","text":"part","full_size":79000}`, false},
		{"visualization", `{"id":"v","seq":11,"role":"assistant","kind":"visualization","visualization":{"path":"chart.html"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var it proto.Item
			if err := json.Unmarshal([]byte(tc.payload), &it); err != nil {
				t.Fatal(err)
			}
			it.RawTextSHA256, it.RawTextTrimmedSHA256 = "private", "trimmed"
			row, err := Bound(it)
			if err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(row.Item)
			if err != nil || string(got) != tc.payload || row.Complete != tc.complete || row.SourceBytes != len(tc.payload) {
				t.Fatalf("payload %s, complete %v, bytes %d, err %v", got, row.Complete, row.SourceBytes, err)
			}
		})
	}
}

func TestBoundPreviewGolden(t *testing.T) {
	text := strings.Repeat("x", 4095)
	it := proto.Item{ID: "a", Seq: 1, Role: "assistant", Kind: "text", Text: text + "界" + strings.Repeat("y", 65536-len(text)-len("界"))}
	row, err := Bound(it)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"a","seq":1,"role":"assistant","kind":"text","text":"` + text + `","full_size":65536}`
	got, err := json.Marshal(row.Item)
	if err != nil || row.Complete || row.SourceBytes != 65536+len(`{"id":"a","seq":1,"role":"assistant","kind":"text","text":""}`) || string(got) != want {
		t.Fatalf("preview bytes %d, complete %v, source bytes %d, err %v", len(got), row.Complete, row.SourceBytes, err)
	}
}

func TestBoundErrors(t *testing.T) {
	for _, it := range []proto.Item{
		{}, {ID: "a"}, {ID: strings.Repeat("x", 513), Seq: 1}, {ID: "a", Seq: 1, Role: strings.Repeat("x", 65)},
		{ID: "a", Seq: 1, Kind: strings.Repeat("x", 65), ToolInput: json.RawMessage("{")},
	} {
		if row, err := Bound(it); err == nil || err.Error() != "invalid conversation item identity" || row.Item.ID != "" {
			t.Fatalf("bad identity returned %+v, %v", row, err)
		}
	}
	_, err := Bound(proto.Item{ID: "a", Seq: 1, ToolInput: json.RawMessage("{")})
	var marshal *json.MarshalerError
	if !errors.As(err, &marshal) || marshal.Err.Error() != "unexpected end of JSON input" {
		t.Fatalf("invalid tool input returned %v", err)
	}
}

func TestBoundPreservesOwnerProvenanceInSkeleton(t *testing.T) {
	// B11: oversized durable user inputs must retain OwnerQuoted, OwnerSubscribed, Push, and ScheduleRunID.
	big := proto.Item{
		ID: "u-big", Seq: 1, Role: "user", Kind: proto.KindText,
		Text: strings.Repeat("q", 70000),
		Source: &proto.MessageSource{
			Kind: proto.SourceConversation, ConversationID: "side-1", Title: "Lead",
			Push: "asked", ScheduleRunID: "run-9", OwnerQuoted: true, OwnerSubscribed: true,
		},
	}
	row, err := Bound(big)
	if err != nil {
		t.Fatalf("Bound: %v", err)
	}
	if row.Complete || row.Item.Source == nil || !row.Item.Source.OwnerQuoted || !row.Item.Source.OwnerSubscribed ||
		row.Item.Source.Push != "asked" || row.Item.Source.ScheduleRunID != "run-9" {
		t.Fatalf("B11: Bound dropped owner provenance on oversized skeleton: complete=%v source=%+v", row.Complete, row.Item.Source)
	}
}
