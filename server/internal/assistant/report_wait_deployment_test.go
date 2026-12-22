//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReportedDeploymentWaitUsesServingCommitObserver(t *testing.T) {
	for _, scenario := range []string{"short", "late SHA", "late intent", "repository cut"} {
		t.Run(scenario, func(t *testing.T) {
			s, f, task, c, now := runtimeWaitFixture(t)
			now = now.Add(-5 * time.Minute)
			commit, before, after := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
			reason := "等待本机部署包含 nwverse/persona commit " + commit // i18n-ignore: literal Agent event report.
			switch scenario {
			case "late SHA":
				reason = "Wait for local_hub deployment of nwverse/persona to contain " + strings.Repeat("観測", 180) + " commit " + commit // i18n-ignore: CJK report data.
			case "late intent":
				reason = strings.Repeat("観測", 180) + " Wait for local_hub deployment of nwverse/persona to contain commit " + commit // i18n-ignore: CJK report data.
			case "repository cut":
				note := " [wait until local_hub nwverse/persona contains commit " + commit + "]"
				prefix := "Wait for local_hub deployment to contain "
				reason = prefix + strings.Repeat("x", 600-len(note)-len(prefix)-11) + " nwverse/persona " + strings.Repeat("x", 100) + " commit " + commit
			}
			hub := &runningHub{commit: before}
			s.deploy.hubBuild = hub.build
			s.deploy.forge = &fakeForge{sha: commit, contains: map[string]bool{before: false}}
			manifest := filepath.Join(t.TempDir(), deployedCommitsName)
			if err := os.WriteFile(manifest, []byte(fmt.Sprintf("%s\n# repo: nwverse/persona\n%s Running build\n%s Ancestor\n", deployedCommitsHeader, after, commit)), 0600); err != nil {
				t.Fatal(err)
			}
			s.deploy.listPaths = []string{manifest}
			raw, _ := json.Marshal(map[string]any{"kind": "blocked", "text": reason})
			if _, err := s.reportToSupervisor(t.Context(), c.MachineID, c.SessionID, raw, now); err != nil {
				t.Fatal(err)
			}
			got := todoNow(s, task.ID)
			if got.WaitState == nil || got.WaitState.WaitingOn != assistantwire.WaitExternal || got.WaitState.Target.Ref != commit {
				t.Fatalf("no parsed deployment wait: %+v", got.WaitState)
			}
			binding := runtimeDeploymentWait(got.WaitState)
			if binding == nil || binding.Environment != "local_hub" || binding.Repository != "nwverse/persona" || binding.Commit != commit || len(got.WaitState.Reason) > 600 || !got.WaitState.Until.IsZero() {
				t.Fatalf("stored reason lost deployment binding or became a generic timer: wait=%+v binding=%+v", got.WaitState, binding)
			}
			if scenario == "short" && got.WaitState.Reason != reason {
				t.Fatal("short valid reason changed")
			}
			if b := got.currentRuntimeBlock(); b == nil || b.Recheck {
				t.Fatalf("an observed deployment was treated as an unsupported wait: %+v", b)
			}
			c.UpdatedAt = now.Add(time.Minute)
			f.setSessions(c.MachineID, c)
			got, _ = s.backfillCloseout(t.Context(), got, machineSessions{c.MachineID: {list: []proto.Session{c}}}, now.Add(2*time.Minute))
			parked := got.Supervision.parking()
			if d, ok := parkedDeployment(parked); !ok || d.Commit != commit {
				t.Fatalf("report was not bound to the existing deployment observer: %+v", parked)
			}
			s.sweepDeploys(time.Now())
			if got := todoNow(s, task.ID); got.Supervision.State != reviewParked || pendingReviewSignal(s, task.ID) {
				t.Fatal("a candidate manifest without a matching serving commit woke the task")
			}
			hub.deploy(after)
			s.sweepDeploys(time.Now())
			got = todoNow(s, task.ID)
			if got.DoneAt != nil || got.Supervision.State != reviewPending || !pendingReviewSignal(s, task.ID) {
				t.Fatalf("matching serving commit did not wake supervisor review: %+v", got.Supervision)
			}
			if detail := got.Supervision.parkDeploymentDetail(); !strings.Contains(detail, commit) || !strings.Contains(detail, after) {
				t.Fatalf("lost deployment evidence: %s", detail)
			}

		})
	}
}

func TestReportedDeploymentWaitStructuredTarget(t *testing.T) {
	commit := strings.Repeat("a", 40)
	reason := "Wait for local_hub deployment of nwverse/persona to contain commit " + commit
	w := &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
		Target: assistantwire.TaskWaitTarget{Ref: commit}, Reason: reason}
	if runtimeDeploymentWait(w) == nil {
		t.Fatal("structured wait lost the deployment binding")
	}
	w.Target.Ref = strings.Repeat("b", 40)
	if runtimeDeploymentWait(w) != nil {
		t.Fatal("a mismatched structured target was bound")
	}
	p, ok := closeoutPark(automaticCloseout(reason, "", nil), nil, time.Now(), time.UTC)
	if !ok || p.Evidence.Deploy == nil || p.Evidence.Deploy.Commit != commit {
		t.Fatalf("closeout did not reuse the same event binding: %+v %t", p, ok)
	}
}
