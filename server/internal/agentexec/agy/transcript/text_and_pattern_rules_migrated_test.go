package transcript_test

// Migrated from server/internal/node/agytranscript_test.go and
// agyusage_scale_test.go (#33387, W10-1c2): pure user/assistant text cleaning,
// local file-link normalization and task-pattern gate checks. The rules are
// already exported by compat, agentexec/agy/agyfulltext,
// agentexec/agy/filelinks and agentexec/agy. Assertions are preserved verbatim;
// only root aliases resolve to their exported domain symbols.

import (
	"slices"
	"testing"
	"time"

	agy "github.com/nwverse/persona/server/internal/agentexec/agy"
	agyfulltext "github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/agentexec/agy/filelinks"
	transcript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/compat"
)

func TestAgyUserText(t *testing.T) {
	if got := compat.CleanAgyUserText("<USER_REQUEST>\nCheckContent of persona-context:///snapshot.txt:\n<persona-context>\nsnap\n</persona-context>\n</USER_REQUEST>"); got != "Check" {
		t.Fatalf("agyUserText() = %q, want %q", got, "Check")
	}
}

// Match the companion's projection using a synthetic native first USER_INPUT record.
func TestAgyUserTextPreservesAttributedQuoteWithLiteralContextTag(t *testing.T) {
	legacy := compat.ContextNames()[0]
	snapshot := "<persona-context>\n- 现在：2026-11-27 12:29\n</persona-context>\n\n"
	for _, quote := range []string{
		"<" + legacy + ` kind="quote" title="Persona" url="" msg="m1">` + "\n正文含 <" + legacy + "> 标签\n</" + legacy + ">\n\n修",
		`<persona-context kind="quote" title="Persona" url="" msg="m1">` + "\n正文含 <persona-context> 标签\n</persona-context>\n\n修",
		`<persona-context kind="quote" title="Persona" url="" msg="m1">` + "\n正文含 &lt;persona-context> 和 &lt;/persona-context>\n</persona-context>\n\n修",
	} {
		if got := compat.CleanAgyUserText(snapshot + quote); got != quote {
			t.Errorf("agyUserText = %q, want %q", got, quote)
		}
	}
}

func TestAgyAssistantTextNormalizesLocalFileLinks(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"unix_file_link", "See [notes.md](file:///work/repo/notes.md).", "See [notes.md](/work/repo/notes.md)."},
		{"line_fragment", "Check [app.go](file:///work/repo/app.go#L10-L20).", "Check [app.go](/work/repo/app.go#L10-L20)."},
		{"localhost", "[doc](file://localhost/work/repo/doc.md)", "[doc](/work/repo/doc.md)"},
		{"uppercase_and_spaces", "[a](FILE:///work/My%20Notes/a.md)", "[a](/work/My%20Notes/a.md)"},
		{"angle_brackets", `[a](<file:///work/My Notes/a.md> "title")`, `[a](</work/My Notes/a.md> "title")`},
		{"balanced_parens", `[p](file:///work/photo(1).png "shot")`, `[p](/work/photo(1).png "shot")`},
		{"image", "![chart](file:///work/repo/chart.png)", "![chart](/work/repo/chart.png)"},
		{"windows_drive", "[win](file:///C:/work/notes.md#L5)", "[win](C:/work/notes.md#L5)"},
		{"windows_encoded_colon", "[win](file:///c%3A/work/notes.md)", "[win](c:/work/notes.md)"},
		{"ref_def", `[ref]: file:///work/repo/notes.txt "Ref"`, `[ref]: /work/repo/notes.txt "Ref"`},
		{"list_continuation", "- item\n    [notes](file:///work/notes.md)", "- item\n    [notes](/work/notes.md)"},
		{"inline_code", "Use `[notes](file:///work/notes.md)` literally.", "Use `[notes](file:///work/notes.md)` literally."},
		{"fenced_code", "```md\n[notes](file:///work/notes.md)\n```\n[live](file:///work/live.md)", "```md\n[notes](file:///work/notes.md)\n```\n[live](/work/live.md)"},
		{"indented_code", "Example:\n\n    [notes](file:///work/notes.md)\n\n[live](file:///work/live.md)", "Example:\n\n    [notes](file:///work/notes.md)\n\n[live](/work/live.md)"},
		{"remote_host", "[r](file://other-host/share/notes.md)", "[r](file://other-host/share/notes.md)"},
		{"unc_double_slash", "[u](file:////server/share/notes.md)", "[u](file:////server/share/notes.md)"},
		{"hub_route", "[api](file:///api/v1/sessions)", "[api](file:///api/v1/sessions)"},
		{"query_string", "[q](file:///work/notes.md?x=1)", "[q](file:///work/notes.md?x=1)"},
		{"nul_byte", "[n](file:///work/notes%00.md)", "[n](file:///work/notes%00.md)"},
		{"relative_file", "[rel](file:notes.md)", "[rel](file:notes.md)"},
		{"escaped_bracket", `text \](file:///work/notes.md)`, `text \](file:///work/notes.md)`},
		{"unclosed_link", "See [notes](file:///work/no", "See [notes](file:///work/no"},
	} {
		if got := agyfulltext.AssistantText(tc.input); got != tc.want {
			t.Errorf("%s: agyAssistantText(%q) = %q, want %q", tc.name, tc.input, got, tc.want)
		}
	}

	fixture := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"Open [u](file:///work/u.md)"}
{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-01-01T00:00:01Z","thinking":"Check [t](file:///work/t.md)","content":"Opened [notes.md](file:///work/notes.md#L12) and ![img](file:///work/img.png).","tool_calls":[{"name":"view_file","args":{"AbsolutePath":"/work/notes.md"}}]}
{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"[out](file:///work/out.md)"}
`
	steps, _ := transcript.ParseSteps([]byte(fixture), migTranTestID)
	history := transcript.MapHistory(steps, time.Time{}, nil)
	if len(history.Items()) != 5 {
		t.Fatalf("items = %+v", history.Items())
	}
	if history.Items()[0].Text != "Open [u](file:///work/u.md)" {
		t.Errorf("user text = %q", history.Items()[0].Text)
	}
	if history.Items()[1].Text != "Check [t](file:///work/t.md)" {
		t.Errorf("thinking text = %q", history.Items()[1].Text)
	}
	if history.Items()[2].Text != "Opened [notes.md](/work/notes.md#L12) and ![img](/work/img.png)." {
		t.Errorf("assistant text = %q", history.Items()[2].Text)
	}
	if history.Items()[4].Text != "[out](file:///work/out.md)" {
		t.Errorf("tool output = %q", history.Items()[4].Text)
	}
}

func TestAgyLocalFileURLToPathParityWithFileLinks(t *testing.T) {
	blocked := []string{
		"file:///foo/../api/v1/sessions",
		"file:///api/./v1/sessions",
		"file:///api//v1/sessions",
		"file:///api/%761/%ZZ",
		"file:///%2f/evil.com",
		"file:///%2f",
		"file:///tmp/a%0ab",
		"file:///tmp/a%1fb",
		"file:///tmp/a%7fb",
		"file:///api/v1",
		"file:///API/V1/sessions",
		"file://localhost/foo/../api/v1/sessions",
	}
	for _, raw := range blocked {
		if got := filelinks.LocalFileURLToPath(raw); got != "" {
			t.Errorf("agyLocalFileURLToPath(%q) = %q, want empty (blocked)", raw, got)
		}
	}

	allowed := []struct {
		raw, want string
	}{
		{"file:///Users/demo/project/main.go", "/Users/demo/project/main.go"},
		{"file:///Users/demo/project/main.go#L10", "/Users/demo/project/main.go#L10"},
		{"file://localhost/Users/demo/file%20name.txt", "/Users/demo/file%20name.txt"},
		{"file:///C:/Users/demo/main.go#L5", "C:/Users/demo/main.go#L5"},
		{"file:///C%3a/Users/demo/main.go", "C:/Users/demo/main.go"},
	}
	for _, tc := range allowed {
		if got := filelinks.LocalFileURLToPath(tc.raw); got != tc.want {
			t.Errorf("agyLocalFileURLToPath(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

// The literal checks in front of agyTaskEnd and agyTaskMessage never turn a match away.
func TestAgyTaskPatternGates(t *testing.T) {
	for _, content := range []string{
		`Task id "a/task-1" finished`, `task ID "a/task-1" was killed`, `TASK Id "x" failed.`,
		"[Message] timestamp=2026-06-01T10:00:00Z sender=task-1 priority=normal content=done",
		"  \t[Message] timestamp=t sender=system priority=high content=line one\nline two",
		"no match here", `id"x" finished`, "[message] timestamp=t sender=s priority=p content=c",
	} {
		if got, want := agy.TaskEndIn(content), agy.TaskEndRe.FindStringSubmatch(content); !slices.Equal(got, want) {
			t.Errorf("agyTaskEndIn(%q) = %q, want %q", content, got, want)
		}
		if got, want := agy.TaskMessageIn(content), agy.TaskMessageRe.FindStringSubmatch(content); !slices.Equal(got, want) {
			t.Errorf("agyTaskMessageIn(%q) = %q, want %q", content, got, want)
		}
	}
}
