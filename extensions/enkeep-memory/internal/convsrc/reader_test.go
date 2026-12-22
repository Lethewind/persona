package convsrc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHubAdmitsSupervisorSpaceAndHealthTaskConversations(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 11, 10, h, m, 0, 0, time.UTC) }
	msgsByID := map[string][]wire.AssistantMessage{
		"c-sup-human": {
			{Seq: 1, At: at(10, 0), Role: "user", Text: "本周先优先完成果园修枝排期，长尾苗圃等天气稳了再看"},
			{Seq: 2, At: at(10, 1), Role: "assistant", Text: "收到，按这个顺序排期。"},
		},
		"c-sup-relay": {
			{Seq: 1, At: at(10, 5), Role: "user", Text: "（占位主管经主对话转）自动同步日报"},
			{Seq: 2, At: at(10, 6), Role: "user", Text: "[scheduled] 定时巡检任务，汇总节点状态"},
			{Seq: 3, At: at(10, 7), Role: "assistant", Text: "巡检已完成，无异常。"},
		},
		"c-space-ext": {
			{Seq: 1, At: at(11, 0), Role: "user", Text: "核对一下本月固定订阅周期"},
			{Seq: 2, At: at(11, 1), Role: "assistant", Text: "已整理 4 项周期订阅。"},
		},
		"health-task-1": {
			{Seq: 1, At: at(12, 0), Role: "user", Text: "开始本次训练复盘任务，请按模板询问占位训练记录"},
			{Seq: 2, At: at(12, 1), Role: "assistant", Text: "占位训练记录如何？"},
			{Seq: 3, At: at(12, 2), Role: "user", Text: "训练占位内容 A，后续改占位恢复方案"},
		},
		"health-task-2": {
			{Seq: 1, At: at(12, 10), Role: "user", Text: "开始本次训练复盘任务，请按模板询问占位训练记录"},
			{Seq: 2, At: at(12, 11), Role: "assistant", Text: "等待用户回复。"},
		},
	}

	hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
		"assistant.conversations": func(json.RawMessage) (any, error) {
			return map[string]any{
				"items": []map[string]any{
					{"id": "c-main", "title": "主对话", "main": true, "origin": "user", "updated": at(9, 0)},
					{"id": "c-sup-human", "title": "占位岗位甲对话", "origin": "spawned", "updated": at(10, 2)},
					{"id": "c-sup-relay", "title": "后台自动中继", "origin": "spawned", "updated": at(10, 8)},
					{"id": "c-space-ext", "title": "空间讨论", "origin": "extension", "space": "finance", "updated": at(11, 2)},
					{"id": "health-task-1", "title": "SPACE:health 训练占位复盘", "origin": "task", "space": "health", "updated": at(12, 5)},
					{"id": "health-task-2", "title": "SPACE:health 无回复任务", "origin": "task", "space": "health", "updated": at(12, 12)},
					{"id": "c-task-plain", "title": "常规巡检任务", "origin": "task", "updated": at(13, 0)},
				},
				"total": 7,
			}, nil
		},
		"assistant.messages": func(raw json.RawMessage) (any, error) {
			var p wire.AssistantMessagesParams
			_ = json.Unmarshal(raw, &p)
			return wire.AssistantMessagesResult{Messages: msgsByID[p.ID]}, nil
		},
	})

	src := With(emptySource{}, Hub{H: hub}, time.UTC)
	ctx := context.Background()
	since := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	es, err := src.Recent(ctx, since, time.Time{})
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	var gotIDs []string
	for _, e := range es {
		gotIDs = append(gotIDs, e.ID)
	}
	slices.Sort(gotIDs)
	wantIDs := []string{"persona-c-main", "persona-c-space-ext", "persona-c-sup-human", "persona-health-task-1"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("admitted conversations = %v, want %v", gotIDs, wantIDs)
	}

	if sp := src.SpaceOf("persona-c-main"); sp != "" {
		t.Errorf("main space = %q, want empty", sp)
	}
	if sp := src.SpaceOf("persona-c-space-ext"); sp != "finance" {
		t.Errorf("extension space = %q, want finance", sp)
	}
	if sp := src.SpaceOf("persona-health-task-1"); sp != "health" {
		t.Errorf("health task space = %q, want health", sp)
	}

	// Verify automated task launch prompt was stripped from health-task-1 while keeping human input.
	dayRes, err := src.Day(ctx, "persona-health-task-1", "2026-11-10")
	if err != nil {
		t.Fatalf("Day(health-task-1): %v", err)
	}
	if len(dayRes.Messages) != 2 {
		t.Fatalf("health task messages = %+v, want 2 (assistant question + human reply)", dayRes.Messages)
	}
}

func TestTranscriptsSpawnedExtensionAndSpaceTask(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "proj-a")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRecs := func(sid string, lines ...string) {
		t.Helper()
		var out []string
		for _, l := range lines {
			out = append(out, l)
		}
		if err := os.WriteFile(filepath.Join(proj, sid+".jsonl"), []byte(joinLines(out)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mkRec := func(sid, typ, at, content string) string {
		m := map[string]any{
			"type":      typ,
			"timestamp": at,
			"sessionId": sid,
			"message":   map[string]any{"role": typ, "content": content},
		}
		b, _ := json.Marshal(m)
		return string(b)
	}

	const (
		sidRelay  = "aaaa1111-0000-0000-0000-000000000001"
		sidHealth = "health-task-1"
		sidExt    = "bbbb2222-0000-0000-0000-000000000002"
	)
	// Automated-only spawned transcript (no real human user input).
	writeRecs(sidRelay,
		mkRec(sidRelay, "user", "2026-11-10T08:00:00Z", "[scheduled] 定时巡检开始"),
		mkRec(sidRelay, "assistant", "2026-11-10T08:01:00Z", "巡检完成"),
	)
	// Health space task transcript with real human reply.
	writeRecs(sidHealth,
		mkRec(sidHealth, "user", "2026-11-10T09:00:00Z", "开始本次训练复盘任务，请按模板询问"),
		mkRec(sidHealth, "assistant", "2026-11-10T09:01:00Z", "占位训练状态如何？"),
		mkRec(sidHealth, "user", "2026-11-10T09:02:00Z", "训练占位内容 B 完成，状态按占位记录"),
	)
	// Extension space transcript.
	writeRecs(sidExt,
		mkRec(sidExt, "user", "2026-11-10T10:00:00Z", "整理本月账单提醒周期"),
		mkRec(sidExt, "assistant", "2026-11-10T10:01:00Z", "好的。"),
	)

	tr := &Transcripts{
		Dir: dir,
		Origins: map[string]string{
			sidRelay:  "spawned",
			sidHealth: "task",
			sidExt:    "extension",
		},
		Spaces: map[string]string{
			sidHealth: "health",
			sidExt:    "finance",
		},
	}
	src := With(emptySource{}, tr, time.UTC)
	es, err := src.Recent(context.Background(), time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC), time.Time{})
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	var gotIDs []string
	for _, e := range es {
		gotIDs = append(gotIDs, e.ID)
	}
	slices.Sort(gotIDs)
	wantIDs := []string{"persona-bbbb2222", "persona-health-t"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("transcripts admitted = %v, want %v", gotIDs, wantIDs)
	}
	if sp := src.SpaceOf("persona-health-t"); sp != "health" {
		t.Errorf("health task space = %q, want health", sp)
	}
	if sp := src.SpaceOf("persona-bbbb2222"); sp != "finance" {
		t.Errorf("extension space = %q, want finance", sp)
	}
}

func TestInferSpace(t *testing.T) {
	for _, tc := range []struct {
		id, title, want string
	}{
		{"c-1", "SPACE:health 训练复盘", "health"},
		{"c-2", "[space:finance] 月度对账", "finance"},
		{"workout-synth-1", "训练占位复盘", "health"},
		{"c-3", "普通工作讨论", ""},
	} {
		if got := InferSpace(tc.id, tc.title); got != tc.want {
			t.Errorf("InferSpace(%q, %q) = %q, want %q", tc.id, tc.title, got, tc.want)
		}
	}
}

func joinLines(ss []string) string {
	out := ""
	for _, s := range ss {
		out += s + "\n"
	}
	return out
}

// A2 regression: assistant.conversations is asked with include_archived=true, and an archived user-opened
// conversation is read exactly like a live one (the flag is what makes the hub list archived conversations).
func TestHubConversationsIncludesArchived(t *testing.T) {
	var params wire.AssistantConversationsParams
	hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
		"assistant.conversations": func(raw json.RawMessage) (any, error) {
			if err := json.Unmarshal(raw, &params); err != nil {
				t.Fatal(err)
			}
			var rawMap map[string]any
			if err := json.Unmarshal(raw, &rawMap); err != nil {
				t.Fatal(err)
			}
			if rawMap["include_archived"] != true {
				t.Errorf("request payload %s must carry include_archived=true", string(raw))
			}
			return wire.AssistantConversationsResult{Items: []wire.AssistantConversation{
				{ID: "c-archived", Title: "archived placeholder ops chat", Origin: "user", Archived: true,
					Updated: time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)},
				{ID: "c-live", Title: "live placeholder chat", Origin: "user",
					Updated: time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)},
			}, Total: 2}, nil
		},
	})
	since := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	cs, err := (Hub{H: hub}).Conversations(context.Background(), since, time.Time{})
	if err != nil {
		t.Fatalf("Conversations: %v", err)
	}
	if !params.IncludeArchived {
		t.Fatalf("parsed params %+v: IncludeArchived must be true", params)
	}
	var ids []string
	for _, c := range cs {
		ids = append(ids, c.ID)
	}
	slices.Sort(ids)
	if want := []string{"c-archived", "c-live"}; !slices.Equal(ids, want) {
		t.Fatalf("conversations = %v, want %v (archived one must not be dropped)", ids, want)
	}
}

func TestHubConversationPlacesAndLeaderGeometry(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 11, 12, h, 0, 0, 0, time.UTC) }
	var reqs []wire.AssistantConversationsParams
	var msgCalls int

	hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
		"assistant.conversations": func(raw json.RawMessage) (any, error) {
			var p wire.AssistantConversationsParams
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatal(err)
			}
			reqs = append(reqs, p)
			if p.Offset == 0 {
				next := 2
				return map[string]any{
					"items": []map[string]any{
						{"id": "conv-main", "title": "Main", "main": true, "space": "should-clear", "project": "should-clear", "origin": "user", "updated": at(9)},
						{"id": "conv-leader-1", "title": "SPACE:botanical Orchard Plan", "project": "Orchard-Alpha", "space": "should-clear", "origin": "spawned", "archived": true, "updated": at(10)},
					},
					"total":       4,
					"next_offset": next,
				}, nil
			}
			return map[string]any{
				"items": []map[string]any{
					{"id": "conv-space-1", "title": "Greenhouse Notes", "space": "Botanical", "origin": "extension", "updated": at(11)},
					{"id": "conv-plain-1", "title": "General Chat", "origin": "user", "updated": at(12)},
				},
				"total": 4,
			}, nil
		},
		"assistant.messages": func(json.RawMessage) (any, error) {
			msgCalls++
			return wire.AssistantMessagesResult{
				Messages: []wire.AssistantMessage{
					{Seq: 1, At: at(10), Role: wire.AssistantRoleUser, Text: "Review orchard irrigation schedule for next week."},
				},
			}, nil
		},
	})

	places, err := (Hub{H: hub}).ConversationPlaces(context.Background(), time.Time{})
	if err != nil {
		t.Fatalf("ConversationPlaces: %v", err)
	}
	if msgCalls != 0 {
		t.Fatalf("ConversationPlaces called assistant.messages %d times, want 0", msgCalls)
	}
	if len(reqs) != 2 {
		t.Fatalf("pages requested = %d, want 2", len(reqs))
	}
	for i, req := range reqs {
		if req.Since != ConversationPlacesDefaultSince || !req.IncludeArchived || req.Limit != 200 {
			t.Fatalf("page %d params = %+v, want since=%q include_archived=true limit=200", i, req, ConversationPlacesDefaultSince)
		}
	}
	if reqs[0].Offset != 0 || reqs[1].Offset != 2 {
		t.Fatalf("offsets = [%d, %d], want [0, 2]", reqs[0].Offset, reqs[1].Offset)
	}

	wantPlaces := []ConversationPlace{
		{ID: "conv-main", Space: "", Project: ""},
		{ID: "conv-leader-1", Space: "", Project: "Orchard-Alpha"},
		{ID: "conv-space-1", Space: "Botanical", Project: ""},
		{ID: "conv-plain-1", Space: "", Project: ""},
	}
	if !slices.Equal(places, wantPlaces) {
		t.Fatalf("places = %+v, want %+v", places, wantPlaces)
	}

	// Conversations preserves the main-branch Conversation struct and space
	// inference unchanged; wire alignment reads coordinates solely via
	// ConversationPlaces.
	cs, err := (Hub{H: hub}).Conversations(context.Background(), time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC), time.Time{})
	if err != nil {
		t.Fatalf("Conversations: %v", err)
	}
	byID := map[string]Conversation{}
	for _, c := range cs {
		byID[c.ID] = c
	}
	leader, ok := byID["conv-leader-1"]
	if !ok {
		t.Fatalf("conv-leader-1 missing from Conversations: %+v", cs)
	}
	if leader.Space != "should-clear" {
		t.Fatalf("leader conversation = %+v, want Space=\"should-clear\"", leader)
	}
	mainConv, ok := byID["conv-main"]
	if !ok || mainConv.Space != "should-clear" {
		t.Fatalf("main conversation = %+v, want Space=\"should-clear\"", mainConv)
	}
}

// Parity regression: Hub.Conversations must preserve the main-branch
// Conversation shape, space inference, and origin="task" admission rules
// regardless of wire_applicability.
func TestHubConversationsSpaceInferenceMatchesMainBaseline(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 11, 12, h, 0, 0, 0, time.UTC) }
	hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
		"assistant.conversations": func(json.RawMessage) (any, error) {
			return map[string]any{
				"items": []map[string]any{
					{"id": "conv-main-tagged", "title": "SPACE:health Morning Check", "main": true, "origin": "user", "updated": at(9)},
					{"id": "conv-leader-tagged", "title": "SPACE:botanical Orchard Plan", "project": "Orchard-Alpha", "origin": "spawned", "updated": at(10)},
					{"id": "conv-task-tagged", "title": "SPACE:health Run Log", "project": "Orchard-Alpha", "origin": "task", "updated": at(11)},
				},
				"total": 3,
			}, nil
		},
		"assistant.messages": func(json.RawMessage) (any, error) {
			return wire.AssistantMessagesResult{
				Messages: []wire.AssistantMessage{
					{Seq: 1, At: at(10), Role: wire.AssistantRoleUser, Text: "Review orchard irrigation log for this week."},
				},
			}, nil
		},
	})

	cs, err := (Hub{H: hub}).Conversations(context.Background(), time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC), time.Time{})
	if err != nil {
		t.Fatalf("Conversations: %v", err)
	}
	byID := map[string]Conversation{}
	for _, c := range cs {
		byID[c.ID] = c
	}

	mainConv, ok := byID["conv-main-tagged"]
	if !ok || mainConv.Space != "health" || mainConv.Origin != "user" {
		t.Fatalf("conv-main-tagged = %+v (ok=%v), want Space=\"health\" Origin=\"user\"", mainConv, ok)
	}
	leaderConv, ok := byID["conv-leader-tagged"]
	if !ok || leaderConv.Space != "botanical" || leaderConv.Origin != "spawned" {
		t.Fatalf("conv-leader-tagged = %+v (ok=%v), want Space=\"botanical\" Origin=\"spawned\"", leaderConv, ok)
	}
	taskConv, ok := byID["conv-task-tagged"]
	if !ok || taskConv.Space != "health" || taskConv.Origin != "task" {
		t.Fatalf("conv-task-tagged = %+v (ok=%v), want admitted with Space=\"health\" Origin=\"task\"", taskConv, ok)
	}
}

func TestHubConversationPlacesNoOriginSpaceFallbackAndPageLimitError(t *testing.T) {
	t.Run("ignores_origin_space_when_space_empty", func(t *testing.T) {
		at := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
		hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
			"assistant.conversations": func(json.RawMessage) (any, error) {
				return map[string]any{
					"items": []map[string]any{
						{"id": "conv-origin-only", "title": "Legacy", "origin_space": "botanical", "origin": "user", "updated": at},
						{"id": "conv-explicit-space", "title": "Explicit", "space": "orchard", "origin_space": "botanical", "origin": "user", "updated": at},
					},
					"total": 2,
				}, nil
			},
		})
		places, err := (Hub{H: hub}).ConversationPlaces(context.Background(), time.Time{})
		if err != nil {
			t.Fatalf("ConversationPlaces: %v", err)
		}
		want := []ConversationPlace{
			{ID: "conv-origin-only", Space: "", Project: ""},
			{ID: "conv-explicit-space", Space: "orchard", Project: ""},
		}
		if !slices.Equal(places, want) {
			t.Fatalf("places = %+v, want %+v", places, want)
		}
	})

	t.Run("returns_error_when_page_limit_exceeded", func(t *testing.T) {
		at := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
		pages := 0
		hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
			"assistant.conversations": func(raw json.RawMessage) (any, error) {
				var p wire.AssistantConversationsParams
				if err := json.Unmarshal(raw, &p); err != nil {
					t.Fatal(err)
				}
				pages++
				next := p.Offset + 1
				return map[string]any{
					"items": []map[string]any{
						{"id": fmt.Sprintf("conv-page-%03d", p.Offset), "title": "Page", "space": "botanical", "origin": "user", "updated": at},
					},
					"total":       maxConversationPlacePages + 10,
					"next_offset": next,
				}, nil
			},
		})
		places, err := (Hub{H: hub}).ConversationPlaces(context.Background(), time.Time{})
		if !errors.Is(err, ErrConversationPlacesTruncated) {
			t.Fatalf("ConversationPlaces err = %v, want ErrConversationPlacesTruncated", err)
		}
		if pages != maxConversationPlacePages || len(places) != maxConversationPlacePages {
			t.Fatalf("pages=%d len(places)=%d, want %d", pages, len(places), maxConversationPlacePages)
		}
	})
}

func TestHubSessionPlacesBatchingDedupeAndErrors(t *testing.T) {
	t.Run("batches_at_200_dedupes_and_preserves_verbatim_fields", func(t *testing.T) {
		var batchSizes []int
		var firstBatch []string
		hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
			"assistant.session_places": func(raw json.RawMessage) (any, error) {
				var p wire.AssistantSessionPlacesParams
				if err := json.Unmarshal(raw, &p); err != nil {
					t.Fatal(err)
				}
				batchSizes = append(batchSizes, len(p.Ids))
				if len(batchSizes) == 1 {
					firstBatch = slices.Clone(p.Ids)
				}
				items := make([]wire.AssistantSessionPlace, 0, len(p.Ids))
				for _, id := range p.Ids {
					switch id {
					case "seg-child-01":
						items = append(items, wire.AssistantSessionPlace{
							ID:        wire.AssistantSessionPlaceID(id),
							LogicalID: wire.AssistantSessionPlaceID("Conv-Root-01"),
							Found:     true,
							Space:     "Botanical",
						})
					case "conv-main-01":
						items = append(items, wire.AssistantSessionPlace{
							ID:        wire.AssistantSessionPlaceID(id),
							LogicalID: wire.AssistantSessionPlaceID(id),
							Found:     true,
							Main:      true,
						})
					case "conv-leader-01":
						items = append(items, wire.AssistantSessionPlace{
							ID:        wire.AssistantSessionPlaceID(id),
							LogicalID: wire.AssistantSessionPlaceID(id),
							Found:     true,
							Project:   "Orchard-Alpha",
						})
					default:
						items = append(items, wire.AssistantSessionPlace{
							ID:        wire.AssistantSessionPlaceID(id),
							LogicalID: wire.AssistantSessionPlaceID(id),
							Found:     false,
						})
					}
				}
				return wire.AssistantSessionPlacesResult{Items: items}, nil
			},
		})

		ids := []string{"", "   ", "seg-child-01", "conv-main-01", "seg-child-01", "conv-leader-01"}
		for i := 0; i < 202; i++ {
			ids = append(ids, fmt.Sprintf("extra-id-%03d", i))
		}
		got, err := (Hub{H: hub}).SessionPlaces(context.Background(), ids)
		if err != nil {
			t.Fatalf("SessionPlaces: %v", err)
		}
		if !slices.Equal(batchSizes, []int{200, 5}) {
			t.Fatalf("batchSizes = %v, want [200 5]", batchSizes)
		}
		if len(firstBatch) != 200 || firstBatch[0] != "seg-child-01" || firstBatch[1] != "conv-main-01" || firstBatch[2] != "conv-leader-01" {
			t.Fatalf("firstBatch prefix = %v", firstBatch[:min(5, len(firstBatch))])
		}
		if len(got) != 205 {
			t.Fatalf("len(got) = %d, want 205", len(got))
		}
		wantHead := []SessionPlace{
			{ID: "seg-child-01", LogicalID: "Conv-Root-01", Found: true, Space: "Botanical"},
			{ID: "conv-main-01", LogicalID: "conv-main-01", Found: true, Main: true},
			{ID: "conv-leader-01", LogicalID: "conv-leader-01", Found: true, Project: "Orchard-Alpha"},
		}
		if !slices.Equal(got[:3], wantHead) {
			t.Fatalf("got[:3] = %+v, want %+v", got[:3], wantHead)
		}
		if got[3].Found || got[3].Space != "" || got[3].Project != "" || got[3].Main {
			t.Fatalf("unknown id = %+v, want Found=false with empty coordinates", got[3])
		}
	})

	t.Run("empty_or_blank_ids_issue_zero_rpcs", func(t *testing.T) {
		calls := 0
		hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
			"assistant.session_places": func(json.RawMessage) (any, error) {
				calls++
				return wire.AssistantSessionPlacesResult{}, nil
			},
		})
		got, err := (Hub{H: hub}).SessionPlaces(context.Background(), []string{"", " \t "})
		if err != nil {
			t.Fatalf("SessionPlaces blank: %v", err)
		}
		if calls != 0 || len(got) != 0 {
			t.Fatalf("calls=%d len(got)=%d, want 0", calls, len(got))
		}
	})

	t.Run("unknown_method_maps_to_ErrNoAccess", func(t *testing.T) {
		hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
			"assistant.session_places": func(json.RawMessage) (any, error) {
				return nil, &ext.Error{Code: wire.ErrorCodeUnknownMethod, Message: "unknown method"}
			},
		})
		if _, err := (Hub{H: hub}).SessionPlaces(context.Background(), []string{"conv-1"}); !errors.Is(err, ErrNoAccess) {
			t.Fatalf("err = %v, want ErrNoAccess", err)
		}
	})

	t.Run("transient_error_on_second_batch_aborts_without_partial_success", func(t *testing.T) {
		calls := 0
		hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
			"assistant.session_places": func(raw json.RawMessage) (any, error) {
				calls++
				if calls == 2 {
					return nil, &ext.Error{Code: "internal_error", Message: "logical index busy"}
				}
				var p wire.AssistantSessionPlacesParams
				_ = json.Unmarshal(raw, &p)
				items := make([]wire.AssistantSessionPlace, 0, len(p.Ids))
				for _, id := range p.Ids {
					items = append(items, wire.AssistantSessionPlace{
						ID:        wire.AssistantSessionPlaceID(id),
						LogicalID: wire.AssistantSessionPlaceID(id),
						Found:     true,
					})
				}
				return wire.AssistantSessionPlacesResult{Items: items}, nil
			},
		})
		ids := make([]string, 205)
		for i := range ids {
			ids[i] = fmt.Sprintf("conv-t-%03d", i)
		}
		got, err := (Hub{H: hub}).SessionPlaces(context.Background(), ids)
		if err == nil || errors.Is(err, ErrNoAccess) {
			t.Fatalf("err = %v, want non-ErrNoAccess transient error", err)
		}
		if got != nil || calls != 2 {
			t.Fatalf("got=%v calls=%d, want nil result and 2 calls", len(got), calls)
		}
	})
}
