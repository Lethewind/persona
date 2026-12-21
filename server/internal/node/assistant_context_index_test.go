//go:build !node_shard || node_assistant

package node

import (
	"fmt"
	"strings"
	"testing"
)

const (
	indexIDs    = "- 开放待办索引（仅列 ID）："
	indexTitles = "- 开放待办索引（列出 ID 和标题）："
	indexCount  = "- 开放待办：共 %d 件（完整列表用 todo_list）"
)

// openTodoIndex renders an open to-do index of n to-dos (todo_1 … todo_n, the newest first) with or without titles, and the
// count section above it, as prompts/assistant/snapshot.md does.
func openTodoIndex(n int, titles bool, extra ...string) string {
	head := indexIDs
	if titles {
		head = indexTitles
	}
	items := append([]string(nil), extra...)
	for i := n; i >= 1; i-- {
		item := fmt.Sprintf("todo_%d", i)
		if titles {
			item += fmt.Sprintf("「巡检任务 %d」", i)
		}
		items = append(items, item)
	}
	return snapshotOf("- 现在：2026-11-23 周一 10:00（UTC）", fmt.Sprintf(indexCount, n+len(extra)), head+strings.Join(items, "；"))
}

// Compaction retains only a comparison baseline, never the old list as context. A restart has no baseline, so its
// full block also leaves the complete index to todo_list. Other conversation-specific task sections stay whole.
func TestTurnContextFullOpenTodoIndexAfterCompactionAndRestart(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	own := "- 这个对话派出或督办的任务：\n" + rowLogin + "\n- 这个对话派出或督办的其他开放任务（仅列 ID）：todo_own"
	first := snapshotOf(openTodoIndex(3, false), own)
	next := strings.Replace(openTodoIndex(3, false, "todo_4"), "；todo_2；", "；", 1)
	next = snapshotOf(strings.Replace(next, fmt.Sprintf(indexCount, 4), fmt.Sprintf(indexCount, 3), 1), own)
	send := func(n *Node, snapshot string) string {
		block, commit := n.turnContext(id, contextAnswer{Text: snapshot})
		commit()
		return block
	}
	assertOwnTasks := func(block string) {
		t.Helper()
		if !strings.Contains(block, own) || !strings.Contains(block, fullIntro) {
			t.Fatalf("a full block lost the conversation's own tasks:\n%s", block)
		}
	}

	n := assistantNode(t)
	block := send(n, first)
	assertOwnTasks(block)
	if strings.Contains(block, "开放待办索引") || !strings.Contains(block, fmt.Sprintf(indexCount, 3)) {
		t.Fatalf("the first full block lists every id:\n%s", block)
	}

	n.contextCompacted(id)
	block = send(n, next)
	assertOwnTasks(block)
	if !strings.Contains(block, "  - todo_4\n"+rowsRemoved+"todo_2）") || strings.Contains(block, "todo_3") {
		t.Fatalf("the full block after compaction did not list only changes:\n%s", block)
	}

	n.contextCompacted(id)
	block = send(n, next)
	assertOwnTasks(block)
	if strings.Contains(block, "开放待办索引") {
		t.Fatalf("an unchanged index returned after compaction:\n%s", block)
	}

	block = send(assistantNode(t), next)
	assertOwnTasks(block)
	if strings.Contains(block, "开放待办索引") || !strings.Contains(block, fmt.Sprintf(indexCount, 3)) {
		t.Fatalf("a restart without a baseline lists every id:\n%s", block)
	}
}
