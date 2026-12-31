package transcript

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The two scans that foldIndex replaced, as they were: each read the round again for one run. The owner alert check is
// still hasOwnerAlertAttemptInRange, and is compared with one given a fresh pairing.

func scanRecoversPriorRawErrorIDs(fullItems []proto.Item, segStart, segEnd int, foldable func(int) bool) map[string]bool {
	roundStart := 0
	for k := segStart - 1; k >= 0; k-- {
		if isErrorRecoveryRoundBoundary(fullItems[k]) {
			roundStart = k + 1
			break
		}
	}
	useKey := make(map[string]string)
	useIdx := make(map[string]int)
	failedRaw := make(map[string]int)
	recovers := make(map[string]bool)
	for i := roundStart; i < segEnd; i++ {
		it := fullItems[i]
		if it.Kind == proto.KindToolUse && it.ToolUseID != "" {
			useKey[it.ToolUseID] = canonicalToolOpKey(it)
			useIdx[it.ToolUseID] = i
			continue
		}
		if it.Kind != proto.KindToolResult {
			if isErrorRecoveryRoundBoundary(it) {
				clear(failedRaw)
			}
			continue
		}
		key := useKey[it.ToolUseID]
		inSeg := i >= segStart && i < segEnd
		isRaw := !inSeg || !foldable(i-segStart)
		if it.IsError {
			if isRaw && key != "" {
				failedRaw[key] = i
			}
		} else if key != "" {
			if errIdx, had := failedRaw[key]; had && useIdx[it.ToolUseID] > errIdx {
				delete(failedRaw, key)
				if inSeg && it.ToolUseID != "" {
					recovers[it.ToolUseID] = true
				}
			}
		}
	}
	return recovers
}

func scanUnrecoveredErrorFromRangeInTurn(items []proto.Item, start, end int) bool {
	roundStart := 0
	for k := start - 1; k >= 0; k-- {
		if isErrorRecoveryRoundBoundary(items[k]) {
			roundStart = k + 1
			break
		}
	}
	roundEnd := len(items)
	for k := end; k < len(items); k++ {
		if isErrorRecoveryRoundBoundary(items[k]) {
			roundEnd = k
			break
		}
	}
	useKey := make(map[string]string)
	useIdx := make(map[string]int)
	failed := make(map[string]int)
	for i := roundStart; i < roundEnd; i++ {
		it := items[i]
		if it.Kind == proto.KindToolUse && it.ToolUseID != "" {
			useKey[it.ToolUseID] = canonicalToolOpKey(it)
			useIdx[it.ToolUseID] = i
			continue
		}
		if i < start {
			continue
		}
		if i < end {
			switch {
			case it.Kind == proto.KindToolResult:
				key := useKey[it.ToolUseID]
				if it.IsError {
					failed[key] = i
				} else if key != "" {
					if errIdx, had := failed[key]; had && useIdx[it.ToolUseID] > errIdx {
						delete(failed, key)
					}
				}
			case it.Fold != nil:
				if it.Fold.UnrecoveredError.IsUnrecovered() || (it.Fold.UnrecoveredError == proto.FoldErrorUnknown && it.Fold.Errors > 0) {
					failed[""] = i
				}
			}
			continue
		}
		if len(failed) == 0 {
			break
		}
		if it.Kind == proto.KindToolResult && !it.IsError {
			key := useKey[it.ToolUseID]
			if key != "" {
				if errIdx, had := failed[key]; had && useIdx[it.ToolUseID] > errIdx {
					delete(failed, key)
				}
			}
		}
	}
	return len(failed) > 0
}

// hostilePage is a page no runtime should write but a reader may meet: ids reused, crossed or empty, results before
// their calls, round boundaries on any kind of row, and inputs that are clipped, broken or equal only once normalized.
func hostilePage(r *rand.Rand, n int) []proto.Item {
	pick := func(of ...string) string { return of[r.IntN(len(of))] }
	// A page keeps to a few operations, so that some of its calls are retries of others.
	tools := []string{"Bash", pick("Bash", "Read", "bash ", "Task", "mcp__persona__task_review", "mcp__persona__notify_user",
		"mcp__persona__ask_escalate", "mcp__persona__schedule_run_quiet", "mcp__persona__persona_call", "persona.task_plan", "")}
	inputs := []string{`{"command":"go test","n":1}`, `{"n":1, "command":"go test"}`, pick(`{"n":1.0,"command":"go test"}`,
		`{"command":"x","command":"go vet"}`, `{"command":"go vet"}`, `{"command":"`, ``, `null`, "{\"command\":\"\xff\"}",
		`{"zz_persona_clipped":true}`, `{"verdict":"accepted"}`, `{"name":"notify_user","arguments":{}}`, `{"tier":"@fast"}`)}
	boundaries := 1 + r.IntN(200)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	items := make([]proto.Item, 0, n)
	answers := ""
	for i := range n {
		it := proto.Item{ID: fmt.Sprintf("line-%d#0", i), Seq: i + 1, TS: at.Add(time.Duration(i) * time.Second), Role: "assistant"}
		k := r.IntN(20)
		if answers != "" {
			k = 7
		}
		switch {
		case k < 7:
			it.Kind, it.ToolUseID = proto.KindToolUse, pick("a", "b", "c", "d", "e", "f", "g", "h", "")
			it.ToolName, it.ToolInput = pick(tools...), json.RawMessage(pick(inputs...))
			if r.IntN(12) == 0 {
				it.FullSize = 9000
			}
			if r.IntN(2) == 0 {
				answers = it.ToolUseID
			}
		case k < 14:
			it.Kind, it.Role, it.ToolUseID = proto.KindToolResult, "user", pick("a", "b", "c", "d", "e", "f", "g", "h", "", "never-called")
			if answers != "" {
				it.ToolUseID, answers = answers, ""
			}
			it.IsError = r.IntN(3) == 0
			it.Text = pick("ok", "", `{"background":true}`, `{"state":"open"}`, "Plan p1 needs the user's Start", strings.Repeat("x", 5000))
		case k < 16:
			it.Kind, it.Text, it.Narration = proto.KindText, "a public paragraph", r.IntN(3) == 0
		case k < 17:
			it.Kind, it.Text = proto.KindThinking, "a thought"
		case k < 18 && boundaries < 150:
			it.Kind, it.Role, it.Text, it.Queued = proto.KindText, "user", "go on", r.IntN(2) == 0
		case k < 19:
			it.Kind, it.Text = proto.KindNotice, "a notice"
			if r.IntN(2) == 0 {
				it.ModelSwitch = "other"
			}
		default:
			it.Kind = proto.KindFold
			it.Fold = &proto.Fold{ToolNames: []string{"Bash"}}
		}
		if r.IntN(boundaries) == 0 {
			it.Wake = true
		}
		if r.IntN(2*boundaries) == 0 {
			it.Compact = &proto.Compact{}
		}
		items = append(items, it)
	}
	return items
}

// TestFoldIndexMatchesTheScansItReplaced cuts hostile pages into segments in every way FoldWorkForward may and checks
// one index, carried over the segments in order, against a scan of the page for each of them.
func TestFoldIndexMatchesTheScansItReplaced(t *testing.T) {
	recovered, unrecovered, alerts := 0, 0, 0
	for seed := range uint64(1500) {
		r := rand.New(rand.NewPCG(seed, 7))
		items := hostilePage(r, r.IntN(70))
		page := newFoldIndex(items)
		for start := 0; start <= len(items); {
			end := min(len(items), start+r.IntN(12))
			collapses := make([]bool, end-start)
			for i := range collapses {
				collapses[i] = r.IntN(2) == 0
			}
			want := scanRecoversPriorRawErrorIDs(items, start, end, func(i int) bool { return collapses[i] })
			got := page.recoversPriorRawErrors(start, end, collapses)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d: items %d to %d recover %v, want %v", seed, start, end, got, want)
			}
			recovered += len(want)
			for from := start; from < end; from++ {
				to := from + 1 + r.IntN(end-from)
				wantErr := scanUnrecoveredErrorFromRangeInTurn(items, from, to)
				if got := page.unrecoveredErrorIn(from, to); got != wantErr {
					t.Fatalf("seed %d: items %d to %d leave an error = %v, want %v", seed, from, to, got, wantErr)
				}
				paired, ambiguous := PairedToolResults(items)
				wantAlert := hasOwnerAlertAttemptInRange(items, from, to, paired, ambiguous, toolUseIndex(items))
				if got := page.ownerAlertIn(from, to); got != wantAlert {
					t.Fatalf("seed %d: items %d to %d alert the owner = %v, want %v", seed, from, to, got, wantAlert)
				}
				if wantErr {
					unrecovered++
				}
				if wantAlert {
					alerts++
				}
			}
			start = end + r.IntN(3)
		}
	}
	if recovered < 300 || unrecovered < 1000 || alerts < 1000 {
		t.Fatalf("the pages hardly reach the rules: %d recovered, %d unrecovered, %d alerts", recovered, unrecovered, alerts)
	}
}

// TestFoldIndexKeepsItsPage checks that folding leaves the page as it was: the caller goes on to serve it.
func TestFoldIndexKeepsItsPage(t *testing.T) {
	for seed := range uint64(200) {
		items := hostilePage(rand.New(rand.NewPCG(seed, 11)), 60)
		first, second := FoldWorkForward(items), FoldWorkForward(items)
		if !reflect.DeepEqual(first, second) {
			t.Fatalf("seed %d: a second fold of the same page differs", seed)
		}
		if untouched := hostilePage(rand.New(rand.NewPCG(seed, 11)), 60); !reflect.DeepEqual(items, untouched) {
			t.Fatalf("seed %d: the fold changed its page", seed)
		}
	}
}

// TestFoldWorkForwardAsksForItsOwnRuns checks what each fold of a page read forward says about its run, and which
// results stay out of the folds, against the scans of the whole page.
func TestFoldWorkForwardAsksForItsOwnRuns(t *testing.T) {
	folds := 0
	for seed := range uint64(1000) {
		items := hostilePage(rand.New(rand.NewPCG(seed, 13)), 70)
		paired, ambiguous := PairedToolResults(items)
		uses := toolUseIndex(items)
		for _, it := range FoldWorkForward(items) {
			if it.Fold == nil || it.Fold.Items == 0 {
				continue
			}
			from, to := it.Seq-1, it.Seq-1+it.Fold.Items
			if got, want := it.Fold.UnrecoveredError.IsUnrecovered(), it.Fold.Errors > 0 && scanUnrecoveredErrorFromRangeInTurn(items, from, to); got != want {
				t.Fatalf("seed %d: the fold of items %d to %d leaves an error = %v, want %v", seed, from, to, got, want)
			}
			if got, want := it.Fold.OwnerAlert.IsAlert(), hasOwnerAlertAttemptInRange(items, from, to, paired, ambiguous, uses); got != want {
				t.Fatalf("seed %d: the fold of items %d to %d alerts the owner = %v, want %v", seed, from, to, got, want)
			}
			folds++
		}
	}
	if folds < 500 {
		t.Fatalf("only %d folds", folds)
	}
}

// TestFoldWorkForwardKeepsARetryOfAnEarlierSegment: the failure stays on the page before the paragraph, so the retry
// that clears it stays too.
func TestFoldWorkForwardKeepsARetryOfAnEarlierSegment(t *testing.T) {
	call := func(id, command string) proto.Item {
		return proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"` + command + `"}`)}
	}
	result := func(id string, failed bool) proto.Item {
		return proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: id, IsError: failed}
	}
	page := []proto.Item{
		call("a", "go test"), result("a", true),
		{Role: "assistant", Kind: proto.KindText, Text: "I will try again."},
		call("b", "ls"), result("b", false), call("c", "pwd"), result("c", false), call("d", "go test"), result("d", false),
	}
	kept := false
	for _, it := range FoldWorkForward(page) {
		kept = kept || it.Kind == proto.KindToolResult && it.ToolUseID == "d"
	}
	if !kept {
		t.Fatal("the retry folded away from the failure it clears")
	}
}
