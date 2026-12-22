package rulebooks

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A leader's managed rulebooks in its context (docs/assistant/rulebooks.md), a section the root's withLeaderMemoryWith adds
// through its forwarder leaderRulebooksSectionWith (the root's leader_rulebooks.go). They go into the
// <persona-context> snapshot, so the node's context diff (node/assistant_context.go) carries them: an unchanged
// rulebook adds nothing to the next message, and a change reaches the leader with its next message without
// restarting its process or breaking its cached prefix.

const (
	// rulebookSnapshotMaxBytes is a rulebook's snapshot size when it sets none (snapshot_max_bytes).
	rulebookSnapshotMaxBytes = 12288
	// rulebookHardPriority is the priority from which a rule is a hard line: always in the snapshot, even past its size.
	rulebookHardPriority = 90
)

// LeaderSection is the snapshot section of the rulebooks leader conversation session on machine reads: each rulebook
// whose audience names it (leader, or leader:<its id or direction project>), whose audience project, when set, is the
// project of the direction it leads while that direction is open, and that asks for the snapshot (inject_snapshot). ""
// when there are none. The rules it keeps go into dedup, the turn's, under the keys the root's memory sections check:
// normalizeMemoryLine is the root's (memory_entity.go), which they key their lines with. ownersPersonal is the root's
// too: whether session on machine is the owner's own conversation, which reads the rulebooks' personal rules; it is
// asked once session leads and at least one rulebook is set up, before any rulebook's audience is matched.
func (c *Component) LeaderSection(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup,
	ownersPersonal func(ctx context.Context, machine, session string) bool, normalizeMemoryLine func(string) string) string {
	if !c.host.IsLeader(ctx, session) {
		return ""
	}
	books := c.LoadRulebooks(ctx)
	if len(books) == 0 {
		return ""
	}
	project := ""
	if p, open := c.host.DirectionProject(ctx, session); open {
		project = p
	}
	personal := ownersPersonal(ctx, machine, session)
	now := time.Now()
	d := prompts.LeaderRulebooks{Language: answerlang.Of(c.host.Hello(ctx).Locale)}
	for _, cfg := range books {
		if !cfg.Audience.InjectSnapshot || !rulebookForLeader(cfg.Audience, session, project) {
			continue
		}
		entries, err := c.Entries(ctx, cfg.Slug, personal)
		if err != nil {
			c.host.Logf("rulebooks: %s left out of a leader's context: %v", cfg.Slug, err)
			continue
		}
		md, omitted, count, kept := fitRulebookSnapshotEntries(cfg, entries, now)
		if count == 0 {
			continue // no active rule: nothing to follow
		}
		for _, e := range kept {
			dedup.Add(string(e.ID), normalizeMemoryLine(e.Text))
			if e.Rule != nil && e.Rule.CompactText != "" {
				dedup.Add("", normalizeMemoryLine(e.Rule.CompactText))
			}
		}
		d.Books = append(d.Books, prompts.LeaderRulebook{Slug: cfg.Slug, Markdown: md, Omitted: omitted})
	}
	return prompts.RenderLeaderRulebooks(d)
}

// rulebookForLeader says whether audience a includes the leader conversation session of a direction in project.
func rulebookForLeader(a assistantwire.RulebookAudience, session, project string) bool {
	if a.Project != "" && a.Project != project {
		return false
	}
	for _, role := range a.Roles {
		if role == "leader" {
			return true
		}
		if want, ok := strings.CutPrefix(role, "leader:"); ok && want != "" && (want == session || want == project) {
			return true
		}
	}
	return false
}

// fitRulebookSnapshot is cfg's active rules rendered within its snapshot size (snapshot_max_bytes, else
// rulebookSnapshotMaxBytes), with how many active rules were left out and how many there are. Past the size every hard
// line (priority rulebookHardPriority and up) stays, even when they alone go past it; the other rules join by priority,
// highest first, while they fit. Nothing is left out silently: the count goes with the section.
func fitRulebookSnapshot(cfg assistantwire.RulebookConfig, entries []proto.AssistantEntry, now time.Time) (string, int, int) {
	md, omitted, count, _ := fitRulebookSnapshotEntries(cfg, entries, now)
	return md, omitted, count
}

func fitRulebookSnapshotEntries(cfg assistantwire.RulebookConfig, entries []proto.AssistantEntry, now time.Time) (string, int, int, []proto.AssistantEntry) {
	full := Render(cfg, entries, now)
	limit := cmp.Or(cfg.SnapshotMaxBytes, rulebookSnapshotMaxBytes)
	var active, keep, rest []proto.AssistantEntry
	for _, e := range entries {
		if e.Rule == nil || e.Rule.Rulebook != cfg.Slug || !Active(e, now) {
			continue
		}
		active = append(active, e)
		if e.Rule.Priority >= rulebookHardPriority {
			keep = append(keep, e)
		} else {
			rest = append(rest, e)
		}
	}
	if full.ActiveBytes <= limit {
		return full.ActiveMarkdown, 0, full.ActiveCount, active
	}
	slices.SortStableFunc(rest, func(a, b proto.AssistantEntry) int {
		return cmp.Or(cmp.Compare(b.Rule.Priority, a.Rule.Priority), cmp.Compare(a.Rule.Key, b.Rule.Key), cmp.Compare(a.ID, b.ID))
	})
	for _, e := range rest {
		try := append(slices.Clip(keep), e)
		if Render(cfg, try, now).ActiveBytes <= limit {
			keep = try
		}
	}
	fit := Render(cfg, keep, now)
	return fit.ActiveMarkdown, full.ActiveCount - fit.ActiveCount, full.ActiveCount, keep
}
