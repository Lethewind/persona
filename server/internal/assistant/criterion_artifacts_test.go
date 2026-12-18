//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCriterionArtifactsCaptureObservedHead(t *testing.T) {
	task := Todo{PRStatus: &TodoPRStatus{URL: "https://github.com/example/demo/pull/12", HeadOID: "observed-head"}}
	input := []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: task.PRStatus.URL}}
	got, err := cleanCriterionArtifacts(task, "", input)
	if err != nil || got[0].HeadOid != "observed-head" {
		t.Fatalf("registered: %+v, %v", got, err)
	}
	input[0].HeadOid = "checked-head"
	got, err = cleanCriterionArtifacts(task, "", input)
	if err != nil || got[0].HeadOid != "checked-head" {
		t.Fatalf("overwrote checked head: %+v, %v", got, err)
	}
}

func TestCriterionArtifactsAgentReviewAndClone(t *testing.T) {
	s, f, task := newSupervisedService(t)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	ctx := context.Background()
	at := time.Now().UTC()
	artifact := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "build-1"}
	reports, err := cleanCriterionReports([]criterionReport{{Number: 1, State: "met", Artifacts: []assistantwire.CriterionArtifact{artifact}}}, task.Supervision.DoneWhen)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.recordCriterionReports(ctx, task, "box", "s1", reports, at); err != nil {
		t.Fatal(err)
	}
	got := todoNow(s, task.ID).Supervision
	if len(got.Criteria[0].Artifacts) != 1 || got.Criteria[0].Artifacts[0].Build != "build-1" || got.Criteria[0].By != "agent:box/s1" {
		t.Fatalf("agent evidence lost: %+v", got.Criteria)
	}
	got.Criteria[0].Artifacts[0].Build = "mutated clone"
	if todoNow(s, task.ID).Supervision.Criteria[0].Artifacts[0].Build != "build-1" {
		t.Fatal("artifact aliases live ledger")
	}
	got.applyChecks([]ReviewCheck{{Criterion: task.Supervision.DoneWhen[0], Met: true, Artifacts: []assistantwire.CriterionArtifact{artifact}}}, at, "supervisor:conv1")
	if got.Criteria[0].Artifacts[0].Build != "build-1" || got.Criteria[0].By != "supervisor:conv1" {
		t.Fatal("review evidence lost")
	}
}

func TestCriterionArtifactsPersistAcrossRestart(t *testing.T) {
	database := todoTestDB(t)
	s, f, task := newSupervisedServiceOn(t, database)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	artifact := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "build-persisted"}
	if err := s.recordCriterionReports(context.Background(), task, "box", "s1", []criterionReport{{Number: 1, State: "met", Artifacts: []assistantwire.CriterionArtifact{artifact}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	restarted := newServiceOn(t, f, database)
	if err := restarted.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := todoNow(restarted, task.ID).Supervision.Criteria[0]
	if len(got.Artifacts) != 1 || got.Artifacts[0].Build != "build-persisted" || got.By != "agent:box/s1" {
		t.Fatalf("restart lost evidence: %+v", got)
	}
}

func TestCriterionArtifactsThroughReportingTools(t *testing.T) {
	s, f, task := newSupervisedService(t)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	raw, err := json.Marshal(map[string]any{"kind": "progress", "text": "Preview checked", "criteria": []map[string]any{{"number": 1, "state": "met", "artifacts": []map[string]any{{"kind": "deploy", "build": "build-tool"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.reportToSupervisor(context.Background(), "box", "s1", raw, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := todoNow(s, task.ID).Supervision.Criteria[0]
	if len(got.Artifacts) != 1 || got.Artifacts[0].Build != "build-tool" {
		t.Fatalf("report tool lost artifacts: %+v", got)
	}
	waitsForReview(t, s, f, task.ID, "Preview is ready")
	args := rolloutDecision()
	args["checks"] = []ReviewCheck{{Criterion: task.Supervision.DoneWhen[0], Met: true, Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "build-reviewed"}}}}
	if _, err = reviewErr(s, task.ID, args); err != nil {
		t.Fatal(err)
	}
	sup := todoNow(s, task.ID).Supervision
	if sup.Criteria[0].Artifacts[0].Build != "build-reviewed" || sup.Reviews[len(sup.Reviews)-1].Checks[0].Artifacts[0].Build != "build-reviewed" {
		t.Fatal("review tool lost artifacts")
	}
}

// TestCriterionArtifactsReportMachineWiring is the root wiring counterexample for the caller-machine
// default: a real report_to_supervisor path accepts file/image artifacts that omit machine_id and
// stores the reporting agent's machine. It kills a mutation that stops passing the caller machine.
func TestCriterionArtifactsReportMachineWiring(t *testing.T) {
	s, f, task := newSupervisedService(t)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	a := todoNow(s, task.ID).Agents[0]
	raw, _ := json.Marshal(map[string]any{"kind": "progress", "text": "checked", "criteria": []map[string]any{{
		"number": 1, "state": "met",
		"artifacts": []map[string]any{{"kind": "file", "path": "/tmp/u2-a.log"}, {"kind": "image", "path": "/tmp/u2-b.png"}},
	}}})
	if _, err := s.reportToSupervisor(context.Background(), a.MachineID, a.SessionID, raw, time.Now()); err != nil {
		t.Fatalf("omitted machine_id should default to the caller machine: %v", err)
	}
	got := todoNow(s, task.ID).Supervision.Criteria[0].Artifacts
	if len(got) != 2 || string(got[0].MachineID) != a.MachineID || string(got[1].MachineID) != a.MachineID {
		t.Fatalf("machine not defaulted to caller %q: %+v", a.MachineID, got)
	}
	// A forged explicit machine is rejected with a 1-based criteria number and the artifact index.
	secret := "/secret/u2-wiring/do-not-leak-77.png"
	bad, _ := json.Marshal(map[string]any{"kind": "progress", "text": "checked", "criteria": []map[string]any{{
		"number": 1, "state": "met",
		"artifacts": []map[string]any{
			{"kind": "file", "path": "/tmp/u2-a.log"},
			{"kind": "image", "machine_id": "forged-machine", "path": secret},
		},
	}}})
	_, err := s.reportToSupervisor(context.Background(), a.MachineID, a.SessionID, bad, time.Now())
	if err == nil || !strings.Contains(err.Error(), "criteria[1].artifacts[1]") || !strings.Contains(err.Error(), "not linked") {
		t.Fatalf("forged machine should locate criteria[1].artifacts[1]: %v", err)
	}
	if strings.Contains(err.Error(), "do-not-leak-77") || strings.Contains(err.Error(), "/secret/") {
		t.Fatalf("error leaked path content: %v", err)
	}
}
