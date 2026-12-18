package taskapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestCriterionArtifactsRejectUnsafeEvidence(t *testing.T) {
	linkedMachine := func(wireids.MachineID) bool { return false }
	for _, bad := range []assistantwire.CriterionArtifact{
		{Kind: assistantwire.CriterionArtifactKindURL, URL: "javascript:alert(1)"},
		{Kind: assistantwire.CriterionArtifactKindURL, URL: "https://user:secret@example.com"},
		{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "unrelated", Path: "/tmp/export.html"},
		{Kind: assistantwire.CriterionArtifactKindDeploy},
		{Kind: assistantwire.CriterionArtifactKind("future")},
	} {
		if _, err := CleanCriterionArtifacts([]assistantwire.CriterionArtifact{bad}, "", nil, linkedMachine); err == nil {
			t.Fatalf("accepted unsafe evidence: %+v", bad)
		}
	}
}

func TestCriterionArtifactsNodePaths(t *testing.T) {
	linkedMachine := func(machine wireids.MachineID) bool { return machine == "node" }
	for _, kind := range []assistantwire.CriterionArtifactKind{assistantwire.CriterionArtifactKindFile, assistantwire.CriterionArtifactKindImage} {
		for _, path := range []string{`C:\reports\result.html`, `d:/reports/result.png`, `\\server\share\result.png`, `/tmp/result.html`} {
			a := assistantwire.CriterionArtifact{Kind: kind, MachineID: "node", Path: path}
			got, err := CleanCriterionArtifacts([]assistantwire.CriterionArtifact{a}, "", nil, linkedMachine)
			if err != nil || len(got) != 1 || got[0].Path != path {
				t.Errorf("%s %q: %+v %v", kind, path, got, err)
			}
			a.MachineID = "unrelated"
			if _, err := CleanCriterionArtifacts([]assistantwire.CriterionArtifact{a}, "", nil, linkedMachine); err == nil {
				t.Errorf("accepted unrelated computer: %q", path)
			}
		}
		for _, path := range []string{`C:result.html`, `reports/result.png`, `\\server`, ""} {
			if _, err := CleanCriterionArtifacts([]assistantwire.CriterionArtifact{{Kind: kind, MachineID: "node", Path: path}}, "", nil, linkedMachine); err == nil {
				t.Errorf("accepted relative/incomplete path %q", path)
			}
		}
	}
}

func TestDeployArtifactDropsForgedFactsAndProvesCriterion(t *testing.T) {
	input := []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "local-build", Stale: true, CurrentBuild: "forged"}}
	got, err := CleanCriterionArtifacts(input, "", nil, nil)
	if err != nil || got[0].Stale || got[0].CurrentBuild != "" {
		t.Fatalf("registered: %+v, %v", got, err)
	}
	if !input[0].Stale || input[0].CurrentBuild != "forged" {
		t.Fatal("mutated caller evidence")
	}
	if err := CompleteReviewCriteriaError([]string{"Preview"}, []assistantwire.ReviewCheck{{Criterion: "Preview", Met: true, Artifacts: got}}); err != nil {
		t.Fatal(err)
	}
}

func TestCriterionDeploymentPinValidation(t *testing.T) {
	for _, pin := range []string{"", strings.Repeat("A", 40), "short", "not-a-commit"} {
		got, err := CleanCriterionArtifacts([]assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "checked-build", HeadOid: pin, CurrentBuild: "forged"}}, "", nil, nil)
		valid := pin == "" || len(pin) == 40
		if (err == nil) != valid {
			t.Fatalf("pin=%q: %v", pin, err)
		}
		if valid && (got[0].HeadOid != strings.ToLower(pin) || got[0].CurrentBuild != "") {
			t.Fatalf("checked pin or forged observation: %+v", got)
		}
	}
}

// TestCleanCriterionArtifactsDefaultMachine pins the caller-machine fallback and the error locators.
func TestCleanCriterionArtifactsDefaultMachine(t *testing.T) {
	linked := func(machine wireids.MachineID) bool { return machine == "agent-machine" }
	tests := []struct {
		name        string
		kind        assistantwire.CriterionArtifactKind
		machine     wireids.MachineID
		path        string
		defMachine  wireids.MachineID
		wantErr     string
		wantMachine wireids.MachineID
	}{
		{
			name:        "missing machine defaults to caller and passes link check",
			kind:        assistantwire.CriterionArtifactKindFile,
			path:        "/tmp/evidence.png",
			defMachine:  "agent-machine",
			wantMachine: "agent-machine",
		},
		{
			name:        "image kind also defaults",
			kind:        assistantwire.CriterionArtifactKindImage,
			path:        "/tmp/shot.jpg",
			defMachine:  "agent-machine",
			wantMachine: "agent-machine",
		},
		{
			name:        "explicit linked machine is kept",
			kind:        assistantwire.CriterionArtifactKindFile,
			machine:     "agent-machine",
			path:        "/tmp/evidence.png",
			defMachine:  "agent-machine",
			wantMachine: "agent-machine",
		},
		{
			name:       "explicit unlinked machine is rejected",
			kind:       assistantwire.CriterionArtifactKindFile,
			machine:    "other-machine",
			path:       "/tmp/evidence.png",
			defMachine: "agent-machine",
			wantErr:    "artifacts[0]",
		},
		{
			name:       "forged machine is rejected even with a default available",
			kind:       assistantwire.CriterionArtifactKindImage,
			machine:    "forged-machine",
			path:       "/tmp/shot.png",
			defMachine: "agent-machine",
			wantErr:    "not linked",
		},
		{
			name:    "missing machine and no caller machine is rejected",
			kind:    assistantwire.CriterionArtifactKindFile,
			path:    "/tmp/evidence.png",
			wantErr: "machine_id is required",
		},
		{
			name:       "relative path is rejected before machine fill",
			kind:       assistantwire.CriterionArtifactKindFile,
			path:       "reports/evidence.png",
			defMachine: "agent-machine",
			wantErr:    "absolute file path required",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := []assistantwire.CriterionArtifact{{Kind: tc.kind, MachineID: tc.machine, Path: tc.path}}
			got, err := CleanCriterionArtifacts(in, tc.defMachine, nil, linked)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got[0].MachineID != tc.wantMachine {
				t.Fatalf("machine = %q, want %q", got[0].MachineID, tc.wantMachine)
			}
			if tc.machine == "" && in[0].MachineID != "" {
				t.Fatal("default machine must not mutate the caller's input slice element")
			}
		})
	}
}

// TestCleanCriterionArtifactsSecondArtifactLocator proves the j index and kind name the failing object.
func TestCleanCriterionArtifactsSecondArtifactLocator(t *testing.T) {
	linked := func(machine wireids.MachineID) bool { return machine == "agent-machine" }
	in := []assistantwire.CriterionArtifact{
		{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "agent-machine", Path: "/tmp/ok.png"},
		{Kind: assistantwire.CriterionArtifactKindImage, Path: "/tmp/second.png"},
	}
	_, err := CleanCriterionArtifacts(in, "", nil, linked)
	if err == nil {
		t.Fatal("expected second artifact without machine to fail")
	}
	msg := err.Error()
	for _, want := range []string{"artifacts[1]", "image", "machine_id is required"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q lacks %q", msg, want)
		}
	}
}

// TestCleanCriterionArtifactsErrorNeverLeaksPath keeps real path content out of every file/image
// rejection reason. The unique marker is placed in the path and must never appear in the error.
func TestCleanCriterionArtifactsErrorNeverLeaksPath(t *testing.T) {
	const secret = "/secret/real/home/path/do-not-leak-4242/evidence.png"
	linkedFalse := func(wireids.MachineID) bool { return false }
	linkedTrue := func(wireids.MachineID) bool { return true }
	cases := []struct {
		name        string
		machine     wireids.MachineID
		defMachine  wireids.MachineID
		path        string
		linked      func(wireids.MachineID) bool
		wantErrPart string
	}{
		{"unlinked explicit machine", "bad", "agent-machine", secret, linkedFalse, "not linked"},
		{"unlinked caller default", "", "rogue-machine", secret, linkedFalse, "not linked"},
		{"missing machine and no caller", "", "", secret, linkedTrue, "machine_id is required"},
		{"relative path rejected before machine", "agent-machine", "agent-machine", "reports/do-not-leak-4242.png", linkedTrue, "absolute file path required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CleanCriterionArtifacts(
				[]assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindFile, MachineID: tc.machine, Path: tc.path}},
				tc.defMachine, nil, tc.linked)
			if err == nil {
				t.Fatal("expected rejection")
			}
			if !strings.Contains(err.Error(), tc.wantErrPart) {
				t.Fatalf("error %q does not contain %q", err, tc.wantErrPart)
			}
			if strings.Contains(err.Error(), "do-not-leak-4242") || strings.Contains(err.Error(), "/secret/") {
				t.Fatalf("error leaked path content: %v", err)
			}
		})
	}
}
