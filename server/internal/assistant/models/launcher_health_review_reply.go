package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// captureTerminalReviewReplies runs before a new block's CheckedAt is stamped. Only stopped rows can establish
// the reply already visible at the block, even when the node has yet to report a start time.
func (c *Component) captureTerminalReviewReplies(ctx context.Context, machine, launcher string) map[string]terminalReviewReply {
	var rows []proto.Session
	if c.host.DeviceLayer() != nil {
		rows, _ = c.host.NodeSessionsWhere(machine, func(row *proto.Session) bool {
			return row.Launcher == launcher && (row.Status == proto.StatusDone || row.Status == proto.StatusIdle)
		})
	} else {
		rows, _ = c.host.Sessions(ctx, machine)
	}
	out := make(map[string]terminalReviewReply)
	for i := range rows {
		row := &rows[i]
		if row.Launcher != launcher || row.SessionID == "" ||
			row.Status != proto.StatusDone && row.Status != proto.StatusIdle {
			continue
		}
		out[row.SessionID] = terminalReviewReplyOf(row)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// terminalReviewReply identifies the stopped reply used as the comparison baseline for one session.
// The digest is of trimmed visible text; the reply itself is never persisted in health records.
type terminalReviewReply struct {
	StartedAt time.Time `json:"started_at,omitzero"`
	Digest    string    `json:"digest"`
}

func reviewReplyDigest(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(text)))
	return hex.EncodeToString(sum[:])
}

func terminalReviewReplyOf(row *proto.Session) terminalReviewReply {
	return terminalReviewReply{
		StartedAt: row.StartedAt(),
		Digest:    reviewReplyDigest(row.LastText),
	}
}

func terminalReviewReplyFromOutcome(previous SessionTurnOutcome, startedAt time.Time) terminalReviewReply {
	return terminalReviewReply{
		StartedAt: startedAt,
		Digest:    reviewReplyDigest(previous.lastText),
	}
}

func sanitizeTerminalReviewReplies(in map[string]terminalReviewReply) (map[string]terminalReviewReply, bool) {
	if len(in) == 0 {
		return nil, false
	}
	out := make(map[string]terminalReviewReply, len(in))
	changed := false
	for sid, reply := range in {
		cleanSID := stripNUL(sid)
		reply.Digest = stripNUL(reply.Digest)
		if cleanSID != sid || reply.Digest != in[sid].Digest {
			changed = true
		}
		out[cleanSID] = reply
	}
	return out, changed
}

// terminalReviewReplyChanged decides whether row proves a new stopped reply for an old session.
// The caller holds the health lock and has already applied all row health/time guards. A missing baseline is
// established but never treated as a change: without it, an old reply relabelled with a new timestamp is unproven.
func terminalReviewReplyChanged(rec *LauncherHealth, result HealthResult, checked time.Time) (bool, bool) {
	row := result.reviewSession
	if row == nil || row.StartedAt().After(checked) {
		return true, false
	}
	if rec.terminalReviewReplies == nil {
		rec.terminalReviewReplies = make(map[string]terminalReviewReply)
	}
	sid := row.SessionID
	if row.Status == proto.StatusWorking {
		if _, known := rec.terminalReviewReplies[sid]; !known && result.reviewPrevious.reviewClean &&
			result.reviewPrevious.launcher == row.Launcher && !result.reviewPrevious.updatedAt.IsZero() &&
			row.UpdatedAt.After(result.reviewPrevious.updatedAt) &&
			(result.reviewPrevious.status == proto.StatusDone || result.reviewPrevious.status == proto.StatusIdle) &&
			result.reviewPrevious.startedAt.Equal(row.StartedAt()) {
			previous := result.reviewPrevious
			rec.terminalReviewReplies[sid] = terminalReviewReplyFromOutcome(previous, row.StartedAt())
			return false, true
		}
		return false, false
	}
	baseline, known := rec.terminalReviewReplies[sid]
	learnedPrevious := false
	if !known && result.reviewPrevious.reviewClean &&
		result.reviewPrevious.launcher == row.Launcher && !result.reviewPrevious.updatedAt.IsZero() &&
		row.UpdatedAt.After(result.reviewPrevious.updatedAt) &&
		(result.reviewPrevious.status == proto.StatusDone || result.reviewPrevious.status == proto.StatusIdle) &&
		result.reviewPrevious.startedAt.Equal(row.StartedAt()) {
		previous := result.reviewPrevious
		baseline = terminalReviewReplyFromOutcome(previous, row.StartedAt())
		known = true
		learnedPrevious = true
	}
	current := terminalReviewReplyOf(row)
	if !known || !baseline.StartedAt.Equal(current.StartedAt) {
		rec.terminalReviewReplies[sid] = current
		return false, true
	}
	if baseline.Digest != current.Digest && strings.TrimSpace(row.LastText) != "" {
		return true, false
	}
	if learnedPrevious {
		rec.terminalReviewReplies[sid] = baseline
		return false, true
	}
	return false, false
}
