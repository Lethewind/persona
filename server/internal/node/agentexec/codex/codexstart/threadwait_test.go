package codexstart_test

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

const (
	reviewFooter    = "  enter confirm · esc skip\n"
	oldMisleading   = "第一条消息还没进它的会话记录" // i18n-ignore
	fullHooksReview = "  Hooks need review\n  8 hooks are new or changed.\n  Hooks can run outside the sandbox after you trust them.\n\n" +
		"› 1. Review hooks\n  2. Trust all and continue\n  3. Continue without trusting (hooks won't run)\n\n" + reviewFooter
)

// startTerminal is the terminal of one start: what it shows, whether Codex runs in it and the threads begun there.
type startTerminal struct {
	text    string
	codex   bool
	threads []codexask.LazyThread
	denied  bool // another terminal has every thread

	reads   int
	keys    [][]string
	claimed []string
}

func (s *startTerminal) Read(context.Context) (string, error) { s.reads++; return s.text, nil }

func (s *startTerminal) SendKeys(_ context.Context, keys ...string) error {
	s.keys = append(s.keys, keys)
	return nil
}

func (s *startTerminal) Failure(context.Context, string) error { return nil }

func (s *startTerminal) RunsCodex(context.Context) bool { return s.codex }

func (s *startTerminal) Threads() iter.Seq[codexask.LazyThread] { return slices.Values(s.threads) }

func (s *startTerminal) Claim(thread string) bool {
	s.claimed = append(s.claimed, thread)
	return !s.denied
}

func startedThread(cwd, id, first string, at time.Time) codexask.LazyThread {
	return codexask.NewLazyThread(cwd, at, false, func() (time.Time, string) { return at, first }, func() string { return id })
}

func TestWaitThreadAcceptsOnlyTheSameDirectory(t *testing.T) {
	root := t.TempDir()
	at := func(name string) string { return filepath.Join(root, name) }
	for _, dir := range []string{"workspace", "other"} {
		if err := os.Mkdir(at(dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("different directory", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			term := &startTerminal{threads: []codexask.LazyThread{startedThread(at("other"), "thread-1", "prompt", began)}}
			got, err := codexstart.NewWait(term, time.Millisecond, 10*time.Millisecond, time.Millisecond).Thread(t.Context(), at("workspace"), "prompt", began)
			if err == nil || got != "" || len(term.claimed) != 0 {
				t.Fatalf("Thread = (%q, %v), claims=%v, want timeout without a claim", got, err, term.claimed)
			}
		})
	})
	t.Run("another name of the same directory", func(t *testing.T) {
		for _, link := range []string{"asked", "recorded"} {
			if err := os.Symlink(at("workspace"), at(link)); err != nil {
				t.Skipf("no symlinks here: %v", err)
			}
		}
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			term := &startTerminal{threads: []codexask.LazyThread{startedThread(at("recorded"), "thread-1", "prompt", began)}}
			got, err := codexstart.NewWait(term, time.Millisecond, 10*time.Millisecond, time.Millisecond).Thread(t.Context(), at("asked"), "prompt", began)
			if err != nil || got != "thread-1" || len(term.claimed) != 1 {
				t.Fatalf("Thread = (%q, %v), claims=%v, want (%q, nil), one claim", got, err, term.claimed, "thread-1")
			}
		})
	})
}

// Only the thread this start made is its own: not one that began before it, nor one another message opened. Neither is
// registered under a public id.
func TestWaitThreadLeavesOtherThreadsUnregistered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		registered := 0
		other := func(at time.Time, first string) codexask.LazyThread {
			return codexask.NewLazyThread("/proj", began, false, func() (time.Time, string) { return at, first }, func() string { registered++; return "other" })
		}
		term := &startTerminal{threads: []codexask.LazyThread{other(began.Add(-time.Minute), "hi"), other(began, "something else"), startedThread("/proj", "ours", " hi\n", began)}}
		got, err := codexstart.NewWait(term, time.Millisecond, time.Second, time.Millisecond).Thread(t.Context(), "/proj", "hi", began)
		if err != nil || got != "ours" || registered != 0 {
			t.Fatalf("Thread = (%q, %v), %d other threads registered", got, err, registered)
		}
	})
}

func TestWaitThreadCancelledBetweenLooksReadsNothingMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Microsecond)
		defer cancel()
		term := &startTerminal{}
		_, err := codexstart.NewWait(term, time.Millisecond, time.Second, time.Millisecond).Thread(ctx, "/proj", "task", time.Now().Add(-time.Hour))
		if !errors.Is(err, context.DeadlineExceeded) || term.reads != 0 {
			t.Fatalf("cancelled wait = %v after %d reads", err, term.reads)
		}
	})
}

// waitForNothing waits a whole limit in virtual time for a thread that never comes.
func waitForNothing(t *testing.T, lang i18n.Lang, term *startTerminal, limit time.Duration) (id string, err error, took time.Duration) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		if term.denied {
			term.threads = []codexask.LazyThread{startedThread("/proj", "pub-1", "hi", began)}
		}
		id, err = codexstart.NewWait(term, max(limit/3, time.Millisecond), limit, time.Millisecond).Thread(i18n.With(t.Context(), lang), "/proj", "hi", began)
		took = time.Since(began)
	})
	return id, err, took
}

func TestWaitThreadTimeoutAndSignInClassification(t *testing.T) {
	// Timeout without a Codex agent keeps a generic launcher error (not *rpc.Error).
	_, err, _ := waitForNothing(t, "", &startTerminal{}, 20*time.Millisecond)
	var coded *rpc.Error
	if err == nil || errors.As(err, &coded) {
		t.Fatalf("timeout without agent = %v, want generic error", err)
	}

	// Timeout with a Codex agent returns CodeAgentStartStalled.
	_, err, _ = waitForNothing(t, "", &startTerminal{codex: true}, 20*time.Millisecond)
	if !errors.As(err, &coded) || coded.Code != proto.CodeAgentStartStalled {
		t.Fatalf("timeout with agent = %v, want CodeAgentStartStalled", err)
	}

	// The sign-in screen is refused at the first look.
	term := &startTerminal{codex: true, text: codexSignIn}
	_, err, _ = waitForNothing(t, "", term, 20*time.Millisecond)
	if !errors.As(err, &coded) || coded.Code != proto.CodeCodexNotLoggedIn || term.reads != 1 {
		t.Fatalf("sign-in screen = %v after %d reads, want CodeCodexNotLoggedIn at once", err, term.reads)
	}
}

func TestWaitThreadHooksReviewAndFooterNegativeControl(t *testing.T) {
	hooksReason := func(err error) bool {
		var coded *rpc.Error
		return errors.As(err, &coded) && coded.Code == proto.CodeAgentStartStalled && strings.Contains(string(coded.Data), proto.StartReasonHooksReview)
	}
	term := &startTerminal{codex: true, text: fullHooksReview}
	_, err, took := waitForNothing(t, "", term, time.Minute)
	if !hooksReason(err) || len(term.keys) != 0 || term.reads != 1 {
		t.Fatalf("hooks review = (%v, keys=%v, took=%s), want an immediate refusal with no keys", err, term.keys, took)
	}

	term = &startTerminal{codex: true, text: reviewFooter}
	_, err, took = waitForNothing(t, "", term, time.Minute)
	var coded *rpc.Error
	if hooksReason(err) || !errors.As(err, &coded) || coded.Code != proto.CodeAgentStartStalled || len(term.keys) != 0 || took < time.Minute {
		t.Fatalf("footer-only control = (%v, keys=%v, took=%s), want ordinary timeout without hooks-review match or keys", err, term.keys, took)
	}
	wantDefault := i18n.T(i18n.Default, "node-codex-start.thread_claim_timeout", i18n.Args{"seconds": time.Minute.Seconds()})
	if coded.Message != wantDefault {
		t.Fatalf("footer-only timeout message = %q, want %q", coded.Message, wantDefault)
	}
}

func TestWaitThreadTimeoutLocalizationAndErrorWrapping(t *testing.T) {
	locales := []struct {
		name     string
		ctxLang  i18n.Lang
		wantLang i18n.Lang
		wantSub  string
	}{
		{name: "default empty", ctxLang: "", wantLang: i18n.ZhHans, wantSub: "秒内没认出它这次的会话或未能完成关联"},
		{name: "zh-Hans", ctxLang: i18n.ZhHans, wantLang: i18n.ZhHans, wantSub: "秒内没认出它这次的会话或未能完成关联"},
		{name: "en", ctxLang: i18n.En, wantLang: i18n.En, wantSub: "couldn’t claim its Codex session within"},
		{name: "ja", ctxLang: i18n.Ja, wantLang: i18n.Ja, wantSub: "今回の起動と Codex のセッションを関連付けられませんでした"},
		{name: "unknown falls back to default", ctxLang: i18n.Lang("xx"), wantLang: i18n.ZhHans, wantSub: "秒内没认出它这次的会话或未能完成关联"},
	}
	budgets := []struct {
		wait        time.Duration
		wantSeconds string
	}{
		{wait: 250 * time.Millisecond, wantSeconds: "0.25"},
		{wait: 1500 * time.Millisecond, wantSeconds: "1.5"},
		{wait: 60 * time.Second, wantSeconds: "60"},
	}
	for _, loc := range locales {
		for _, budget := range budgets {
			for _, codex := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/codex=%v", loc.name, budget.wait, codex), func(t *testing.T) {
					term := &startTerminal{codex: codex, text: reviewFooter}
					id, err, took := waitForNothing(t, loc.ctxLang, term, budget.wait)
					if id != "" || err == nil {
						t.Fatalf("Thread = (%q, %v), want empty id and timeout error", id, err)
					}
					if len(term.keys) != 0 {
						t.Fatalf("keys = %v, want none on footer-only control", term.keys)
					}
					if took < budget.wait {
						t.Fatalf("took %s, want >= %s", took, budget.wait)
					}
					wantMsg := i18n.T(loc.wantLang, "node-codex-start.thread_claim_timeout", i18n.Args{"seconds": budget.wait.Seconds()})
					if gotSec := strconv.FormatFloat(budget.wait.Seconds(), 'g', -1, 64); gotSec != budget.wantSeconds {
						t.Fatalf("unexpected seconds formatting: %q != %q", gotSec, budget.wantSeconds)
					}
					if !strings.Contains(wantMsg, budget.wantSeconds) || !strings.Contains(wantMsg, loc.wantSub) {
						t.Fatalf("localized message %q missing %q or %q", wantMsg, budget.wantSeconds, loc.wantSub)
					}
					checkTimeoutWording(t, wantMsg)
					checkTimeoutError(t, err, codex, wantMsg)
				})
			}
		}
	}
}

type fataler interface {
	Helper()
	Fatalf(format string, args ...any)
}

func checkTimeoutWording(t fataler, message string) {
	t.Helper()
	for _, wrong := range []string{"{seconds}", oldMisleading, "新标签", "new tab", "新しいタブ"} { // i18n-ignore
		if strings.Contains(message, wrong) {
			t.Fatalf("message %q has unresolved placeholder or inaccurate wording", message)
		}
	}
}

// checkTimeoutError: only a Codex that still runs makes the timeout a stalled start.
func checkTimeoutError(t fataler, err error, codex bool, message string) {
	t.Helper()
	var coded *rpc.Error
	if stalled := errors.As(err, &coded); stalled != codex {
		t.Fatalf("Codex running %v: err = %v", codex, err)
	}
	if codex && (coded.Code != proto.CodeAgentStartStalled || coded.Message != message) {
		t.Fatalf("err = %v, want CodeAgentStartStalled(%q)", err, message)
	}
	if !codex && err.Error() != message {
		t.Fatalf("err.Error() = %q, want %q", err.Error(), message)
	}
}

func TestRapidWaitThreadTimeoutDiagnosticsInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		limit := time.Duration(rapid.IntRange(50, 300000).Draw(rt, "limitMs")) * time.Millisecond
		lang := rapid.SampledFrom([]i18n.Lang{"", i18n.ZhHans, i18n.En, i18n.Ja, i18n.Lang("fr"), i18n.Lang("invalid")}).Draw(rt, "locale")
		term := &startTerminal{
			codex:  rapid.Bool().Draw(rt, "codex"),
			denied: rapid.Bool().Draw(rt, "claimDenied"),
			text: rapid.SampledFrom([]string{"", "› Ask Codex to do anything\n", reviewFooter,
				"  Pick a color theme\n\n› 1. Dark\n  2. Light\n"}).Draw(rt, "screen"),
		}
		id, err, took := waitForNothing(t, lang, term, limit)
		if id != "" || err == nil {
			rt.Fatalf("Thread = (%q, %v), want empty id and error", id, err)
		}
		if len(term.keys) != 0 {
			rt.Fatalf("keys = %v, want none for screen %q", term.keys, term.text)
		}
		if tried := slices.Contains(term.claimed, "pub-1"); tried != term.denied || slices.ContainsFunc(term.claimed, func(c string) bool { return c != "pub-1" }) {
			rt.Fatalf("claims = %v, with a thread there %v", term.claimed, term.denied)
		}
		if took < limit {
			rt.Fatalf("took %s, want full wait budget >= %s", took, limit)
		}
		effective := lang.Or(i18n.Default)
		args := i18n.Args{"seconds": limit.Seconds()}
		wantMsg := i18n.T(effective, "node-codex-start.thread_claim_timeout", args)
		if !strings.Contains(wantMsg, strconv.FormatFloat(limit.Seconds(), 'g', -1, 64)) {
			rt.Fatalf("message %q missing the seconds of %s", wantMsg, limit)
		}
		if (effective == i18n.En || effective == i18n.Ja) && wantMsg == i18n.T(i18n.ZhHans, "node-codex-start.thread_claim_timeout", args) {
			rt.Fatalf("locale %q produced default zh-Hans text %q", effective, wantMsg)
		}
		checkTimeoutWording(rt, wantMsg)
		checkTimeoutError(rt, err, term.codex, wantMsg)
	})
}
