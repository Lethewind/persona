package echomatch

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestToolResultImageNotMatchedAsUserSend(t *testing.T) {
	now := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)

	toolResultLine := []proto.Item{
		{ID: "tr-1#0", Seq: 5, TS: now, Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_1", Text: "image loaded"},
		{ID: "tr-1#1", Seq: 5, TS: now, Role: "user", Kind: proto.KindImage, ToolUseID: "toolu_1"},
	}
	userImageLine := []proto.Item{
		{ID: "u-img#0", Seq: 6, TS: now, Role: "user", Kind: proto.KindImage},
	}

	t.Run("Lines excludes tool-result image line but keeps user image line", func(t *testing.T) {
		all := append(append([]proto.Item(nil), toolResultLine...), userImageLine...)
		got := Lines(all, "persona")
		if len(got) != 1 || got[0].Key() != "u-img" {
			t.Fatalf("Lines returned %d lines (%+v), want only [u-img]", len(got), got)
		}
	})

	t.Run("Fits rejects tool-result image for pending image-only send", func(t *testing.T) {
		imgSend := NewSend("", "", 1)
		if Fits(imgSend, toolResultLine, nil) {
			t.Fatal("Fits matched a pending image-only send to a tool-result image line")
		}
		if !Fits(imgSend, userImageLine, nil) {
			t.Fatal("Fits rejected a real user image line for a pending image-only send")
		}
	})

	t.Run("SplitSpans ignores tool-result images when matching coalesced sends", func(t *testing.T) {
		coalescedWithToolImage := []proto.Item{
			{ID: "mix#0", Seq: 7, TS: now, Role: "user", Kind: proto.KindText, Text: "first message"},
			{ID: "mix#1", Seq: 7, TS: now, Role: "user", Kind: proto.KindImage, ToolUseID: "toolu_2"},
		}
		sends := []Send{
			NewSend("first message", "", 0),
			NewSend("", "", 1),
		}
		if spans := SplitSpans(coalescedWithToolImage, sends, nil); spans != nil {
			t.Fatalf("SplitSpans matched a tool-result image as a pending image send: %v", spans)
		}

		coalescedUserImages := []proto.Item{
			{ID: "ok#0", Seq: 8, TS: now, Role: "user", Kind: proto.KindText, Text: "first message"},
			{ID: "ok#1", Seq: 8, TS: now, Role: "user", Kind: proto.KindImage},
		}
		spans := SplitSpans(coalescedUserImages, sends, nil)
		if len(spans) != 2 || len(spans[0]) != 1 || spans[0][0] != "ok#0" || len(spans[1]) != 1 || spans[1][0] != "ok#1" {
			t.Fatalf("SplitSpans(real user image) = %v, want [[ok#0] [ok#1]]", spans)
		}
	})

	t.Run("Lines still keeps compact notice and user text", func(t *testing.T) {
		items := []proto.Item{
			{ID: "c1#0", Seq: 1, TS: now, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactNotice},
			{ID: "u1#0", Seq: 2, TS: now, Role: "user", Kind: proto.KindText, Text: "hello"},
		}
		got := Lines(items, "persona")
		if len(got) != 2 {
			t.Fatalf("Lines returned %d lines, want 2", len(got))
		}
	})
}

// The assistant terminal bridge types each image as its own "[Image attached: <path>]" line; the transcript keeps
// that path text as the user line (no image item). Matching must drop only the bridge's own marker form, like the
// other injected chips, while a similar line a person typed stays words.
func TestImageAttachedMarkerIsNotMatchedAsUserWords(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	const marker = "[Image attached: /tmp/persona-tui-123/image-1-0.png]"

	t.Run("text plus one image matches the terminal form", func(t *testing.T) {
		line := []proto.Item{
			{ID: "u#0", Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: marker + "\n\n看看这张图"},
		}
		send := NewSend("看看这张图", "", 1)
		if !Fits(send, line, nil) {
			t.Fatal("Fits rejected the terminal bridge's image marker for a text-plus-image send")
		}
	})

	t.Run("text plus several images matches", func(t *testing.T) {
		line := []proto.Item{
			{ID: "u#0", Seq: 1, TS: now, Role: "user", Kind: proto.KindText,
				Text: marker + "\n\n[Image attached: /tmp/persona-tui-123/image-1-1.jpg]\n\n两张都看看"},
		}
		send := NewSend("两张都看看", "", 2)
		if !Fits(send, line, nil) {
			t.Fatal("Fits rejected a message with two terminal image markers")
		}
	})

	t.Run("image-only send matches marker-only text", func(t *testing.T) {
		line := []proto.Item{
			{ID: "u#0", Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: marker},
		}
		if !Fits(NewSend("", "", 1), line, nil) {
			t.Fatal("Fits rejected an image-only terminal send")
		}
	})

	t.Run("user-typed similar text is not stripped", func(t *testing.T) {
		// The bridge only writes its own temp-directory/image-N-I form; a person quoting a similar note keeps its
		// words, so an image-only send must not claim that text line.
		line := []proto.Item{
			{ID: "u#0", Seq: 1, TS: now, Role: "user", Kind: proto.KindText,
				Text: "[Image attached: 截图.png] 是我自己打的字"},
		}
		if Fits(NewSend("", "", 1), line, nil) {
			t.Fatal("Fits matched an image-only send to a user-typed similar note")
		}
		if !Fits(NewSend("[Image attached: 截图.png] 是我自己打的字", "", 0), line, nil) {
			t.Fatal("Fits rejected the user's own similar text as a text send")
		}
	})

	t.Run("same words still fit each identical send", func(t *testing.T) {
		// Ordering and one-line-one-send claiming live in the node's echoLog; the matcher itself must accept the
		// marker form for both identical sends.
		line := []proto.Item{
			{ID: "u#0", Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: marker + "\n\n继续"},
		}
		send := NewSend("继续", "", 1)
		if !Fits(send, line, nil) {
			t.Fatal("Fits rejected the marker form of a repeated short message")
		}
	})

	t.Run("parsed transcript line from the terminal bridge", func(t *testing.T) {
		// The real transcript stores the bridge's string content as one text item, without an image item.
		line := `{"type":"user","uuid":"u1","timestamp":"2026-12-24T09:00:01Z","message":{"role":"user","content":"` +
			marker + `\n\n看看这张图"}}`
		var meta transcript.Meta
		items := transcript.ParseLine(1, []byte(line), &meta)
		if len(items) != 1 || items[0].Kind != proto.KindText {
			t.Fatalf("want one text item, got %+v", items)
		}
		if !Fits(NewSend("看看这张图", "", 1), items, nil) {
			t.Fatal("Fits rejected the parsed terminal transcript line")
		}
	})
}

func TestSplitSpansCountsTUIImageMarkers(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	const (
		mark1 = "[Image attached: /tmp/persona-tui-123/image-1-0.png]"
		mark2 = "[Image attached: /tmp/persona-tui-123/image-2-0.jpg]"
	)
	textItem := func(id, text string) proto.Item {
		return proto.Item{ID: id, Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: text}
	}
	imageItem := func(id string) proto.Item {
		return proto.Item{ID: id, Seq: 1, TS: now, Role: "user", Kind: proto.KindImage}
	}

	t.Run("two image-only sends coalesced into one line", func(t *testing.T) {
		items := []proto.Item{textItem("co#0", mark1), textItem("co#1", mark2)}
		sends := []Send{NewSend("", "", 1), NewSend("", "", 1)}
		spans := SplitSpans(items, sends, nil)
		if len(spans) != 2 || len(spans[0]) != 1 || spans[0][0] != "co#0" ||
			len(spans[1]) != 1 || spans[1][0] != "co#1" {
			t.Fatalf("SplitSpans = %v, want [[co#0] [co#1]]", spans)
		}
	})

	t.Run("text-plus-image then text-only", func(t *testing.T) {
		items := []proto.Item{textItem("mix#0", mark1+"\n\n看看这张"), textItem("mix#1", "继续")}
		sends := []Send{NewSend("看看这张", "", 1), NewSend("继续", "", 0)}
		spans := SplitSpans(items, sends, nil)
		if len(spans) != 2 || spans[0][0] != "mix#0" || spans[1][0] != "mix#1" {
			t.Fatalf("SplitSpans = %v, want [[mix#0] [mix#1]]", spans)
		}
	})

	t.Run("one send carrying several markers", func(t *testing.T) {
		items := []proto.Item{
			textItem("many#0", mark1+"\n\n"+mark2+"\n\n两张都看"),
			textItem("many#1", "下一条"),
		}
		sends := []Send{NewSend("两张都看", "", 2), NewSend("下一条", "", 0)}
		spans := SplitSpans(items, sends, nil)
		if len(spans) != 2 || spans[0][0] != "many#0" || spans[1][0] != "many#1" {
			t.Fatalf("SplitSpans = %v, want [[many#0] [many#1]]", spans)
		}
	})

	t.Run("marker text mixed with native image items", func(t *testing.T) {
		items := []proto.Item{
			textItem("mix2#0", mark1+"\n\n看看"),
			imageItem("mix2#1"),
			textItem("mix2#2", "继续"),
		}
		sends := []Send{NewSend("看看", "", 2), NewSend("继续", "", 0)}
		spans := SplitSpans(items, sends, nil)
		if len(spans) != 2 || len(spans[0]) != 2 || spans[0][0] != "mix2#0" || spans[0][1] != "mix2#1" ||
			len(spans[1]) != 1 || spans[1][0] != "mix2#2" {
			t.Fatalf("SplitSpans = %v, want [[mix2#0 mix2#1] [mix2#2]]", spans)
		}
	})

	t.Run("user-typed similar text is not counted as an image", func(t *testing.T) {
		items := []proto.Item{
			textItem("typed#0", "[Image attached: 截图.png] 是我自己打的字"),
			textItem("typed#1", "第二句"),
		}
		// An image-only send must not claim a hand-typed marker-like note, and the text send still splits by words.
		if spans := SplitSpans(items, []Send{NewSend("", "", 1), NewSend("第二句", "", 0)}, nil); spans != nil {
			t.Fatalf("SplitSpans matched a user-typed marker as an image send: %v", spans)
		}
		spans := SplitSpans(items, []Send{
			NewSend("[Image attached: 截图.png] 是我自己打的字", "", 0),
			NewSend("第二句", "", 0),
		}, nil)
		if len(spans) != 2 || spans[0][0] != "typed#0" || spans[1][0] != "typed#1" {
			t.Fatalf("SplitSpans = %v, want the two text sends split", spans)
		}
	})

	t.Run("terminal delivery marker appended by the queue journal", func(t *testing.T) {
		// PR #40556 appends an attribute-free <persona-context> delivery block; StripSnapshot removes it from words.
		delivery := "\n\n<persona-context>\nPersona delivery reference: 0123456789abcdef\n</persona-context>"
		items := []proto.Item{textItem("del#0", mark1+delivery), textItem("del#1", mark2+delivery)}
		sends := []Send{NewSend("", "", 1), NewSend("", "", 1)}
		spans := SplitSpans(items, sends, nil)
		if len(spans) != 2 || spans[0][0] != "del#0" || spans[1][0] != "del#1" {
			t.Fatalf("SplitSpans = %v, want both image sends split with delivery markers", spans)
		}
	})
}

func TestDecoratedSlashAndPlanModeAndClipNoteMatching(t *testing.T) {
	now := time.Date(2026, 12, 27, 2, 30, 0, 0, time.UTC)
	const tuiMark = "[Image attached: /tmp/persona-tui-456/image-1-0.png]"
	textItem := func(id, text string) proto.Item {
		return proto.Item{ID: id, Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: text}
	}

	t.Run("Fits matches /plan prompt preceded by image marker or system-reminder", func(t *testing.T) {
		cases := []struct {
			name string
			text string
			imgs int
		}{
			{"tui-image-before-plan", tuiMark + "\n\n/plan investigate login timeout", 1},
			{"system-reminder-before-plan", "<system-reminder>hook context</system-reminder>\n/plan investigate login timeout", 0},
		}
		for _, tc := range cases {
			line := []proto.Item{textItem("p#0", tc.text)}
			if !Fits(NewSend("investigate login timeout", "", tc.imgs), line, nil) {
				t.Errorf("%s: Fits rejected decorated /plan prompt", tc.name)
			}
		}
		// Must not strip "/planner" as "/plan".
		if Fits(NewSend("ner investigate", "", 0), []proto.Item{textItem("p#1", "<system-reminder>x</system-reminder>\n/planner investigate")}, nil) {
			t.Error("Fits falsely matched /planner as /plan")
		}
	})

	t.Run("Fits matches bare slash command preceded by system-reminder", func(t *testing.T) {
		line := []proto.Item{textItem("s#0", "<system-reminder>hook</system-reminder>\n/status verbose")}
		if !Fits(NewSend("/status", "", 0), line, nil) {
			t.Fatal("Fits rejected bare slash command preceded by system-reminder")
		}
	})

	t.Run("SplitSpans splits coalesced Antigravity /plan sends", func(t *testing.T) {
		items := []proto.Item{
			textItem("co#0", tuiMark+"\n\n/plan check the failing test"),
			textItem("co#1", "/plan summarize the diff"),
		}
		sends := []Send{
			NewSend("check the failing test", "", 1),
			NewSend("summarize the diff", "", 0),
		}
		spans := SplitSpans(items, sends, nil)
		if len(spans) != 2 || len(spans[0]) != 1 || spans[0][0] != "co#0" || len(spans[1]) != 1 || spans[1][0] != "co#1" {
			t.Fatalf("SplitSpans(/plan) = %v, want [[co#0] [co#1]]", spans)
		}
	})

	t.Run("SplitSpans handles page-clipped clipNoteStart items without FullSize", func(t *testing.T) {
		longSent := "investigate why the cache refresh fails after restart"
		items := []proto.Item{
			textItem("clip#0", "investigate why the cache"+clipNoteStart+" 28 bytes）"),
			textItem("clip#1", "then run tests"),
		}
		sends := []Send{
			NewSend(longSent, "", 0),
			NewSend("then run tests", "", 0),
		}
		spans := SplitSpans(items, sends, nil)
		if len(spans) != 2 || len(spans[0]) != 1 || spans[0][0] != "clip#0" || len(spans[1]) != 1 || spans[1][0] != "clip#1" {
			t.Fatalf("SplitSpans(clipNoteStart) = %v, want [[clip#0] [clip#1]]", spans)
		}
	})
}

func TestEchoWordsIgnoreInterject(t *testing.T) {
	text := prompts.RenderInterject(prompts.Interject{Background: false}) + "Inspect the test diagram."
	if got := string(Words(text)); got != "Inspectthetestdiagram." {
		t.Fatalf("raw runtime input includes model instructions in echo words: %q", got)
	}
	if got := Clip(text); got != "Inspect the test diagram." {
		t.Fatalf("saved echo record includes model instructions: %q", got)
	}
	const picked = `<persona-context kind="context" title="Notes">keep this source</persona-context>`
	if !strings.Contains(Clip(picked), "keep this source") {
		t.Fatal("ordinary picked context was removed from the echo record")
	}
}
