package rolepipeline

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// benchMature is a three-stage document after two reworks: seven receipts, six sessions and full prompts.
func benchMature(tb testing.TB, id string) *assistantwire.RolePipeline {
	tb.Helper()
	p := benchPipeline(tb, false)
	p.TodoID, p.Revision = assistantwire.RolePipelineTodoID(id), 9
	for i := range p.Stages {
		p.Stages[i].Prompt = strings.Repeat("Find the failing path and keep the \"public\" behaviour. ", 12)
	}
	finding := strings.Repeat("The counter skips a round. ", 5)
	for i := range 7 {
		at := benchTime.Add(time.Duration(i+1) * time.Minute)
		p.Attempts = append(p.Attempts, assistantwire.RolePipelineAttempt{StageIndex: i % 3, Role: "@dev", Kind: assistantwire.RoleReceiptDone,
			Round: i / 3, Head: benchHead, Summary: strings.Repeat("Fixed the retry counter and ran the tests. ", 6),
			Findings: []string{finding, "Missing test."}, Accepted: true, At: at})
		if i < 6 {
			p.StageSessions = append(p.StageSessions, assistantwire.RolePipelineStageSession{StageIndex: i % 3, MachineID: "box-1",
				SessionID: assistantwire.RolePipelineSessionID("sess-" + strconv.Itoa(i)), Agent: "claude", Launcher: "claude",
				Model: "opus", Effort: "high", Cwd: "/work/repo/tree", At: at})
		}
	}
	for round := range 2 {
		p.Reworks = append(p.Reworks, assistantwire.RolePipelineRework{FromStage: 2, ToStage: 1, Round: round + 1,
			Findings: []string{finding}, Head: benchHead, At: benchTime.Add(time.Hour)})
	}
	p.StageHeads = []string{"", benchHead, benchHead}
	return p
}

// benchBook caches n mature documents, every fourth of them still owing its handoff.
func benchBook(tb testing.TB, n int) (*Book, []string) {
	tb.Helper()
	book, ids := &Book{}, make([]string, n)
	for i := range ids {
		ids[i] = "todo_" + strconv.Itoa(i)
		p := benchMature(tb, ids[i])
		p.State = assistantwire.RolePipelineStateCompleted
		if i%4 == 0 {
			p.State, p.HandoffPending = assistantwire.RolePipelineStateRunning, true
		}
		book.SetCached(ids[i], p)
	}
	return book, ids
}

// BenchmarkBookCached is one task's pipeline read, for a document just created and for one after two reworks.
func BenchmarkBookCached(b *testing.B) {
	for _, tc := range []struct {
		name string
		doc  *assistantwire.RolePipeline
	}{
		{"fresh", benchPipeline(b, false)},
		{"mature", benchMature(b, "todo_bench")},
	} {
		book := &Book{}
		book.SetCached("todo_bench", tc.doc)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if book.Cached("todo_bench") == nil {
					b.Fatal("not cached")
				}
			}
		})
	}
}

// BenchmarkBookCachedMany is the pipeline part of a to-do list read; all of it runs under the Book's lock.
func BenchmarkBookCachedMany(b *testing.B) {
	for _, n := range []int{10, 50, 200, 400} {
		book, ids := benchBook(b, n)
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if loaded, missing := book.CachedMany(ids); len(loaded) != n || len(missing) != 0 {
					b.Fatalf("%d loaded, %d missing", len(loaded), len(missing))
				}
			}
		})
	}
}

// BenchmarkBookCachedManyParallel is several list reads at once, waiting for each other's lock.
func BenchmarkBookCachedManyParallel(b *testing.B) {
	book, ids := benchBook(b, 200)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			book.CachedMany(ids)
		}
	})
}

// BenchmarkBookOutstanding is the timer's snapshot, a quarter of the documents being outstanding.
func BenchmarkBookOutstanding(b *testing.B) {
	for _, n := range []int{50, 200, 400} {
		book, _ := benchBook(b, n)
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if open := book.Outstanding(); len(open) != (n+3)/4 {
					b.Fatalf("%d outstanding", len(open))
				}
			}
		})
	}
}
