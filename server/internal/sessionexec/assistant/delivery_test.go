package assistant

import (
	"strings"
	"testing"
)

func TestDeliveryLifecycle(t *testing.T) {
	d := NewDelivery()
	id := "conv"
	first := "- 现在：10:00\n- 在线的电脑：服务器\n"
	block, next, full := d.Block(id, first)
	if !full || !strings.Contains(block, "实时快照（") {
		t.Fatalf("first block must be full: full=%v block=%s", full, block)
	}
	d.Commit(id, next)

	second := strings.Replace(first, "10:00", "10:05", 1)
	block2, next2, full2 := d.Block(id, second)
	if full2 {
		t.Fatal("second block must be a delta")
	}
	if strings.Contains(block2, "在线的电脑") {
		t.Fatalf("unchanged section repeated:\n%s", block2)
	}
	d.Commit(id, next2)

	d.Compacted(id)
	block3, next3, full3 := d.Block(id, second)
	if !full3 {
		t.Fatal("after compaction the block is full again")
	}
	if !strings.Contains(block3, "实时快照（") {
		t.Fatalf("post-compaction block not full:\n%s", block3)
	}
	d.Commit(id, next3)

	restarted := NewDelivery()
	block4, _, full4 := restarted.Block(id, second)
	if !full4 || !strings.Contains(block4, "实时快照（") {
		t.Fatal("a restart has no baseline and sends the full snapshot")
	}
}

func TestDeliveryOpenIndexBaselineSurvivesCompaction(t *testing.T) {
	d := NewDelivery()
	id := "conv"
	index := "- 开放待办索引（仅列 ID）：todo_1；todo_2"
	snap := "- 现在：10:00\n" + index
	_, next, _ := d.Block(id, snap)
	d.Commit(id, next)
	if d.openIndex[id] != index {
		t.Fatal("open index baseline not retained")
	}
	d.Compacted(id)
	if _, ok := d.seen[id]; ok {
		t.Fatal("compaction must drop the section baseline")
	}
	if d.openIndex[id] == "" {
		t.Fatal("the open index comparison baseline must survive compaction")
	}
}
