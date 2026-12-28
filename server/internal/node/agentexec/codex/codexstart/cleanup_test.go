package codexstart_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type stubOrganizer struct {
	host.Launcher
	host.Organizer
	closeErr error
	closed   int
}

func (s *stubOrganizer) Close(context.Context, host.PaneRef, string, string) error {
	s.closed++
	return s.closeErr
}

func TestCloseStartMapsMissingPaneAndProofRequiredErrors(t *testing.T) {
	created := &host.Created{Pane: host.ParsePane("w1:p2"), SpaceID: "w1", SlotID: "w1:t2"}
	msg := func(pane, reason string) string { return fmt.Sprintf("cleanup %s: %s", pane, reason) }

	// pane_not_found succeeds directly without needing a layout proof.
	org := &stubOrganizer{closeErr: &herdr.Error{Code: "pane_not_found", Message: "already gone"}}
	if err := codexstart.CloseStart(context.Background(), codexstart.NewAbandonedStart(org, created, "w1", ""), nil, msg); err != nil {
		t.Fatalf("pane_not_found returned error: %v", err)
	}

	// tab_not_found and workspace_not_found require gone proof to return true.
	for _, code := range []string{"tab_not_found", "workspace_not_found"} {
		org = &stubOrganizer{closeErr: &herdr.Error{Code: code, Message: "gone"}}
		if err := codexstart.CloseStart(context.Background(), codexstart.NewAbandonedStart(org, created, "w1", ""), func(context.Context, codexstart.AbandonedStart) bool { return true }, msg); err != nil {
			t.Fatalf("%s with gone=true failed: %v", code, err)
		}
		err := codexstart.CloseStart(context.Background(), codexstart.NewAbandonedStart(org, created, "w1", ""), func(context.Context, codexstart.AbandonedStart) bool { return false }, msg)
		var coded *rpc.Error
		if !errors.As(err, &coded) || coded.Code != proto.CodeAgentStartStalled {
			t.Fatalf("%s with gone=false = %v, want CodeAgentStartStalled", code, err)
		}
	}
}

func TestPaneGonePredicate(t *testing.T) {
	if !codexstart.PaneGone(
		[]host.Agent{{PaneID: "w1:p1"}},
		[]host.Agent{{PaneID: "w1:p3"}},
		"w1:p2",
	) {
		t.Fatal("absent pane reported as still present")
	}
	if codexstart.PaneGone([]host.Agent{{PaneID: "w1:p2"}}, nil, "w1:p2") {
		t.Fatal("pane present in layout panes reported as gone")
	}
	if codexstart.PaneGone(nil, []host.Agent{{PaneID: "w1:p2"}}, "w1:p2") {
		t.Fatal("pane present in layout agents reported as gone")
	}
}

func TestWaitThreadTimeoutAndSignInClassification(t *testing.T) {
	now := time.Now()
	basePorts := func(paneIsCodex bool, screenText string) codexstart.ThreadWaitPorts {
		cur := now
		return codexstart.ThreadWaitPorts{
			Poll:        10 * time.Millisecond,
			MaxWait:     20 * time.Millisecond,
			DialogPause: time.Millisecond,
			HomeBudget:  func() time.Duration { return time.Second },
			Homes:       func(string) []string { return nil },
			Rollouts:    func(string, time.Time) []codexstart.Rollout { return nil },
			ReadPane:    func(context.Context, string) (string, error) { return screenText, nil },
			StartupFailure: func(context.Context, string, string) error {
				return nil
			},
			SendKeys:       func(context.Context, string, ...string) error { return nil },
			SkipUpdateKeys: func(string) []string { return nil },
			Sleep: func(_ context.Context, d time.Duration) bool {
				cur = cur.Add(d)
				return true
			},
			Now:          func() time.Time { return cur },
			EvalSymlinks: func(p string) (string, error) { return p, nil },
			PaneIsCodex:  func(context.Context, string) bool { return paneIsCodex },
			SignInError:  &rpc.Error{Code: proto.CodeCodexNotLoggedIn, Message: "sign in"},
			StallError:   func(m string) error { return &rpc.Error{Code: proto.CodeAgentStartStalled, Message: m} },
		}
	}

	// Timeout without a Codex agent keeps a generic launcher error (not *rpc.Error).
	_, err := codexstart.WaitThread(context.Background(), "w1:p2", "/proj", "hi", now, basePorts(false, ""))
	var coded *rpc.Error
	if err == nil || errors.As(err, &coded) {
		t.Fatalf("timeout without agent = %v, want generic error", err)
	}

	// Timeout with a Codex agent returns CodeAgentStartStalled.
	_, err = codexstart.WaitThread(context.Background(), "w1:p2", "/proj", "hi", now, basePorts(true, ""))
	if !errors.As(err, &coded) || coded.Code != proto.CodeAgentStartStalled {
		t.Fatalf("timeout with agent = %v, want CodeAgentStartStalled", err)
	}

	// Sign-in screen returns SignInError immediately.
	_, err = codexstart.WaitThread(context.Background(), "w1:p2", "/proj", "hi", now, basePorts(true, codexSignIn))
	if !errors.As(err, &coded) || coded.Code != proto.CodeCodexNotLoggedIn {
		t.Fatalf("sign-in screen = %v, want CodeCodexNotLoggedIn", err)
	}
}

func TestWaitThreadHooksReviewAndFooterNegativeControl(t *testing.T) {
	const hooksReview = "  Hooks need review\n  8 hooks are new or changed.\n  Hooks can run outside the sandbox after you trust them.\n\n" +
		"› 1. Review hooks\n  2. Trust all and continue\n  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"
	const footerOnly = "  enter confirm · esc skip\n"

	hooksErr := &rpc.Error{Code: proto.CodeAgentStartStalled, Message: "hooks review required"}
	run := func(screenText string) (error, int, time.Duration) {
		now := time.Now()
		cur := now
		sentKeys := 0
		ports := codexstart.ThreadWaitPorts{
			Poll:        10 * time.Millisecond,
			MaxWait:     time.Minute,
			DialogPause: time.Millisecond,
			HomeBudget:  func() time.Duration { return time.Second },
			Homes:       func(string) []string { return nil },
			Rollouts:    func(string, time.Time) []codexstart.Rollout { return nil },
			ReadPane:    func(context.Context, string) (string, error) { return screenText, nil },
			StartupFailure: func(context.Context, string, string) error {
				return nil
			},
			SendKeys: func(context.Context, string, ...string) error {
				sentKeys++
				return nil
			},
			SkipUpdateKeys: func(string) []string { return nil },
			Sleep: func(_ context.Context, d time.Duration) bool {
				cur = cur.Add(d)
				return true
			},
			Now:              func() time.Time { return cur },
			EvalSymlinks:     func(p string) (string, error) { return p, nil },
			PaneIsCodex:      func(context.Context, string) bool { return true },
			SignInError:      &rpc.Error{Code: proto.CodeCodexNotLoggedIn, Message: "sign in"},
			HooksReviewError: hooksErr,
			StallError:       func(m string) error { return &rpc.Error{Code: proto.CodeAgentStartStalled, Message: m} },
		}
		_, err := codexstart.WaitThread(context.Background(), "w1:p2", "/proj", "hi", now, ports)
		return err, sentKeys, cur.Sub(now)
	}

	err, keys, elapsed := run(hooksReview)
	if !errors.Is(err, hooksErr) || keys != 0 || elapsed >= time.Second {
		t.Fatalf("hooks review = (%v, keys=%d, elapsed=%s), want immediate HooksReviewError with no keys", err, keys, elapsed)
	}

	err, keys, elapsed = run(footerOnly)
	var coded *rpc.Error
	if errors.Is(err, hooksErr) || !errors.As(err, &coded) || coded.Code != proto.CodeAgentStartStalled || keys != 0 || elapsed < time.Minute {
		t.Fatalf("footer-only control = (%v, keys=%d, elapsed=%s), want ordinary timeout without hooks-review match or keys", err, keys, elapsed)
	}
	wantDefault := i18n.T(i18n.Default, "node-codex-start.thread_claim_timeout", i18n.Args{"seconds": time.Minute.Seconds()})
	if coded.Message != wantDefault {
		t.Fatalf("footer-only timeout message = %q, want %q", coded.Message, wantDefault)
	}
}

func TestWaitThreadTimeoutLocalizationAndErrorWrapping(t *testing.T) {
	const (
		footerOnly    = "  enter confirm · esc skip\n"
		oldMisleading = "第一条消息还没进它的会话记录"
	)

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
			for _, paneIsCodex := range []bool{false, true} {
				tcName := fmt.Sprintf("%s/%s/codex=%v", loc.name, budget.wait, paneIsCodex)
				t.Run(tcName, func(t *testing.T) {
					began := time.Now().Add(time.Hour)
					cur := began
					sentKeys := 0
					ports := codexstart.ThreadWaitPorts{
						Poll:        max(budget.wait/2, time.Millisecond),
						MaxWait:     budget.wait,
						DialogPause: time.Millisecond,
						HomeBudget:  func() time.Duration { return time.Second },
						Homes:       func(string) []string { return nil },
						Rollouts:    func(string, time.Time) []codexstart.Rollout { return nil },
						ReadPane:    func(context.Context, string) (string, error) { return footerOnly, nil },
						StartupFailure: func(context.Context, string, string) error {
							return nil
						},
						SendKeys: func(context.Context, string, ...string) error {
							sentKeys++
							return nil
						},
						SkipUpdateKeys: func(string) []string { return nil },
						Sleep: func(_ context.Context, d time.Duration) bool {
							cur = cur.Add(d)
							return true
						},
						Now:              func() time.Time { return cur },
						EvalSymlinks:     func(p string) (string, error) { return p, nil },
						PaneIsCodex:      func(context.Context, string) bool { return paneIsCodex },
						SignInError:      &rpc.Error{Code: proto.CodeCodexNotLoggedIn, Message: "sign in"},
						HooksReviewError: &rpc.Error{Code: proto.CodeAgentStartStalled, Message: "hooks review"},
						StallError:       func(m string) error { return &rpc.Error{Code: proto.CodeAgentStartStalled, Message: m} },
					}

					ctx := i18n.With(context.Background(), loc.ctxLang)
					id, err := codexstart.WaitThread(ctx, "w1:p2", "/proj", "hi", began, ports)
					if id != "" || err == nil {
						t.Fatalf("WaitThread = (%q, %v), want empty id and timeout error", id, err)
					}
					if sentKeys != 0 {
						t.Fatalf("sentKeys = %d, want 0 on footer-only control", sentKeys)
					}
					if elapsed := cur.Sub(began); elapsed < budget.wait {
						t.Fatalf("elapsed = %s, want >= %s", elapsed, budget.wait)
					}

					wantMsg := i18n.T(loc.wantLang, "node-codex-start.thread_claim_timeout", i18n.Args{"seconds": budget.wait.Seconds()})
					if gotSec := strconv.FormatFloat(budget.wait.Seconds(), 'g', -1, 64); gotSec != budget.wantSeconds {
						t.Fatalf("unexpected seconds formatting: %q != %q", gotSec, budget.wantSeconds)
					}
					if !strings.Contains(wantMsg, budget.wantSeconds) || !strings.Contains(wantMsg, loc.wantSub) {
						t.Fatalf("localized message %q missing %q or %q", wantMsg, budget.wantSeconds, loc.wantSub)
					}
					if strings.Contains(wantMsg, "{seconds}") || strings.Contains(wantMsg, oldMisleading) ||
						strings.Contains(wantMsg, "新标签") || strings.Contains(wantMsg, "new tab") || strings.Contains(wantMsg, "新しいタブ") {
						t.Fatalf("localized message %q has unresolved placeholder or inaccurate wording", wantMsg)
					}

					var coded *rpc.Error
					if paneIsCodex {
						if !errors.As(err, &coded) || coded.Code != proto.CodeAgentStartStalled || coded.Message != wantMsg {
							t.Fatalf("paneIsCodex=true err = %v, want CodeAgentStartStalled(%q)", err, wantMsg)
						}
					} else {
						if errors.As(err, &coded) {
							t.Fatalf("paneIsCodex=false err = %v, want non-*rpc.Error", err)
						}
						if err.Error() != wantMsg {
							t.Fatalf("paneIsCodex=false err.Error() = %q, want %q", err.Error(), wantMsg)
						}
					}
				})
			}
		}
	}
}
