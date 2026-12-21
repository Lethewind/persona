package codexdesktop

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// Bound the property iterations so the -race gate stays fast.
func TestRapidHoldCoalesceAndOrder(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "40")
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 14).Draw(rt, "messages")
		oncePool := []assistantwire.RelayOnceID{"", "a", "b", "a", "c", "b"}
		var held []Message
		seenOnce := map[assistantwire.RelayOnceID]bool{}
		wantLen := 0
		for i := 0; i < n; i++ {
			once := oncePool[rapid.IntRange(0, len(oncePool)-1).Draw(rt, "once")]
			m := Message{onceID: once, text: rapid.String().Draw(rt, "text")}
			next, dup := CoalesceAppend(held, m)
			if once != "" && seenOnce[once] {
				if !dup {
					rt.Fatalf("duplicate once %q was appended", once)
				}
				if len(next) != wantLen {
					rt.Fatalf("duplicate changed length")
				}
				continue
			}
			if dup {
				rt.Fatalf("fresh message reported duplicate")
			}
			if once != "" {
				seenOnce[once] = true
			}
			held = next
			wantLen++
			if len(held) != wantLen {
				rt.Fatalf("length %d want %d", len(held), wantLen)
			}
		}
		q := NewHoldQueue()
		s1 := Source{home: "h", thread: "t"}
		s2 := Source{home: "h", thread: "t"}
		s3 := Source{home: "h2", thread: "t"}
		if q.ThreadFor(s1) != q.ThreadFor(s2) {
			t.Fatal("same source must map to one thread")
		}
		if q.ThreadFor(s1) == q.ThreadFor(s3) {
			t.Fatal("different home must map to distinct threads")
		}
	})
}

func TestRapidRecentlyStarted(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "40")
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Unix(1_700_000_000, 0)
		grace := time.Duration(rapid.Int64Range(1, 1000).Draw(rt, "grace")) * time.Millisecond
		age := time.Duration(rapid.Int64Range(0, 2000).Draw(rt, "age")) * time.Millisecond
		started := now.Add(-age)
		sameMark := rapid.Bool().Draw(rt, "sameMark")
		startMark, mark := "m1", "m2"
		if sameMark {
			mark = "m1"
		}
		got := RecentlyStartedAt(started, startMark, mark, now, grace)
		want := age < grace && sameMark
		if got != want {
			rt.Fatalf("RecentlyStarted age=%v grace=%v same=%v got %v want %v", age, grace, sameMark, got, want)
		}
		if RecentlyStartedAt(time.Time{}, "m", "m", now, grace) {
			rt.Fatal("zero start time must not be recent")
		}
	})
}

func TestRapidTurnInputs(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "40")
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(rt, "msgs")
		var msgs []Message
		var texts []string
		imageCount := 0
		for i := 0; i < n; i++ {
			text := rapid.StringMatching(`[a-z ]{0,12}`).Draw(rt, "text")
			var paths []string
			if rapid.Bool().Draw(rt, "image") {
				paths = []string{"/img/" + rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(rt, "p") + ".png"}
				imageCount += len(paths)
			}
			msgs = append(msgs, Message{text: text, paths: paths})
			if text != "" {
				texts = append(texts, text)
			}
		}
		in := TurnInputs(msgs)
		var wantText string
		if len(texts) > 0 {
			wantText = strings.Join(texts, "\n\n")
		}
		textElems, imgElems := 0, 0
		var gotText string
		for _, item := range in {
			switch v := item.(type) {
			case turnTextInput:
				textElems++
				gotText = v.Text
				if len(v.TextElements) != 0 {
					rt.Fatal("text element must carry an empty text_elements array")
				}
			case turnImageInput:
				imgElems++
			}
		}
		if wantText != "" {
			if textElems != 1 || gotText != wantText {
				rt.Fatalf("text elem=%d text=%q want %q", textElems, gotText, wantText)
			}
		} else if textElems != 0 {
			rt.Fatal("empty texts must not produce a text element")
		}
		if imgElems != imageCount {
			rt.Fatalf("images %d want %d", imgElems, imageCount)
		}
		sawImage := false
		for _, item := range in {
			if _, ok := item.(turnImageInput); ok {
				sawImage = true
			}
			if sawImage {
				if _, ok := item.(turnTextInput); ok {
					rt.Fatal("text element must precede images")
				}
			}
		}
	})
}

func TestRapidPlanQueuedNow(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "60")
	rapid.Check(t, func(rt *rapid.T) {
		k := rapid.IntRange(0, 8).Draw(rt, "entries")
		textPool := []string{"alpha", "beta", "gamma", "alpha"}
		entries := make([]QueueItem, 0, k)
		for i := 0; i < k; i++ {
			text := textPool[rapid.IntRange(0, len(textPool)-1).Draw(rt, "t")]
			withID := rapid.Bool().Draw(rt, "id")
			nonText := rapid.Bool().Draw(rt, "nontext")
			in := []queueInput{{Type: "text", Text: text}}
			if nonText {
				in = append(in, queueInput{Type: "localImage", Path: "/x.png"})
			}
			e := QueueItem{input: in}
			if withID {
				e.id = "id-" + strings.Repeat("a", i+1)
			}
			entries = append(entries, e)
		}
		want := textPool[rapid.IntRange(0, len(textPool)-1).Draw(rt, "want")]

		item, err := PlanQueuedNow(want, entries)
		// Mirror the planner's exact decision: text-matching entries with an id are
		// candidates; any non-text-only candidate is an immediate safety refusal.
		var candidates []QueueItem
		unsafe := false
		for _, e := range entries {
			if e.HasID() && QueueTextMatches(want, e.Text()) {
				if !e.TextOnly() {
					unsafe = true
				}
				candidates = append(candidates, e)
			}
		}
		switch {
		case unsafe:
			if err == nil || err.Code != "send_now_unsupported" {
				rt.Fatalf("non-text candidate must be safety-refused, got %v", err)
			}
		case len(candidates) == 1:
			if err != nil {
				rt.Fatalf("unique eligible must succeed, got %v", err)
			}
			if !QueueTextMatches(want, item.Text()) || !item.HasID() {
				rt.Fatal("returned item does not match the want")
			}
		case len(candidates) == 0:
			if err == nil || (err.Code != "send_now_unrecognized" && err.Code != "send_now_unsupported" && err.Code != "nothing_queued") {
				rt.Fatalf("no eligible match must be a coded refusal, got %v", err)
			}
		default:
			if err == nil || err.Code != "send_now_unrecognized" {
				rt.Fatalf("multiple matches must be ambiguous, got %v", err)
			}
		}

		single := []QueueItem{{id: "only", input: []queueInput{{Type: "text", Text: "x"}}}}
		if got, e := PlanQueuedStart("", single); e != nil || got.ID() != "only" {
			rt.Fatalf("single id start = %v %v", got, e)
		}
	})
}

func TestRapidEditPlanRoundTrip(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "60")
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 9).Draw(rt, "n")
		expected := make([]string, n)
		for i := range expected {
			expected[i] = "msg-" + string(rune('a'+i%26)) + "-" + strings.Repeat("x", i)
		}
		target := rapid.IntRange(0, n-1).Draw(rt, "target")
		keep := make([]int, 0, n-1)
		for i := 0; i < n; i++ {
			if i != target {
				keep = append(keep, i)
			}
		}
		sel, ok := PlanEdit(keep, expected)
		if !ok || sel.target != target {
			rt.Fatalf("legal delete target %d: ok=%v sel=%+v", target, ok, sel)
		}
		rem := RemainingEditTexts(expected, keep)
		if len(rem) != n-1 {
			rt.Fatal("remaining length mismatch")
		}
		for i, idx := range keep {
			if rem[i] != expected[idx] {
				rt.Fatal("remaining projection mismatch")
			}
		}
		entries := make([]QueueItem, n)
		for i, tx := range expected {
			entries[i] = QueueItem{id: "id" + string(rune('a'+i)), input: []queueInput{{Type: "text", Text: tx}}}
		}
		if changed, unsupported := VerifyEditEntries(entries, expected, target); changed || unsupported {
			rt.Fatalf("exact queue must verify: changed=%v unsupported=%v", changed, unsupported)
		}
		if changed, _ := VerifyEditEntries(entries[:n-1], expected, target); !changed {
			rt.Fatal("shorter queue must be reported changed")
		}
		// A target whose text matches but which also carries a non-text input is
		// structurally present yet unsafe to withdraw as text.
		bad := append([]QueueItem(nil), entries...)
		bad[target] = QueueItem{id: "bad", input: []queueInput{
			{Type: "text", Text: expected[target]},
			{Type: "localImage", Path: "/x"},
		}}
		if changed, unsupported := VerifyEditEntries(bad, expected, target); changed || !unsupported {
			rt.Fatalf("text+image target must be unsupported (changed=%v unsupported=%v)", changed, unsupported)
		}
	})
}

func TestRapidAppStateProjection(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "40")
	ids := []string{
		"aaaaaaaa-1111-4111-8111-000000000001",
		"bbbbbbbb-2222-4222-8222-000000000002",
		"cccccccc-3333-4333-8333-000000000003",
		"dddddddd-4444-4444-8444-000000000004",
		"eeeeeeee-5555-4555-8555-000000000005",
	}
	projects := map[string]string{"p1": "canonical-1", "p2": "canonical-2"}
	rapid.Check(t, func(rt *rapid.T) {
		maxSidebar := rapid.IntRange(1, 8).Draw(rt, "max")
		in := appStateInput{
			Unread:            []string{ids[0], ids[1]},
			Projectless:       []string{ids[2]},
			LegacyAssignments: map[string]string{ids[3]: "p1"},
			ThreadProjects:    map[string]string{},
			NativeProjectIDs:  projects,
		}
		// Native thread-project values are already canonical per the snapshot contract;
		// legacy assignments carry native ids and are canonicalized through the map.
		for idx, id := range ids {
			if idx == 3 {
				continue // legacy-only fixture; no native entry must override it
			}
			switch rapid.IntRange(0, 3).Draw(rt, "outcome") {
			case 1:
				in.ThreadProjects[id] = ""
			case 2:
				in.ThreadProjects[id] = "canonical-1"
			case 3:
				in.ThreadProjects[id] = "canonical-2"
			}
		}
		got := mergeAppState(in, maxSidebar)

		if !got.Unread()[ids[0]] || !got.Unread()[ids[1]] || len(got.Unread()) != 2 {
			rt.Fatalf("unread projection wrong: %v", got.Unread())
		}
		for id, pid := range in.ThreadProjects {
			if pid == "" {
				if !got.Projectless()[id] {
					rt.Fatalf("%s should be projectless", id)
				}
				if _, ok := got.Assigned()[id]; ok {
					rt.Fatalf("%s must not be assigned", id)
				}
			} else {
				if got.Assigned()[id] != pid {
					rt.Fatalf("%s assigned %q want canonical %q", id, got.Assigned()[id], pid)
				}
				if got.Projectless()[id] {
					rt.Fatalf("%s must not be projectless when assigned", id)
				}
			}
		}
		// The legacy-only thread (ids[3]) is canonicalized through NativeProjectIDs.
		if got.Assigned()[ids[3]] != "canonical-1" {
			rt.Fatalf("legacy assignment not canonicalized: %q", got.Assigned()[ids[3]])
		}
		sb := got.Sidebar()
		if len(sb) > maxSidebar {
			rt.Fatalf("sidebar %d exceeds cap %d", len(sb), maxSidebar)
		}
		for i := 1; i < len(sb); i++ {
			if sb[i-1] >= sb[i] {
				rt.Fatalf("sidebar not sorted/unique at %v", sb)
			}
		}
		for _, id := range sb {
			if !validRapidID(id) {
				rt.Fatalf("invalid id in sidebar: %q", id)
			}
			if !got.Projectless()[id] {
				if _, ok := got.Assigned()[id]; !ok {
					rt.Fatalf("sidebar id %s has no ownership", id)
				}
			}
		}
	})
}

func validRapidID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' || c == '-') {
			return false
		}
	}
	return true
}
