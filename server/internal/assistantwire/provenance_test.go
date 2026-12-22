package assistantwire

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

func TestProvenanceTypesAndArtifactID(t *testing.T) {
	id := BuildProvenanceArtifactID(ArtifactKindMemoryFile, "", "dreaming.md")
	if id != "memory_file:default:dreaming.md" {
		t.Fatalf("BuildProvenanceArtifactID = %q", id)
	}
	scoped := BuildProvenanceArtifactID(ArtifactKindProjectLesson, "org/repo:sub?x=1#top%20", "fix a/b?c#d%e")
	if strings.ContainsAny(string(scoped), "/ ?#%") {
		t.Fatalf("canonical id must escape slash, space, ?, #, and %%: %q", scoped)
	}
	if !ArtifactKindSharedSkill.Valid() || ArtifactKind("bogus").Valid() {
		t.Fatal("ArtifactKind.Valid mismatch")
	}
	if !ProvenanceSourceOwnerManual.IsOwner() || !ProvenanceSourceOwnerRollback.IsOwner() || ProvenanceSourceAutomatedRetro.IsOwner() {
		t.Fatal("ProvenanceSource.IsOwner mismatch")
	}
	if !ProvenanceSourceAutomatedRetro.IsStagedSource() || !ProvenanceSourceAgentProposal.IsStagedSource() || !ProvenanceSourceSkillSync.IsStagedSource() || ProvenanceSourceOwnerManual.IsStagedSource() {
		t.Fatal("ProvenanceSource.IsStagedSource mismatch")
	}
	if !ProvenanceStagePending.Valid() || !ProvenanceStageApproved.Valid() || !ProvenanceStageRejected.Valid() || ProvenanceStageStatus("x").Valid() {
		t.Fatal("ProvenanceStageStatus.Valid mismatch")
	}
	if !ProvenanceGuardObserve.Valid() || !ProvenanceGuardEnforce.Valid() || ProvenanceGuardMode("x").Valid() {
		t.Fatal("ProvenanceGuardMode.Valid mismatch")
	}

	v := ArtifactProvenanceVersion{
		ArtifactID:    id,
		Version:       1,
		ArtifactKind:  ArtifactKindMemoryFile,
		Scope:         "default",
		Name:          "dreaming.md",
		Source:        ProvenanceSourceOwnerManual,
		PinnedOwner:   true,
		ContentDigest: "sha256:abc",
		ContentBytes:  3,
		CreatedAt:     time.Now().UTC().Truncate(time.Second),
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var got ArtifactProvenanceVersion
	if err := json.Unmarshal(raw, &got); err != nil || got != v {
		t.Fatalf("round-trip mismatch: got=%+v want=%+v err=%v", got, v, err)
	}
}

func TestMachineArtifactScopeAndParsing(t *testing.T) {
	if got := MachineArtifactScope("", "", ""); got != "default" {
		t.Fatalf("empty scope = %q, want default", got)
	}
	if got := MachineArtifactScope("", "", "health"); got != "health" {
		t.Fatalf("legacy space scope = %q, want health", got)
	}

	scopeA := MachineArtifactScope("machine-A", "/Users/alice/.persona/assistant", "")
	scopeB := MachineArtifactScope("machine-B", "/Users/alice/.persona/assistant", "")
	scopeAOthCwd := MachineArtifactScope("machine-A", "/Users/alice/.persona/alt", "")
	scopeAHealth := MachineArtifactScope("machine-A", "/Users/alice/.persona/health", "health")
	if scopeA == scopeB {
		t.Fatalf("distinct machines must produce distinct scopes: %q", scopeA)
	}
	if scopeA == scopeAOthCwd {
		t.Fatalf("distinct cwds on same machine must produce distinct scopes: %q", scopeA)
	}
	if scopeA == scopeAHealth {
		t.Fatalf("distinct spaces must produce distinct scopes: %q", scopeA)
	}

	idA := BuildProvenanceArtifactID(ArtifactKindMemoryFile, scopeA, "MEMORY.md")
	idB := BuildProvenanceArtifactID(ArtifactKindMemoryFile, scopeB, "MEMORY.md")
	if idA == idB {
		t.Fatalf("distinct machines collided on artifact_id: %q", idA)
	}
	if strings.ContainsAny(string(idA), "/ ?#%") {
		t.Fatalf("machine-scoped artifact_id must be URL-safe: %q", idA)
	}
	if gotM, gotSp, gotCwd, scoped := ParseMachineArtifactScope(scopeAHealth); !scoped || gotM != "machine-A" || gotSp != "health" || len(gotCwd) != 12 {
		t.Fatalf("ParseMachineArtifactScope(%q) = (%q, %q, %q, %v)", scopeAHealth, gotM, gotSp, gotCwd, scoped)
	}

	// Special characters in machine ID and space round-trip cleanly and stay URL-safe.
	trickyM := wireids.MachineID("box/a:1,b=2~3?x#y%z ok")
	trickyScope := MachineArtifactScope(trickyM, "/tmp/dir", "sp/a,b=c")
	trickyID := BuildProvenanceArtifactID(ArtifactKindMemoryFile, trickyScope, "notes.md")
	if strings.ContainsAny(string(trickyID), "/ ?#%") {
		t.Fatalf("tricky artifact_id not URL-safe: %q", trickyID)
	}
	if gotM, gotSp, gotCwd, scoped := ParseMachineArtifactScope(trickyScope); !scoped || gotM != trickyM || gotSp != "sp/a,b=c" || len(gotCwd) != 12 {
		t.Fatalf("ParseMachineArtifactScope(tricky) = (%q, %q, %q, %v)", gotM, gotSp, gotCwd, scoped)
	}

	// Very long machine ID (128 bytes) + space + cwd + long filename stays well under 256 bytes.
	longM := wireids.MachineID(strings.Repeat("m", 128))
	longScope := MachineArtifactScope(longM, "/very/long/path/"+strings.Repeat("d", 200), "custom-space")
	longID := BuildProvenanceArtifactID(ArtifactKindMemoryFile, longScope, strings.Repeat("f", 96)+".md")
	if len(longScope) > 256 || len(longID) > 256 {
		t.Fatalf("overlong scope/id: len(scope)=%d len(id)=%d", len(longScope), len(longID))
	}
	if gotM, gotSp, gotCwd, scoped := ParseMachineArtifactScope(longScope); !scoped || gotM != "" || gotSp != "custom-space" || len(gotCwd) != 12 {
		t.Fatalf("ParseMachineArtifactScope(long) = (%q, %q, %q, %v)", gotM, gotSp, gotCwd, scoped)
	}

	// Double-escaping boundary: escapable chars (~, /, :) in machineID must compress before exceeding 256 bytes.
	for _, trickyLongM := range []wireids.MachineID{
		wireids.MachineID(strings.Repeat("~", 30)),
		wireids.MachineID(strings.Repeat("/", 30)),
		wireids.MachineID(strings.Repeat(":", 30)),
	} {
		sc := MachineArtifactScope(trickyLongM, "/home/u/.persona/assistant", strings.Repeat("s", 48))
		aid := BuildProvenanceArtifactID(ArtifactKindMemoryFile, sc, strings.Repeat("n", 101)+".md")
		if len(sc) > 256 || len(aid) > 256 {
			t.Fatalf("double-escape overflow for %q: len(scope)=%d len(id)=%d", trickyLongM, len(sc), len(aid))
		}
		if gotM, gotSp, gotCwd, scoped := ParseMachineArtifactScope(sc); !scoped || gotM != "" || gotSp != strings.Repeat("s", 48) || len(gotCwd) != 12 {
			t.Fatalf("ParseMachineArtifactScope(double-escape) = (%q, %q, %q, %v)", gotM, gotSp, gotCwd, scoped)
		}
	}

	// Legal user space slug "default" MUST NOT be erased into main space "".
	defSpaceScope := MachineArtifactScope("machine-A", "/Users/a/.persona/default", "default")
	if defSpaceScope == scopeA {
		t.Fatalf("space=\"default\" collided with main space=\"\": %q", defSpaceScope)
	}
	if gotM, gotSp, gotCwd, scoped := ParseMachineArtifactScope(defSpaceScope); !scoped || gotM != "machine-A" || gotSp != "default" || len(gotCwd) != 12 {
		t.Fatalf("ParseMachineArtifactScope(space=default) = (%q, %q, %q, %v)", gotM, gotSp, gotCwd, scoped)
	}
	// Empty machine/cwd with space="default" or reserved prefixes round-trips losslessly.
	for _, sp := range []string{"default", "machine=foo", "space=bar", "cwd=baz"} {
		sc := MachineArtifactScope("", "", sp)
		if gotM, gotSp, gotCwd, scoped := ParseMachineArtifactScope(sc); scoped || gotM != "" || gotSp != sp || gotCwd != "" {
			t.Fatalf("ParseMachineArtifactScope(%q -> %q) = (%q, %q, %q, %v), want space=%q", sp, sc, gotM, gotSp, gotCwd, scoped, sp)
		}
	}

	// Rulebooks stay strictly global.
	rbID := BuildProvenanceArtifactID(ArtifactKindRulebook, "", "team-rules")
	if rbID != "rulebook:default:team-rules" {
		t.Fatalf("rulebook artifact_id = %q, want global default", rbID)
	}
}
