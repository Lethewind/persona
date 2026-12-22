package transcript

import (
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

// TimelineEntries projects one bounded history page into the same display metadata the feed and marker sources
// produce. It never reads more history than the caller already loaded and never invents a range: a round without
// valid anchors stays raw and is marked unknown when it can still be identified. Ordinary owner rounds are protected,
// while recognized background categories retain their class even when a hard boundary locks them outside.
func TimelineEntries(items []proto.Item, opts BackgroundFoldOptions) []timelinewire.TimelineEntryMeta {
	if len(items) == 0 {
		return nil
	}
	pending := opts.pendingSet()
	plans := opts.planSet()
	rounds := partitionBackgroundRounds(items)
	out := make([]timelinewire.TimelineEntryMeta, 0, len(rounds))
	for _, r := range rounds {
		roundItems := items[r.start:r.end]
		facts := roundBoundaryFacts(roundItems, pending, plans)
		class := timelineClassForRound(r, roundItems, &facts)
		if opts.tailLive && r.tail {
			facts.Pending = true
		}
		anchorsOK := backgroundRoundAnchorsValid(roundItems)
		if !anchorsOK {
			facts.Incomplete = true
		}
		if markers := timelineStandaloneMarkers(roundItems); len(markers) > 0 {
			// A compaction/recap line owns a distinct timeline position, but it is not evidence that the rest of its
			// round settled. Carry the whole round's hard-lock facts and leave the original round raw; no range
			// summary is published until the source can prove a safe split.
			out = append(out, timelineMarkerMetas(markers, facts)...)
			continue
		}
		if !hasValidRoundOpening(roundItems) || opts.pageTailTruncated && r.tail {
			// A page can start in the middle of a round or cut its final round off at the tail. Neither fragment can
			// prove the round's stable identity and full range; leave its raw items without round-level metadata.
			continue
		}
		first, last := roundItems[0], roundItems[len(roundItems)-1]
		id := timelineRoundID(first)
		if id == "" {
			// There is no stable id to publish. Leaving the items raw is the fail-visible fallback.
			continue
		}
		anchor := timelineTranscriptAnchor(first, last)
		out = append(out, timelinewire.Meta(id, class, anchor, facts))
	}
	return out
}

// FoldBackgroundSelected is the negotiated history path: only rounds whose resolved class is in selected and whose
// own safety evidence is movable are compressed. Unselected rounds return unchanged. Standalone compaction/recap
// markers block whole-round compression until a safe range split exists. A nil selected set is not the legacy path;
// callers use FoldBackground for that.
func FoldBackgroundSelected(items []proto.Item, opts BackgroundFoldOptions, selected map[timelinewire.TimelineEntryClass]bool) []proto.Item {
	if len(items) == 0 || len(selected) == 0 {
		return items
	}
	pending := opts.pendingSet()
	plans := opts.planSet()
	rounds := partitionBackgroundRounds(items)
	out := make([]proto.Item, 0, len(items))
	for _, r := range rounds {
		roundItems := items[r.start:r.end]
		facts := roundBoundaryFacts(roundItems, pending, plans)
		class := timelineClassForRound(r, roundItems, &facts)
		if opts.tailLive && r.tail {
			facts.Pending = true
		}
		_, reason := timelinewire.Decide(class, facts)
		stableRange := hasValidRoundOpening(roundItems) && !(opts.pageTailTruncated && r.tail)
		eligible := stableRange && reason == "" && r.foldable && r.kind != "" && backgroundRoundAnchorsValid(roundItems) &&
			len(timelineStandaloneMarkers(roundItems)) == 0
		if !eligible || !selected[class] {
			out = append(out, roundItems...)
			continue
		}
		out = append(out, backgroundFoldItem(roundItems, []backgroundRound{r}))
	}
	return out
}

// hasValidRoundOpening reports whether the round starts at a provable boundary. A wake-only group has no text
// opening, but the wake marker is its independent background provenance (including settled approval rounds).
func hasValidRoundOpening(roundItems []proto.Item) bool {
	return backgroundOpeningInput(roundItems) != nil || roundOpensWithWake(roundItems)
}

// timelineRoundClass maps the established fold category to the shared class vocabulary. When classification could
// not prove an automated source, owner content is protected and everything else is unknown.
func timelineClassForRound(r backgroundRound, group []proto.Item, facts *timelinewire.SafetyFacts) timelinewire.TimelineEntryClass {
	class := timelineClassForFoldCategory(r.kind)
	if class == "" {
		var sourceFacts timelinewire.SafetyFacts
		class, sourceFacts = timelineSourceClassAndFacts(group)
		facts.Merge(sourceFacts)
	}
	if class != "" {
		if !r.foldable && !facts.Blocked() {
			// classifyBackgroundRound rejected this source without a more specific boundary. Do not infer that an
			// unrecognized or future provenance is safe merely because its class id is known.
			facts.Unknown = true
		}
		return class
	}
	if facts.OwnerContent {
		return timelinewire.TimelineEntryClassProtected
	}
	facts.Unknown = true
	return timelinewire.TimelineEntryClassUnknown
}

func timelineClassForFoldCategory(category proto.FoldBackgroundCategory) timelinewire.TimelineEntryClass {
	switch category {
	case proto.FoldCategorySupervision:
		return timelinewire.TimelineEntryClassSupervision
	case proto.FoldCategoryConversation:
		return timelinewire.TimelineEntryClassConversationRelay
	case proto.FoldCategoryPatrol:
		return timelinewire.TimelineEntryClassPatrolFollowup
	case proto.FoldCategoryScheduledTask:
		return timelinewire.TimelineEntryClassScheduledTask
	case proto.FoldCategoryExtension:
		return timelinewire.TimelineEntryClassExtensionInfo
	case proto.FoldCategoryNotice:
		return timelinewire.TimelineEntryClassTaskDoneNotice
	case proto.FoldCategorySettledApproval:
		return timelinewire.TimelineEntryClassSettledApproval
	default:
		return ""
	}
}

// timelineSourceClassAndFacts is class provenance only; whether the round may fold comes from classifyBackgroundRound
// and roundBoundaryFacts. It also supplies an accurate reason for a source-level refusal such as an unfinished task
// notice or a level=user supervision injection.
func timelineSourceClassAndFacts(group []proto.Item) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	var facts timelinewire.SafetyFacts
	opening := backgroundOpeningInput(group)
	if opening == nil {
		facts.Unknown = true
		return timelinewire.TimelineEntryClassUnknown, facts
	}
	class := timelineClassForOpening(opening)
	if openingIsOwnerProtected(opening) {
		facts.OwnerContent = true
		return classOrProtected(class), facts
	}
	in := opening.Injected
	if in == nil {
		in = prompts.ParseInjected(opening.Text)
	}
	if in != nil && in.Level == "user" {
		facts.OwnerContent = true
		return classOrProtected(class), facts
	}
	if src := prompts.ItemSource(*opening); src != nil {
		if src.OwnerQuoted || src.OwnerSubscribed {
			facts.OwnerContent = true
			return classOrProtected(class), facts
		}
		switch src.Kind {
		case proto.SourceFollowup:
			if prompts.ContinuesOwnWork(in) {
				facts.OwnerContent = true
				return class, facts
			}
			if in == nil && strings.TrimSpace(src.Title) == "" {
				facts.Unknown = true
				return class, facts
			}
		case proto.SourceNotice:
			setLockReason(&facts, taskNoticeStateReason(opening, in))
			if facts.Blocked() {
				return class, facts
			}
		}
	}
	if in != nil {
		switch in.Kind {
		case proto.InjectedTaskNotice:
			setLockReason(&facts, taskNoticeStateReason(opening, in))
			if facts.Blocked() {
				return class, facts
			}
		case proto.InjectedFollowup:
			if prompts.ContinuesOwnWork(in) {
				facts.OwnerContent = true
				return class, facts
			}
		}
	}
	if isQueuedOwnerInput(*opening) {
		facts.OwnerContent = true
		return timelinewire.TimelineEntryClassProtected, facts
	}
	if class == "" {
		facts.Unknown = true
	}
	return classOrUnknown(class), facts
}

func timelineClassForOpening(opening *proto.Item) timelinewire.TimelineEntryClass {
	if src := prompts.ItemSource(*opening); src != nil {
		switch src.Kind {
		case proto.SourceSupervision:
			return timelinewire.TimelineEntryClassSupervision
		case proto.SourceConversation:
			return timelinewire.TimelineEntryClassConversationRelay
		case proto.SourcePatrol, proto.SourceFollowup:
			return timelinewire.TimelineEntryClassPatrolFollowup
		case proto.SourceScheduledTask:
			return timelinewire.TimelineEntryClassScheduledTask
		case proto.SourceNotice:
			return timelinewire.TimelineEntryClassTaskDoneNotice
		case proto.SourceExtension:
			return timelinewire.TimelineEntryClassExtensionInfo
		}
	}
	in := opening.Injected
	if in == nil {
		in = prompts.ParseInjected(opening.Text)
	}
	if in == nil {
		return ""
	}
	switch in.Kind {
	case proto.InjectedSystem:
		if in.State == "supervise" {
			return timelinewire.TimelineEntryClassSupervision
		}
	case proto.InjectedFollowup:
		return timelinewire.TimelineEntryClassPatrolFollowup
	case proto.InjectedTaskNotice:
		return timelinewire.TimelineEntryClassTaskDoneNotice
	case proto.InjectedExtensionEvent:
		return timelinewire.TimelineEntryClassExtensionInfo
	}
	return ""
}

func classOrProtected(class timelinewire.TimelineEntryClass) timelinewire.TimelineEntryClass {
	if class == "" {
		return timelinewire.TimelineEntryClassProtected
	}
	return class
}

func classOrUnknown(class timelinewire.TimelineEntryClass) timelinewire.TimelineEntryClass {
	if class == "" {
		return timelinewire.TimelineEntryClassUnknown
	}
	return class
}

// taskNoticeStateReason maps the notice states the existing fold treats as unfinished. Anything unrecognized is
// unknown rather than pending, so a future state cannot be assumed safe.
func taskNoticeStateReason(opening *proto.Item, in *proto.Injected) timelinewire.TimelineLockReason {
	if in == nil || in.Kind != proto.InjectedTaskNotice {
		in = prompts.ParseInjected(opening.Text)
	}
	if in == nil || in.Kind != proto.InjectedTaskNotice || in.State == "done" {
		return ""
	}
	switch in.State {
	case "needs", "pending", "waiting", "running", "working":
		return timelinewire.TimelineLockReasonPending
	case "failed", "error", "interrupted", "refused":
		return timelinewire.TimelineLockReasonFailureOrAlert
	default:
		return timelinewire.TimelineLockReasonUnknown
	}
}

// timelineStandaloneMarkers returns compaction and away-recap items that own a position distinct from the round.
func timelineStandaloneMarkers(round []proto.Item) []proto.Item {
	var markers []proto.Item
	for _, it := range round {
		if it.Compact != nil || it.Kind == proto.KindRecap {
			markers = append(markers, it)
		}
	}
	return markers
}

// timelineMarkerMetas projects compact/recap rows at their own sequence. Missing ordering evidence locks the marker
// outside but does not remove the original row.
func timelineMarkerMetas(items []proto.Item, roundFacts timelinewire.SafetyFacts) []timelinewire.TimelineEntryMeta {
	out := make([]timelinewire.TimelineEntryMeta, 0, len(items))
	for _, it := range items {
		id := ""
		if it.ID != "" {
			id = "transcript:marker:" + it.ID
		} else if it.Seq > 0 {
			id = "transcript:marker:seq:" + strconv.Itoa(it.Seq)
		} else {
			continue
		}
		facts := roundFacts
		if it.Seq <= 0 || it.TS.IsZero() {
			facts.Incomplete = true
		}
		anchor := timelinewire.TimelineAnchor{
			SourceKind: timelinewire.TimelineSourceKindTranscript,
			At:         it.TS,
			EventID:    timelinewire.TimelineEventID(it.ID),
			SourceRank: 15,
		}
		if it.Seq > 0 {
			anchor.Seq = int64(it.Seq)
			anchor.ThroughSeq = int64(it.Seq)
		}
		out = append(out, timelinewire.Meta(id, timelinewire.TimelineEntryClassCompactionRecap, anchor, facts))
	}
	return out
}

func timelineTranscriptAnchor(first, last proto.Item) timelinewire.TimelineAnchor {
	anchor := timelinewire.TimelineAnchor{
		SourceKind: timelinewire.TimelineSourceKindTranscript,
		At:         first.TS,
		SourceRank: 10,
	}
	if first.Seq > 0 {
		anchor.Seq = int64(first.Seq)
		if last.Seq >= first.Seq {
			anchor.ThroughSeq = int64(last.Seq)
		}
	}
	return anchor
}

func timelineRoundID(first proto.Item) string {
	if first.ID != "" {
		return "transcript:round:" + first.ID
	}
	if first.Seq > 0 {
		return "transcript:round:seq:" + strconv.Itoa(first.Seq)
	}
	return ""
}
