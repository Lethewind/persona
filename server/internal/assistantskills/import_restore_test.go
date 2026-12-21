package assistantskills

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImporterRestoreReplacesUserSkillAndEnforcesGuards(t *testing.T) {
	imp, target := importFixture(t)
	ctx := context.Background()

	v1Manifest := "---\nname: rollback-skill\ndescription: Version 1.\n---\n# V1\n"
	v2Manifest := "---\nname: rollback-skill\ndescription: Version 2.\n---\n# V2\n"
	zipV1 := skillZIP(t,
		zipEntry{name: "SKILL.md", body: v1Manifest},
		zipEntry{name: "notes.txt", body: "payload-v1"},
	)
	zipV2 := skillZIP(t,
		zipEntry{name: "SKILL.md", body: v2Manifest},
		zipEntry{name: "notes.txt", body: "payload-v2"},
	)

	// Install v1 via normal preview -> install.
	prev, err := imp.Import(ctx, target, ImportRequest{Op: "preview", Archive: zipV1})
	if err != nil {
		t.Fatalf("preview v1: %v", err)
	}
	inst, err := imp.Import(ctx, target, ImportRequest{Op: "install", Archive: zipV1, Reference: prev.Reference})
	if err != nil {
		t.Fatalf("install v1: %v", err)
	}
	skillPath := filepath.Join(UserDir(), "rollback-skill", "notes.txt")
	rawV1, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatalf("read v1 file: %v", err)
	}
	shaV1 := sha256.Sum256(rawV1)

	// Normal preview of v2 hits skill_conflict (existing user skill).
	if _, err := imp.Import(ctx, target, ImportRequest{Op: "preview", Archive: zipV2}); err == nil {
		t.Fatal("expected normal preview over installed skill to fail with skill_conflict")
	} else {
		importErrorCode(t, err, "skill_conflict")
	}

	// Restore with mismatched ExpectedName MUST be rejected without modifying disk.
	if _, err := imp.Import(ctx, target, ImportRequest{Op: "restore", Archive: zipV2, ExpectedName: "other-skill"}); err == nil {
		t.Fatal("expected mismatched expected_name to fail")
	} else {
		importErrorCode(t, err, "skill_import_request")
	}
	if _, err := imp.Import(ctx, target, ImportRequest{Op: "restore", Archive: zipV2}); err == nil {
		t.Fatal("expected empty expected_name to fail")
	} else {
		importErrorCode(t, err, "skill_import_request")
	}

	// Controlled restore replaces existing user skill v1 -> v2 cleanly.
	resV2, err := imp.Import(ctx, target, ImportRequest{Op: "restore", Archive: zipV2, ExpectedName: "rollback-skill"})
	if err != nil {
		t.Fatalf("restore v2: %v", err)
	}
	if resV2.Status != "installed" || resV2.Name != "rollback-skill" || resV2.Destination != inst.Destination {
		t.Fatalf("unexpected restore v2 result: %+v", resV2)
	}
	if got, err := os.ReadFile(skillPath); err != nil || string(got) != "payload-v2" {
		t.Fatalf("v2 disk content = %q err=%v", string(got), err)
	}

	// Controlled restore rolls back v2 -> v1 with exact SHA-256 parity and zero leftover backups/staging.
	if _, err := imp.Import(ctx, target, ImportRequest{Op: "restore", Archive: zipV1, ExpectedName: "rollback-skill"}); err != nil {
		t.Fatalf("restore v1: %v", err)
	}
	gotV1, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatalf("read restored v1 file: %v", err)
	}
	if sha256.Sum256(gotV1) != shaV1 {
		t.Fatalf("restored SHA-256 mismatch: got %q", string(gotV1))
	}
	assertNoImportStaging(t)
	entries, _ := os.ReadDir(UserDir())
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".rollback-backup-") {
			t.Fatalf("rollback backup leaked: %s", e.Name())
		}
	}

	// Restore MUST still refuse builtin, plugin, and workspace (.claude/skills) collisions.
	builtins := builtinNames()
	if len(builtins) > 0 {
		bn := builtins[0]
		bZip := skillZIP(t, zipEntry{name: "SKILL.md", body: "---\nname: " + bn + "\ndescription: Collides builtin.\n---\n"})
		if _, err := imp.Import(ctx, target, ImportRequest{Op: "restore", Archive: bZip, ExpectedName: bn}); err == nil {
			t.Fatalf("expected builtin collision %q to be refused", bn)
		} else {
			importErrorCode(t, err, "skill_conflict")
		}
	}
	wsDir := filepath.Join(target.Cwd, ".claude", "skills", "ws-only")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wsZip := skillZIP(t, zipEntry{name: "SKILL.md", body: "---\nname: ws-only\ndescription: Collides workspace.\n---\n"})
	if _, err := imp.Import(ctx, target, ImportRequest{Op: "restore", Archive: wsZip, ExpectedName: "ws-only"}); err == nil {
		t.Fatal("expected workspace .claude/skills collision to be refused")
	} else {
		importErrorCode(t, err, "skill_conflict")
	}
}
