package node

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/localext/program"
	"github.com/nwverse/persona/server/internal/proto"
)

// autoModeOffer is a guess at Claude Code 2.1.330's first-run offer to make auto mode the default, with choices as
// given (each a whole row, cursor included): no real screen of it was captured, so the tests try several wordings.
func autoModeOffer(choices ...string) string {
	return "──────────────────────────────────────────────────────────────\n" +
		" Make auto mode your default permission mode?\n\n" +
		" Auto mode lets Claude decide which actions are safe to run without asking.\n\n" +
		strings.Join(choices, "\n") + "\n\n" +
		" Enter to confirm · Esc to cancel\n"
}

// dialogName is d's name for a test's message, "none" for nil.
func dialogName(d *startDialog) string {
	if d == nil {
		return "none"
	}
	return d.Name
}

// The offer to make auto mode the default is declined by what its choices say, wherever the cursor and the declining
// choice are; with no such choice it is dismissed with Esc. It never changes the user's setting.
func TestAutoModeDefaultIsDeclined(t *testing.T) {
	for _, tc := range []struct {
		name   string
		screen string
		want   []string
	}{
		{"numbered, cursor on Yes", autoModeOffer(" ❯ 1. Yes, make auto mode my default", "   2. No, keep current mode"),
			[]string{"down", "enter"}},
		{"numbered, cursor on No", autoModeOffer("   1. Yes, make auto mode my default", " ❯ 2. No, keep current mode"),
			[]string{"enter"}},
		{"numbered, no cursor drawn", autoModeOffer("   1. Yes", "   2. No"), []string{"down", "enter"}},
		{"unnumbered Yes/No", autoModeOffer("  ❯ Yes", "    No"), []string{"down", "enter"}},
		{"three choices, Not now", autoModeOffer(" ❯ 1. Yes, use auto mode by default", "   2. Not now", "   3. Never ask again"),
			[]string{"down", "enter"}},
		{"keep first", autoModeOffer(" ❯ 1. Keep my current default", "   2. Switch to auto mode"), []string{"enter"}},
		{"declining choice last, cursor below it", autoModeOffer("   1. Yes", "   2. Maybe later", " ❯ 3. Learn more"),
			[]string{"up", "enter"}},
		{"no declining choice", autoModeOffer(" ❯ 1. Yes, make it my default", "   2. Learn more"), []string{"esc"}},
		{"unread choices", strings.ReplaceAll(autoModeOffer("  [Yes]   [No]"), "Enter to confirm · Esc to cancel", ""),
			[]string{"esc"}},
		{"wrapped in a frame, other case", "╭────────────────────────────╮\n│ Make Auto Mode your       │\n│ Default Permission Mode? │\n" +
			"│                           │\n│ ❯ 1. Yes                  │\n│   2. No                   │\n╰────────────────────────────╯\n" +
			" Enter to confirm · Esc to cancel\n", []string{"esc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, keys := matchStartDialog(claudeStartDialogs, tc.screen, startDialogPolicy{})
			if d == nil || d.Name != startDialogAutoMode || d.ChangesUserSettings || !slices.Equal(keys, tc.want) {
				t.Fatalf("got %s %v, want %v", dialogName(d), keys, tc.want)
			}
		})
	}
}

// Only the offer is answered: claude's input box with the words in a banner, other screens and other dialogs are not.
func TestAutoModeDefaultLeavesOtherScreens(t *testing.T) {
	banner := "auto mode can now be your default permission mode: see /config\n" + screenFixture(t, "claude-2.1.312-empty-162.txt")
	for name, s := range map[string]string{
		"banner over the input box": banner,
		"empty input box":           screenFixture(t, "claude-2.1.312-empty-162.txt"),
		"model picker":              screenFixture(t, "claude-2.1.312-model-picker-162.txt"),
		"auto mode on footer":       "> \n  ⏵⏵ auto mode on (shift+tab to cycle)",
	} {
		if keys := autoModeDefaultKeys(s); keys != nil {
			t.Errorf("%s: %v", name, keys)
		}
	}
}

// The table keeps the answers the matchers gave before it: trust first, then the first-run screens, the Bypass
// Permissions confirmation only for a start that asked for bypass.
func TestClaudeStartDialogsKeepTheirAnswers(t *testing.T) {
	trust := screenFixture(t, "claude-2.1.312-trust-162.txt")
	if d, keys := matchStartDialog(claudeStartDialogs, trust, startDialogPolicy{}); d == nil || !d.Started || !slices.Equal(keys, claude.TrustKeys(trust)) {
		t.Errorf("trust: %s %v", dialogName(d), keys)
	}
	notes := "Security notes:\n 1. Claude can make mistakes\n\nPress Enter to continue…"
	if d, keys := matchStartDialog(claudeStartDialogs, notes, startDialogPolicy{}); d == nil || d.Started || !slices.Equal(keys, []string{"enter"}) {
		t.Errorf("security notes: %s %v", dialogName(d), keys)
	}
	if d, _ := matchStartDialog(claudeStartDialogs, bypassConfirm(t), startDialogPolicy{}); d != nil {
		t.Errorf("bypass confirmation answered on a start that did not ask for bypass: %v", d.Name)
	}
	bypass := startDialogPolicy{AcceptBypass: true}
	if d, keys := matchStartDialog(claudeStartDialogs, bypassConfirm(t), bypass); d == nil || d.Name != startDialogBypass ||
		!slices.Equal(keys, []string{"down", "enter"}) {
		t.Errorf("bypass: %s %v", dialogName(d), keys)
	}
	if d, _ := matchStartDialog(claudeStartDialogs, screenFixture(t, "claude-2.1.312-empty-162.txt"), bypass); d != nil {
		t.Errorf("input box answered as %s", d.Name)
	}
}

// TestClaudeRepositoryTrustDialogWiring pins the root-package table wiring for the 2026-12 "Trust this
// repository?" prompt; the full key/cursor matrix and fail-closed frames live in agentexec/claude/trust_test.go.
func TestClaudeRepositoryTrustDialogWiring(t *testing.T) {
	policy := startDialogPolicy{}
	// Real capture shape: cursor opens on the first row "No, exit"; the grant is the second row.
	s := "Trust this repository?\n/home/alice/work/my-repo\nOpened from /home/alice/work/parent\n\n" +
		"Files here can run code without asking.\n\n❯ No, exit\n  Yes, I trust this repository\nenter to confirm · esc to cancel"
	d, keys := matchStartDialog(claudeStartDialogs, s, policy)
	if d == nil || d.Name != "claude_folder_trust" || !d.Started || !d.ChangesUserSettings ||
		!slices.Equal(keys, []string{"down", "enter"}) {
		t.Fatalf("match = %s keys %v, want claude_folder_trust [down enter]", dialogName(d), keys)
	}
	if !knownStartDialog(claudeStartDialogs, s, policy) || unknownStartDialog(s, policy) != nil {
		t.Fatal("repository trust prompt must be known and not reported unrecognized")
	}
	// Question only: no keys yet (fail closed) but still a known dialog, never an unrecognized one.
	forming := "Trust this repository?\n/home/alice/work/my-repo\n"
	if d, keys := matchStartDialog(claudeStartDialogs, forming, policy); d != nil || keys != nil ||
		!knownStartDialog(claudeStartDialogs, forming, policy) || unknownStartDialog(forming, policy) != nil {
		t.Fatal("forming repository prompt must wait for the next frame as a known dialog")
	}
}

// An unrecognized dialog is a list of choices with claude's input box not drawn that none of the table's rows is:
// never claude's input box, its loading screen, nor a known dialog (answerable yet or not).
func TestUnknownStartDialog(t *testing.T) {
	if d := unknownStartDialog(screenFixture(t, "claude-2.1.312-model-picker-162.txt"), startDialogPolicy{}); d == nil || len(d.Options) != 6 {
		t.Errorf("model picker: %+v", d)
	}
	for name, s := range map[string]string{
		"input box":          screenFixture(t, "claude-2.1.312-empty-162.txt"),
		"loading":            "Claude Code\n loading…",
		"trust":              screenFixture(t, "claude-2.1.312-trust-162.txt"),
		"bypass":             bypassConfirm(t),
		"auto mode":          autoModeOffer(" ❯ 1. Yes", "   2. No"),
		"theme, no cursor":   "Choose the text style that looks best with your terminal\n  Auto (match terminal)\n  Dark mode",
		"shell":              "~/proj % ",
		"agent list in chat": "⏺ I will:\n  1. read\n  2. fix\n\n> \n  ? for shortcuts",
	} {
		if d := unknownStartDialog(s, startDialogPolicy{}); d != nil {
			t.Errorf("%s: read as unrecognized: %+v", name, d)
		}
	}
}

// A start whose claude stops on a dialog the node does not know ends within seconds, not claudeReadyWait later: as
// agent_start_stalled, saying so, with the whole screen (every choice) in its text and data, and the tab kept.
func TestHerdrStartOnAnUnknownDialogReportsItsScreen(t *testing.T) {
	useSignedInClaudeProbe(t)
	n, f, home := herdrNode(t)
	withStartWaits(n, time.Minute, time.Minute)
	n.readyPoll = 20 * time.Millisecond
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	startHerdr(f, "w1:p2", proto.StatusIdle)
	f.reply("pane.list", map[string]any{"panes": []any{map[string]any{"pane_id": "w1:p2", "tab_id": "w1:t2"}}})
	f.setScreen("w1:p2", screenFixture(t, "claude-2.1.312-model-picker-162.txt"))
	began := time.Now()
	_, err := request(t, n, "session.start", map[string]any{"cwd": home, "workspace_id": "w1", "prompt": "hi"})
	if err == nil || !strings.Contains(err.Error(), "an unrecognized dialog blocks the start:") || rpcCode(err) != proto.CodeAgentStartStalled {
		t.Fatalf("start: %v", err)
	}
	if d := time.Since(began); d > 20*time.Second {
		t.Errorf("waited %s for an unknown dialog", d)
	}
	for _, want := range []string{"Select model", "1. Default (recommended)", "6. Fable 5.1 (disabled)", "Enter to set as default"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if data := refusalData(t, err); !strings.Contains(data, "Select model") || !strings.Contains(data, "Esc to cancel") ||
		!strings.Contains(data, `"pane":"w1:p2"`) || !strings.Contains(data, `"kept_until":`) {
		t.Errorf("data %s", data)
	}
	if got := f.trace("pane.send_keys"); len(got) != 0 {
		t.Errorf("pressed keys on an unknown dialog: %v", got)
	}
	if got := f.trace("tab.close"); len(got) != 0 {
		t.Errorf("closed the tab: %v", got)
	}
}

// A start that meets the offer to make auto mode the default declines it ("No", down and enter) and goes on: the
// first message goes in once claude's input box shows. Before, it waited out claudeReadyWait on the offer.
func TestHerdrStartDeclinesTheAutoModeOffer(t *testing.T) {
	useSignedInClaudeProbe(t)
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	startHerdr(f, "w1:p2", proto.StatusIdle)
	f.screenSteps("w1:p2", isKeys(), autoModeOffer(" ❯ 1. Yes, make auto mode my default", "   2. No, keep current mode"),
		screenFixture(t, "claude-2.1.312-empty-162.txt"))
	promptLands(t, f, home, cwd)
	if _, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "workspace_id": "w1", "prompt": "fix the build"}); err != nil {
		t.Fatal(err)
	}
	n.firstWait.Wait()
	got := f.trace("pane.send_keys", "agent.prompt")
	if len(got) != 2 || got[0] != sendKeys("w1:p2", "down", "enter") ||
		got[1] != call("agent.prompt", map[string]any{"target": "w1:p2", "text": "fix the build"}) {
		t.Errorf("trace %v", got)
	}
}

func externalImportsOffer(choices ...string) string {
	return "──────────────────────────────────────────────────────────────\n" +
		" Allow external CLAUDE.md file imports?\n\n" +
		strings.Join(choices, "\n") + "\n\n Enter to confirm · Esc to cancel\n"
}

func TestExternalImportsStartDialog(t *testing.T) {
	for _, tc := range []struct {
		name, screen string
		want         []string
	}{
		{"numbered, cursor on Yes", externalImportsOffer(" ❯ 1. Yes, allow external imports", "   2. No, continue without external imports"),
			[]string{"down", "enter"}},
		{"numbered, cursor on No", externalImportsOffer("   1. Yes, allow external imports", " ❯ 2. No, continue without external imports"),
			[]string{"enter"}},
		{"numbered, no cursor drawn", externalImportsOffer("   1. Yes", "   2. No"), []string{"down", "enter"}},
		{"unnumbered, cursor on Yes", externalImportsOffer(" ❯ Yes", "   No"), []string{"down", "enter"}},
		{"unnumbered, cursor on No", externalImportsOffer("   Yes", " ❯ No"), []string{"enter"}},
		{"no declining option", externalImportsOffer(" ❯ 1. Yes, allow external imports", "   2. Learn more"), []string{"esc"}},
		{"no parsed options", externalImportsOffer(" [Yes] [No]"), []string{"esc"}},
		{"wrapped in a box", "╭─────────────────────╮\n│ Allow               │\n│ EXTERNAL CLAUDE.md  │\n│ file imports?      │\n" +
			"│ ❯ 1. Yes            │\n│   2. No             │\n╰─────────────────────╯", []string{"esc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scoped := startDialogPolicy{DeclineExternalImports: true}
			d, keys := matchStartDialog(claudeStartDialogs, tc.screen, scoped)
			if d == nil || d.Name != startDialogExternalImports || !d.Started ||
				d.ChangesUserSettings || !slices.Equal(keys, tc.want) {
				t.Fatalf("worktree dialog = %s, keys = %v, want %v", dialogName(d), keys, tc.want)
			}
			if d := unknownStartDialog(tc.screen, scoped); d != nil {
				t.Errorf("worktree dialog reported as unknown: %+v", d)
			}
			ordinary := startDialogPolicy{AcceptBypass: true}
			if d, keys := matchStartDialog(claudeStartDialogs, tc.screen, ordinary); d != nil || keys != nil {
				t.Errorf("ordinary dialog = %s, keys = %v", dialogName(d), keys)
			}
			if d := unknownStartDialog(tc.screen, ordinary); d == nil {
				t.Error("ordinary dialog was not reported as unknown")
			}
		})
	}
}

func TestExternalImportsBannerLeavesInputBoxAlone(t *testing.T) {
	s := "Allow external CLAUDE.md file imports?\n" + screenFixture(t, "claude-2.1.312-empty-162.txt")
	if d, keys := matchStartDialog(claudeStartDialogs, s, startDialogPolicy{DeclineExternalImports: true}); d != nil || len(keys) != 0 {
		t.Errorf("input box treated as %s with keys %v", dialogName(d), keys)
	}
}

func TestHerdrStartExternalImports(t *testing.T) {
	const pane = "w1:p2"
	for _, tc := range []struct {
		name     string
		worktree bool
	}{
		{"plugin worktree", true},
		{"ordinary workspace", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useSignedInClaudeProbe(t)
			n, f, home := herdrNode(t)
			withStartWaits(n, 5*time.Second, 5*time.Second)
			n.readyPoll = 20 * time.Millisecond
			cwd := mkdir(t, filepath.Join(home, "project"))
			offer := externalImportsOffer(" ❯ 1. Yes, allow external imports", "   2. No, continue without external imports")
			f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": pane}})
			f.reply("pane.list", map[string]any{"panes": []any{map[string]any{"pane_id": pane, "tab_id": "w1:t2"}}})
			if tc.worktree {
				cwd = mkdir(t, filepath.Join(n.dir, program.DirName, "plugin", "worktree"))
				startHerdr(f, pane, proto.StatusIdle)
				f.screenSteps(pane, isKeys("down", "enter"), offer, screenFixture(t, "claude-2.1.312-empty-162.txt"))
			} else {
				startHerdr(f, pane, proto.StatusBlocked)
				f.setScreen(pane, offer)
			}

			_, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "workspace_id": "w1"})
			keys := f.trace("pane.send_keys")
			if tc.worktree {
				if err != nil {
					t.Fatalf("worktree did not reach ready: %v", err)
				}
				if !slices.Equal(keys, []string{sendKeys(pane, "down", "enter")}) {
					t.Errorf("worktree keys = %v", keys)
				}
				return
			}
			if err == nil || rpcCode(err) != proto.CodeAgentStartStalled ||
				!strings.Contains(err.Error(), "an unrecognized dialog blocks the start:") ||
				!strings.Contains(err.Error(), "Allow external CLAUDE.md file imports?") {
				t.Fatalf("ordinary workspace start = %v", err)
			}
			if len(keys) != 0 || len(f.trace("tab.close")) != 0 {
				t.Errorf("ordinary workspace dialog was handled: keys %v, closes %v", keys, f.trace("tab.close"))
			}
		})
	}
}

func autoCompactNotice(options string) string {
	return "────────────────────────────────────────────────────────────────────────────────\n" +
		"  Autocompact now defaults to 400k tokens\n\n" +
		"  Auto will now compact near 400k tokens instead of 1M.\n" +
		"  You can change your model's compaction threshold at any time with\n" +
		"  /autocompact.\n\n" + options + "\n\n" +
		"  Enter to confirm · Esc to close\n"
}

const autoCompactNoticeOptions = "  ❯ Apply (all models)\n    Apply (Opus 5.5 only)\n    Keep 1M"

func TestAutoCompactOfferKeepsExistingSetting(t *testing.T) {
	for _, tc := range []struct {
		name, options string
		want          []string
	}{
		{"unnumbered", autoCompactNoticeOptions, []string{"down", "down", "enter"}},
		{"numbered", "  ❯ 1. Apply (all models)\n    2. Keep 1M", []string{"down", "enter"}},
		{"cursor on Keep", "    Apply (all models)\n  ❯ Keep 1M", []string{"enter"}},
		{"missing cursor", "    1. Apply (all models)\n    2. Keep 1M", []string{"esc"}},
		{"missing Keep", "  ❯ Apply (all models)\n    Apply (Opus 5.5 only)", []string{"esc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, got := matchStartDialog(claudeStartDialogs, autoCompactNotice(tc.options), startDialogPolicy{})
			if d == nil || d.Name != startDialogAutoCompact || d.ChangesUserSettings || !slices.Equal(got, tc.want) {
				t.Fatalf("dialog %s, keys %v, want %v", dialogName(d), got, tc.want)
			}
		})
	}
}

func TestAutoCompactOfferLeavesActiveInputAlone(t *testing.T) {
	screen := autoCompactNotice(autoCompactNoticeOptions) + screenFixture(t, "claude-2.1.312-empty-162.txt")
	if keys := autoCompactOfferKeys(screen); keys != nil {
		t.Fatalf("active input gets unexpected keys: %v", keys)
	}
}

func TestHerdrStartKeepsAutoCompactSetting(t *testing.T) {
	useSignedInClaudeProbe(t)
	const pane = "w1:p2"
	n, f, home := herdrNode(t)
	writeFile(t, filepath.Join(n.dir, "claude-settings.json"), "{}")
	cwd := mkdir(t, filepath.Join(home, "proj"))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": pane}})
	startHerdr(f, pane, proto.StatusIdle)
	f.screenSteps(pane, isKeys("down", "down", "enter"), autoCompactNotice(autoCompactNoticeOptions),
		screenFixture(t, "claude-2.1.312-empty-162.txt"))
	if _, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "workspace_id": "w1"}); err != nil {
		t.Fatal(err)
	}
	if got := f.trace("pane.send_keys"); !slices.Equal(got, []string{sendKeys(pane, "down", "down", "enter")}) {
		t.Fatalf("unexpected startup keys: %v", got)
	}
}

func TestHerdrStartStopsAnsweringPersistentAutoCompactOffer(t *testing.T) {
	useSignedInClaudeProbe(t)
	const pane = "w1:p2"
	n, f, home := herdrNode(t)
	writeFile(t, filepath.Join(n.dir, "claude-settings.json"), "{}")
	withStartWaits(n, 7*time.Second, 7*time.Second)
	n.readyPoll = 20 * time.Millisecond
	cwd := mkdir(t, filepath.Join(home, "proj"))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": pane}})
	f.reply("pane.list", map[string]any{"panes": []any{map[string]any{"pane_id": pane, "tab_id": "w1:t2"}}})
	startHerdr(f, pane, proto.StatusIdle)
	f.setScreen(pane, autoCompactNotice(autoCompactNoticeOptions))
	_, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "workspace_id": "w1"})
	want := sendKeys(pane, "down", "down", "enter")
	if got := f.trace("pane.send_keys"); !slices.Equal(got, []string{want, want, want}) {
		t.Errorf("startup keys = %v, want three attempts to keep the threshold", got)
	}
	if err == nil || rpcCode(err) != proto.CodeAgentStartStalled || !strings.Contains(err.Error(), "/autocompact") {
		t.Fatalf("start = %v, want a stalled /autocompact notice", err)
	}
	if data := refusalData(t, err); !strings.Contains(data, "Keep 1M") || !strings.Contains(data, `"kept_until":`) {
		t.Errorf("expected the kept pane and prompt screen: %s", data)
	}
	if got := f.trace("tab.close"); len(got) != 0 {
		t.Errorf("closed the tab: %v", got)
	}
}
