package history

import "sort"

// Four-level history queue priority ranking. The ranker is pure and stable:
//
//	① correction / conflict related units   (highest)
//	② core-slot vacancy related units
//	③ life-event lexicon hits
//	④ uniform sweep (the stable baseline order)
//
// The independent priority switch (ExecConfig.EventPriorityEnabled) gates the
// whole ordering: when off, RankQueueItems returns the baseline order unchanged
// ("关闭即退回纯匀速次序"). Ties inside one tier keep the caller's baseline
// order (the queue's stable dequeue order), so the sweep stays fair and
// deterministic across runs.

// PriorityTier is the 1..4 scheduling tier of a queue unit.
type PriorityTier int

const (
	// TierCorrectionConflict is tier ①: the unit carries correction/conflict cues.
	TierCorrectionConflict PriorityTier = 1
	// TierCoreVacancy is tier ②: the unit mentions a currently empty core slot.
	TierCoreVacancy PriorityTier = 2
	// TierEventLexicon is tier ③: the generic life-event vocabulary matched.
	TierEventLexicon PriorityTier = 3
	// TierUniform is tier ④: the plain uniform backlog sweep.
	TierUniform PriorityTier = 4
)

// QueuePrioritySignal is the deterministic per-unit ordering evidence. The
// executor computes it from the unit's day text and the injected vacancy set;
// tests construct it directly.
type QueuePrioritySignal struct {
	CorrectionConflict bool
	CoreSlotVacancy    bool
	EventHits          int
}

// TierForSignal classifies one signal into the four locked tiers.
func TierForSignal(sig QueuePrioritySignal) PriorityTier {
	switch {
	case sig.CorrectionConflict:
		return TierCorrectionConflict
	case sig.CoreSlotVacancy:
		return TierCoreVacancy
	case sig.EventHits > 0:
		return TierEventLexicon
	default:
		return TierUniform
	}
}

// RankedQueueItem pairs a queue item with its computed tier for reports/tests.
type RankedQueueItem struct {
	Item QueueItem    `json:"item"`
	Tier PriorityTier `json:"tier"`
}

// RankQueueItems returns a stable reordered copy of items according to the
// four-level priority. signal maps each item's QueueKey to its signal; a
// missing signal is treated as the uniform tier. When priorityEnabled is false
// the input slice is returned as-is (pure uniform order).
func RankQueueItems(items []QueueItem, signal func(QueueItem) QueuePrioritySignal, priorityEnabled bool) []QueueItem {
	if !priorityEnabled {
		out := make([]QueueItem, len(items))
		copy(out, items)
		return out
	}
	ranked := make([]RankedQueueItem, 0, len(items))
	for _, it := range items {
		var sig QueuePrioritySignal
		if signal != nil {
			sig = signal(it)
		}
		ranked = append(ranked, RankedQueueItem{Item: it, Tier: TierForSignal(sig)})
	}
	// SliceStable keeps the baseline order within equal tiers.
	sort.SliceStable(ranked, func(i, j int) bool {
		return ranked[i].Tier < ranked[j].Tier
	})
	out := make([]QueueItem, len(ranked))
	for i, r := range ranked {
		out[i] = r.Item
	}
	return out
}

// RankQueueDetailed is RankQueueItems with the tier attached to each item, for
// the executor report and the shadow plan.
func RankQueueDetailed(items []QueueItem, signal func(QueueItem) QueuePrioritySignal, priorityEnabled bool) []RankedQueueItem {
	if !priorityEnabled {
		out := make([]RankedQueueItem, len(items))
		for i, it := range items {
			out[i] = RankedQueueItem{Item: it, Tier: TierUniform}
		}
		return out
	}
	ranked := make([]RankedQueueItem, 0, len(items))
	for _, it := range items {
		var sig QueuePrioritySignal
		if signal != nil {
			sig = signal(it)
		}
		ranked = append(ranked, RankedQueueItem{Item: it, Tier: TierForSignal(sig)})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		return ranked[i].Tier < ranked[j].Tier
	})
	return ranked
}

// BaselineQueueOrder returns the queue's stable uniform sweep order: pending
// items newest-day-first with enqueue order as the tie-break, matching
// TypedQueue.DequeueBatch's documented scheduling view. The history executor uses
// this as the input to the priority ranker and as the fallback when the priority
// switch is off.
func BaselineQueueOrder(q *TypedQueue, n int) ([]QueueItem, error) {
	return q.DequeueBatch(n)
}
