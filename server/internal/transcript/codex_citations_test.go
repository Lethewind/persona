package transcript

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

const testCitation = "\ue200cite\ue202turn0search0\ue202turn1view2\ue201"

func TestCodexCitationProse(t *testing.T) {
	const (
		entity = "\ue200entity\ue202[\"place\",\"Paris\"]\ue201"
		nav    = "\ue200navlist\ue202Sources\ue202turn3news4\ue201"
		refs   = "\ue200turn2view0\ue202turn3news1\ue201"
	)
	for _, tc := range []struct{ name, input, want string }{
		{"tail", "Done. " + testCitation + " \t", "Done."},
		{"adjacent", "\u4e2d\u6587\u3002 " + testCitation + refs + " " + nav, "\u4e2d\u6587\u3002"},
		{"middle", "See " + entity + " Paris" + testCitation + ".", "See Paris."},
		{"punctuation", "\u7532" + testCitation + "\uff0c\u4e59 " + refs + "\uff01", "\u7532\uff0c\u4e59\uff01"},
		{"newlines", "One  \nTwo " + testCitation + " \r\n\r\nThree" + nav, "One  \nTwo\r\n\r\nThree"},
		{"marker only", testCitation + entity, ""},
		{"code and prose", "~~~txt\n" + nav + "\n~~~\nDone " + testCitation, "~~~txt\n" + nav + "\n~~~\nDone"},
		{"new start", "open \ue200cite\ue202broken " + testCitation, "open \ue200cite\ue202broken"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Meta{Codex: true}
			items := ParseLine(1, []byte(codexAgentMessageLine("a", tc.input)), m)
			if m.LastText != tc.want {
				t.Errorf("preview = %q, want %q", m.LastText, tc.want)
			}
			if tc.want == "" {
				if len(items) != 0 {
					t.Errorf("unexpected empty reply: %+v", items)
				}
			} else if len(items) != 1 || items[0].Text != tc.want || items[0].ID != "a#0" {
				t.Errorf("got %+v, want %q", items, tc.want)
			}
		})
	}
}

func TestCodexCitationExamples(t *testing.T) {
	for _, s := range []string{
		"café \u4e2d\u6587 🙂 turn1view0 \ue000 \ue201 \ue202 " + `\ue200cite\ue202turn0search0\ue201`,
		"\ue200custom\ue202turn1view0\ue201 \ue200citation needed\ue201",
		"\ue200cite\ue202turn0search0",
		"\ue200cite\ue202broken\nnext line\ue201",
		"~~~go\n" + testCitation + "\n~~~",
		"````text\n```\n" + testCitation + "\n````",
		"```\n" + testCitation,
		"> ```\n> " + testCitation + "\n> ```",
		"Example:\n\n    " + testCitation + "\n\t" + testCitation,
		"`" + testCitation + "` or ``a`" + testCitation + "``",
		"`first line\n" + testCitation + "`",
		"\ue200turnip", "\ue200turn4view\ue201", "\ue200turn2view0\ue202words\ue201",
		vizMarker(`{"path":"relative.html"}`),
	} {
		items := ParseLine(1, []byte(codexAgentMessageLine("a", s)), &Meta{Codex: true})
		if len(items) != 1 || items[0].Text != s {
			t.Errorf("changed literal %q: %+v", s, items)
		}
	}
	items := ParseLine(1, []byte(userLine("show "+testCitation)), &Meta{Codex: true})
	if len(items) != 1 || items[0].Text != "show "+testCitation {
		t.Errorf("changed user message: %+v", items)
	}
}

func TestCodexCitationLiveText(t *testing.T) {
	for _, marker := range []string{
		testCitation, "\ue200entity\ue202[\"place\",\"Paris\"]\ue201",
		"\ue200navlist\ue202News\ue202turn9news7\ue201", "\ue200turn0view1\ue202turn4search2\ue201",
	} {
		// session.delta contains the entire response so far, not just the last token.
		preview := "Done. "
		for i, r := range marker {
			preview += string(r)
			if got := CodexLiveText(preview); got != "Done." {
				t.Fatalf("prefix at byte %d of %q: %q", i, marker, got)
			}
		}
		if got := CodexLiveText("Done. " + marker + testCitation + " Next."); got != "Done. Next." {
			t.Errorf("continued preview = %q", got)
		}
	}
	for _, s := range []string{"  ordinary \t", "\ue200other", "~~~\n" + testCitation, vizMarker(`{"path":"/tmp/a.html"}`)} {
		if got := CodexLiveText(s); got != s {
			t.Errorf("preview %q changed to %q", s, got)
		}
	}
}

func TestCodexCitationShare(t *testing.T) {
	rollout := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"thread"}}`,
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn"}}`,
		userLine("Show " + testCitation),
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a","content":[{"type":"Text","text":"Intro."},{"type":"Text","text":"Answer. \ue200ci"},{"type":"Text","text":"te\ue202turn1"},{"type":"output_text","text":"view2\ue201"}]}}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn"}}`,
	}, "\n") + "\n"
	out, err := ProjectShareBytes(t.Context(), []byte(rollout), "source", "incarnation", nil)
	if err != nil || len(out.Messages) != 2 || out.Messages[0].Message.Text != "Show "+testCitation || out.Messages[1].Message.Text != "Intro.\nAnswer." {
		t.Fatalf("share: %+v, %v", out, err)
	}
}

func TestCodexCitationHistoryMutation(t *testing.T) {
	line := `{"type":"history_mutation","payload":{"display_completions":[{"item":{"type":"AgentMessage","id":"a","phase":"commentary","content":[{"type":"Text","text":"Look. \ue200ci"},{"type":"Text","text":"te\ue202turn0view2\ue201"}]}}]}}`
	items := ParseLine(1, []byte(line), &Meta{Codex: true})
	if len(items) != 1 || items[0].Text != "Look." || !items[0].Narration {
		t.Fatalf("split citation: %+v", items)
	}
}

func TestCodexCitationAndVisualization(t *testing.T) {
	s := "Result. " + testCitation + "\n\n" + vizMarker(`{"path":"/tmp/chart.html"}`)
	items := ParseLine(1, []byte(codexAgentMessageLine("a", s)), &Meta{Codex: true})
	if len(items) != 2 || items[0].Text != "Result." || items[1].Kind != proto.KindVisualization ||
		items[1].Visualization == nil || items[1].Visualization.Path != "/tmp/chart.html" {
		t.Fatalf("mixed directives: %+v", items)
	}
}

func TestCodexCitationReplay(t *testing.T) {
	useTempDiskIndex(t, 8<<20)
	body := strings.Repeat("x", pageReplyLen+1) + "."
	line := codexAgentMessageLine("reply", body+" "+testCitation) + "\n"
	split := strings.Index(line, "turn0")
	if split < 0 {
		t.Fatal("missing reference")
	}
	path := writeFile(t, t.TempDir(), nil, line[:split])
	file := NewFile(path)
	if items, err := file.Refresh(); err != nil || len(items) != 0 {
		t.Fatalf("incomplete line: %v, %v", items, err)
	}
	appendRaw(t, path, line[split:])
	for _, f := range []*File{file, NewFile(path)} {
		page, span, err := f.RefreshSpan()
		if err != nil || len(page) != 1 || page[0].FullSize != len(body) || !strings.HasSuffix(span.History, ".items5") {
			t.Fatalf("page = %d items, history = %q, err = %v", len(page), span.History, err)
		}
		full, err := f.Full("reply#0")
		if err != nil || full.Text != body || f.Meta().LastText != body {
			t.Fatalf("expanded text = %d bytes, err = %v", len(full.Text), err)
		}
	}
}
