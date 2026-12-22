package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/titlelang"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// What a new or resumed Agent runs on and what its tab is called (docs/assistant/model-config.md "Choosing a model for a new Agent"): the
// manager's. The hub asks before it starts one the app asked for (agents.start_params), before a message resumes one
// nothing says the launcher of (agents.resume_params), and for a tab's name (agents.tab_name: an Agent started in the
// background, the Feishu card's); the assistant's own starts (agents_start, a task's agents) come here directly.

// The Agents business's names on the bus (assistantwire/agents.go).
type (
	WorkReport        = assistantwire.WorkReport
	SessionWork       = assistantwire.SessionWork
	AgentStartParams  = assistantwire.AgentStartParams
	AgentResumeParams = assistantwire.AgentResumeParams
	SessionSeen       = assistantwire.SessionSeen
)

const (
	MethodAgentStartParams  = assistantwire.MethodAgentStartParams
	MethodAgentResumeParams = assistantwire.MethodAgentResumeParams
	MethodAgentTabName      = assistantwire.MethodAgentTabName
	EventSessionSeen        = assistantwire.EventSessionSeen
	CodeGone                = assistantwire.CodeGone
)

// AgentStartParams is agents.start_params: the start's params with what the Agent runs on (Model Settings › Agents, over it
// the launcher, model and effort the app picked for this start) and, when asked, its tab's name. A resumed session
// keeps what it runs on (the node knows). A model configuration that cannot run is the app's to hear (bad_request).
func (s *Service) AgentStartParams(ctx context.Context, p AgentStartParams) (map[string]any, error) {
	larkxComponent(s).OwnerStarting(p) // an app's start, under way until the hub reports its end (larkxdm/visitor_starts.go)
	if p.Params == nil || p.Plan != nil {
		p.Params = map[string]any{}
	}
	if p.Plan != nil {
		models.ApplyStartIntent(p)
	}
	params := p.Params
	delete(params, "external")
	resume, _ := params["resume_session_id"].(string)
	if resume == "" {
		if err := s.models().ProjectStartSpec(ctx, p.MachineID, params); err != nil {
			return nil, badRequest(err, s.appLang(ctx, p.Lang))
		}
		if err := s.models().CheckStartDirectory(ctx, p, s.taskDirectoryStatus); err != nil {
			return nil, err
		}
	}
	if launcher, _ := params["launcher"].(string); proto.IsExternalLauncher(launcher) {
		return nil, badRequest(i18n.Err("external-adapter.purpose_unsupported"), s.appLang(ctx, p.Lang))
	}
	inDesktopApp := false // the launcher starts it in Claude's desktop app, which has no tab to name
	if resume != "" {
		if sp, _ := params["speed"].(string); proto.FasterSpeed(strings.TrimSpace(sp)) {
			return nil, badRequest(i18n.ErrEnglish("assistant-tasks.speed_resume", i18n.Args{"speed": fmt.Sprintf("%q", strings.TrimSpace(sp))}), s.appLang(ctx, p.Lang))
		}
		delete(params, "speed")
	} else {
		if idx := slices.IndexFunc(models.ModelPurposes, func(mp models.ModelPurpose) bool { return mp.ID == "agent.new" }); idx >= 0 && models.ModelPurposes[idx].LaunchForm() != "engine" {
			return nil, badRequest(fmt.Errorf("purpose agent.new requires an engine launcher"), s.appLang(ctx, p.Lang))
		}
		resolved, own, agent, err := s.models().ResolveHTTPStart(ctx, p, s.appLang(ctx, p.Lang))
		if err != nil {
			return nil, err
		}
		s.models().ApplyResolvedToParams(ctx, resolved, params)
		delete(params, "capability")
		delete(params, "channel")
		note := models.FormatLaunchNotices(resolved, s.appLang(ctx, p.Lang))
		if agent.Agent == "" && resolved.Runtime != "unknown" {
			agent.Agent = resolved.Runtime
		}
		if m, ok := s.device(ctx, p.MachineID); ok {
			var routed string
			agent, routed = s.routeOrcaChat(ctx, m, own, params, agent)
			note = strings.TrimSpace(note + " " + routed)
			if params["model_aliases"] != nil {
				raw, err := json.Marshal(params["model_aliases"])
				var aliases proto.ModelAliases
				if err != nil || json.Unmarshal(raw, &aliases) != nil {
					return nil, badRequest(fmt.Errorf("model_aliases must be an object of model IDs"), s.appLang(ctx, p.Lang))
				}
				if err := aliases.Validate(); err != nil {
					return nil, badRequest(err, s.appLang(ctx, p.Lang))
				}
				if err := checkAliasAgent(aliases, agent); err != nil {
					return nil, badRequest(err, s.appLang(ctx, p.Lang))
				}
			}
			if own.Tier != "" {
				if err := models.CheckHostLauncher(params, agent); err != nil {
					return nil, badRequest(err, s.appLang(ctx, p.Lang))
				}
			}
			models.LeaveLauncherNote(ctx, note) // the app says so (agents_bus.go launcher_note, #4661)
			inDesktopApp = agentnaming.StartsInDesktopApp(agent, params)
			// AGY returns a session only after startup, including for a launcher resolved from Model settings.
			if declared, _ := params["agent_type"].(string); declared == "" && agent.Agent == "agy" {
				params["agent_type"] = agent.Agent
			}
			if rawOrch, ok := params["orchestrator"]; ok && rawOrch != nil && agent.Agent != "" && agent.Agent != "agy" {
				if orch, err := models.ParseOrchestratorParam(rawOrch); err != nil {
					return nil, badRequest(err, s.appLang(ctx, p.Lang))
				} else if orch != nil {
					return nil, badRequest(fmt.Errorf("orchestrator settings require an Antigravity launcher"), s.appLang(ctx, p.Lang))
				}
			}
		}
		if name, _ := params["launcher"].(string); name != "" {
			if err := s.models().LauncherScopeErr(ctx, p.MachineID, name); err != nil {
				return nil, err
			}
		}
	}
	delete(params, "launcher_default_effort")
	capability := ""
	if p.Plan != nil {
		capability = p.Plan.Capability
	}
	s.setPlanThen(ctx, p.MachineID, params, capability)
	// A session in Claude's desktop app has no tab: its manager names it from its first message with the model once the
	// start has ended, off the start's path (agentnaming/desktop_start_naming.go).
	if name, _ := params["tab_name"].(string); strings.TrimSpace(name) == "" && p.NameFrom != "" && !inDesktopApp {
		// Start locally; agents.tab_name_started asks the model after the hub has the session identity.
		params["tab_name"] = localTabName(p.NameFrom)
	}
	return params, nil
}

// AgentResumeParams is agents.resume_params: a message that resumes an Agent started outside Persona (nothing on its
// machine says its launcher) goes on Model Settings › Agents' launcher and model rather than plain claude, which may not be
// signed in there (node/sendsafe.go resumeLauncher). When that cannot run as a launcher the message goes as it was.
func (s *Service) AgentResumeParams(ctx context.Context, p AgentResumeParams) (map[string]any, error) {
	if err := logicalhistory.CheckReservedWebBundleSessions(p.SessionID); err != nil {
		return nil, badRequest(err, s.models().RequestCtxLang(ctx))
	}
	params := p.Params
	if params == nil {
		params = map[string]any{}
	}
	delete(params, "external")
	if launcher, _ := params["launcher"].(string); proto.IsExternalLauncher(launcher) {
		return nil, badRequest(i18n.Err("external-adapter.purpose_unsupported"), s.models().RequestCtxLang(ctx))
	}
	if sp, _ := params["speed"].(string); proto.FasterSpeed(strings.TrimSpace(sp)) {
		return nil, badRequest(i18n.ErrEnglish("assistant-tasks.speed_resume", i18n.Args{"speed": fmt.Sprintf("%q", strings.TrimSpace(sp))}), s.models().RequestCtxLang(ctx))
	}
	delete(params, "speed")
	q := map[string]any{}
	if err := s.models().ApplyModel(ctx, "agent.new", q); err != nil {
		s.logf("resume %s: 新建 Agent's launcher not applied: %v", p.SessionID, err)
		return params, nil
	}
	// One the computer lacks gives way to one it has (#2640; a default is never refused).
	if m, ok := s.device(ctx, p.MachineID); ok {
		savedLauncher, savedEffort := q["launcher"], q["effort"]
		if _, _, err := s.models().FitLauncher(ctx, m, models.StartPick{}, q); err != nil {
			s.logf("resume %s: the New Agent launcher not applied: %v", p.SessionID, err)
			return params, nil
		}
		if q["launcher"] == savedLauncher && savedEffort != nil && q["effort"] == nil {
			q["effort"] = savedEffort
		}
	}
	if name, _ := q["launcher"].(string); s.models().LauncherScopeErr(ctx, p.MachineID, name) != nil {
		return params, nil // out of this computer's scope: the message goes as it was
	}
	for _, k := range []string{"launcher", "model", "effort", "orchestrator", "model_fingerprint", "proc_fingerprint"} {
		if v, ok := q[k]; ok {
			params[k] = v
		}
	}
	return params, nil
}

// tabNameSyncTimeout is the agent.title budget on the paths that still answer a caller: the
// agents.tab_name bus method and the autonameTabs batch. It stays at the original eight seconds;
// only the detached start-naming job uses the longer agentTitleAsyncTimeout. A var so tests can
// compress it.
var tabNameSyncTimeout = 8 * time.Second

// tabName is tabNameWithTimeout with the short synchronous budget.
func (s *Service) tabName(ctx context.Context, prompt string) string {
	return s.tabNameWithTimeout(ctx, prompt, tabNameSyncTimeout)
}

// tabNameWithTimeout asks agent.title for a short localized Agent title using the given model budget.
// "" when there is no message or the model fails: the session keeps its placeholder.
func (s *Service) tabNameWithTimeout(ctx context.Context, prompt string, timeout time.Duration) string {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return ""
	}
	if r := []rune(prompt); len(r) > 1500 {
		prompt = string(r[:1500])
	}
	lang := titlelang.Hint(prompt)
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	r, err := s.models().PurposeModel("agent.title").Chat(cctx, ai.Request{
		System:          prompts.RenderTabName(),
		Messages:        []ai.Message{{Role: ai.RoleUser, Content: prompts.RenderTabNameInput(prompts.TabNameInput{Prompt: prompt, Language: lang})}},
		MaxTokens:       200,
		DisableThinking: true,
	})
	if err != nil {
		if !ai.IsPaused(err) {
			s.logf("tab name: %v", err)
		}
		return ""
	}
	cleaned := stripTitleThinking(r.Text)
	if titleReplyIsThinkingLeak(cleaned) {
		s.logf("tab name: dropped thinking leakage %q", clip(oneLine(r.Text), 80))
		return ""
	}
	name := agentnaming.FinalizeTitle(r.Text, prompt, lang, true)
	if name == "" {
		s.logf("tab name: nothing usable in %q", clip(oneLine(r.Text), 80))
	}
	return name
}

// nameStartedAgent records the dispatched Agent's initial Persona title. Use the actual tab label when the host
// made the requested name unique. Default placeholders stay out of InitialTitle so background naming can replace them.
func (s *Service) nameStartedAgent(ctx context.Context, machine string, c proto.Session, requested string) string {
	if requested == "" || c.SessionID == "" {
		return requested
	}
	title := cmp.Or(c.HerdrTabName(), requested)
	if agentnaming.DefaultTabName(title) {
		return title
	}
	if err := s.agentNaming().PutInitialTitle(ctx, machine, c.SessionID, title); err != nil {
		s.logf("dispatch: save session title for %q/%q: %v", machine, c.SessionID, err)
	} else {
		s.publishSessions(machine)
	}
	return title
}

func localTabName(prompt string) string { return titlelang.LocalTabName(prompt) }

// orcaDefaultTabName is the name Orca gives every tab it opens without one (Orca 1.4.277): a name nobody chose too.
const orcaDefaultTabName = "Terminal"

// autonamedHosts are the hosts whose tabs autonameTabs renames (#17043: Orca's too).
var autonamedHosts = map[string]bool{"herdr": true, "orca": true}

// unchosenTabName: the session's tab has a name nobody chose, as its host names tabs.
func unchosenTabName(c proto.Session) bool {
	return agentnaming.DefaultTabName(c.SlotName) || c.SpaceKind == "orca" && c.SlotName == orcaDefaultTabName
}

// TabRename is one tab of POST /api/v1/tabs/autoname: renamed, or (dry run) what it would be called.
type TabRename struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	Space     string `json:"space"`
	Title     string `json:"title"`
	From      string `json:"from"`
	To        string `json:"to,omitempty"`
	Error     string `json:"error,omitempty"`
}

// autonameTabs renames the herdr and Orca tabs of running agents whose names nobody chose (all of them with all) after
// their session's title, the way new tabs are named. One tab per agent; agents without a title keep theirs.
func (s *Service) autonameTabs(ctx context.Context, dryRun, all bool) []TabRename {
	type tab struct {
		machine string
		c       proto.Session
	}
	var todo []tab
	taken := map[string]map[string]bool{} // machine/workspace → names in use
	for _, d := range s.devices(ctx) {
		list, _ := s.sessions(ctx, d.ID)
		seen := map[string]bool{}
		for _, c := range list {
			if c.Assistant || !autonamedHosts[c.SpaceKind] || c.TabID == "" || c.Status == proto.StatusOffline || seen[c.TabID] {
				continue
			}
			seen[c.TabID] = true
			ws := d.ID + "/" + c.SpaceID
			if taken[ws] == nil {
				taken[ws] = map[string]bool{}
			}
			taken[ws][c.SlotName] = true
			if (all || unchosenTabName(c)) && strings.TrimSpace(c.Title) != "" {
				todo = append(todo, tab{d.ID, c})
			}
		}
	}
	// Names first (the model, a few at a time), then pick unique ones per space in a fixed order.
	names := make([]string, len(todo))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, t := range todo {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if names[i] = s.tabName(ctx, t.c.Title); names[i] == "" { // the small model comes back empty now and then
				names[i] = s.tabName(ctx, t.c.Title)
			}
		}()
	}
	wg.Wait()
	out := make([]TabRename, 0, len(todo))
	for i, t := range todo {
		r := TabRename{MachineID: t.machine, SessionID: t.c.SessionID, Space: t.c.SpaceName, Title: t.c.Title, From: t.c.SlotName}
		if names[i] == "" {
			r.Error = "no name from the model"
			out = append(out, r)
			continue
		}
		ws := taken[t.machine+"/"+t.c.SpaceID]
		delete(ws, t.c.SlotName) // its own old name is free again
		r.To = uniqueName(names[i], ws)
		ws[r.To] = true
		if !dryRun && r.To != r.From {
			cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			if err := s.call(cctx, t.machine, DeviceSessionRename, map[string]any{"session_id": t.c.SessionID, "tab_name": r.To}, nil); err != nil {
				r.Error = err.Error()
			}
			cancel()
		}
		out = append(out, r)
	}
	return out
}

// uniqueName is name, or name-2, name-3… when taken.
func uniqueName(name string, taken map[string]bool) string {
	if !taken[name] {
		return name
	}
	for i := 2; ; i++ {
		if n := fmt.Sprintf("%s-%d", name, i); !taken[n] {
			return n
		}
	}
}
