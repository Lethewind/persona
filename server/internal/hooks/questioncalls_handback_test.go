package hooks

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hooks/hookwire"
)

func handBackInput() hookwire.Input {
	input := hookwire.Payload(`{"questions":[{"question":"Which?"}]}`)
	return hookwire.Input{HookEventName: "PermissionRequest", SessionID: decidedSession, ToolName: "AskUserQuestion", ToolInput: input}
}

// Once an ambiguous attempt is handed to the terminal, its original request cannot later recreate a phone wait.
func TestQuestionHandBackPreventsLaterOriginalPair(t *testing.T) {
	q := &Questions{}
	in := handBackInput()
	pre := in
	pre.HookEventName, pre.ToolUseID = "PreToolUse", "toolu_handback"
	now := time.Now()
	q.Before(pre, now)
	if !q.HandBack(in, "a1", nil, now) {
		t.Fatal("an unpaired ambiguous attempt was not handed back")
	}
	if id := q.Pair(in, "a1", false, now); id != "" {
		t.Fatalf("the original request paired %q after the attempt was handed back", id)
	}
}

// Handing back an ambiguous generation must not leak its first pending id into the next identical question.
func TestQuestionHandBackDoesNotLeakPendingIntoNextQuestion(t *testing.T) {
	q := &Questions{}
	in := handBackInput()
	now := time.Now()
	for _, id := range []string{"toolu_first", "toolu_second"} {
		pre := in
		pre.HookEventName, pre.ToolUseID = "PreToolUse", hookwire.ToolUseID(id)
		q.Before(pre, now)
	}
	if !q.HandBack(in, "a1", nil, now) {
		t.Fatal("the ambiguous attempt was not handed back")
	}
	if id := q.Pair(in, "a2", false, now); id != "" {
		t.Fatalf("the next question inherited the handed-back pending id %q", id)
	}
	for _, id := range []string{"toolu_first", "toolu_second"} {
		post := in
		post.HookEventName, post.ToolUseID = "PostToolUse", hookwire.ToolUseID(id)
		post.ToolInput = nil
		q.Complete(post, now)
	}
	pre := in
	pre.HookEventName, pre.ToolUseID = "PreToolUse", "toolu_third"
	q.Before(pre, now)
	if id := q.Pair(in, "a3", false, now); id != "toolu_third" {
		t.Fatalf("a completed handed-back generation blocked the next new question: %q", id)
	}
}

// A completion that preceded handBack must not keep the whole generation closed after the other call ends.
func TestQuestionHandBackSkipsAlreadyCompletedPending(t *testing.T) {
	q := &Questions{}
	in := handBackInput()
	now := time.Now()
	for _, id := range []string{"toolu_first", "toolu_second"} {
		pre := in
		pre.HookEventName, pre.ToolUseID = "PreToolUse", hookwire.ToolUseID(id)
		q.Before(pre, now)
	}
	firstPost := in
	firstPost.HookEventName, firstPost.ToolUseID = "PostToolUse", "toolu_first"
	q.Complete(firstPost, now)
	if !q.HandBack(in, "a1", nil, now) {
		t.Fatal("the ambiguous attempt was not handed back")
	}
	if id := q.Pair(in, "a2", false, now); id != "" {
		t.Fatalf("the outstanding question paired the completed id %q", id)
	}
	secondPost := in
	secondPost.HookEventName, secondPost.ToolUseID = "PostToolUse", "toolu_second"
	q.Complete(secondPost, now)
	pre := in
	pre.HookEventName, pre.ToolUseID = "PreToolUse", "toolu_third"
	q.Before(pre, now)
	if id := q.Pair(in, "a3", false, now); id != "toolu_third" {
		t.Fatalf("an already-completed pending id blocked the next question: %q", id)
	}
	_, answered, stop, id := q.Watch(context.Background(), in, "a0", false)
	defer stop()
	if id != "toolu_first" || !answered() {
		t.Fatalf("the late first PermissionRequest lost its completed pairing: id=%q answered=%v", id, answered())
	}
}

// If the original request paired while the transcript was being read, the stale ambiguity cannot cancel its card.
func TestQuestionOriginalPairBeforeHandBackWins(t *testing.T) {
	q := &Questions{}
	in := handBackInput()
	pre := in
	pre.HookEventName, pre.ToolUseID = "PreToolUse", "toolu_original"
	now := time.Now()
	q.Before(pre, now)
	if id := q.Pair(in, "a1", false, now); id != "toolu_original" {
		t.Fatalf("original pair %q", id)
	}
	if q.HandBack(in, "a1", nil, now) {
		t.Fatal("a stale ambiguous read handed back an already-paired attempt")
	}
	if id := q.Pair(in, "a1", true, now); id != "toolu_original" {
		t.Fatalf("the safe original pairing was lost: %q", id)
	}
}

// A waiter already registered on Watch must be woken and cancelled if HandBack wins for its attempt.
func TestQuestionHandBackCancelsLiveWaiter(t *testing.T) {
	q := &Questions{}
	in := handBackInput()
	now := time.Now()
	watchCtx, answered, stop, id := q.Watch(context.Background(), in, "a1", true)
	defer stop()
	if id != "" || answered() || watchCtx.Err() != nil {
		t.Fatalf("expected unpaired live waiter: id=%q answered=%v err=%v", id, answered(), watchCtx.Err())
	}
	if !q.HandBack(in, "a1", []string{"toolu_ambiguous"}, now) {
		t.Fatal("HandBack returned false for unpaired attempt")
	}
	if !answered() || watchCtx.Err() != context.Canceled {
		t.Fatalf("live waiter stayed blocked after HandBack: answered=%v err=%v", answered(), watchCtx.Err())
	}
}

// Restoring an attempt while its generation is being handed back must also cancel any live waiter for that attempt.
func TestQuestionRestoreDuringHandBackCancelsLiveWaiter(t *testing.T) {
	q := &Questions{}
	in := handBackInput()
	now := time.Now()
	if !q.HandBack(in, "a1", []string{"toolu_ambiguous"}, now) {
		t.Fatal("HandBack returned false")
	}
	watchCtx, answered, stop, _ := q.Watch(context.Background(), in, "a2", true)
	defer stop()
	// a2 is now recorded as handed back by Pair during Watch or by Restore below; also test a waiter registered
	// before HandBack that subsequently sees Restore on the handed-back generation.
	if !answered() || watchCtx.Err() != context.Canceled {
		t.Fatalf("waiter for a2 was not released: answered=%v err=%v", answered(), watchCtx.Err())
	}

	q2 := &Questions{}
	w2Ctx, w2Answered, stop2, _ := q2.Watch(context.Background(), in, "a2", true)
	defer stop2()
	if !q2.HandBack(in, "a1", []string{"toolu_ambiguous"}, now) {
		t.Fatal("HandBack(a1) returned false")
	}
	q2.Restore(in, "a2", "toolu_other", false, now)
	if !w2Answered() || w2Ctx.Err() != context.Canceled {
		t.Fatalf("live waiter for a2 stayed blocked after Restore marked it handed back: answered=%v err=%v", w2Answered(), w2Ctx.Err())
	}
}

// Restore must remove the restored tool_use_id from pending so the next identical question cannot reuse it.
func TestQuestionRestoreConsumesPendingID(t *testing.T) {
	q := &Questions{}
	in := handBackInput()
	now := time.Now()
	pre1 := in
	pre1.HookEventName, pre1.ToolUseID = "PreToolUse", "toolu_first"
	q.Before(pre1, now)
	q.Restore(in, "a1", "toolu_first", false, now)

	pre2 := in
	pre2.HookEventName, pre2.ToolUseID = "PreToolUse", "toolu_second"
	q.Before(pre2, now)
	if got := q.Pair(in, "a2", false, now); got != "toolu_second" {
		t.Fatalf("second question paired %q, want toolu_second (restored ID leaked in pending)", got)
	}
}

// Restore with empty attempt or empty id must be a no-op and never poison unrelated empty-attempt waiters.
func TestQuestionRestoreIgnoresEmptyAttemptOrID(t *testing.T) {
	q := &Questions{}
	in := handBackInput()
	now := time.Now()
	watchCtx, answered, stop, id := q.Watch(context.Background(), in, "", false)
	defer stop()
	if id != "" || answered() || watchCtx.Err() != nil {
		t.Fatalf("expected clean unpaired waiter: id=%q answered=%v err=%v", id, answered(), watchCtx.Err())
	}
	q.Restore(in, "", "toolu_leaked", true, now)
	q.Restore(in, "a1", "", true, now)
	if answered() || watchCtx.Err() != nil {
		t.Fatalf("Restore with empty attempt poisoned empty-attempt waiter: answered=%v err=%v", answered(), watchCtx.Err())
	}
	if got := q.Pair(in, "a1", true, now); got != "" {
		t.Fatalf("Restore with empty id polluted a1: %q", got)
	}
}

// Delayed PreToolUse replay for a handed-back tool_use_id must not re-enter pending and hijack a future question.
func TestQuestionBeforeIgnoresHandedBackToolUseID(t *testing.T) {
	q := &Questions{}
	in := handBackInput()
	now := time.Now()
	if !q.HandBack(in, "a1", []string{"toolu_handed_back"}, now) {
		t.Fatal("HandBack returned false")
	}
	// Delayed PreToolUse replay for the already handed-back call arrives.
	preDelayed := in
	preDelayed.HookEventName, preDelayed.ToolUseID = "PreToolUse", "toolu_handed_back"
	q.Before(preDelayed, now)

	// Handed-back call finishes in the terminal.
	post := in
	post.HookEventName, post.ToolUseID = "PostToolUse", "toolu_handed_back"
	q.Complete(post, now)

	// A new identical question whose own PreToolUse has not arrived yet must not pair the stale handed-back id.
	if got := q.Pair(in, "a2", false, now); got != "" {
		t.Fatalf("delayed PreToolUse for handed-back id leaked into next question: %q", got)
	}
}
