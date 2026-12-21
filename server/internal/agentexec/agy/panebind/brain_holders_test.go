package panebind_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
)

func TestBrainHoldersUsesOneBudgetAndExcludesManagedWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), panebind.ProbeTimeout)
		defer cancel()
		p := panebind.BrainHoldersPorts{
			Agent: "agy", RootPid: 42,
			ListProcs: func(context.Context) (map[int]panebind.Proc, error) {
				return map[int]panebind.Proc{
					7: {Cmd: "agy"}, 8: {Cmd: "agy"}, 9: {Cmd: "agy"},
					10: {Cmd: "agy", PPID: 42}, 11: {Cmd: "agy"}, 12: {Cmd: "other"},
				}, nil
			},
			IsACP: func(pid int) bool { return pid == 11 },
			Alive: func(int) bool { return true },
			OpenFiles: func(ctx context.Context, pid int) ([]string, bool) {
				if pid < 7 || pid > 9 {
					t.Errorf("probed an unrelated process %d", pid)
				}
				select {
				case <-ctx.Done():
					return nil, false
				case <-time.After(panebind.ProbeTimeout * 2 / 5):
					return []string{"/work/brain/" + migPbTestID}, true
				}
			},
		}
		if got, ok := panebind.BrainHolders(ctx, p); !ok || len(got[migPbTestID]) != 3 {
			t.Fatalf("incomplete probe: %v, %v", got, ok)
		}
	})
}
