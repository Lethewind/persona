package codexstart

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

func TestRapidSameCwdAcceptsEquivalentDirectoryOnly(t *testing.T) {
	const requested, resolved, equivalent = "/w", "/resolved", "/W"
	sameDir := func(left, right string) bool {
		return (left == requested && right == equivalent) || (left == equivalent && right == requested)
	}

	rapid.Check(t, func(t *rapid.T) {
		candidate := rapid.SampledFrom([]string{requested, resolved, equivalent, "/other"}).Draw(t, "candidate")
		got := sameCwd(candidate, requested, resolved, sameDir)
		want := candidate == requested || candidate == resolved || candidate == equivalent
		if got != want {
			t.Fatalf("sameCwd(%q) = %v, want %v", candidate, got, want)
		}
	})
}

func TestRapidWaitThreadTimeoutDiagnosticsInvariants(t *testing.T) {
	const (
		footerOnly    = "  enter confirm · esc skip\n"
		oldMisleading = "第一条消息还没进它的会话记录"
	)

	sentinelStall := errors.New("stalled")
	sentinelHooks := errors.New("hooks-review")
	sentinelSignIn := errors.New("sign-in")

	rapid.Check(t, func(t *rapid.T) {
		maxWaitMs := rapid.IntRange(50, 300000).Draw(t, "maxWaitMs")
		maxWait := time.Duration(maxWaitMs) * time.Millisecond
		rawLang := rapid.SampledFrom([]i18n.Lang{
			"",
			i18n.ZhHans,
			i18n.En,
			i18n.Ja,
			i18n.Lang("fr"),
			i18n.Lang("invalid"),
		}).Draw(t, "locale")
		paneIsCodex := rapid.Bool().Draw(t, "paneIsCodex")
		claimDenied := rapid.Bool().Draw(t, "claimDenied")
		screenText := rapid.SampledFrom([]string{
			"",
			"› Ask Codex to do anything\n",
			footerOnly,
			"  Pick a color theme\n\n› 1. Dark\n  2. Light\n",
		}).Draw(t, "screenText")

		began := time.Now().Add(time.Hour)
		cur := began
		sentKeys := 0
		claimCalls := 0
		var claimedPane, claimedID string
		stallCalls := 0
		var stallMessage string

		ports := ThreadWaitPorts{
			Poll:        max(maxWait/3, time.Millisecond),
			MaxWait:     maxWait,
			DialogPause: time.Millisecond,
			HomeBudget:  func() time.Duration { return time.Second },
			Homes: func(string) []string {
				if claimDenied {
					return []string{"/home"}
				}
				return nil
			},
			Rollouts: func(string, time.Time) []Rollout {
				if !claimDenied {
					return nil
				}
				return []Rollout{{Path: "/home/r.jsonl", ID: "raw-1", Cwd: "/proj", Mtime: began}}
			},
			ThreadStart: func(string) (time.Time, string) { return began, "hello" },
			PublicID:    func(string, string) string { return "pub-1" },
			Claim: func(pane, id string) bool {
				claimCalls++
				claimedPane = pane
				claimedID = id
				return false
			},
			ReadPane: func(context.Context, string) (string, error) { return screenText, nil },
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
			SignInError:      sentinelSignIn,
			HooksReviewError: sentinelHooks,
			StallError: func(message string) error {
				stallCalls++
				stallMessage = message
				return fmt.Errorf("%w: %s", sentinelStall, message)
			},
		}

		ctx := i18n.With(context.Background(), rawLang)
		gotID, err := WaitThread(ctx, "w1:p2", "/proj", "hello", began, ports)
		if gotID != "" || err == nil {
			t.Fatalf("WaitThread = (%q, %v), want empty id and error", gotID, err)
		}
		if sentKeys != 0 {
			t.Fatalf("sentKeys = %d, want 0 for screen %q", sentKeys, screenText)
		}
		if claimDenied {
			if claimCalls == 0 || claimedPane != "w1:p2" || claimedID != "pub-1" {
				t.Fatalf("claimDenied=true: claimCalls=%d pane=%q id=%q, want >0 attempts for (w1:p2, pub-1)", claimCalls, claimedPane, claimedID)
			}
		} else if claimCalls != 0 {
			t.Fatalf("claimDenied=false: claimCalls=%d, want 0", claimCalls)
		}
		if errors.Is(err, sentinelHooks) || errors.Is(err, sentinelSignIn) {
			t.Fatalf("timeout misclassified as hooks/sign-in: %v", err)
		}
		if elapsed := cur.Sub(began); elapsed < maxWait {
			t.Fatalf("elapsed = %s, want full wait budget >= %s", elapsed, maxWait)
		}

		effectiveLang := rawLang.Or(i18n.Default)
		wantMsg := i18n.T(effectiveLang, "node-codex-start.thread_claim_timeout", i18n.Args{"seconds": maxWait.Seconds()})
		wantSeconds := strconv.FormatFloat(maxWait.Seconds(), 'g', -1, 64)

		if strings.TrimSpace(wantMsg) == "" {
			t.Fatalf("empty timeout message for locale %q", effectiveLang)
		}
		if !strings.Contains(wantMsg, wantSeconds) {
			t.Fatalf("message %q missing formatted seconds %q", wantMsg, wantSeconds)
		}
		if strings.Contains(wantMsg, "{seconds}") || strings.Contains(wantMsg, oldMisleading) ||
			strings.Contains(wantMsg, "新标签") || strings.Contains(wantMsg, "new tab") || strings.Contains(wantMsg, "新しいタブ") {
			t.Fatalf("message %q has unresolved placeholder or inaccurate wording", wantMsg)
		}
		if effectiveLang == i18n.En || effectiveLang == i18n.Ja {
			zhMsg := i18n.T(i18n.ZhHans, "node-codex-start.thread_claim_timeout", i18n.Args{"seconds": maxWait.Seconds()})
			if wantMsg == zhMsg {
				t.Fatalf("locale %q produced default zh-Hans text %q", effectiveLang, wantMsg)
			}
		}

		if paneIsCodex {
			if stallCalls != 1 || !errors.Is(err, sentinelStall) || stallMessage != wantMsg {
				t.Fatalf("paneIsCodex=true: stallCalls=%d err=%v stallMessage=%q, want wrapped %q", stallCalls, err, stallMessage, wantMsg)
			}
		} else {
			if stallCalls != 0 || errors.Is(err, sentinelStall) || err.Error() != wantMsg {
				t.Fatalf("paneIsCodex=false: stallCalls=%d err=%v, want plain %q", stallCalls, err, wantMsg)
			}
		}
	})
}
