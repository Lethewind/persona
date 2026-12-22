package entry

import (
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/opsterms"
)

// classifyOpsRunbookRegexOnly preserves the exact unprefiltered regex
// evaluation for differential equivalence testing against ClassifyOpsRunbook.
func classifyOpsRunbookRegexOnly(e *Entry) bool {
	if e == nil {
		return false
	}
	if e.MemoryClassV06 != "" {
		return e.MemoryClassV06 == ClassEnvProcedure || e.MemoryClassV06 == ClassOpsRunbook
	}
	if e.MemoryClass == ClassEnvProcedure || (e.MemoryClass == ClassOpsRunbook && e.Facet != Tools && e.Facet != Workflow) {
		return true
	}
	if e.Facet == World || e.Facet == People {
		return false
	}
	if e.MemoryClass == ClassUniversalContract || IsGuardrailExempt(e) {
		return false
	}
	hasGlobal := false
	hasConcreteInfraScope := false
	for _, s := range e.Scopes {
		if s.Kind == ScopeGlobal {
			hasGlobal = true
		}
		if s.Kind == ScopeObject && isConcreteInfraScopeNameRegexOnly(s.Name) {
			hasConcreteInfraScope = true
		}
	}
	if hasConcreteInfraScope && !hasGlobal {
		return true
	}
	for _, txt := range e.PayloadTexts() {
		if strings.TrimSpace(txt) == "" {
			continue
		}
		if opsRunbookCommandRe.MatchString(txt) || opsRunbookInfraRe.MatchString(txt) || opsRunbookZHRe.MatchString(txt) ||
			opsterms.Match(txt) {
			return true
		}
	}
	if e.Facet == Tools {
		crossProject := e.Leverage != nil && (e.Leverage.Reach == ReachCrossProject || e.Leverage.Reach == ReachEveryTurn)
		return !(hasGlobal || crossProject)
	}
	return false
}

func isConcreteInfraScopeNameRegexOnly(name string) bool {
	n := strings.TrimSpace(name)
	if n == "" {
		return false
	}
	return opsRunbookCommandRe.MatchString(n) ||
		opsRunbookInfraRe.MatchString(n) ||
		opsterms.Match(n) ||
		opsRunbookZHRe.MatchString(n) ||
		opsScopeInfraRe.MatchString(n)
}

func TestClassifyOpsRunbookPrefilterDifferentialEquivalence(t *testing.T) {
	facets := []Facet{Interaction, Judgement, Workflow, Tools, Persona, World, People}

	textSamples := []struct {
		name string
		text string
	}{
		// Negatives (should take zero-regex fast path when mask == 0).
		{"empty", ""},
		{"plain_zh_collab", "汇报进度时先给结论，再给关键风险与下一步"},
		{"plain_en_collab", "Prefer clear concise explanations before proposing architectural changes."},
		{"plain_time_no_dot", "Daily standup starts at 09:30 and review wraps at 17:45"},
		{"word_boundary_neg_git", "Digital logistics remain straightforward without special tooling."},
		{"word_boundary_neg_api", "Rapid adaptation keeps orchard schedules predictable."},
		{"word_boundary_neg_ssh", "Freshly brushed linen stays crisp overnight."},

		// opsRunbookCommandRe branches.
		{"cmd_git", "Run git status before rebasing the topic branch."},
		{"cmd_docker_compose", "Restart services with docker   compose up -d."},
		{"cmd_go_test", "Execute go\ttest ./... before opening a pull request."},
		{"cmd_go_vet", "Run go vet on the module."},
		{"cmd_go_build", "Compile using go build -trimpath."},
		{"cmd_go_run", "Invoke go run ./cmd/tool."},
		{"cmd_go_mod", "Tidy deps via go mod tidy."},
		{"cmd_go_fmt", "Format files with go fmt ./..."},
		{"cmd_python3", "Launch python3 check_manifest.py locally."},
		{"cmd_apt_get", "Install packages with apt-get install jq."},
		{"cmd_xcodebuild", "Archive the iOS target via xcodebuild."},
		{"cmd_xcrun_simctl", "Boot simulator with xcrun simctl boot."},
		{"cmd_cmake_make", "Build native bindings with cmake and make."},
		{"cmd_tilde_path", "Keep custom profiles under ~/synth-config/local.cfg."},
		{"cmd_abs_paths", "Write temporary lockfiles under /tmp/synth-lock-1."},
		{"cmd_etc_path", "Back up /etc/synth/service.conf before editing."},
		{"cmd_users_path", "Read fixtures from /Users/example/workspace/data."},
		{"cmd_cli_flag_start", "--dry-run verifies without modifying disk."},
		{"cmd_cli_flag_paren", "Enable verbose mode (--verbose-output) when debugging."},
		{"cmd_ext_sh", "Run deploy_helper.sh from the repository root."},
		{"cmd_ext_yaml", "Validate pipeline.yaml and schema.yml before merge."},
		{"cmd_ext_xcstrings", "Update Localizable.xcstrings after adding labels."},
		{"cmd_env_key", "Set SYNTH_APP_API_KEY and SYNTH_DB_SECRET in environment."},
		{"cmd_env_path", "Configure SYNTH_CACHE_PATH and SYNTH_LOG_DIR."},
		{"cmd_origin_main", "Rebase onto origin/main or origin/master first."},
		{"cmd_worktree", "Isolate experiments in a separate worktree."},
		{"cmd_squash_merge", "Use squash-merge or squash merge when landing commits."},
		{"cmd_cherry_pick", "Backport fixes with cherry-pick."},
		{"cmd_dockerfile", "Pin base image digests inside Dockerfile."},
		{"cmd_makefile", "Keep lint targets inside Makefile."},

		// opsRunbookInfraRe branches.
		{"infra_localhost", "Connect to localhost:8080 during local verification."},
		{"infra_loopback", "Bind the diagnostic socket to 127.0.0.1 only."},
		{"infra_ipv4_port", "Forward traffic to 192.0.2.15:9443 on the staging subnet."},
		{"infra_wsl2", "Run Linux integration suites inside WSL2."},
		{"infra_k8s_nginx", "Terminate TLS at nginx in front of k8s pods."},
		{"infra_postgres", "Vacuum postgresql tables after bulk imports."},
		{"infra_os_host", "Run the nightly lint job on ubuntu and macos runners."},
		{"infra_jump_host", "Reach isolated nodes through the jump-host bastion."},
		{"infra_node_prefix", "Pin worker jobs to node-alpha_01 and db_primary-2."},
		{"infra_gateway_prefix", "Inspect gateway-edge.internal metrics."},
		{"infra_claude_code", "Compare Claude Code and Codex session transcripts."},
		{"infra_password_manager", "Retrieve credentials via Password Manager or Keychain."},
		{"infra_http_429", "Back off exponentially on HTTP 429 and HTTP 503 responses."},
		{"infra_rate_limit", "Respect upstream rate limit headers."},
		{"infra_api_quota", "Monitor API quota and API endpoint latency."},
		{"infra_rest_graphql", "Prefer REST API over GraphQL for bulk export."},
		{"infra_cron_launchd", "Schedule cleanup via cron or launchd."},
		{"infra_testflight", "Upload beta builds to TestFlight and App Store Connect."},
		{"infra_deriveddata", "Prune stale DerivedData directories weekly."},

		// opsRunbookZHRe branches.
		{"zh_deploy", "先在测试环境验证再部署到正式节点"},
		{"zh_vps", "轻量服务可以放 VPS 上运行"},
		{"zh_ci_gate", "提交前确认 CI 门禁全部通过"},
		{"zh_port_forward", "通过端口转发访问内部管理界面"},
		{"zh_container_img", "容器镜像更新后检查健康探针"},
		{"zh_rotate_key", "每季度按流程轮换密钥"},
		{"zh_api_ratelimit", "触发 API 限流时自动降级"},
		{"zh_quota_split", "按任务优先级做额度动态分流"},
		{"zh_backup_before_cfg", "改配置前务必先备份原文件"},
		{"zh_worktree_branch", "在独立工作树里推分支并拉取仓库"},
		{"zh_env_var", "通过环境变量注入开关配置"},
		{"zh_merge_script", "合并脚本执行 squash merge 校验"},

		// Unicode (?i) ASCII-folding edge cases: U+017F (ſ -> s) and U+212A (K -> k).
		{"unicode_long_s_ssh", "Connect over \u017fsh to inspect logs."},
		{"unicode_long_s_postgres", "Check po\u017ftgres connection pool."},
		{"unicode_long_s_squash", "Land via \u017fquash merge."},
		{"unicode_kelvin_kubectl", "Inspect pods with \u212aubectl."},
		{"unicode_kelvin_docker", "Build image with doc\u212aer."},
		{"unicode_kelvin_env", "Export SYNTH_AUTH_\u212aEY before starting."},
		{"unicode_kelvin_keychain", "Store token in \u212aeychain."},
	}

	// Verify per-regex prefilter soundness (bit == 0 implies regex.MatchString == false).
	for _, tc := range textSamples {
		mask := opsPrefilter.scan(tc.text)
		if mask&opsBitCommand == 0 && opsRunbookCommandRe.MatchString(tc.text) {
			t.Fatalf("case=%s: opsBitCommand false negative for %q", tc.name, tc.text)
		}
		if mask&opsBitInfra == 0 && opsRunbookInfraRe.MatchString(tc.text) {
			t.Fatalf("case=%s: opsBitInfra false negative for %q", tc.name, tc.text)
		}
		if mask&opsBitZH == 0 && opsRunbookZHRe.MatchString(tc.text) {
			t.Fatalf("case=%s: opsBitZH false negative for %q", tc.name, tc.text)
		}
		if mask&opsBitScopeInfra == 0 && opsScopeInfraRe.MatchString(tc.text) {
			t.Fatalf("case=%s: opsBitScopeInfra false negative for %q", tc.name, tc.text)
		}
	}

	// Verify full ClassifyOpsRunbook differential equivalence across facets and scopes.
	scopeCases := []struct {
		name   string
		scopes []Scope
	}{
		{"no_scope", nil},
		{"global_scope", []Scope{{Kind: ScopeGlobal, Name: "global"}}},
		{"abstract_obj", []Scope{{Kind: ScopeObject, Name: "progress reporting"}}},
		{"infra_obj_zh", []Scope{{Kind: ScopeObject, Name: "构建机"}}},
		{"infra_obj_en", []Scope{{Kind: ScopeObject, Name: "pg-replica"}}},
		{"infra_obj_bot", []Scope{{Kind: ScopeObject, Name: "bot_relay"}}},
		{"infra_obj_unicode_k", []Scope{{Kind: ScopeObject, Name: "doc\u212aer"}}},
		{"infra_obj_unicode_s", []Scope{{Kind: ScopeObject, Name: "\u017ferver-edge"}}},
		{"infra_plus_global", []Scope{{Kind: ScopeGlobal, Name: "global"}, {Kind: ScopeObject, Name: "容器"}}},
	}

	for _, facet := range facets {
		for _, sc := range scopeCases {
			for _, tc := range textSamples {
				e := &Entry{
					Facet:  facet,
					Text:   tc.text,
					Scopes: sc.scopes,
				}
				got := ClassifyOpsRunbook(e)
				want := classifyOpsRunbookRegexOnly(e)
				if got != want {
					t.Fatalf("facet=%s scope=%s case=%s: ClassifyOpsRunbook=%v, regexOnly=%v (text=%q)",
						facet, sc.name, tc.name, got, want, tc.text)
				}
			}
		}
	}

	// Verify opsterms runtime matches are never bypassed by the prefilter and
	// unconditionally restore any previously installed matcher on exit.
	prev := opsterms.Swap(opsterms.Compile([]string{"orchard-telemetry-daemon"}))
	defer opsterms.Swap(prev)
	eCustom := &Entry{Facet: Workflow, Text: "Restart orchard-telemetry-daemon after config reload."}
	if !ClassifyOpsRunbook(eCustom) || !classifyOpsRunbookRegexOnly(eCustom) {
		t.Fatal("ClassifyOpsRunbook failed to honor installed opsterms")
	}
	eCustomScope := &Entry{
		Facet:  Workflow,
		Text:   "Keep response concise.",
		Scopes: []Scope{{Kind: ScopeObject, Name: "orchard-telemetry-daemon"}},
	}
	if !ClassifyOpsRunbook(eCustomScope) || !classifyOpsRunbookRegexOnly(eCustomScope) {
		t.Fatal("ClassifyOpsRunbook failed to honor installed opsterms on object scope")
	}
}

func TestIsConcreteInfraScopeNamePrefilterDifferentialEquivalence(t *testing.T) {
	prev := opsterms.Swap(opsterms.Compile([]string{"cedar-beacon-agent"}))
	defer opsterms.Swap(prev)

	scopeNames := []string{
		"",
		"   ",
		"progress reporting",
		"沟通节奏",
		"architecture review",
		"daily standup 09:30",
		"host-alpha",
		"host_beta",
		"node-edge.01",
		"pg-replica",
		"pg_primary",
		"redis-cache",
		"postgres_main",
		"mysql-read",
		"proxy_gateway",
		"cli-tool",
		"script_runner",
		"service-sync",
		"api_v2",
		"bot-relay",
		"主机",
		"节点",
		"服务器",
		"跳板机",
		"测试机",
		"预发机",
		"构建机",
		"门禁机",
		"容器",
		"数据库",
		"脚本",
		"网关",
		"端口",
		"仓库",
		"镜像",
		"命令行",
		"终端",
		"代理",
		"git",
		"localhost:8080",
		"192.0.2.10:443",
		"部署脚本",
		"doc\u212aer",
		"\u017ferver-edge",
		"cedar-beacon-agent",
		"not-an-infra-topic",
	}

	for _, name := range scopeNames {
		got := isConcreteInfraScopeName(name)
		want := isConcreteInfraScopeNameRegexOnly(name)
		if got != want {
			t.Fatalf("isConcreteInfraScopeName(%q) = %v, regexOnly = %v", name, got, want)
		}
	}
}

func pickCharClassRune(ranges []rune) (rune, bool) {
	for i := 0; i < len(ranges); i += 2 {
		lo, hi := ranges[i], ranges[i+1]
		if lo <= 'a' && 'a' <= hi {
			return 'a', true
		}
		if lo <= 'A' && 'A' <= hi {
			return 'A', true
		}
	}
	for i := 0; i < len(ranges); i += 2 {
		lo, hi := ranges[i], ranges[i+1]
		for r := lo; r <= hi && r <= 'z'; r++ {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				return r, true
			}
		}
	}
	for i := 0; i < len(ranges); i += 2 {
		lo, hi := ranges[i], ranges[i+1]
		if lo <= '0' && '0' <= hi {
			return '0', true
		}
	}
	for i := 0; i < len(ranges); i += 2 {
		lo, hi := ranges[i], ranges[i+1]
		if lo <= ' ' && ' ' <= hi {
			return ' ', true
		}
	}
	if len(ranges) > 0 {
		return ranges[0], true
	}
	return 0, false
}

func sampleRegexBranchWitnesses(re *syntax.Regexp) []string {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine,
		syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return []string{""}
	case syntax.OpLiteral:
		return []string{string(re.Rune)}
	case syntax.OpCharClass:
		total := 0
		for i := 0; i < len(re.Rune); i += 2 {
			total += int(re.Rune[i+1]-re.Rune[i]) + 1
			if total > 4 {
				break
			}
		}
		if total > 0 && total <= 4 {
			out := make([]string, 0, total)
			for i := 0; i < len(re.Rune); i += 2 {
				for r := re.Rune[i]; r <= re.Rune[i+1]; r++ {
					out = append(out, string(r))
				}
			}
			return out
		}
		if ch, ok := pickCharClassRune(re.Rune); ok {
			return []string{string(ch)}
		}
		return []string{""}
	case syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return []string{"a"}
	case syntax.OpCapture:
		if len(re.Sub) == 0 {
			return []string{""}
		}
		return sampleRegexBranchWitnesses(re.Sub[0])
	case syntax.OpQuest, syntax.OpStar:
		// Emit the minimal 0-repetition form so the prefilter must match even
		// when optional groups or suffixes are omitted.
		return []string{""}
	case syntax.OpPlus:
		if len(re.Sub) == 0 {
			return []string{""}
		}
		return sampleRegexBranchWitnesses(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min == 0 || len(re.Sub) == 0 {
			return []string{""}
		}
		sub := sampleRegexBranchWitnesses(re.Sub[0])
		out := make([]string, len(sub))
		for i, s := range sub {
			out[i] = strings.Repeat(s, re.Min)
		}
		return out
	case syntax.OpAlternate:
		var out []string
		for _, sub := range re.Sub {
			out = append(out, sampleRegexBranchWitnesses(sub)...)
		}
		return out
	case syntax.OpConcat:
		cur := []string{""}
		for _, sub := range re.Sub {
			parts := sampleRegexBranchWitnesses(sub)
			next := make([]string, 0, len(cur)*len(parts))
			for _, a := range cur {
				for _, b := range parts {
					next = append(next, a+b)
				}
			}
			cur = next
		}
		return cur
	default:
		return []string{""}
	}
}

// TestOpsPrefilterRegexStructureGuard parses every ops-runbook regex AST via
// regexp/syntax, expands every alternation branch into its minimal matching
// witness string, and asserts opsPrefilter.scan sets the corresponding bit.
// Adding a new regex branch without updating opsPrefilter immediately fails here.
func TestOpsPrefilterRegexStructureGuard(t *testing.T) {
	specs := []struct {
		name string
		re   *regexp.Regexp
		bit  uint8
	}{
		{"opsRunbookCommandRe", opsRunbookCommandRe, opsBitCommand},
		{"opsRunbookInfraRe", opsRunbookInfraRe, opsBitInfra},
		{"opsRunbookZHRe", opsRunbookZHRe, opsBitZH},
		{"opsScopeInfraRe", opsScopeInfraRe, opsBitScopeInfra},
	}

	for _, sp := range specs {
		t.Run(sp.name, func(t *testing.T) {
			parsed, err := syntax.Parse(sp.re.String(), syntax.Perl)
			if err != nil {
				t.Fatalf("syntax.Parse(%s): %v", sp.name, err)
			}
			witnesses := sampleRegexBranchWitnesses(parsed.Simplify())
			if len(witnesses) == 0 {
				t.Fatalf("%s generated 0 branch witnesses", sp.name)
			}
			for _, w := range witnesses {
				if !sp.re.MatchString(w) {
					t.Fatalf("%s witness %q did not match its own regex", sp.name, w)
				}
				if mask := opsPrefilter.scan(w); mask&sp.bit == 0 {
					t.Fatalf("%s branch witness %q bypassed prefilter (mask=%#x, want bit %#x)", sp.name, w, mask, sp.bit)
				}
				up := strings.ToUpper(w)
				if mask := opsPrefilter.scan(up); mask&sp.bit == 0 {
					t.Fatalf("%s uppercased witness %q bypassed prefilter (mask=%#x, want bit %#x)", sp.name, up, mask, sp.bit)
				}
			}
		})
	}
}

func FuzzOpsPrefilterSoundness(f *testing.F) {
	seeds := []string{
		"",
		"汇报进度时先给结论，再说明关键风险与下一步计划",
		"git status",
		"docker compose up",
		"192.0.2.15:8443",
		"localhost:8080",
		"pg-replica",
		"doc\u212aer",
		"\u017fsh",
		"改配置前先备份",
		"API 限流",
		"--dry-run",
		"SYNTH_APP_KEY",
		"workflow.yml",
		"容器",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		mask := opsPrefilter.scan(s)
		if mask&opsBitCommand == 0 && opsRunbookCommandRe.MatchString(s) {
			t.Fatalf("opsBitCommand false negative for %q", s)
		}
		if mask&opsBitInfra == 0 && opsRunbookInfraRe.MatchString(s) {
			t.Fatalf("opsBitInfra false negative for %q", s)
		}
		if mask&opsBitZH == 0 && opsRunbookZHRe.MatchString(s) {
			t.Fatalf("opsBitZH false negative for %q", s)
		}
		if mask&opsBitScopeInfra == 0 && opsScopeInfraRe.MatchString(s) {
			t.Fatalf("opsBitScopeInfra false negative for %q", s)
		}
		if isConcreteInfraScopeName(s) != isConcreteInfraScopeNameRegexOnly(s) {
			t.Fatalf("isConcreteInfraScopeName mismatch for %q", s)
		}
	})
}

func BenchmarkClassifyOpsRunbookNonOps(b *testing.B) {
	e := &Entry{
		Facet: Workflow,
		Text:  "汇报进度时先给结论，再说明关键风险与下一步计划。",
		Why:   "保持协作同步清晰，减少来回确认成本。",
	}
	if mask := opsPrefilter.scan(e.Text); mask != 0 {
		b.Fatalf("benchmark text must exercise zero-regex fast path (mask=0), got %#x", mask)
	}
	if mask := opsPrefilter.scan(e.Why); mask != 0 {
		b.Fatalf("benchmark why text must exercise zero-regex fast path (mask=0), got %#x", mask)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if ClassifyOpsRunbook(e) {
			b.Fatal("unexpected true for plain workflow entry")
		}
	}
}
