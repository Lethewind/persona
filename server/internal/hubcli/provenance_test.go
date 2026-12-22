package hubcli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestProvenanceCLICommandsAndInertOutput(t *testing.T) {
	now := time.Date(2026, 12, 20, 22, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/assistant/provenance":
			_ = json.NewEncoder(w).Encode(assistantwire.ProvenanceListResponse{
				GuardMode: assistantwire.ProvenanceGuardEnforce,
				Items: []assistantwire.ArtifactProvenanceVersion{{
					ArtifactID:    "memory_file:default:dreaming.md",
					Version:       2,
					ArtifactKind:  assistantwire.ArtifactKindMemoryFile,
					Source:        assistantwire.ProvenanceSourceOwnerManual,
					PinnedOwner:   true,
					ContentDigest: "sha256:abcdef1234567890",
					CreatedAt:     now,
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/assistant/provenance/memory_file:default:dreaming.md/history":
			_ = json.NewEncoder(w).Encode(assistantwire.ProvenanceHistoryResponse{
				ArtifactID: "memory_file:default:dreaming.md",
				GuardMode:  assistantwire.ProvenanceGuardObserve,
				Versions: []assistantwire.ArtifactProvenanceVersion{{
					ArtifactID:    "memory_file:default:dreaming.md",
					Version:       2,
					Source:        assistantwire.ProvenanceSourceOwnerRollback,
					PinnedOwner:   true,
					Author:        "owner\x1b[31m",
					Note:          "clean\nline",
					ContentDigest: "sha256:abcdef1234567890",
					CreatedAt:     now,
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/provenance/memory_file:default:dreaming.md/rollback":
			var req assistantwire.ProvenanceRollbackRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.ExpectedVersion != 2 || req.TargetVersion != 1 {
				http.Error(w, "bad versions", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(assistantwire.ProvenanceRollbackResponse{
				Version: assistantwire.ArtifactProvenanceVersion{
					ArtifactID:          "memory_file:default:dreaming.md",
					Version:             3,
					Source:              assistantwire.ProvenanceSourceOwnerRollback,
					RestoredFromVersion: 1,
					ContentDigest:       "sha256:1111222233334444",
				},
				Resynced: true,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/assistant/provenance/staged":
			_ = json.NewEncoder(w).Encode(assistantwire.ProvenanceStagedListResponse{
				GuardMode: assistantwire.ProvenanceGuardEnforce,
				Items: []assistantwire.ArtifactProvenanceStaged{{
					StageID:     "stg_1",
					ArtifactID:  "memory_file:default:dreaming.md",
					BaseVersion: 3,
					Source:      assistantwire.ProvenanceSourceAutomatedRetro,
					Status:      assistantwire.ProvenanceStagePending,
					Reason:      "blocked\x1b[2J",
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/provenance/staged/stg_1/approve":
			_ = json.NewEncoder(w).Encode(assistantwire.ProvenanceStageDecisionResponse{
				Staged: assistantwire.ArtifactProvenanceStaged{StageID: "stg_1", Status: assistantwire.ProvenanceStageApproved},
				Applied: &assistantwire.ArtifactProvenanceVersion{
					Version:       4,
					ContentDigest: "sha256:9999000011112222",
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/provenance/staged/stg_1/reject":
			_ = json.NewEncoder(w).Encode(assistantwire.ProvenanceStageDecisionResponse{
				Staged: assistantwire.ArtifactProvenanceStaged{StageID: "stg_1", Status: assistantwire.ProvenanceStageRejected},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	target := &provenanceCallTarget{baseURL: srv.URL, token: "tok", transport: srv.Client().Transport}
	run := func(args ...string) string {
		t.Helper()
		var buf bytes.Buffer
		if err := provenanceWithTarget(t.Context(), "hub ", args, &buf, target); err != nil {
			t.Fatalf("args %v: %v", args, err)
		}
		return buf.String()
	}

	if out := run("list", "--kind", "memory_file"); !strings.Contains(out, "Guard mode: enforce") || !strings.Contains(out, "dreaming.md") {
		t.Fatalf("list output: %q", out)
	}
	histOut := run("history", "memory_file:default:dreaming.md")
	if strings.Contains(histOut, "\x1b") || !strings.Contains(histOut, "<ESC>[31m") || !strings.Contains(histOut, "<U+000A>") {
		t.Fatalf("history output did not neutralize terminal escapes: %q", histOut)
	}
	if out := run("rollback", "memory_file:default:dreaming.md", "--expected", "2", "--target", "1"); !strings.Contains(out, "-> v3") || !strings.Contains(out, "resynced=true") {
		t.Fatalf("rollback output: %q", out)
	}
	stagedOut := run("staged", "--status", "pending")
	if strings.Contains(stagedOut, "\x1b") || !strings.Contains(stagedOut, "<ESC>[2J") {
		t.Fatalf("staged output did not neutralize escapes: %q", stagedOut)
	}
	if out := run("approve", "stg_1"); !strings.Contains(out, "applied v4") {
		t.Fatalf("approve output: %q", out)
	}
	if out := run("reject", "stg_1"); !strings.Contains(out, "stg_1 rejected") {
		t.Fatalf("reject output: %q", out)
	}
	if err := provenanceWithTarget(t.Context(), "hub ", []string{"rollback", "id-only"}, &bytes.Buffer{}, target); err == nil {
		t.Fatal("expected usage error for missing --expected/--target")
	}
	if err := provenanceWithTarget(t.Context(), "hub ", []string{"rollback", "   ", "--expected", "2", "--target", "1"}, &bytes.Buffer{}, target); err == nil {
		t.Fatal("expected usage error for blank rollback artifact id")
	}
}

func TestProvenanceCLIMachineScopedArtifactIDs(t *testing.T) {
	scope := assistantwire.MachineArtifactScope("mac-a", "/Users/alice/.persona/assistant", "")
	artID := string(assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, scope, "dreaming.md"))
	now := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/assistant/provenance/"+artID+"/history":
			_ = json.NewEncoder(w).Encode(assistantwire.ProvenanceHistoryResponse{
				ArtifactID: assistantwire.ProvenanceArtifactID(artID),
				GuardMode:  assistantwire.ProvenanceGuardEnforce,
				Versions: []assistantwire.ArtifactProvenanceVersion{{
					ArtifactID:    assistantwire.ProvenanceArtifactID(artID),
					Version:       1,
					Source:        assistantwire.ProvenanceSourceOwnerManual,
					PinnedOwner:   true,
					Author:        "owner",
					MachineID:     "mac-a",
					ContentDigest: "sha256:1234567890abcdef",
					CreatedAt:     now,
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/provenance/"+artID+"/rollback":
			_ = json.NewEncoder(w).Encode(assistantwire.ProvenanceRollbackResponse{
				Version: assistantwire.ArtifactProvenanceVersion{
					ArtifactID:          assistantwire.ProvenanceArtifactID(artID),
					Version:             2,
					MachineID:           "mac-a",
					RestoredFromVersion: 1,
					ContentDigest:       "sha256:1234567890abcdef",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	target := &provenanceCallTarget{baseURL: srv.URL, token: "tok", transport: srv.Client().Transport}
	var histBuf bytes.Buffer
	if err := provenanceWithTarget(t.Context(), "hub ", []string{"history", artID}, &histBuf, target); err != nil {
		t.Fatalf("history machine-scoped: %v", err)
	}
	if !strings.Contains(histBuf.String(), artID) || !strings.Contains(histBuf.String(), "machine=mac-a") {
		t.Fatalf("history output missing machine-scoped id/machine: %q", histBuf.String())
	}
	var rbBuf bytes.Buffer
	if err := provenanceWithTarget(t.Context(), "hub ", []string{"rollback", artID, "--expected", "1", "--target", "1"}, &rbBuf, target); err != nil {
		t.Fatalf("rollback machine-scoped: %v", err)
	}
	if !strings.Contains(rbBuf.String(), artID) {
		t.Fatalf("rollback output missing machine-scoped id: %q", rbBuf.String())
	}
}
