package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type extConfig struct {
	TestChat           string   `json:"test_chat_id"`
	Machines           []string `json:"diagnostic_machines"`
	TraceRoot          string   `json:"trace_directory"`
	TraceChats         string   `json:"trace_chat_ids"`
	JoinMode           string   `json:"owner_join_mode"`
	JoinProfile        string   `json:"owner_join_profile"`
	JoinInviters       string   `json:"owner_join_inviters"`
	JoinChats          string   `json:"owner_join_chats"`
	DiagnosticCommands string   `json:"diagnostic_commands"`
	AlertURLPattern    string   `json:"alert_url_pattern"`
	AlertTitlePattern  string   `json:"alert_title_pattern"`
	Playbook           string   `json:"playbook"`

	EvidenceMode          string `json:"evidence_mode"`
	JoinDebounceMS        int    `json:"join_debounce_ms"`
	BotName               string `json:"bot_name"`
	LarkProfile           string `json:"lark_profile"`
	AppID                 string `json:"app_id"`
	BusinessSkills        string `json:"business_skills,omitempty"`
	KnowledgeRepoDir      string `json:"knowledge_repo_dir,omitempty"`
	AlertCriticalAuto     bool   `json:"alert_critical_auto"`
	AlertPriorityAuto     bool   `json:"alert_priority_auto"`
	WarningCount          int    `json:"warning_count"`
	WarningWindow         int    `json:"warning_window_minutes"`
	WarningDuration       int    `json:"warning_duration_minutes"`
	AlertAutoReply        bool   `json:"alert_auto_reply"`
	AlertGroupsJSON       string `json:"alert_groups_json,omitempty"`
	IncidentGroupsJSON    string `json:"incident_groups_json,omitempty"`
	PeerBotsJSON          string `json:"peer_bots_json,omitempty"`
	GroupMessagesOnly     bool   `json:"group_messages_only,omitempty"`
	AllowedChatIDs        string `json:"allowed_chat_ids,omitempty"`
	BlockedChatIDs        string `json:"blocked_chat_ids,omitempty"`
	DefaultSenderName     string `json:"default_sender_name,omitempty"`
	MaxConcurrent         int    `json:"max_concurrent"`
	InboxAllOpen          bool   `json:"inbox_all_open"`
	TriageRules           string `json:"triage_rules,omitempty"`
	MentionWatcherEnabled bool   `json:"mention_watcher_enabled"`
	ArchiveDBPath         string `json:"archive_db_path"`
	MentionPolicyPath     string `json:"mention_policy_path"`
	OwnerNumericID        string `json:"owner_numeric_id"`
	OwnerOpenID           string `json:"owner_open_id"`
	OwnerUnionID          string `json:"owner_union_id"`
	BotOwnerOpenID        string `json:"bot_owner_open_id"`
	MaxGroupMembers       int    `json:"max_group_members"`
	DataDir               string `json:"data_dir,omitempty"`
}

func resolveUserHomeDir() string {
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return strings.TrimSpace(home)
	}
	if home := strings.TrimSpace(os.Getenv("HOME")); home != "" {
		return home
	}
	return ""
}

func expandHomePath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if trimmed == "~" {
		if home := resolveUserHomeDir(); home != "" {
			return home
		}
		return trimmed
	}
	if strings.HasPrefix(trimmed, "~/") {
		if home := resolveUserHomeDir(); home != "" {
			return filepath.Join(home, trimmed[2:])
		}
		return trimmed
	}
	return trimmed
}

type extensionHomeResolution struct {
	Home           string
	LegacyFallback bool
}

func isSandboxedEnv() bool {
	for _, key := range []string{
		"PERSONA_EXTENSION_SANDBOXED",
		"PERSONA_EXTENSION_SANDBOX",
		"PERSONA_SANDBOX",
		"PERSONA_AGENT_SANDBOX",
		"PERSONA_AGENT_SANDBOXED",
	} {
		switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
		case "1", "true", "yes", "on":
			return true
		}
	}
	return false
}

func hasExtensionLedger(dir string) bool {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return false
	}
	dbPath := filepath.Join(dir, ".local", "share", "feishu-oncall-agent", "oncall.db")
	st, err := os.Lstat(dbPath)
	return err == nil && st.Mode().IsRegular()
}

// resolveExtensionHome keeps the ledger, bot profile and socket under PERSONA_EXTENSION_DATA
// for sandboxed runs, initialized data dirs, and fresh installs, while safely falling back to
// the legacy host user home when upgrading an unsandboxed host with existing local state.
func resolveExtensionHome() extensionHomeResolution {
	extData := strings.TrimSpace(os.Getenv("PERSONA_EXTENSION_DATA"))
	userHome := resolveUserHomeDir()
	if extData == "" {
		return extensionHomeResolution{Home: userHome}
	}
	if isSandboxedEnv() {
		return extensionHomeResolution{Home: extData}
	}
	if userHome == "" || filepath.Clean(userHome) == filepath.Clean(extData) {
		return extensionHomeResolution{Home: extData}
	}
	if _, err := os.Lstat(filepath.Join(extData, ".lark-cli")); !os.IsNotExist(err) || hasExtensionLedger(extData) {
		return extensionHomeResolution{Home: extData}
	}
	if hasExtensionLedger(userHome) {
		return extensionHomeResolution{Home: userHome, LegacyFallback: true}
	}
	return extensionHomeResolution{Home: extData}
}

// The extension ledger, bot profile and socket stay together across sandbox changes.
func extensionHome() string {
	return resolveExtensionHome().Home
}

func defaultDataDir() string {
	if env := strings.TrimSpace(os.Getenv("FEISHU_ONCALL_DATA_DIR")); env != "" {
		return expandHomePath(env)
	}
	if home := extensionHome(); home != "" {
		return filepath.Join(home, ".local", "share", "feishu-oncall-agent")
	}
	return filepath.Join(os.TempDir(), "feishu-oncall-agent")
}

func defaultExtConfig() extConfig {
	return extConfig{
		AlertCriticalAuto:     true,
		AlertPriorityAuto:     true,
		WarningCount:          3,
		WarningWindow:         10,
		WarningDuration:       15,
		AlertAutoReply:        false,
		GroupMessagesOnly:     true,
		EvidenceMode:          modeMain,
		BotName:               "诊断助手",
		LarkProfile:           "feishu-oncall",
		AppID:                 "",
		JoinDebounceMS:        3000,
		KnowledgeRepoDir:      "",
		PeerBotsJSON:          "",
		BlockedChatIDs:        "",
		DefaultSenderName:     "主 Agent 派发",
		MaxConcurrent:         8,
		InboxAllOpen:          false,
		TriageRules:           "凡标有「需改码」「P0」「待纠偏」的 On-call 技术排障 Case 均归为 Needs you 待拍板；纯配置说明或非服务端问题的只读结单归为 FYI。",
		MentionWatcherEnabled: false,
		ArchiveDBPath:         expandHomePath("~/.feishu-oncall/messages.db"),
		MentionPolicyPath:     expandHomePath("~/.feishu-oncall/mention-router-policy.json"),
		OwnerNumericID:        "",
		OwnerOpenID:           "",
		OwnerUnionID:          "",
		BotOwnerOpenID:        "",
		MaxGroupMembers:       300,
		DataDir:               defaultDataDir(),
	}
}

func (c *extConfig) normalize() {
	def := defaultExtConfig()
	if c.EvidenceMode == "" {
		c.EvidenceMode = def.EvidenceMode
	}
	if strings.TrimSpace(c.BotName) == "" {
		c.BotName = def.BotName
	}
	if strings.TrimSpace(c.LarkProfile) == "" {
		c.LarkProfile = def.LarkProfile
	}
	c.AppID = strings.TrimSpace(c.AppID)
	if c.JoinDebounceMS <= 0 {
		c.JoinDebounceMS = def.JoinDebounceMS
	}
	c.KnowledgeRepoDir = expandHomePath(c.KnowledgeRepoDir)
	c.PeerBotsJSON = strings.TrimSpace(c.PeerBotsJSON)
	c.AllowedChatIDs = strings.TrimSpace(c.AllowedChatIDs)
	c.BlockedChatIDs = strings.TrimSpace(c.BlockedChatIDs)
	if strings.TrimSpace(c.TriageRules) == "" {
		c.TriageRules = def.TriageRules
	} else {
		c.TriageRules = strings.TrimSpace(c.TriageRules)
	}
	if strings.TrimSpace(c.DefaultSenderName) == "" {
		c.DefaultSenderName = def.DefaultSenderName
	} else {
		c.DefaultSenderName = strings.TrimSpace(c.DefaultSenderName)
	}
	if c.MaxConcurrent <= 0 {
		c.MaxConcurrent = def.MaxConcurrent
	}
	if strings.TrimSpace(c.ArchiveDBPath) == "" {
		c.ArchiveDBPath = def.ArchiveDBPath
	} else {
		c.ArchiveDBPath = expandHomePath(c.ArchiveDBPath)
	}
	if strings.TrimSpace(c.MentionPolicyPath) == "" {
		c.MentionPolicyPath = def.MentionPolicyPath
	} else {
		c.MentionPolicyPath = expandHomePath(c.MentionPolicyPath)
	}
	c.OwnerNumericID = strings.TrimSpace(c.OwnerNumericID)
	c.OwnerOpenID = strings.TrimSpace(c.OwnerOpenID)
	c.OwnerUnionID = strings.TrimSpace(c.OwnerUnionID)
	c.BotOwnerOpenID = strings.TrimSpace(c.BotOwnerOpenID)
	if c.MaxGroupMembers <= 0 {
		c.MaxGroupMembers = def.MaxGroupMembers
	}
	if strings.TrimSpace(c.DataDir) == "" {
		c.DataDir = def.DataDir
	} else {
		c.DataDir = expandHomePath(c.DataDir)
	}
}

var skillNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,95}$`)

// Only configured skill names may enter the routing instructions.
func (c extConfig) skillHint() string {
	var names []string
	for _, item := range strings.Split(c.BusinessSkills, ",") {
		if name := strings.TrimSpace(item); skillNameRE.MatchString(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "团队业务 Skill（按问题选择，须已安装）：" + strings.Join(names, "、") + "。"
}

func (c extConfig) EffectiveSenderName() string {
	if s := strings.TrimSpace(c.DefaultSenderName); s != "" {
		return s
	}
	return "主 Agent 派发"
}

func (c extConfig) ParsedAllowedChatIDs() map[string]bool {
	return parseChatIDs(c.AllowedChatIDs)
}

func (c extConfig) ParsedBlockedChatIDs() map[string]bool {
	return parseChatIDs(c.BlockedChatIDs)
}

func parseChatIDs(raw string) map[string]bool {
	out := map[string]bool{}
	if raw == "" {
		return out
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	})
	for _, f := range fields {
		if id := strings.TrimSpace(f); id != "" {
			out[id] = true
		}
	}
	return out
}

func (c extConfig) ParsedPeerBots() map[string]string {
	out := map[string]string{}
	raw := strings.TrimSpace(c.PeerBotsJSON)
	if raw == "" {
		return out
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return out
	}
	for k, v := range parsed {
		id := strings.TrimSpace(k)
		name := strings.TrimSpace(v)
		if id != "" && name != "" {
			out[id] = name
		}
	}
	return out
}

func (c extConfig) DBPath() string {
	return filepath.Join(c.effectiveDataDir(), "oncall.db")
}

func (c extConfig) MemoryDir() string {
	return filepath.Join(c.effectiveDataDir(), "memory")
}

func (c extConfig) CasesDir() string {
	return filepath.Join(c.MemoryDir(), "cases")
}

func (c extConfig) AttachmentsDir() string {
	return filepath.Join(c.effectiveDataDir(), "attachments")
}

func (c extConfig) SocketPath() string {
	if env := strings.TrimSpace(os.Getenv("FEISHU_ONCALL_SOCKET_PATH")); env != "" {
		return socketPath(env)
	}
	if c.effectiveDataDir() != defaultDataDir() {
		return filepath.Join(c.effectiveDataDir(), "feishu-oncall.sock")
	}
	return defaultSocketPath()
}

func socketPath(path string) string {
	if rel, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(extensionHome(), rel)
	}
	return path
}

func defaultSocketPath() string {
	if env := strings.TrimSpace(os.Getenv("FEISHU_ONCALL_SOCKET_PATH")); env != "" {
		return socketPath(env)
	}
	return socketPath("~/feishu-oncall.sock")
}

func (c extConfig) effectiveDataDir() string {
	if strings.TrimSpace(c.DataDir) != "" {
		return expandHomePath(c.DataDir)
	}
	return defaultDataDir()
}

var workerPlaybookExePathFn = os.Executable

// resolvePromptDocPath dynamically locates assets/prompts/<filename> relative to the running
// extension binary (or working directory in tests), avoiding any hardcoded host path.
func resolvePromptDocPath(filename string) string {
	exePath, _ := workerPlaybookExePathFn()
	cwd, _ := os.Getwd()
	return resolvePromptDocPathFrom(exePath, cwd, filename)
}

func resolvePromptDocPathFrom(exePath, cwd, filename string) string {
	name := strings.TrimSpace(filename)
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return ""
	}
	candidates := make([]string, 0, 3)
	if exe := strings.TrimSpace(exePath); exe != "" {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
			exe = resolved
		}
		// Installed layout: <ext_root>/bin/feishu-oncall-<os>-<arch> -> <ext_root>/assets/prompts/<filename>
		candidates = append(candidates,
			filepath.Join(filepath.Dir(filepath.Dir(exe)), "assets", "prompts", name),
			filepath.Join(filepath.Dir(exe), "assets", "prompts", name),
		)
	}
	if strings.TrimSpace(cwd) != "" {
		candidates = append(candidates, filepath.Join(cwd, "assets", "prompts", name))
	}
	for _, cand := range candidates {
		abs, err := filepath.Abs(cand)
		if err != nil {
			continue
		}
		st, err := os.Stat(abs)
		if err == nil && !st.IsDir() && st.Mode().IsRegular() {
			return abs
		}
	}
	return ""
}

// resolveWorkerPlaybookPath dynamically locates the active version's assets/prompts/worker-playbook.md.
func resolveWorkerPlaybookPath() string {
	return resolvePromptDocPath("worker-playbook.md")
}

func resolveWorkerPlaybookPathFrom(exePath, cwd string) string {
	return resolvePromptDocPathFrom(exePath, cwd, "worker-playbook.md")
}

// resolveSetupGuidePath dynamically locates the active version's assets/prompts/setup-guide.md.
func resolveSetupGuidePath() string {
	return resolvePromptDocPath("setup-guide.md")
}

func resolveSetupGuidePathFrom(exePath, cwd string) string {
	return resolvePromptDocPathFrom(exePath, cwd, "setup-guide.md")
}

func buildLarkSubprocessEnv() []string {
	// In particular, never pass host credentials or interpreter startup options.
	out := []string{"LARK_CLI_NO_PROXY_WARN=1"}
	if home := extensionHome(); home != "" {
		out = append(out, "HOME="+home)
	}
	for _, key := range []string{
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "all_proxy", "no_proxy",
		"NODE_USE_ENV_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS",
		"PERSONA_EXTENSION_SANDBOXED", "PERSONA_EXTENSION_SANDBOX", "PERSONA_SANDBOX",
		"PERSONA_AGENT_SANDBOX", "PERSONA_AGENT_SANDBOXED", "PERSONA_EXTENSION_DATA",
		"LARK_CLI_CONFIG_DIR", "LANG", "LC_ALL", "TMPDIR",
	} {
		if v, ok := os.LookupEnv(key); ok {
			out = append(out, key+"="+v)
		}
	}
	dirs := []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin"}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(dir) {
			dirs = append(dirs, dir)
		}
	}
	return append(out, "PATH="+strings.Join(dirs, string(os.PathListSeparator)))
}

func resolveLarkCliBin() string {
	for _, envKey := range []string{"FEISHU_ONCALL_LARK_CLI_BIN", "LARK_CLI_BIN"} {
		if raw := strings.TrimSpace(os.Getenv(envKey)); raw != "" {
			p := expandHomePath(raw)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
	}
	home := resolveUserHomeDir()
	candidates := make([]string, 0, 5)
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".npm-global", "bin", "lark-cli"),
			filepath.Join(home, ".local", "bin", "lark-cli"),
		)
	}
	candidates = append(candidates,
		"/opt/homebrew/bin/lark-cli",
		"/usr/local/bin/lark-cli",
	)
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	if found, err := exec.LookPath("lark-cli"); err == nil {
		return found
	}
	return "lark-cli"
}
