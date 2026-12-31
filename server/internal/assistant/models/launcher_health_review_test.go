package models

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func ageTerminalReviewCheck(c *Component, machine, launcher string) {
	editHealth(c, machine, launcher, func(r *LauncherHealth) { r.CheckedAt = time.Now().Add(-time.Minute) })
	c.health.Mu.Lock()
	c.health.publishCachedRecsLocked()
	c.health.Mu.Unlock()
}

func TestTerminalReviewAgentStartTool(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, runtime, channel string
	}{
		{"launcher", "codex", "", ""},
		{"channel", "", "", "native:codex"},
		{"pair", "", "codex", "native:codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newRoleLaunchComponent(t)
			ctx := t.Context()
			recordHooksReviewStart(c, ctx, "box", "codex")
			req := LaunchResolveReq{
				EntryPoint: "agent_start", DraftFn: launchadapt.DraftFromAgentStart,
				Draft:        assistantwire.LaunchDraftInput{Machine: "box", Workdir: "/code/app", Launcher: tc.launcher, Runtime: tc.runtime, Channel: tc.channel},
				Caller:       assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
				TaskDispatch: true, DescribePreset: true, FailClosedReadonly: true,
			}
			wire, _, err := c.ResolveLaunch(ctx, req)
			if err != nil || wire.Channel != "native:codex" || wire.LegacyLauncher != "codex" {
				t.Fatalf("explicit agent_start resolved %q on %q, err = %v", wire.LegacyLauncher, wire.Channel, err)
			}
			if r := healthState(c, "box", "codex"); r.State != HealthBlocked || !r.TerminalReviewNoticeActive {
				t.Fatalf("resolution alone cleared the block: %+v", r)
			}
			recordHooksReviewStart(c, ctx, "box", "codex")
			if len(h.Pushes()) != 1 {
				t.Fatal("unresolved retry repeated the notice")
			}
			if _, _, err := c.ResolveLaunch(WithRetryDeferUnhealthy(ctx, true, true), req); err == nil {
				t.Fatal("automatic retry bypassed terminal review")
			}
			c.RecordStartSuccess(ctx, "box", wire.LegacyLauncher)
			if r := healthState(c, "box", "codex"); r.State != HealthOK || r.TerminalReviewNoticeActive {
				t.Fatalf("successful retry did not recover: %+v", r)
			}
		})
	}
}

func TestTerminalReviewRecoversFromSessionList(t *testing.T) {
	for _, status := range []string{proto.StatusWorking, proto.StatusDone, proto.StatusIdle} {
		t.Run(status, func(t *testing.T) {
			h := newHealthCleanupHost(t)
			h.standalone = true
			ctx := t.Context()
			c := New(h)
			recordHooksReviewStart(c, ctx, "box", "codex")
			first := healthState(c, "box", "codex")
			row := proto.Session{SessionID: "fresh", Launcher: "codex", Status: status, UpdatedAt: time.Now()}
			row.SetStartedAt(row.UpdatedAt)
			if status != proto.StatusWorking {
				row.LastText = "Ready"
			}
			list := assistantwire.DeviceSessions{MachineID: "box", Sessions: []proto.Session{row}}
			c = New(h)
			c.FollowStarts(ctx, list)
			got := healthState(c, "box", "codex")
			if got.State != HealthOK || got.Kind != "" || got.BlockedReason != "" || got.Fails != 0 || got.TerminalReviewNoticeActive || !got.CheckedAt.Equal(row.UpdatedAt) || got.Source != HealthSourceSession {
				t.Fatalf("fresh %s session did not recover: %+v", status, got)
			}
			c.FollowStarts(ctx, list)
			if r := healthState(c, "box", "codex"); r.Rev != got.Rev {
				t.Fatalf("replayed list changed revision from %d to %d", got.Rev, r.Rev)
			}
			c = New(h)
			if r := healthState(c, "box", "codex"); r.State != HealthOK || r.TerminalReviewNoticeActive || !r.TerminalReviewNotifiedAt.Equal(first.TerminalReviewNotifiedAt) {
				t.Fatalf("reloaded recovery lost the notice cooldown: %+v", r)
			}
			recordHooksReviewStart(c, ctx, "box", "codex")
			c.FollowStarts(ctx, list)
			if r := healthState(c, "box", "codex"); r.State != HealthBlocked || !r.TerminalReviewNoticeActive || len(h.Pushes()) != 1 {
				t.Fatalf("old session or cooldown mishandled a new block: %+v", r)
			}
		})
	}
}

func TestTerminalReviewDelayedSettleIgnoresMetadataRefresh(t *testing.T) {
	c, h := launcherHealthHub(t)
	ctx := t.Context()
	row := proto.Session{SessionID: "existing", Launcher: "codex", Status: proto.StatusDone, LastText: "Earlier", UpdatedAt: time.Now().Add(-time.Hour)}
	row.SetStartedAt(row.UpdatedAt)
	h.setSessions("l4", row)
	recordHooksReviewStart(c, ctx, "l4", "codex")
	before := healthState(c, "l4", "codex")

	// A delayed timer rereads the same reply after a metadata-only update.
	for _, at := range []time.Time{{}, before.CheckedAt.Add(-time.Nanosecond), before.CheckedAt, before.CheckedAt.Add(time.Nanosecond)} {
		row.UpdatedAt = at
		h.setSessions("l4", row)
		c.LauncherLimitTurnSettled(ctx, "l4", row.SessionID)
		r := healthState(c, "l4", "codex")
		if r.State != HealthBlocked || r.Kind != ErrKindTerminalReview || !r.TerminalReviewNoticeActive || r.Rev != before.Rev {
			t.Fatalf("unchanged reply at %v (checked %v) changed health to %q, notice active = %v", at, before.CheckedAt, r.State, r.TerminalReviewNoticeActive)
		}
	}
}

func TestTerminalReviewSettledFreshSession(t *testing.T) {
	c, h := launcherHealthHub(t)
	ctx := t.Context()
	recordHooksReviewStart(c, ctx, "l4", "codex")
	row := proto.Session{SessionID: "fresh", Launcher: "codex", Status: proto.StatusDone, LastText: "Ready", UpdatedAt: time.Now()}
	row.SetStartedAt(row.UpdatedAt)
	h.setSessions("l4", row)
	c.LauncherLimitTurnSettled(ctx, "l4", row.SessionID)
	if r := healthState(c, "l4", "codex"); r.State != HealthOK || r.TerminalReviewNoticeActive {
		t.Fatalf("fresh session did not recover at settlement: %+v", r)
	}
}

func TestTerminalReviewRejectsUnprovenSessions(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	ctx := t.Context()
	recordHooksReviewStart(c, ctx, "box", "codex")
	before := healthState(c, "box", "codex")
	at := before.CheckedAt
	for name, change := range map[string]func(*proto.Session){
		"older":                 func(s *proto.Session) { s.SetStartedAt(at.Add(-time.Second)); s.UpdatedAt = s.StartedAt() },
		"equal":                 func(s *proto.Session) { s.SetStartedAt(at); s.UpdatedAt = at },
		"old with new metadata": func(s *proto.Session) { s.SetStartedAt(at.Add(-time.Minute)) },
		"equal start":           func(s *proto.Session) { s.SetStartedAt(at) },
		"unknown start":         func(s *proto.Session) { s.SetStartedAt(time.Time{}) },
		"missing update":        func(s *proto.Session) { s.UpdatedAt = time.Time{} },
		"future":                func(s *proto.Session) { s.UpdatedAt = at.Add(time.Hour) },
		"inverted":              func(s *proto.Session) { s.SetStartedAt(s.UpdatedAt.Add(time.Second)) },
		"other machine":         func(s *proto.Session) { s.MachineID = "other" },
		"other launcher":        func(s *proto.Session) { s.Launcher = "claude" },
		"unknown session":       func(s *proto.Session) { s.SessionID = "" },
		"archived":              func(s *proto.Session) { s.Archived = true },
		"deleted":               func(s *proto.Session) { s.SetDeleted(true) },
		"starting":              func(s *proto.Session) { s.Starting = true },
		"pending review":        func(s *proto.Session) { s.Status = proto.StatusBlocked },
		"waiting":               func(s *proto.Session) { s.State = proto.StateNeedsYou },
		"interrupted":           func(s *proto.Session) { s.Status = proto.StatusInterrupted },
		"offline":               func(s *proto.Session) { s.Status = proto.StatusOffline },
		"no reply":              func(s *proto.Session) { s.LastText = " " },
		"failed":                func(s *proto.Session) { s.FailureReason = "exited with error" },
		"stalled":               func(s *proto.Session) { s.Status = proto.StatusWorking; s.ForegroundStalledSince = 1 },
		"background stalled":    func(s *proto.Session) { s.BackgroundStalledSince = 1 },
		"start failed":          func(s *proto.Session) { s.StartErrorCode = proto.CodeAgentStartStalled },
		"turn failed":           func(s *proto.Session) { s.TurnError = "failed" },
		"silent stop":           func(s *proto.Session) { s.TurnErrorKind = proto.TurnErrorStopped },
		"coded error":           func(s *proto.Session) { s.TurnErrorCode = proto.TurnErrorAuthFailed },
	} {
		t.Run(name, func(t *testing.T) {
			row := proto.Session{SessionID: "s", Launcher: "codex", Status: proto.StatusDone, LastText: "Ready", UpdatedAt: time.Now()}
			row.SetStartedAt(row.UpdatedAt)
			change(&row)
			c.FollowStarts(ctx, assistantwire.DeviceSessions{MachineID: "box", Sessions: []proto.Session{row}})
			if got := healthState(c, "box", "codex"); got.Rev != before.Rev || !got.TerminalReviewNoticeActive {
				t.Fatalf("unexpected change: %+v", got)
			}
		})
	}
}

func TestTerminalReviewLeavesOtherBlocksAlone(t *testing.T) {
	for _, kind := range []string{ErrKindNotInTerminal, ErrKindAuth, ErrKindUsageLimit, ErrKindOther} {
		t.Run(kind, func(t *testing.T) {
			c, _ := newRoleLaunchComponent(t)
			ctx := t.Context()
			before := c.RecordHealth(ctx, "box", "codex", HealthResult{Source: HealthSourceStart, Kind: kind, Err: "failure"})
			row := proto.Session{SessionID: "s", Launcher: "codex", Status: proto.StatusWorking, UpdatedAt: time.Now()}
			row.SetStartedAt(row.UpdatedAt)
			c.FollowStarts(ctx, assistantwire.DeviceSessions{MachineID: "box", Sessions: []proto.Session{row}})
			if got := healthState(c, "box", "codex"); got.Rev != before.Rev || got.Kind != before.Kind {
				t.Fatalf("other failure changed: %+v", got)
			}
			req := LaunchResolveReq{
				EntryPoint: "agent_start", DraftFn: launchadapt.DraftFromAgentStart,
				Draft:  assistantwire.LaunchDraftInput{Machine: "box", Workdir: "/code/app", Launcher: "codex"},
				Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
			}
			if _, _, err := c.ResolveLaunch(ctx, req); err == nil {
				t.Fatalf("agent_start bypassed %s", kind)
			}
		})
	}
}

func TestTerminalReviewRejectsDelayedWatchedStart(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	ctx := t.Context()
	row := proto.Session{SessionID: "pending", Launcher: "codex", Starting: true, UpdatedAt: time.Now()}
	row.SetStartedAt(row.UpdatedAt)
	list := assistantwire.DeviceSessions{MachineID: "box", Sessions: []proto.Session{row}}
	c.FollowStarts(ctx, list)
	recordHooksReviewStart(c, ctx, "box", "codex")
	list.Sessions[0].Starting = false
	list.Sessions[0].Status = proto.StatusWorking
	c.FollowStarts(ctx, list)
	if r := healthState(c, "box", "codex"); r.State != HealthBlocked || !r.TerminalReviewNoticeActive {
		t.Fatalf("delayed watch cleared a newer block: %+v", r)
	}
}

func TestTerminalReviewExplicitHTTPChannel(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	ctx := t.Context()
	recordHooksReviewStart(c, ctx, "box", "codex")
	wire, _, _, err := c.ResolveHTTPStart(ctx, assistantwire.AgentStartParams{
		MachineID: "box", Params: map[string]any{"cwd": "/code/app", "channel": "native:codex", "runtime": "codex"},
	}, "en")
	if err != nil || wire.Channel != "native:codex" {
		t.Fatalf("HTTP retry resolved %q, err = %v", wire.Channel, err)
	}
}

func TestTerminalReviewBackgroundDispatchAfterRecovery(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	ctx := t.Context()
	recordHooksReviewStart(c, ctx, "box", "codex")
	req := preferPolicyTaskReq("codex")
	req.Draft.Workdir = "/code/app"
	if _, _, err := c.ResolveTaskPlacement(ctx, req); err == nil {
		t.Fatal("background dispatch reached an unresolved review")
	}
	row := proto.Session{SessionID: "healthy", Launcher: "codex", Status: proto.StatusWorking, UpdatedAt: time.Now()}
	row.SetStartedAt(row.UpdatedAt)
	c.FollowStarts(ctx, assistantwire.DeviceSessions{MachineID: "other", Sessions: []proto.Session{row}})
	if r := healthState(c, "box", "codex"); r.State != HealthBlocked {
		t.Fatal("another computer cleared the block")
	}
	c.FollowStarts(ctx, assistantwire.DeviceSessions{MachineID: "box", Sessions: []proto.Session{row}})
	if wire, _, err := c.ResolveTaskPlacement(ctx, req); err != nil || wire.Channel != "native:codex" {
		t.Fatalf("background dispatch after recovery resolved %q, err = %v", wire.Channel, err)
	}
}

func TestTerminalReviewTurnBetweenPolls(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	ctx := t.Context()
	row := proto.Session{SessionID: "existing", Launcher: "codex", Status: proto.StatusIdle, LastText: "Earlier", UpdatedAt: time.Now().Add(-time.Hour)}
	row.SetStartedAt(row.UpdatedAt)
	previous := SessionTurnOutcomeOf(&row)
	recordHooksReviewStart(c, ctx, "box", "codex")
	row.UpdatedAt = time.Now()
	c.ObserveFleetSessionTurn(ctx, "box", row, previous, assistantwire.TriageConfig{}, time.Now())
	if r := healthState(c, "box", "codex"); r.State != HealthBlocked {
		t.Fatal("metadata refresh counted as a new turn")
	}
	previous = SessionTurnOutcomeOf(&row)
	row.UpdatedAt = time.Now()
	row.LastText = "New reply"
	c.ObserveFleetSessionTurn(ctx, "box", row, previous, assistantwire.TriageConfig{}, time.Now())
	if r := healthState(c, "box", "codex"); r.State != HealthOK || r.TerminalReviewNoticeActive {
		t.Fatalf("missed a clean reply between polls: %+v", r)
	}
}

func TestTerminalReviewWorkingTurnRecovers(t *testing.T) {
	for _, status := range []string{proto.StatusDone, proto.StatusIdle} {
		t.Run(status, func(t *testing.T) {
			c, _ := newRoleLaunchComponent(t)
			ctx := t.Context()
			row := proto.Session{SessionID: "existing", Launcher: "codex", Status: proto.StatusIdle, LastText: "Earlier"}
			recordHooksReviewStart(c, ctx, "box", "codex")
			blocked := healthState(c, "box", "codex")
			ageTerminalReviewCheck(c, "box", "codex")
			blocked = healthState(c, "box", "codex")
			row.UpdatedAt = blocked.CheckedAt.Add(-time.Hour)
			row.SetStartedAt(row.UpdatedAt)
			previous := SessionTurnOutcomeOf(&row)

			now := time.Now()
			working := row
			working.Status = proto.StatusWorking
			working.UpdatedAt = now.Add(-time.Second)
			previous = SessionTurnOutcomeOf(&working)
			if previous.status != proto.StatusWorking {
				t.Fatalf("working observation was discarded: %+v", previous)
			}
			c.ObserveFleetSessionTurn(ctx, "box", working, SessionTurnOutcomeOf(&row), assistantwire.TriageConfig{}, working.UpdatedAt)
			if r := healthState(c, "box", "codex"); r.State != HealthBlocked || r.Rev != blocked.Rev {
				t.Fatalf("working observation changed health: %+v", r)
			}

			clean := working
			clean.Status = status
			clean.LastText = "New reply"
			clean.UpdatedAt = now
			c.ObserveFleetSessionTurn(ctx, "box", clean, previous, assistantwire.TriageConfig{}, clean.UpdatedAt)
			if r := healthState(c, "box", "codex"); r.State != HealthOK || r.TerminalReviewNoticeActive {
				t.Fatalf("clean %s reply after working did not recover: %+v", status, r)
			}
		})
	}
}

func TestTerminalReviewTurnBetweenPollsWithoutStartedAt(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	ctx := t.Context()
	row := proto.Session{SessionID: "existing", Launcher: "codex", Status: proto.StatusDone, LastText: "Earlier", UpdatedAt: time.Now().Add(-time.Hour)}
	previous := SessionTurnOutcomeOf(&row)
	recordHooksReviewStart(c, ctx, "box", "codex")
	ageTerminalReviewCheck(c, "box", "codex")

	row.LastText = "New reply"
	row.UpdatedAt = healthState(c, "box", "codex").CheckedAt.Add(time.Second)
	c.ObserveFleetSessionTurn(ctx, "box", row, previous, assistantwire.TriageConfig{}, row.UpdatedAt)
	if got := healthState(c, "box", "codex"); got.State != HealthOK || got.TerminalReviewNoticeActive {
		t.Fatalf("adjacent reply without started-at did not recover: %+v", got)
	}
}

func TestTerminalReviewUnknownStart(t *testing.T) {
	for _, path := range []string{"FollowStarts", "settlement", "fleet"} {
		for _, tc := range []struct {
			name, status, reply string
			discoverStart       bool
			discoveredReply     string
		}{
			{"changed reply", proto.StatusDone, " Earlier ", false, ""},
			{"first reply", proto.StatusIdle, "", false, ""},
			{"discover start", proto.StatusDone, "Earlier", true, "Earlier"},
			{"discover start while empty", proto.StatusIdle, "", true, ""},
			{"different incarnation", proto.StatusIdle, "Earlier", true, "Already visible"},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				ctx := t.Context()
				c, h := launcherHealthHub(t)
				row := proto.Session{SessionID: "existing", Launcher: "codex", Status: tc.status, LastText: tc.reply, UpdatedAt: time.Now().Add(-time.Hour)}
				h.setSessions("l4", row)
				recordHooksReviewStart(c, ctx, "l4", "codex")

				c = New(h)
				blocked := healthState(c, "l4", "codex")
				baseline := blocked.terminalReviewReplies[row.SessionID]
				wantDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimSpace(tc.reply))))
				if !baseline.StartedAt.IsZero() || baseline.Digest != wantDigest {
					t.Fatalf("reloaded unknown-start baseline = %+v", baseline)
				}
				previous := SessionTurnOutcomeOf(&row)
				observe := func() {
					h.setSessions("l4", row)
					switch path {
					case "FollowStarts":
						c.FollowStarts(ctx, assistantwire.DeviceSessions{MachineID: "l4", Sessions: []proto.Session{row}})
					case "settlement":
						c.LauncherLimitTurnSettled(ctx, "l4", row.SessionID)
					case "fleet":
						c.ObserveFleetSessionTurn(ctx, "l4", row, previous, assistantwire.TriageConfig{}, row.UpdatedAt)
						previous = SessionTurnOutcomeOf(&row)
					}
				}

				if tc.discoverStart {
					row.SetStartedAt(row.UpdatedAt)
					row.LastText = tc.discoveredReply
				}
				row.UpdatedAt = blocked.CheckedAt.Add(time.Nanosecond)
				observe()
				got := healthState(c, "l4", "codex")
				if got.State != HealthBlocked || got.Rev != blocked.Rev || !got.TerminalReviewNoticeActive {
					t.Fatalf("unchanged reply or start discovery changed the block: %+v", got)
				}
				if reply := got.terminalReviewReplies[row.SessionID]; !reply.StartedAt.Equal(row.StartedAt()) || reply.Digest != reviewReplyDigest(row.LastText) {
					t.Fatalf("baseline after observation = %+v", reply)
				}
				row.LastText = "New reply"
				row.UpdatedAt = row.UpdatedAt.Add(time.Nanosecond)
				observe()
				if got := healthState(c, "l4", "codex"); got.State != HealthOK || got.TerminalReviewNoticeActive {
					t.Fatalf("first clean reply did not recover: %+v", got)
				}
			})
		}
	}
}

func TestTerminalReviewWorkingResultWithUnchangedReplyStaysBlocked(t *testing.T) {
	for _, status := range []string{proto.StatusDone, proto.StatusIdle} {
		t.Run(status, func(t *testing.T) {
			c, _ := newRoleLaunchComponent(t)
			ctx := t.Context()
			row := proto.Session{SessionID: "existing", Launcher: "codex", Status: proto.StatusIdle, LastText: "Earlier"}
			recordHooksReviewStart(c, ctx, "box", "codex")
			blocked := healthState(c, "box", "codex")
			row.UpdatedAt = blocked.CheckedAt.Add(-time.Hour)
			row.SetStartedAt(row.UpdatedAt)

			working := row
			working.Status = proto.StatusWorking
			working.UpdatedAt = blocked.CheckedAt.Add(10 * time.Millisecond)
			c.ObserveFleetSessionTurn(ctx, "box", working, SessionTurnOutcomeOf(&row), assistantwire.TriageConfig{}, working.UpdatedAt)
			stopped := working
			stopped.Status = status
			stopped.UpdatedAt = blocked.CheckedAt.Add(20 * time.Millisecond)
			c.ObserveFleetSessionTurn(ctx, "box", stopped, SessionTurnOutcomeOf(&working), assistantwire.TriageConfig{}, stopped.UpdatedAt)
			if got := healthState(c, "box", "codex"); got.State != HealthBlocked || got.Rev != blocked.Rev || !got.TerminalReviewNoticeActive {
				t.Fatalf("unchanged reply after working cleared the review: %+v", got)
			}
		})
	}
}

func TestTerminalReviewFollowStartsOldSessionReply(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		wantOK              bool
	}{
		{name: "different reply", before: "Earlier", after: "New reply", wantOK: true},
		{name: "first reply after empty stop", after: "First reply", wantOK: true},
		{name: "unchanged reply", before: "Earlier", after: "Earlier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h := launcherHealthHub(t)
			ctx := t.Context()
			row := proto.Session{SessionID: "existing", Launcher: "codex", Status: proto.StatusDone, LastText: tc.before, UpdatedAt: time.Now().Add(-time.Hour)}
			row.SetStartedAt(row.UpdatedAt)
			h.setSessions("l4", row)
			recordHooksReviewStart(c, ctx, "l4", "codex")
			ageTerminalReviewCheck(c, "l4", "codex")
			blocked := healthState(c, "l4", "codex")

			row.LastText = tc.after
			row.UpdatedAt = blocked.CheckedAt.Add(10 * time.Millisecond)
			h.setSessions("l4", row)
			c.FollowStarts(ctx, assistantwire.DeviceSessions{MachineID: "l4", Sessions: []proto.Session{row}})
			got := healthState(c, "l4", "codex")
			if tc.wantOK {
				if got.State != HealthOK || got.TerminalReviewNoticeActive {
					t.Fatalf("FollowStarts did not recognize the new reply: %+v", got)
				}
				return
			}
			if got.State != HealthBlocked || got.Rev != blocked.Rev || !got.TerminalReviewNoticeActive {
				t.Fatalf("FollowStarts accepted an unchanged reply: %+v", got)
			}
		})
	}
}

func TestTerminalReviewDelayedSettleRecoversChangedReply(t *testing.T) {
	c, h := launcherHealthHub(t)
	ctx := t.Context()
	row := proto.Session{SessionID: "existing", Launcher: "codex", Status: proto.StatusDone, LastText: "Earlier", UpdatedAt: time.Now().Add(-time.Hour)}
	row.SetStartedAt(row.UpdatedAt)
	h.setSessions("l4", row)
	recordHooksReviewStart(c, ctx, "l4", "codex")
	ageTerminalReviewCheck(c, "l4", "codex")
	blocked := healthState(c, "l4", "codex")

	row.UpdatedAt = blocked.CheckedAt.Add(10 * time.Millisecond)
	h.setSessions("l4", row)
	c.LauncherLimitTurnSettled(ctx, "l4", row.SessionID)
	if got := healthState(c, "l4", "codex"); got.State != HealthBlocked || got.Rev != blocked.Rev {
		t.Fatalf("metadata-only update changed the blocked record: %+v", got)
	}

	row.LastText = "New reply"
	row.UpdatedAt = blocked.CheckedAt.Add(20 * time.Millisecond)
	h.setSessions("l4", row)
	c.LauncherLimitTurnSettled(ctx, "l4", row.SessionID)
	if got := healthState(c, "l4", "codex"); got.State != HealthOK || got.TerminalReviewNoticeActive {
		t.Fatalf("delayed settlement did not recognize a different reply: %+v", got)
	}
}

func TestTerminalReviewDelayedSettleWithoutBaselineRequiresTwoReplies(t *testing.T) {
	c, h := launcherHealthHub(t)
	ctx := t.Context()
	recordHooksReviewStart(c, ctx, "l4", "codex")
	ageTerminalReviewCheck(c, "l4", "codex")
	editHealth(c, "l4", "codex", func(r *LauncherHealth) { r.terminalReviewReplies = nil })

	row := proto.Session{SessionID: "unseen", Launcher: "codex", Status: proto.StatusDone, LastText: "First observed", UpdatedAt: time.Now().Add(-time.Second)}
	row.SetStartedAt(time.Now().Add(-time.Hour))
	firstUpdatedAt := row.UpdatedAt
	h.setSessions("l4", row)
	c.LauncherLimitTurnSettled(ctx, "l4", row.SessionID)
	if got := healthState(c, "l4", "codex"); got.State != HealthBlocked {
		t.Fatalf("first observation without a baseline recovered: %+v", got)
	}

	row.LastText = "Second reply"
	row.UpdatedAt = firstUpdatedAt.Add(time.Millisecond)
	h.setSessions("l4", row)
	c.LauncherLimitTurnSettled(ctx, "l4", row.SessionID)
	if got := healthState(c, "l4", "codex"); got.State != HealthOK || got.TerminalReviewNoticeActive {
		t.Fatalf("second distinct reply did not recover: %+v", got)
	}
}

func TestTerminalReviewReplyBaselineSurvivesReload(t *testing.T) {
	c, h := launcherHealthHub(t)
	ctx := t.Context()
	row := proto.Session{SessionID: "existing", Launcher: "codex", Status: proto.StatusDone, LastText: "Earlier", UpdatedAt: time.Now().Add(-time.Hour)}
	row.SetStartedAt(row.UpdatedAt)
	h.setSessions("l4", row)
	recordHooksReviewStart(c, ctx, "l4", "codex")
	ageTerminalReviewCheck(c, "l4", "codex")

	var stored HealthStore
	if _, err := h.MemStore().Setting(ctx, LaunchersHealthKey, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.TerminalReviewReplies) != 1 {
		t.Fatalf("persisted review baselines = %+v", stored.TerminalReviewReplies)
	}
	for _, bySession := range stored.TerminalReviewReplies {
		for _, reply := range bySession {
			if reply.Digest == "" || reply.Digest == "Earlier" {
				t.Fatalf("reply baseline is not a digest: %+v", reply)
			}
		}
	}

	reloaded := New(h)
	row.LastText = "New reply"
	row.UpdatedAt = time.Now()
	h.setSessions("l4", row)
	reloaded.LauncherLimitTurnSettled(ctx, "l4", row.SessionID)
	if got := healthState(reloaded, "l4", "codex"); got.State != HealthOK || got.TerminalReviewNoticeActive {
		t.Fatalf("persisted reply baseline did not recover after reload: %+v", got)
	}
}

func TestTerminalReviewFirstReplyAfterEmptyStopRecovers(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	ctx := t.Context()
	row := proto.Session{SessionID: "existing", Launcher: "codex", Status: proto.StatusDone, UpdatedAt: time.Now().Add(-time.Hour)}
	row.SetStartedAt(row.UpdatedAt)
	previous := SessionTurnOutcomeOf(&row)
	recordHooksReviewStart(c, ctx, "box", "codex")

	row.LastText = "First reply"
	row.UpdatedAt = time.Now()
	c.ObserveFleetSessionTurn(ctx, "box", row, previous, assistantwire.TriageConfig{}, row.UpdatedAt)
	if r := healthState(c, "box", "codex"); r.State != HealthOK || r.TerminalReviewNoticeActive {
		t.Fatalf("first clean reply after an empty stop did not recover: %+v", r)
	}
}

func TestTerminalReviewRejectsUncleanWorkingResult(t *testing.T) {
	for name, change := range map[string]func(*proto.Session){
		"empty reply":        func(s *proto.Session) { s.LastText = " " },
		"failed":             func(s *proto.Session) { s.FailureReason = "exited with error" },
		"turn failed":        func(s *proto.Session) { s.TurnError = "failed" },
		"stopped":            func(s *proto.Session) { s.TurnErrorKind = proto.TurnErrorStopped },
		"foreground stalled": func(s *proto.Session) { s.ForegroundStalledSince = 1 },
		"background stalled": func(s *proto.Session) { s.BackgroundStalledSince = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := newRoleLaunchComponent(t)
			ctx := t.Context()
			row := proto.Session{SessionID: "existing", Launcher: "codex", Status: proto.StatusIdle, LastText: "Earlier", UpdatedAt: time.Now().Add(-time.Hour)}
			row.SetStartedAt(row.UpdatedAt)
			recordHooksReviewStart(c, ctx, "box", "codex")
			before := healthState(c, "box", "codex")
			now := time.Now()
			working := row
			working.Status = proto.StatusWorking
			working.UpdatedAt = now.Add(-time.Second)
			previous := SessionTurnOutcomeOf(&working)
			stopped := working
			stopped.Status = proto.StatusDone
			stopped.LastText = "New reply"
			stopped.UpdatedAt = now
			change(&stopped)
			c.ObserveFleetSessionTurn(ctx, "box", stopped, previous, assistantwire.TriageConfig{}, stopped.UpdatedAt)
			if got := healthState(c, "box", "codex"); got.State != HealthBlocked || got.Rev != before.Rev || !got.TerminalReviewNoticeActive {
				t.Fatalf("unclean working result changed health: %+v", got)
			}
		})
	}
}

func TestTerminalReviewStaleHealthResult(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	ctx := t.Context()
	recordHooksReviewStart(c, ctx, "box", "codex")
	first := healthState(c, "box", "codex")
	for _, at := range []time.Time{{}, first.CheckedAt.Add(-time.Nanosecond), first.CheckedAt, time.Now().Add(time.Hour)} {
		got := c.RecordHealth(ctx, "box", "codex", HealthResult{Source: HealthSourceSession, Ok: true, At: at, Observed: &first})
		if got.Rev != first.Rev || !got.TerminalReviewNoticeActive {
			t.Fatalf("invalid observation at %v changed the record: %+v", at, got)
		}
	}
	recordHooksReviewStart(c, ctx, "box", "codex")
	got := c.RecordHealth(ctx, "box", "codex", HealthResult{Source: HealthSourceSession, Ok: true, At: time.Now(), Observed: &first})
	if got.State != HealthBlocked || got.Rev == first.Rev || !got.TerminalReviewNoticeActive {
		t.Fatalf("superseded observation changed a newer block: %+v", got)
	}
}
