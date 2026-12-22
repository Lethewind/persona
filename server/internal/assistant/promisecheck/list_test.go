package promisecheck

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestListReminder(t *testing.T) {
	ctx := context.Background()

	for _, lead := range []string{"**接下来我会补做：**", "We'll follow up:", "私が対応します："} {
		t.Run(lead, func(t *testing.T) {
			reply := lead + "\n1. Check private-marker\n2. Review changes\n3. Send summary\n4. Update notes\n5. Verify results"
			m, b, h := testModule(t, reply, promiseTestItems("todo_create", "{}", false), true)
			m.Check(ctx, "box", "main")
			logs := b.Logs()
			pattern := "^promise_check session_role=main K=5 M=1 untracked_count=4 fingerprint_hash=[a-f0-9]{64} rule=list detections_total=1 untracked_total=4$"
			if len(logs) != 1 || !regexp.MustCompile(pattern).MatchString(logs[0]) || h.count() != 1 {
				t.Fatalf("unexpected reminder output %v", logs)
			}
			all, err := b.MemStore().SettingsPrefix(ctx, "")
			key := fmt.Sprintf("assistant.promise_check_seen.%x", sha256.Sum256([]byte("box/main")))
			var seen map[string]bool
			if err != nil || len(all) != 1 || json.Unmarshal(all[key], &seen) != nil || len(seen) != 5 {
				t.Fatalf("unexpected receipts %v", all)
			}
			for hash := range seen {
				if ok, _ := regexp.MatchString("^[a-f0-9]{64}$", hash); !ok {
					t.Fatal("non-hash receipt")
				}
			}
			h.reply = "待我补做：\n- SEND summary\n* Check   private-marker"
			h.items = nil
			restarted := NewModule(b, h, m.ids)
			restarted.Check(ctx, "box", "main")
			if len(b.Logs()) != 1 {
				t.Fatal("replay counted")
			}
			h.reply += "\n- Publish report"
			restarted.Check(ctx, "box", "main")
			if logs := b.Logs(); len(logs) != 2 || !strings.Contains(logs[1], "K=3 M=0 untracked_count=1 ") || h.count() != 2 {
				t.Fatal(logs)
			}
		})
	}
}

func TestListCoverage(t *testing.T) {
	var items []proto.Item
	for i, tool := range []string{"todo_create", "task_plan", "ask_user", "schedule_followup", "schedule_routine", "todo_update", "task_review"} {
		pair := promiseTestItems(tool, `{"remind":"tomorrow","verdict":"parked","until":"tomorrow"}`, false)
		for j := range pair {
			pair[j].ToolUseID = fmt.Sprint(i)
		}
		items = append(items, pair[0], pair[1], pair[1])
		if got := actionCount(items, true); got != i+1 {
			t.Fatalf("%s: %d", tool, got)
		}
	}
	for _, n := range []int{2, 7} {
		m, b, h := testModule(t, "I'll check:\n- Review notes\n- Send update", items[:3*n], true)
		m.Check(context.Background(), "box", "main")
		if len(b.Logs()) != 0 || h.count() != 0 {
			t.Fatal("covered list")
		}
	}
	for _, pair := range [][]proto.Item{promiseTestItems("todo_create", "{}", true), promiseTestItems("task_spawn", "{}", false), promiseTestItems("todo_update", `{"remind":""}`, false), promiseTestItems("agent_send", `{"text":"status"}`, false)} {
		if actionCount(pair, true) != 0 {
			t.Fatal("invalid carrier")
		}
	}
	for _, recorded := range []bool{false, true} {
		var actions []proto.Item
		if recorded {
			actions = items[:2]
		}
		m, b, h := testModule(t, "I'll check tomorrow.\n- Review notes", actions, true)
		m.Check(context.Background(), "box", "main")
		if len(b.Logs()) != h.count() || (h.count() == 1) == recorded {
			t.Fatal("single promise changed")
		}
	}
}

func TestListExclusions(t *testing.T) {
	for group, heads := range map[string][]string{
		"user":     {"出行前待办", "我来列出你要做的事", "请您按以下操作", "You should", "Your checklist", "あなたが行うこと"},
		"reported": {"主管建议我来", "主管汇报：我将", "对方计划我来", "Agent 报告：我会", "Supervisor reported: I'll", "上司の報告：私が"},
		"choices":  {"我来列方案", "我会给出选项", "我们来对比备选", "I'll list options", "We'll discuss alternatives", "私が比較する案A・案B"},
		"finished": {"今日已完成", "本轮已处理", "已完成以下", "Completed", "Done", "私が完了しました"},
		"reminder": {"我来补做", "待我补做", "I'll check", "We’ll follow up", "こちらで対応", "私が行います"},
		"other":    {"Hello", "Thanks", "How are you?", "Good morning", "Nice work", "Facts", "Examples", "Background", "Reference", "History", "我觉得", "我知道", "私は学生です", "I like", "We know", "> I'll check", "```\nI'll check", "~~~\n我来补做", "    我来补做", "「私が行います」"},
	} {
		for i, head := range heads {
			t.Run(fmt.Sprintf("%s/%d", group, i), func(t *testing.T) {
				item := proto.Item{Role: "user", Kind: proto.KindText}
				if group == "reminder" {
					item.From = "promise_check"
				}
				m, b, h := testModule(t, head+":\n- Check details\n- Send update", []proto.Item{item}, true)
				m.Check(context.Background(), "box", "main")
				if len(b.Logs()) != 0 || h.count() != 0 {
					t.Fatal("unexpected detection")
				}
			})
		}
	}
}

func TestListCarrierCounts(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		want        int
	}{
		{"task_create", "{}", 1},
		{"mcp__persona__task_create", "{}", 1},
		{"agent_send", `{"task":{"title":"Check shipment"}}`, 1},
		{"task_review", `{"verdict":"needs_user"}`, 1},
		{"task_plan", `{"tasks":[]}`, 1},
		{"task_plan", `{"tasks":[{"title":"Check"},{"title":"Send"}]}`, 2},
		{"mcp__persona__persona_tool_call", `{"name":"task_plan","arguments":{"tasks":[{},{},{}]}}`, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pair := promiseTestItems(tc.name, tc.input, false)
			items := append(pair, pair[1])
			if got := actionCount(items, true); got != tc.want {
				t.Fatalf("M=%d, want %d", got, tc.want)
			}
			if got := actionCount(promiseTestItems(tc.name, tc.input, true), true); got != 0 {
				t.Fatalf("failed call counted %d", got)
			}
			m, b, h := testModule(t, "I'll handle these for you:\n- Check shipment\n- Send update", items, true)
			m.Check(t.Context(), "box", "main")
			logs := b.Logs()
			if h.count() != len(logs) || tc.want >= 2 && len(logs) != 0 || tc.want == 1 && (len(logs) != 1 || !strings.Contains(logs[0], "K=2 M=1 untracked_count=1 ")) {
				t.Fatalf("unexpected coverage %v", logs)
			}
		})
	}
}

func TestListBeneficiaries(t *testing.T) {
	for _, lead := range []string{"我会帮你处理：", "接下来我会帮你处理以下 3 件事：", "我会为您更新方案：", "我会和主管对齐以下 2 项：", "我会为用户跟进：", "I'll handle these for you:", "I'll do this for you:", "私があなたのために対応します："} {
		if got := len(listPromises(lead + "\n- Check status\n- Send update")); got != 2 {
			t.Errorf("%s K=%d", lead, got)
		}
	}
}

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

// Exercise the manager's actual store wrapper and directory query. No role
// hints or callbacks are supplied to the module.
func TestListPersistentRoles(t *testing.T) {
	ctx := t.Context()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip("database fixture unavailable")
	}
	database, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	store := repositorystore.New(database)
	if err := store.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO assistant_tracks(slug,title) VALUES ('shadow-space','Private title')`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO assistant_supervisors(conversation_id,scope,space_slug) VALUES
			('lead-one','direction',''),('lead-two','space','shadow-space')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for role, id := range map[string]string{"main": "main", "direction": "lead-one", "space": "lead-two"} {
		for i, lead := range []string{"我会帮你处理：", "I'll handle these for you:", "こちらで対応します："} {
			t.Run(role+"/"+lead, func(t *testing.T) {
				reply := fmt.Sprintf("%s\n1. Check shipment %d\n2. Send update %d", lead, i, i)
				original, b, h := testModule(t, reply, promiseTestItems("task_create", "{}", false), true)
				b.SetStore(store)
				b.SetSessions("box", proto.Session{MachineID: "box", SessionID: id, Assistant: true, Status: proto.StatusDone})
				m := NewModule(b, h, original.ids)
				m.Check(ctx, "box", id)
				n, _, labels, err := store.PromiseReceipts(ctx, digest("box/"+id))
				if err != nil || n != i+1 || len(labels) != n {
					t.Fatal(n, labels, err)
				}
				for _, label := range labels {
					if (role == "space") != (label == "") {
						t.Fatal(role, label)
					}
				}
				logs := b.Logs()
				if len(logs) != 1 || !strings.Contains(logs[0], "session_role="+role+" K=2 M=1 untracked_count=1 ") || h.count() != 1 {
					t.Fatalf("unexpected role or count %v", logs)
				}
			})
		}
	}
}
