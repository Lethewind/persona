//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestAgyPaneUserImagesAndCheckpoints(t *testing.T) {
	node, herdr, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, node, herdr, agyTestAgent(agyTestPane, home, agyTestID))
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jB9sAAAAASUVORK5CYII="
	agyTestFile(t, node.agyDataRoot(), agyTestID, fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-01T00:00:00Z","content":"<USER_REQUEST>\n<persona-context>snapshot</persona-context>\n> a quote\nLook\n<attached_images>\nuser.png\n</attached_images>\n</USER_REQUEST><ADDITIONAL_METADATA>hidden time</ADDITIONAL_METADATA>","media":[{"mime_type":"image/png","uri":"./user.png"},{"mime_type":"image/png","data":%q}]}
{"step_index":1,"type":"PLANNER_RESPONSE","thinking":"Private thinking","content":"<!-- Private note -->\n**Done**."}
{"step_index":2,"type":"USER_INPUT","client_msg_id":"photo-only","media":[{"mime_type":"image/png","data":%q},{"mime_type":"image/png","data":%q}]}
{"step_index":3,"type":"CHECKPOINT"}
`, png, png, png))
	index := agyTestCall(t, node, "session.items", agyTestRow, map[string]any{"user_inputs": true}).(proto.UserInputIndex)
	if index.Total != 2 || index.Inputs[0].Seq != 1 || index.Inputs[0].Preview != "Look" || index.Inputs[0].Answer != "Done." ||
		index.Inputs[0].Attachments != 0 || index.Inputs[1].Seq != 3 || index.Inputs[1].Attachments != 2 ||
		index.Inputs[1].Preview != "" || index.Inputs[1].Answer != "" {
		t.Fatalf("user inputs: %+v", index)
	}
	frozen := agyTestCall(t, node, "session.items", agyTestRow, map[string]any{"user_inputs": true, "before_seq": 2}).(proto.UserInputIndex)
	wantFrozen := proto.UserInputPosition{ID: index.Inputs[0].ID, Seq: 1, TS: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Preview: "Look"}
	if frozen.Total != 1 || !frozen.Inputs[0].Equal(wantFrozen) || frozen.History != index.History {
		t.Fatalf("frozen user inputs: %+v", frozen)
	}
	compact := agyTestCall(t, node, "session.items", agyTestRow, map[string]any{"user_inputs": true, "meta_only": true}).(proto.UserInputIndex)
	if compact.Total != index.Total || compact.History != index.History || !compact.Inputs[0].Equal(index.Inputs[0].WithoutExcerpts()) ||
		!compact.Inputs[1].Equal(index.Inputs[1].WithoutExcerpts()) {
		t.Fatalf("compact user inputs: %+v", compact)
	}
	previews := agyTestCall(t, node, proto.MethodSessionInputPreviews, agyTestRow, map[string]any{
		"positions": []proto.UserInputRef{index.Inputs[0].Ref(), index.Inputs[1].Ref()}, "before_seq": 2,
	}).(proto.InputPreviews)
	if len(previews.Inputs) != 1 || !previews.Inputs[0].Equal(wantFrozen) || previews.History != index.History {
		t.Fatalf("retired preview: %+v", previews)
	}
	window := agyTestCall(t, node, proto.MethodSessionItemsWindow, agyTestRow, map[string]any{
		"from_seq": 3, "through_seq": 3, "history": index.History,
	}).(proto.ItemsWindow)
	if window.FromSeq != 2 || window.ToSeq != 3 || !window.HasMore || !window.MoreAfter ||
		len(window.Items) != 2 || window.Items[0].Image == nil || window.Items[0].Image.Data != "" {
		t.Fatalf("target window: %+v", window)
	}
	recent, page := agyTestItems(t, node, agyTestRow, map[string]any{"turns": 1})
	if page["has_more"] != true || len(recent) != 3 || index.Inputs[1].ID != recent[0].ID {
		t.Fatalf("latest turn: %+v", page)
	}
	for _, image := range recent[:2] {
		if image.Role != "user" || image.Kind != proto.KindImage || image.ToolUseID != "" || image.ClientMsgID != "photo-only" ||
			image.Image == nil || !image.Image.Lazy || image.Image.Data != "" {
			t.Fatalf("user image: %+v", image)
		}
		fetched := agyTestCall(t, node, "session.image", agyTestRow, map[string]any{"item_id": image.ID}).(*proto.Image)
		if fetched.Mime != "image/png" || fetched.Data != png {
			t.Fatalf("fetched image: %+v", fetched)
		}
	}
	if notice := recent[2]; notice.Role != "system" || notice.Kind != proto.KindNotice || notice.Text != transcript.CompactedNotice {
		t.Fatalf("checkpoint: %+v", notice)
	}
	older, page := agyTestItems(t, node, agyTestRow, map[string]any{"turns": 1, "before_seq": 3})
	if page["has_more"] != false || len(older) != 4 || older[0].Kind != proto.KindText || older[1].Kind != proto.KindImage ||
		older[0].Seq != older[1].Seq || !strings.HasSuffix(older[1].ID, "#media1") {
		t.Fatalf("earlier turn did not suppress the duplicate path: %+v", page)
	}
}

func TestAgyPaneSessionImage(t *testing.T) {
	node, herdr, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	const otherRow = "agy-w1-p2"
	seedAgents(t, node, herdr, agyTestAgent(agyTestPane, home, agyTestID), agyTestAgent("w1:p2", home, agyOtherTestID))
	root := node.agyDataRoot()
	brain := filepath.Join(root, "brain", agyTestID)
	if err := os.MkdirAll(brain, 0o700); err != nil {
		t.Fatal(err)
	}
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jB9sAAAAASUVORK5CYII="
	data, err := base64.StdEncoding.DecodeString(png)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(brain, "screen shot.png")
	agyTestWrite(t, file, string(data))
	uriPath := filepath.ToSlash(file)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	uri := (&url.URL{Scheme: "file", Path: uriPath}).String()
	oversize := filepath.Join(brain, "large.png")
	agyTestWrite(t, oversize, string(data)+strings.Repeat("0", agytranscript.MaxImageBytes))
	unknown := filepath.Join(brain, "unknown.png")
	agyTestWrite(t, unknown, "\x00\x01\x02\x03")
	svg := filepath.Join(brain, "markup.png")
	agyTestWrite(t, svg, `<svg xmlns="http://www.w3.org/2000/svg"><script/></svg>`)
	link := filepath.Join(brain, "link.png")
	linkErr := os.Symlink(file, link)
	outside := t.TempDir()
	agyTestWrite(t, filepath.Join(outside, "outside.png"), string(data))
	parentLinkErr := os.Symlink(outside, filepath.Join(brain, "external"))
	fifo := filepath.Join(brain, "pipe.png")
	fifoErr := exec.Command("mkfifo", fifo).Run()
	internal := filepath.Join(brain, "subdir")
	if err := os.Mkdir(internal, 0o700); err != nil {
		t.Fatal(err)
	}
	entries := []struct {
		name           string
		media          agyMedia
		valid, omitted bool
		setupErr       error
	}{
		{name: "file URI", media: *newAgyMedia().SetMime("image/png").SetURI(uri), valid: true},
		{name: "plain path", media: *newAgyMedia().SetMime("image/png").SetURI(file), valid: true},
		{name: "relative path", media: *newAgyMedia().SetMime("image/png").SetURI(filepath.Base(file)), valid: true},
		{name: "inline", media: *newAgyMedia().SetMime("image/png").SetData(png), valid: true},
		{name: "missing", media: *newAgyMedia().SetMime("image/png").SetURI("missing.png")},
		{name: "over size", media: *newAgyMedia().SetMime("image/png").SetURI(oversize)},
		{name: "over size inline", media: *newAgyMedia().SetMime("image/png").SetData(strings.Repeat("A", base64.StdEncoding.EncodedLen(agytranscript.MaxImageBytes)+4))},
		{name: "invalid inline", media: *newAgyMedia().SetMime("image/png").SetData("!invalid")},
		{name: "bad WebP signature", media: *newAgyMedia().SetMime("image/webp").SetData(base64.StdEncoding.EncodeToString([]byte("RIFF\x00\x00\x00\x00WEBPVP")))},
		{name: "unsupported network URI", media: *newAgyMedia().SetMime("image/png").SetURI("https://example.com/screenshot.png")},
		{name: "remote file URI", media: *newAgyMedia().SetMime("image/png").SetURI("file://example.com" + uriPath)},
		{name: "parent traversal", media: *newAgyMedia().SetMime("image/png").SetURI("../somewhere.png")},
		{name: "symlink", media: *newAgyMedia().SetMime("image/png").SetURI(link), setupErr: linkErr},
		{name: "parent symlink escape", media: *newAgyMedia().SetMime("image/png").SetURI("external/outside.png"), setupErr: parentLinkErr},
		{name: "FIFO", media: *newAgyMedia().SetMime("image/png").SetURI(fifo), setupErr: fifoErr},
		{name: "directory", media: *newAgyMedia().SetMime("image/png").SetURI(internal)},
		{name: "MIME mismatch", media: *newAgyMedia().SetMime("image/jpeg").SetURI(file)},
		{name: "SVG disguised as PNG", media: *newAgyMedia().SetMime("image/png").SetURI(svg)},
		{name: "unknown bytes", media: *newAgyMedia().SetMime("image/png").SetURI(unknown)},
		{name: "SVG", media: *newAgyMedia().SetMime("image/svg+xml").SetURI(svg), omitted: true},
		{name: "no source", media: *newAgyMedia().SetMime("image/png"), omitted: true},
	}
	var media []agyMedia
	for _, entry := range entries {
		media = append(media, entry.media)
	}
	encoded, err := json.Marshal(media)
	if err != nil {
		t.Fatal(err)
	}
	const fixture = `{"step_index":0,"type":"USER_INPUT","content":"<attached_images>\nuser.png\n</attached_images>","media":[{"mime_type":"image/png","uri":"user.png"}]}
{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"view_file","args":{"AbsolutePath":"/example/view.png"}},{"name":"run_command","args":{"CommandLine":"capture"}}]}
{"step_index":2,"type":"GENERIC","content":"Looked at a picture"}
{"step_index":3,"type":"GENERIC","content":"Captured screenshots","media":%s}
{"step_index":4,"type":"PLANNER_RESPONSE","content":"Done"}
`
	agyTestFile(t, root, agyTestID, fmt.Sprintf(fixture, encoded))
	agyTestFile(t, root, agyOtherTestID, "{\"type\":\"USER_INPUT\",\"content\":\"Other session\"}\n")
	items, page := agyTestItems(t, node, agyTestRow, map[string]any{"turns": 1})
	if page["has_more"] != false || items[0].Text != "<attached_images>\nuser.png\n</attached_images>" || page["to_seq"] != 5 {
		t.Fatalf("tool images changed the turn or attachment text: %+v", page)
	}
	result := items[4]
	if result.Kind != proto.KindToolResult || result.Seq != 4 {
		t.Fatalf("capture result: %+v", result)
	}
	baseID := strings.TrimSuffix(result.ID, "#0")
	imageItems := make(map[string]proto.Item)
	for _, item := range items {
		if item.Kind == proto.KindImage {
			imageItems[item.ID] = item
		}
	}
	if len(imageItems) != len(entries)-2 {
		t.Fatalf("got %d eligible image items", len(imageItems))
	}
	_, folded := agyTestItems(t, node, agyTestRow, map[string]any{"turns": 1, "fold_work": true})
	foldedItems := folded["items"].([]proto.Item)
	if len(foldedItems) != 3 || foldedItems[1].Fold == nil || !slices.ContainsFunc(foldedItems[1].Fold.Images, func(image proto.FoldImage) bool {
		return image.Path == "/example/view.png" && image.Tool == "Read"
	}) || !slices.ContainsFunc(foldedItems[1].Fold.Images, func(image proto.FoldImage) bool {
		return image.ItemID == baseID+"#media0" && image.ToolUseID == result.ToolUseID
	}) {
		t.Fatalf("fold lost Read or lazy image metadata: %+v", foldedItems)
	}
	for index, entry := range entries {
		t.Run(entry.name, func(t *testing.T) {
			if entry.setupErr != nil {
				t.Skipf("could not set up test file: %v", entry.setupErr)
			}
			id := fmt.Sprintf("%s#media%d", baseID, index)
			item, found := imageItems[id]
			if found == entry.omitted || found && (item.Role != "assistant" || item.Seq != result.Seq || item.ToolUseID != result.ToolUseID ||
				item.Image == nil || *item.Image != (proto.Image{Mime: entry.media.Mime(), Lazy: true})) {
				t.Fatalf("unexpected lazy image item: %+v", item)
			}
			if entry.valid {
				image := agyTestCall(t, node, "session.image", agyTestRow, map[string]any{"item_id": id, "path": unknown}).(*proto.Image)
				if *image != (proto.Image{Mime: "image/png", Data: png}) {
					t.Fatalf("unexpected image: %+v", image)
				}
				full := agyTestCall(t, node, "session.item", agyTestRow, map[string]any{"item_id": id}).(proto.Item)
				if full.Image == nil || *full.Image != *item.Image {
					t.Fatalf("session.item lost the lazy placeholder: %+v", full)
				}
				return
			}
			agyAssertNoImage(t, node, agyTestRow, id)
		})
	}
	agyAssertNoImage(t, node, agyTestRow, file)
	agyAssertNoImage(t, node, agyTestRow, result.ID)
	agyAssertNoImage(t, node, otherRow, baseID+"#media0")
}

func agyAssertNoImage(t *testing.T, node *Node, session, item string) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"session_id": session, "item_id": item})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := node.handle(context.Background(), "session.image", raw); err == nil {
		t.Fatal("session.image accepted an unavailable reference")
	}
}

func TestAgyPaneSessionList(t *testing.T) {
	n, herdr, home := herdrNode(t)
	const (
		acpRow     = "agy-" + agyTestID
		otherRow   = "agy-" + agyOtherTestID
		desktopRow = "desktop-agy-" + agyTestID
		secondPane = "w1:p2"
		secondRow  = "agy-w1-p2"
		model      = "gemini-test"
	)
	n.runtimes = newRuntimeRegistry()
	runtime := n.runtimes.add(nil)
	readyAs(runtime, agyAgent, "")
	n.runtimes.setSessions(runtime, []proto.Session{
		{SessionID: acpRow, Agent: agyAgent, Cwd: home, Status: proto.StatusIdle, Title: "ACP conversation", Model: model},
		{SessionID: otherRow, Agent: agyAgent, Cwd: home, Status: proto.StatusIdle, Model: "other-model"},
		{SessionID: desktopRow, Agent: agyAgent, Cwd: home, Status: proto.StatusOffline},
	})
	for _, tc := range []struct {
		name, status, conversation string
		ambiguous                  bool
		wantACP                    bool
	}{
		{name: "live", status: proto.StatusIdle, conversation: agyTestID},
		{name: "unresolved", status: proto.StatusIdle, wantACP: true},
		{name: "ambiguous", status: proto.StatusIdle, conversation: agyTestID, ambiguous: true, wantACP: true},
		{name: "offline", status: proto.StatusOffline, conversation: agyTestID, wantACP: true},
		{name: "interrupted", status: proto.StatusInterrupted, conversation: agyTestID, wantACP: true},
		{name: "closed", wantACP: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := map[string]string{otherRow: "other-model", desktopRow: ""}
			var agents []any
			if tc.status != "" {
				pane := agyTestAgent(agyTestPane, home, tc.conversation)
				pane["agent_status"] = tc.status
				agents = append(agents, pane)
				want[agyTestRow] = ""
			}
			if tc.ambiguous {
				agents = append(agents, agyTestAgent(secondPane, home, tc.conversation))
				want[secondRow] = ""
			}
			if tc.wantACP {
				want[acpRow] = model
			} else {
				want[agyTestRow] = model
			}
			// A pane whose conversation is known is titled after it (agytitle.go), else after its terminal.
			title := "agy"
			if tc.conversation != "" && !tc.ambiguous {
				title = "ACP conversation"
			}
			herdr.reply("session.snapshot", snapshot(nil, nil, agents, nil))
			rows := listSessions(t, n)
			got := make(map[string]string, len(rows))
			for _, row := range rows {
				got[row.SessionID] = row.Model
				if row.SessionID == agyTestRow && (row.PaneID != agyTestPane || row.Host != host.Herdr || row.Status != tc.status || row.Title != title) {
					t.Errorf("pane metadata changed: %+v", row)
				}
			}
			if len(rows) != len(want) || !maps.Equal(got, want) {
				t.Errorf("got %d rows with models %v, want %v", len(rows), got, want)
			}
		})
	}
}

func TestAgyPanePagesAndFullItems(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))
	const fixture = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-01T00:00:00Z","content":"<USER_REQUEST>\n<persona-context>hidden</persona-context>\nCheck the files\n</USER_REQUEST><ADDITIONAL_METADATA>hidden</ADDITIONAL_METADATA>"}
{"step_index":1,"type":"USER_INPUT","source":"SYSTEM","content":"hidden system input"}
{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-11-01T00:00:01Z","thinking":"  First find the file. ","content":" I will check. ","tool_calls":[{"name":"run_command","args":{"CommandLine":"ls","toolSummary":"List files"}},{"name":"view_file","args":{"AbsolutePath":"sample.txt"}}]}
{"step_index":3,"type":"GENERIC","content":"Created At: 2026-11-01\nOutput:\nsample.txt\n","truncated_fields":["content"]}
{"step_index":4,"type":"GENERIC","status":"ERROR","error":"Read failed"}
{"step_index":5,"type":"PLANNER_RESPONSE","content":%q}
{"step_index":6,"type":"UNKNOWN"}
`
	long := strings.Repeat("result ", 8000)
	agyTestFile(t, n.agyDataRoot(), agyTestID, fmt.Sprintf(fixture, long))
	output := filepath.Join(n.agyDataRoot(), "brain", agyTestID, ".system_generated", "steps", "3", "output.txt")
	if err := os.MkdirAll(filepath.Dir(output), 0o700); err != nil {
		t.Fatal(err)
	}
	agyTestWrite(t, output, "Created At: 2026-11-01\nOutput:\nsample.txt\nsecond.txt\n")
	items, page := agyTestItems(t, n, agyTestRow, map[string]any{"limit": 1})
	if len(items) != 1 || items[0].Seq != 6 || items[0].FullSize != len(long)-1 || page["to_seq"] != 7 || page["has_more"] != true {
		t.Fatalf("latest page: %+v", page)
	}
	full := agyTestCall(t, n, "session.item", agyTestRow, map[string]any{"item_id": items[0].ID}).(proto.Item)
	if full.ID != items[0].ID || full.Text != strings.TrimSpace(long) {
		t.Fatalf("full item %s has %d bytes", full.ID, len(full.Text))
	}
	items, page = agyTestItems(t, n, agyTestRow, map[string]any{"before_seq": 4, "limit": 1})
	if page["has_more"] != true || page["to_seq"] != 3 || len(items) != 4 ||
		items[0].Kind != "thinking" || items[0].Text != "First find the file." || items[1].Text != "I will check." ||
		items[2].ToolName != "Bash" || string(items[2].ToolInput) != `{"command":"ls","description":"List files","toolSummary":"List files"}` ||
		items[3].ToolName != "Read" || string(items[3].ToolInput) != `{"file_path":"sample.txt"}` {
		t.Fatalf("planner page: %+v", page)
	}
	results, rangePage := agyTestItems(t, n, agyTestRow, map[string]any{"from_seq": 4, "through_seq": 5})
	if rangePage["history"] == "" || rangePage["history"] != page["history"] || rangePage["from_seq"] != 3 || rangePage["to_seq"] != 5 || rangePage["more"] != false {
		t.Fatalf("range span: %+v (page history=%v)", rangePage, page["history"])
	}
	if len(results) != 2 || results[0].Kind != "tool_result" || results[0].Text != "sample.txt\n" ||
		results[0].ToolUseID != items[2].ToolUseID || results[1].ToolUseID != items[3].ToolUseID ||
		results[1].Text != "Read failed" || !results[1].IsError {
		t.Fatalf("tool results: %+v", results)
	}
	expanded := agyTestCall(t, n, "session.item", agyTestRow, map[string]any{"item_id": results[0].ID}).(proto.Item)
	if expanded.ID != results[0].ID || expanded.ToolUseID != items[2].ToolUseID || expanded.Text != "sample.txt\nsecond.txt\n" {
		t.Fatalf("expanded tool result: %+v", expanded)
	}
	items, page = agyTestItems(t, n, agyTestRow, map[string]any{"before_seq": 3})
	if len(items) != 1 || items[0].Text != "Check the files" || items[0].Role != "user" || page["has_more"] != false {
		t.Fatalf("oldest page: %+v", page)
	}
	items, page = agyTestItems(t, n, agyTestRow, map[string]any{"after_seq": 5})
	if len(items) != 1 || items[0].ID != full.ID || page["from_seq"] != 5 || page["to_seq"] != 7 {
		t.Fatalf("catch-up page: %+v", page)
	}
}

func TestAgyPaneConversationIsolation(t *testing.T) {
	n, f, home := herdrNode(t)
	root := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", root)
	const user = `{"step_index":0,"type":"USER_INPUT","content":%q}` + "\n"
	agyTestFile(t, root, agyTestID, fmt.Sprintf(user, "first conversation"))
	agyTestFile(t, root, agyOtherTestID, fmt.Sprintf(user, "second conversation"))
	first := agyTestAgent(agyTestPane, home, agyTestID)
	const pane2, row2 = "w1:p2", "agy-w1-p2"
	valid := agyTestAgent(pane2, home, agyOtherTestID)
	seedAgents(t, n, f, first, valid)
	items, _ := agyTestItems(t, n, agyTestRow, nil)
	other, _ := agyTestItems(t, n, row2, nil)
	if len(items) != 1 || len(other) != 1 || items[0].Text != "first conversation" || other[0].Text != "second conversation" || items[0].ID == other[0].ID {
		t.Fatalf("same-directory panes: first %+v, second %+v", items, other)
	}
	assertMissingItem := func(id, itemID string) {
		t.Helper()
		if _, err := request(t, n, "session.item", map[string]any{"session_id": id, "item_id": itemID}); err == nil {
			t.Fatal("expanded an item outside the verified conversation")
		}
	}
	assertMissingItem(row2, items[0].ID)
	t.Run("snapshot_mismatch", func(t *testing.T) {
		row := n.panes.View().Agent(row2)
		stale := *row.AgentSession
		stale.Value = "33333333-4444-4555-8666-777777777777"
		row.AgentSession = &stale
		// Leave the raw snapshot untouched so the merged row disagrees with its pane's report.
		seedLiveAgent(n, row2, row)
		got, _ := agyTestItems(t, n, row2, nil)
		if len(got) != 1 || got[0].Kind != "notice" {
			t.Fatalf("snapshot mismatch: %+v", got)
		}
		assertMissingItem(row2, items[0].ID)
		assertMissingItem(row2, other[0].ID)
	})
	for _, tc := range []struct{ name, kind, source, agent, id string }{
		{name: "missing"},
		{"path kind", "path", "herdr:antigravity_cli", "agy", agyOtherTestID},
		{"traversal", "id", "herdr:antigravity_cli", "agy", "../" + agyTestID},
		{"invalid UUID", "id", "herdr:antigravity_cli", "agy", "11111111"},
		{"other agent", "id", "herdr:antigravity_cli", "cursor", agyOtherTestID},
		{"other source", "id", "custom:persona", "agy", agyOtherTestID},
		{"duplicate ID", "id", "herdr:antigravity_cli", "agy", agyTestID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			second := agyTestAgent(pane2, home, "")
			if tc.id != "" {
				second["agent_session"] = map[string]any{"kind": tc.kind, "agent": tc.agent, "source": tc.source, "value": tc.id}
			}
			seedAgents(t, n, f, first, second)
			got, _ := agyTestItems(t, n, row2, nil)
			if len(got) != 1 || got[0].Kind != "notice" || got[0].TS.IsZero() || !strings.Contains(got[0].Text, "personad node doctor") {
				t.Fatalf("terminal notice: %+v", got)
			}
			assertMissingItem(row2, items[0].ID)
		})
	}

	// A conversation directory symlink cannot redirect even to a sibling inside the data root.
	const linked = "33333333-4444-4555-8666-777777777777"
	if err := os.Symlink(agyTestID, filepath.Join(root, "brain", linked)); err != nil {
		t.Fatal(err)
	}
	seedAgents(t, n, f, first, agyTestAgent(pane2, home, linked))
	if got, _ := agyTestItems(t, n, row2, nil); len(got) != 0 {
		t.Fatalf("redirected conversation was read: %+v", got)
	}
}

// A watch from the end of the history, then a step that maps to no item, then a visible one: the empty step moves the
// cursor once, and the visible one comes as its own batch, nothing sent twice (review on #10364).
func TestAgyPaneWatchFromTheEndPastAnInvisibleStep(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Check the files"}`+"\n"+
		`{"step_index":1,"type":"PLANNER_RESPONSE","content":"Looking"}`+"\n")
	_, page := agyTestItems(t, n, agyTestRow, nil)
	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": page["to_seq"]})
	t.Cleanup(func() { n.unwatch(agyTestRow) })
	n.mu.Lock()
	w := n.watchBook.ActiveValue(agyTestRow)
	n.mu.Unlock()

	agyTestAppend(t, file, `{"step_index":2,"type":"USER_INPUT","source":"SYSTEM","content":"hidden"}`+"\n")
	for range 3 {
		n.pollAgyPane(w)
	}
	waitFor(t, "the invisible step's batch reaches the hub", func() bool { return len(hub.spans()) >= 1 })
	if got := hub.spans(); len(got) != 1 || got[0].n != 0 || got[0].fromSeq != 2 || got[0].toSeq != 3 {
		t.Fatalf("after the invisible step: %+v", got)
	}
	agyTestAppend(t, file, `{"step_index":3,"type":"PLANNER_RESPONSE","content":"Visible"}`+"\n")
	waitFor(t, "the visible step", func() bool { return len(hub.spans()) >= 2 })
	if got := hub.spans(); len(got) != 2 || got[1].n != 1 || got[1].fromSeq != 3 || got[1].toSeq != 4 || hub.got()[0].Text != "Visible" {
		t.Fatalf("after the visible step: %+v, items %+v", got, hub.got())
	}
}

func TestAgyPaneWakeKeepsDeliveredReplyAndCatchUp(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))
	raw, err := os.ReadFile("../../../integrations/antigravity/test/fixtures/autonomous-wake.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(raw), "\n")
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, strings.Join(lines[:3], ""))
	prior, page := agyTestItems(t, n, agyTestRow, nil)
	if len(prior) != 2 || !strings.Contains(prior[1].Text, "file: /synthetic/chart.png") {
		t.Fatalf("foreground answer: %+v", prior)
	}
	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": page["to_seq"]})
	t.Cleanup(func() { n.unwatch(agyTestRow) })
	agyTestAppend(t, file, strings.Join(lines[3:5], ""))
	waitFor(t, "the private notifications advance the cursor", func() bool { return len(hub.spans()) >= 1 })
	if got := hub.spans()[0]; got.n != 0 || got.toSeq != 5 {
		t.Fatalf("notifications before anything resumed: %+v", got)
	}
	agyTestAppend(t, file, strings.Join(lines[5:], ""))
	waitFor(t, "background work reaches the watcher", func() bool { return len(hub.spans()) >= 2 })
	rows, _ := agyTestItems(t, n, agyTestRow, map[string]any{"after_seq": 5})
	watched := hub.got()
	if len(rows) != 4 || len(watched) != len(rows) || !rows[0].Wake || rows[0].Role != "system" || rows[0].Kind != proto.KindNotice ||
		rows[0].Seq != 6 || rows[0].ID != strings.Split(prior[1].ID, "#")[0]+"#-1" || rows[0].Text != transcript.BackgroundTaskUpdate ||
		rows[1].Text != "The check is complete." || rows[2].Role != "user" || rows[3].Text != "Another answer." {
		t.Fatalf("native catch-up: %+v (watched %+v)", rows, watched)
	}
	full, _ := agyTestItems(t, n, agyTestRow, nil)
	if len(full) != len(rows)+len(prior) || full[1].ID != prior[1].ID || full[1].Text != prior[1].Text {
		t.Fatalf("foreground answer across the wake: %+v", full)
	}
	for i, row := range rows {
		if watched[i].ID != row.ID || full[i+len(prior)].ID != row.ID {
			t.Fatalf("unstable row %d: page %s, live %s, cold %s", i, row.ID, watched[i].ID, full[i+len(prior)].ID)
		}
	}
}

func TestAgyPaneReplaysOnlyTheMatchingObservedWake(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))
	const fixtures = "../../../integrations/antigravity/test/fixtures/"
	raw, err := os.ReadFile(fixtures + "autonomous-wake.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(raw), "\n")
	background := strings.Replace(lines[5], `"step_index":5`, `"step_index":3`, 1)
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, strings.Join(lines[:3], "")+background)
	prior, page := agyTestItems(t, n, agyTestRow, nil)
	if len(prior) != 3 || prior[2].Wake {
		t.Fatalf("ordinary adjacent replies: %+v", prior)
	}
	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": page["to_seq"]})
	t.Cleanup(func() { n.unwatch(agyTestRow) })

	// This is the file the registered companion produces in the markerless ACP test.
	receipt, err := os.ReadFile(fixtures + "observed-wake.txt")
	if err != nil {
		t.Fatal(err)
	}
	agyTestWrite(t, filepath.Join(n.agyDataRoot(), "brain", agyTestID, agyWakeReceipts), string(receipt))
	waitFor(t, "the same native export gains its observed wake", func() bool { return len(hub.spans()) > 0 })
	rows, matchedPage := agyTestItems(t, n, agyTestRow, nil)
	if len(rows) != 4 || rows[1].ID != prior[1].ID || rows[3].ID != prior[2].ID || !rows[2].Wake ||
		rows[2].Seq != rows[3].Seq || matchedPage["history"] == page["history"] ||
		hub.spans()[0].n != 0 || hub.spans()[0].fromSeq != matchedPage["to_seq"].(int) || hub.spans()[0].toSeq != matchedPage["to_seq"].(int) ||
		hub.spans()[0].history != matchedPage["history"] {
		t.Fatalf("observed wake: %+v, span %+v", rows, hub.spans())
	}
	agyTestAppend(t, file, lines[2]+background)
	other, _ := agyTestItems(t, n, agyTestRow, nil)
	if len(other) != 3 || other[1].ID == prior[1].ID {
		t.Fatalf("receipt crossed a rewind: %+v", other)
	}
}

func TestAgyPaneWatchAppendPartialAndRewrites(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))
	const first = `{"step_index":0,"type":"USER_INPUT","content":"Check the files"}` + "\n"
	const planner = `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-01T00:00:01Z","content":%q}` + "\n"
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, first)
	_, page := agyTestItems(t, n, agyTestRow, nil)
	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": page["to_seq"]})
	t.Cleanup(func() { n.unwatch(agyTestRow) })

	line := fmt.Sprintf(planner, "Draft")
	record := strings.TrimSuffix(line, "\n")
	agyTestAppend(t, file, record[:len(record)-1])
	if got, _ := agyTestItems(t, n, agyTestRow, nil); len(got) != 1 {
		t.Fatalf("truncated JSON was visible: %+v", got)
	}
	agyTestAppend(t, file, record[len(record)-1:]) // Valid JSON is still incomplete until the newline.
	n.mu.Lock()
	w := n.watchBook.ActiveValue(agyTestRow)
	n.mu.Unlock()
	n.pollAgyPane(w) // one read after the append, as the pump's next tick would do
	if got, _ := agyTestItems(t, n, agyTestRow, nil); len(got) != 1 || len(hub.spans()) != 0 {
		t.Fatalf("partial record was visible: page %+v, batches %+v", got, hub.spans())
	}
	agyTestAppend(t, file, "\n")
	waitFor(t, "the complete record", func() bool { return len(hub.spans()) >= 1 })
	draft := hub.got()[0]
	if batch := hub.spans()[0]; draft.Text != "Draft" || batch.fromSeq != 1 || batch.toSeq != 2 || batch.history != page["history"] {
		t.Fatalf("append: %+v, %+v", draft, batch)
	}

	agyTestAppend(t, file, fmt.Sprintf(planner, "Final"))
	waitFor(t, "the appended step completion", func() bool { return len(hub.spans()) >= 2 })
	items, page := agyTestItems(t, n, agyTestRow, nil)
	if batch := hub.spans()[1]; len(items) != 2 || items[1].ID != draft.ID || items[1].Text != "Final" ||
		batch.fromSeq != 2 || batch.toSeq != 2 || batch.n != 0 || batch.history == hub.spans()[0].history || batch.history != page["history"] {
		t.Fatalf("same-step completion: page %+v, batches %+v, items %+v", page, hub.spans(), hub.got())
	}

	agyTestWrite(t, file, first+line+fmt.Sprintf(planner, "Fixed")) // same length and sequence
	waitFor(t, "the in-place same-size rewrite", func() bool { return len(hub.spans()) >= 3 })
	full := agyTestCall(t, n, "session.item", agyTestRow, map[string]any{"item_id": draft.ID}).(proto.Item)
	if batch := hub.spans()[2]; full.Text != "Fixed" || batch.history == page["history"] || batch.fromSeq != 2 || batch.toSeq != 2 || batch.n != 0 {
		t.Fatalf("same-size rewrite: %+v, %+v", full, batch)
	}
	last := hub.spans()[2]
	agyTestAppend(t, file, `{"step_index":2,"type":"PLANNER_RESPONSE","content":"Next"}`+"\n")
	waitFor(t, "an append after rewriting", func() bool { return len(hub.spans()) >= 4 })
	if batch := hub.spans()[3]; batch.history != last.history || batch.fromSeq != 2 || batch.toSeq != 3 || batch.n != 1 {
		t.Fatalf("append after rewrite: %+v", batch)
	}

	agyTestAppend(t, file, `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-02T00:00:01Z","content":"Replacement"}`+"\n")
	waitFor(t, "the replacement branch", func() bool { return len(hub.spans()) >= 5 })
	items, page = agyTestItems(t, n, agyTestRow, nil)
	if batch := hub.spans()[4]; len(items) != 2 || items[1].Text != "Replacement" || items[1].ID == draft.ID ||
		batch.history == last.history || batch.history != page["history"] || batch.fromSeq != 2 || batch.toSeq != 2 || batch.n != 0 {
		t.Fatalf("replacement branch: page %+v, batch %+v", page, batch)
	}
	if _, err := request(t, n, "session.item", map[string]any{"session_id": agyTestRow, "item_id": draft.ID}); err == nil {
		t.Fatal("expanded an item from the abandoned branch")
	}

	agyTestCall(t, n, "session.unwatch", agyTestRow, nil)
	agyTestAppend(t, file, `{"step_index":3,"type":"PLANNER_RESPONSE","content":"After unwatch"}`+"\n")
	n.mu.Lock()
	_, watched := n.watchBook.Active(agyTestRow)
	n.mu.Unlock()
	n.pollAgyPane(w) // a read the pump had already started for the ended watch pushes nothing
	if got := hub.spans(); watched || len(got) != 5 {
		t.Fatalf("watch pushed after unwatch: %+v", got)
	}
}

func TestAgyPaneRunningStepUpdatesKeepHistoryStable(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))

	const (
		step0      = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-11-01T00:00:00Z","content":"Run checks"}` + "\n"
		step1      = `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test"}},{"name":"view_file","args":{"AbsolutePath":"a.go"}}]}` + "\n"
		step2Run   = `{"step_index":2,"type":"GENERIC","status":"RUNNING","created_at":"2026-11-01T00:00:02Z","content":""}` + "\n"
		step2Done  = `{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-11-01T00:00:02Z","content":"ok"}` + "\n"
		step3Run   = `{"step_index":3,"type":"GENERIC","status":"RUNNING","created_at":"2026-11-01T00:00:03Z","content":"reading"}` + "\n"
		step3Done  = `{"step_index":3,"type":"GENERIC","status":"DONE","created_at":"2026-11-01T00:00:03Z","content":"reading"}` + "\n"
		step4Run   = `{"step_index":4,"type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-11-01T00:00:04Z","content":"Checking..."}` + "\n"
		step4Done  = `{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-01T00:00:04Z","content":"All checks passed."}` + "\n"
		step4Fixed = `{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-01T00:00:04Z","content":"Settled rewrite."}` + "\n"
	)

	file := agyTestFile(t, n.agyDataRoot(), agyTestID, step0+step1+step2Run+step3Run)
	_, initialPage := agyTestItems(t, n, agyTestRow, nil)
	baseHistory := initialPage["history"].(string)

	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": initialPage["to_seq"]})
	t.Cleanup(func() { n.unwatch(agyTestRow) })

	// 1. In-place status-only transition (RUNNING -> DONE shrinks file by 3 bytes) must not rewrite history.
	agyTestWrite(t, file, step0+step1+step2Run+step3Done)
	_, page := agyTestItems(t, n, agyTestRow, nil)
	if page["history"] != baseHistory {
		t.Fatalf("in-place RUNNING->DONE status flip changed history: got %q, want %q", page["history"], baseHistory)
	}

	// 2. Appending completion for an earlier RUNNING step (step 2) after later step 3 must update in place
	// without rewinding/dropping step 3 or changing history, and watcher receives the updated item in place.
	agyTestAppend(t, file, step2Done)
	waitFor(t, "earlier RUNNING step update reaches watcher", func() bool { return len(hub.spans()) >= 1 })
	items, page := agyTestItems(t, n, agyTestRow, nil)
	if page["history"] != baseHistory {
		t.Fatalf("earlier RUNNING step completion changed history: got %q, want %q", page["history"], baseHistory)
	}
	if len(items) != 5 || items[3].Text != "ok" || items[4].Text != "reading" {
		t.Fatalf("earlier RUNNING step completion lost or misordered items: %+v", items)
	}
	if batch := hub.spans()[0]; batch.history != baseHistory || batch.fromSeq != 4 || batch.toSeq != 4 {
		t.Fatalf("earlier RUNNING step update reset watcher: %+v", batch)
	}

	// 3. Appending a new RUNNING step and then completing it (same-step RUNNING -> DONE with updated content)
	// must keep history stable and deliver the completion without a from_seq=0 reset.
	agyTestAppend(t, file, step4Run)
	waitFor(t, "new RUNNING step reaches watcher", func() bool { return len(hub.spans()) >= 2 })
	if batch := hub.spans()[1]; batch.history != baseHistory || batch.fromSeq != 4 || batch.toSeq != 5 {
		t.Fatalf("new RUNNING step batch: %+v", batch)
	}
	agyTestAppend(t, file, step4Done)
	waitFor(t, "same-step RUNNING->DONE completion reaches watcher", func() bool { return len(hub.spans()) >= 3 })
	items, page = agyTestItems(t, n, agyTestRow, nil)
	if page["history"] != baseHistory {
		t.Fatalf("same-step RUNNING->DONE changed history: got %q, want %q", page["history"], baseHistory)
	}
	if batch := hub.spans()[2]; batch.history != baseHistory || batch.fromSeq != 5 || batch.toSeq != 5 || items[len(items)-1].Text != "All checks passed." {
		t.Fatalf("same-step RUNNING->DONE batch: %+v, items: %+v", batch, items)
	}

	// 4. Rewriting an already-settled (DONE) step in place MUST still bump history and reset the watcher.
	agyTestWrite(t, file, step0+step1+step2Done+step3Done+step4Fixed)
	waitFor(t, "settled in-place rewrite triggers history reset", func() bool { return len(hub.spans()) >= 4 })
	_, page = agyTestItems(t, n, agyTestRow, nil)
	settledHistory := page["history"].(string)
	if batch := hub.spans()[3]; settledHistory == baseHistory || batch.history != settledHistory || batch.n != 0 || batch.fromSeq != 5 || batch.toSeq != 5 {
		t.Fatalf("settled in-place rewrite did not bump history: page %q, batch %+v", settledHistory, batch)
	}

	// 5. Truncating/compacting earlier steps MUST still bump history and reset the watcher.
	agyTestWrite(t, file, step0+step1)
	waitFor(t, "truncation triggers history reset", func() bool { return len(hub.spans()) >= 5 })
	_, page = agyTestItems(t, n, agyTestRow, nil)
	truncatedHistory := page["history"].(string)
	if batch := hub.spans()[4]; truncatedHistory == settledHistory || batch.history != truncatedHistory || batch.n != 0 || batch.fromSeq != 2 || batch.toSeq != 2 {
		t.Fatalf("truncation did not bump history: page %q, batch %+v", truncatedHistory, batch)
	}
}

func TestAgyPaneWatchConversationIsolation(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	agent := func(pane, id string) host.Agent {
		a := host.Agent{PaneID: pane, Agent: agyAgent, Cwd: home}
		if id != "" {
			a.AgentSession = &host.AgentSession{Kind: "id", Value: id, Agent: agyAgent, Source: "herdr:antigravity_cli"}
		}
		return a
	}
	setSnapshot := func(pane host.Agent, others ...host.Agent) {
		seedHostAnswer(n, host.Herdr, 1, append([]host.Agent{pane}, others...), nil)
		seedLiveAgent(n, agyTestRow, pane)
	}
	const user = `{"step_index":0,"type":"USER_INPUT","content":%q}` + "\n"
	agyTestFile(t, n.agyDataRoot(), agyTestID, fmt.Sprintf(user, "first conversation"))
	agyTestFile(t, n.agyDataRoot(), agyOtherTestID, fmt.Sprintf(user, "second conversation"))
	first := agent(agyTestPane, agyTestID)
	setSnapshot(first)
	items, page := agyTestItems(t, n, agyTestRow, nil)
	if len(items) != 1 || items[0].Text != "first conversation" {
		t.Fatalf("initial page: %+v", page)
	}
	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": page["to_seq"]})
	t.Cleanup(func() { n.unwatch(agyTestRow) })
	const noticeKey = "node-engine.agy_pane_integration"
	noticeText := i18n.T(i18n.Default, noticeKey) // the node's own language; the hub says it in each client's
	noticeToken := "agy-pane:" + agyTestRow
	firstToken := page["history"].(string)
	for i, tc := range []struct {
		name                string
		pane                host.Agent
		others              []host.Agent
		kind, text, history string
		wantBatch           pushed
	}{
		{"ambiguous", first, []host.Agent{agent("w1:p2", agyTestID)}, "notice", noticeText, noticeToken, pushed{n: 0, history: noticeToken, fromSeq: 1, toSeq: 1}},
		{"verified again", first, nil, "text", "first conversation", firstToken, pushed{n: 1, history: firstToken, fromSeq: 0, toSeq: 1}},
		{"ID disappeared", agent(agyTestPane, ""), nil, "notice", noticeText, noticeToken, pushed{n: 0, history: noticeToken, fromSeq: 1, toSeq: 1}},
		{"ID returned", first, nil, "text", "first conversation", firstToken, pushed{n: 1, history: firstToken, fromSeq: 0, toSeq: 1}},
		{"switched conversation", agent(agyTestPane, agyOtherTestID), nil, "text", "second conversation", agyStepsHistory(agyOtherTestID).Token(), pushed{n: 0, history: agyStepsHistory(agyOtherTestID).Token(), fromSeq: 1, toSeq: 1}},
	} {
		setSnapshot(tc.pane, tc.others...)
		waitFor(t, tc.name, func() bool { return len(hub.spans()) >= i+1 })
		batches := hub.spans()
		got, _ := agyTestItems(t, n, agyTestRow, nil)
		if len(batches) != i+1 || batches[i] != tc.wantBatch || len(got) != 1 || got[0].Kind != tc.kind || got[0].Text != tc.text || got[0].TS.IsZero() {
			t.Fatalf("%s: batches %+v, items %+v", tc.name, batches, got)
		}
	}
	if got, _ := agyTestItems(t, n, agyTestRow, nil); got[len(got)-1].ID == items[0].ID {
		t.Fatal("new conversation reused an item ID from the previous conversation")
	}
}

func assertAgyResumeReport(t *testing.T, f *fakeHerdr, index int, model, effort, conversation string) {
	t.Helper()
	wantID, wantCommand := agyTestRow, "agy --model "+model
	if effort != "" {
		wantCommand += " --effort " + effort
	}
	if conversation != "" {
		wantID = conversation
		wantCommand += " --conversation " + conversation
	}
	waitFor(t, "the agy resume report", func() bool { return len(f.trace("pane.report_agent_session")) > index })
	got := f.trace("pane.report_agent_session")
	if len(got) != index+1 || !strings.Contains(got[index], `"agent_session_id":"`+wantID+`"`) ||
		!strings.Contains(got[index], wantCommand+`"`) || (conversation == "" && strings.Contains(got[index], "--conversation")) {
		t.Fatalf("want report %d with session ID %s and command %q, got %v", index, wantID, wantCommand, got)
	}
}

func TestAgyPaneResumeAndTerminalControls(t *testing.T) {
	n, f, home := herdrNode(t)
	without := agyTestAgent(agyTestPane, home, "")
	seedAgents(t, n, f, without)
	const model = "test-model"
	n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, model, "", "")
	assertAgyResumeReport(t, f, 0, model, "", "")
	stubAgyNativePrompt(t, n, f, agyTestPane, agyTestID)
	agyTestCall(t, n, "session.send", agyTestRow, map[string]any{"text": "first\nsecond"})
	agyTestCall(t, n, "session.interrupt", agyTestRow, nil)
	assertTrace(t, f.trace("agent.prompt", "pane.send_keys", "pane.send_input"), []string{
		call("agent.prompt", map[string]any{"target": agyTestPane, "text": "first\nsecond"}),
		sendKeys(agyTestPane, "escape"),
	})
	f.reply("session.snapshot", snapshot(nil, nil, []any{agyTestAgent(agyTestPane, home, agyTestID)}, nil))
	listSessions(t, n)
	assertAgyResumeReport(t, f, 1, model, "", agyTestID)
}

func TestAgyPaneResumeBackfillTracksConversation(t *testing.T) {
	n, f, home := herdrNode(t)
	first := agyTestAgent(agyTestPane, home, agyTestID)
	seedAgents(t, n, f, first)
	const model = "test-model"
	const effort = "high"
	n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, model, effort, "")
	assertAgyResumeReport(t, f, 0, model, effort, agyTestID)
	launch, _ := n.launches.Of(agyTestPane)
	kept := launch.AgyConversation
	if kept != agyTestID { // what was reported is what the launch keeps (review on #10364)
		t.Fatalf("launch keeps conversation %q, reported %q", kept, agyTestID)
	}

	second := agyTestAgent(agyTestPane, home, agyOtherTestID)
	f.reply("session.snapshot", snapshot(nil, nil, []any{second}, nil))
	listSessions(t, n)
	assertAgyResumeReport(t, f, 1, model, effort, agyOtherTestID)

	duplicate := agyTestAgent("w1:p2", home, agyOtherTestID)
	f.reply("session.snapshot", snapshot(nil, nil, []any{second, duplicate}, nil))
	listSessions(t, n)
	assertAgyResumeReport(t, f, 2, model, effort, "")
}

func TestAgyPaneResumeRejectsAmbiguousReports(t *testing.T) {
	for _, tc := range []struct{ name, pane, id string }{
		{"conflicting_reports", agyTestPane, agyOtherTestID},
		{"duplicate_id", "w1:p2", agyTestID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID), agyTestAgent(tc.pane, home, tc.id))
			const model = "test-model"
			n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, model, "", "")
			assertAgyResumeReport(t, f, 0, model, "", "")
		})
	}
}

func TestAgyPaneKeepsCursorTerminalBehavior(t *testing.T) {
	n, f, home := herdrNode(t)
	cursorPaneAgent := agentOf(cursorAgent, agyTestID, proto.StatusIdle, agyTestPane, "w1:t1", "w1", home, "cursor")
	seedAgents(t, n, f, cursorPaneAgent)
	const cursorPaneRow = "cursor-w1-p1"
	items, _ := agyTestItems(t, n, cursorPaneRow, nil)
	if len(items) != 1 || items[0].ID != "cursor#0" || items[0].Kind != "notice" || strings.Contains(items[0].Text, "antigravity-cli") {
		t.Fatalf("cursor notice: %+v", items)
	}
	if _, err := request(t, n, "session.item", map[string]any{"session_id": cursorPaneRow, "item_id": items[0].ID}); err == nil {
		t.Fatal("Cursor unexpectedly expanded a transcript item")
	}
	agyTestCall(t, n, "session.watch", cursorPaneRow, nil)
	n.mu.Lock()
	w := n.watchBook.ActiveValue(cursorPaneRow)
	n.mu.Unlock()
	if w != nil {
		t.Fatal("Cursor unexpectedly started a transcript watch")
	}
	agyTestCall(t, n, "session.unwatch", cursorPaneRow, nil)
	agyTestCall(t, n, "session.send", cursorPaneRow, map[string]any{"text": "check the file"})
	agyTestCall(t, n, "session.interrupt", cursorPaneRow, nil)
	assertTrace(t, f.trace("agent.prompt", "pane.send_keys", "pane.send_input"), []string{
		call("agent.prompt", map[string]any{"target": agyTestPane, "text": "check the file"}),
		sendKeys(agyTestPane, "escape"),
	})
	if got := workAgentResume(cursorAgent, "cursor-agent", cursorPaneRow); got != "cursor-agent" {
		t.Fatalf("unlinked Cursor resume: %s", got)
	}
	if got := workAgentResume(cursorAgent, "cursor-agent", cursor.ECursorIDPrefix+agyTestID); got != "cursor-agent --resume "+agyTestID {
		t.Fatalf("linked Cursor resume: %s", got)
	}
}

// TestAgySubagentDetection verifies parent extraction wiring, metadata tool_use_id, and fail-closed <parent>@<subUUID> reads.
func TestAgySubagentDetection(t *testing.T) {
	const parentID, subConv, refTrunc, otherID = "11111111-2222-4333-8444-555555555555", "eeeeeeee-1111-4222-8333-444444444441", "eeeeeeee-1111-4222-8333-444444444443", "ffffffff-1111-4222-8333-444444444441"
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	root := n.agyDataRoot()
	agyTestFile(t, root, parentID, fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-15T10:00:00Z","content":"Investigate %s"}`+"\n"+
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-15T10:00:01Z","tool_calls":[{"name":"invoke_subagent","args":{"Role":"Researcher"}}]}`+"\n"+
		`{"step_index":2,"type":"GENERIC","created_at":"2026-12-15T10:00:02Z","content":"Subagent started: conversationId=%s"}`+"\n"+
		`{"step_index":3,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"truncated"}}]}`+"\n"+
		`{"step_index":4,"type":"GENERIC","content":"truncated preview","truncated_fields":["content"]}`+"\n", otherID, subConv))
	step4Out := filepath.Join(root, "brain", parentID, ".system_generated", "steps", "4", "output.txt")
	_ = os.MkdirAll(filepath.Dir(step4Out), 0o700)
	agyTestWrite(t, step4Out, "Created At: 2026-11-01\nOutput:\nconversationId: "+refTrunc+"\n")
	agyTestFile(t, root, subConv, `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-sub","content":"Findings ready"}`+"\n")
	agyTestFile(t, root, otherID, `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","content":"Unrelated"}`+"\n")
	info := n.agyParentSubagents(root, parentID)
	if !info.hasInvoke || !info.children[subConv] || !info.children[refTrunc] || info.children[otherID] {
		t.Fatalf("agyParentSubagents = %+v", info)
	}
	if meta, ok := n.agyTranscriptMetaIn(root, parentID, time.Date(2026, 12, 15, 10, 5, 0, 0, time.UTC), agyTranscriptPath); !ok || len(meta.subagents.Subagents()) == 0 || !strings.HasPrefix(meta.subagents.Subagents()[0].ToolUseID, "call_2@") {
		t.Fatalf("meta subagents missing tool_use_id: ok=%v subs=%+v", ok, meta.subagents.Subagents())
	}
	compSubID := agyAgent + "-" + parentID + "@" + subConv
	res, err, handled := n.agySubagentCall(context.Background(), "session.items", compSubID, json.RawMessage(`{}`))
	if page, ok := res.(map[string]any); !handled || err != nil || !ok || len(page["items"].([]proto.Item)) == 0 {
		t.Fatalf("companion session.items: handled=%v err=%v res=%#v", handled, err, res)
	}
	if infoRes, err, handled := n.agySubagentCall(context.Background(), "session.info", compSubID, json.RawMessage(`{}`)); !handled || err != nil || infoRes.(map[string]any)["model"] != "gemini-sub" {
		t.Fatalf("companion session.info: handled=%v err=%v res=%#v", handled, err, infoRes)
	}
	var rpcErr *rpc.Error
	if _, err, handled := n.agySubagentCall(context.Background(), "session.items", agyAgent+"-"+parentID+"@"+otherID, json.RawMessage(`{}`)); !handled || !errors.As(err, &rpcErr) || rpcErr.Code != codeNotFound {
		t.Fatalf("unauthorized subagent: handled=%v err=%v", handled, err)
	}
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, parentID))
	n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, "gemini-main", "", "")
	assertAgyResumeReport(t, f, 0, "gemini-main", "", parentID)
	if _, err, handled := n.agySubagentCall(context.Background(), "session.items", agyTestRow+"@"+subConv, json.RawMessage(`{}`)); !handled || err != nil {
		t.Fatalf("pane session.items: handled=%v err=%v", handled, err)
	}
	for _, m := range []string{"session.items", "session.unwatch"} {
		if _, err, handled := n.agySubagentCall(context.Background(), m, parentID+"@"+subConv, json.RawMessage(`{}`)); handled || err != nil {
			t.Fatalf("non-agy %s: handled=%v err=%v", m, handled, err)
		}
	}
}

func TestAgyPaneWatchIgnoresSubagentConversation(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	const (
		parentID   = agyTestID
		subSysID   = "aaaaaaaa-2222-4333-8444-555555555551"
		subRefID   = "aaaaaaaa-2222-4333-8444-555555555552"
		subRaceID  = "aaaaaaaa-2222-4333-8444-555555555553"
		subEmptyID = "aaaaaaaa-2222-4333-8444-555555555554"
	)

	parentFile := agyTestFile(t, n.agyDataRoot(), parentID, ""+
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-21T10:00:00Z","content":"Investigate issue"}`+"\n"+
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T10:00:01Z","model":"gemini-test","input_tokens":5000,"output_tokens":100,"content":"Spawning subagent.","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"inspect files"}}]}`+"\n")
	agyTestFile(t, n.agyDataRoot(), subSysID, ""+
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","created_at":"2026-11-21T10:00:02Z","content":"You are a subagent"}`+"\n"+
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T10:00:03Z","model":"gemini-sub","input_tokens":100,"output_tokens":20,"content":"Subagent working"}`+"\n")
	agyTestFile(t, n.agyDataRoot(), subEmptyID, `{"step_index":0,"type":"SYSTEM_MESSAGE"`)

	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, parentID))
	const model = "test-model"
	n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, model, "", "")
	assertAgyResumeReport(t, f, 0, model, "", parentID)

	initialItems, initialPage := agyTestItems(t, n, agyTestRow, nil)
	baseHistory := initialPage["history"].(string)
	if len(initialItems) != 3 || initialItems[0].Text != "Investigate issue" {
		t.Fatalf("initial parent items: %+v", initialItems)
	}

	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": initialPage["to_seq"]})
	t.Cleanup(func() { n.unwatch(agyTestRow) })
	n.mu.Lock()
	w := n.watchBook.ActiveValue(agyTestRow)
	n.mu.Unlock()

	// 1. Subagent PreInvocation overwrites herdr's reported conversation with subSysID.
	f.reply("session.snapshot", snapshot(nil, nil, []any{agyTestAgent(agyTestPane, home, subSysID)}, nil))
	rows := listSessions(t, n)
	for range 3 {
		n.pollAgyPane(w)
	}
	if spans := hub.spans(); len(spans) != 0 {
		t.Fatalf("subagent report triggered unexpected watch push/reset: %+v", spans)
	}
	items, page := agyTestItems(t, n, agyTestRow, nil)
	if page["history"] != baseHistory || len(items) != 3 || items[0].Text != "Investigate issue" {
		t.Fatalf("session.items switched away from parent during subagent: page=%+v items=%+v", page, items)
	}
	expanded := agyTestCall(t, n, "session.item", agyTestRow, map[string]any{"item_id": initialItems[0].ID}).(proto.Item)
	if expanded.Text != "Investigate issue" {
		t.Fatalf("session.item failed during subagent: %+v", expanded)
	}
	info := agyTestCall(t, n, "session.info", agyTestRow, nil).(map[string]any)
	if info["context_tokens"] != 5000 || info["output_tokens"] != 100 {
		t.Fatalf("session.info switched to subagent usage: %+v", info)
	}
	// listSessions and resume backfill must keep the parent conversation, not report subSysID.
	for _, row := range rows {
		if row.SessionID == agyTestRow && row.ContextTokens != 5000 {
			t.Fatalf("session list row switched to subagent usage: %+v", row)
		}
	}
	launch, _ := n.launches.Of(agyTestPane)
	keptResume := launch.AgyConversation
	if keptResume != parentID {
		t.Fatalf("launch AgyConversation = %q, want %q", keptResume, parentID)
	}
	if got := f.trace("pane.report_agent_session"); len(got) != 1 {
		t.Fatalf("resume report unexpectedly overwritten during subagent: %v", got)
	}

	// 2. While herdr still reports subSysID, parent appends invoke_subagent result (referencing subRefID)
	// and a follow-up reply: watcher must stream parent's new steps incrementally with NO reset.
	agyTestAppend(t, parentFile, ""+
		fmt.Sprintf(`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-11-21T10:00:04Z","content":"Launched subagent conversationId=%s"}`, subRefID)+"\n"+
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T10:00:05Z","content":"Parent continuing."}`+"\n")
	n.pollAgyPane(w)
	waitFor(t, "parent incremental update during subagent", func() bool { return len(hub.spans()) >= 1 })
	if spans := hub.spans(); len(spans) != 1 || spans[0].history != baseHistory || spans[0].fromSeq != 2 || spans[0].toSeq != 4 {
		t.Fatalf("parent update while subagent reported caused reset or wrong span: %+v", spans)
	}

	// 3. Subagent referenced by parent invoke_subagent (even if its transcript starts with USER_INPUT),
	// missing-transcript startup race, and partial in-progress transcript must all keep parent bound.
	agyTestFile(t, n.agyDataRoot(), subRefID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"child transcript"}`+"\n")
	for _, subID := range []string{subRefID, subRaceID, subEmptyID} {
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, subID))
		n.pollAgyPane(w)
		if spans := hub.spans(); len(spans) != 1 {
			t.Fatalf("subagent %s triggered watch push/reset: %+v", subID, spans)
		}
		if _, p := agyTestItems(t, n, agyTestRow, nil); p["history"] != baseHistory {
			t.Fatalf("subagent %s changed active history: got %q, want %q", subID, p["history"], baseHistory)
		}
	}

	// 4. Parent PreInvocation reports parentID again: no reset, same history.
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, parentID))
	n.pollAgyPane(w)
	if spans := hub.spans(); len(spans) != 1 {
		t.Fatalf("returning to parent triggered unexpected reset: %+v", spans)
	}
	if w.agy.conversation != parentID || w.agy.history != baseHistory {
		t.Fatalf("watch drifted from parent: conv=%q history=%q", w.agy.conversation, w.agy.history)
	}
}

func TestAgyPaneLegitimateConversationSwitches(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	const (
		subID    = "aaaaaaaa-3333-4444-8555-666666666661"
		parentID = agyTestID
		nextID   = agyOtherTestID
	)
	agyTestFile(t, n.agyDataRoot(), subID, `{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"Subagent first"}`+"\n")
	agyTestFile(t, n.agyDataRoot(), parentID, ""+
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Parent task"}`+"\n"+
		`{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"help"}}]}`+"\n")

	// 1. First bind must not bind to a subagent conversation.
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, subID))
	items, _ := agyTestItems(t, n, agyTestRow, nil)
	if len(items) != 1 || items[0].Kind != "notice" {
		t.Fatalf("initial subagent report should remain unbound notice, got: %+v", items)
	}

	// 2. First bind to the real parent conversation succeeds.
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, parentID))
	items, page := agyTestItems(t, n, agyTestRow, nil)
	if len(items) != 2 || items[0].Text != "Parent task" {
		t.Fatalf("first bind to parent failed: %+v", items)
	}
	parentHistory := page["history"].(string)

	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": page["to_seq"]})
	t.Cleanup(func() { n.unwatch(agyTestRow) })
	n.mu.Lock()
	w := n.watchBook.ActiveValue(agyTestRow)
	n.mu.Unlock()

	// Subagent report while bound is ignored.
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, subID))
	n.pollAgyPane(w)
	if spans := hub.spans(); len(spans) != 0 {
		t.Fatalf("subagent triggered push: %+v", spans)
	}

	// 3. Legitimate user switch (e.g. /clear -> new conversation): held while line 0 is incomplete,
	// then switches cleanly once step 0 USER_INPUT is complete.
	nextFile := agyTestFile(t, n.agyDataRoot(), nextID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Fresh`)
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, nextID))
	n.pollAgyPane(w)
	if spans := hub.spans(); len(spans) != 0 {
		t.Fatalf("incomplete new transcript caused premature reset: %+v", spans)
	}
	if _, p := agyTestItems(t, n, agyTestRow, nil); p["history"] != parentHistory {
		t.Fatalf("incomplete new transcript replaced parent history: %q", p["history"])
	}

	agyTestWrite(t, nextFile, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Fresh conversation"}`+"\n")
	waitFor(t, "legitimate switch to new conversation", func() bool { return len(hub.spans()) >= 1 })
	spans := hub.spans()
	got, _ := agyTestItems(t, n, agyTestRow, nil)
	wantNextHistory := agyStepsHistory(nextID).Token()
	if len(spans) != 1 || spans[0].n != 0 || spans[0].fromSeq != 1 || spans[0].toSeq != 1 || spans[0].history != wantNextHistory || len(got) != 1 || got[0].Text != "Fresh conversation" {
		t.Fatalf("legitimate switch failed: spans=%+v items=%+v", spans, got)
	}

	// 4. Cross-pane ambiguity on the bound parent while reporting a subagent must not keep the ambiguous parent.
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, subID), agyTestAgent("w1:p2", home, nextID))
	items, _ = agyTestItems(t, n, agyTestRow, nil)
	if len(items) != 1 || items[0].Kind != "notice" {
		t.Fatalf("cross-pane ambiguity on bound parent was not cleared: %+v", items)
	}

	// 5. A conversation whose first step is a SYSTEM-sourced wake/background USER_INPUT must not be
	// misclassified as a subagent: both first bind (session.items, session.info, resume) and switching
	// from an already-bound parent conversation must succeed.
	const wakeID = "bbbbbbbb-3333-4444-8555-666666666662"
	agyTestFile(t, n.agyDataRoot(), wakeID, ""+
		`{"step_index":0,"type":"USER_INPUT","source":"SYSTEM","created_at":"2026-11-21T11:00:00Z","content":"Background wake prompt"}`+"\n"+
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T11:00:01Z","model":"gemini-wake","input_tokens":1200,"output_tokens":40,"content":"Handled background wake."}`+"\n")

	// First bind on an unbound pane (pane was cleared by ambiguity above).
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, wakeID))
	items, wakePage := agyTestItems(t, n, agyTestRow, nil)
	if len(items) != 1 || items[0].Text != "Handled background wake." || wakePage["history"] != agyStepsHistory(wakeID).Token() {
		t.Fatalf("first bind to SYSTEM-sourced USER_INPUT conversation failed: page=%+v items=%+v", wakePage, items)
	}
	info := agyTestCall(t, n, "session.info", agyTestRow, nil).(map[string]any)
	if info["context_tokens"] != 1200 || info["output_tokens"] != 40 {
		t.Fatalf("session.info for SYSTEM-sourced USER_INPUT conversation = %+v", info)
	}
	const resumeModel = "test-model"
	n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, resumeModel, "", "")
	assertAgyResumeReport(t, f, 0, resumeModel, "", wakeID)

	// Switch from a bound parent conversation (which previously invoked a subagent) to wakeID.
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, parentID))
	if _, p := agyTestItems(t, n, agyTestRow, nil); p["history"] != parentHistory {
		t.Fatalf("rebind to parent failed: %+v", p)
	}
	n.pollAgyPane(w)
	waitFor(t, "watch rebounds to parent", func() bool {
		spans := hub.spans()
		return len(spans) > 0 && spans[len(spans)-1].history == parentHistory
	})
	beforeSwitch := len(hub.spans())
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, wakeID))
	n.pollAgyPane(w)
	waitFor(t, "switch from parent to SYSTEM-sourced USER_INPUT conversation", func() bool { return len(hub.spans()) > beforeSwitch })
	lastSpan := hub.spans()[len(hub.spans())-1]
	switchedItems, _ := agyTestItems(t, n, agyTestRow, nil)
	if lastSpan.n != 0 || lastSpan.fromSeq != 2 || lastSpan.toSeq != 2 || lastSpan.history != agyStepsHistory(wakeID).Token() ||
		len(switchedItems) != 1 || switchedItems[0].Text != "Handled background wake." {
		t.Fatalf("switch to SYSTEM-sourced USER_INPUT conversation failed: span=%+v items=%+v", lastSpan, switchedItems)
	}
}

func TestAgySubagentColdBindResolvesParent(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	const (
		parentID     = agyTestID
		childID      = "aaaaaaaa-4444-4444-8555-666666666661"
		grandchildID = "aaaaaaaa-4444-4444-8555-666666666662"
		cycleA       = "aaaaaaaa-4444-4444-8555-666666666663"
		cycleB       = "aaaaaaaa-4444-4444-8555-666666666664"
	)
	root := n.agyDataRoot()
	agyTestFile(t, root, parentID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Main task"}`+"\n"+
		`{"step_index":1,"type":"PLANNER_RESPONSE","content":"Running subagent"}`+"\n")
	agyTestFile(t, root, childID, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentID))
	agyTestFile(t, root, grandchildID, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", childID))
	agyTestFile(t, root, cycleA, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", cycleB))
	agyTestFile(t, root, cycleB, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", cycleA))

	resetBound := func() { n.mu.Lock(); n.panes.LookAgy("", agyTestPane); n.mu.Unlock() }
	for _, id := range []string{childID, grandchildID} {
		resetBound()
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, id))
		if items, page := agyTestItems(t, n, agyTestRow, nil); len(items) != 2 || items[0].Text != "Main task" || page["history"] != agyStepsHistory(parentID).Token() {
			t.Fatalf("cold bind %s did not resolve parent: page=%+v items=%+v", id, page, items)
		}
	}
	for _, agents := range [][]any{{agyTestAgent(agyTestPane, home, cycleA)}, {agyTestAgent(agyTestPane, home, childID), agyTestAgent("w1:p2", home, parentID)}} {
		resetBound()
		seedAgents(t, n, f, agents...)
		if items, _ := agyTestItems(t, n, agyTestRow, nil); len(items) != 1 || items[0].Kind != "notice" {
			t.Fatalf("expected unbound notice, got: %+v", items)
		}
	}
}

type blockingPeerWriter struct {
	onFirstWrite sync.Once
	started      chan struct{}
	release      <-chan struct{}
}

func (b *blockingPeerWriter) Write(p []byte) (int, error) {
	b.onFirstWrite.Do(func() {
		close(b.started)
		<-b.release
	})
	return len(p), nil
}

func TestAgyPaneResetSendsLightweightHistorySignalWithoutFullReplay(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))

	// Build a long multi-turn conversation (>500 steps so a full replay from since=0 would span multiple batches).
	var initial strings.Builder
	const turns = 150
	step := 0
	payload := strings.Repeat("history-payload-", 40)
	for turn := range turns {
		fmt.Fprintf(&initial, `{"step_index":%d,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-29T00:00:00Z","content":"Turn %d"}`+"\n", step, turn)
		step++
		fmt.Fprintf(&initial, `{"step_index":%d,"type":"GENERIC","status":"DONE","created_at":"2026-11-29T00:00:01Z","content":%q}`+"\n", step, payload)
		step++
		fmt.Fprintf(&initial, `{"step_index":%d,"type":"GENERIC","status":"DONE","created_at":"2026-11-29T00:00:02Z","content":%q}`+"\n", step, payload)
		step++
		fmt.Fprintf(&initial, `{"step_index":%d,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-29T00:00:03Z","content":"Answer %d %s"}`+"\n", step, turn, payload)
		step++
	}
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, initial.String())
	_, firstPage := agyTestItems(t, n, agyTestRow, map[string]any{"turns": 2, "fold_work": true})
	baseHistory := firstPage["history"].(string)
	baseToSeq := firstPage["to_seq"].(int)
	if baseToSeq != step {
		t.Fatalf("initial to_seq = %d, want %d", baseToSeq, step)
	}

	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": baseToSeq})
	t.Cleanup(func() { n.unwatch(agyTestRow) })

	// Rewrite an already-settled step to force a history token change (reset).
	rewritten := strings.Replace(initial.String(), `"Answer 0 `, `"Rewritten 0 `, 1)
	agyTestWrite(t, file, rewritten)
	waitFor(t, "history reset notification reaches hub", func() bool { return len(hub.spans()) >= 1 })

	// Polling again on the unchanged file must not emit any extra batches.
	n.mu.Lock()
	w := n.watchBook.ActiveValue(agyTestRow)
	n.mu.Unlock()
	n.pollAgyPane(w)

	_, resetPage := agyTestItems(t, n, agyTestRow, map[string]any{"turns": 2, "fold_work": true})
	resetHistory := resetPage["history"].(string)
	if resetHistory == baseHistory {
		t.Fatalf("expected rewritten settled step to change history token, still %q", resetHistory)
	}
	if hasMore, _ := resetPage["has_more"].(bool); !hasMore {
		t.Fatalf("expected paged latest window to report has_more=true, got %+v", resetPage)
	}
	spans := hub.spans()
	if len(spans) != 1 {
		t.Fatalf("reset emitted %d batches, want 1 lightweight reset notification: %+v", len(spans), spans)
	}
	if got := spans[0]; got.n != 0 || got.history != resetHistory || got.fromSeq != step || got.toSeq != step {
		t.Fatalf("reset notification = %+v, want {n:0 history:%q fromSeq:%d toSeq:%d}", got, resetHistory, step, step)
	}
	if pushedItems := hub.got(); len(pushedItems) != 0 {
		t.Fatalf("reset flooded %d unfolded items, want 0", len(pushedItems))
	}

	// Normal incremental streaming and in-place RUNNING->DONE stepHashes updates continue cleanly after reset.
	fmt.Fprintf(&initial, "") // keep builder clear of unintended use
	runningLine := fmt.Sprintf(`{"step_index":%d,"type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-11-29T00:01:00Z","content":"Working..."}`+"\n", step)
	agyTestAppend(t, file, runningLine)
	waitFor(t, "incremental append after reset", func() bool { return len(hub.spans()) >= 2 })
	if batch := hub.spans()[1]; batch.history != resetHistory || batch.fromSeq != step || batch.toSeq != step+1 || batch.n != 1 {
		t.Fatalf("incremental append after reset = %+v", batch)
	}

	doneLine := fmt.Sprintf(`{"step_index":%d,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-29T00:01:00Z","content":"Done after reset."}`+"\n", step)
	agyTestAppend(t, file, doneLine)
	waitFor(t, "in-place RUNNING->DONE after reset", func() bool { return len(hub.spans()) >= 3 })
	if batch := hub.spans()[2]; batch.history != resetHistory || batch.fromSeq != step+1 || batch.toSeq != step+1 || batch.n != 1 {
		t.Fatalf("in-place RUNNING->DONE after reset = %+v", batch)
	}
	if items := hub.got(); len(items) != 2 || items[1].Text != "Done after reset." {
		t.Fatalf("streamed items after reset = %+v", items)
	}
}

func TestAgyPaneSessionItemsNotBlockedBySlowWatchPush(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))

	const first = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-29T00:00:00Z","content":"Hello"}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-29T00:00:01Z","content":"World"}` + "\n"
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, first)
	items, page := agyTestItems(t, n, agyTestRow, nil)
	if len(items) != 2 {
		t.Fatalf("initial items = %+v", items)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	n.peer = rpc.New("n", &blockingPeerWriter{started: started, release: release})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := &watch{
		cancel: cancel,
		ctx:    ctx,
		parent: ctx,
		id:     agyTestRow,
		agy:    &agyWatch{pane: agyTestPane, since: page["to_seq"].(int), history: page["history"].(string)},
	}

	agyTestAppend(t, file, `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-29T00:00:02Z","content":"Slow push"}`+"\n")
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		n.pollAgyPane(w)
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("pollAgyPane did not reach blocking NotifyContext")
	}

	// While pollAgyPane holds pushLock(agyTestRow) across the blocked NotifyContext,
	// foreground session.items, session.item, and agyEchoBase must complete without waiting.
	readDone := make(chan error, 1)
	go func() {
		gotItems, _ := agyTestItems(t, n, agyTestRow, map[string]any{"turns": 2, "fold_work": true})
		if len(gotItems) < 3 {
			readDone <- fmt.Errorf("session.items returned %d items, want >= 3", len(gotItems))
			return
		}
		item := agyTestCall(t, n, "session.item", agyTestRow, map[string]any{"item_id": items[1].ID}).(proto.Item)
		if item.Text != "World" {
			readDone <- fmt.Errorf("session.item text = %q, want World", item.Text)
			return
		}
		base := n.agyEchoBase(agyTestRow, agyTestPane)
		if base.seq < 3 {
			readDone <- fmt.Errorf("agyEchoBase seq = %d, want >= 3", base.seq)
			return
		}
		readDone <- nil
	}()

	select {
	case err := <-readDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("foreground session.items / session.item / agyEchoBase blocked on watcher pushLock")
	}

	close(release)
	select {
	case <-pollDone:
	case <-time.After(5 * time.Second):
		t.Fatal("pollAgyPane did not finish after releasing peer write")
	}
}

func TestAgyPaneWatchRebuildInitialPushesInPlaceUpdate(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))

	const (
		step0    = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-11-30T00:00:00Z","content":"Explain the failure"}` + "\n"
		step1Run = `{"step_index":1,"type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-11-30T00:00:01Z","thinking":"Checking logs...","content":""}` + "\n"
		step1End = `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T00:00:01Z","thinking":"Checking logs...","content":"Here is the completed reply."}` + "\n"
	)

	file := agyTestFile(t, n.agyDataRoot(), agyTestID, step0+step1Run)
	_, initialPage := agyTestItems(t, n, agyTestRow, nil)
	baseHistory := initialPage["history"].(string)
	baseSeq := initialPage["to_seq"].(int)
	if baseSeq != 2 {
		t.Fatalf("initial to_seq = %d, want 2", baseSeq)
	}

	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": baseSeq})
	// Tear down the watch to simulate a reconnect/rebuild window.
	agyTestCall(t, n, "session.unwatch", agyTestRow, nil)

	// While unwatched, the RUNNING step completes in place at the same seq with final text.
	agyTestAppend(t, file, step1End)
	// Even if another reader calls session.items during the rebuild gap, it must not clobber
	// the previous watch's delivered step-hash baseline.
	itemsDuringGap, pageDuringGap := agyTestItems(t, n, agyTestRow, nil)
	if pageDuringGap["history"] != baseHistory {
		t.Fatalf("in-place RUNNING->DONE changed history: got %q, want %q", pageDuringGap["history"], baseHistory)
	}
	if len(itemsDuringGap) != 3 || itemsDuringGap[2].Text != "Here is the completed reply." {
		t.Fatalf("items during gap = %+v", itemsDuringGap)
	}

	// Rebuild the watch with the client's since_seq (initial == true, since > 0).
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": baseSeq})
	t.Cleanup(func() { n.unwatch(agyTestRow) })

	waitFor(t, "rebuilt watch pushes same-seq completion", func() bool { return len(hub.spans()) >= 1 })
	spans := hub.spans()
	if len(spans) != 1 {
		t.Fatalf("rebuilt watch emitted %d spans, want 1: %+v", len(spans), spans)
	}
	if spans[0].history != baseHistory || spans[0].fromSeq != baseSeq || spans[0].toSeq != baseSeq {
		t.Fatalf("rebuilt watch span = %+v, want history=%q from=%d to=%d", spans[0], baseHistory, baseSeq, baseSeq)
	}
	var sawReply bool
	for _, it := range hub.got() {
		if it.Seq == baseSeq && it.Kind == proto.KindText && it.Text == "Here is the completed reply." {
			sawReply = true
		}
	}
	if !sawReply {
		t.Fatalf("rebuilt watch did not push completed reply item: %+v", hub.got())
	}

	// Subsequent unchanged poll must not re-push the same step.
	n.mu.Lock()
	w := n.watchBook.ActiveValue(agyTestRow)
	n.mu.Unlock()
	n.pollAgyPane(w)
	if got := hub.spans(); len(got) != 1 {
		t.Fatalf("unchanged poll after watch rebuild emitted extra spans: %+v", got)
	}

	// Also verify a watch rebuild after a history-changing settled rewrite during an unwatch gap
	// emits a lightweight reset signal instead of silently pinning the new history as baseline.
	agyTestCall(t, n, "session.unwatch", agyTestRow, nil)
	const step1Rewritten = `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T00:00:01Z","thinking":"Checking logs...","content":"Rewritten after settle."}` + "\n"
	agyTestWrite(t, file, step0+step1Rewritten)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": baseSeq})
	waitFor(t, "rebuilt watch emits history reset after rewrite during gap", func() bool { return len(hub.spans()) >= 2 })
	_, rewrittenPage := agyTestItems(t, n, agyTestRow, nil)
	rewrittenHistory := rewrittenPage["history"].(string)
	if batch := hub.spans()[1]; batch.history != rewrittenHistory || batch.history == baseHistory || batch.n != 0 || batch.fromSeq != baseSeq || batch.toSeq != baseSeq {
		t.Fatalf("rebuild after rewrite span = %+v, want lightweight reset to %q", batch, rewrittenHistory)
	}
	agyTestCall(t, n, "session.unwatch", agyTestRow, nil)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": baseSeq, "history": strings.Replace(rewrittenHistory, "context-resources-v3", "context-resources-v2", 1)})
	waitFor(t, "stale client history emits reset", func() bool { return len(hub.spans()) >= 3 })
	if batch := hub.spans()[2]; batch.history != rewrittenHistory || batch.n != 0 || batch.fromSeq != baseSeq || batch.toSeq != baseSeq {
		t.Fatalf("stale client history span = %+v, want lightweight reset to %q", batch, rewrittenHistory)
	}
	agyTestCall(t, n, "session.unwatch", agyTestRow, nil)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": baseSeq, "history": rewrittenHistory})
	if got := hub.spans(); len(got) != 3 {
		t.Fatalf("matching client history emitted extra spans: %+v", got)
	}
}

func TestAgyPaneColdInitialWatchWithSincePushesBoundedLastTurn(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))

	const transcriptData = "" +
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-11-30T00:00:00Z","content":"Older turn prompt"}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T00:00:01Z","content":"Older turn reply"}` + "\n" +
		`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-11-30T00:01:00Z","content":"Latest turn prompt"}` + "\n" +
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T00:01:01Z","thinking":"Reasoning...","content":"Latest turn reply"}` + "\n"
	agyTestFile(t, n.agyDataRoot(), agyTestID, transcriptData)

	// Start watch directly with since_seq=4 without any prior session.items or watch baseline
	// (simulating a watch rebuilt after a node restart).
	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": 4})
	t.Cleanup(func() { n.unwatch(agyTestRow) })

	waitFor(t, "cold initial watch pushes bounded trailing turn", func() bool { return len(hub.spans()) >= 1 })
	spans := hub.spans()
	if len(spans) != 1 || spans[0].fromSeq != 4 || spans[0].toSeq != 4 {
		t.Fatalf("cold initial watch spans = %+v", spans)
	}
	got := hub.got()
	var sawLatestReply bool
	for _, it := range got {
		if it.Seq < 3 {
			t.Fatalf("cold initial watch leaked older turn item: %+v", got)
		}
		if it.Seq == 4 && it.Kind == proto.KindText && it.Text == "Latest turn reply" {
			sawLatestReply = true
		}
	}
	if !sawLatestReply {
		t.Fatalf("cold initial watch missed latest turn reply: %+v", got)
	}

	// Polling again with no changes must emit nothing further.
	n.mu.Lock()
	w := n.watchBook.ActiveValue(agyTestRow)
	n.mu.Unlock()
	n.pollAgyPane(w)
	if len(hub.spans()) != 1 {
		t.Fatalf("unchanged poll after cold watch emitted extra spans: %+v", hub.spans())
	}
}

func TestAgyPaneRecoversExternalOutputWithoutTruncatedFields(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))

	output := filepath.Join(n.agyDataRoot(), "brain", agyTestID, ".system_generated", "steps", "2", "output.txt")
	if err := os.MkdirAll(filepath.Dir(output), 0o700); err != nil {
		t.Fatal(err)
	}
	fullBody := "FULL_EXTERNAL_BODY_" + strings.Repeat("Z", 12000)
	agyTestWrite(t, output, "Created At: 2026-12-03T11:39:21+08:00\nCompleted At: 2026-12-03T11:39:24+08:00\nCommand exited with code 0.\n\nCommand output:\n"+fullBody)

	preview := fmt.Sprintf(
		"Created At: 2026-12-03T11:39:21+08:00\nCompleted At: 2026-12-03T11:39:24+08:00\nThe tool's output was truncated due to being too long. You can find the full output in a file at file://%s.\n\nHere is a short preview.",
		filepath.ToSlash(output),
	)
	transcriptData := "" +
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-03T11:39:00Z","content":"run tool"}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-03T11:39:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"rg x"}}]}` + "\n" +
		fmt.Sprintf(`{"step_index":2,"type":"GENERIC","created_at":"2026-12-03T11:39:21Z","content":%q}`, preview) + "\n"
	agyTestFile(t, n.agyDataRoot(), agyTestID, transcriptData)

	items, _ := agyTestItems(t, n, agyTestRow, map[string]any{"limit": 10})
	var res proto.Item
	for _, it := range items {
		if it.Kind == proto.KindToolResult {
			res = it
			break
		}
	}
	if res.ID == "" || res.FullSize == 0 {
		t.Fatalf("expected tool_result with full_size > 0, got %+v", res)
	}
	full := agyTestCall(t, n, "session.item", agyTestRow, map[string]any{"item_id": res.ID}).(proto.Item)
	if !strings.Contains(full.Text, fullBody) || strings.Contains(full.Text, "You can find the full output") {
		t.Fatalf("session.item did not hydrate external output.txt: len=%d", len(full.Text))
	}
}

func TestAgyParentSubagentExtractionEdgeCases(t *testing.T) {
	const (
		parentID          = "11111111-2222-4333-8444-555555555555"
		subAfterSystem    = "aaaaaaaa-9999-4111-8222-333333333301"
		unrelatedReadFile = "bbbbbbbb-9999-4111-8222-333333333302"
		subAfterCkpt      = "aaaaaaaa-9999-4111-8222-333333333303"
		subEncodedSend    = "aaaaaaaa-9999-4111-8222-333333333304"
		subEncodedManage  = "aaaaaaaa-9999-4111-8222-333333333305"
		subExternalNotice = "aaaaaaaa-9999-4111-8222-333333333306"
		subHeaderNotice   = "aaaaaaaa-9999-4111-8222-333333333307"
	)
	root := t.TempDir()
	extOut := filepath.Join(root, "brain", parentID, ".system_generated", "steps", "12", "output.txt")
	if err := os.MkdirAll(filepath.Dir(extOut), 0o700); err != nil {
		t.Fatal(err)
	}
	agyTestWrite(t, extOut, "Created At: 2026-12-10T08:00:00Z\nOutput:\nconversationId: "+subExternalNotice+"\n")
	extPreview := fmt.Sprintf(
		"The tool's output was truncated due to being too long. You can find the full output in a file at file://%s.\n\nPreview without UUID.",
		filepath.ToSlash(extOut),
	)
	headerExtOut := filepath.Join(root, "brain", parentID, ".system_generated", "steps", "14", "output.txt")
	if err := os.MkdirAll(filepath.Dir(headerExtOut), 0o700); err != nil {
		t.Fatal(err)
	}
	agyTestWrite(t, headerExtOut, "Created At: 2026-12-10T08:01:00Z\nCompleted At: 2026-12-10T08:01:01Z\nOutput:\nconversationId: "+subHeaderNotice+"\n")
	headerExtPreview := fmt.Sprintf(
		"Created At: 2026-12-10T08:01:00Z\nCompleted At: 2026-12-10T08:01:01Z\nThe tool's output was truncated due to being too long. You can find the full output in a file at file://%s.\n\nPreview without UUID.",
		filepath.ToSlash(headerExtOut),
	)

	parentTranscript := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"work"}`,
		// 1. Parallel [invoke_subagent, read_file]: read_file finishes first (index 3),
		//    then SYSTEM_MESSAGE (index 4), then shifted invoke_subagent result (index 5).
		`{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"sub"}},{"name":"read_file","args":{"Path":"a.go"}}]}`,
		fmt.Sprintf(`{"step_index":3,"type":"GENERIC","content":"file mentions %s"}`, unrelatedReadFile),
		`{"step_index":4,"type":"SYSTEM_MESSAGE","content":"background task finished"}`,
		fmt.Sprintf(`{"step_index":5,"type":"GENERIC","content":"Subagent started: conversationId=%s"}`, subAfterSystem),
		// 2. Intervening CHECKPOINT shifts GENERIC step index for parallel [invoke_subagent, read_file].
		`{"step_index":6,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"ckpt"}},{"name":"read_file","args":{"Path":"b.go"}}]}`,
		`{"step_index":7,"type":"CHECKPOINT","content":"compacted"}`,
		fmt.Sprintf(`{"step_index":8,"type":"GENERIC","content":"conversationId: %s"}`, subAfterCkpt),
		// 3. Double-JSON-encoded send_message.Recipient and manage_subagents.ConversationIds.
		fmt.Sprintf(`{"step_index":9,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"send_message","args":{"Recipient":%q,"Message":"\"hi\""}},{"name":"manage_subagents","args":{"Action":"\"kill\"","ConversationIds":%q}}]}`,
			fmt.Sprintf("%q", subEncodedSend), fmt.Sprintf("[%q]", subEncodedManage)),
		// 4. Externalized invoke_subagent output notice without truncated_fields (and must not add parentID from file:// path).
		`{"step_index":11,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"ext"}}]}`,
		fmt.Sprintf(`{"step_index":12,"type":"GENERIC","content":%q}`, extPreview),
		// 5. Header-wrapped (Created At / Completed At) externalized invoke_subagent output notice without truncated_fields.
		`{"step_index":13,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"ext-hdr"}}]}`,
		fmt.Sprintf(`{"step_index":14,"type":"GENERIC","content":%q}`, headerExtPreview),
	}, "\n") + "\n"
	agyTestFile(t, root, parentID, parentTranscript)

	var n Node
	info := n.agyParentSubagents(root, parentID)
	if !info.hasInvoke {
		t.Fatalf("expected hasInvoke=true")
	}
	for _, want := range []string{subAfterSystem, subAfterCkpt, subEncodedSend, subEncodedManage, subExternalNotice, subHeaderNotice} {
		if !info.children[want] {
			t.Errorf("missing expected child subagent %s in extracted children: %v", want, info.children)
		}
	}
	if info.children[unrelatedReadFile] {
		t.Errorf("unrelated UUID %s from read_file result must not be treated as child subagent", unrelatedReadFile)
	}
	if info.children[parentID] {
		t.Errorf("parent conversation UUID %s from external output file path must not be added as a child subagent", parentID)
	}
}

func TestAgySubagentHookAndHerdrDisagreementKeepsPaneBound(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	const (
		parentID, otherParent               = agyTestID, agyOtherTestID
		subA, subB                          = "aaaaaaaa-5555-4444-8555-666666666661", "aaaaaaaa-5555-4444-8555-666666666662"
		clearedOld, clearedSub, freshParent = "aaaaaaaa-5555-4444-8555-666666666665", "aaaaaaaa-5555-4444-8555-666666666666", "aaaaaaaa-5555-4444-8555-666666666667"
	)
	root := n.agyDataRoot()
	agyTestFile(t, root, parentID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-15T14:20:00Z","content":"Main task"}`+"\n"+
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-15T14:20:01Z","content":"Dispatching.","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"w"}}]}`+"\n")
	for _, id := range []string{otherParent, clearedOld, freshParent} {
		agyTestFile(t, root, id, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"User"}`+"\n")
	}
	for id, sender := range map[string]string{subA: parentID, subB: parentID, clearedSub: clearedOld} {
		agyTestFile(t, root, id, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", sender))
	}
	setHook := func(conv, ev string) {
		seedAgyReport(n, agyTestPane, panes.NewAgyReport(conv, "", ev, time.Now()))
	}
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, parentID))
	n.hookReport(agyTestPane, "PreInvocation", parentID)
	_, page := agyTestItems(t, n, agyTestRow, nil)
	baseHistory := page["history"].(string)
	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": page["to_seq"]})
	t.Cleanup(func() { n.unwatch(agyTestRow) })
	n.mu.Lock()
	w := n.watchBook.ActiveValue(agyTestRow)
	n.mu.Unlock()

	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, subA))
	n.pollAgyPane(w)
	if _, p := agyTestItems(t, n, agyTestRow, nil); len(hub.spans()) != 0 || n.agyConversation(agyTestRow, agyTestPane) != parentID || p["history"] != baseHistory {
		t.Fatalf("herdr=subA, hook=parent failed: spans=%+v history=%q", hub.spans(), p["history"])
	}
	setHook(subB, "PostToolUse")
	n.pollAgyPane(w)
	if len(hub.spans()) != 0 || n.agyConversation(agyTestRow, agyTestPane) != parentID {
		t.Fatalf("herdr=subA, hook=subB failed: spans=%+v", hub.spans())
	}
	n.panes.LookAgy("", agyTestPane) // no row speaks for the pane: its binding ends
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, subA), agyTestAgent("w1:p2", home, parentID))
	if got := n.agyConversation(agyTestRow, agyTestPane); got != "" {
		t.Fatalf("cross-pane conflict = %q, want empty", got)
	}
	setHook(parentID, "PreInvocation")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, otherParent))
	if got := n.agyConversation(agyTestRow, agyTestPane); got != "" {
		t.Fatalf("genuine disagreement = %q, want empty", got)
	}
	seedAgyCleared(n, agyTestPane, clearedOld)
	setHook(freshParent, "PreInvocation")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, clearedSub))
	if got := n.agyConversation(agyTestRow, agyTestPane); got != freshParent {
		t.Fatalf("cleared subagent + freshParent = %q, want %q", got, freshParent)
	}
}

func TestAgyPerfOptimizationsPreserveSemantics(t *testing.T) {
	const conv = "11111111-7777-4333-8444-555555555555"
	for _, tc := range []struct {
		in   string
		want bool
	}{{"plain text", false}, {"http://example.com", false}, {"[a](file:///tmp/x)", true}, {"[a](FILE:///tmp/x)", true}, {"see FiLe://localhost/tmp/x", true}} {
		if got := containsFileScheme(tc.in); got != tc.want {
			t.Fatalf("containsFileScheme(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	if trimAgySpace("\uFEFF\u00A0\u3000 hello \u2003\n") != "hello" || !isAgyCompactCommand(" /COMPACT focus ") || !isAgyCompactCommand("/compact") || isAgyCompactCommand("/compactness") {
		t.Fatal("text helper edge case mismatch")
	}
	raw := []byte(strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-15T10:00:00Z","content":"Investigate issue"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-15T10:00:01Z","model":"gemini-test","input_tokens":4000,"output_tokens":80,"tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test\""}},{"name":"read_file","args":{"Path":"\"a.go\""}}]}`,
		`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":"2026-12-15T10:00:02Z","content":"file contents"}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-15T10:00:02Z","content":"ok"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-15T10:00:03Z","model":"gemini-test","input_tokens":5000,"output_tokens":120,"content":"All checks passed cleanly."}`,
		`{"step_index":5,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-15T10:01:00Z","content":"/compact"}`,
		`{"step_index":6,"type":"CHECKPOINT","created_at":"2026-12-15T10:01:01Z","content":"summary"}`,
		`{"step_index":7,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-15T10:01:02Z","tool_calls":[{"name":"read_file","args":{"Path":"\"b.go\""}}]}`,
	}, "\n") + "\n")
	fullSteps, _ := parseAgySteps(raw, conv)
	uFull, uMeta := extractAgyUsage(fullSteps), extractAgyUsage(parseAgyStepsMeta(raw, conv))
	if len(fullSteps) != len(parseAgyStepsMeta(raw, conv)) || uFull.Model() != uMeta.Model() || uFull.ContextTokens() != uMeta.ContextTokens() || uFull.OutputTokens() != uMeta.OutputTokens() || uFull.Turns() != uMeta.Turns() || uFull.Compactions() != uMeta.Compactions() || uFull.LastInput() != uMeta.LastInput() || len(uFull.Checkpoints()) != len(uMeta.Checkpoints()) || agytranscript.SummarizeTurn(fullSteps) != agytranscript.SummarizeTurn(parseAgyStepsMeta(raw, conv)) {
		t.Fatalf("meta/full mismatch: usage=%+v/%+v", uMeta, uFull)
	}
	dir := t.TempDir()
	logPath, recent, key := agyTestFile(t, dir, conv, string(raw)), time.Now(), filepath.Join(dir, conv)
	_ = os.Chtimes(logPath, recent, recent)
	var n Node
	root, err := agyBrain(dir, conv)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	h1, _, err1 := n.agyRead(root, key, conv, nil)
	h2, _, err2 := n.agyRead(root, key, conv, nil)
	if err1 != nil || err2 != nil || h1.Token() != h2.Token() || len(h1.Items()) != len(h2.Items()) {
		t.Fatalf("unsettled unchanged agyRead mismatch: err1=%v err2=%v tok1=%q tok2=%q", err1, err2, h1.Token(), h2.Token())
	}
	if metaSnap, ok := n.agyTranscriptMetaIn(dir, conv, recent.Add(100*time.Millisecond).UTC(), agyTranscriptPath); !ok || metaSnap.OutputTokens() != 200 || metaSnap.Turn().Activity() == "" {
		t.Fatalf("meta from warm snapshot = (%+v, %v)", metaSnap, ok)
	}
	rewritten := strings.Replace(string(raw), "All checks passed cleanly.", "Different reply text here.", 1)
	if len(rewritten) != len(raw) {
		t.Fatal("test fixture must keep equal length")
	}
	agyTestWrite(t, logPath, rewritten)
	_ = os.Chtimes(logPath, recent, recent)
	if metaRewrite, ok := n.agyTranscriptMetaIn(dir, conv, recent.Add(200*time.Millisecond).UTC(), agyTranscriptPath); !ok || !strings.Contains(metaRewrite.Turn().LastText(), "Different reply text here.") {
		t.Fatalf("same-second rewrite not detected by agyTranscriptMetaIn: (%+v, %v)", metaRewrite, ok)
	}
	if h3, _, err := n.agyRead(root, key, conv, nil); err != nil || h3.Token() == h1.Token() {
		t.Fatalf("same-second rewrite not detected: err=%v tok1=%q tok3=%q", err, h1.Token(), h3.Token())
	}
	// Unsettled notices/steered/retries sidecars must bypass agyReadSnapshot's secondary fast path.
	settled := time.Now().Add(-time.Minute).Truncate(time.Second)
	for _, sc := range []struct{ name, body string }{{".persona-prompt-notices", `{"version":1,"notices":[]}`}, {".persona-steered-inputs", `[]`}, {".persona-prompt-retries", `{"version":1,"retries":[]}`}} {
		sdir := t.TempDir()
		_ = os.Chtimes(agyTestFile(t, sdir, conv, string(raw)), settled, settled)
		agyTestWrite(t, filepath.Join(sdir, "brain", conv, sc.name), sc.body)
		sRoot, err := agyBrain(sdir, conv)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sRoot.Close() })
		sn, sKey := Node{}, filepath.Join(sdir, conv)
		if _, _, err := sn.agyRead(sRoot, sKey, conv, nil); err != nil {
			t.Fatalf("%s warm-up: %v", sc.name, err)
		}
		snap, _ := sn.agySnapshots.peek(sKey)
		if snap.files.SameSettledSidecars(snap.files, time.Now()) || !snap.files.SameSettledSidecars(snap.files, time.Now().Add(time.Minute)) {
			t.Fatalf("%s sameSettledSidecars settle check failed", sc.name)
		}
		snap.history.SetToken("stale-sidecar-cache")
		if h, _, err := sn.agyRead(sRoot, sKey, conv, nil); err != nil || h.Token() == "stale-sidecar-cache" {
			t.Fatalf("%s unsettled sidecar reused stale secondary fast path: err=%v tok=%q", sc.name, err, h.Token())
		}
	}
}
