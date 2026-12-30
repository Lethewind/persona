package codexstart_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

func TestCloseUnusedLeavesUsedSessionUntouched(t *testing.T) {
	for _, tc := range []struct {
		name     string
		looks    []bool // the last look is every look after it
		archives []error
		used     bool
		order    string
	}{
		{"used right after closing pane", []bool{false, true}, nil, true, ""},
		{"used on archive retry", []bool{false, false, true}, []error{errTurnRuns, errTurnRuns}, true, "delete,archive"},
		{"unused session archives and cleans up", []bool{false}, nil, false, "delete,archive,stop,release,forget"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				looks := slices.Clone(tc.looks)
				used := func() bool {
					v := looks[0]
					if len(looks) > 1 {
						looks = looks[1:]
					}
					return v
				}
				s := &failedSession{archives: slices.Clone(tc.archives)}
				created := &host.Created{Pane: host.ParsePane("w1:p2"), SpaceID: "w1", SlotID: "w1:t2"}
				err := codexstart.CloseUnused(t.Context(), codexstart.NewAbandonedStart(&stubOrganizer{}, created, "w1", "thread-1"), s, used, func() { s.note("forget") })
				if tc.used != errors.Is(err, codexstart.ErrUsed) || !tc.used && err != nil {
					t.Fatalf("CloseUnused = %v, used %v", err, tc.used)
				}
				if got := strings.Join(s.order, ","); got != tc.order {
					t.Fatalf("cleanup order = %q, want %q", got, tc.order)
				}
				if s.saidArchived() == tc.used {
					t.Fatalf("archive-done log on a used session %v: %q", tc.used, s.logs)
				}
			})
		})
	}
}
