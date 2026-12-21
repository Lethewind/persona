package closeout

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectPendingApprovalMarker(t *testing.T) {
	t.Run("matches_structured_markers", func(t *testing.T) {
		cases := []struct {
			name    string
			content string
			want    string
		}{
			{"yaml_frontmatter_awaiting_approval", "---\ntitle: Rollout\nstatus: awaiting_approval\n---\nBody", "awaiting_approval"},
			{"yaml_frontmatter_approval_pending", "---\napproval: pending\n---\nBody", "approval: pending"},
			{"yaml_frontmatter_status_not_executed_underscore", "---\nstatus: not_executed\n---\nBody", "not_executed"},
			{"yaml_frontmatter_status_not_executed_hyphen", "---\nstatus: not-executed\n---\nBody", "not-executed"},
			{"yaml_frontmatter_approval_unapproved", "---\napproval: unapproved\n---\nBody", "approval: unapproved"},
			{"chinese_status_line", "# 计划\n状态：待用户决定\n", "待用户决定"},
			{"chinese_heading", "## 待批准项\n- 调整线上开关", "待批准"},
			{"english_heading", "### Pending Approval\n- Production cutover", "pending approval"},
			{"bracketed_tag_cn", "- 方案 B【未执行】", "未执行"},
			{"parenthesized_tag_en", "Step 2 (awaiting owner decision)", "awaiting owner decision"},
			{"unchecked_checkbox", "- [ ] 待用户批准后执行迁移", "待用户批准"},
			{"markdown_table_cell", "| 步骤 | 状态 |\n| --- | --- |\n| 灰度切流 | 待批准 |", "待批准"},
			{"bold_badge", "当前结论：**Awaiting user decision**", "awaiting user decision"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, _, ok := DetectPendingApprovalMarker(tc.content)
				if !ok || got != tc.want {
					t.Fatalf("DetectPendingApprovalMarker = (%q, %v), want (%q, true)", got, ok, tc.want)
				}
			})
		}
	})

	t.Run("ignores_code_resolved_and_ordinary_prose", func(t *testing.T) {
		cases := []struct {
			name    string
			content string
		}{
			{"fenced_code_block", "# Spec\n```yaml\nstatus: awaiting_approval\n```\nDone."},
			{"inline_code", "We check `status: awaiting_approval` and `待批准` in tests."},
			{"ordinary_prose", "This change fixes how pending approval cards are shown in the UI."},
			{"checked_checkbox", "- [x] 待批准：已完成审批"},
			{"resolved_status_line", "状态：待批准（已批准）"},
			{"already_executed", "## 变更（已执行）\n已完成"},
			{"generic_status_pending", "status: pending\nnotes: waiting on CI"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if m, line, ok := DetectPendingApprovalMarker(tc.content); ok {
					t.Fatalf("unexpected match (%q on %q) for %s", m, line, tc.name)
				}
			})
		}
	})
}

func TestScanPendingApprovalFilesBounds(t *testing.T) {
	dir := t.TempDir()
	plan := filepath.Join(dir, "STATE.md")
	if err := os.WriteFile(plan, []byte("---\nstatus: awaiting_approval\n---\n# Next\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	goFile := filepath.Join(dir, "main.go")
	if err := os.WriteFile(goFile, []byte("// status: awaiting_approval\npackage main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(dir, "secret_notes.md")
	if err := os.WriteFile(secretFile, []byte("status: awaiting_approval\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bigFile := filepath.Join(dir, "huge.md")
	if err := os.WriteFile(bigFile, []byte("status: awaiting_approval\n"+strings.Repeat("x", maxPendingApprovalFileBytes+10)), 0o600); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(dir, "link.md")
	if err := os.Symlink(plan, symlink); err != nil {
		t.Fatal(err)
	}

	got := ScanPendingApprovalFiles([]string{plan, goFile, secretFile, bigFile, symlink})
	if len(got) != 1 || got[0] != plan {
		t.Fatalf("ScanPendingApprovalFiles = %+v, want only %s", got, plan)
	}
}

func TestPendingApprovalPathsAndCloseoutCoverage(t *testing.T) {
	dir := t.TempDir()
	planPath := filepath.Join(dir, "docs", "rollout-plan.md")
	if err := os.MkdirAll(filepath.Dir(planPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planPath, []byte("# Rollout Plan\n\n## 待批准\n- 生产环境切流\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	writeInput, _ := json.Marshal(map[string]any{"file_path": planPath})
	transcript := filepath.Join(dir, "t.jsonl")
	lines := []string{
		`{"type":"user","message":{"role":"user","content":"draft the rollout plan"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Write","input":` + string(writeInput) + `}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
	}
	if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	bareDone := "Plan drafted.\n\n### Persona work report\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Did: Drafted rollout plan\n- Artifact: file " + planPath + "\n\n---"
	worked, hasCO, missing := PendingApprovalPaths(bareDone, transcript, dir)
	if !worked || !hasCO || len(missing) != 1 || missing[0] != planPath {
		t.Fatalf("bare done closeout: worked=%v hasCO=%v missing=%v, want [%s]", worked, hasCO, missing, planPath)
	}

	// Unblock: user without waiting/missing is still insufficient.
	noWait := "Plan drafted.\n\n### Persona work report\n\n- Status: blocked\n- Merged: n/a\n- Deployed: n/a\n- Unblock: user\n\n---"
	_, _, missing = PendingApprovalPaths(noWait, transcript, dir)
	if len(missing) != 1 {
		t.Fatalf("unblock:user without waiting/missing should still require path, got %v", missing)
	}

	// Unblock: user with waiting naming the file passes.
	covered := "Plan drafted.\n\n### Persona work report\n\n- Status: blocked\n- Merged: n/a\n- Deployed: n/a\n- Unblock: user\n- Waiting: Approve rollout plan in " + planPath + "\n\n---"
	worked, hasCO, missing = PendingApprovalPaths(covered, transcript, dir)
	if !worked || !hasCO || len(missing) != 0 {
		t.Fatalf("covered closeout: worked=%v hasCO=%v missing=%v, want empty", worked, hasCO, missing)
	}

	// File created via Bash and referenced via `file: <path>` is also checked.
	bashTranscript := filepath.Join(dir, "bash.jsonl")
	bashLines := []string{
		`{"type":"user","message":{"role":"user","content":"generate plan"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"cat > plan"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
	}
	if err := os.WriteFile(bashTranscript, []byte(strings.Join(bashLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bashDone := "file: " + planPath + "\n\n<closeout status=\"done\" merged=\"n/a\" deployed=\"n/a\">\ndid: Wrote plan\n</closeout>"
	worked, hasCO, missing = PendingApprovalPaths(bashDone, bashTranscript, dir)
	if !worked || !hasCO || len(missing) != 1 || missing[0] != planPath {
		t.Fatalf("bash-created file closeout: worked=%v hasCO=%v missing=%v, want [%s]", worked, hasCO, missing, planPath)
	}
}
