package assistant

import (
	"strings"
	"testing"
)

func TestDeliveryLifecycle(t *testing.T) {
	const id = "conv"
	var seen map[string]map[string]string
	var openIndex map[string]string

	first := "- 现在：10:00\n- 在线的电脑：服务器\n"
	block, next, full := DeliveryBlock(seen[id], openIndex[id], first)
	if !full || !strings.Contains(block, "实时快照（") {
		t.Fatalf("first block must be full: full=%v block=%s", full, block)
	}
	seen, openIndex = CommitDelivery(seen, openIndex, id, next)

	second := strings.Replace(first, "10:00", "10:05", 1)
	block2, next2, full2 := DeliveryBlock(seen[id], openIndex[id], second)
	if full2 {
		t.Fatal("second block must be a delta")
	}
	if strings.Contains(block2, "在线的电脑") {
		t.Fatalf("unchanged section repeated:\n%s", block2)
	}
	seen, openIndex = CommitDelivery(seen, openIndex, id, next2)

	// Compaction forgets the section baseline but keeps the open-to-do index.
	delete(seen, id)
	block3, next3, full3 := DeliveryBlock(seen[id], openIndex[id], second)
	if !full3 {
		t.Fatal("after compaction the block is full again")
	}
	if !strings.Contains(block3, "实时快照（") {
		t.Fatalf("post-compaction block not full:\n%s", block3)
	}
	seen, openIndex = CommitDelivery(seen, openIndex, id, next3)

	var restartedSeen map[string]map[string]string
	var restartedOpenIndex map[string]string
	block4, _, full4 := DeliveryBlock(restartedSeen[id], restartedOpenIndex[id], second)
	if !full4 || !strings.Contains(block4, "实时快照（") {
		t.Fatal("a restart has no baseline and sends the full snapshot")
	}
}

func TestDeliveryOpenIndexBaselineSurvivesCompaction(t *testing.T) {
	const id = "conv"
	var seen map[string]map[string]string
	var openIndex map[string]string
	index := "- 开放待办索引（仅列 ID）：todo_1；todo_2"
	snap := "- 现在：10:00\n" + index
	_, next, _ := DeliveryBlock(seen[id], openIndex[id], snap)
	seen, openIndex = CommitDelivery(seen, openIndex, id, next)
	if openIndex[id] != index {
		t.Fatal("open index baseline not retained")
	}
	delete(seen, id)
	if _, ok := seen[id]; ok {
		t.Fatal("compaction must drop the section baseline")
	}
	if openIndex[id] == "" {
		t.Fatal("the open index comparison baseline must survive compaction")
	}

	// A later block without an index retires the retained baseline.
	_, nextWithoutIndex, _ := DeliveryBlock(nil, openIndex[id], "- 现在：10:05\n")
	_, openIndex = CommitDelivery(seen, openIndex, id, nextWithoutIndex)
	if _, ok := openIndex[id]; ok {
		t.Fatal("a committed block without an index must forget the old baseline")
	}
}
