package assistantwire

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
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
