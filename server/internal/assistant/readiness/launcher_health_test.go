package readiness

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A managed provider whose setting cannot be read is not a launcher that was deleted: a message must not be refused as
// launcher_missing on a failed read (#4437).
func TestUnreadableProviderListIsNotALauncherDeletion(t *testing.T) {
	st := &platformtest.MemStore{}
	f := newFakeHubRD1().withMachine()
	f.launcherList = []proto.Launcher{{Name: "work"}}
	s := newServiceOnRD1(t, f, st)
	ctx := context.Background()
	if err := s.host.Models().PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{{Name: "gw", BaseURL: "http://127.0.0.1:1", Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	if _, state := s.readinessLauncher(ctx, "server", "gw"); state != launcherThere {
		t.Fatalf("a configured managed launcher is not seen: %d", state)
	}
	// Use a cold component so the warm process cache cannot mask the failed store read under test.
	s = newServiceOnRD1(t, f, st)
	st.FailKey(models.LaunchersManagedKey, errors.New("database is restarting"))
	if _, state := s.readinessLauncher(ctx, "server", "gw"); state != launcherUnknownHere {
		t.Fatalf("an unreadable provider list was read as a deletion: %d", state)
	}
}

func TestAssessSharesDeadlineWithLauncherCheck(t *testing.T) {
	st := &platformtest.MemStore{}
	f := newFakeHubRD1().withMachine()
	f.authHold = make(chan struct{})
	t.Cleanup(func() { close(f.authHold) })
	f.hello.Assistant.Launcher = "custom-gw"
	s := newServiceOnRD1(t, f, st)
	start := time.Now()
	out := s.Assess(context.Background(), false, 40*time.Millisecond)
	elapsed := time.Since(start)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("Assess took %s, expected shared wait budget around 40ms", elapsed)
	}
	if len(out.Steps) == 0 {
		t.Fatal("expected readiness steps")
	}
}

func TestReadinessRemembersOnlyCodedMissingPrerequisites(t *testing.T) {
	_, s, _ := readyMachineRD1(t)
	ctx := t.Context()
	for _, code := range []string{proto.CodeClaudeMissing, proto.CodeLauncherMissing} {
		s.StartRefused(ctx, "server", "work", &rpc.Error{Code: code, Message: "HTTP 429"})
		before := s.RecordNow(ctx).Start
		if before == nil || before.Code != code {
			t.Fatalf("missing %s refusal: %+v", code, before)
		}
		for _, err := range []error{
			context.Canceled,
			&rpc.Error{Code: devicewire.CodeNodeClosed, Message: "command not found: claude"},
			&rpc.Error{Code: proto.CodeCodexInvalidConfigModel, Message: "command not found: work"},
			&rpc.Error{Message: "command not found: work"},
			&rpc.Error{Code: code, Message: "terminal only", Data: json.RawMessage(`{"where":"terminal"}`)},
		} {
			s.StartRefused(ctx, "server", "work", err)
			if got := s.RecordNow(ctx).Start; got == nil || *got != *before {
				t.Fatalf("%v replaced the prerequisite: %+v", err, got)
			}
		}
		s.StartRefused(ctx, "server", "work", nil)
		if got := s.RecordNow(ctx).Start; got != nil {
			t.Fatalf("successful start kept %+v", got)
		}
	}
}

// Reading the record later must not promote diagnostic text over the start's
// classification. The same diagnostic can accompany different refusals.
func TestReadinessUsesRecordedStartClass(t *testing.T) {
	for _, tc := range []struct {
		kind, want string
	}{
		{models.ErrKindOther, codeModelUnverified},
		{models.ErrKindTimeout, codeModelUnverified},
		{models.ErrKindModelRoute, proto.TurnErrorModelRoute},
		{models.ErrKindAuth, proto.TurnErrorAuthFailed},
		{models.ErrKindUpstream, proto.TurnErrorUpstreamUnavailable},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			_, s, _ := readyMachineRD1(t)
			s.host.Models().RecordHealth(t.Context(), "server", "claude", models.HealthResult{
				Source: models.HealthSourceStart, Kind: tc.kind, Err: "command not found: claude, invalid API key",
			})
			r := getReadinessRD1(t, s, "", "")
			if cl := readinessStepRD1(t, r, StepClaude); cl.State != StepOK {
				t.Fatalf("diagnostic became a missing prerequisite: %+v", cl)
			}
			if m := readinessStepRD1(t, r, StepModel); m.Code != tc.want {
				t.Fatalf("model: %+v, want %s", m, tc.want)
			}
		})
	}
}
