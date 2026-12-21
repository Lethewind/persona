//go:build !node_shard || node_agy

package node

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func withAgyCatalog(t *testing.T, models []proto.AgentModel) {
	t.Helper()
	agyModelCatalogCache.Lock()
	old := agyModelCatalogCache.byID
	agyModelCatalogCache.byID = map[string]agyCatalogEntry{}
	agyModelCatalogCache.Unlock()
	recordAgyModelCatalog(models)
	t.Cleanup(func() {
		agyModelCatalogCache.Lock()
		agyModelCatalogCache.byID = old
		agyModelCatalogCache.Unlock()
	})
}

func withFastModelLook(t *testing.T) {
	t.Helper()
	old := modelLook
	modelLook = 2 * time.Millisecond
	t.Cleanup(func() { modelLook = old })
}

const agySwitchIdleScreen = "" +
	" Antigravity CLI\n\n" +
	"────────────────────────────────────────────────────────────\n" +
	">\n" +
	"────────────────────────────────────────────────────────────\n" +
	"Gemini 4 Neon high │ Ctx 0.0% 0/1.05M\n"

func TestAgyPaneAdvertisesModelAndCatalogEfforts(t *testing.T) {
	catalog := []proto.AgentModel{
		{ID: "gemini-4-neon-low", Name: "Gemini 4 Neon (Low)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "low"},
		{ID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "high"},
		{ID: "plain-model", Name: "Plain Model"},
	}
	withAgyCatalog(t, catalog)

	n, f, home := herdrNode(t)
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
	n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, "gemini-4-neon-high", "high", agyStartMode(""))

	row := byID(listSessions(t, n))[agyTestRow]
	if row.Capabilities == nil || row.Capabilities.Model == nil || !*row.Capabilities.Model {
		t.Fatalf("expected Capabilities.Model=true on live agy pane, got %+v", row.Capabilities)
	}
	if row.Capabilities.Modes == nil || *row.Capabilities.Modes || row.Capabilities.PermissionModes != 0 {
		t.Fatalf("expected no permission controls on Allow all agy pane, got %+v", row.Capabilities)
	}
	for _, mode := range []string{proto.ModeDefault, proto.ModePlan} {
		n.noteModes(agyTestRow, mode, "")
		switched := byID(listSessions(t, n))[agyTestRow]
		if switched.PermissionMode != mode || switched.Capabilities == nil || switched.Capabilities.Modes == nil || !*switched.Capabilities.Modes ||
			switched.Capabilities.PermissionModes != proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan) {
			t.Fatalf("permission controls in %s: %+v", mode, switched)
		}
	}
	if !slices.Equal(row.Efforts, []string{"low", "medium", "high", "xhigh"}) {
		t.Fatalf("Efforts = %v, want [low medium high xhigh]", row.Efforts)
	}

	// Plain model without effort variants advertises Capabilities.Model=true but empty Efforts.
	n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, "plain-model", "", agyStartMode(""))
	row = byID(listSessions(t, n))[agyTestRow]
	if row.Capabilities == nil || row.Capabilities.Model == nil || !*row.Capabilities.Model {
		t.Fatalf("expected Capabilities.Model=true on plain-model agy pane, got %+v", row.Capabilities)
	}
	if len(row.Efforts) != 0 {
		t.Fatalf("plain model Efforts = %v, want empty", row.Efforts)
	}
}

func TestAgyPaneLiveModelAndEffortSwitch(t *testing.T) {
	withFastModelLook(t)
	catalog := []proto.AgentModel{
		{ID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "high"},
		{ID: "claude-opus-5-5-low", Name: "Claude Opus 5.5 (Low)", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "low"},
		{ID: "claude-opus-5-5-high", Name: "Claude Opus 5.5 (High)", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "high"},
		{ID: "plain-model", Name: "Plain Model"},
	}
	withAgyCatalog(t, catalog)

	n, f, home := herdrNode(t)
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
	n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, "gemini-4-neon-high", "high", agyStartMode(""))

	screenText := agySwitchIdleScreen
	f.setScreens(agyTestPane, screenText, screenText)
	var prompts []string
	f.after(func(c herdrCall) {
		if c.Method != "agent.prompt" {
			return
		}
		text, _ := c.Params["text"].(string)
		prompts = append(prompts, text)
		switch text {
		case "/model claude-opus-5-5-high":
			screenText = "> /model\n  ⎿  Model set to Claude Opus 5.5 (High)\n" + agySwitchIdleScreen
		case "/effort low":
			screenText = "> /model\n  ⎿  Model set to Claude Opus 5.5 (High)\n> /effort\n  ⎿  Effort set to low\n" + agySwitchIdleScreen
		case "/model plain-model":
			screenText = "> /model\n  ⎿  Model set to Claude Opus 5.5 (High)\n> /effort\n  ⎿  Effort set to low\n> /model\n  ⎿  Model set to Plain Model\n" + agySwitchIdleScreen
		}
		f.setScreens(agyTestPane, screenText, screenText)
	})

	// 1. Switch model + matching effort: only /model is sent; effort reconciles to high and efforts narrow to [low medium high].
	if _, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "model": "claude-opus-5-5-high", "effort": "high"}); err != nil {
		t.Fatalf("switch model: %v", err)
	}
	if !slices.Equal(prompts, []string{"/model claude-opus-5-5-high"}) {
		t.Fatalf("prompts after model switch = %v", prompts)
	}
	row := byID(listSessions(t, n))[agyTestRow]
	if row.Model != "claude-opus-5-5-high" || row.Effort != "high" || !slices.Equal(row.Efforts, []string{"low", "medium", "high"}) {
		t.Fatalf("row after model switch = model:%q effort:%q efforts:%v", row.Model, row.Effort, row.Efforts)
	}

	// 2. Unsupported effort for the active model is refused before typing anything.
	if _, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "effort": "xhigh"}); err == nil || !strings.Contains(err.Error(), "does not support effort") {
		t.Fatalf("unsupported effort err = %v", err)
	}
	if len(prompts) != 1 {
		t.Fatalf("unsupported effort typed into pane: %v", prompts)
	}

	// 3. Switch effort to low: /effort low is sent and model updates to sibling variant.
	if _, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "effort": "low"}); err != nil {
		t.Fatalf("switch effort: %v", err)
	}
	if !slices.Equal(prompts, []string{"/model claude-opus-5-5-high", "/effort low"}) {
		t.Fatalf("prompts after effort switch = %v", prompts)
	}
	row = byID(listSessions(t, n))[agyTestRow]
	if row.Model != "claude-opus-5-5-low" || row.Effort != "low" {
		t.Fatalf("row after effort switch = model:%q effort:%q", row.Model, row.Effort)
	}

	// 4. Switch to plain model with no efforts: clears effort and efforts list.
	if _, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "model": "plain-model"}); err != nil {
		t.Fatalf("switch to plain model: %v", err)
	}
	row = byID(listSessions(t, n))[agyTestRow]
	if row.Model != "plain-model" || row.Effort != "" || len(row.Efforts) != 0 {
		t.Fatalf("row after plain model switch = model:%q effort:%q efforts:%v", row.Model, row.Effort, row.Efforts)
	}
}

func TestAgyPaneSwitchGuardsAndRefusals(t *testing.T) {
	withFastModelLook(t)

	t.Run("busy agent refuses without typing", func(t *testing.T) {
		n, f, home := herdrNode(t)
		a := agyTestAgent(agyTestPane, home, "")
		a["agent_status"] = proto.StatusWorking
		seedAgents(t, n, f, a)
		f.setScreens(agyTestPane, agySwitchIdleScreen, agySwitchIdleScreen)
		_, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "model": "gemini-4-neon-medium"})
		if refusalCode(err) != notDelivered {
			t.Fatalf("busy err = %v, want %s", err, notDelivered)
		}
		if got := f.trace("agent.prompt"); len(got) != 0 {
			t.Fatalf("typed into busy pane: %v", got)
		}
	})

	t.Run("draft in input box refuses without typing", func(t *testing.T) {
		n, f, home := herdrNode(t)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
		draft := strings.Replace(agySwitchIdleScreen, "\n>\n", "\n> half typed prompt\n", 1)
		f.setScreens(agyTestPane, draft, draft)
		_, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "model": "gemini-4-neon-medium"})
		if refusalCode(err) != screen.InputDraft {
			t.Fatalf("draft err = %v, want %s", err, screen.InputDraft)
		}
		if got := f.trace("agent.prompt"); len(got) != 0 {
			t.Fatalf("typed over draft: %v", got)
		}
	})

	t.Run("idle pane in Plan or Auto mode allows model and effort switch", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			placeholder string
			req         map[string]any
			wantCmd     string
			replyLine   string
		}{
			{
				name:        "plan mode model switch",
				placeholder: "> Plan mode (shift+tab to cycle)",
				req:         map[string]any{"session_id": agyTestRow, "model": "gemini-4-neon-medium"},
				wantCmd:     "/model gemini-4-neon-medium",
				replyLine:   "> /model\n  ⎿  Model set to Gemini 4 Neon (Medium)\n",
			},
			{
				name:        "auto mode effort switch",
				placeholder: "> Auto mode (shift+tab to cycle)",
				req:         map[string]any{"session_id": agyTestRow, "effort": "low"},
				wantCmd:     "/effort low",
				replyLine:   "> /effort\n  ⎿  Effort set to low\n",
			},
			{
				name:        "accept-edits mode model switch",
				placeholder: "> Accept-edits mode (shift+tab to cycle)",
				req:         map[string]any{"session_id": agyTestRow, "model": "gemini-4-neon-medium"},
				wantCmd:     "/model gemini-4-neon-medium",
				replyLine:   "> /model\n  ⎿  Model set to Gemini 4 Neon (Medium)\n",
			},
			{
				name:        "best-of-n mode effort switch",
				placeholder: "> Best-of-N mode (shift+tab to cycle)",
				req:         map[string]any{"session_id": agyTestRow, "effort": "high"},
				wantCmd:     "/effort high",
				replyLine:   "> /effort\n  ⎿  Effort set to high\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				n, f, home := herdrNode(t)
				seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
				idleInMode := strings.Replace(agySwitchIdleScreen, "\n>\n", "\n"+tc.placeholder+"\n", 1)
				f.setScreens(agyTestPane, idleInMode, idleInMode)
				var prompts []string
				f.after(func(c herdrCall) {
					if c.Method != "agent.prompt" {
						return
					}
					text, _ := c.Params["text"].(string)
					prompts = append(prompts, text)
					updated := tc.replyLine + idleInMode
					f.setScreens(agyTestPane, updated, updated)
				})
				if _, err := request(t, n, "session.modes", tc.req); err != nil {
					t.Fatalf("session.modes on idle %s failed: %v", tc.name, err)
				}
				if !slices.Equal(prompts, []string{tc.wantCmd}) {
					t.Fatalf("prompts = %v, want [%s]", prompts, tc.wantCmd)
				}
			})
		}
	})

	t.Run("stale confirmation on screen does not confirm new switch", func(t *testing.T) {
		n, f, home := herdrNode(t)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
		stale := "> /model\n  ⎿  Model set to Old Model\n" + agySwitchIdleScreen
		f.setScreens(agyTestPane, stale, stale)
		_, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "model": "gemini-4-neon-medium"})
		if err == nil || !strings.Contains(err.Error(), "could not confirm") {
			t.Fatalf("stale screen err = %v, want unconfirmed", err)
		}
	})

	t.Run("tui rejection fails cleanly", func(t *testing.T) {
		n, f, home := herdrNode(t)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
		f.setScreens(agyTestPane, agySwitchIdleScreen, agySwitchIdleScreen)
		f.after(func(c herdrCall) {
			if c.Method == "agent.prompt" {
				s := "> /model\n  ⎿  Invalid model \"bad-model\"\n" + agySwitchIdleScreen
				f.setScreens(agyTestPane, s, s)
			}
		})
		_, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "model": "bad-model"})
		if err == nil || !strings.Contains(err.Error(), "rejected model") {
			t.Fatalf("rejection err = %v", err)
		}
	})

	t.Run("interactive picker is dismissed with escape", func(t *testing.T) {
		n, f, home := herdrNode(t)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
		f.setScreens(agyTestPane, agySwitchIdleScreen, agySwitchIdleScreen)
		f.after(func(c herdrCall) {
			if c.Method == "agent.prompt" {
				s := "Select model\n> Gemini 4 Neon (High)\n  ↑/↓ Navigate · enter Confirm\n"
				f.setScreens(agyTestPane, s, s)
			}
		})
		_, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "model": "gemini-4-neon-medium"})
		if err == nil || !strings.Contains(err.Error(), "interactive picker") {
			t.Fatalf("picker err = %v", err)
		}
		if keys := f.trace("pane.send_keys"); len(keys) == 0 || !strings.Contains(keys[0], "escape") {
			t.Fatalf("expected escape to dismiss picker, got %v", keys)
		}
	})
}

func TestRunAgySwitchCommandHonorsContextCancel(t *testing.T) {
	t.Run("cancels during poll wait", func(t *testing.T) {
		old := modelLook
		modelLook = 25 * time.Millisecond
		t.Cleanup(func() { modelLook = old })

		n, f, home := herdrNode(t)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
		f.setScreens(agyTestPane, agySwitchIdleScreen, agySwitchIdleScreen)

		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)

		errCh := make(chan error, 1)
		go func() {
			_, err := n.runAgySwitchCommand(ctx, agyTestPane, "/model gemini-4-neon-medium", agySwitchIdleScreen, func(delta string) error {
				return agyModelOutcome(delta, "gemini-4-neon-medium")
			})
			errCh <- err
		}()

		waitFor(t, "prompt typed before poll wait", func() bool {
			_, ok := n.execution().Input().Recent(agyTestPane)
			return ok
		})
		cancel()

		err := <-errCh
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if reads := f.trace("pane.read"); len(reads) != 0 {
			t.Fatalf("expected no pane.read calls after cancel, got %d", len(reads))
		}
	})

	t.Run("exits immediately when readPane fails under canceled context", func(t *testing.T) {
		withFastModelLook(t)

		n, f, home := herdrNode(t)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
		f.setScreens(agyTestPane, agySwitchIdleScreen, agySwitchIdleScreen)

		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		f.handle("pane.read", func(map[string]any) any {
			cancel()
			return herdrFail{Code: "read_failed", Message: "read interrupted"}
		})

		_, err := n.runAgySwitchCommand(ctx, agyTestPane, "/model gemini-4-neon-medium", agySwitchIdleScreen, func(delta string) error {
			return agyModelOutcome(delta, "gemini-4-neon-medium")
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if reads := f.trace("pane.read"); len(reads) != 1 {
			t.Fatalf("expected 1 pane.read call before exiting on cancel, got %d", len(reads))
		}
	})
}

func TestAgyCatalogForNamedLauncherRuntime(t *testing.T) {
	n, _ := runtimeNode(t)
	dialRuntime(t, n, map[string]any{
		"runtime": "agy",
		"name":    "Antigravity",
		"agent":   agyAgent,
		"version": "test",
		"caps":    map[string]any{"start": true},
		"launchers": []map[string]any{
			{
				"name":  agyAgent,
				"agent": agyAgent,
				"models": []map[string]any{
					{"id": "shared-model", "efforts": []string{"low", "high"}, "default_effort": "high"},
				},
			},
			{
				"name":  "agy-work",
				"agent": agyAgent,
				"models": []map[string]any{
					{"id": "work-only-model", "efforts": []string{"medium", "max"}, "default_effort": "medium"},
					{"id": "shared-model", "efforts": []string{"low", "medium"}, "default_effort": "low"},
				},
			},
		},
	})
	dialRuntime(t, n, map[string]any{
		"runtime": "codex",
		"name":    "Codex",
		"agent":   "codex",
		"version": "test",
		"caps":    map[string]any{"start": true},
		"launchers": []map[string]any{
			{
				"name":  "other-cli",
				"agent": "codex",
				"models": []map[string]any{
					{"id": "codex-only-model", "efforts": []string{"low", "high"}, "default_effort": "high"},
				},
			},
		},
	})
	waitFor(t, "agy-work runtime registered", func() bool { return n.runtimes.launcherRuntime("agy-work") != nil })
	waitFor(t, "other-cli runtime registered", func() bool { return n.runtimes.launcherRuntime("other-cli") != nil })

	// Seed shared global CLI catalog with different efforts for shared-model.
	withAgyCatalog(t, []proto.AgentModel{
		{ID: "shared-model", Efforts: []string{"high", "xhigh"}, DefaultEffort: "xhigh"},
	})

	entry, ok := n.agyCatalogFor("agy-work", "work-only-model")
	if !ok || !slices.Equal(entry.efforts, []string{"medium", "max"}) || entry.defaultEffort != "medium" {
		t.Fatalf("agyCatalogFor(agy-work, work-only-model) = %+v, %v; want [medium max]/medium", entry, ok)
	}

	// Named launcher runtime catalog takes precedence over global cache and default agy runtime.
	entry, ok = n.agyCatalogFor("agy-work", "shared-model")
	if !ok || !slices.Equal(entry.efforts, []string{"low", "medium"}) || entry.defaultEffort != "low" {
		t.Fatalf("agyCatalogFor(agy-work, shared-model) = %+v, %v; want [low medium]/low", entry, ok)
	}

	// Named launcher without its own runtime falls back to shared catalog, then default agy runtime.
	entry, ok = n.agyCatalogFor("agy-fallback", "shared-model")
	if !ok || !slices.Equal(entry.efforts, []string{"high", "xhigh"}) || entry.defaultEffort != "xhigh" {
		t.Fatalf("agyCatalogFor(agy-fallback, shared-model) = %+v, %v; want [high xhigh]/xhigh", entry, ok)
	}

	withAgyCatalog(t, nil)
	entry, ok = n.agyCatalogFor("agy-fallback", "shared-model")
	if !ok || !slices.Equal(entry.efforts, []string{"low", "high"}) || entry.defaultEffort != "high" {
		t.Fatalf("agyCatalogFor(agy-fallback, shared-model) with empty global cache = %+v, %v; want [low high]/high", entry, ok)
	}

	// Non-agy runtime advertising a launcher name is not used as an Antigravity catalog.
	if entry, ok := n.agyCatalogFor("other-cli", "codex-only-model"); ok {
		t.Fatalf("agyCatalogFor(other-cli, codex-only-model) = %+v, true; want false", entry)
	}
}

func TestAgyPaneUnsuffixedModelEffortSwitchAndRetention(t *testing.T) {
	withFastModelLook(t)
	catalog := []proto.AgentModel{
		{ID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "high"},
		{ID: "claude-opus-4-6-thinking", Name: "Claude Opus 4.6", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "high"},
		{ID: "claude-sonnet-4-6", Name: "Claude Sonnet 4.6", Efforts: []string{"low", "medium", "high"}},
		{ID: "plain-model", Name: "Plain Model"},
	}
	withAgyCatalog(t, catalog)

	t.Run("combined model and effort switch still sends /effort for unsuffixed models", func(t *testing.T) {
		n, f, home := herdrNode(t)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
		n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, "gemini-4-neon-high", "high", agyStartMode(""))

		screenText := agySwitchIdleScreen
		f.setScreens(agyTestPane, screenText, screenText)
		var prompts []string
		f.after(func(c herdrCall) {
			if c.Method != "agent.prompt" {
				return
			}
			text, _ := c.Params["text"].(string)
			prompts = append(prompts, text)
			switch text {
			case "/model claude-opus-4-6-thinking":
				screenText = "> /model\n  ⎿  Model set to Claude Opus 4.6\n" + screenText
			case "/model claude-sonnet-4-6":
				screenText = "> /model\n  ⎿  Model set to Claude Sonnet 4.6\n" + screenText
			case "/effort high":
				screenText = "> /effort\n  ⎿  Effort set to high\n" + screenText
			}
			f.setScreens(agyTestPane, screenText, screenText)
		})

		// 1. Unsuffixed model whose DefaultEffort equals requested effort ("high") must still send /effort high.
		if _, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "model": "claude-opus-4-6-thinking", "effort": "high"}); err != nil {
			t.Fatalf("switch unsuffixed default-effort model: %v", err)
		}
		if !slices.Equal(prompts, []string{"/model claude-opus-4-6-thinking", "/effort high"}) {
			t.Fatalf("prompts = %v, want [/model claude-opus-4-6-thinking /effort high]", prompts)
		}

		// 2. Unsuffixed model with no DefaultEffort whose prior n.modes[id].Effort matches requested effort ("high") must still send /effort high.
		prompts = nil
		if _, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "model": "claude-sonnet-4-6", "effort": "high"}); err != nil {
			t.Fatalf("switch unsuffixed prev-effort model: %v", err)
		}
		if !slices.Equal(prompts, []string{"/model claude-sonnet-4-6", "/effort high"}) {
			t.Fatalf("prompts = %v, want [/model claude-sonnet-4-6 /effort high]", prompts)
		}
	})

	t.Run("retains explicit effort across transcript settlement and effort-only switches, and drops on TUI model change", func(t *testing.T) {
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		n, f, home := herdrNode(t)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))
		agyTestFile(t, n.agyDataRoot(), agyTestID, "{\"type\":\"USER_INPUT\",\"content\":\"hi\"}\n")
		n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, "gemini-4-neon-high", "high", agyStartMode(""))

		// Seed a runtime-backed conversation row so agyTranscriptModel, listSessions, and agyPaneSessionInfo observe live model transitions.
		n.runtimes = newRuntimeRegistry()
		h := n.runtimes.add(nil)
		h.mu.Lock()
		h.hello = runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent}
		h.ready = true
		h.mu.Unlock()
		setTranscriptModel := func(model string) {
			t.Helper()
			n.runtimes.setSessions(h, normalizeRuntimeSessions(h, []proto.Session{{SessionID: agyAgent + "-" + agyTestID, Cwd: home, Model: model, Status: proto.StatusIdle}}))
		}
		setTranscriptModel("gemini-4-neon-high")

		screenText := agySwitchIdleScreen
		f.setScreens(agyTestPane, screenText, screenText)
		f.after(func(c herdrCall) {
			if c.Method != "agent.prompt" {
				return
			}
			text, _ := c.Params["text"].(string)
			switch text {
			case "/model claude-opus-4-6-thinking":
				screenText = "> /model\n  ⎿  Model set to Claude Opus 4.6\n" + screenText
			case "/effort low":
				screenText = "> /effort\n  ⎿  Effort set to low\n" + screenText
			case "/effort medium":
				screenText = "> /effort\n  ⎿  Effort set to medium\n" + screenText
			}
			f.setScreens(agyTestPane, screenText, screenText)
		})

		// Switch from gemini-4-neon-high to unsuffixed claude-opus-4-6-thinking with non-default effort low.
		if _, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "model": "claude-opus-4-6-thinking", "effort": "low"}); err != nil {
			t.Fatalf("switch to unsuffixed model with low effort: %v", err)
		}

		// Once a turn settles in the transcript under claude-opus-4-6-thinking, effort must remain "low" (not snap back to default "high").
		setTranscriptModel("claude-opus-4-6-thinking")
		row := byID(listSessions(t, n))[agyTestRow]
		if row.Model != "claude-opus-4-6-thinking" || row.Effort != "low" {
			t.Fatalf("after transcript settlement: model=%q effort=%q, want claude-opus-4-6-thinking / low", row.Model, row.Effort)
		}

		// A subsequent effort-only switch to "medium" on the settled unsuffixed model must be surfaced immediately.
		if _, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "effort": "medium"}); err != nil {
			t.Fatalf("effort-only switch on settled unsuffixed model: %v", err)
		}
		row = byID(listSessions(t, n))[agyTestRow]
		if row.Effort != "medium" {
			t.Fatalf("after effort-only switch: effort=%q, want medium", row.Effort)
		}

		// Switching models directly in the TUI (transcript now reports plain-model) must drop stale effort in both sessions.list and session.info.
		setTranscriptModel("plain-model")
		row = byID(listSessions(t, n))[agyTestRow]
		if row.Effort != "" {
			t.Fatalf("after TUI switch to plain-model: listSessions effort=%q, want empty", row.Effort)
		}
		info := n.agyPaneSessionInfo(agyTestRow, agyTestPane)
		if got, _ := info["effort"].(string); got != "" {
			t.Fatalf("after TUI switch to plain-model: agyPaneSessionInfo effort=%q, want empty", got)
		}

		// Switching in the TUI to a suffixed model must report its suffixed effort rather than the stale override.
		setTranscriptModel("gemini-4-neon-high")
		row = byID(listSessions(t, n))[agyTestRow]
		if row.Model != "gemini-4-neon-high" || row.Effort != "high" {
			t.Fatalf("after TUI switch to gemini-4-neon-high: model=%q effort=%q, want gemini-4-neon-high / high", row.Model, row.Effort)
		}
		info = n.agyPaneSessionInfo(agyTestRow, agyTestPane)
		if got, _ := info["effort"].(string); got != "high" {
			t.Fatalf("after TUI switch to gemini-4-neon-high: agyPaneSessionInfo effort=%q, want high", got)
		}
	})
}

func TestAgyPaneBypassRefusalAndStateAlignment(t *testing.T) {
	withFastModelLook(t)

	t.Run("bypassPermissions pane refuses default and plan mode switches without touching pane", func(t *testing.T) {
		n, f, home := herdrNode(t)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
		n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, "gemini-4-neon-high", "high", proto.ModeBypass)
		f.setScreens(agyTestPane, agySwitchIdleScreen, agySwitchIdleScreen)

		for _, req := range []map[string]any{
			{"session_id": agyTestRow, "permission_mode": proto.ModeDefault},
			{"session_id": agyTestRow, "permission_mode": proto.ModePlan},
			{"session_id": agyTestRow, "model": "gemini-4-neon-low", "permission_mode": proto.ModeDefault},
		} {
			_, err := request(t, n, "session.modes", req)
			if refusalCode(err) != proto.CodeModesUnsupported {
				t.Fatalf("request %v: err = %v, want %s", req, err, proto.CodeModesUnsupported)
			}
		}
		if calls := f.trace("agent.prompt", "pane.send_keys", "pane.send_input"); len(calls) != 0 {
			t.Fatalf("bypassPermissions refusal still interacted with pane: %v", calls)
		}
		row := byID(listSessions(t, n))[agyTestRow]
		if row.PermissionMode != proto.ModeBypass || row.Capabilities == nil || row.Capabilities.Modes == nil || *row.Capabilities.Modes {
			t.Fatalf("bypassPermissions row corrupted: mode=%q caps=%+v", row.PermissionMode, row.Capabilities)
		}
	})

	t.Run("advertises suffixed launch model effort before transcript populates s.Model", func(t *testing.T) {
		// No catalog loaded (or catalog entry without DefaultEffort): suffixed st.Model must still yield its effort tier.
		withAgyCatalog(t, nil)
		n, f, home := herdrNode(t)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
		n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, "gemini-4-neon-high", "high", proto.ModeDefault)

		row := byID(listSessions(t, n))[agyTestRow]
		if row.Effort != "high" {
			t.Fatalf("listSessions Effort = %q, want high", row.Effort)
		}
		info := n.agyPaneSessionInfo(agyTestRow, agyTestPane)
		if got, _ := info["effort"].(string); got != "high" {
			t.Fatalf("agyPaneSessionInfo effort = %q, want high", got)
		}
	})

	t.Run("live permission mode switch updates both sessions.list and agyPaneSessionInfo", func(t *testing.T) {
		n, f, home := herdrNode(t)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
		n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, "plain-model", "", proto.ModeDefault)

		planScreen := "" +
			" Antigravity CLI\n\n" +
			"────────────────────────────────────────────────────────────\n" +
			"> Plan mode (shift+tab to cycle)\n" +
			"────────────────────────────────────────────────────────────\n" +
			"Plain Model │ Ctx 0.0% 0/1.05M\n"

		screenText := agySwitchIdleScreen
		f.setScreens(agyTestPane, screenText, screenText)
		f.after(func(c herdrCall) {
			if c.Method == "pane.send_keys" {
				if screenText == agySwitchIdleScreen {
					screenText = planScreen
				} else {
					screenText = agySwitchIdleScreen
				}
				f.setScreens(agyTestPane, screenText, screenText)
			}
		})

		if _, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "permission_mode": proto.ModePlan}); err != nil {
			t.Fatalf("switch to plan mode: %v", err)
		}
		row := byID(listSessions(t, n))[agyTestRow]
		if row.PermissionMode != proto.ModePlan {
			t.Fatalf("listSessions PermissionMode = %q, want plan", row.PermissionMode)
		}
		info := n.agyPaneSessionInfo(agyTestRow, agyTestPane)
		if got, _ := info["permission_mode"].(string); got != proto.ModePlan {
			t.Fatalf("agyPaneSessionInfo permission_mode = %q, want plan", got)
		}

		if _, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "permission_mode": proto.ModeDefault}); err != nil {
			t.Fatalf("switch back to default mode: %v", err)
		}
		row = byID(listSessions(t, n))[agyTestRow]
		if row.PermissionMode != proto.ModeDefault {
			t.Fatalf("listSessions PermissionMode = %q, want default", row.PermissionMode)
		}
		info = n.agyPaneSessionInfo(agyTestRow, agyTestPane)
		if got, _ := info["permission_mode"].(string); got != proto.ModeDefault {
			t.Fatalf("agyPaneSessionInfo permission_mode = %q, want default", got)
		}
	})
}
