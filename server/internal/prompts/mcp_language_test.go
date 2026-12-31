package prompts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Recorded from the unlocalized upstream tool inventory, including task_plan
// ownership (#13362), agent_supervise leader adoption (#13357), default
// cross-machine/cross-harness A2A subagent launches (#14215), and the Agent
// presets an Agent starts another on (#14672). This covers the description
// and schema of every tool, not only a representative golden.
func TestMCPLegacyBytes(t *testing.T) {
	raw, err := os.ReadFile("testdata/mcp_legacy.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]string
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatal(err)
	}
	// These tools were introduced after the legacy inventory was frozen.
	newTools := []string{"direction_get", "bgjob_register", "bgjob_update", "bgjob_status", "bgjob_ack", "decision_record", "decisions_query", "space_state_update", "lark_image", "ask_user_withdraw", "conversations_switch", "health_strength", "health_devices_query", "health_tell_list", "health_tell_receive", "health_workout_receipt", "health_workout_report", "file_transfer", "a2a_read", "page", "model_profile_capture", "model_profile_deactivate", "model_profile_clear", "model_probe", "launcher_import", "external_sources_read", "external_sources_write", "watch_source", "bot_group_reply", "todo_split", "todo_merge", "todo_external_run", "todo_evidence_add", "browser_fetch_download", "mail_move", "orca_bot_list", "orca_bot_read", "orca_bot_send", "agent_modes", "kb_agent_search", "kb_agent_read", "cloud_hosts", "cloud_host_action", "rulebook_read", "schedule_run_quiet", "owner_messages", "todo_visual", "home_terminal_read", "kb_graph", "kb_relations"}
	newTools = append(newTools, "mail_mailboxes")
	newTools = append(newTools, personalTodoTools...)
	newTools = append(newTools, taskKernelTools...)
	newTools = append(newTools, workspaceConfigTools...)
	newTools = append(newTools, workspaceOrchestrationTools...)
	newTools = append(newTools, workspaceGovernanceTools...)
	newTools = append(newTools, workspaceProgressTools...)
	newTools = append(newTools, workspaceOKRTools...)
	newTools = append(newTools, "resource_lane", "resource_lane_control")
	newTools = append(newTools, "expand_event", "agent_communication", "inbox_reconcile", "inbox_list", "inbox_get", "wait_until")
	newTools = append(newTools, "extension_discover", "propose_external_actions")
	// MCP protocol folding meta-tools (#23568): synthesized by personad mcp, their definitions live under
	// mcp/fold/ and are loaded like every other MCP prompt.
	newTools = append(newTools, "persona_tools_search", "persona_tool_call")
	// Local Code Mode orchestrator: synthesized by personad mcp, definition under mcp/code/.
	newTools = append(newTools, "code_exec")
	// The voice model's quick read-only tools and the bound conversation's controls (#33179).
	newTools = append(newTools, "voice_kb_get", "voice_todo_list", "voice_schedule_list", "voice_get_status", "voice_stop_target", "voice_answer_card")
	// The listen-only session's one tool (hybrid listening, #33626).
	newTools = append(newTools, "avatar_motion")
	newTools = append(newTools, "message_react")
	// The assistant's meeting bookings from the chat (#34156).
	newTools = append(newTools, meetingBookingTools...)
	newTools = append(newTools, "remain_silent", "change_look", "avatar_expression", "task_dispatch", "agent_send_advanced", "space_local_review", "meeting_artifacts", "meeting_read_doc", "channel_reply", "workspace_fork", "memory_remember", "outbound_doc_prepare")
	for _, name := range newTools {
		if _, exists := expected[name]; exists {
			t.Fatalf("%s is not a legacy tool", name)
		}
	}
	if len(expected)+len(newTools) != len(mcpTools()) {
		t.Fatal("legacy inventory changed; classify new tools explicitly")
	}
	for name, want := range expected {
		for _, lang := range []string{"", "zh-Hans"} {
			tool := Tool(name, lang)
			digest := sha256.Sum256([]byte(tool.Description + "\x00" + string(tool.InputSchema)))
			if got := hex.EncodeToString(digest[:]); got != want {
				t.Errorf("%s/%s: legacy digest = %s, want %s", name, lang, got, want)
			}
		}
	}
}

func TestMCPWorkspaceForkGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_workspace_fork.json", "workspace_fork")
}

func TestMCPOutboundDocPrepareGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_outbound_doc_prepare.json", "outbound_doc_prepare")
}

func TestMCPScheduleRunQuietGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_schedule_run_quiet.json", "schedule_run_quiet")
}

func TestMCPRemainSilentGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_remain_silent.json", "remain_silent")
}

func TestMCPChangeLookGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_change_look.json", "change_look")
}

func TestMCPAvatarExpressionGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_avatar_expression.json", "avatar_expression")
}

func TestMCPMeetingArtifactsAndReadDocGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_meeting_artifacts.json", "meeting_artifacts", "meeting_read_doc")
}

func TestMCPChannelReplyGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_channel_reply.json", "channel_reply")
}

func TestMCPResourceLaneGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_resource_lane.json", "resource_lane", "resource_lane_control")
}

func TestMCPExpandEventGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_expand_event.json", "expand_event")
}

func TestMCPHomeTerminalReadGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_home_terminal_read.json", "home_terminal_read")
}

func TestMCPExtensionDiscoverGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_extension_discover.json", "extension_discover")
}

func TestMCPWatchSourceGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_watch_source.json", "watch_source")
}

func TestMCPAgentKnowledgeGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_agent_knowledge.json", "kb_agent_search", "kb_agent_read")
}

var personalTodoTools = []string{"personal_todo_list", "personal_todo_create", "personal_todo_update", "personal_todo_complete", "personal_todo_delegate"}

func TestMCPPersonalTodoGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_personal_todos.json", personalTodoTools...)
}

var taskKernelTools = []string{
	"task_list", "task_get", "task_create", "task_update", "task_complete", "task_reopen", "task_delete",
	"task_gates", "task_links", "task_decisions", "task_external_run",
}

func TestMCPTaskKernelGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_task_kernel.json", taskKernelTools...)
}

func TestTaskGetCompactReadExamples(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		desc := SOTATool("task_get", lang).Description
		single, batch, ok := strings.Cut(desc, "\nids=")
		if !ok || !strings.Contains(single, "id=") || !strings.Contains(single, "view=") ||
			!strings.Contains(batch, "no view") || strings.Contains(batch, "view=") {
			t.Errorf("task_get/%s lost the single and batch examples: %q", lang, desc)
		}
	}
}

var workspaceConfigTools = []string{"workspace_directions", "workspace_profiles", "workspace_attention_prefs"}

func TestMCPWorkspaceConfigGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_workspace_config.json", workspaceConfigTools...)
}

var workspaceOrchestrationTools = []string{
	"workspace_hierarchy_get", "workspace_hierarchy_set", "workspace_split", "workspace_merge",
	"workspace_write_conflicts", "workspace_merge_train",
}

func TestMCPWorkspaceOrchestrationGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_workspace_orchestration.json", workspaceOrchestrationTools...)
}

var workspaceGovernanceTools = []string{
	"workspace_decision_groups", "workspace_decisions_batch", "workspace_reorganize", "workspace_retitle", "workspace_task_trace",
}

func TestMCPWorkspaceGovernanceGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_workspace_governance.json", workspaceGovernanceTools...)
}

var workspaceProgressTools = []string{
	"workspace_progress", "workspace_progress_read", "workspace_progress_write", "workspace_progress_done",
	"workspace_sorting_items", "workspace_sorting_apply", "workspace_sorting_done",
}

var meetingBookingTools = []string{"meeting_upcoming", "meeting_book", "meeting_bookings", "meeting_cancel"}

func TestMCPMeetingBookingGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_meeting_bookings.json", meetingBookingTools...)
}

func TestMCPWorkspaceProgressGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_workspace_progress.json", workspaceProgressTools...)
}

var workspaceOKRTools = []string{
	"workspace_okr_get",
}

func TestMCPWorkspaceOKRGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_workspace_okr.json", workspaceOKRTools...)
}

func checkMCPLanguageGolden(t *testing.T, path string, names ...string) {
	t.Helper()
	got := make(map[string]MCPTool)
	for _, name := range names {
		for _, lang := range []string{"en", "zh-Hans", "ja"} {
			got[name+"/"+lang] = Tool(name, lang)
		}
	}
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(want) {
		t.Fatalf("%s changed; rerun with UPDATE_GOLDEN=1 and review the diff", path)
	}
}

func withoutDescriptions(v any) any {
	switch x := v.(type) {
	case map[string]any:
		delete(x, "description")
		for k, value := range x {
			x[k] = withoutDescriptions(value)
		}
	case []any:
		for i, value := range x {
			x[i] = withoutDescriptions(value)
		}
	}
	return v
}

func TestMCPSettingsGolden(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_settings.json", "persona_settings")
}

func TestMCPLanguagesKeepSchemasAndSourceContracts(t *testing.T) {
	for name := range mcpTools() {
		var original any
		if err := json.Unmarshal(Tool(name).InputSchema, &original); err != nil {
			t.Fatal(err)
		}
		for _, lang := range []string{"en", "ja"} {
			tool := Tool(name, lang)
			var localized any
			if err := json.Unmarshal(tool.InputSchema, &localized); err != nil {
				t.Fatalf("%s/%s: %v", name, lang, err)
			}
			if tool.Name != name || !reflect.DeepEqual(withoutDescriptions(localized), withoutDescriptions(original)) {
				t.Errorf("%s/%s: schema contract changed", name, lang)
			}
			if tool.Description == Tool(name).Description {
				t.Errorf("%s/%s has no language guidance", name, lang)
			}
		}
	}
	for _, lang := range []string{"en", "ja"} {
		for _, prefix := range []string{"状态：", "停止：", "回答："} {
			if !strings.Contains(Tool("delegate_task", lang).Description, prefix) {
				t.Errorf("%s lost %s", lang, prefix)
			}
		}
		for _, name := range []string{"task_plan", "task_scope", "agent_send", "agent_supervise", "task_review", "leader_progress"} {
			if strings.Contains(string(Tool(name, lang).InputSchema), "Chinese") {
				t.Errorf("%s/%s still requires Chinese output", name, lang)
			}
		}
	}
	for _, literal := range []string{"{{since}}", "{{since_date}}"} {
		if !strings.Contains(Tool("subscription_sources", "en").Description, literal) {
			t.Errorf("lost recipe literal %s", literal)
		}
	}
}

func TestMCPLocalizationPreservesAuthoredToolsAndAliases(t *testing.T) {
	for _, name := range []string{"task_plan", "unknown_tool"} {
		authored := MCPTool{Name: name, Description: "An extension's own definition", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)}
		if got := LocalizeTool(authored, "ja"); !reflect.DeepEqual(got, authored) {
			t.Fatal("rewrote authored tool")
		}
	}
	changedSchema := Tool("task_plan")
	changedSchema.InputSchema = json.RawMessage(`{"type":"object","properties":{"external_only":{"type":"string"}}}`)
	if got := LocalizeTool(changedSchema, "ja"); !reflect.DeepEqual(got, changedSchema) {
		t.Fatal("rewrote a source-specific schema")
	}
	leader := Tool("leader_task_plan")
	leader.Name = "task_plan"
	got := LocalizeTool(leader, "ja")
	if got.Name != "task_plan" || got.Description != Tool("leader_task_plan", "ja").Description {
		t.Fatal("lost restricted leader definition")
	}
	if again := LocalizeTool(got, "en"); again.Description != Tool("leader_task_plan", "en").Description {
		t.Fatal("failed language change")
	}
	raw := Tool("task_plan", "en")
	raw.InputSchema[0] = 'X'
	if Tool("task_plan", "en").InputSchema[0] != '{' {
		t.Fatal("caller mutated cached schema")
	}
}

func TestMCPWaitUntilGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_wait_until.json", "wait_until")
}

func TestMCPAgentCommunicationGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_agent_communication.json", "agent_communication")
}

func TestMCPWatchApprovalRecheckIsOptional(t *testing.T) {
	const option = "recheck_url_if_approval_required"
	for _, name := range []string{"task_review", "wait_until"} {
		for _, lang := range []string{"en", "zh-Hans", "ja"} {
			var schema struct {
				Required   []string `json:"required"`
				Properties map[string]struct {
					Type string `json:"type"`
				} `json:"properties"`
			}
			if err := json.Unmarshal(Tool(name, lang).InputSchema, &schema); err != nil {
				t.Fatalf("%s/%s schema: %v", name, lang, err)
			}
			if schema.Properties[option].Type != "string" || slices.Contains(schema.Required, option) {
				t.Errorf("%s/%s must offer %s as an optional URL string", name, lang, option)
			}
		}
	}
}

func TestMCPTaskReviewSchemaGuidesWakeOn(t *testing.T) {
	for _, lang := range []string{"", "en", "zh-Hans", "ja"} {
		tool := Tool("task_review", lang)
		if !strings.Contains(tool.Description, "evidence.wake_on") {
			t.Errorf("task_review/%s description lacks evidence.wake_on guidance: %q", lang, tool.Description)
		}
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
				Properties  map[string]struct {
					Required   []string                  `json:"required"`
					Properties map[string]map[string]any `json:"properties"`
				} `json:"properties"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("task_review/%s schema: %v", lang, err)
		}
		ev := schema.Properties["evidence"]
		wakeOn, ok := ev.Properties["wake_on"]
		if !ok {
			t.Fatalf("task_review/%s missing evidence.wake_on schema", lang)
		}
		if !reflect.DeepEqual(wakeOn.Required, []string{"source", "chat"}) {
			t.Errorf("task_review/%s wake_on required = %v, want [source chat]", lang, wakeOn.Required)
		}
		for _, field := range []string{"source", "chat", "thread", "from"} {
			if _, exists := wakeOn.Properties[field]; !exists {
				t.Errorf("task_review/%s wake_on missing property %s", lang, field)
			}
		}
		if got, want := wakeOn.Properties["source"]["enum"], []any{"lark", "larkx", "larkcli", "whatsapp"}; !reflect.DeepEqual(got, want) {
			t.Errorf("task_review/%s wake_on.source enum = %v, want %v", lang, got, want)
		}
		if !strings.Contains(ev.Description, "wake_on") || !strings.Contains(schema.Properties["waiting_on"].Description, "wake_on") {
			t.Errorf("task_review/%s waiting_on/evidence descriptions lack wake_on guidance", lang)
		}

		fu := Tool("schedule_followup", lang)
		var fuSchema struct {
			Properties map[string]struct {
				Required   []string                  `json:"required"`
				Properties map[string]map[string]any `json:"properties"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(fu.InputSchema, &fuSchema); err != nil {
			t.Fatalf("schedule_followup/%s schema: %v", lang, err)
		}
		fuWake := fuSchema.Properties["wake_on"]
		if !reflect.DeepEqual(fuWake.Required, []string{"source", "chat"}) {
			t.Errorf("schedule_followup/%s wake_on required = %v, want [source chat]", lang, fuWake.Required)
		}
		if got, want := fuWake.Properties["source"]["enum"], []any{"lark", "larkx", "larkcli", "whatsapp"}; !reflect.DeepEqual(got, want) {
			t.Errorf("schedule_followup/%s wake_on.source enum = %v, want %v", lang, got, want)
		}
	}
}

func TestMCPComputerRunDocumentsLCUTopLevelJS(t *testing.T) {
	for _, lang := range []string{"", "en", "zh-Hans", "ja"} {
		desc := Tool("computer_run", lang).Description
		if !strings.Contains(desc, "Illegal return statement") || !strings.Contains(desc, "top-level `return`") {
			t.Errorf("computer_run/%s description missing LCU top-level return guidance: %q", lang, desc)
		}
	}
}

func TestRoleDispatchToolLocalization(t *testing.T) {
	languages := []string{"", "zh-Hans", "en", "ja"}
	for _, canonical := range []string{"task_plan", "leader_task_plan", "agent_start"} {
		name := canonical
		if name == "leader_task_plan" {
			name = "task_plan"
		}
		t.Run(canonical, func(t *testing.T) {
			for _, src := range languages {
				tool := RoleDispatchTool(canonical, src)
				legacy := Tool(canonical, src)
				tool.Name = name
				var schema struct {
					Properties map[string]struct {
						Items struct{ Properties map[string]json.RawMessage }
					}
				}
				if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
					t.Fatal(err)
				}
				if _, ok := schema.Properties["tasks"].Items.Properties["runtime"]; ok != (name == "task_plan") {
					t.Errorf("unexpected runtime override surface for %s (%s)", canonical, src)
				}
				for _, omitted := range []string{`"launcher":`, `"channel":`} {
					if strings.Contains(string(tool.InputSchema), omitted) || !strings.Contains(string(legacy.InputSchema), omitted) {
						t.Errorf("%s should appear only in the legacy schema (%s)", omitted, src)
					}
				}
				for _, retained := range []string{`"tier":`, `"host":`, `"model":`, `"effort":`, `"speed":`} {
					if !strings.Contains(string(tool.InputSchema), retained) {
						t.Errorf("role dispatch schema omitted %s (%s)", retained, src)
					}
				}
				for _, dst := range languages {
					want := RoleDispatchTool(canonical, dst)
					want.Name = name
					if got := LocalizeTool(tool, dst); !reflect.DeepEqual(got, want) {
						t.Errorf("localized %s to %s lost the built-in role variant", src, dst)
					}
				}
				tool.Description += " Custom description."
				if got := LocalizeTool(tool, "en"); !reflect.DeepEqual(got, tool) {
					t.Error("rewrote a custom tool with a reused role schema")
				}
			}
		})
	}
}

func TestMCPBackgroundJobGoldens(t *testing.T) {
	for _, name := range []string{"bgjob_register", "bgjob_update", "bgjob_status", "bgjob_ack"} {
		t.Run(name, func(t *testing.T) { checkMCPLanguageGolden(t, "testdata/mcp_"+name+".json", name) })
	}
}

func TestSuperviseBackgroundJobsGolden(t *testing.T) {
	var entries []SuperviseEntry
	for _, kind := range []string{"bg_job_alert", "bg_job_escalated", "bg_job_completed"} {
		entries = append(entries, SuperviseEntry{Title: "Import", Kind: kind, Detail: "Job status"})
	}
	got := RenderSupervise(Supervise{Entries: entries, PromptContextDedup: true})
	if in := ParseInjected(got); in == nil || in.State != "supervise" {
		t.Fatal("job digest was not recognized")
	}
	got = strings.TrimSpace(got) + "\n"
	const path = "testdata/supervise_bgjob.golden"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(got), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if want, err := os.ReadFile(path); err != nil || string(want) != got {
		t.Fatalf("supervision golden: %q", got)
	}
}

func TestListScopeSchemaAndBudget(t *testing.T) {
	for name, limit := range map[string]int{"conversations_list": 902, "list_followups": 245} {
		tool := Tool(name, "")
		var schema struct {
			Properties map[string]struct {
				Type string
				Enum []string
			}
			Required []string
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		for _, variant := range []MCPTool{tool, SOTATool(name, "")} {
			if !strings.Contains(variant.Description, "scope=space") && !strings.Contains(string(variant.InputSchema), "scope=space") {
				t.Errorf("%s lacks space guidance", name)
			}
		}
		scope := schema.Properties["scope"]
		if scope.Type != "string" || !slices.Equal(scope.Enum, []string{"own", "space", "main", "all"}) || schema.Properties["space"].Type != "string" || slices.Contains(schema.Required, "scope") || slices.Contains(schema.Required, "space") {
			t.Errorf("%s: invalid optional filters: %s", name, tool.InputSchema)
		}
		raw, err := json.Marshal(map[string]any{"name": name, "description": tool.Description, "input_schema": tool.InputSchema})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d bytes", name, len(raw))
		if len(raw) > limit {
			t.Errorf("%s exceeds %d bytes", name, limit)
		}
	}
}

// Pin the contract including both watch bounds, independent of localized guidance.
func TestTaskReviewSchemaContract(t *testing.T) {
	const want = "44bb0e118a79feb633672384b4cb0b1855501d3fb5df9d43449cbac50cc4ee63"
	var strip func(any)
	strip = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			delete(x, "description")
			for _, item := range x {
				strip(item)
			}
		case []any:
			for _, item := range x {
				strip(item)
			}
		}
	}
	for _, lang := range []string{"", "en", "zh-Hans", "ja"} {
		var schema any
		tool := Tool("task_review", lang)
		if !strings.HasPrefix(tool.Description, "Review tasks.") || !strings.Contains(tool.Description, "Rules: persona-work references/task-review.md") {
			t.Errorf("%s: missing review instructions", lang)
		}
		var fields struct {
			Properties map[string]struct{ Description string }
		}
		if err := json.Unmarshal(tool.InputSchema, &fields); err != nil {
			t.Fatal(err)
		}
		props := fields.Properties
		fallback := "else note"
		if lang == "ja" {
			fallback = "他はメモ"
		}
		if !strings.Contains(props["note"].Description, fallback) || props["reason"].Description != "one sentence" || props["deadline"].Description != "needs reversible" {
			t.Errorf("%s: note, reason or deadline guidance lost", lang)
		}
		for _, text := range []string{"watch: read-only check", "match_regex=Go RE2", "max_wait_s", "stall_after_s"} {
			if !strings.Contains(props["evidence"].Description, text) {
				t.Errorf("%s: missing %q", lang, text)
			}
		}
		if lang == "" {
			raw, err := json.Marshal(map[string]any{"name": tool.Name, "description": tool.Description, "input_schema": tool.InputSchema})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("task_review: %d bytes", len(raw))
			if len(raw) > 7120 {
				t.Errorf("task_review exceeds 7120 bytes")
			}
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		strip(schema)
		raw, err := json.Marshal(schema)
		if err != nil {
			t.Fatal(err)
		}
		got := sha256.Sum256(raw)
		if hex.EncodeToString(got[:]) != want {
			t.Errorf("task_review/%s: schema changed beyond descriptions: %x", lang, got)
		}
	}
}

func TestMCPDelegatedReadGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_delegated_reads.json", "agent_start", "task_plan", "leader_task_plan", "a2a_send", "task_spawn")
}

// Discovery can remove the shared rule only when it is the entire suffix.
func TestMCPLanguageGuidanceSuffix(t *testing.T) {
	for _, lang := range []string{"en", "ja"} {
		guidance := MCPLanguageGuidance(lang)
		for _, tool := range []MCPTool{
			Tool("agent_start", lang),
			RoleDispatchTool("agent_start", lang),
			Tool("report_to_supervisor", lang),
		} {
			body, ok := strings.CutSuffix(tool.Description, guidance)
			if !ok || strings.Contains(body, guidance) {
				t.Errorf("%s/%s: expected shared guidance exactly once at the end", tool.Name, lang)
			}
		}
	}
}
