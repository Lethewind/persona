package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Synthetic placeholder fixtures only (user-a, member-01..30, project-x, host-a).

func buildV043FixtureDir(t *testing.T) (dir string, seedPath string, today string) {
	t.Helper()
	dir = t.TempDir()
	today = "2026-11-30"

	st := &store.State{
		Version:    store.Version,
		Installed:  "2026-09-01T00:00:00Z",
		ActiveDays: []string{"2026-11-28", "2026-11-29", today},
		SeenSessions: map[string]*store.SeenSession{
			"m1/s-human": {
				Title:     "reflection on work philosophy",
				Agent:     "agent-cli",
				Last:      "2026-11-29",
				ByPersona: false,
			},
			"m1/s-dispatched": {
				Title:     "dispatched task runner",
				Agent:     "agent-cli",
				Last:      "2026-11-29",
				ByPersona: true,
			},
			"m1/s-cron": {
				Title:     "Cron patrol daily digest",
				Agent:     "agent-cli",
				Last:      "2026-11-29",
				ByPersona: false,
			},
		},
		Entries: map[string]*entry.Entry{
			// 1. Historical S3 non-dispatched user self-statement (missing SessionClass & Authority).
			"p-s3-human": {
				ID:     "p-s3-human",
				Facet:  entry.Persona,
				Grain:  entry.Action,
				Origin: entry.Behavior,
				Status: entry.Stable,
				Text:   "喜欢用彩色粉笔在小黑板上画出菜园的轮作表",
				Count:  2,
				First:  "2026-11-20",
				Last:   "2026-11-29",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAgent,
					Ref:    "agents/m1/s-human",
					Day:    "2026-11-29",
					Who:    entry.WhoSelf,
					Role:   "user",
					Quote:  "我习惯先把轮作表画清楚再下种，不喜欢乱换地块",
				}},
			},
			// 2. Historical S3 dispatched task evidence (must be tagged dispatched_task / automated_dispatch).
			"p-s3-disp": {
				ID:     "p-s3-disp",
				Facet:  entry.Persona,
				Grain:  entry.Action,
				Origin: entry.Behavior,
				Status: entry.Candidate,
				Text:   "负责巡检定时任务",
				Count:  1,
				First:  "2026-11-29",
				Last:   "2026-11-29",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAgent,
					Ref:    "agents/m1/s-dispatched",
					Day:    "2026-11-29",
					Who:    entry.WhoSelf,
					Role:   "user",
					Quote:  "定时巡检任务启动",
				}},
			},
			// 3. Dormant Clock A collaboration rule -> must revive dormant -> stable!
			"i-clocka-dormant": {
				ID:     "i-clocka-dormant",
				Facet:  entry.Interaction,
				Grain:  entry.Class,
				Origin: entry.Behavior,
				Status: entry.Dormant,
				Type:   "standing_ask",
				Text:   "移栽幼苗时必须先给根部裹上湿土，再放进新盆",
				Count:  4,
				First:  "2026-09-15",
				Last:   "2026-10-01",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant,
					Ref:    "chats/persona-1",
					Day:    "2026-10-01",
					Who:    entry.WhoSelf,
					Role:   "user",
					Quote:  "以后先给根部裹湿土再放进新盆",
				}},
			},
			// 4. Anti-misread guardrail wrongly tagged emotion -> must become GuardrailExempt with emotion stripped!
			"i-guardrail-sens": {
				ID:         "i-guardrail-sens",
				Facet:      entry.Interaction,
				Grain:      entry.Class,
				Origin:     entry.Behavior,
				Status:     entry.Stable,
				Type:       "guardrail",
				Text:       "不要把清晨叶片上薄薄的白霜误读为虫害或霉斑，直接按天气记录即可",
				Count:      3,
				First:      "2026-11-10",
				Last:       "2026-11-28",
				Categories: []entry.Category{{Name: entry.CatEmotion, By: entry.ByModel}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant,
					Ref:    "chats/persona-1",
					Day:    "2026-11-28",
					Who:    entry.WhoSelf,
					Role:   "user",
					Quote:  "那只是叶片上的白霜，别误读成虫害",
				}},
			},
			// 5. Fiction relationships false positive -> must strip relationships!
			"p-fiction-fp": {
				ID:         "p-fiction-fp",
				Facet:      entry.Persona,
				Grain:      entry.Action,
				Origin:     entry.Behavior,
				Status:     entry.Stable,
				Text:       "整理科幻小说时会在卡片上标注主角的婚姻与情感线设定",
				Count:      2,
				First:      "2026-11-22",
				Last:       "2026-11-28",
				Categories: []entry.Category{{Name: entry.CatRelationships, By: entry.ByModel}},
			},
			// 6. API quota health false positive -> must strip health!
			"t-quota-fp": {
				ID:         "t-quota-fp",
				Facet:      entry.Tools,
				Grain:      entry.Class,
				Origin:     entry.Behavior,
				Status:     entry.Stable,
				Text:       "检查 API 额度与限流健康度前先看最近 10 分钟错误率",
				Count:      2,
				First:      "2026-11-22",
				Last:       "2026-11-28",
				Categories: []entry.Category{{Name: entry.CatHealth, By: entry.ByModel}},
			},
			// 7. Universal contract mistakenly tagged ops_runbook -> must unmark ops_runbook!
			"i-ops-over": {
				ID:          "i-ops-over",
				Facet:       entry.Interaction,
				Grain:       entry.Class,
				Origin:      entry.Behavior,
				Status:      entry.Stable,
				MemoryClass: entry.ClassOpsRunbook,
				Text:        "未经园长明确同意不要直接移栽苗圃里的老果树",
				Count:       3,
				First:       "2026-11-12",
				Last:        "2026-11-28",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant,
					Ref:    "chats/persona-1",
					Day:    "2026-11-28",
					Who:    entry.WhoSelf,
					Role:   "user",
					Quote:  "未经园长同意不要直接移栽老果树",
				}},
			},
			// 8. Genuine concrete-infra ops runbook -> must stay marked ops_runbook!
			"t-ops-real": {
				ID:     "t-ops-real",
				Facet:  entry.Tools,
				Grain:  entry.Action,
				Origin: entry.Behavior,
				Status: entry.Stable,
				Text:   "ssh -p 2222 admin@192.0.2.5 重启 systemd service worker-daemon 后检查 /var/log/worker.log",
				Count:  2,
				First:  "2026-11-20",
				Last:   "2026-11-28",
			},
		},
		Contacts: map[string]*entry.Contact{},
		Proposals: []*store.Proposal{
			{
				ID:      "K-0001",
				Kind:    "person_fact",
				Status:  "pending",
				Target:  "people/u-01",
				Title:   "legacy pin person fact",
				Created: "2026-11-15",
			},
			{
				ID:      "K-0002",
				Kind:    "pin_fact",
				Status:  "pending",
				Target:  "projects/project-x",
				Title:   "non person_fact stays pending",
				Created: "2026-11-28",
			},
		},
	}

	// Populate 30 contacts so Top-25 Focus vs 5 Standard is exercised.
	for i := 1; i <= 30; i++ {
		pid := fmt.Sprintf("person:member-%02d", i)
		st.Contacts[pid] = &entry.Contact{
			Person: pid,
			Name:   fmt.Sprintf("member-%02d", i),
			Score:  100 - i*2,
			Ties:   map[string]int{"dm": 5},
			First:  "2026-11-01",
			Last:   "2026-11-28",
		}
	}
	st.Entries["pe-m01"] = &entry.Entry{
		ID: "pe-m01", Facet: entry.People, Person: "person:member-01", Part: entry.PartFact, Type: "role",
		Text: "负责 project-x 架构评审", Status: entry.Stable, Count: 3, First: "2026-11-10", Last: "2026-11-28",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/dm-1", Day: "2026-11-28", Who: "person:member-01", Quote: "架构评审我来跟"}},
	}

	// Write legacy 0.4.3 files directly (NO ledger-state.json, NO portrait.json, NO raw/).
	rawState, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), rawState, 0o600); err != nil {
		t.Fatal(err)
	}
	ov := &overview.State{Version: 1, Patterns: map[string]*overview.Pattern{}}
	rawOV, _ := json.MarshalIndent(ov, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, overview.File), rawOV, 0o600); err != nil {
		t.Fatal(err)
	}
	oldProf := &profile.Summary{Version: profile.CurrentVersion, Day: "2026-11-10", Overview: "legacy profile summary"}
	rawProf, _ := json.MarshalIndent(oldProf, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, profile.FileName), rawProf, 0o600); err != nil {
		t.Fatal(err)
	}

	// Write two-tier seed JSON fixture.
	seedPayload := map[string]any{
		"source": "v05-seed",
		"items": []map[string]any{
			{
				"id":          "s-hard-1",
				"kind":        "rule",
				"text":        "严禁在未核对浇水记录前声称花园已打理完成",
				"hard":        true,
				"trust_level": entry.SeedTrustUserConfirmed,
				"confirmed":   "2026-11-29",
				"scope":       "global",
				"provenance":  "notes/rules.md#L1",
			},
			{
				"id":           "s-hyp-1",
				"kind":         "fact",
				"text":         "历史假设：偏好早晨给温室里的兰花喷雾",
				"trust_level":  entry.SeedTrustHypothesis,
				"portrait_dim": entry.PortraitDimThinkingDecision,
				"provenance":   "archive/profile.md#L8",
			},
			{
				"id":            "s-person-1",
				"kind":          "person_note",
				"text":          "擅长嫁接果树，修枝时偏好先看树皮颜色",
				"trust_level":   entry.SeedTrustUserConfirmed,
				"confirmed":     "2026-11-29",
				"target_person": "member-01",
			},
			{
				"id":          "s-secret-drop",
				"kind":        "fact",
				"text":        "token sk-1234567890abcdefghijklmnop",
				"trust_level": entry.SeedTrustUserConfirmed,
				"confirmed":   "2026-11-29",
			},
		},
	}
	seedPath = filepath.Join(t.TempDir(), "seed.json")
	sb, _ := json.MarshalIndent(seedPayload, "", "  ")
	if err := os.WriteFile(seedPath, sb, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, seedPath, today
}

func snapshotDirFilesAndHashes(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, de := range entries {
		if de.IsDir() {
			out[de.Name()+"/"] = "dir"
			continue
		}
		h, err := fileSHA256(filepath.Join(dir, de.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[de.Name()] = h
	}
	return out
}

func TestMigrateV05DryApplyIdempotentAndByteExactRollback(t *testing.T) {
	dir, seedPath, today := buildV043FixtureDir(t)
	beforeFiles := snapshotDirFilesAndHashes(t, dir)

	fixedNow := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

	// 1. -dry: MUST NOT modify or create a single file or directory inside dir!
	dryRep, err := RunMigrateV05(context.Background(), MigrateV05Options{
		StateDir: dir,
		SeedPath: seedPath,
		DryRun:   true,
		SkipLLM:  true,
		Today:    today,
		Lang:     "zh-Hans",
		Now:      func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("dry run failed: %v", err)
	}
	afterDryFiles := snapshotDirFilesAndHashes(t, dir)
	if len(beforeFiles) != len(afterDryFiles) {
		t.Fatalf("-dry mutated directory entries: before=%v after=%v", beforeFiles, afterDryFiles)
	}
	for k, v := range beforeFiles {
		if afterDryFiles[k] != v {
			t.Fatalf("-dry modified %s: before=%s after=%s", k, v, afterDryFiles[k])
		}
	}
	if dryRep.Phase1.S3SessionsHuman != 0 || dryRep.Phase1.S3EvidenceBackfilled < 1 ||
		dryRep.Phase1.ClockARevived != 1 || dryRep.Phase1.GuardrailsExempted < 1 ||
		dryRep.Phase1.SensitivityFixed < 2 || dryRep.Phase1.OpsUnmarked != 1 ||
		dryRep.Phase1.OpsMarked < 1 || dryRep.Phase1.FocusCount != 25 ||
		dryRep.Phase1.StandardCount != 5 || dryRep.Phase1.PersonFactExpired != 1 {
		t.Fatalf("unexpected dry Phase1 report: %+v", dryRep.Phase1)
	}
	if dryRep.Phase2.SeedNew < 3 || dryRep.Phase2.SeedSkipped["secret"] != 1 || dryRep.Phase2.LedgerHard < 1 {
		t.Fatalf("unexpected dry Phase2 report: %+v", dryRep.Phase2)
	}

	// 2. -apply: executes all 4 phases with Phase 0 backup.
	applyRep, err := RunMigrateV05(context.Background(), MigrateV05Options{
		StateDir: dir,
		SeedPath: seedPath,
		Apply:    true,
		SkipLLM:  true,
		Today:    today,
		Lang:     "zh-Hans",
		Now:      func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if applyRep.BackupTS == "" || applyRep.BackupDir == "" {
		t.Fatalf("missing Phase 0 backup metadata: %+v", applyRep)
	}
	if _, err := os.Stat(filepath.Join(applyRep.BackupDir, "SHA256SUMS")); err != nil {
		t.Fatalf("missing SHA256SUMS: %v", err)
	}

	// Verify persisted state.json, ledger-state.json, portrait.json, profile-summary.json.
	stAfter, err := readState(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Unknown S3 sessions must stay unclassified (never defaulted to direct_human or direct authority).
	if s := stAfter.SeenSessions["m1/s-human"]; s == nil || s.SessionClass != "" {
		t.Fatalf("s-human SessionClass = %+v, want empty (unclassified)", s)
	}
	if s := stAfter.SeenSessions["m1/s-dispatched"]; s == nil || s.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("s-dispatched SessionClass = %+v, want dispatched_task", s)
	}
	if e := stAfter.Entries["p-s3-human"]; e == nil || len(e.Evidence) == 0 ||
		e.Evidence[0].SessionClass != "" || e.Evidence[0].Authority != "" {
		t.Fatalf("p-s3-human evidence from unknown session should stay unbackfilled: %+v", e)
	}
	if e := stAfter.Entries["p-s3-disp"]; e == nil || len(e.Evidence) == 0 ||
		e.Evidence[0].SessionClass != entry.SessionDispatchedTask || e.Evidence[0].Authority != entry.AuthAutomatedDispatch {
		t.Fatalf("p-s3-disp evidence not backfilled as automated_dispatch: %+v", e)
	}
	if e := stAfter.Entries["i-clocka-dormant"]; e == nil || e.Status != entry.Stable {
		t.Fatalf("Clock A dormant rule not revived: %+v", e)
	}
	if e := stAfter.Entries["i-guardrail-sens"]; e == nil || !entry.IsGuardrailExempt(e) || e.IsSensitive() {
		t.Fatalf("guardrail exemption failed: %+v", e)
	}
	if e := stAfter.Entries["p-fiction-fp"]; e == nil || e.IsSensitive() {
		t.Fatalf("fiction relationships false positive not cleared: %+v", e)
	}
	if e := stAfter.Entries["t-quota-fp"]; e == nil || e.IsSensitive() {
		t.Fatalf("API quota health false positive not cleared: %+v", e)
	}
	if e := stAfter.Entries["i-ops-over"]; e == nil || e.MemoryClass == entry.ClassOpsRunbook {
		t.Fatalf("over-classified universal rule still marked ops_runbook: %+v", e)
	}
	if e := stAfter.Entries["t-ops-real"]; e == nil || e.MemoryClass != entry.ClassOpsRunbook {
		t.Fatalf("genuine ops runbook not marked: %+v", e)
	}
	if p1 := stAfter.Proposal("K-0001"); p1 == nil || p1.Status != "expired" {
		t.Fatalf("legacy person_fact proposal not expired: %+v", p1)
	}
	if p2 := stAfter.Proposal("K-0002"); p2 == nil || p2.Status != "pending" {
		t.Fatalf("non-person_fact proposal should stay pending: %+v", p2)
	}

	ls, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ls.Rules) == 0 {
		t.Fatalf("expected populated ledger-state.json after Phase 2")
	}
	hasHardSeed := false
	for _, r := range ls.Rules {
		if r.Status == ledger.StatusHard && strings.Contains(r.Text, "核对浇水记录") {
			hasHardSeed = true
		}
	}
	if !hasHardSeed {
		t.Fatalf("user_confirmed hard seed missing in ledger-state.json: %+v", ls.Rules)
	}

	pt, err := portrait.LoadExisting(dir)
	if err != nil || pt == nil {
		t.Fatalf("portrait.json not created: %v", err)
	}
	if pt.GuardrailCount < 1 {
		t.Fatalf("expected guardrail in portrait.json: %+v", pt)
	}

	prof, err := profile.Load(dir)
	if err != nil || prof == nil || prof.Day != today {
		t.Fatalf("profile-summary.json not repaired with Day=%s: %+v err=%v", today, prof, err)
	}

	// 3. Idempotent second -apply run.
	secondRep, err := RunMigrateV05(context.Background(), MigrateV05Options{
		StateDir: dir,
		SeedPath: seedPath,
		Apply:    true,
		SkipLLM:  true,
		Today:    today,
		Lang:     "zh-Hans",
		Now:      func() time.Time { return fixedNow.Add(2 * time.Second) },
	})
	if err != nil {
		t.Fatalf("second apply failed: %v", err)
	}
	if secondRep.Phase1.ClockARevived != 0 || secondRep.Phase1.PersonFactExpired != 0 ||
		secondRep.Phase1.SensitivityFixed != 0 || secondRep.Phase1.OpsUnmarked != 0 ||
		secondRep.Phase1.S3EvidenceBackfilled != 0 {
		t.Fatalf("second apply was not idempotent in Phase 1: %+v", secondRep.Phase1)
	}
	if secondRep.Phase2.SeedNew != 0 {
		t.Fatalf("second apply created duplicate seeds: %+v", secondRep.Phase2)
	}

	// 4. Tampered backup checksum must refuse rollback and leave live files untouched.
	tamperTS := secondRep.BackupTS
	tamperFile := filepath.Join(secondRep.BackupDir, "state.json")
	if err := os.WriteFile(tamperFile, []byte(`{"tampered":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RollbackV05(dir, tamperTS); err == nil {
		t.Fatal("expected RollbackV05 to reject tampered SHA256SUMS")
	}

	// 5. Byte-exact rollback to initial pre-migration backup.
	if err := RollbackV05(dir, applyRep.BackupTS); err != nil {
		t.Fatalf("RollbackV05 failed: %v", err)
	}
	for _, name := range []string{"state.json", overview.File, profile.FileName} {
		gotHash, err := fileSHA256(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat restored %s: %v", name, err)
		}
		if gotHash != beforeFiles[name] {
			t.Fatalf("restored %s checksum mismatch: got %s want %s", name, gotHash, beforeFiles[name])
		}
	}
	for _, sidecar := range []string{ledger.File, portrait.FileName} {
		if _, err := os.Stat(filepath.Join(dir, sidecar)); !os.IsNotExist(err) {
			t.Fatalf("newly created sidecar %s was not removed on rollback: err=%v", sidecar, err)
		}
	}
}
