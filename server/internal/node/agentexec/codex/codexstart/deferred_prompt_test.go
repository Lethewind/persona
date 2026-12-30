package codexstart_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/screen"
)

func oversizedSyntheticPrompt() string {
	// > 34,318 UTF-16 units with CJK, non-BMP emoji surrogate pairs, quotes, backslashes, tabs, and newlines.
	line := "Review finding 中文 🧪: \"quoted\" 'single' \\path\\to\\file\t$(noop) & | %PATH%\n"
	return strings.Repeat(line, 500) + "Final verification line."
}

func TestDeliverDeferredStartOversizedPromptTwoStableLooksAndRollout(t *testing.T) {
	synctest.Test(t, testDeliverDeferredStartOversizedPrompt)
}

func testDeliverDeferredStartOversizedPrompt(t *testing.T) {
	prompt := oversizedSyntheticPrompt()
	if !codexstart.ShouldDeferPrompt("windows", []string{"codex", "--sandbox", "read-only"}, prompt) {
		t.Fatal("expected oversized prompt to defer on Windows")
	}
	chip := fmt.Sprintf("[Pasted Content %d chars]", utf8.RuneCountInString(prompt))

	began := time.Now()
	term := &startTerminal{text: firstInputReady, codex: true}
	var pasted []string
	var sentKeys [][]string
	looks := 0

	inputPorts := codexstart.FirstInputPorts{
		CanTypeText:    func(string) bool { return true },
		Ready:          func(context.Context, string) error { return nil },
		ReadVisible:    func(context.Context, string) (string, error) { return firstInputReady, nil },
		SkipUpdateKeys: codexask.SkipUpdateKeys,
		SendText: func(_ context.Context, _ string, text string) error {
			pasted = append(pasted, text)
			return nil
		},
		SendKeys: func(_ context.Context, _ string, keys ...string) error {
			sentKeys = append(sentKeys, slices.Clone(keys))
			if slices.Equal(keys, []string{"enter"}) {
				term.threads = []codexask.LazyThread{startedThread(`C:\work\proj`, "thread-46160", prompt, time.Now())}
			}
			return nil
		},
		Paste:         func(s string) string { return "\x1b[200~" + s + "\x1b[201~" },
		InertControls: testInertControls,
		Screen: func(context.Context, string) (screen.CodexScreen, error) {
			looks++
			switch looks {
			case 1, 2:
				// ConPTY still streaming keys: empty composer.
				return screen.CodexScreen{View: screen.CodexComposer, Draft: ""}, nil
			case 3:
				// First look showing full chip + Windows status footer.
				return screen.CodexScreen{View: screen.CodexComposer, Draft: chip + "\ngpt-6 low · ~\\project"}, nil
			case 4:
				// Transient redraw blink resets consecutive counter.
				return screen.CodexScreen{View: screen.CodexComposer, Draft: "[Pasted Content 12000 chars]"}, nil
			default:
				// Two consecutive stable looks (looks 5 & 6) unlock Enter.
				return screen.CodexScreen{View: screen.CodexComposer, Draft: chip + "\ngpt-6 low · ~\\project"}, nil
			}
		},
		Uncertain:         markUncertain,
		NotDelivered:      func(err error) bool { return errors.Is(err, host.ErrNotDelivered) },
		PromptUnconfirmed: func(view string) error { return fmt.Errorf("unconfirmed: %s", view) },
		DialogPause:       10 * time.Millisecond,
		Step:              10 * time.Millisecond,
	}

	wait := codexstart.NewWait(term, 10*time.Millisecond, 180*time.Second, 10*time.Millisecond)
	id, sent, err := codexstart.DeliverDeferredStart(t.Context(), "w1:p2", `C:\work\proj`, prompt, began, began, inputPorts, wait)
	if err != nil {
		t.Fatalf("DeliverDeferredStart failed: %v", err)
	}
	if !sent || id != "thread-46160" || !slices.Equal(term.claimed, []string{"thread-46160"}) {
		t.Fatalf("got (id=%q, sent=%v, claimed=%q)", id, sent, term.claimed)
	}
	if len(pasted) != 1 || pasted[0] != "\x1b[200~"+prompt+"\x1b[201~" {
		t.Fatalf("expected 1 complete bracketed paste, got %d pastes", len(pasted))
	}
	if len(sentKeys) != 1 || !slices.Equal(sentKeys[0], []string{"enter"}) {
		t.Fatalf("expected single Enter after 2 consecutive stable looks, got %v", sentKeys)
	}
	if looks != 6 {
		t.Fatalf("Enter sent after %d looks, want 6 (after blink reset + 2 consecutive stable looks)", looks)
	}
}

func TestDeliverDeferredPromptHerdrCoreUsesWholePrompt(t *testing.T) {
	prompt := oversizedSyntheticPrompt()
	var prompted []string
	var sendTextCalled bool

	sent, err := codexstart.DeliverDeferredPrompt(context.Background(), "herdr-core:hc-1", prompt, codexstart.FirstInputPorts{
		CanTypeText:   func(string) bool { return false },
		Ready:         func(context.Context, string) error { return nil },
		InertControls: testInertControls,
		SendText: func(context.Context, string, string) error {
			sendTextCalled = true
			return host.ErrUnsupported
		},
		Prompt: func(_ context.Context, _ string, text string) error {
			prompted = append(prompted, text)
			return nil
		},
		Uncertain:    markUncertain,
		NotDelivered: func(err error) bool { return errors.Is(err, host.ErrNotDelivered) },
	})
	if err != nil || !sent || sendTextCalled {
		t.Fatalf("HerdrCore happy path: sent=%v err=%v sendTextCalled=%v", sent, err, sendTextCalled)
	}
	if len(prompted) != 1 || prompted[0] != prompt {
		t.Fatalf("HerdrCore Prompt received %d calls", len(prompted))
	}

	// Confirmed NotDelivered leaves sent=false and never marks uncertain.
	notDelivErr := host.Mark(errors.New("pane finished"), host.ErrNotDelivered)
	sent, err = codexstart.DeliverDeferredPrompt(context.Background(), "herdr-core:hc-1", prompt, codexstart.FirstInputPorts{
		CanTypeText:  func(string) bool { return false },
		Ready:        func(context.Context, string) error { return nil },
		Prompt:       func(context.Context, string, string) error { return notDelivErr },
		Uncertain:    markUncertain,
		NotDelivered: func(err error) bool { return errors.Is(err, host.ErrNotDelivered) },
	})
	if sent || !errors.Is(err, host.ErrNotDelivered) || isUncertain(err) {
		t.Fatalf("HerdrCore NotDelivered: sent=%v err=%v", sent, err)
	}

	// Ambiguous write failure marks sent=true + Uncertain and never retries.
	promptCalls := 0
	sent, err = codexstart.DeliverDeferredPrompt(context.Background(), "herdr-core:hc-1", prompt, codexstart.FirstInputPorts{
		CanTypeText: func(string) bool { return false },
		Ready:       func(context.Context, string) error { return nil },
		Prompt: func(context.Context, string, string) error {
			promptCalls++
			return errors.New("socket closed after write")
		},
		Uncertain:    markUncertain,
		NotDelivered: func(err error) bool { return errors.Is(err, host.ErrNotDelivered) },
	})
	if !sent || !isUncertain(err) || promptCalls != 1 {
		t.Fatalf("HerdrCore ambiguous: sent=%v err=%v calls=%d", sent, err, promptCalls)
	}
}

func TestDeliverDeferredPromptTimeoutSkipsEnterAndMarksUncertain(t *testing.T) {
	now := time.Unix(1700000000, 0)
	enterCalled := false
	sent, err := codexstart.DeliverDeferredPrompt(context.Background(), "w1:p2", oversizedSyntheticPrompt(), codexstart.FirstInputPorts{
		Ready:    func(context.Context, string) error { return nil },
		SendText: func(context.Context, string, string) error { return nil },
		SendKeys: func(_ context.Context, _ string, keys ...string) error { enterCalled = true; return nil },
		Screen: func(context.Context, string) (screen.CodexScreen, error) {
			return screen.CodexScreen{View: screen.CodexComposer, Draft: ""}, nil
		},
		Uncertain:      markUncertain,
		ConfirmTimeout: 50 * time.Millisecond,
		Step:           20 * time.Millisecond,
		Now:            func() time.Time { return now },
		Wait: func(_ context.Context, d time.Duration) bool {
			now = now.Add(d)
			return true
		},
		PromptUnconfirmed: func(view string) error { return fmt.Errorf("unconfirmed:%s", view) },
	})
	if !sent || enterCalled || !isUncertain(err) || !strings.Contains(err.Error(), "unconfirmed:") {
		t.Fatalf("timeout: sent=%v enter=%v err=%v", sent, enterCalled, err)
	}
}

func TestDeliverDeferredPromptLateUpdateSkipAndForeignDraftProtection(t *testing.T) {
	// Late update offer consumes paste -> Escape once, replay once, then 2 stable looks -> Enter once.
	prompt := "long prompt\nwith control \x1b and 中文 🧪"
	scrubbed := testInertControls(prompt)
	chip := fmt.Sprintf("[Pasted Content %d chars]", utf8.RuneCountInString(scrubbed))
	now := time.Unix(1700000000, 0)
	var keysSent [][]string
	pastes := 0
	looks := 0
	sent, err := codexstart.DeliverDeferredPrompt(context.Background(), "w1:p2", prompt, codexstart.FirstInputPorts{
		Ready:          func(context.Context, string) error { return nil },
		ReadVisible:    func(context.Context, string) (string, error) { return firstInputUpdate0169, nil },
		SkipUpdateKeys: codexask.SkipUpdateKeys,
		InertControls:  testInertControls,
		Paste:          func(s string) string { return "\x1b[200~" + s + "\x1b[201~" },
		SendText: func(_ context.Context, _ string, text string) error {
			pastes++
			if text != "\x1b[200~"+scrubbed+"\x1b[201~" {
				t.Errorf("paste #%d did not match scrubbed prompt", pastes)
			}
			return nil
		},
		SendKeys: func(_ context.Context, _ string, keys ...string) error {
			keysSent = append(keysSent, slices.Clone(keys))
			return nil
		},
		Screen: func(context.Context, string) (screen.CodexScreen, error) {
			looks++
			switch looks {
			case 1:
				return screen.CodexScreen{View: screen.CodexDialog}, nil
			case 2:
				return screen.CodexScreen{View: screen.CodexComposer, Draft: ""}, nil
			default:
				return screen.CodexScreen{View: screen.CodexComposer, Draft: chip}, nil
			}
		},
		Uncertain:      markUncertain,
		ConfirmTimeout: time.Second,
		DialogPause:    5 * time.Millisecond,
		Step:           5 * time.Millisecond,
		Now:            func() time.Time { return now },
		Wait: func(_ context.Context, d time.Duration) bool {
			now = now.Add(d)
			return true
		},
	})
	if err != nil || !sent || pastes != 2 {
		t.Fatalf("late update replay: sent=%v err=%v pastes=%d", sent, err, pastes)
	}
	if len(keysSent) != 2 || !slices.Equal(keysSent[0], []string{"escape"}) || !slices.Equal(keysSent[1], []string{"enter"}) {
		t.Fatalf("keysSent = %v, want [[escape] [enter]]", keysSent)
	}

	// Foreign draft before paste refuses with sent=false and types nothing.
	draftErr := errors.New("input_draft")
	pastes = 0
	sent, err = codexstart.DeliverDeferredPrompt(context.Background(), "w1:p2", prompt, codexstart.FirstInputPorts{
		Ready:          func(context.Context, string) error { return draftErr },
		ReadVisible:    func(context.Context, string) (string, error) { return "› user draft\n", nil },
		SkipUpdateKeys: codexask.SkipUpdateKeys,
		SendText:       func(context.Context, string, string) error { pastes++; return nil },
	})
	if sent || !errors.Is(err, draftErr) || pastes != 0 {
		t.Fatalf("foreign draft: sent=%v err=%v pastes=%d", sent, err, pastes)
	}
}

func TestDeliverDeferredResumeAdoptedUncertaintyAndHappyPath(t *testing.T) {
	prompt := oversizedSyntheticPrompt()
	chip := fmt.Sprintf("[Pasted Content %d chars]", utf8.RuneCountInString(prompt))
	now := time.Unix(1700000000, 0)
	unconfirmedTag := errors.New("unconfirmed-start")
	wrapUnconfirmed := func(e error) error { return fmt.Errorf("%w: %v", unconfirmedTag, e) }

	// Happy path: waitBox -> paste + 2 looks + Enter -> confirmSubmitted.
	confirmed := false
	err := codexstart.DeliverDeferredResume(
		context.Background(), "w1:p2", prompt, 60*time.Second,
		func(context.Context, string, time.Duration) error { return nil },
		codexstart.FirstInputPorts{
			Ready:    func(context.Context, string) error { return nil },
			SendText: func(context.Context, string, string) error { return nil },
			SendKeys: func(context.Context, string, ...string) error { return nil },
			Screen: func(context.Context, string) (screen.CodexScreen, error) {
				return screen.CodexScreen{View: screen.CodexComposer, Draft: chip}, nil
			},
			Step: 5 * time.Millisecond,
			Now:  func() time.Time { return now },
			Wait: func(_ context.Context, d time.Duration) bool { now = now.Add(d); return true },
		},
		func(context.Context, string) error { confirmed = true; return nil },
		true, wrapUnconfirmed,
	)
	if err != nil || !confirmed {
		t.Fatalf("resume happy path: err=%v confirmed=%v", err, confirmed)
	}

	// Adopted pane: waitBox failure happens before any send, so NOT wrapped as unconfirmed.
	boxErr := errors.New("no box")
	err = codexstart.DeliverDeferredResume(
		context.Background(), "w1:p2", prompt, time.Second,
		func(context.Context, string, time.Duration) error { return boxErr },
		codexstart.FirstInputPorts{}, func(context.Context, string) error { return nil },
		true, wrapUnconfirmed,
	)
	if !errors.Is(err, boxErr) || errors.Is(err, unconfirmedTag) {
		t.Fatalf("adopted waitBox failure = %v, want raw boxErr", err)
	}

	// Adopted pane: confirmSubmitted failure happens AFTER Enter, so wrapped as unconfirmed.
	subErr := errors.New("submit unconfirmed")
	err = codexstart.DeliverDeferredResume(
		context.Background(), "w1:p2", prompt, time.Second,
		func(context.Context, string, time.Duration) error { return nil },
		codexstart.FirstInputPorts{
			CanTypeText: func(string) bool { return false },
			Ready:       func(context.Context, string) error { return nil },
			Prompt:      func(context.Context, string, string) error { return nil },
		},
		func(context.Context, string) error { return subErr },
		true, wrapUnconfirmed,
	)
	if !errors.Is(err, unconfirmedTag) {
		t.Fatalf("adopted confirmSubmitted failure = %v, want unconfirmedTag", err)
	}
}

func TestDeferredStartFileClaimsAndRemovesCleanlyWithoutPromptInArgv(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	startPath := filepath.Join(dir, "start.json")
	prompt := oversizedSyntheticPrompt()
	_, filePrompt, deferred := codexstart.PlanPromptDelivery("windows", []string{"codex", "--sandbox", "read-only"}, prompt, testInertControls)
	if !deferred || filePrompt != "" {
		t.Fatalf("expected deferred empty filePrompt, got deferred=%v len=%d", deferred, len(filePrompt))
	}
	raw := fmt.Sprintf(`{"argv":["%s","--sandbox","read-only"],"prompt":%q,"dir":%q}`, filepath.ToSlash(filepath.Join(dir, "fake-codex")), filePrompt, dir)
	if err := os.WriteFile(filepath.Join(dir, "fake-codex"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(startPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := codexstart.ClaimStartFile(startPath, codexstart.NewClaimPorts(nil, codextakeover.ClaimBusy, 0))
	if err != nil {
		t.Fatalf("ClaimStartFile: %v", err)
	}
	// Both start.json and start.json.taken must be gone immediately after claim.
	for _, leftover := range []string{startPath, startPath + ".taken"} {
		if _, err := os.Stat(leftover); !os.IsNotExist(err) {
			t.Fatalf("leftover temp file %s still exists (err=%v)", leftover, err)
		}
	}
	f, err := codexstart.DecodeStartFile(b)
	if err != nil {
		t.Fatalf("DecodeStartFile: %v", err)
	}
	l, err := launchFile(f, "")
	if err != nil {
		t.Fatalf("launching with a deferred prompt failed: %v", err)
	}
	_, gotArgv, _, err := l.Command(codexstart.LoginShell{}, &fakeBoundary{}, codexstart.CheckWindowsCommandLine, nil)
	if err != nil {
		t.Fatalf("launching with a deferred prompt failed: %v", err)
	}
	if slices.Contains(gotArgv, "--") || slices.Contains(gotArgv, prompt) {
		t.Fatalf("oversized prompt leaked into argv: %v", gotArgv)
	}
	if err := codexstart.CheckWindowsCommandLine(gotArgv); err != nil {
		t.Fatalf("deferred launcher argv exceeded Windows limit: %v", err)
	}
}
