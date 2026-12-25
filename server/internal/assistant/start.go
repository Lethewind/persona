package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/availability"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/instprep"
	"github.com/nwverse/persona/server/internal/assistant/larkxdm"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth/sessionprofile"
	assistantsettings "github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Starting the assistant's conversations (docs/assistant/assistant.md "Process", "New main chat"): its directory on the machine is
// prepared first (the CLAUDE.md written from what the hub tells it, the connectors' and plugins' skills), the model
// configuration applied, then the node's assistant.send. The main conversation is one of them; putting it away for a
// new one keeps what it left for the next one's first message.

// errNoAssistantMachine: the hub has no machine for the assistant. Coded, so the app is told why in plain words with
// what to do (apierr.Call: 409 no_machine, docs/assistant/onboarding.md 5.2); its message stays the words logs and runs record.
// The main conversation's start and the memory (memory) both refuse with it.
var errNoAssistantMachine error = &rpc.Error{Code: proto.CodeNoMachine, Message: "assistant machine is not configured",
	Data: json.RawMessage(`{"delivered":"none"}`)}

const firstReplySendID = assistantwire.FirstReplyAnswerAgainID // ledger key for the first owner input the start request vouches for (#7891)

func (s *Service) missingAssistantMachine(ctx context.Context) error {
	if d, ok := s.pendingAssistantMachine(ctx); ok {
		return apierr.OnMachine(&rpc.Error{Code: proto.CodeMachinePending, Message: errMachinePending.Error(),
			Data: json.RawMessage(`{"delivered":"none"}`)}, d.Name)
	}
	return errNoAssistantMachine
}

// mainTitle is the main conversation's title on the lists the apps get: it has no title of its own
// (conversation_rename refuses it, the apps show the persona there), so neither its first message (the node's title for
// a transcript without one) nor a model's name nor a rename shows up as one (#1313).
const mainTitle = "Persona"

var errRenameMain = i18n.Err("assistant-start.rename_main")

// claudeMD is the assistant directory's CLAUDE.md (prompts/assistant/claude_md.md) for its machine here. Its machine
// list identifies the local computer and the computers available for Agent work. The ssh_host aliases are only
// meaningful from the hub machine.
func (s *Service) claudeMD(ctx context.Context, here string, larkCLI bool) string {
	return prompts.RenderAssistantClaudeMD(s.assistantPrompt(ctx, here, larkCLI, s.settings(ctx)))
}

func (s *Service) automaticCompactPolicy(ctx context.Context, language string) prompts.AutoCompact {
	c := assistantsettings.ReadCompact(ctx, s.store())
	return prompts.AutoCompact{CompactMode: c.Mode, CompactCustom: c.Custom, CompactSizeClause: prompts.CompactSizeClause(language, c.MaxBytes)}
}

func (s *Service) assistantPrompt(ctx context.Context, here string, larkCLI bool, settings Settings) prompts.AssistantClaudeMD {
	hello := s.hello(ctx)
	compact := assistantsettings.ReadCompact(ctx, s.store())
	d := prompts.AssistantClaudeMD{ModelLed: settings.modelLedOn(), Autonomous: settings.autonomousOn(), Owner: strings.TrimSpace(hello.Owner), Assistant: hello.AssistantName, Notes: s.notes(ctx), ExtraDirs: s.knowledge.ExtraDirs(ctx),
		KnowledgeDir: s.knowledge.Dir(), LarkCLI: larkCLI, Language: answerLanguage(hello.Locale), VisualAnswersDensity: assistantsettings.VisualAnswersDensityMode(settings.VisualAnswersDensity),
		BackgroundSupervisor: s.backgroundOn(settings), UrgentCall: s.urgentcall().Prompt(ctx),
		CollaborationRoles: settings.collaborationRolesOn(), SOTAToolSurface: s.sotaToolSurfaceOn(ctx), WriteBoundary: !s.commandGate.Features().Boundary().IsZero(),
		PromptRuntimeSlim: settings.promptRuntimeSlimOn(), Direct: settings.directPromptOn(), AutoMemoryOff: hello.Assistant.AutoMemoryOff, CompactMode: compact.Mode, CompactCustom: compact.Custom, CompactSizeClause: prompts.CompactSizeClause(answerLanguage(hello.Locale), compact.MaxBytes)}
	phoneTools := s.phoneTools(ctx)
	phoneNames := make([]string, len(phoneTools))
	for i, tool := range phoneTools {
		phoneNames[i] = tool.Name
	}
	instprep.ApplyPhoneToolFlags(&d, phoneNames)
	devices := s.devices(ctx)
	if i := slices.IndexFunc(devices, func(d Device) bool { return d.ID == here }); i >= 0 {
		d.OnHub = devices[i].Kind == "local"
		if cwd := s.assistantCwd(devices[i]); cwd != "" {
			d.StateDir = path.Dir(cwd)
		}
	}
	for _, m := range devices {
		local := m.ID == here
		d.Machines = append(d.Machines, prompts.AssistantMachine{Name: m.Name, ID: m.ID, Local: local, SSHHost: m.SSHHost,
			AgentsOnly: !local && !(d.OnHub && m.Kind == "ssh")})
	}
	return d
}

// prepare tells machine's node what it needs before a message to the assistant (node assistant.prepare) and answers
// the assistant's directory there: its CLAUDE.md with the plugins' parts, and the connectors signed in (rate limited
// counts: still signed in), whose built-in skills it puts in the directory
// (assistantskills.Requires) or takes out, and whose command lines it puts on the assistant's PATH (personad tool --cli <id>).
// A plugin skill the node says it does not have goes with its files next time.
func (s *Service) prepare(ctx context.Context, machine string) (string, error) {
	return s.prepareSpace(ctx, machine, "")
}

// prepareSpace is prepare for one of the assistant's spaces: "health" is the health space's directory with its own
// CLAUDE.md (docs/assistant/health.md); the connectors and plugin skills go there as to the assistant's own.
func (s *Service) prepareSpace(ctx context.Context, machine, space string) (string, error) {
	cwd, _, err := s.prepareSpaceIf(ctx, machine, space, false)
	return cwd, err
}

// prepareSpaceIf reports whether it prepared the node. onlyChanged skips an unchanged preparation on the same node
// build. A new build may embed different built-in skills. Plugin skill files always go through because
// plugins.assistant hands them out once.
func (s *Service) prepareSpaceIf(ctx context.Context, machine, space string, onlyChanged bool) (string, bool, error) {
	return s.prepareSpaceOnce(ctx, machine, space, onlyChanged, false)
}

var errSegmentSkillsMissing = errors.New("the node still needs plugin skill files")

func (s *Service) prepareSpaceOnce(ctx context.Context, machine, space string, onlyChanged, requireSkills bool) (string, bool, error) {
	if requestDevicesMemo(ctx) == nil {
		ctx = withRequestDeviceMemo(ctx)
	}
	// Read settings and publish both instruction files in the same per-directory order.
	dir, tmpl := s.assistantRel(), trackTemplateAssistant
	var track trackEntry
	switch space {
	case "":
	case SpaceHealth:
		dir, tmpl = s.healthRel(), trackTemplateHealth
	default:
		// A track with a directory of its own (spaceTrack, #13472); another must never fall back to the assistant's.
		e, ok := s.spaceTrack(ctx, space)
		if !ok {
			return "", false, fmt.Errorf("space %q has no directory on this version", space)
		}
		if docs := s.spaceDocs(); docs != nil {
			docs.BeforePrepare(ctx, space, s.canonical(machine))
		}
		dir, tmpl, track = trackRel(e), trackTemplateSpace, e
	}
	key := machine + "\x00" + dir
	s.prepareLocks.acquire(key)
	defer s.prepareLocks.release(key)
	if tmpl == trackTemplateSpace && !s.trackSpaceNode(machine) {
		// An older node would write the instructions without the track's SPACE.md and folders.
		return "", false, i18n.Err("assistant-health.node_no_track_spaces", i18n.Args{"machine": s.machineName(machine)})
	}
	var conns struct {
		Connectors []string          `json:"connectors"`
		CLIs       map[string]string `json:"clis"`
		LarkCLI    bool              `json:"lark_cli"`
	}
	if err := s.appCall(ctx, AppConnectors, ConnectorsSignedIn, map[string]any{}, &conns); err != nil {
		return "", false, err
	}
	var plugins struct {
		Instructions      string                                    `json:"instructions"`
		InstructionBlocks []assistantwire.ExtensionInstructionBlock `json:"instruction_blocks"`
		Skills            json.RawMessage                           `json:"skills"`
	}
	// The digest of the hub's own part lets the extensions' data instructions ride along when it changes (the
	// conversation restarts for it anyway) instead of restarting it on their own (extmgr extension_assistant_data.go).
	pluginParams := map[string]any{"machine_id": machine}
	var own, onDemand, viewsGuide, supervisionRef string
	var nonClaude nodeproto.AssistantInstructionVariants
	settings := s.settings(ctx)
	if tmpl == trackTemplateAssistant {
		d := s.assistantPrompt(ctx, machine, conns.LarkCLI, settings)
		workGuide := settings.workGuideOn() || d.Direct // the direct instructions leave the rest to the persona-work skill
		variants := instprep.RenderInstructionVariants(d, workGuide)
		own, onDemand, viewsGuide = variants.Full, variants.WorkGuide, variants.Views
		d.NonClaude = true
		nonClaude = instprep.RenderInstructionVariants(d, workGuide)
		sum := sha256.Sum256([]byte(own))
		pluginParams["base_digest"] = hex.EncodeToString(sum[:16])
		if d.Direct || d.PromptRuntimeSlim && !settings.autonomousOn() {
			supervisionRef = prompts.RenderSupervisionReference(settings.supervisionParts(supervisionrole.RoleMain()))
		}
	}
	if err := s.appCall(ctx, AppPlugins, PluginsAssistant, pluginParams, &plugins); err != nil {
		return "", false, err
	}
	if len(plugins.Skills) == 0 {
		plugins.Skills = json.RawMessage("null")
	}
	var prepExt instprep.PreparedExtensions
	switch tmpl {
	case trackTemplateAssistant:
		prepExt = instprep.PrepareExtensionInstructions(settings.ExtensionInstructionsMode, plugins.Instructions, plugins.InstructionBlocks)
	case trackTemplateHealth:
		own, viewsGuide = prompts.RenderAssistantHealthClaudeMDVariants(s.healthPrompt(ctx, machine))
	case trackTemplateSpace:
		own = s.spaceClaudeMD(ctx, machine, track, false)
		if settings.workGuideOn() {
			onDemand = s.spaceClaudeMD(ctx, machine, track, true)
		}
	}
	assembled := instprep.AssembleVariants(instprep.NewVariantInputs(own, onDemand, viewsGuide, nonClaude, tmpl != trackTemplateSpace, prepExt))
	md := assembled.ClaudeMD()
	var workGuideFeatures nodeproto.WorkGuideFeatures
	if assembled.WorkGuideMD() != "" {
		workGuideFeatures.TasksKernel = true
		// Consult the loaded tool catalog so built-out or switched-off modules contribute no guidance.
		modules := s.moduleKernel(ctx)
		_, workGuideFeatures.PersonalTodos = modules.MCPTool("personal_todo_list")
		_, workGuideFeatures.TaskWorkspace = modules.MCPTool("workspace_task_trace")
	}
	digests, files := skillDigests(plugins.Skills)
	deny := s.trackDenyDirs(ctx)
	denyKey, _ := json.Marshal(deny)
	kind := s.trackKindOf(ctx, space)
	floor, floorKnown := s.trackFloor(ctx, space)
	var prepCats []string
	if floorKnown {
		prepCats, _ = normalCategories(floor)
		if prepCats == nil {
			prepCats = []string{}
		}
	}
	node, _ := s.device(ctx, machine)
	var mounts assistantwire.AssistantMCPMounts
	var skillPins assistantwire.PinnedSkillSelection
	nodes, ok := s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	if ok && nodes.NodeAnnounced(machine, nodeproto.AssistantCapabilitySetup) {
		began := time.Now()
		mounts = s.fleet.telemetry.MCPMounts(ctx, s.models().OpenKey)
		inboxreconcile.ObserveMounts(ctx, began)
		skillPins = s.fleet.telemetry.PinnedSkills(ctx, tmpl == trackTemplateSpace, s.lang(ctx).Name())
	}
	given := preparedState{md: md, supervisionRef: supervisionRef, skills: digests, nodeVersion: node.Version, workGuide: assembled.WorkGuideMD() != "", workGuideFeatures: workGuideFeatures,
		viewsGuide: assembled.ViewsGuideMD() != "", deny: string(denyKey), extGuidesDigest: prepExt.GuidesDigest(),
		trackKind: kind, categories: strings.Join(prepCats, ","), categoriesKnown: floorKnown, mcpRevision: mounts.Revision, pinnedSkills: len(skillPins.Names) > 0,
		settingsSkillDefault: ok && nodes.NodeAnnounced(machine, nodeproto.AssistantSettingsSkillDefault)}
	// A track's instructions end with its SPACE.md, which the node reads (and the user edits there): the node is asked
	// every time, and what it read is compared after (space_md_digest).
	if onlyChanged && !files && len(skillPins.Names) == 0 && tmpl != trackTemplateSpace {
		s.preparedMu.Lock()
		same := s.prepared[key] == given
		s.preparedMu.Unlock()
		if same {
			return "", false, nil
		}
	}
	params := map[string]any{"dir": dir, "claude_md": md,
		"connectors": conns.Connectors, "clis": conns.CLIs, "plugin_skills": plugins.Skills, "deny_dirs": deny}
	if !given.settingsSkillDefault {
		params["settings_v2"] = true
	}
	if mounts.Revision != "" {
		params["mcp_mounts"] = mounts
	}
	if len(skillPins.Names) > 0 {
		params["pinned_skills"] = skillPins
	}
	if supervisionRef != "" {
		params["supervision_reference"] = supervisionRef
		if settings.directPromptOn() {
			params["prompt_profile"] = assistantsettings.PromptProfileDirect
		}
	}
	// Older nodes read only claude_md, so they retain every complete instruction. New nodes select each compact
	// guide only after its managed skill is ready; views_guide_md is the final form when all requested guides are ready.
	if assembled.WorkGuideMD() != "" {
		params["work_guide_md"] = assembled.WorkGuideMD()
		params["work_guide_features"] = workGuideFeatures
	}
	if assembled.ViewsGuideMD() != "" {
		params["views_guide_md"] = assembled.ViewsGuideMD()
	}
	if assembled.NonClaude().Full != "" {
		params["non_claude_instructions"] = assembled.NonClaude()
	}
	if assembled.Index() != nil {
		params["extension_instructions_index"] = assembled.Index()
	}
	if tmpl == trackTemplateSpace {
		params["space"] = map[string]any{"slug": track.Slug, "initial_space_md": s.initialSpaceMD(ctx, track)}
	}
	if kind != "" {
		params["track_kind"] = kind // the node's PERSONA_TRACK_KIND for the directory's processes (an older node ignores it)
	}
	if floorKnown {
		params["categories"] = prepCats // the node's PERSONA_CATEGORIES for the directory's processes (an older node ignores it)
	}
	var prep struct {
		Cwd           string   `json:"cwd"`
		Need          []string `json:"plugin_skills_need"`
		SpaceMDDigest string   `json:"space_md_digest"`
	}
	if err := s.call(ctx, machine, DeviceAssistantPrepare, params, &prep); err != nil {
		return "", false, err
	}
	if tmpl == trackTemplateSpace && prep.SpaceMDDigest != "" {
		if docs := s.spaceDocs(); docs != nil {
			docs.Prepared(ctx, space, s.canonical(machine), prep.SpaceMDDigest)
		}
	}
	given.spaceMD = prep.SpaceMDDigest
	s.preparedMu.Lock()
	if s.prepared == nil {
		s.prepared = map[string]preparedState{}
	}
	if onlyChanged && tmpl == trackTemplateSpace && len(prep.Need) == 0 && s.prepared[key] == given {
		s.preparedMu.Unlock()
		return prep.Cwd, false, nil // the node had these instructions already
	}
	if len(prep.Need) > 0 {
		// The node lacks some skills: their files come with the next plugins.assistant (plugins.skills_need below), and
		// the next refresh prepares this directory again, so its copies are made from them.
		delete(s.prepared, key)
	} else {
		s.prepared[key] = given
	}
	s.preparedMu.Unlock()
	if len(prep.Need) > 0 {
		if err := s.appCall(ctx, AppPlugins, PluginsSkillsNeed, map[string]any{"machine_id": machine, "names": prep.Need}, nil); err != nil {
			s.logf("assistant: plugin skills %v: %v", prep.Need, err)
		}
		if requireSkills {
			return "", false, errSegmentSkillsMissing
		}
	}
	return prep.Cwd, true, nil
}

// preparedState is what prepareSpaceIf gave a node for a directory: the CLAUDE.md, the plugin skills (skillDigests),
// built-in guide selection, denied track directories (trackDenyDirs, as JSON), and the track's kind and categories.
// The node build and settings skill default can change even when the instructions stay the same.
type preparedState struct {
	md, skills, deny, nodeVersion string
	supervisionRef                string // Full main policy for direct or slim guided instructions.
	settingsSkillDefault          bool
	mcpRevision                   string
	pinnedSkills                  bool
	extGuidesDigest               string
	workGuide                     bool
	workGuideFeatures             nodeproto.WorkGuideFeatures
	viewsGuide                    bool
	trackKind                     string
	categories                    string
	categoriesKnown               bool
	// spaceMD is the digest of the SPACE.md a track's instructions ended with, as the node read it.
	spaceMD string
}

func skillDigests(raw json.RawMessage) (string, bool) { return instprep.SkillDigests(raw) }

// instructionsEvery is how often refreshInstructions looks at the CLAUDE.md each computer should have.
const instructionsEvery = time.Minute

// instructionsLoop refreshes instructions at startup and while conversations stay open (#3235).
// The node reloads changed instructions on the next idle message (assistantProc.instructionsStale).
func (s *Service) instructionsLoop(ctx context.Context) {
	t := time.NewTicker(instructionsEvery)
	defer t.Stop()
	for {
		s.refreshInstructions(ctx)
		s.spaceRecordingsSweep(ctx) // recording_days for the recordings saved into tracks (space_recordings.go)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// refreshInstructions writes the assistant's and the health space's CLAUDE.md on the assistant's machine when they
// differ from the ones this hub last wrote there, or when the node build or plugin skills change; on another computer
// only the assistant's own, while an unarchived conversation runs in it there (a direction's lead, #41459).
func (s *Service) refreshInstructions(ctx context.Context) {
	if s.hello(ctx).Assistant.Standby {
		return // a mesh member: the center's assistant is the one in use (docs/mesh.md)
	}
	s.checkSpaceDocs(ctx, "")
	machine := s.settings(ctx).MachineID
	if machine == "" {
		return
	}
	ctx = withRequestDeviceMemo(ctx)
	spaces := []string{""}
	if s.healthOn() {
		spaces = append(spaces, SpaceHealth)
	}
	if s.trackSpaceNode(machine) {
		spaces = append(spaces, s.spaceTracks(ctx)...) // a node that keeps no track directory gets none (prepareSpaceIf)
	}
	targets := map[string][]string{machine: spaces}
	archived, known := s.archivedSet()
	for _, m := range s.strictFleetMachines() {
		if open, _ := s.nodeSessionsWhere(m.ID, func(c *proto.Session) bool {
			return sessionauth.OpenInAssistantDir(c, m.assistantCwd(), m.manager, archived)
		}); known && len(open) > 0 && !s.sameMachine(m.ID, machine) {
			targets[m.ID] = []string{""}
		}
	}
	instprep.Refresh(ctx, targets, func(ctx context.Context, id string) bool {
		d, ok := s.device(ctx, id)
		return ok && d.Online && d.Home != ""
	}, s.prepareSpaceIf, s.logf)
}

// startOn starts a new conversation on machine: the directory prepared, the model configuration of p.Purpose ("" is
// the main chat's) applied, then the node's assistant.send (headless: no herdr tab, streamed tokens, any launcher per message).
func (s *Service) startOn(ctx context.Context, machine string, p StartParams, main bool) (proto.Session, error) {
	sess, _, err := s.startOnResult(ctx, machine, p, main)
	return sess, err
}

func (s *Service) startOnResult(ctx context.Context, machine string, p StartParams, main bool) (proto.Session, bool, error) {
	preparing := time.Now()
	spaceDispatchEffort := false
	if p.Space != "" && p.Purpose == "" && p.GuestTools == nil && strings.TrimSpace(cmp.Or(p.Launcher, p.Runtime, p.Channel, p.Model)) == "" {
		if dp := s.spaceConversationDispatch(ctx, p.Space); dp != nil {
			p.Launcher, p.Runtime, p.Channel, p.Model, p.Effort = dp.Launcher, dp.Runtime, dp.Channel, dp.Model, cmp.Or(strings.TrimSpace(p.Effort), dp.Effort)
			spaceDispatchEffort = dp.Effort != ""
		}
	}
	p, err := s.models().ProjectConversationStart(ctx, machine, p)
	if err != nil {
		return proto.Session{}, false, models.RefusePick(http.StatusBadRequest, err)
	}
	var externalSpacePick *models.ModelPick
	var cleanupExternal func()
	if proto.IsExternalLauncher(p.Launcher) {
		if !main && p.Space != "" {
			if ctx, p, externalSpacePick, cleanupExternal, err = s.prepareExternalSpace(ctx, machine, p); err != nil {
				return proto.Session{}, false, models.RefusePick(http.StatusBadRequest, err)
			}
		} else if scope, ok := ctx.Value(models.ExternalPickKey{}).(models.ExternalPickScope); !main || p.GuestTools != nil || p.Space != "" || p.Purpose != "" || !ok ||
			p.Launcher != scope.Pick.Launcher || p.Model != scope.Pick.Model || p.NewSessionID != scope.Execution.SessionID ||
			!s.externalMainStartScope(ctx, machine, p.NewSessionID, scope.Pick) {
			return proto.Session{}, false, models.RefusePick(http.StatusBadRequest, i18n.Err("external-adapter.scope_required"))
		}
	}
	started := false
	defer func() {
		if !started && cleanupExternal != nil {
			cleanupExternal()
		}
	}()
	if p.RequireLauncher {
		if err := s.models().ModelPickRefusal(ctx, machine, p.Launcher, s.lang(ctx), true); err != nil {
			return proto.Session{}, false, err
		}
	}
	if !s.trackKnown(ctx, p.Space) {
		return proto.Session{}, false, badRequest(fmt.Errorf("space %q: not a registered space", p.Space))
	}
	explicitPermission := strings.TrimSpace(p.PermissionMode)
	if p.Origin == OriginInbox {
		// A caller cannot elevate externally originated work. Only the AI twin's own saved override, applied after
		// model resolution below, can replace its safe default. Default keeps the explicit Persona MCP allowlist
		// effective: Plan rejects MCP before consulting it. The manager/node origin policy, not the launcher's mode,
		// prevents externally visible work.
		p.PermissionMode = ""
	} else {
		p.PermissionMode = explicitPermission
	}
	var cwd string
	if p.Space != "" {
		// The space owns its directory, instructions and the node's outbound gate classification.
		// Even a task's already-resolved cwd cannot replace the space's preparation.
		cwd, err = s.prepareSpace(ctx, machine, p.Space)
	} else if p.Cwd != "" {
		cwd = p.Cwd
	} else if p.GuestTools != nil {
		workspaceGuest := false
		for _, name := range p.GuestTools {
			if strings.HasPrefix(name, "workspace_") {
				workspaceGuest = true
				break
			}
		}
		cwd, err = s.guestPrepare(ctx, machine, workspaceGuest) // its own directory: none of the assistant's instructions, memory or skills
	} else {
		cwd, err = s.prepareSpace(ctx, machine, p.Space)
	}
	if err != nil {
		return proto.Session{}, false, err
	}
	// An effort alone with no launcher, model, route or purpose (older iOS builds
	// send their saved assistant.newEffort on every start) is not a pick: Model
	// configuration still holds, matching keepStartPick (model_pick.go).
	effort := strings.TrimSpace(p.Effort)
	if !p.TaskExecution && p.Purpose == "" && !spaceDispatchEffort && strings.TrimSpace(p.Launcher) == "" && strings.TrimSpace(p.Model) == "" &&
		strings.TrimSpace(p.Runtime) == "" && strings.TrimSpace(p.Channel) == "" {
		effort = ""
	}
	p.Launcher, p.Model = strings.TrimSpace(p.Launcher), strings.TrimSpace(p.Model)
	params := map[string]any{"cwd": cwd, "launcher": p.Launcher, "text": p.Text, "images": p.Images, "permission_mode": p.PermissionMode,
		"effort": effort, "is_main": main}
	params["model_source"] = s.startModelSource(ctx, p, main)
	if p.TaskExecution {
		params["task_execution"] = true
		if p.LegacyTaskExecution {
			params[devicewire.LegacyTaskExecution] = true
		}
	}
	if p.Public {
		params["public"] = true
	}
	if p.Origin != "" {
		params["origin"] = p.Origin // the node enforces the origin from the process's first tool call, before start answers
	}
	if p.Model != "" {
		params["model"] = p.Model // picked with the first message, as with a message (sendModel): a typed id too
	}
	if p.ServiceTier != "" {
		params["service_tier"] = p.ServiceTier // acknowledged on a new native thread before its first turn
	}
	if !p.Orchestrator.Empty() {
		if err := p.Orchestrator.Validate(); err != nil {
			return proto.Session{}, false, err
		}
		params["orchestrator"] = p.Orchestrator.Normalized()
	}
	if p.ConfigDir != "" {
		params["config_dir"] = p.ConfigDir
	}
	if p.GuestTools != nil {
		// The node starts it with no built-in tools and only these of Persona's (node/assistant_guest.go).
		params["guest"] = larkxdm.StartGuestParamFor(p.GuestLarkxDM, p.GuestGroup, p.GuestTools)
	}
	if p.NewSessionID != "" {
		params["new_session_id"] = p.NewSessionID // node/assistant_guest.go: under this id, once
	}
	if p.StartOpID != "" {
		params["op_id"] = p.StartOpID.String() // node/node.go assistant.send: beginStartOp dedupe (#23538)
	}
	// Its first message's (node/node.go assistant.send).
	if p.ClientMsgID != "" {
		params["client_msg_id"] = p.ClientMsgID
	}
	purpose := p.Purpose
	if purpose == "" {
		purpose = "assistant"
		if main {
			purpose = models.PurposeMain
		}
	}
	if p.Origin == OriginInbox {
		ctx = context.WithValue(ctx, models.InboxAssistantFitKey{}, true)
	}
	if p.Launcher != "" && !p.RequireLauncher {
		strict := p.Purpose == models.PurposeLarkAgent || p.Origin == OriginLarkAgent || p.Origin == OriginExtension
		if err := s.models().CheckStartLauncher(ctx, machine, p.Launcher, strict); err != nil {
			return proto.Session{}, false, err
		}
	}
	if p.TaskModel != nil && p.TaskExecution {
		params["launch"] = "headless"
		if err := s.models().FinishModel(ctx, purpose, params, *p.TaskModel); err != nil {
			return proto.Session{}, false, err
		}
	} else if err := s.models().ApplyModelBinding(ctx, purpose, params, p.Runtime != "" || p.Channel != ""); err != nil {
		return proto.Session{}, false, err
	}
	if params["launch"] != "headless" {
		return proto.Session{}, false, badRequest(fmt.Errorf("purpose %q requires headless launch for assistant.send", purpose))
	}
	if !p.TaskExecution && !p.RequireLauncher {
		if _, err := s.models().FinishMainChatModel(ctx, machine, purpose, params, false); err != nil {
			return proto.Session{}, false, err
		}
		// The owner's own new conversation on Model configuration's launcher: not on one already known to be at its
		// usage limit (limit_fallback.go). A launcher, model, runtime or channel picked for it stands as picked.
		if ownerStartOf(ctx) && p.GuestTools == nil && p.Space == "" && p.Launcher == "" && p.Model == "" &&
			strings.TrimSpace(p.Runtime) == "" && strings.TrimSpace(p.Channel) == "" && p.Orchestrator.Empty() {
			s.limitFallbackStartLauncher(ctx, machine, purpose, params)
		}
	}
	// Keep explicit profiles separate from the signed-in and settings defaults.
	taskOrSupervisor := p.TaskExecution || p.Origin == OriginTask || ctx.Value(supervisionStartup{}) != nil
	implicit := p.GuestTools == nil && purpose != models.PurposeAgent && p.ConfigDir == ""
	if implicit && ctx.Value(signedInProfileKey{}) != nil {
		params["config_dir"] = meetingProfile
	} else {
		implicit = implicit && s.models().WithNewConversationProfile(ctx, machine, params)
	}
	used, _ := params["launcher"].(string)
	// Settle permission_mode after model resolution so Model Configuration's permission_mode applies before falling
	// back to the assistant default / bypassPermissions, while preserving Inbox and guest safety boundaries.
	switch {
	case p.Origin == OriginInbox:
		mode, modeErr := s.inboxPermissionMode(ctx, machine, used)
		if modeErr != nil {
			return proto.Session{}, false, modeErr
		}
		params["permission_mode"] = mode
	case p.GuestTools != nil:
		params["permission_mode"] = ""
	case sessionprofile.IsRouterContext(ctx):
		mode, _, modeErr := sessionprofile.ResolveStartPermissionMode(ctx, explicitPermission)
		if modeErr != nil {
			return proto.Session{}, false, modeErr
		}
		params["permission_mode"] = mode
	default:
		mode, _ := params["permission_mode"].(string)
		if mode == "" {
			mode = cmp.Or(s.settings(ctx).DefaultPermissionMode, proto.ModeBypass)
			params["permission_mode"] = mode
		}
		if explicitPermission != "" {
			params[assistantwire.PermissionModeExplicitParam] = true
		} else if !s.startPermissionModeSupported(ctx, machine, used, mode) {
			delete(params, "permission_mode")
		} else {
			params[assistantwire.DefaultPermissionModeParam] = mode
		}
	}
	// Only implicit profiles can be omitted for a known non-Claude launcher.
	if (implicit || taskOrSupervisor) && params["config_dir"] != nil && used != "" && used != "claude" {
		if agent := s.models().LauncherAgent(models.WithUnhidden(ctx, used), machine, used); agent != "" && agent != "claude" {
			delete(params, "config_dir")
		}
	}
	if err := s.models().CheckPickedStartModel(ctx, machine, used, p.Model, params); err != nil {
		return proto.Session{}, false, err
	}
	if p.TaskExecution {
		err = s.validateTaskSelections(ctx, machine, "", params, p.PromptSelections)
	} else {
		err = s.validateSkillSelections(ctx, machine, "", params)
	}
	if err != nil {
		return proto.Session{}, false, err
	}
	startModel, _ := params["model"].(string)
	if err := checkStopLossStart(s, ctx, "", machine, used, cmp.Or(startModel, p.Model)); err != nil {
		return proto.Session{}, false, err
	}
	var res struct {
		SessionID      string `json:"session_id"`
		PermissionMode string `json:"permission_mode"`
		GuestRuntime   bool   `json:"guest_runtime"`
		CodexTitle     bool   `json:"codex_title"`
	}
	if p.GuestTools == nil {
		s.putCacheKeepalive(ctx, machine, "", main, params)
	}
	if main && p.Space == "" && p.GuestTools == nil {
		ctx = context.WithValue(ctx, supervisionStartup{}, supervisionrole.RoleMain())
	}
	if ctx.Value(appStartTimingKey{}) != nil {
		s.interactiveTurnTiming("prepare_start", used, preparing, nil)
	}
	if err := startops.BindTarget(ctx, p.StartOpID, wireids.MachineID(machine)); err != nil {
		return proto.Session{}, false, err
	}
	runtimeStart := time.Now()
	ctx, toneStart := s.tonecards().Starting(ctx, p.NewSessionID) // its first message's tone card, for the id it gets
	send := func() error { return s.call(ctx, machine, DeviceAssistantSend, params, &res) }
	if taskOrSupervisor {
		err = send()
		if implicit && (nodeOutdated(err) || profileRefused(err)) {
			delete(params, "config_dir")
			err = send()
		}
	} else {
		err = startops.Dispatch(ctx, params, implicit, send)
		if err == nil && res.SessionID == "" && p.GuestTools == nil {
			err = errors.New("assistant.send returned no session_id")
		}
	}
	s.tonecards().Started(toneStart, res.SessionID) // "" when it failed
	s.origins.holds.Answered(p.NewSessionID, callerror.StartNotSent(err))
	if ctx.Value(appStartTimingKey{}) != nil {
		s.interactiveTurnTiming("start_runtime", used, runtimeStart, err)
	}
	s.readiness().StartRefused(ctx, machine, used, err) // Claude Code or the launcher missing: the readiness's claude step
	if err != nil {
		s.models().NoteAssistantSignInRefusal(ctx, machine, used, params, err)
		if d, ok := s.device(ctx, machine); ok {
			err = apierr.OnMachine(err, d.Name) // claude_missing on a sample user's MacBook (docs/assistant/onboarding.md 4.6)
		}
		return proto.Session{}, false, err
	}
	requestedMode, _ := params["permission_mode"].(string)
	finalMode := cmp.Or(res.PermissionMode, requestedMode)
	sess := proto.Session{SessionID: res.SessionID, Cwd: cwd, Status: proto.StatusWorking, Launcher: used, PermissionMode: finalMode,
		Effort: effort, StartedByPersona: true, UpdatedAt: time.Now().UTC()}
	sess.MachineID, sess.Assistant, sess.State, sess.Space = machine, true, proto.StateWorking, p.Space
	if strings.TrimSpace(p.Text) == "" && len(p.Images) == 0 {
		sess.Status, sess.State = proto.StatusIdle, proto.StateIdle
	}
	if p.Human && (p.Origin == "" || p.Origin == OriginUser) && strings.TrimSpace(p.Text) != "" {
		s.humanSent.noteForReply(sess.SessionID, firstReplySendID, p.Text)
	}
	s.autonomyEngine().RecordSessionTaintFromParams(s.canonical(machine), sess.SessionID, params, time.Now())
	models.SetStartModel(&sess, params)
	started = true
	if externalSpacePick != nil {
		sess.ModelPick = externalSpacePick.ProtoPick()
	} else if (p.Runtime != "" || p.Channel != "") && p.GuestTools == nil && !p.TaskExecution {
		s.models().KeepStartRoutePick(ctx, &sess, p.Runtime, p.Channel, p.Model, p.Effort)
	}
	if startup := ctx.Value(supervisionStartup{}); startup != nil && sess.SessionID != "" {
		if role, ok := startup.(supervisionrole.Role); ok {
			// The node has accepted both the compact policy and this id. Record that exact baseline before any follow-up
			// can find the new process working; a pre-id record could not identify the process it belonged to.
			if err := s.recordAcceptedSupervisionRole(context.WithoutCancel(ctx), machine, sess.SessionID, role); err != nil {
				s.logf("record accepted assistant supervision role: %v", err)
			}
		}
	}
	if res.CodexTitle && p.GuestTools == nil && !p.Untitled && sess.SessionID != "" {
		sess.Agent = "codex"
		if main {
			s.agentNaming().NameCodex(sess, mainTitle)
		}
	}
	return sess, res.GuestRuntime, nil
}

// inboxPermissionMode reads only the AI twin's own record. Plan, unknown values and modes the resolved launcher cannot
// run return to default: Plan rejects the Persona MCP calls that investigation and inbox_suggest require before their
// allowlist runs, and an unknown value must be normalized before the node's generic mode validation.
func (s *Service) inboxPermissionMode(ctx context.Context, machine, used string) (string, error) {
	record, err := s.models().ModelRecord(ctx, models.PurposeAgent)
	if err != nil {
		return "", i18n.Err("assistant-models.err_read_config", i18n.Args{"error": err.Error()})
	}
	mode := cmp.Or(record.Binding.PermissionMode, proto.ModeDefault)
	if mode == proto.ModePlan || !slices.Contains(proto.PermissionModes, mode) ||
		!s.startPurposePermissionModeSupported(ctx, machine, used, models.PurposeAgent, mode) {
		mode = proto.ModeDefault
	}
	return mode, nil
}

// putInboxPermissionMode replaces any caller-supplied value with the manager's own AI-twin decision. The separate wire
// field lets a new node distinguish this choice from an older manager's caller-controlled permission_mode.
func (s *Service) putInboxPermissionMode(ctx context.Context, machine, session string, params map[string]any, origin string, originKnown bool) error {
	delete(params, assistantwire.InboxPermissionModeParam)
	if !originKnown || origin != OriginInbox {
		return nil
	}
	used, _ := params["launcher"].(string)
	if used == "" {
		if c, ok := s.session(ctx, machine, session); ok {
			used = c.Launcher
		}
	}
	mode, err := s.inboxPermissionMode(ctx, machine, used)
	if err != nil {
		return err
	}
	params[assistantwire.InboxPermissionModeParam] = mode
	return nil
}

// startPermissionModeSupported checks an inherited or saved mode against the launcher the start finally runs on.
// Unknown launchers keep the existing behavior: the node validates the start rather than the manager guessing a type.
func (s *Service) startPermissionModeSupported(ctx context.Context, machine, used, mode string) bool {
	return s.startPurposePermissionModeSupported(ctx, machine, used, "assistant", mode)
}

func (s *Service) startPurposePermissionModeSupported(ctx context.Context, machine, used, purpose, mode string) bool {
	if used == "" || used == "claude" {
		return true
	}
	if l, ok := s.models().TargetMachineLauncher(ctx, machine, used); ok {
		return models.PermissionModeSupportedForPurpose(purpose, cmp.Or(l.AgentType, l.Agent), l.PermissionModes, mode)
	}
	if agent := s.models().LauncherAgent(models.WithUnhidden(ctx, used), machine, used); agent != "" {
		return models.PermissionModeSupportedForPurpose(purpose, agent, 0, mode)
	}
	return true
}

// start is assistant.start's core entry: on p.MachineID ("" the assistant's machine), or the main conversation.
func (s *Service) start(ctx context.Context, p StartParams) (proto.Session, error) {
	if err := startops.ValidateStart("", p.Space, "", p.Main, p.GuestTools != nil, nil, nil, nil); err != nil {
		return proto.Session{}, badRequest(err)
	}
	if p.Space == SpaceHealth && !s.healthOn() {
		return proto.Session{}, badRequest(errHealthDisabled)
	}
	if p.Main {
		return s.startMain(ctx, p)
	}
	return s.startConversationOn(ctx, p, false)
}

func (s *Service) beginPageRoutineStart(ctx context.Context, machine string, p StartParams, main bool) string {
	if p.Origin != OriginTask {
		return ""
	}
	source := s.startModelSource(ctx, p, main)
	return s.pageRoutine().Begin(ctx, machine, source.Routine, p.OriginRef, p.NewSessionID)
}

func (s *Service) startConversationOn(ctx context.Context, p StartParams, main bool) (sess proto.Session, err error) {
	if p.Space == SpaceHealth && !s.healthOn() {
		return proto.Session{}, badRequest(errHealthDisabled)
	}
	spec, err := sessionprofile.ValidateStart(p.SessionProfile, p.SystemPrompt, main, p.GuestTools != nil, p.Task, p.Space)
	if err != nil {
		return proto.Session{}, badRequest(err)
	}
	machine := p.MachineID
	if machine == "" {
		machine = s.settings(ctx).MachineID
		if machine == "" {
			return proto.Session{}, s.missingAssistantMachine(ctx)
		}
	}
	if p.DMVisitor != "" { // a visitor's: noted under the id it is given before its computer is asked (and call keeps it), or not started
		p.NewSessionID, ctx = cmp.Or(p.NewSessionID, newGuestSessionID()), requestrole.WithVisitor(ctx, p.DMVisitor)
		s.origins.holds.Begin(p.NewSessionID) // a start known not to have reached its computer takes the note back
		defer func() { s.originRelease(context.WithoutCancel(ctx), p.NewSessionID) }()
		if err = s.noteOrigin(ctx, p.NewSessionID, convOrigin{MachineID: machine, Origin: p.Origin, Ref: p.OriginRef, Visitor: p.Visitor, DM: p.DMVisitor}); err != nil {
			return proto.Session{}, larkxdm.RecordsUnavailable(err)
		}
	}
	// MCP discovery and the first assistant.context can arrive before assistant.send returns its session ID.
	// Keep the manager's authorization and in-flight start space until origin and space are recorded.
	var finishProfile func(string, string, error) error
	p.NewSessionID, finishProfile, err = s.startingAssistants.Profiles().PrepareStart(ctx, s.store(), s.canonical(machine), p.NewSessionID, p.StartOpID.String(), spec, newGuestSessionID)
	if err != nil {
		return proto.Session{}, err
	}
	defer func() {
		err = sessionprofile.JoinFinishError(err, finishProfile(s.canonical(sess.MachineID), sess.SessionID, err))
	}()
	origin := convOrigin{MachineID: machine, Origin: firstNonEmpty(p.Origin, OriginUser), Ref: p.OriginRef, Ext: p.OpenedBy, Visitor: p.Visitor, DM: p.DMVisitor}
	ownerStart := origin.Origin == OriginUser && origin.Ext == "" && p.GuestTools == nil && !origin.Visitor && origin.DM == ""
	catalog := sessionauth.NewStartCatalog(p.Space, origin.Origin, ownerStart, outwardOrigin(&origin) || origin.DM != "")
	defer s.startingAssistants.Begin(s.canonical(machine), p.NewSessionID, catalog)()
	defer s.startingAssistants.Profiles().BeginStart(s.canonical(machine), p.NewSessionID, spec)()
	ctx = sessionprofile.WithStartSpec(ctx, spec)
	pendingPageStart := s.beginPageRoutineStart(ctx, machine, p, main)
	defer func() { s.pageRoutine().Finish(ctx, pendingPageStart, err) }()
	if p.Origin == OriginAside { // a runtime side picks its id before originSet can hold it (aside_policy.go)
		defer s.startingAssistants.BeginAside(s.canonical(machine), p.OriginRef)()
	}
	guestID := ""
	guestAdopted := false
	if p.GuestTools != nil {
		p.NewSessionID = cmp.Or(p.NewSessionID, newGuestSessionID())
		guestID = p.NewSessionID
		// The conversation's MCP server can discover its tools before assistant.send returns. Register the guest's
		// restriction first, as roomCreate does, so that first discovery is the declared list rather than an empty one.
		if p.GuestHandoff != "" {
			err = s.guestSetHandoff(ctx, machine, guestID, p.GuestHandoff, p.GuestTools)
		} else if p.GuestGroup != "" {
			err = s.guestSetGroup(ctx, machine, guestID, p.GuestGroup, p.GuestTools)
		} else if p.GuestLarkxDM != "" {
			err = larkxdm.RegisterGuest(ctx, s.meetingSession(), machine, guestID, p.GuestLarkxDM, p.GuestTools)
		} else {
			err = s.guestSet(ctx, machine, guestID, p.GuestTools)
		}
		if err != nil {
			return proto.Session{}, err
		}
		defer func() {
			if sess.SessionID != guestID && !guestAdopted {
				if err := s.guestDrop(context.WithoutCancel(ctx), guestID); err != nil {
					s.logf("assistant: forget an unstarted guest conversation %s: %v", short(guestID), err)
				}
			}
		}()
	}
	if p.NewSessionID != "" {
		s.setConversationOriginDevice(p.NewSessionID, string(p.OriginDeviceID))
		defer func() {
			if sess.SessionID != p.NewSessionID {
				s.clearConversationOriginDevice(p.NewSessionID)
			}
		}()
	}
	var guestRuntime bool
	sess, guestRuntime, err = s.startOnResult(ctx, machine, p, main)
	if errors.Is(err, ErrNoDevice) && p.MachineID == "" {
		return proto.Session{}, s.missingAssistantMachine(ctx)
	}
	if err != nil {
		return sess, err
	}
	if guestID != "" && sess.SessionID != guestID {
		if !guestRuntime || sess.SessionID == "" {
			return sess, larkxdm.GuestUnbound(p.GuestLarkxDM, nil)
		}
		// A verified guest-isolated runtime uses its own runtime-prefixed session ID; mirror guest ownership onto
		// it and keep the placeholder mapping so node-side MCP callbacks continue resolving (#20011).
		if err := s.guestAdoptRuntime(ctx, machine, guestID, sess.SessionID); err != nil {
			return sess, larkxdm.GuestUnbound(p.GuestLarkxDM, err)
		}
		guestAdopted = true
	}
	sess.Origin, sess.OriginRef, sess.OpenedBy, origin.MachineID = origin.Origin, origin.Ref, origin.Ext, sess.MachineID
	if err = s.pageRoutine().Bind(ctx, pendingPageStart, sess.MachineID, sess.SessionID); err != nil {
		return sess, err
	}
	if err = s.noteOrigin(ctx, sess.SessionID, origin); err != nil && p.DMVisitor != "" {
		return sess, larkxdm.RecordsUnavailable(err) // a visitor's is noted theirs, or its start fails
	}
	if err = finishProfile(s.canonical(sess.MachineID), sess.SessionID, nil); err != nil {
		return sess, err
	}
	// Its space, for when no computer lists it (conversation_space.go).
	s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: sess.MachineID, SessionID: sess.SessionID, Space: p.Space}})
	s.setConversationOriginDevice(sess.SessionID, string(p.OriginDeviceID))
	return sess, nil
}

// startRuns reports the agent, engine and whether the session ID could escape visitor attribution.
func (s *Service) startRuns(ctx context.Context, machine, launcher string) (string, string, bool) {
	m, _ := s.device(ctx, machine)
	nodes, announces := s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	old := announces && s.devs.Has(machine) && !nodes.NodeAnnounced(machine, nodeproto.StartSessionID)
	old = old || launcher == "codex" && !s.nodeAnnounced(machine, nodeproto.VisitorCodex)
	return s.models().VisitorStartLauncher(ctx, machine, launcher, m.Engine, old, announces && nodes.NodeAnnounced(machine, nodeproto.VisitorPiStart),
		announces && nodes.NodeAnnounced(machine, nodeproto.VisitorBinding), func(capability string) bool { return announces && nodes.NodeAnnounced(machine, capability) })
}

// startConversation starts a new conversation of the assistant's own (the background supervisor's, a scheduled task's,
// conversation_new's). Nobody is in front of it to sign in, so it starts signed in as a meeting's do (startSignedIn):
// in the profile the assistant's conversations had, not a new private one with no login in it (#6015).
func (s *Service) startConversation(ctx context.Context, p startParams) (proto.Session, error) {
	if p.modelSource.Role != "" {
		ctx = context.WithValue(ctx, modelSourceKey{}, p.modelSource.Safe())
	}
	return s.startSignedIn(ctx, StartParams{Text: prompts.MessageSourceText(p.Text, p.Source), PermissionMode: p.PermissionMode, Purpose: p.Purpose, Space: p.Space,
		Origin: p.Origin, OriginRef: p.OriginRef, MachineID: p.MachineID, Cwd: p.Cwd, TaskExecution: p.TaskExecution,
		LegacyTaskExecution: p.LegacyTaskExecution, PromptSelections: p.PromptSelections, TaskModel: p.TaskModel, NewSessionID: p.NewSessionID, Visitor: p.Visitor, DMVisitor: p.DMVisitor})
}

// Start is assistant.start: a conversation one of the hub's features starts (the inbox's AI twin), or the channels'
// (the lark module's message.go, channels_plugin.go). It is named after its first turn like the app's, unless it is untitled.
func (s *Service) Start(ctx context.Context, p StartParams) (proto.Session, error) {
	return s.startUserWith(ctx, p, s.start)
}

func (s *Service) startUserWith(ctx context.Context, p StartParams, start func(context.Context, StartParams) (proto.Session, error)) (proto.Session, error) {
	if p.Task {
		return taskapp.StartConversation(ctx, taskConversationHost{s}, p, start)
	}
	if p.Origin == "" || p.Origin == OriginUser {
		p.Text = prompts.ProtectUserMessage(p.Text)
	}
	// The first message gets no client_msg_id of the manager's own (#5200): the node would tag its line with it, and the
	// iPhone app, which matches its pending bubble by the id a line carries, would show the message twice. An Always
	// rule still needs a vouched client_msg_id. Missing-reply recovery can also use the vouched start in startOn.
	sess, err := start(ctx, p)
	if err != nil {
		return proto.Session{}, err
	}
	if !p.Untitled {
		if sess.Agent == "codex" && !p.Main && (p.Origin == "" || p.Origin == OriginUser) && p.GuestTools == nil {
			space := runSpace(sess)
			text, _ := titleMessageExcerpts(p.Text, 0)
			native := s.agentNaming().NewCodexTitle(sess, text, len(p.Images) > 0, p.Public, func() bool { return s.cachedSpaceBlocked(space) })
			s.insertTitle(context.Background(), sess.SessionID, &convTitle{MachineID: sess.MachineID, By: titlePending, Started: time.Now().UTC(), codex: native})
		} else {
			s.titleNew(sess.MachineID, sess.SessionID, time.Now())
		}
	}
	return sess, nil
}

// ---- the main conversation ----

// mainHandoffKey is the setting with what the old main conversation left, until the next one takes it.
const mainHandoffKey = "assistant.main_handoff"

// maxFormerMains is how many earlier main conversations the assistant's machine keeps listing however quiet.
const maxFormerMains = 10

// mainHandoff is what a replaced main conversation left for the next one (node assistant.handoff).
type mainHandoff struct {
	From      string    `json:"from"`
	MachineID string    `json:"machine_id"`
	Until     time.Time `json:"until"`
	// For: the new main conversation it waits in, started without a message (Android starts it empty, then sends).
	// A cleared external choice reserves this ID before its start, so retries cannot create another conversation.
	For               string                     `json:"for,omitempty"`
	FromEngine        string                     `json:"from_engine,omitempty"`
	NativeSessionID   string                     `json:"native_session_id,omitempty"`
	TranscriptPath    string                     `json:"transcript_path,omitempty"`
	FromLauncher      string                     `json:"from_launcher,omitempty"`
	FromModel         string                     `json:"from_model,omitempty"`
	Summary           string                     `json:"summary,omitempty"`
	SummarySource     proto.HandoffSummarySource `json:"summary_source,omitempty"`
	SummaryFallback   string                     `json:"summary_fallback,omitempty"`
	OpenTodos         string                     `json:"open_todos,omitempty"`
	WorkflowProtocols string                     `json:"workflow_protocols,omitempty"`
	Partial           bool                       `json:"partial,omitempty"`
	Recent            []struct {
		Role string `json:"role"`
		Text string `json:"text"`
	} `json:"recent,omitempty"`
	Older []prompts.EngineHandoffTranscript `json:"older,omitempty"`
	// Pick: model pick of a cleared main conversation (model_pick.go); nil for newMain.
	Pick *models.ModelPick `json:"pick,omitempty"`
}

// mainBook holds the main conversation still while it changes, the handoff with no database, and start op receipts.
type mainBook struct {
	mu        sync.Mutex
	handoff   mainHandoff
	execution mainExecutionBook
	startOps  startops.Deduper
}

func (s *Service) loadHandoff(ctx context.Context) mainHandoff {
	h, _ := s.readHandoff(ctx)
	return h
}

func (s *Service) readHandoff(ctx context.Context) (mainHandoff, error) {
	if st := s.store(); st != nil {
		var h mainHandoff
		if _, err := st.Setting(ctx, mainHandoffKey, &h); err != nil {
			return mainHandoff{}, err
		}
		// A previously prepared handoff can contain verbatim turns. Deleting its
		// source must not replay them into the next main conversation.
		if h.From != "" && s.conversationAvailable(ctx, h.MachineID, h.From) != nil {
			return mainHandoff{Pick: h.Pick}, nil
		}
		return boundLogicalHandoff(h, true), nil
	}
	return boundLogicalHandoff(s.main.handoff, true), nil
}

func (s *Service) saveHandoff(ctx context.Context, h mainHandoff) error {
	if st := s.store(); st != nil {
		return st.PutSetting(ctx, mainHandoffKey, h)
	}
	s.main.handoff = h
	return nil
}

// startMain starts a new main conversation with the user's first message: what the old one left goes before it
// (prompts/assistant/main_handoff), once. Started without a message, it waits for the first one sent to it.
func (s *Service) startMain(ctx context.Context, p StartParams) (proto.Session, error) {
	s.main.mu.Lock()
	defer s.main.mu.Unlock()
	return s.startMainLocked(ctx, p)
}

// A durable start reserves its own selection without moving the route. Bind
// it to the old route too, in case an older writer preserves unknown fields.
func (v Settings) mainStamp(seed string) string {
	stamp, _ := startops.Digest([3]string{v.Main, v.MainMachineID, seed})
	return stamp
}

func (s *Service) commitMain(ctx context.Context, sess proto.Session, op proto.StartOpID, version string, external bool) error {
	_, err := s.updateSettings(ctx, func(v *Settings) error {
		if op != "" && v.MainSelection != v.mainStamp(op.String()) ||
			op == "" && version != v.mainStamp(v.MainSelection) {
			return assistantsettings.ErrProfileConflict
		}
		*v = s.profileDefaults(ctx, *v)
		if v.Main != "" && v.Main != sess.SessionID {
			if external {
				return i18n.Err("external-adapter.scope_required")
			}
			v.MainRotatedFrom = nil
		}
		v.Main, v.MainMachineID = sess.SessionID, sess.MachineID
		return nil
	})
	return err
}

// handoffMain keeps its name in the root: archguard's start paths opt it out by that name.
func (s *Service) handoffMain(ctx context.Context) (string, error) {
	if main := s.settings(ctx).Main; main != "" {
		return main, nil
	}
	s.main.mu.Lock()
	defer s.main.mu.Unlock()
	if main := s.settings(ctx).Main; main != "" {
		return main, nil
	}
	// Reserve the main chat on a fresh installation without sending a turn to its model.
	if _, err := s.startMainLocked(ctx, StartParams{}); err != nil {
		return "", err
	}
	if main := s.settings(ctx).Main; main != "" {
		return main, nil
	}
	return "", errors.New("main conversation was not saved")
}

func (s *Service) startMainLocked(ctx context.Context, p StartParams) (proto.Session, error) {
	before, ok := s.savedSettings(ctx)
	if !ok {
		return proto.Session{}, errAssistantSettingsUnread
	}
	version := before.mainStamp(before.MainSelection)
	if expected, queued := ctx.Value(queuedMainVersion{}).(string); queued && expected != version {
		return proto.Session{}, i18n.Err("assistant-start.main_changed")
	}
	handoff, err := s.readHandoff(ctx)
	if err != nil {
		return proto.Session{}, err // an unreadable carried choice is not permission to fall back
	}
	empty := strings.TrimSpace(p.Text) == "" && len(p.Images) == 0
	if handoff.From != "" && !empty {
		cfg := s.effective(ctx, s.settings(ctx))
		launcher := cmp.Or(p.Launcher, cfg.Launcher)
		p.Text = s.renderHandoff(ctx, handoff, p.Text, s.models().LauncherAgent(ctx, cfg.MachineID, launcher))
	}
	p.MachineID, p.Purpose, p.Main = "", "", false
	p.Origin, p.OriginRef, p.OpenedBy = OriginUser, "", "" // the main conversation is the user's, whatever channel opened it
	// A cleared main conversation's pick, unless this start names its own launcher or model.
	carried := handoff.Pick
	if carried != nil && (p.Launcher != "" || p.Model != "" || strings.TrimSpace(p.Runtime) != "" || strings.TrimSpace(p.Channel) != "") {
		carried = nil
	}
	if carried != nil && p.ServiceTier != "" && p.Launcher == "" && p.Model == "" {
		// An unnamed tier can belong only to the client's displayed default, not to this carried setup it did not show.
		p.ServiceTier = ""
	}
	externalCarried := carried != nil && proto.IsExternalLauncher(carried.Launcher)
	if carried != nil {
		if externalCarried {
			ctx, p, handoff, err = s.prepareExternalMain(ctx, p, handoff)
			if err != nil {
				return proto.Session{}, models.RefusePick(http.StatusBadRequest, err)
			}
		} else if err := s.models().ModelPickRefusal(ctx, s.settings(ctx).MachineID, carried.Launcher, s.models().RequestCtxLang(ctx), true); err != nil {
			// Ordinary carried picks keep the existing one-refusal behavior. An external choice is retained for retry.
			s.dropCarriedPick(ctx, handoff)
			if !models.StoredPickRefused(err) {
				err = models.RefusePick(http.StatusBadRequest, err) // it can't run assistant chats
			}
			return proto.Session{}, err
		}
		p.Launcher, p.Model, p.Effort = carried.Launcher, carried.Model, carried.Effort
	}
	if p.StartOpID != "" {
		if _, err := s.updateSettings(ctx, func(v *Settings) error {
			if v.mainStamp(v.MainSelection) != version {
				return assistantsettings.ErrProfileConflict
			}
			v.MainSelection = v.mainStamp(p.StartOpID.String())
			return nil
		}); err != nil {
			return proto.Session{}, err
		}
	}
	// Pre-inherit overrides before the first send; Always grants stay post-start. External main picks already reserve p.NewSessionID in prepareExternalMain; only an empty id is minted (#41213).
	from := handoff.From
	if from == "" && len(before.Former) > 0 {
		from = before.Former[0].SessionID
	}
	if from != "" {
		p.NewSessionID = cmp.Or(p.NewSessionID, newGuestSessionID())
		if s.mainAlwaysCopyAllowed(context.WithoutCancel(ctx), from, p.NewSessionID) {
			_ = s.models().InheritCompactWindowOverrides(context.WithoutCancel(ctx), from, p.NewSessionID)
		}
	}
	sess, err := s.startConversationOn(ctx, p, true)
	if err != nil {
		var refused *models.PickError
		if carried != nil && !externalCarried && errors.As(err, &refused) {
			s.dropCarriedPick(ctx, handoff) // its model can't reach that launcher's agent (pickedModelRefusal)
		}
		return proto.Session{}, err
	}
	if externalCarried {
		kept, persisted := s.models().ModelPickOf(ctx, sess.MachineID, sess.SessionID)
		if sess.SessionID != p.NewSessionID || !persisted || kept != *carried ||
			!s.externalMainStartScope(ctx, sess.MachineID, sess.SessionID, *carried) {
			return proto.Session{}, models.RefusePick(http.StatusBadRequest, i18n.Err("external-adapter.scope_required"))
		}
		sess.ModelPick = carried.ProtoPick() // persisted before the node was called
	} else if carried != nil {
		s.models().KeepStartPick(ctx, &sess, carried.Launcher, carried.Model, carried.Effort, carried.Runtime, carried.Channel, false)
	}
	if err := s.commitMain(ctx, sess, p.StartOpID, version, externalCarried); err != nil {
		if externalCarried && !errors.Is(err, assistantsettings.ErrProfileConflict) {
			return proto.Session{}, err
		}
		s.logf("assistant: save main: %v", err)
		return sess, nil // no handoff consumption or transfer for a superseded start
	}
	if handoff.From != "" || handoff.Pick != nil {
		next := mainHandoff{} // used
		if empty && handoff.From != "" {
			next, next.For, next.Pick = handoff, sess.SessionID, nil
		}
		if err := s.saveHandoff(ctx, next); err != nil {
			s.logf("assistant: what the old main conversation left: %v", err)
		}
	}
	s.settingsChanged(ctx)
	if handoff.From != "" {
		s.handOverMainTasks(context.WithoutCancel(ctx), handoff.From, sess.SessionID) // its open tasks follow (main_handover.go)
	} else {
		s.handOverFormerMainTasks(context.WithoutCancel(ctx)) // after /clear: the old main is Former, handoff.From empty
	}
	if from != "" && from != sess.SessionID {
		s.handOverMainAlways(context.WithoutCancel(ctx), from, sess.SessionID) // grants follow once (#16158); overrides already inherited early
	}
	return sess, nil
}

// dropCarriedPick saves h, what a main conversation left, without the pick a /clear carried (clearMain): it can't run,
// or New main chat starts on the default. The caller holds s.main.mu.
func (s *Service) dropCarriedPick(ctx context.Context, h mainHandoff) {
	h.Pick = nil
	if err := s.saveHandoff(ctx, h); err != nil {
		s.logf("assistant: drop the cleared main conversation's model pick: %v", err)
	}
}

// newMain puts the main conversation away: what it left is kept for the next one (carry), it is no longer the main
// one, renamed and archived. The next message to the main conversation starts a new one (startMain). It answers the
// old conversation's id ("" when there was none) and whether anything of it is carried over.
func (s *Service) newMain(ctx context.Context, carry bool, expect string) (string, bool, error) {
	return s.replaceMain(ctx, carry, expect, nil)
}

// replaceMain is the common New main chat cutover. Maintenance supplies an already read summary and rechecks
// eligibility here, under the same lock as manual replacement, clearing and starting a main conversation.
func (s *Service) replaceMain(ctx context.Context, carry bool, expect string, rotation *idleMainRotation) (string, bool, error) {
	if rotation == nil {
		s.main.mu.Lock()
	} else if !s.main.mu.TryLock() {
		return "", false, &rpc.Error{Code: "busy", Message: i18n.T(s.lang(ctx), "assistant-start.main_busy")}
	}
	defer s.main.mu.Unlock()
	cfg := s.settings(ctx)
	old := cfg.Main
	if expect != "" && expect != old {
		return "", false, &rpc.Error{Code: "main_changed", Message: i18n.T(s.lang(ctx), "assistant-start.main_changed")}
	}
	if old == "" {
		if h := s.loadHandoff(ctx); h.Pick != nil { // after /clear: the next one starts fresh, on the default
			s.dropCarriedPick(ctx, h)
		}
		return "", false, nil
	}
	if rotation != nil {
		ref := rotation.ref
		if !isMainSession(cfg, ref.MachineID, ref.SessionID) {
			return "", false, &rpc.Error{Code: "main_changed", Message: i18n.T(s.lang(ctx), "assistant-start.main_changed")}
		}
		row, idle := s.idleRotationSession(ctx, ref, rotation.checkAt, rotation.policy.minutes)
		if !idle || idleAutoRotateOf(cfg) != rotation.policy || row.Rev != rotation.row.Rev ||
			!row.UpdatedAt.Equal(rotation.row.UpdatedAt) || !s.conversationGuard.reserveRotation(rotation.watch) {
			return "", false, &rpc.Error{Code: "busy", Message: i18n.T(s.lang(ctx), "assistant-start.main_busy")}
		}
		rotation.handoff.Until = time.Now().UTC()
		if err := s.putAwayIdleMain(ctx, rotation); err != nil {
			return "", false, err
		}
		return old, rotation.handoff.Summary != "" || len(rotation.handoff.Recent) > 0, nil
	}
	machine, c, found := s.findSession(ctx, old, cfg.mainRouteMachine())
	if found && (c.Status == proto.StatusWorking || (c.Compaction != nil && c.Compaction.State == proto.CompactionRunning)) {
		return "", false, &rpc.Error{Code: "busy", Message: i18n.T(s.lang(ctx), "assistant-start.main_busy")}
	}
	if !found {
		machine = cfg.mainRouteMachine()
	}
	now := time.Now().UTC()
	handoff := mainHandoff{From: old, MachineID: machine, Until: now}
	if carry && (found || s.historyKnown(ctx, machine, old)) {
		var err error
		handoff, err = s.prepareMainHandoff(ctx, machine, old)
		handoff.Until = now
		if err != nil {
			s.logf("assistant: what the main conversation left: %v", err)
		}
	}
	if err := s.saveHandoff(ctx, handoff); err != nil {
		return "", false, err
	}
	if err := s.putAwayMain(ctx, machine, old, now); err != nil {
		return "", false, err
	}
	carried := handoff.Summary != "" || len(handoff.Recent) > 0
	s.logf("assistant: main conversation %s put away (carried over: %v)", short(old), carried)
	return old, carried, nil
}

// prepareMainHandoff reads what the next main conversation carries over from old: the summary and the recent messages,
// those of the background rounds left out while assistant.main_handoff_skips_background is on.
func (s *Service) prepareMainHandoff(ctx context.Context, machine, old string) (mainHandoff, error) {
	read, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var handoff mainHandoff
	params := map[string]any{"session_id": old}
	if s.settings(ctx).MainHandoffSkipsBackground {
		// a node from before it ignores the flag and hands over every round, as before
		params["skip_background"] = true
	}
	err := s.call(read, machine, DeviceAssistantHandoff, params, &handoff)
	handoff.From, handoff.MachineID = old, machine
	return boundLogicalHandoff(handoff, true), err
}

// clearMain clears the main conversation's context in place (the apps' "Clear context" and /clear, as Cindy's /clear
// does): it is put away as newMain puts it, with no summary carried over, then its process is closed whether it works or
// not (a turn stops, and nothing it ran in the background starts another turn there) and a question it waits on is
// taken back. What an earlier newMain left for the next conversation is dropped too, so the next message to the main
// conversation starts a new one with a fresh context (startMain): no --resume, no handoff. Its model pick goes with it
// (mainHandoff.Pick): the context is cleared, not the model the user picked. Nothing is deleted, and the work it handed
// out (tasks, their Agents) goes on. It answers the old conversation's id ("" when there was none).
func (s *Service) clearMain(ctx context.Context, expect string) (string, error) {
	// past the checks it goes through as one change, even when the app stops waiting for the answer
	ctx = context.WithoutCancel(ctx)
	old, machine, c, found, err := s.clearMainLocked(ctx, expect)
	if err != nil || old == "" {
		return old, err
	}
	// after the lock: the node may be slow, and every message to the main conversation waits on that lock
	if found {
		s.closeMain(ctx, machine, c)
	}
	s.logf("assistant: main conversation %s cleared", short(old))
	return old, nil
}

// clearMainLocked is clearMain's change under s.main.mu: the check, the handoff dropped and the conversation put away.
func (s *Service) clearMainLocked(ctx context.Context, expect string) (old, machine string, c proto.Session, found bool, err error) {
	s.main.mu.Lock()
	defer s.main.mu.Unlock()
	cfg := s.settings(ctx)
	old = cfg.Main
	if expect != "" && expect != old {
		return "", "", c, false, &rpc.Error{Code: "main_changed", Message: i18n.T(s.lang(ctx), "assistant-start.main_changed")}
	}
	cleared := mainHandoff{}
	if old == "" {
		h, readErr := s.readHandoff(ctx)
		if readErr != nil {
			return "", "", c, false, readErr
		}
		cleared.Pick = h.Pick // cleared again before a new one started: the pick still waits for it
		if h.Pick != nil && proto.IsExternalLauncher(h.Pick.Launcher) {
			cleared.For = h.For // a failed external start keeps its manager-reserved ID
		}
	} else if p, ok := s.models().ModelPickOf(ctx, cfg.mainRouteMachine(), old); ok {
		cleared.Pick = &p // the context is cleared, not the model the user picked for the main conversation
	}
	if err := s.saveHandoff(ctx, cleared); err != nil {
		return "", "", c, false, err
	}
	if old == "" {
		if cfg.MainRotatedFrom != nil || cfg.MainSelection != "" {
			_, err := s.updateSettingsSaveChecked(ctx, func(v *Settings) error { v.MainRotatedFrom = nil; return nil }, profileEditOptions{selectMain: true})
			if err != nil {
				return "", "", c, false, err
			}
			s.settingsChanged(ctx)
		}
		return "", "", c, false, nil
	}
	machine, c, found = s.findSession(ctx, old, cfg.mainRouteMachine())
	if !found {
		machine = cfg.mainRouteMachine()
	}
	if database, ok := s.store().(*db.DB); ok {
		_, _ = database.PauseConversationShares(context.WithoutCancel(ctx), machine, old, "conversation_cleared")
	}
	if err := s.putAwayMain(ctx, machine, old, time.Now().UTC()); err != nil {
		return "", "", c, false, err
	}
	return old, machine, c, found, nil
}

// closeMain ends the main conversation's process once clearMain has put it away: its turn stops as with the Stop
// button, and a waiting question or delete confirmation is taken back. Only Persona's own headless process is closed:
// a terminal session is the user's, and the node's session.close would close that terminal. Unlike the Stop button it
// does not stop a Feishu request the conversation reports on (UserStopped): that would interrupt the Agents working on
// the tasks it handed out, which a clear leaves running. A failure is only logged: an offline machine runs no turn.
func (s *Service) closeMain(ctx context.Context, machine string, c proto.Session) {
	s.withdrawWaitingCards(c.SessionID)
	if c.PaneID != "" {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.call(cctx, machine, "session.close", map[string]any{"session_id": c.SessionID}, nil); err != nil {
		s.logf("assistant: close the main conversation %s: %v", short(c.SessionID), err)
	}
}

// putAwayMain makes old no longer the main conversation: first among the former ones (its machine keeps listing it),
// renamed "旧主对话 · 至 M月D日" by the user's hand (autonaming leaves it) and archived; sending to it again brings it back
// (unarchiveOnSend). The caller holds s.main.mu.
func (s *Service) putAwayMain(ctx context.Context, machine, old string, now time.Time) error {
	if _, err := s.updateSettings(ctx, func(v *Settings) error {
		*v = s.profileDefaults(ctx, *v)
		markMainAway(v, machine, old, now)
		v.MainRotatedFrom = nil
		return nil
	}); err != nil {
		return err
	}
	s.renameFormerMain(ctx, machine, old, now)
	if _, err := s.setArchived(ctx, machine, old, true, titleByUser); err != nil {
		s.logf("assistant: archive the old main conversation %s: %v", short(old), err)
	}
	s.settingsChanged(ctx)
	return nil
}

func markMainAway(v *Settings, machine, old string, now time.Time) {
	v.Main, v.MainMachineID = "", ""
	former := []FormerMain{{MachineID: machine, SessionID: old, Until: now}}
	for _, f := range v.Former {
		if f.SessionID != old && len(former) < maxFormerMains {
			former = append(former, f)
		}
	}
	v.Former = former
}

func (s *Service) renameFormerMain(ctx context.Context, machine, old string, now time.Time) {
	local := now.In(s.location(ctx))
	s.titleSet(machine, old, fmt.Sprintf("旧主对话 · 至 %d月%d日", local.Month(), local.Day()), titleByUser)
}

// findSession is the session id on the machine preferred, else on any machine (false when none lists it).
func (s *Service) findSession(ctx context.Context, id, preferred string) (string, proto.Session, bool) {
	machines := []string{preferred}
	for _, d := range s.devices(ctx) {
		if d.ID != preferred {
			machines = append(machines, d.ID)
		}
	}
	for _, m := range machines {
		if c, ok := s.session(ctx, m, id); ok {
			return s.rootMachine(m, id), c, true
		}
	}
	return "", proto.Session{}, false
}

// handoffForAgent is the text of a message to conversation sid: with what the old main conversation left before it
// when sid is the new main one that was started empty and this is the first message to it.
func (s *Service) handoffForAgent(ctx context.Context, sid, agent, text string) string {
	if sid == "" {
		return text
	}
	s.main.mu.Lock()
	defer s.main.mu.Unlock()
	handoff := s.loadHandoff(ctx)
	if handoff.From == "" || handoff.For != sid {
		return text
	}
	if err := s.saveHandoff(ctx, mainHandoff{}); err != nil {
		s.logf("assistant: clear what the old main conversation left: %v", err)
		return text
	}
	return s.renderHandoff(ctx, handoff, text, agent)
}

// renderHandoff puts what the old main conversation left before text (prompts/assistant/main_handoff).
func (s *Service) renderHandoff(ctx context.Context, handoff mainHandoff, text, agent string) string {
	hp := prompts.MainHandoff{FromID: handoff.From, Summary: handoff.Summary, Text: text}
	local := handoff.Until.In(s.location(ctx))
	hp.Until = fmt.Sprintf("%d月%d日 %02d:%02d", local.Month(), local.Day(), local.Hour(), local.Minute())
	for _, t := range handoff.Recent {
		hp.Recent = append(hp.Recent, prompts.HandoffTurn{Role: t.Role, Text: t.Text})
	}
	if agent == agentprompt.Antigravity {
		if ordered, ok := agentprompt.WorkflowCommand(text); ok {
			hp.Text = ""
			context := strings.TrimSpace(prompts.RenderMainHandoff(hp))
			return agentprompt.WithContext(agent, ordered, context)
		}
	}
	return prompts.RenderMainHandoff(hp)
}

// ---- the routes ----

type appStartTimingKey struct{}

// ownerConversationStartKey marks the context of a start appConversationStart.ownerStart says is the owner's own.
type ownerConversationStartKey struct{}

// ownerStartOf reports whether ownerConversationStartKey marked ctx.
func ownerStartOf(ctx context.Context) bool {
	owner, _ := ctx.Value(ownerConversationStartKey{}).(bool)
	return owner
}

// The authenticated first turn is also the receipt digest input. Keep its field order stable.
type appConversationStart struct {
	Start       StartParams      `json:"start"`
	Device      wireids.DeviceID `json:"device,omitempty"`
	OpenedBy    string           `json:"opened_by,omitempty"`
	Via         string           `json:"via,omitempty"`
	Guest       bool             `json:"guest,omitempty"`
	ReportTasks bool             `json:"report_tasks,omitempty"`
	HumanStart  bool             `json:"human_start,omitempty"`
	ReplyInput  bool             `json:"reply_input,omitempty"`
}

// The owner's Lark /agent or mention has the same fallback policy as the app.
func (app appConversationStart) ownerStart() bool {
	return startops.OwnerStart(app.Start.Origin, app.Guest, app.Start.GuestTools)
}

type appConversationStarted struct {
	Session      proto.Session `json:"session"`
	TaskID       string        `json:"task_id,omitempty"`
	LauncherNote string        `json:"launcher_note,omitempty"`
}

func (s *Service) launchAppConversation(ctx context.Context, app appConversationStart) (appConversationStarted, error) {
	ctx = context.WithValue(ctx, appStartTimingKey{}, true)
	p := app.Start
	ownerText := p.Text // before workspace mentions are filled in
	own := false
	if !app.Guest && app.Via != "handoff" {
		p.Text, own = s.fillWorkspaces(ctx, p.Text)
	}
	p.OpenedBy, p.OriginDeviceID = app.OpenedBy, app.Device
	p.Human = own && app.Via == "" && (app.HumanStart || app.ReplyInput)
	ctx, note := models.WithLauncherNote(ctx)
	owner := app.ownerStart()
	if owner {
		ctx = context.WithValue(ctx, ownerConversationStartKey{}, true)
	}
	sess, err := s.Start(ctx, p)
	if err != nil {
		if p.Task && sess.SessionID != "" {
			return appConversationStarted{Session: sess, TaskID: taskapp.ConversationID(sess)}, err
		}
		return appConversationStarted{}, err
	}
	s.autonomyEngine().NoteFirstTurn(s.canonical(firstNonEmpty(sess.MachineID, p.MachineID)), sess.SessionID, p.ClientMsgID, p.Text, app.Via != "", time.Now())
	if owner {
		// The node runs the first message with the start, and no owner message is seen for it (AvailOwnerSpoke): without
		// this its round would be RoundOther, and a usage limit or gateway failure on it would wait instead of falling back.
		s.availStartedBy(sess.MachineID, sess.SessionID, availability.RoundOwner, time.Now())
		if s.healthOn() {
			s.healthTell().KeepManualMainChat(ctx, p, sess)
		}
	}
	if !app.Guest && app.Via == "" && (app.HumanStart || app.ReplyInput) && (p.Origin == "" || p.Origin == OriginUser) {
		sharedelegation.RecordAssistantOwnerText(ctx, s.store(), sess.MachineID, sess.SessionID, p.ClientMsgID, ownerText)
	}
	if !app.Guest && own && app.Via == "" && app.HumanStart && !app.ReplyInput &&
		(p.Origin == "" || p.Origin == OriginUser) && strings.TrimSpace(ownerText) != "" {
		s.bindConversationShareTurn(ctx, sess.MachineID, sess.SessionID)
	}
	if !app.Guest && p.Space == "" && own && app.Via == "" && app.HumanStart && (strings.TrimSpace(ownerText) != "" || len(p.Images) > 0) {
		ref := SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID}
		bound, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := s.projectReviewOwnerInput(bound, assistantwire.ProjectReviewOwnerInput{
			SessionRef: ref, MessageID: assistantwire.ProjectReviewMessageID("first-assistant:" + sess.SessionID), At: sess.UpdatedAt, Unscoped: true,
		})
		cancel()
		if err != nil {
			s.logf("project review: record first assistant input: %v", err)
		}
	}
	if !app.Guest && !p.TaskExecution && sess.ModelPick == nil && strings.TrimSpace(p.Runtime) == "" && strings.TrimSpace(p.Channel) == "" {
		s.models().KeepStartPick(ctx, &sess, p.Launcher, p.Model, p.Effort, "", "", p.Purpose != "")
	}
	if app.ReportTasks && !p.Main {
		s.markReporter(ctx, sess.MachineID, sess.SessionID)
	}
	result := appConversationStarted{Session: sess, LauncherNote: *note}
	if p.Task {
		result.TaskID = taskapp.ConversationID(sess)
	}
	return result, nil
}

func (s *Service) reconcileAppConversationStart(ctx context.Context, lang i18n.Lang, app appConversationStart, opID proto.StartOpID, target wireids.MachineID) (startops.Outcome, bool) {
	var taskErr, profileErr error
	var taskSession proto.Session
	outcome, found := startops.ReconcileNodeStart(ctx, lang, target.String(), opID,
		app.Start.Space, firstNonEmpty(app.Start.Origin, OriginUser), app.Start.OriginRef, app.OpenedBy,
		func(cctx context.Context, m string, params proto.StartStatusParams, out *proto.StartStatus) error {
			return startops.UntilConnected(cctx, func() error { return s.call(cctx, m, proto.MethodStartStatus, params, out) })
		}, validSessionID, s.session, func(cctx context.Context, sess proto.Session) proto.Session {
			s.originSet(cctx, sess.MachineID, sess.SessionID, sess.Origin, sess.OriginRef, sess.OpenedBy)
			profileErr = s.startingAssistants.Profiles().CommitReconciledStart(cctx, s.store(), s.canonical(sess.MachineID), sess.SessionID, app.Start.NewSessionID, opID.String(), app.Start.SessionProfile, app.Start.SystemPrompt, app.Start.Main, app.Guest, app.Start.Task, app.Start.Space)
			s.noteConversationSpaces(cctx, []db.ConversationSpace{{MachineID: sess.MachineID, SessionID: sess.SessionID, Space: app.Start.Space}})
			s.setConversationOriginDevice(sess.SessionID, string(app.Device))
			if app.Start.Task {
				taskSession = sess
				taskErr = taskapp.EnsureConversation(cctx, taskConversationHost{s}, app.Start, sess)
			}
			if app.ownerStart() {
				s.availStartedBy(sess.MachineID, sess.SessionID, availability.RoundOwner, time.Now())
				if s.healthOn() {
					s.healthTell().KeepManualMainChat(cctx, app.Start, sess)
				}
			}
			if !app.Start.Untitled {
				s.titleNew(sess.MachineID, sess.SessionID, time.Now())
			}
			if !app.Guest && !app.Start.TaskExecution {
				s.models().ReconcileStartPick(cctx, &sess, app.Start.Launcher, app.Start.Model, app.Start.Effort, app.Start.Runtime, app.Start.Channel, app.Start.Purpose != "")
			}
			if app.Start.Main {
				s.main.mu.Lock()
				err := s.commitMain(cctx, sess, opID, "", false)
				s.main.mu.Unlock()
				if err == nil {
					s.settingsChanged(cctx)
				}
			} else if app.ReportTasks {
				s.markReporter(cctx, sess.MachineID, sess.SessionID)
			}
			return sess
		}, func(sess proto.Session) any {
			result := appConversationStarted{Session: sess}
			if app.Start.Task {
				result.TaskID = taskapp.ConversationID(sess)
			}
			return result
		})
	if profileErr != nil {
		return startops.ProfileFailure(lang, profileErr), true
	}
	if taskErr != nil {
		return taskapp.ConversationFailure(lang, taskSession, taskErr), true
	}
	return outcome, found
}

func (s *Service) startRoutes() {
	s.handle(assistantwire.RouteInteractiveTurn, s.readInteractiveTurn)
	s.handle("POST /api/v1/assistant/conversations", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			assistantwire.ConversationInput
			Task bool `json:"task"`
			// ReportTasks: the tasks it opens are told back to it, as the main conversation's quiet ones are (#3192,
			// reporters.go); a plugin's /agent hands their results on.
			ReportTasks bool `json:"report_tasks"`
			// Guest: a guest conversation (guest.go): only these connector tools, nothing of the assistant's.
			Guest *GuestSpec `json:"guest"`
		}
		if source := assistantwire.SessionHandoffOf(r.Context()); source != nil {
			mid, sid := string(source.MachineID), string(source.SessionID)
			var ok bool
			in.ConversationInput, ok = startops.PrepareHandoff(w, r, source, s.managerIdentity(), func() (proto.Session, bool) {
				if !s.fleetOn() || !s.devs.Has(mid) || s.machinePending(r.Context(), mid) || s.isMain(r.Context(), sid) {
					return proto.Session{}, false
				}
				return s.listedSession(mid, sid)
			}, func(ctx context.Context, req assistantwire.HandoffRead, out *assistantwire.HandoffContext) error {
				return s.nodeCall(ctx, mid, DeviceAssistantHandoff, req, out)
			})
			if !ok {
				return
			}
		} else if err := decodeLargeBody(w, r, &in, proto.MessageBodyLimit); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		if in.Task && !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-task_conversation.full_role_required"))
			return
		}
		// A conversation not started has no agent yet: the limits every session gets unless its agent has its own.
		if apierr.ImagesOverLimit(w, proto.HubImageLimits.For(""), len(in.Images)) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 110*time.Second)
		defer cancel()
		if in.Purpose != "" {
			if _, err := s.models().ResolveModel(ctx, in.Purpose); err != nil {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("purpose %q: %w", in.Purpose, err))
				return
			}
		}
		if !s.trackKnown(ctx, in.Space) {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("space %q: not a registered space", in.Space))
			return
		}
		if in.Space != "" && s.trackPolicy(ctx, in.Space).HideFromExtensions && r.Header.Get(RoleHeader) == roleExtension { // a start is a control: trust and grants widen reads only
			apierr.WriteCode(w, http.StatusForbidden, "permission_denied", i18n.Err("apierr-apierr.health_start_forbidden"))
			return
		}
		if opener := startops.RequestOpener(r); in.Space != "" && opener != "" && !s.verifySpaceExtension(ctx, in.Space, opener) {
			// A manifest naming the same kind, slug or directory never establishes a space claim.
			apierr.WriteCode(w, http.StatusForbidden, "permission_denied", i18n.Err("apierr-apierr.space_extension_forbidden"))
			return
		}
		in.Model = strings.TrimSpace(in.Model)
		if status, err := startops.ValidateConversationStart(fullRole(r), in.ConversationInput, in.Guest != nil, in.Task,
			models.CheckModelID, func(id string) bool { _, ok := s.device(ctx, id); return ok }); err != nil {
			apierr.Write(w, status, err)
			return
		}
		if err := s.checkGuest(ctx, in.Guest); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		var guestTools []string
		if in.Guest != nil {
			guestTools, in.ReportTasks = in.Guest.Tools, false // it hands nothing out
		}
		origin, ref := startops.RequestOrigin(r, in.Purpose)
		originDevice := startops.OriginDevice(r, in.Guest != nil)
		p := appConversationStart{
			Start: StartParams{Task: in.Task, Text: in.Prompt, Images: in.Images, Launcher: in.Launcher, Runtime: in.Runtime, Channel: in.Channel, Model: in.Model,
				PermissionMode: in.PermissionMode, Effort: in.Effort, ServiceTier: in.ServiceTier, Orchestrator: in.Orchestrator,
				Purpose: in.Purpose, MachineID: string(in.MachineID), Main: in.Main, Space: in.Space, SessionProfile: in.SessionProfile, SystemPrompt: in.SystemPrompt, Origin: origin, OriginRef: ref, GuestTools: guestTools},
			OpenedBy: startops.RequestOpener(r), Device: wireids.DeviceID(originDevice), Via: in.Via, Guest: in.Guest != nil, ReportTasks: in.ReportTasks,
			HumanStart: assistantwire.HumanStartOf(r.Context()), ReplyInput: assistantwire.ReplyInputOf(r.Context()),
		}
		if id := r.URL.Query().Get("defer_start"); id != "" && fullRole(r) && in.Guest == nil && in.Purpose == "" && in.Space == "" && in.SessionProfile == "" && in.Via == "" {
			if !s.admitInteractiveTurn(w, r, id, interactiveTurnInput{Start: &p}) {
				apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			}
			return
		}
		store := startops.StoreOf(s.store())
		s.main.startOps.ServeStart(ctx, store, w, r, p, 110*time.Second, func(execCtx context.Context, lang i18n.Lang, opID proto.StartOpID) startops.Outcome {
			launch := p
			launch.Start.StartOpID = opID
			execCtx, attempt := startops.Track(execCtx, store)
			result, err := s.launchAppConversation(execCtx, launch)
			if launch.Start.Task && result.Session.SessionID != "" && err != nil {
				return taskapp.ConversationFailure(lang, result.Session, err)
			}
			if refused, ok := errors.AsType[*models.PickError](err); ok {
				return attempt.EncodeResult(lang, nil, refused.Status, refused.Err)
			}
			return attempt.EncodeResult(lang, result, 0, err)
		}, func(rctx context.Context, lang i18n.Lang, opID proto.StartOpID, target wireids.MachineID) (startops.Outcome, bool) {
			return s.reconcileAppConversationStart(rctx, lang, p, opID, target)
		})
	})
	s.handle("POST /api/v1/assistant/conversations/{id}/compact", func(w http.ResponseWriter, r *http.Request) {
		machineID, err := startops.DecodeCompactMachine(w, r)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if machineID == "" {
			machineID = s.directionMachine(r.Context(), s.settings(r.Context()), r.PathValue("id"))
		}
		if _, ok := s.device(r.Context(), machineID); !ok {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("no machine %q", machineID))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute) // a process may have to start first
		defer cancel()
		if err := s.topics().BeforeCall(ctx, machineID, DeviceAssistantCompact, map[string]any{"session_id": r.PathValue("id"), "lang": s.requestLang(r)}, nil, s.call); err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true})
	})
	s.handle("POST /api/v1/assistant/main/new", func(w http.ResponseWriter, r *http.Request) {
		if carry, expect, err := startops.DecodeMainNew(w, r); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
		} else if old, carried, err := s.newMain(r.Context(), carry, expect); err != nil {
			apierr.Call(w, err)
		} else {
			apierr.WriteJSON(w, map[string]any{"ok": true, "archived": old, "carried": carried})
		}
	})
	s.handle("POST /api/v1/assistant/main/clear", func(w http.ResponseWriter, r *http.Request) {
		if expect, err := startops.DecodeMainExpect(w, r); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
		} else if old, err := s.clearMain(r.Context(), expect); err != nil {
			apierr.Call(w, err)
		} else {
			apierr.WriteJSON(w, map[string]any{"ok": true, "archived": old})
		}
	})
}

// ---- what the hub asks about a message or a rename ----

// badRequest is err as the refusal of a request that is wrong as it is (the hub answers it 400).
// badRequest is err as a bus error, said in l when it is an i18n.Message (no l: the default language).
func badRequest(err error, l ...i18n.Lang) error {
	msg := err.Error()
	if len(l) > 0 {
		msg = i18n.Localize(err, l[0])
	}
	return &rpc.Error{Code: CodeBadRequest, Message: msg}
}

// appLang is the language an app's request came in (a bus call's lang), else the user's.
func (s *Service) appLang(ctx context.Context, lang string) i18n.Lang {
	return i18n.Lang(lang).Or(s.lang(ctx))
}

// SendParams is assistant.send_params: a message for conversation p.SessionID on p.MachineID, with what it runs on
// filled in (sendModel) and, the first one to a new main conversation started empty, what the old one left before
// its text. A conversation the machine does not list (yet) that is not the main one keeps what it runs on.
func (s *Service) SendParams(ctx context.Context, p SendParams) (map[string]any, error) {
	return s.messageParams(ctx, p, true)
}

// messageParams is SendParams for a message that is the owner's own (owner), or one the manager writes in their
// place (a channel's "answer again"), which preempts nothing.
func (s *Service) messageParams(ctx context.Context, p SendParams, owner bool) (map[string]any, error) {
	received := time.Now()
	if s.healthWriteDisabled(ctx, p.MachineID, p.SessionID) {
		return nil, badRequest(errHealthDisabled)
	}
	available := func() error { return s.conversationAvailable(ctx, p.MachineID, p.SessionID) }
	if text, _ := p.Params["text"].(string); sharedelegation.HasOwnerMessageContent(text, p.Params["images"]) {
		leave, err := s.admitConversationWrite(ctx, map[string]any{"session_id": p.SessionID}, available)
		if err != nil {
			return nil, err
		}
		defer leave()
	} else if err := available(); err != nil {
		return nil, err
	}
	if p.Params == nil {
		p.Params = map[string]any{}
	}
	delete(p.Params, assistantwire.DefaultPermissionModeParam)
	delete(p.Params, assistantwire.PermissionModeExplicitParam)
	delete(p.Params, "source") // app input cannot claim an automated author
	delete(p.Params, "message_source")
	s.autonomyEngine().StripContentTaintParams(p.Params)
	approvalTarget, _ := p.Params["approval_reply_to"].(string)
	delete(p.Params, "approval_reply_to") // approval metadata is never model input, including on a failed send
	approvalCreatedAt, _ := p.Params["approval_reply_created_at"].(string)
	delete(p.Params, "approval_reply_created_at")
	if id, _ := p.Params["client_msg_id"].(string); id != "" {
		s.availability().AvailOwnerSent(p.MachineID, p.SessionID, id, time.Now()) // a replay opens no reply wait (availability/availability.go)
	}
	s.noteMainAutoCompactInput(p.MachineID, p.SessionID)
	text, said := p.Params["text"].(string)
	if said {
		p.Params["text"] = prompts.ProtectUserMessage(text)
	} else {
		_, said = p.Params["images"] // the node asking what its own message runs on carries neither (NodeAnswer)
	}
	hasContent := sharedelegation.HasOwnerMessageContent(text, p.Params["images"])
	sent, _ := p.Params["text"].(string)
	id, _ := p.Params["client_msg_id"].(string)
	// How the user's app sent it when not typed in the app itself ("intent", "share"): it never counts as their own
	// words (secret_handoff.go handoffUserTurn), and is not passed on.
	via, marked := p.Params["via"]
	if text, ok := via.(string); via == nil || ok && text == "" {
		marked = false // a mark of any other kind still marks it
	}
	delete(p.Params, "via")
	if id != "" && ((!p.Human && !p.ReplyInput) || marked) { // in line before its turn can start; noted once more below
		s.autonomyEngine().NoteSendTurn(s.canonical(p.MachineID), p.SessionID, id, sent, marked, time.Now())
	}
	params, own, err := s.sendParamsOwn(ctx, p)
	if err == nil {
		err = s.validateSkillSelections(ctx, p.MachineID, p.SessionID, params)
	}
	switch {
	case (!p.Human && !p.ReplyInput) || !own || marked: // anyone else's id, a person's carrying another's words (a mail handed on, the
		// old main conversation's) or sent by Siri or the share sheet, never counts, nor does a person's id once
		// another sent it (secret_handoff.go)
		s.humanSent.voidSend(p.SessionID, id)
		s.autonomyEngine().NoteSendTurn(s.canonical(p.MachineID), p.SessionID, id, sent, marked, time.Now())
		s.autonomyEngine().PutContentTaint(params, s.autonomyEngine().ContentTaintFor(s.canonical(p.MachineID), p.SessionID, time.Now()))
	case err == nil && p.Human: // a paired device can also vouch for handoffUserTurn
		s.clearExternalWatchWake(p.SessionID)
		s.autonomyEngine().PrepareOwnerSend(s.canonical(p.MachineID), p.SessionID, id, text, params, time.Now())
		s.humanSent.note(p.SessionID, id, sent)
		if !p.ReplyInput && p.ShareTurnToken != "" && p.Caller != nil && p.Caller.OwnerSubject != "" {
			s.humanSent.noteShareTurn(p.SessionID, id, sharedelegation.NewTurnToken(p.ShareTurnToken, p.Caller.Issuer, p.Caller.OwnerSubject))
		}
		if said {
			missingReplyOf(s).RememberInput(ctx, p.MachineID, p.SessionID, id, received)
		}
	case err == nil:
		s.humanSent.noteForReply(p.SessionID, id, sent)
		if said {
			missingReplyOf(s).RememberInput(ctx, p.MachineID, p.SessionID, id, received)
		}
	}
	if err == nil && approvalTarget != "" && owner && p.Human && !p.ReplyInput && own && !marked {
		handled, approvalErr := s.resolveAppOwnerReply(ctx, p.MachineID, p.SessionID, id, approvalTarget, text, approvalCreatedAt)
		if approvalErr != nil {
			s.humanSent.share.Clear(p.SessionID, id)
			return nil, badRequest(approvalErr, s.appLang(ctx, p.Lang))
		}
		if handled {
			s.humanSent.share.Clear(p.SessionID, id)
			return map[string]any{ownerApprovalHandledParam: approvalTarget}, nil
		}
	}
	if err == nil && said {
		if owner {
			if err := s.releasePushes(ctx, p.SessionID); err != nil {
				return nil, err
			}
		}
		s.reactions().Carry(ctx, p, owner, own, marked, hasContent, params)
		if owner && (p.Human || p.ReplyInput || p.ChannelOwner) && !marked && id != "" {
			sharedelegation.RecordAssistantOwnerText(ctx, s.store(), p.MachineID, p.SessionID, id, text)
			finalText, _ := params["text"].(string)
			s.turnResumeComponent().RecordOwner(ctx, p.MachineID, p.SessionID, id, finalText, params)
		}
		s.clearDeliveryFollowupTurn(p.SessionID)
		s.setConversationOriginDevice(p.SessionID, string(p.OriginDeviceID))
		if owner {
			s.endHeldChannelRuns(p.MachineID, p.SessionID)
			s.ownerInterjects(p.SessionID, params)
			if clarifyingCardOf(ctx) == "" && hasContent {
				clarifyFlow.DetachPendingOnOwnerMessage(clarifyPortFor(s), p.MachineID, p.SessionID)
			}
		}
	}
	return params, err
}

// ownerInterjects: params are the owner's own message to conversation id, ready to send. On a round they did not
// start it is read at once, whatever interject_background says (owner_preempt.go).
func (s *Service) ownerInterjects(id string, params map[string]any) {
	if s.ownerPreempts(id) {
		params["interject_background"] = true
	}
	s.ownerSent(id)
}

// sendParams also serves manager-generated notices, which must not be marked as
// user-authored merely because they share the app's model-selection path.
func (s *Service) sendParams(ctx context.Context, p SendParams) (map[string]any, error) {
	params, _, err := s.sendParamsOwn(ctx, p)
	return params, err
}

// sendParamsOwn is sendParams, and whether the message's text holds only the sender's own words as it goes (own,
// workspace_mention.go fillWorkspaces): no context block an app put in it, workspace mentions aside where they were
// filled in, and not what the old main conversation left (handoffForAgent). A text that is not filled in (a guest's, a
// conversation the manager does not list) is the sender's only with no context block at all.
func (s *Service) sendParamsOwn(ctx context.Context, p SendParams) (map[string]any, bool, error) {
	params := p.Params
	if params == nil {
		params = map[string]any{}
	}
	params["model_source"] = s.conversationModelSource(ctx, p.MachineID, p.SessionID)
	delete(params, "external")
	delete(params, "cache_keepalive") // only the manager may attest a refresh role, including on early returns
	if launcher, _ := params["launcher"].(string); proto.IsExternalLauncher(launcher) {
		return nil, false, badRequest(i18n.Err("external-adapter.scope_required"), s.appLang(ctx, p.Lang))
	}
	// Keep the raw value until external admission checks it; ordinary conversations ignore it, even on an early return.
	defer delete(params, "runtime")
	delete(params, "origin") // only the manager's origin book may attest an existing conversation
	delete(params, "origin_known")
	if err := larkxdm.EndorseSendParams(params, s.visitorOfNonGuest(ctx, p.MachineID, p.SessionID)); err != nil {
		return nil, false, err
	}
	origin, originKnown := s.managerOriginDecision(ctx, p.MachineID, p.SessionID, "", false)
	if originKnown {
		params["origin_known"] = true // an empty origin is an explicit ordinary decision, including on assistant.model
	}
	if originKnown && origin == OriginInbox {
		ctx = context.WithValue(ctx, models.InboxAssistantFitKey{}, true)
	}
	if !originKnown || origin == OriginInbox {
		delete(params, "agy_mode")
	}
	if origin != "" {
		// A node reload does not restore the node's in-memory origin field. Re-attest it on every later send so the
		// first resumed process keeps its Inbox tool policy and its Lark gate cannot fall back to an ordinary conversation.
		params["origin"] = origin
	}
	if err := s.putInboxPermissionMode(ctx, p.MachineID, p.SessionID, params, origin, originKnown); err != nil {
		return nil, false, err
	}
	delete(params, "categories") // only the manager may attest conversation categories, including on early returns
	delete(params, "categories_unknown")
	text, _ := params["text"].(string)
	own := !contextTagRe.MatchString(text)
	params["is_main"] = false
	if err := s.putSupervisionInstructions(ctx, p.MachineID, p.SessionID, params); err != nil {
		return nil, false, err
	}
	if err := s.roomRefusesSend(ctx, p.MachineID, p.SessionID, p.Lang); err != nil {
		return nil, false, err // an ended room: 409 meeting_ended (meeting_room.go)
	}
	if s.isGuest(ctx, p.MachineID, p.SessionID) {
		// A guest conversation keeps what it started on: no launcher, model or mode picked for a message (the node
		// refuses a change too, node/assistant_guest.go).
		for _, k := range []string{"launcher", "model", "effort", "orchestrator", "model_fingerprint", "proc_fingerprint", "permission_mode", "agy_mode"} {
			delete(params, k)
		}
		return params, own, nil
	}
	cfg := s.settings(ctx)
	main := cfg.Main != "" && cfg.Main == p.SessionID && cfg.mainRouteMachine() == p.MachineID
	current, currentKnown := proto.Session{}, false
	if !main {
		current, currentKnown = s.session(ctx, p.MachineID, p.SessionID)
		if !currentKnown {
			return params, own, nil
		}
	}
	s.putConversationCategories(ctx, p.MachineID, p.SessionID, params)
	// sendModel has successful early returns for native and external picks. Attach mode provenance at their common
	// exit too; on an error the params are not sent. Inbox keeps its dedicated policy, and guests returned above.
	inputMode, _ := params["permission_mode"].(string)
	inputMode = strings.TrimSpace(inputMode)
	sendModelFailed := false
	defer func() {
		if sendModelFailed || origin == OriginInbox {
			return
		}
		if inputMode != "" {
			if mode, _ := params["permission_mode"].(string); strings.TrimSpace(mode) != "" {
				params[assistantwire.PermissionModeExplicitParam] = true
			}
			return
		}
		used, _ := params["launcher"].(string)
		if used == "" {
			if currentKnown {
				used = current.Launcher
			} else if current, known := s.session(ctx, p.MachineID, p.SessionID); known {
				used = current.Launcher
			}
		}
		if proto.IsExternalLauncher(used) {
			return
		}
		executionMachine := s.logicalExecutionMachine(ctx, p.MachineID, p.SessionID)
		// The manager default is a Claude Code resume policy. Other agents keep their saved AppMode even when their
		// declared mode list contains the default; an unknown launcher keeps the node's existing validation path.
		if used != "" && used != "claude" {
			if agent := s.models().LauncherAgent(models.WithUnhidden(ctx, used), executionMachine, used); agent != "" && agent != "claude" {
				return
			}
		}
		if mode, _ := params["permission_mode"].(string); strings.TrimSpace(mode) != "" {
			// logicalSendModel inherited this generic mode from the active segment; it is not a new explicit choice.
			// Let Claude's current default take its place. Non-Claude returned above with its legacy generic mode intact.
			delete(params, "permission_mode")
		}
		mode := cmp.Or(cfg.DefaultPermissionMode, proto.ModeBypass)
		if s.startPermissionModeSupported(ctx, executionMachine, used, mode) {
			params[assistantwire.DefaultPermissionModeParam] = mode
		}
	}()
	if err := s.sendModel(ctx, p.MachineID, p.SessionID, params, s.appLang(ctx, p.Lang)); err != nil {
		sendModelFailed = true
		var other *models.LauncherOtherKind
		if errors.As(err, &other) {
			return nil, false, other.RpcError(s.appLang(ctx, p.Lang)) // 409 launcher_other_kind, with the kinds for the app
		}
		if models.StoredPickRefused(err) {
			return nil, false, err // the conversation's pick is out of scope or gone: its code goes to the app (model_pick.go)
		}
		return nil, false, badRequest(err, s.appLang(ctx, p.Lang)) // a typed model that is no id is the app's user's to read
	}
	if text, ok := params["text"].(string); ok && !p.VerbatimText {
		text, own = s.fillWorkspaces(ctx, text) // an @-mentioned workspace: where it is and what worked there (workspace_mention.go)
		agent := ""
		if currentKnown {
			agent = current.Agent
		}
		if _, command := agentprompt.WorkflowCommand(text); command {
			if used, _ := params["launcher"].(string); agent == "" && used != "" {
				agent = s.models().LauncherAgent(models.WithUnhidden(ctx, used), s.logicalExecutionMachine(ctx, p.MachineID, p.SessionID), used)
			}
		}
		left := text
		if main {
			left = s.handoffForAgent(ctx, p.SessionID, agent, text)
		} else {
			left = s.directions.handoffs.ConsumeForAgent(ctx, directionHandoffHost{s}, p.SessionID, agent, text)
		}
		own = own && left == text
		text = left
		params["text"] = text
	}
	return params, own, nil
}

// sendModel puts into p (a message for one of the assistant's conversations, sid on machine) which launcher and model
// run it: one picked in the chat's menu (sent with the message) wins; else the main conversation and a scheduled
// task's own conversation (the morning briefing's, #1544), a leader conversation and the background supervisor follow
// Model configuration › Main chat, and the others keep what they run. Those follow
// the setting on every message, not what they ran last: once a run had moved one to another launcher, every later
// message stayed there (#1518). A launcher or model that is gone falls back to the assistant's. A picked one is checked
// and fingerprinted like a configured one. The phone's messages, the node's own and the follow-ups the assistant
// schedules for itself (runTask) all go through here.
//
// A model picked for this message may be one the launcher's list does not have (typed in the chip, #1644): it has to
// be a model id, and it is kept. Only a model carried over from what the conversation ran is held to the list (and the
// ids typed for that launcher before), so a model the gateway dropped does not fail every later turn.
//
// A message that picks neither a launcher nor a model runs on the conversation's own pick when it has one (PUT
// …/conversations/{id}/model, model_pick.go), its effort under the message's own: that is the user's choice for the
// conversation, so it is never replaced; a pick that can't run here refuses the message, saying why in lang.
func (s *Service) sendModel(ctx context.Context, machine, sid string, p map[string]any, lang i18n.Lang) error {
	ctx = models.WithLauncherPurpose(ctx, "assistant")
	delete(p, "external")
	cfg := s.settings(ctx)
	p["is_main"] = cfg.Main != "" && cfg.Main == sid && cfg.mainRouteMachine() == machine
	delete(p, "idle_compaction")
	role := s.compactRole(ctx, cfg, machine, sid)
	// The idle compaction policy and the authoritative leader role ride with the main
	// conversation and each current direction lead; the node gates unattended-delivery and
	// release compaction on them (#15318 window alone did not open those gates for leads).
	if role == "leader" {
		p["is_leader"] = true
	} else {
		delete(p, "is_leader")
	}
	if role != "" {
		p["idle_compaction"] = s.idleCompactionPolicy(ctx)
	}
	s.putCacheKeepalive(ctx, machine, sid, p["is_main"] == true, p)
	leader := s.supervisionRoleOf(ctx, sid).IsLeader()
	supervisor := leader || s.isBackground(ctx, sid)
	if err := s.resolveSendModel(ctx, machine, sid, p, lang, supervisor); err != nil {
		return err
	}
	putMainCompactWindow(ctx, s, cfg, machine, sid, p, leader || role != "")
	if _, set := p["interject_background"]; !set && cfg.InterjectBackground != nil && *cfg.InterjectBackground {
		p["interject_background"] = true
	}
	assistantsettings.PutSessionProcessPolicies(cfg.ClaudeInteractive != nil && *cfg.ClaudeInteractive, assistantsettings.SubmitConfirmOn(cfg.TUISubmitConfirm), supervisor, p)
	return nil
}

func (s *Service) resolveSendModel(ctx context.Context, machine, sid string, p map[string]any, lang i18n.Lang, supervisor bool) error {
	if handled, err := s.larkAgentModel().FollowsCurrentModel(ctx, machine, sid, p); handled {
		return err
	}
	// A conversation Switch all models made follow the defaults does too, until a model is picked for it again.
	followsSetting := p["is_main"] == true || s.isTaskConversation(ctx, machine, sid) || s.startedByTask(sid) || supervisor ||
		s.models().FollowsDefaults(ctx, machine, sid)
	if handled, err := s.resolveLogicalSendModel(ctx, machine, sid, p, lang, supervisor, followsSetting); handled {
		return err
	}
	inheritedLarkModel, _ := p[larkAgentInheritedModelKey].(bool)
	delete(p, larkAgentInheritedModelKey)
	askedEffort, _ := p["effort"].(string)
	askedEffort = strings.TrimSpace(askedEffort)
	picked := false // a model picked with this message
	if m, ok := p["model"].(string); ok && strings.TrimSpace(m) != "" {
		m = strings.TrimSpace(m)
		if err := models.CheckModelID(m); err != nil {
			return err
		}
		p["model"], picked = m, !inheritedLarkModel
	}
	l, _ := p["launcher"].(string)
	if proto.IsExternalLauncher(l) {
		return i18n.Err("external-adapter.scope_required") // only the kept pick, never a message's launcher
	}
	asked := l != "" // picked in the chat's menu for this message
	if asked {
		if err := s.models().CheckAskedSendLauncher(ctx, machine, sid, l); err != nil {
			return err
		}
	}
	hasLeadPin := false
	if !asked && !picked && supervisor {
		if _, hasLeadPin = s.models().DirectionModelPin(ctx, sid); hasLeadPin {
			if pin, ok := s.leadPinPick(ctx, machine, sid); ok { // a direction lead's pinned model (direction_pins_host.go)
				return s.sendOnPick(ctx, machine, sid, p, pin, lang)
			}
		}
	}
	l, pick, hasPick, usePick, err := s.models().ResolveSendPick(ctx, machine, sid, p, l, askedEffort, asked, picked, followsSetting)
	if err != nil {
		return err
	}
	if usePick {
		return s.sendOnPick(ctx, machine, sid, p, pick, lang)
	}
	if followsSetting && !asked && !picked && !supervisor && p["is_main"] != true {
		source, _ := p["message_source"].(*proto.MessageSource)
		keep, err := s.schedule().FollowupKeepsModel(ctx, machine, sid, source)
		if err != nil {
			return err
		}
		followsSetting = !keep
	}
	handedOff := false
	if l == "" && !picked && followsSetting && !hasLeadPin && s.followHandoff(ctx, machine, sid, p) {
		// Handed off to the defaults' other kind of agent (follow_handoff.go): the message waits in the switch's queue.
		// It keeps what the conversation runs, as one that does not follow the setting, should the switch end without
		// taking over and the message go to its own agent after all.
		followsSetting, handedOff = false, true
	}
	// The background supervisor runs under its own purpose (which follows Main chat until it is set apart), whoever
	// writes to it: the hub's relays already do (RelayBackgroundModel), so a message typed to it must too. Its default
	// is resolved once: what the profile check below reads is what def.Apply puts on the message.
	purpose := s.conversationModelPurpose(ctx, machine, sid)
	def := s.models().DefaultOf(purpose)
	if l == "" {
		row, known := s.session(ctx, machine, sid)
		if known {
			if followsSetting && s.isConfirmedVisitor(ctx, machine, sid) && s.models().DefaultChangesLauncher(ctx, def, row.Launcher) {
				followsSetting = false
			}
			var inherited bool
			l, inherited, err = s.models().InheritSendModel(ctx, machine, def, row, p, followsSetting, handedOff)
			if err != nil || inherited {
				return err
			}
		}
	}
	if proto.IsExternalLauncher(l) {
		return i18n.Err("external-adapter.scope_required") // a side conversation cannot inherit an old external launcher
	}
	// One picked for this message that can't run the assistant is refused, saying why. Otherwise keep the conversation's
	// binding intact: finishMainChatModel owns rediscovery and explicitly configured substitutes for a launcher that is
	// gone or no longer compatible. Replacing it with launcherNow here would bypass that policy before it can run.
	if err := s.models().CheckSendLauncherFit(ctx, machine, sid, l, p, asked, picked, lang); err != nil {
		return err
	}
	pickedLauncher := l != ""
	if pickedLauncher {
		if err := s.models().ApplyPickedModel(ctx, p); err != nil {
			return err
		}
	} else if err := models.PreservePermissionMode(p, func() error { return def.Apply(ctx, p) }); err != nil {
		return err
	}
	if purpose == models.PurposeMain {
		if err := s.models().MainDefaultExecution(ctx, machine, sid, p); err != nil {
			return err
		}
	}
	if err := s.models().FinishAndCheckSendModel(ctx, machine, sid, purpose, p, pickedLauncher, picked); err != nil {
		return err
	}
	if (hasPick || s.larkAgentConversation(ctx, machine, sid)) && (asked || picked) {
		s.models().KeepSendPick(ctx, machine, sid, l, asked, picked, p)
	}
	return nil
}

// sendOnPick puts conversation sid's pick into p (sendModel): its launcher, model and effort (an effort sent with the
// message wins), checked and fingerprinted like a message's pick. One that can't run on machine, or runs the other
// agent kind (launcher_kind.go), refuses the message.
func (s *Service) sendOnPick(ctx context.Context, machine, sid string, p map[string]any, pick models.ModelPick, lang i18n.Lang) error {
	return s.models().ApplySendOnPick(ctx, machine, sid, s.conversationModelPurpose(ctx, machine, sid), p, pick, lang)
}

func (s *Service) conversationModelPurpose(ctx context.Context, machine, sid string) string {
	cfg := s.settings(ctx)
	if cfg.Main != "" && cfg.Main == sid && cfg.mainRouteMachine() == machine {
		return models.PurposeMain
	}
	if s.isBackgroundSession(ctx, sid) {
		return models.PurposeSupervise
	}
	if s.larkAgentConversation(ctx, machine, sid) &&
		(!s.larkAgentChannelOrigin(ctx, machine, sid) || s.larkAgentModel().OverrideSaved(ctx)) {
		return models.PurposeLarkAgent
	}
	return "assistant"
}

// startedByTask: sid is a conversation a scheduled task started (origin task), also once it is no task's current
// conversation (a task's "New chat next time", a deleted task): it follows the setting like the current one, which is
// what the apps show for every conversation of that origin (#9248).
func (s *Service) startedByTask(sid string) bool {
	o, ok := s.conversationOrigins()
	return ok && o[sid].origin == OriginTask
}

// isTaskConversation: sid on machine is a scheduled task's own conversation.
func (s *Service) isTaskConversation(ctx context.Context, machine, sid string) bool {
	return slices.ContainsFunc(s.schedule().TaskViews(ctx), func(t TaskView) bool { return t.RunSessionID == sid && t.RunMachineID == machine })
}

// Rename is assistant.rename: the user renames conversation p.SessionID in the app ({title?, tab_name?}). The main
// conversation has no title to change. A new Codex chat follows the saved title through titleSet, with tab
// changes handled separately. A user's title sticks. An extension's title is only a hint (titleHinted).
// An active direction updates its canonical name instead, preserving the ordinary title.
func (s *Service) Rename(ctx context.Context, p RenameParams) (json.RawMessage, error) {
	params := p.Params
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = p.SessionID
	title, _ := params["title"].(string)
	if strings.TrimSpace(title) != "" && s.isMain(ctx, p.SessionID) {
		return nil, badRequest(errRenameMain, s.lang(ctx)) // the apps show the persona there (#1313)
	}
	if c, found := s.session(ctx, p.MachineID, p.SessionID); found && !c.Assistant {
		return s.agentNaming().Rename(ctx, p, c)
	}
	seat, _ := s.activeSupervisor(ctx, p.SessionID)
	directionTitle := strings.TrimSpace(title) != "" && p.Extension == "" &&
		p.MachineID == s.settings(ctx).MachineID && seat.IsDirection()
	if c, _ := s.session(ctx, p.MachineID, p.SessionID); c.Agent == "codex" || directionTitle {
		delete(params, "title") // keep Codex out of the Claude transcript writer (see titleSet)
	}
	out := json.RawMessage(`{"ok":true}`)
	if params["title"] != nil || params["tab_name"] != nil {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := s.call(cctx, p.MachineID, DeviceSessionRename, params, &out); err != nil {
			return nil, err
		}
	}
	switch {
	case directionTitle:
		if err := s.setDirectionName(ctx, p.SessionID, title, directionByUser); err != nil {
			return nil, err
		}
	case strings.TrimSpace(title) == "":
	case p.Extension != "":
		s.titleHinted(p.MachineID, p.SessionID, title)
	default:
		s.titleSet(p.MachineID, p.SessionID, title, titleByUser)
	}
	return out, nil
}

// answerLanguage is what the CLAUDE.md asks the assistant to answer in, and the language the inbox's summaries and
// the conversations' titles are written in: the user's language by its own name, "" for zh-Hans (the prompts then
// say "use Chinese", as they did before i18n).
func answerLanguage(locale string) string { return answerlang.Of(locale) }

func (s *Service) externalSpaceAllowed(ctx context.Context, space string) bool {
	e, ok := s.spaceTrack(ctx, space)
	return ok && (e.Config.Dispatch == nil || e.Config.Dispatch.ExternalAdapters.Allows())
}

func (s *Service) externalMainScope(ctx context.Context, machine, sid string) bool {
	cfg, known := s.savedSettings(ctx)
	cfg = s.effective(ctx, cfg)
	return known && sid != "" && cfg.Main == sid && cfg.mainRouteMachine() == machine && s.externalSessionScope(ctx, machine, sid)
}

func (s *Service) externalSpaceScope(ctx context.Context, machine, sid string) bool {
	if sid == "" || machine == "" {
		return false
	}
	space := ""
	if sess, ok := s.nodeSession(machine, sid); ok {
		space = sess.Space
	} else if sess, ok := s.session(ctx, machine, sid); ok && sess.Assistant && sess.PaneID == "" && sess.Origin != OriginMeeting {
		space = sess.Space
	} else if s.settings(ctx).MachineID != machine {
		return false
	}
	if space == "" {
		space, _ = s.conversationSpace(ctx, sid)
	}
	return s.externalSpaceAllowed(ctx, space) && s.externalSessionScope(ctx, machine, sid)
}

func (s *Service) externalScope(ctx context.Context, machine, sid string) bool {
	return s.externalMainScope(ctx, machine, sid) || s.externalSpaceScope(ctx, machine, sid)
}

func (s *Service) externalSessionScope(ctx context.Context, machine, sid string) bool {
	_, guest, err := s.guestOf(ctx, machine, sid)
	if err != nil || guest {
		return false
	}
	if sess, ok := s.nodeSession(machine, sid); ok {
		if sess.PaneID != "" || sess.Origin == OriginMeeting {
			return false
		}
		if sess.Space != "" && !s.externalSpaceAllowed(ctx, sess.Space) {
			return false
		}
		if sess.Cwd != "" {
			m, known := s.fleetMachine(machine)
			if !known || !m.isAssistant(sess) {
				return false
			}
		}
	}
	return true
}

type externalMainStartKey struct{}

type externalMainStart struct {
	session string
	pick    models.ModelPick
}

// externalMainStartScope is a one-start authority made only by startMain under its lock.
// The persisted handoff, not a client's main flag or session ID, proves the cleared choice.
func (s *Service) externalMainStartScope(ctx context.Context, machine, sid string, pick models.ModelPick) bool {
	start, ok := ctx.Value(externalMainStartKey{}).(externalMainStart)
	if !ok || start.session != sid || start.pick != pick || pick.MachineID != machine || sid == "" {
		return false
	}
	cfg, known := s.savedSettings(ctx)
	cfg = s.effective(ctx, cfg)
	if !known || cfg.Main != "" && (cfg.Main != sid || cfg.mainRouteMachine() != machine) {
		return false
	}
	h, err := s.readHandoff(ctx)
	return err == nil && h.From == "" && h.For == sid && h.Pick != nil && *h.Pick == pick && s.externalSessionScope(ctx, machine, sid)
}

// prepareExternalMain reserves the cleared choice's new ID before any node call. A failed
// start keeps this reservation, so retries and manager restarts cannot change its source.
func (s *Service) prepareExternalMain(ctx context.Context, p StartParams, h mainHandoff) (context.Context, StartParams, mainHandoff, error) {
	if h.Pick == nil || h.Pick.Model == "" {
		return ctx, p, h, i18n.Err("external-adapter.scope_required")
	}
	if h.For == "" {
		h.For = newGuestSessionID()
		if err := s.saveHandoff(ctx, h); err != nil {
			return ctx, p, h, err
		}
	}
	ctx = context.WithValue(ctx, externalMainStartKey{}, externalMainStart{session: h.For, pick: *h.Pick})
	if !s.externalMainStartScope(ctx, h.Pick.MachineID, h.For, *h.Pick) {
		return ctx, p, h, i18n.Err("external-adapter.scope_required")
	}
	conflict := false
	if err := s.models().UpdateModelPick(ctx, h.For, func(current models.ModelPick, had bool) (*models.ModelPick, bool) {
		if had && current != *h.Pick {
			conflict = true
			return nil, false // the user changed this reserved conversation while its start was being retried
		}
		return h.Pick, true
	}); err != nil {
		return ctx, p, h, err
	}
	if conflict {
		return ctx, p, h, i18n.Err("external-adapter.scope_required")
	}
	ctx, err := s.models().ExternalPickContext(ctx, h.Pick.MachineID, h.For, *h.Pick)
	if err != nil {
		return ctx, p, h, err
	}
	p.MachineID, p.NewSessionID = h.Pick.MachineID, h.For
	return ctx, p, h, nil
}

type externalSpaceStartKey struct{}
type externalSpaceStart struct {
	machine, session, space string
	pick                    models.ModelPick
}

func (s *Service) externalSpaceStartScope(ctx context.Context, machine, sid string, pick models.ModelPick) bool {
	st, ok := ctx.Value(externalSpaceStartKey{}).(externalSpaceStart)
	return ok && st.machine == machine && st.session == sid && st.pick == pick && pick.MachineID == machine && sid != "" &&
		s.externalSpaceAllowed(ctx, st.space) && s.externalSessionScope(ctx, machine, sid)
}

func (s *Service) externalStartScope(ctx context.Context, machine, sid string, pick models.ModelPick) bool {
	return s.externalMainStartScope(ctx, machine, sid, pick) || s.externalSpaceStartScope(ctx, machine, sid, pick)
}

func (s *Service) prepareExternalSpace(ctx context.Context, machine string, p StartParams) (context.Context, StartParams, *models.ModelPick, func(), error) {
	if p.GuestTools != nil || p.Purpose != "" || !s.externalSpaceAllowed(ctx, p.Space) {
		return ctx, p, nil, nil, i18n.Err("external-adapter.scope_required")
	}
	e, err := s.models().ExternalTarget(ctx, machine, p.Launcher)
	if err != nil {
		return ctx, p, nil, nil, err
	}
	if p.Model, err = models.ExternalModel(e, p.Model); err != nil {
		return ctx, p, nil, nil, err
	}
	p.NewSessionID = cmp.Or(p.NewSessionID, newGuestSessionID())
	pick := models.ModelPick{MachineID: machine, Launcher: p.Launcher, Model: p.Model, Effort: p.Effort, Runtime: p.Runtime, Channel: p.Channel, At: time.Now().UTC(), Source: assistantwire.ModelPickSourceStart}
	ctx = context.WithValue(ctx, externalSpaceStartKey{}, externalSpaceStart{machine: machine, session: p.NewSessionID, space: p.Space, pick: pick})
	if err := s.models().SetModelPick(ctx, p.NewSessionID, &pick); err != nil {
		return ctx, p, nil, nil, err
	}
	cleanup := func() { _ = s.models().SetModelPick(context.WithoutCancel(ctx), p.NewSessionID, nil) }
	if ctx, err = s.models().ExternalPickContext(ctx, machine, p.NewSessionID, pick); err != nil {
		cleanup()
		return ctx, p, nil, nil, err
	}
	return ctx, p, &pick, cleanup, nil
}
