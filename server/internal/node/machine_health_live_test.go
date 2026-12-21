//go:build healthlive && (linux || darwin)

package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestLiveStartHealth reads this computer for real (no fakes) and checks an Agent start in a new temporary directory:
// when the readings hold a problem that refuses starts, or the directory's disk is full, session.start is refused with
// it before anything starts; otherwise the check lets the start by. Build the test binary first, then run it as is
// and under a lowered limit (exec, so the limit is not spent on a fork), or with TMPDIR on a nearly full disk:
//
//	go test -c -tags healthlive -o node.test ./internal/node
//	sh -c 'ulimit -u 200; exec ./node.test -test.run TestLiveStartHealth -test.v'
//	TMPDIR=/Volumes/<small full disk>/ ./node.test -test.run TestLiveStartHealth -test.v
func TestLiveStartHealth(t *testing.T) {
	n, _ := testNode(t)
	cwd := t.TempDir()
	problems := n.refreshHealth(time.Now())
	for _, p := range problems {
		t.Logf("problem: %s", healthLine(p))
	}
	_, readDisk := n.health.Readers()
	own, ownFull := readDisk(cwd, proto.DiskHoldsWorkspace)
	ownFull = ownFull && own.Severity == proto.ProblemCritical
	if !slices.ContainsFunc(problems, proto.MachineProblem.RefusesStarts) && !ownFull {
		if err := n.startHealthRefusal(context.Background(), cwd); err != nil {
			t.Fatalf("no problem refuses starts, but the start was refused: %v", err)
		}
		t.Log("nothing refuses a start here")
		return
	}
	_, err := nodeCall(t, n, "session.start", map[string]any{"cwd": cwd, "prompt": "hello"})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.MachineUnhealthy {
		t.Fatalf("want a %s refusal, got %v", proto.MachineUnhealthy, err)
	}
	var data map[string]any
	_ = json.Unmarshal(re.Data, &data)
	t.Logf("refused: %s\ndata: %s", re.Message, re.Data)
	if data["delivered"] != "none" || data["reason"] == nil {
		t.Fatalf("refusal data = %s", re.Data)
	}
}
