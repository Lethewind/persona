package models

import (
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// terminalReviewGateOracle is an independent model of the blocked-to-OK gate.
// It keeps the visible reply for the current session incarnation without
// calling the production digest or gate.
type terminalReviewGateOracle struct {
	checkedAt time.Time
	start     time.Time
	reply     string
}

func (o *terminalReviewGateOracle) observe(row proto.Session, delivery string) bool {
	start := row.StartedAt()
	reply := strings.TrimSpace(row.LastText)

	// Delayed settlement only reaches the gate for a non-empty stopped reply.
	if delivery == "settle" && reply == "" {
		return false
	}

	if start.After(o.checkedAt) {
		// The fresh-session fast path needs a non-empty stopped reply. A
		// blank row is skipped by the outer session guard.
		if reply == "" {
			return false
		}
		o.start, o.reply = start, reply
		return reply != ""
	}

	if !o.start.Equal(start) {
		// A changed/discovered start proves a new incarnation, not a new
		// reply. FollowStarts can relearn it from a blank row; settlement
		// skips blank rows before the gate.
		if reply == "" && delivery == "settle" {
			return false
		}
		o.start, o.reply = start, reply
		return false
	}

	if reply == "" {
		return false
	}
	changed := reply != o.reply
	if changed {
		o.reply = reply
	}
	return changed
}

func TestTerminalReviewReplyGateRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		c, h := launcherHealthHub(t)

		initialZeroStart := rapid.Bool().Draw(rt, "initial_zero_start")
		initialReply := rapid.SampledFrom([]string{"Earlier reply", "   ", ""}).Draw(rt, "initial_reply")
		status := rapid.SampledFrom([]string{proto.StatusDone, proto.StatusIdle}).Draw(rt, "status")

		row := proto.Session{
			SessionID: "review-session", Launcher: "codex", Status: status,
			LastText: initialReply, UpdatedAt: time.Now().Add(-time.Hour),
		}
		if !initialZeroStart {
			row.SetStartedAt(row.UpdatedAt)
		}
		h.setSessions("l4", row)

		recordHooksReviewStart(c, ctx, "l4", "codex")
		ageTerminalReviewCheck(c, "l4", "codex")
		c.health.Mu.Lock()
		c.healthSaveLocked(ctx)
		c.health.Mu.Unlock()
		blocked := healthState(c, "l4", "codex")
		if blocked.State != HealthBlocked || !blocked.TerminalReviewNoticeActive {
			rt.Fatalf("review did not initially block: %+v", blocked)
		}

		oracle := terminalReviewGateOracle{
			checkedAt: blocked.CheckedAt,
			start:     row.StartedAt(),
			reply:     strings.TrimSpace(initialReply),
		}
		clock := blocked.CheckedAt.Add(2 * time.Second)

		run := func(delivery string) LauncherHealth {
			h.setSessions("l4", row)
			if delivery == "settle" {
				c.LauncherLimitTurnSettled(ctx, "l4", row.SessionID)
			} else {
				c.FollowStarts(ctx, assistantwire.DeviceSessions{
					MachineID: "l4",
					Sessions:  []proto.Session{row},
				})
			}
			return healthState(c, "l4", "codex")
		}

		assertBlocked := func(got LauncherHealth, step int) {
			if got.State != HealthBlocked || got.Kind != ErrKindTerminalReview ||
				!got.TerminalReviewNoticeActive {
				rt.Fatalf("step %d: expected blocked, got %+v; oracle=%+v rowStart=%v rowUpdated=%v rowText=%q",
					step, got, oracle, row.StartedAt(), row.UpdatedAt, row.LastText)
			}
		}

		// The first observation must be randomized. In particular, a
		// zero-start session can reach the gate through delayed settlement
		// before any FollowStarts snapshot learns a baseline.
		firstDelivery := rapid.SampledFrom([]string{"follow", "settle"}).Draw(rt, "first_delivery")
		firstReplyKind := rapid.SampledFrom([]string{"same", "changed", "blank"}).Draw(rt, "first_reply_kind")
		reloadBeforeFirst := rapid.Bool().Draw(rt, "reload_before_first")
		if reloadBeforeFirst {
			c = New(h)
		}
		switch firstReplyKind {
		case "same":
			if strings.TrimSpace(row.LastText) != "" {
				row.LastText = "  " + strings.TrimSpace(row.LastText) + "\n"
			} else {
				row.LastText = rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "first_blank_reply")
			}
		case "blank":
			row.LastText = rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "first_blank_reply")
		case "changed":
			next := rapid.SampledFrom([]string{
				"Completed the requested terminal review.",
				"Different assistant output",
				"  Trimmed new reply  ",
			}).Draw(rt, "first_changed_reply")
			if strings.TrimSpace(next) == strings.TrimSpace(row.LastText) {
				next += " (follow-up)"
			}
			row.LastText = next
		}
		row.UpdatedAt = clock
		clock = clock.Add(2 * time.Second)
		wantFirstOK := oracle.observe(row, firstDelivery)
		gotFirst := run(firstDelivery)
		if wantFirstOK {
			if gotFirst.State != HealthOK || gotFirst.TerminalReviewNoticeActive {
				rt.Fatalf("first %s/%s should recover: %+v", firstDelivery, firstReplyKind, gotFirst)
			}
			return
		}
		assertBlocked(gotFirst, 0)

		if initialZeroStart || rapid.Bool().Draw(rt, "discover_start") {
			delivery := rapid.SampledFrom([]string{"follow", "settle"}).Draw(rt, "discovery_delivery")
			if delivery == "settle" {
				// Delayed settlement skips a blank row before the gate, so it
				// cannot discover or relearn a changed start time.
				delivery = "follow"
			}
			row.SetStartedAt(blocked.CheckedAt.Add(-time.Minute))
			row.UpdatedAt = clock
			clock = clock.Add(2 * time.Second)
			wantOK := oracle.observe(row, delivery)
			got := run(delivery)
			if wantOK {
				if got.State != HealthOK {
					rt.Fatalf("discovery should recover: %+v", got)
				}
				return
			}
			assertBlocked(got, 1)
		}

		reloaded := false
		steps := rapid.IntRange(1, 8).Draw(rt, "steps")
		for step := 2; step < steps+2; step++ {
			delivery := rapid.SampledFrom([]string{"follow", "settle"}).Draw(rt, "delivery")
			replyKind := rapid.SampledFrom([]string{"same", "changed", "blank"}).Draw(rt, "reply_kind")
			startKind := rapid.SampledFrom([]string{"keep", "old", "after_check"}).Draw(rt, "start_kind")
			reload := rapid.Bool().Draw(rt, "reload")

			switch replyKind {
			case "same":
				if strings.TrimSpace(row.LastText) != "" {
					row.LastText = "  " + strings.TrimSpace(row.LastText) + "\n"
				} else {
					row.LastText = rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "blank_reply")
				}
			case "blank":
				row.LastText = rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "blank_reply")
			case "changed":
				next := rapid.SampledFrom([]string{
					"Completed the requested terminal review.",
					"Different assistant output",
					"  Trimmed new reply  ",
				}).Draw(rt, "changed_reply")
				if strings.TrimSpace(next) == strings.TrimSpace(row.LastText) {
					next += " (follow-up)"
				}
				row.LastText = next
			}

			switch startKind {
			case "old":
				if delivery == "follow" {
					row.SetStartedAt(blocked.CheckedAt.Add(-2 * time.Minute))
				}
			case "after_check":
				if delivery == "follow" {
					row.SetStartedAt(clock.Add(-time.Second))
				}
			}
			row.UpdatedAt = clock
			clock = clock.Add(2 * time.Second)

			if reload && !reloaded {
				c = New(h)
				reloaded = true
				got := healthState(c, "l4", "codex")
				if got.State != HealthBlocked || got.Kind != ErrKindTerminalReview ||
					!got.TerminalReviewNoticeActive {
					rt.Fatalf("reload changed durable block state: %+v", got)
				}
			}

			wantOK := oracle.observe(row, delivery)
			got := run(delivery)
			if wantOK {
				if got.State != HealthOK || got.TerminalReviewNoticeActive {
					rt.Fatalf("step %d: oracle wants OK after %s/%s, got %+v", step, replyKind, delivery, got)
				}
				return
			}
			assertBlocked(got, step)
		}

		// The last attempted reply must be distinct enough to prove the gate.
		for attempt := 0; attempt < 3; attempt++ {
			row.LastText = "Final clean review reply " + strings.Repeat("x", attempt+1)
			row.UpdatedAt = clock
			clock = clock.Add(2 * time.Second)
			delivery := rapid.SampledFrom([]string{"follow", "settle"}).Draw(rt, "final_delivery")
			wantOK := oracle.observe(row, delivery)
			got := run(delivery)
			if wantOK {
				if got.State != HealthOK || got.TerminalReviewNoticeActive {
					rt.Fatalf("final attempt %d: oracle wants OK, got %+v", attempt, got)
				}
				return
			}
			assertBlocked(got, 100+attempt)
		}
		rt.Fatalf("gate never accepted a distinct clean reply: %+v", healthState(c, "l4", "codex"))
	})
}
