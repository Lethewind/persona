package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestManifestSlimConfigAndVersion(t *testing.T) {
	var raw struct {
		Version     string `json:"version"`
		Description string `json:"description"`
		Contributes struct {
			MemorySources json.RawMessage `json:"memory_sources"`
			McpServers    []struct {
				Allow []string `json:"allow"`
			} `json:"mcp_servers"`
			McpTools []struct {
				ID          string `json:"id"`
				Description string `json:"description"`
			} `json:"mcp_tools"`
		} `json:"contributes"`
		Configuration struct {
			Properties map[string]struct {
				Title   string `json:"title"`
				Default any    `json:"default"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(manifest, &raw); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if raw.Version == "" || string(raw.Version) != program().Version {
		t.Fatalf("program and packaged manifest versions must match, got %q", raw.Version)
	}
	if len(raw.Contributes.MemorySources) != 0 {
		t.Fatalf("manifest must not declare memory_sources, got %s", string(raw.Contributes.MemorySources))
	}
	if len(raw.Contributes.McpTools) != 12 || len(raw.Contributes.McpServers) != 1 || len(raw.Contributes.McpServers[0].Allow) != 2 {
		t.Fatalf("expected 12 MCP tools and 2 local read tools, got tools=%d servers=%d", len(raw.Contributes.McpTools), len(raw.Contributes.McpServers))
	}

	foundHealthDesc, foundDiagnoseDesc := "", ""
	for _, tool := range raw.Contributes.McpTools {
		if tool.ID == "feishuoncall_health" {
			foundHealthDesc = tool.Description
		}
		if tool.ID == diagnosticTool {
			foundDiagnoseDesc = tool.Description
		}
	}
	if !strings.Contains(foundHealthDesc, "setup") || !strings.Contains(foundHealthDesc, "guide") {
		t.Fatalf("feishuoncall_health description should mention setup and guide, got %q", foundHealthDesc)
	}
	for _, mode := range []string{"Main collection", "Dedicated read-only mode"} {
		if !strings.Contains(foundDiagnoseDesc, mode) {
			t.Errorf("%s description missing %q", diagnosticTool, mode)
		}
	}

	removed := []string{
		"model",
		"worker_machine",
		"worker_model",
		"manage_process",
		"service_dir",
		"base_url",
		"exec_mode",
	}
	for _, k := range removed {
		if _, exists := raw.Configuration.Properties[k]; exists {
			t.Fatalf("deprecated config property %q must be removed from persona-extension.json", k)
		}
	}

	expectedGroups := map[string]string{
		"test_chat_id": "[Core]", "diagnostic_machines": "[Optional]", "trace_directory": "[Archive]", "trace_chat_ids": "[Archive]",
		"owner_join_mode": "[Optional]", "owner_join_profile": "[Optional]", "owner_join_chats": "[Optional]", "owner_join_inviters": "[Optional]",
		"diagnostic_commands": "[Optional]", "alert_title_pattern": "[Optional]", "alert_url_pattern": "[Optional]", "playbook": "[Optional]",
		"evidence_mode":            "[Core]",
		"bot_name":                 "[Core]",
		"lark_profile":             "[Core]",
		"app_id":                   "[Core]",
		"owner_union_id":           "[Recommended]",
		"knowledge_repo_dir":       "[Recommended]",
		"business_skills":          "[Recommended]",
		"bot_owner_open_id":        "[Fallback]",
		"group_messages_only":      "[Optional]",
		"allowed_chat_ids":         "[Optional]",
		"blocked_chat_ids":         "[Optional]",
		"join_debounce_ms":         "[Optional]",
		"alert_critical_auto":      "[Optional]",
		"alert_priority_auto":      "[Optional]",
		"warning_count":            "[Optional]",
		"warning_window_minutes":   "[Optional]",
		"warning_duration_minutes": "[Optional]",
		"alert_auto_reply":         "[Optional]",
		"alert_groups_json":        "[Optional]",
		"incident_groups_json":     "[Optional]",
		"peer_bots_json":           "[Optional]",
		"default_sender_name":      "[Optional]",
		"max_concurrent":           "[Optional]",
		"inbox_all_open":           "[Optional]",
		"triage_rules":             "[Optional]",
		"mention_watcher_enabled":  "[Archive]",
		"archive_db_path":          "[Archive]",
		"mention_policy_path":      "[Archive]",
		"owner_numeric_id":         "[Archive]",
		"owner_open_id":            "[Archive]",
		"max_group_members":        "[Archive]",
	}
	if len(raw.Configuration.Properties) != len(expectedGroups) {
		t.Fatalf("expected %d config properties, got %d", len(expectedGroups), len(raw.Configuration.Properties))
	}
	for key, prefix := range expectedGroups {
		prop, ok := raw.Configuration.Properties[key]
		if !ok {
			t.Fatalf("missing expected config property %q", key)
		}
		if !strings.HasPrefix(prop.Title, prefix) {
			t.Fatalf("property %q title %q must start with %q", key, prop.Title, prefix)
		}
	}
	if got, _ := raw.Configuration.Properties["evidence_mode"].Default.(string); got != modeMain {
		t.Fatalf("manifest evidence_mode default = %q, want %q", got, modeMain)
	}
}

func TestLegacyConfigWithDeprecatedFieldsUnmarshalsCleanly(t *testing.T) {
	legacyJSON := `{
		"bot_name": "测试诊断助手",
		"lark_profile": "custom-profile",
		"app_id": "cli_demo_legacy_001",
		"owner_union_id": "on_demo_legacy_001",
		"model": "old-model",
		"worker_machine": "old-box",
		"worker_model": "old-worker-model",
		"manage_process": true,
		"service_dir": "/tmp/legacy-node",
		"base_url": "https://api.example.com",
		"exec_mode": "local_agy",
		"mention_watcher_enabled": false
	}`
	cfg := defaultExtConfig()
	if err := json.Unmarshal([]byte(legacyJSON), &cfg); err != nil {
		t.Fatalf("legacy config with 7 deprecated fields must unmarshal cleanly: %v", err)
	}
	cfg.normalize()
	if cfg.BotName != "测试诊断助手" || cfg.LarkProfile != "custom-profile" || cfg.AppID != "cli_demo_legacy_001" {
		t.Fatalf("active core fields corrupted after normalize: %+v", cfg)
	}
	if cfg.OwnerUnionID != "on_demo_legacy_001" || cfg.MentionWatcherEnabled {
		t.Fatalf("active optional fields corrupted after normalize: %+v", cfg)
	}
}

func TestResolveSetupGuidePathPrivacyAndRouterBudget(t *testing.T) {
	// 1. Dynamic resolution from installed layout: <ext_root>/bin/feishu-oncall-<os>-<arch> -> <ext_root>/assets/prompts/setup-guide.md
	fakeRoot := t.TempDir()
	fakeBin := filepath.Join(fakeRoot, "bin", "feishu-oncall-linux-amd64")
	fakeGuide := filepath.Join(fakeRoot, "assets", "prompts", "setup-guide.md")
	if err := os.MkdirAll(filepath.Dir(fakeBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(fakeGuide), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeGuide, []byte("# setup guide\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := resolveSetupGuidePathFrom(fakeBin, t.TempDir()); got != fakeGuide {
		t.Fatalf("expected %q, got %q", fakeGuide, got)
	}
	if got := resolvePromptDocPathFrom(fakeBin, t.TempDir(), "../secret.md"); got != "" {
		t.Fatalf("expected traversal filename rejected, got %q", got)
	}
	if got := resolveSetupGuidePathFrom(filepath.Join(t.TempDir(), "bin", "feishu-oncall"), t.TempDir()); got != "" {
		t.Fatalf("expected empty path when setup-guide.md missing, got %q", got)
	}

	// 2. Real repo assets/prompts/setup-guide.md resolves cleanly and passes content & privacy checks.
	realGuide := resolveSetupGuidePath()
	if realGuide == "" || !strings.HasSuffix(realGuide, filepath.Join("assets", "prompts", "setup-guide.md")) {
		t.Fatalf("expected real setup-guide.md path, got %q", realGuide)
	}
	guideRaw, err := os.ReadFile(realGuide)
	if err != nil {
		t.Fatalf("read %s: %v", realGuide, err)
	}
	guideText := string(guideRaw)
	for _, want := range []string{
		"feishuoncall_health",
		"/open-apis/authen/v1/user_info",
		"owner_union_id",
		"bot_owner_open_id",
		"mention_watcher_enabled=false",
		"read -rs",
		"feishuoncall_policy_update",
		"setup_status=ready",
		"is_owner",
	} {
		if !strings.Contains(guideText, want) {
			t.Fatalf("assets/prompts/setup-guide.md missing %q", want)
		}
	}

	forbiddenPatterns := []*regexp.Regexp{
		regexp.MustCompile(`/` + `home/[A-Za-z0-9._-]+`),
		regexp.MustCompile(`/` + `Users/[A-Za-z0-9._-]+`),
		regexp.MustCompile(`/(?:srv|data[0-9]+)/`),
		regexp.MustCompile(`\bou_[0-9a-f]{16,}\b`),
		regexp.MustCompile(`\bon_[0-9a-f]{16,}\b`),
		regexp.MustCompile(`\bcli_[0-9a-f]{16,}\b`),
		regexp.MustCompile(`\boc_[0-9a-f]{16,}\b`),
		regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`),
		regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`),
	}
	for _, re := range forbiddenPatterns {
		if m := re.FindString(guideText); m != "" {
			t.Fatalf("assets/prompts/setup-guide.md matched forbidden privacy pattern %q", m)
		}
	}

	// 3. assets/prompts/oncall-router.md stays strictly <= 6144 bytes and routes setup requests to setup_guide_path.
	routerRaw, err := os.ReadFile("assets/prompts/oncall-router.md")
	if err != nil {
		t.Fatalf("read assets/prompts/oncall-router.md: %v", err)
	}
	if len(routerRaw) > 6144 {
		t.Fatalf("assets/prompts/oncall-router.md exceeds 6144 byte hard limit: %d bytes", len(routerRaw))
	}
	routerText := string(routerRaw)
	for _, want := range []string{"feishuoncall_health", "needs_config", "setup_guide_path"} {
		if !strings.Contains(routerText, want) {
			t.Fatalf("assets/prompts/oncall-router.md missing %q", want)
		}
	}
}

func TestFeishuOncallHealthDiagnosticScenarios(t *testing.T) {
	ctx := context.Background()
	realGuide := resolveSetupGuidePath()
	if realGuide == "" {
		t.Fatal("expected assets/prompts/setup-guide.md to resolve in repo cwd")
	}

	callHealth := func(t *testing.T, cfgMap map[string]any, readyChannels bool) string {
		t.Helper()
		dir := t.TempDir()
		cfgMap["data_dir"] = dir
		rawCfg, err := json.Marshal(cfgMap)
		if err != nil {
			t.Fatal(err)
		}
		a := newExtensionApp("诊断助手")
		a.disableConsumers = true
		a.customBotLarkAPI = makeMockBotLarkAPI(nil)
		t.Cleanup(a.close)

		if _, err := a.init(ctx, &ext.Init{InitializeParams: wire.InitializeParams{Config: rawCfg}}, nil); err != nil {
			t.Fatalf("init: %v", err)
		}
		if readyChannels {
			a.currentBot().setChannelReady("im.message.receive_v1", true)
			a.currentBot().setChannelReady("im.chat.member.bot.added_v1", true)
			a.currentBot().setChannelReady("card.action.trigger", true)
		}
		res, err := a.mcpCall(ctx, wire.MCPToolCallParams{Contribution: "feishuoncall_health"})
		if err != nil {
			t.Fatalf("feishuoncall_health: %v", err)
		}
		return res.Text
	}

	t.Run("ready_no_sensitive_echo", func(t *testing.T) {
		kdir := t.TempDir()
		archiveFile := filepath.Join(t.TempDir(), "messages.db")
		if err := os.WriteFile(archiveFile, []byte("sqlite"), 0o600); err != nil {
			t.Fatal(err)
		}
		const (
			secretUnion   = "on_example_fake_sensitive_union_001"
			secretBotOpen = "ou_example_fake_sensitive_bot_002"
			secretUsrOpen = "ou_example_fake_sensitive_user_003"
			secretNumID   = "1000000000000000003"
		)
		txt := callHealth(t, map[string]any{
			"app_id":                  "cli_demo_ready_001",
			"evidence_mode":           modeNormal,
			"bot_name":                "诊断助手",
			"lark_profile":            "feishu-oncall",
			"owner_union_id":          secretUnion,
			"bot_owner_open_id":       secretBotOpen,
			"owner_open_id":           secretUsrOpen,
			"owner_numeric_id":        secretNumID,
			"knowledge_repo_dir":      kdir,
			"business_skills":         "demo-skill-a,demo-skill-b",
			"mention_watcher_enabled": true,
			"archive_db_path":         archiveFile,
		}, true)

		for _, want := range []string{
			"取证方式：" + modeNormal,
			"配置状态：setup_status=ready",
			"核心项：app_id=已配置 bot_name=已配置 lark_profile=已配置",
			"推荐项：owner_identity(owner_union_id=已配置, bot_owner_open_id=已配置) knowledge_repo_dir=已配置(存在) business_skills=已配置",
			"可选 L0 增强（仅消息归档）：mention_watcher_enabled=true archive_db=自定义路径·存在 owner_open_id=已配置 owner_numeric_id=已配置",
			"setup_guide_path：" + realGuide,
		} {
			if !strings.Contains(txt, want) {
				t.Fatalf("ready output missing %q:\n%s", want, txt)
			}
		}
		for _, forbidden := range []string{
			secretUnion,
			secretBotOpen,
			secretUsrOpen,
			secretNumID,
			kdir,
			archiveFile,
			"demo-skill-a",
			"诊断工具：logs=disabled trace=disabled alarm_rule=disabled",
			"如需帮用户配置",
			"未检测到 消息归档 数据库",
		} {
			if strings.Contains(txt, forbidden) {
				t.Fatalf("ready output leaked or unexpectedly contained %q:\n%s", forbidden, txt)
			}
		}
	})

	t.Run("explicit_main_evidence_mode_shows_diagnostic_tools", func(t *testing.T) {
		txt := callHealth(t, map[string]any{
			"app_id":                  "cli_demo_diag_mode",
			"evidence_mode":           modeMain,
			"owner_union_id":          "on_demo_diag_owner",
			"mention_watcher_enabled": false,
		}, true)
		for _, want := range []string{
			"取证方式：" + modeMain,
			"诊断工具：logs=disabled trace=disabled alarm_rule=disabled",
			"配置状态：setup_status=ready",
		} {
			if !strings.Contains(txt, want) {
				t.Fatalf("explicit main mode output missing %q:\n%s", want, txt)
			}
		}
	})

	t.Run("needs_config_missing_app_id", func(t *testing.T) {
		txt := callHealth(t, map[string]any{
			"app_id":                  "",
			"mention_watcher_enabled": false,
		}, false)
		for _, want := range []string{
			"配置状态：setup_status=needs_config",
			"核心项：app_id=缺失 bot_name=已配置 lark_profile=已配置",
			"推荐项：owner_identity(owner_union_id=未配置, bot_owner_open_id=未配置) knowledge_repo_dir=未配置 business_skills=未配置",
			"setup_guide_path：" + realGuide,
			fmt.Sprintf("For setup, use Read to follow `%s`.", realGuide),
		} {
			if !strings.Contains(txt, want) {
				t.Fatalf("needs_config output missing %q:\n%s", want, txt)
			}
		}
		if strings.Contains(txt, "未检测到 消息归档 数据库") {
			t.Fatalf("disabled mention_watcher must not emit missing 消息归档 db hint:\n%s", txt)
		}
	})

	t.Run("ready_but_missing_owner_identity", func(t *testing.T) {
		missingRepo := filepath.Join(t.TempDir(), "does-not-exist-repo")
		txt := callHealth(t, map[string]any{
			"app_id":                  "cli_demo_no_owner",
			"knowledge_repo_dir":      missingRepo,
			"mention_watcher_enabled": false,
		}, true)
		for _, want := range []string{
			"配置状态：setup_status=ready（推荐补齐 owner_union_id 或 bot_owner_open_id 以精准识别主人 is_owner）",
			"owner_identity(owner_union_id=未配置, bot_owner_open_id=未配置)",
			"knowledge_repo_dir=已配置(路径不存在)",
			fmt.Sprintf("For setup, use Read to follow `%s`.", realGuide),
		} {
			if !strings.Contains(txt, want) {
				t.Fatalf("missing_owner_identity output missing %q:\n%s", want, txt)
			}
		}
		if strings.Contains(txt, missingRepo) {
			t.Fatalf("health output must not echo knowledge_repo_dir path %q:\n%s", missingRepo, txt)
		}
	})

	t.Run("mention_watcher_enabled_without_archive_db", func(t *testing.T) {
		missingDB := filepath.Join(t.TempDir(), "absent-messages.db")
		txt := callHealth(t, map[string]any{
			"app_id":                  "cli_demo_no_archive",
			"owner_union_id":          "on_demo_valid_owner",
			"mention_watcher_enabled": true,
			"archive_db_path":         missingDB,
		}, true)
		for _, want := range []string{
			"配置状态：setup_status=ready",
			"可选 L0 增强（仅消息归档）：mention_watcher_enabled=true archive_db=自定义路径·未检测到 owner_open_id=未配置 owner_numeric_id=未配置",
			"提示：未检测到 消息归档 数据库；若不需要 @本人 自动拉群，可设 mention_watcher_enabled=false 并忽略这 6 项配置",
		} {
			if !strings.Contains(txt, want) {
				t.Fatalf("missing_archive_db output missing %q:\n%s", want, txt)
			}
		}
		if strings.Contains(txt, missingDB) || strings.Contains(txt, "on_demo_valid_owner") {
			t.Fatalf("health output leaked archive path or owner_union_id:\n%s", txt)
		}
	})
}
