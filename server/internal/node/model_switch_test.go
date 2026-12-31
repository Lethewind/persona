//go:build !node_shard || node_runtime

package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestModelCommand (the pure /model line builder) moved to
// node/agentexec/modelswitch/model_command_rules_test.go (W10-1b3).

// TestModelOutcome and TestModelPicker (pure screen parsing) moved to
// node/agentexec/modelswitch/model_screen_rules_test.go (W10-1b3).

func TestShownModelHoldsThePickUntilTheTranscriptMovesOn(t *testing.T) {
	n := &Node{}
	if got := n.shownModel("a", "claude-sonnet-4"); got != "claude-sonnet-4" {
		t.Errorf("no pick: %q", got)
	}
	n.noteModel("a", "opus", "claude-sonnet-4")
	if got := n.shownModel("a", "claude-sonnet-4"); got != "opus" {
		t.Errorf("pick stands: %q", got)
	}
	// A reply wrote the model it really ran: the transcript wins.
	if got := n.shownModel("a", "claude-opus-4-1"); got != "claude-opus-4-1" {
		t.Errorf("transcript moved on: %q", got)
	}
	n.mu.Lock()
	aged := n.settings.ModelPick("a")
	aged.At = time.Now().Add(-2 * modelswitch.PendingModelTTL)
	n.settings.SetModelPick("a", aged)
	n.mu.Unlock()
	if got := n.shownModel("a", "claude-sonnet-4"); got != "claude-sonnet-4" {
		t.Errorf("expired pick: %q", got)
	}
	// Efforts and modes set later keep the model note.
	n.noteModel("b", "opus", "x")
	n.noteModes("b", "plan", "high")
	if got := n.shownModel("b", "x"); got != "opus" {
		t.Errorf("modes dropped the model: %q", got)
	}
}

// The switch types /model <id> after the same checks as a message, reads the screen again, and reports the pick.
func TestHerdrSetModelTypesTheCommandAndChecksTheScreen(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	empty, emptyANSI := screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi")
	f.setScreens("w1:p1", empty, emptyANSI)
	f.after(func(c herdrCall) {
		if c.Method == "agent.prompt" {
			f.setScreens("w1:p1", empty+"\n❯ /model opus\n  ⎿  Set model to Opus 4.1 (claude-opus-4-1)\n", emptyANSI)
		}
	})
	if err := setModel(t, n, sidA, "opus"); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, squeeze(f.trace()), []string{
		readANSI("w1:p1"), // the same box check as a message
		call("agent.prompt", map[string]any{"target": "w1:p1", "text": "/model opus"}),
		readVisible("w1:p1"),
	})
	if s := byID(listSessions(t, n))[sidA]; s.Model != "" && s.Model != "opus" {
		t.Errorf("model shown: %q", s.Model)
	}
}

// A typed /model on a managed provider behind a gateway gets what a start's --model gets (#10365): a tier alias is the
// provider's model for that tier, and one it names none for is left out, `/model default` (its default) typed instead
// of an alias Claude Code would send to the gateway as a model's name.
func TestHerdrSetModelMapsATierAliasOnAGatewayProvider(t *testing.T) {
	for _, tc := range []struct {
		name  string
		l     proto.ManagedLauncher
		model string
		typed string
	}{
		{"mapped", proto.ManagedLauncher{Name: "gw", Kind: "api", BaseURL: "https://gw.example.com", Model: "m1", OpusModel: "route/claude-opus-4-6"}, "opus[1m]", "route/claude-opus-4-6[1m]"},
		{"left out", proto.ManagedLauncher{Name: "gw", Kind: "api", BaseURL: "https://gw.example.com"}, "opus", "default"},
		{"a model ID", proto.ManagedLauncher{Name: "gw", Kind: "api", BaseURL: "https://gw.example.com"}, "vendor/model-x", "vendor/model-x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, _ := herdrNode(t)
			n.setManaged([]proto.ManagedLauncher{tc.l})
			seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
			recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "gw", Cwd: "/tmp/m"})
			empty, emptyANSI := screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi")
			f.setScreens("w1:p1", empty, emptyANSI)
			f.after(func(c herdrCall) {
				if c.Method == "agent.prompt" {
					f.setScreens("w1:p1", empty+"\n❯ /model "+tc.typed+"\n  ⎿  Set model to "+tc.typed+"\n", emptyANSI)
				}
			})
			if err := setModel(t, n, sidA, tc.model); err != nil {
				t.Fatal(err)
			}
			assertTrace(t, squeeze(f.trace()), []string{
				readANSI("w1:p1"),
				call("agent.prompt", map[string]any{"target": "w1:p1", "text": "/model " + tc.typed}),
				readVisible("w1:p1"),
			})
		})
	}
}

func TestHerdrSetModelWaitsForConfirmationAfterTheLatestCommand(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	empty, emptyANSI := screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi")
	previous := "❯ /model sonnet\n  ⎿  Set model to Sonnet 4\n"
	pending := empty + previous + "❯ /model opus\n"
	f.setScreens("w1:p1", empty+previous, emptyANSI)
	reads := 0
	f.after(func(c herdrCall) {
		if c.Method == "agent.prompt" {
			f.setScreens("w1:p1", pending, emptyANSI)
		}
		if c.Method == "pane.read" && c.Params["format"] != "ansi" {
			reads++
			if reads == 1 {
				f.setScreens("w1:p1", pending+"  ⎿  Set model to Opus 4.1 (claude-opus-4-1)\n", emptyANSI)
			}
		}
	})
	if err := setModel(t, n, sidA, "opus"); err != nil {
		t.Fatalf("an older confirmation cut the read short: %v", err)
	}
	if reads != 2 {
		t.Fatalf("visible reads = %d, want the pending read and the confirmed read", reads)
	}
}

// modelSwitchFixture is a Claude session in a pane whose screen shows the typed command and never the confirmation,
// with a transcript that showed claude-sonnet-4 last; record(model) appends Claude Code's record of a /model switch.
func modelSwitchFixture(t *testing.T, after string) (n *Node, record func(model string)) {
	t.Helper()
	old := modelLook
	modelLook = time.Millisecond
	t.Cleanup(func() { modelLook = old })
	n, f, home := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	path := writeTranscript(t, home, "/tmp/m", sidA, time.Now().Add(-time.Minute),
		`{"type":"assistant","uuid":"a1","message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"hi"}]}}`)
	empty, emptyANSI := screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi")
	f.setScreens("w1:p1", empty, emptyANSI)
	record = func(model string) {
		t.Helper()
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		lines := `{"type":"user","uuid":"u1","message":{"role":"user","content":"<command-name>/model</command-name>\n<command-message>model</command-message>\n<command-args>` + model + `</command-args>"}}` + "\n" +
			`{"type":"user","uuid":"u2","message":{"role":"user","content":"<local-command-stdout>Set model to ` + "`A model`" + ` and saved as your default for new sessions</local-command-stdout>"}}` + "\n"
		if _, err := file.WriteString(lines); err != nil {
			t.Fatal(err)
		}
	}
	f.after(func(c herdrCall) {
		if c.Method == "agent.prompt" {
			f.setScreens("w1:p1", empty+"\n❯ /model opus\n"+after, emptyANSI)
			if after == "recorded at once" {
				record("opus")
			}
		}
	})
	return n, record
}

func shownModelOf(t *testing.T, n *Node) string {
	t.Helper()
	return byID(listSessions(t, n))[sidA].Model
}

// Claude Code's own record of the switch confirms it while the screen does not show it (#10810).
func TestHerdrSetModelConfirmsFromTheTranscript(t *testing.T) {
	n, _ := modelSwitchFixture(t, "recorded at once")
	if err := setModel(t, n, sidA, "opus"); err != nil {
		t.Fatal(err)
	}
	if got := shownModelOf(t, n); got != "opus" {
		t.Errorf("model shown: %q", got)
	}
}

// Claude Code can take longer than the wait to run a typed command (twelve seconds were seen, #10810): the switch is
// reported as unconfirmed, as before, and the pick shows once Claude Code recorded it; another switch's record, one
// from before the typing, and one that comes too late do not count.
func TestHerdrSetModelTakesALateSwitchFromTheTranscript(t *testing.T) {
	n, record := modelSwitchFixture(t, "")
	record("opus") // an older switch to the same model: before the typing
	if err := setModel(t, n, sidA, "opus"); err == nil || !strings.Contains(err.Error(), "可能没切到") {
		t.Fatalf("unconfirmed in time: %v", err)
	}
	if got := shownModelOf(t, n); got != "claude-sonnet-4" {
		t.Fatalf("shown before Claude Code ran it: %q", got)
	}
	record("sonnet") // another switch's record
	if got := shownModelOf(t, n); got != "claude-sonnet-4" {
		t.Fatalf("another switch's record was taken: %q", got)
	}
	record("opus") // Claude Code got to the command
	if got := shownModelOf(t, n); got != "opus" {
		t.Fatalf("shown once recorded: %q", got)
	}
	if got := n.ranExecution(sidA, recordtest.View(t, sidA, recordtest.Row{}).LaunchRestore()).Model; got != "opus" {
		t.Fatalf("the pick a later start goes on with: %q", got)
	}
	n.mu.Lock()
	awaited := n.settings.AwaitedModel(sidA)
	n.mu.Unlock()
	if awaited != nil {
		t.Fatal("still awaited after it was taken")
	}

	t.Run("too late", func(t *testing.T) {
		n, record := modelSwitchFixture(t, "")
		if err := setModel(t, n, sidA, "opus"); err == nil {
			t.Fatal("confirmed with nothing to go by")
		}
		n.mu.Lock()
		late := n.settings.AwaitedModel(sidA)
		late.At = time.Now().Add(-2 * modelswitch.AwaitedModelTTL)
		n.settings.SetAwaitedModel(sidA, late)
		n.mu.Unlock()
		record("opus")
		if got := shownModelOf(t, n); got != "claude-sonnet-4" {
			t.Fatalf("a record after the wait was taken: %q", got)
		}
	})
	t.Run("too much written since", func(t *testing.T) {
		n, record := modelSwitchFixture(t, "")
		if err := setModel(t, n, sidA, "opus"); err == nil {
			t.Fatal("confirmed with nothing to go by")
		}
		n.mu.Lock()
		path := n.settings.AwaitedModel(sidA).Path
		n.mu.Unlock()
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString(`{"type":"summary","summary":"` + strings.Repeat("x", modelswitch.ModelRecordMost) + `"}` + "\n"); err != nil {
			t.Fatal(err)
		}
		file.Close()
		record("opus")
		if got := shownModelOf(t, n); got == "opus" {
			t.Fatalf("a record past the bound was taken: %q", got)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.settings.AwaitedModel(sidA) != nil {
			t.Fatal("still awaited past the bound")
		}
	})
	t.Run("another launcher since", func(t *testing.T) {
		n, record := modelSwitchFixture(t, "")
		if err := setModel(t, n, sidA, "opus"); err == nil {
			t.Fatal("confirmed with nothing to go by")
		}
		switchConnection{n}.NoteSwitchedModel(sidA, proto.PendingSwitch{}) // the session moved to another launcher's process
		record("opus")
		if got := shownModelOf(t, n); got == "opus" {
			t.Fatalf("the old process's switch shows on the new launcher: %q", got)
		}
	})
	t.Run("refused", func(t *testing.T) {
		n, _ := modelSwitchFixture(t, "  ⎿  Unknown model: opus\n")
		if err := setModel(t, n, sidA, "opus"); err == nil || !strings.Contains(err.Error(), "没接受") {
			t.Fatalf("refused: %v", err)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.settings.AwaitedModel(sidA) != nil {
			t.Fatal("a refused switch is awaited")
		}
	})
}

func TestHerdrSetModelRefusals(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f,
		claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""),
		claudeAgent(sidB, proto.StatusWorking, "w1:p2", "w1:t2", "w1", "/tmp/m", ""),
		claudeAgent(sidC, proto.StatusIdle, "w1:p3", "w1:t3", "w1", "/tmp/m", ""))

	// A draft typed at the computer: input_draft, nothing typed.
	f.setScreens("w1:p1", screenFixture(t, "claude-2.1.312-typed-162.txt"), screenFixture(t, "claude-2.1.312-typed-162.ansi"))
	err := setModel(t, n, sidA, "opus")
	if code, _ := refusalOf(t, err); code != "input_draft" {
		t.Fatalf("over a draft: %v", err)
	}
	assertTrace(t, f.trace(), []string{readANSI("w1:p1")})

	// A dialog with the keyboard: dialog_open, nothing typed.
	f.reset()
	f.setScreens("w1:p3", screenFixture(t, "claude-2.1.312-trust-162.txt"), screenFixture(t, "claude-2.1.312-trust-162.ansi"))
	err = setModel(t, n, sidC, "opus")
	if code, _ := refusalOf(t, err); code != "dialog_open" {
		t.Fatalf("over a dialog: %v", err)
	}
	for _, c := range f.trace() {
		if strings.Contains(c, "agent.prompt") || strings.Contains(c, "send_text") || strings.Contains(c, "send_keys") {
			t.Fatalf("typed into a dialog: %s", c)
		}
	}

	// Working: not switched, no herdr call at all.
	f.reset()
	if err := setModel(t, n, sidB, "opus"); err == nil || !strings.Contains(err.Error(), "正在工作") {
		t.Fatalf("while working: %v", err)
	}
	assertTrace(t, f.trace(), nil)

	// A model that is not one word never gets near the pane.
	f.reset()
	if err := setModel(t, n, sidA, "opus\n/clear"); err == nil {
		t.Fatal("accepted a multi-line model")
	}
	assertTrace(t, f.trace(), nil)
}

func TestSetModelHonorsContextCancel(t *testing.T) {
	t.Run("cancels during poll wait and keeps awaitModel", func(t *testing.T) {
		old := modelLook
		modelLook = 25 * time.Millisecond
		t.Cleanup(func() { modelLook = old })

		n, f, home := herdrNode(t)
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
		path := writeTranscript(t, home, "/tmp/m", sidA, time.Now().Add(-time.Minute),
			`{"type":"assistant","uuid":"a1","message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"hi"}]}}`)
		empty, emptyANSI := screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi")
		f.setScreens("w1:p1", empty, emptyANSI)

		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)

		errCh := make(chan error, 1)
		go func() {
			errCh <- n.setModel(ctx, sidA, "opus", nil)
		}()

		waitFor(t, "prompt typed before poll wait", func() bool {
			_, ok := n.execution().Input().Recent("w1:p1")
			return ok
		})
		readsBeforeCancel := len(f.trace("pane.read"))
		cancel()

		err := <-errCh
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if got := len(f.trace("pane.read")); got != readsBeforeCancel {
			t.Fatalf("expected no post-cancel pane.read calls, before=%d after=%d", readsBeforeCancel, got)
		}
		// Because /model was already typed, a late transcript record must still be picked up via awaitModel.
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = file.WriteString(`{"type":"user","uuid":"u1","message":{"role":"user","content":"<command-name>/model</command-name>\n<command-args>opus</command-args>"}}` + "\n" +
			`{"type":"user","uuid":"u2","message":{"role":"user","content":"<local-command-stdout>Set model to opus</local-command-stdout>"}}` + "\n")
		_ = file.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := shownModelOf(t, n); got != "opus" {
			t.Fatalf("shownModel after late transcript record = %q, want opus", got)
		}
	})

	t.Run("exits immediately when readPane fails under canceled context", func(t *testing.T) {
		old := modelLook
		modelLook = time.Millisecond
		t.Cleanup(func() { modelLook = old })

		n, f, home := herdrNode(t)
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
		writeTranscript(t, home, "/tmp/m", sidA, time.Now().Add(-time.Minute),
			`{"type":"assistant","uuid":"a1","message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"hi"}]}}`)
		empty, emptyANSI := screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi")
		f.setScreens("w1:p1", empty, emptyANSI)

		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)

		var prompted atomic.Bool
		var postPromptReads atomic.Int32
		f.after(func(c herdrCall) {
			if c.Method == "agent.prompt" {
				prompted.Store(true)
			}
		})
		f.handle("pane.read", func(p map[string]any) any {
			if !prompted.Load() {
				if str(p["format"]) == "ansi" {
					return map[string]any{"text": emptyANSI}
				}
				return map[string]any{"text": empty}
			}
			postPromptReads.Add(1)
			cancel()
			return herdrFail{Code: "read_failed", Message: "read interrupted"}
		})

		err := n.setModel(ctx, sidA, "opus", nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if got := postPromptReads.Load(); got != 1 {
			t.Fatalf("post-prompt pane.read calls = %d, want 1", got)
		}
	})
}

func TestCCPluginSetSettingsHonorsContextCancel(t *testing.T) {
	n, _, home := herdrNode(t)
	noPaneEnv(t)
	oldPick := ccPluginPickupWait
	ccPluginPickupWait = 200 * time.Millisecond
	t.Cleanup(func() { ccPluginPickupWait = oldPick })

	writeOutsideClaude(t, home, sidA, "claude-desktop", "idle", nil, nil)
	n.ccPlugins.Mu.Lock()
	if n.ccPlugins.Sessions == nil {
		n.ccPlugins.Sessions = map[string]*ccPluginSession{}
	}
	n.ccPlugins.Sessions[sidA] = &ccPluginSession{
		Pid:  os.Getpid(),
		Caps: ccPluginCaps{Settings: true},
		Seen: time.Now(),
		Acks: map[string]chan ccPluginAck{},
	}
	n.ccPlugins.Mu.Unlock()

	t.Run("already canceled context does not queue settings", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		handled, err := n.ccPluginSetSettings(ctx, sidA, "opus", "high")
		if !handled || !errors.Is(err, context.Canceled) {
			t.Fatalf("ccPluginSetSettings = (%v, %v), want (true, context.Canceled)", handled, err)
		}
		n.ccPlugins.Mu.Lock()
		_, queued := n.ccPlugins.Queued[sidA]
		n.ccPlugins.Mu.Unlock()
		if queued {
			t.Fatal("canceled ccPluginSetSettings queued settings for later delivery")
		}
	})

	t.Run("canceled during handOver wait does not queue settings", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)

		type result struct {
			handled bool
			err     error
		}
		resCh := make(chan result, 1)
		go func() {
			handled, err := n.ccPluginSetSettings(ctx, sidA, "opus", "high")
			resCh <- result{handled: handled, err: err}
		}()

		waitFor(t, "ccPluginSetSettings entered handOver", func() bool {
			n.ccPlugins.Mu.Lock()
			defer n.ccPlugins.Mu.Unlock()
			s := n.ccPlugins.Sessions[sidA]
			return s != nil && len(s.Acks) > 0
		})
		cancel()

		res := <-resCh
		if !res.handled || !errors.Is(res.err, context.Canceled) {
			t.Fatalf("ccPluginSetSettings = (%v, %v), want (true, context.Canceled)", res.handled, res.err)
		}
		n.ccPlugins.Mu.Lock()
		_, queued := n.ccPlugins.Queued[sidA]
		n.ccPlugins.Mu.Unlock()
		if queued {
			t.Fatal("canceled handOver queued settings for later delivery")
		}
	})
}

func TestSetModelAndModesRefusesPluginDuringSwitch(t *testing.T) {
	n, _, home := herdrNode(t)
	noPaneEnv(t)
	shortPluginWaits(t)

	writeOutsideClaude(t, home, sidA, "claude-desktop", "idle", nil, nil)
	n.ccPlugins.Mu.Lock()
	if n.ccPlugins.Sessions == nil {
		n.ccPlugins.Sessions = map[string]*ccPluginSession{}
	}
	n.ccPlugins.Sessions[sidA] = &ccPluginSession{
		Pid:  os.Getpid(),
		Caps: ccPluginCaps{Settings: true},
		Seen: time.Now(),
		Acks: map[string]chan ccPluginAck{},
	}
	n.ccPlugins.Mu.Unlock()

	done := n.books().Switches().Mark(sidA)
	defer done()

	_, _, _, err := n.setModelAndModes(context.Background(), sidA, "opus", "", "high", false, nil)
	if code, _ := refusalOf(t, err); code != proto.CodeSwitchUnderWay {
		t.Fatalf("setModelAndModes during switch err = %v (code %q), want %s", err, code, proto.CodeSwitchUnderWay)
	}
	n.ccPlugins.Mu.Lock()
	_, queued := n.ccPlugins.Queued[sidA]
	n.ccPlugins.Mu.Unlock()
	if queued {
		t.Fatal("plugin settings were queued while session was switching launchers")
	}
}

// The ultracode switch goes by the model picked in the app before the transcript says it: a refusal for one model does
// not stand once another was picked.
func TestHerdrUltracodeRejectionAndModelChange(t *testing.T) {
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "project"))
	path := writeTranscript(t, home, cwd, sidA, time.Now(), `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","version":"2.1.318","message":{"model":"sonnet","content":[{"type":"text","text":"Done"}]}}`)
	n.localTranscripts.Paths().SetNow(sidA, path)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusDone, "w1:p1", "w1:t1", "w1", cwd, ""))
	plain, ansi := screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi")
	f.setScreens("w1:p1", plain, ansi)
	f.after(func(c herdrCall) {
		if c.Method == "agent.prompt" {
			f.setScreens("w1:p1", plain+"\n❯ /effort ultracode on\n  ⎿ Ultracode isn't available on Sonnet. Switch to Opus to use it.\n", ansi)
		}
	})
	ask := func() error {
		_, err := request(t, n, "session.ultracode", map[string]any{"session_id": sidA, "ultracode": true})
		return err
	}
	if err := ask(); err == nil || !strings.Contains(err.Error(), "Sonnet") {
		t.Fatalf("refusal: %v", err)
	}
	before := len(f.trace("agent.prompt"))
	if err := ask(); err == nil {
		t.Fatal("retry on rejected model accepted")
	}
	if len(f.trace("agent.prompt")) != before {
		t.Fatal("repeated unsupported command")
	}
	n.noteModel(sidA, "opus", "sonnet")
	f.setScreens("w1:p1", plain, ansi)
	f.after(func(c herdrCall) {
		if c.Method == "agent.prompt" {
			f.setScreens("w1:p1", plain+"\n❯ /effort ultracode on\n  ⎿ Ultracode on (this session only): dynamic workflows on every task. Effort stays high.\n", ansi)
		}
	})
	if err := ask(); err != nil {
		t.Fatalf("model changed before transcript: %v", err)
	}
}
