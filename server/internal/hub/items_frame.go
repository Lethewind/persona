package hub

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// wsItemsFrameBudgetBytes caps the serialized JSON size of a single outbound
	// type="items" WebSocket frame. Oversized batches are split into consecutive
	// contiguous frames so clients do not parse multi-megabyte JSON payloads on
	// their UI thread. A single item larger than the budget is still emitted in
	// its own one-item frame so delivery always makes progress.
	wsItemsFrameBudgetBytes = 512 << 10

	// wsRewriteBroadcastMaxBytes and wsRewriteBroadcastMaxFrames cap non-backlog
	// from_seq=0 rewrite broadcasts carrying a history token. An older or
	// un-upgraded node that replays an entire multi-megabyte transcript on a
	// history change would otherwise queue dozens of 512 KiB frames in each
	// subscriber's FIFO outbound channel and delay subsequent sessions updates
	// (such as status: done). Exceeding either cap downgrades the broadcast to a
	// single lightweight history-reset frame (items: [], from_seq: to_seq,
	// to_seq: to_seq) so clients reload only the folded latest window on demand.
	wsRewriteBroadcastMaxBytes  = 2 << 20
	wsRewriteBroadcastMaxFrames = 4

	// wsLargeFrameWarnBytes logs a structured warning (metadata only, never body)
	// whenever an outbound WebSocket frame written by writeWS reaches this size.
	wsLargeFrameWarnBytes = 512 << 10
)

type itemsFrameOpts struct {
	machineID string
	sessionID string
	items     []proto.Item
	span      itemSpan
	backlog   bool
	partial   bool
	fallback  bool
	stale     bool
	moreAfter bool
	batchMore bool
	hasMore   *bool
}

func buildItemsFrameMap(opts itemsFrameOpts, items []proto.Item, span itemSpan, includeHasMore, includeMoreAfter, includeBatchMore bool) map[string]any {
	if items == nil {
		items = []proto.Item{}
	}
	out := map[string]any{
		"type": "items", "machine_id": opts.machineID, "session_id": opts.sessionID, "items": items,
	}
	if span.History != "" {
		out["history"] = span.History
	}
	if span.FromSeq != nil {
		out["from_seq"] = *span.FromSeq
	}
	if span.ToSeq != nil {
		out["to_seq"] = *span.ToSeq
	}
	if span.ClearFloorSeq != nil {
		out["clear_floor_seq"] = *span.ClearFloorSeq
	}
	if span.CommittedToSeq != nil {
		out["committed_to_seq"] = *span.CommittedToSeq
	}
	if opts.backlog {
		out["backlog"] = true
	}
	if opts.partial {
		out["partial"] = true
	}
	if opts.fallback {
		out["fallback"] = true
	}
	if opts.stale {
		out["stale"] = true
	}
	if includeHasMore && opts.hasMore != nil {
		out["has_more"] = *opts.hasMore
	}
	if includeMoreAfter && opts.moreAfter {
		out["more_after"] = true
	}
	if includeBatchMore {
		out["batch_more"] = true
	}
	return out
}

func splitChunkSpan(orig itemSpan, chunk []proto.Item, first, last bool, prevTo int) itemSpan {
	sp := itemSpan{History: orig.History, ClearFloorSeq: orig.ClearFloorSeq, CommittedToSeq: orig.CommittedToSeq}
	if first {
		sp.FromSeq = orig.FromSeq
	} else if orig.ToSeq != nil {
		from := prevTo
		sp.FromSeq = &from
	}
	if orig.ToSeq == nil {
		return sp
	}
	if last {
		sp.ToSeq = orig.ToSeq
		return sp
	}
	chunkTo := prevTo
	if first && orig.FromSeq != nil && *orig.FromSeq > chunkTo {
		chunkTo = *orig.FromSeq
	}
	for _, it := range chunk {
		if it.Seq > chunkTo {
			chunkTo = it.Seq
		}
	}
	if chunkTo > *orig.ToSeq {
		chunkTo = *orig.ToSeq
	}
	sp.ToSeq = &chunkTo
	return sp
}

func canDowngradeRewriteBroadcast(opts itemsFrameOpts, items []proto.Item) (int, bool) {
	if opts.backlog || opts.span.History == "" || opts.span.FromSeq == nil || *opts.span.FromSeq != 0 || len(items) == 0 {
		return 0, false
	}
	resetSeq := 0
	if opts.span.ToSeq != nil && *opts.span.ToSeq > resetSeq {
		resetSeq = *opts.span.ToSeq
	}
	for _, it := range items {
		if it.Seq > resetSeq {
			resetSeq = it.Seq
		}
	}
	if resetSeq <= 0 {
		return 0, false
	}
	return resetSeq, true
}

func marshalRewriteResetFrame(opts itemsFrameOpts, resetSeq int) ([][]byte, error) {
	span := itemSpan{
		History:       opts.span.History,
		ClearFloorSeq: opts.span.ClearFloorSeq,
		FromSeq:       &resetSeq,
		ToSeq:         &resetSeq,
	}
	resetOpts := itemsFrameOpts{
		machineID: opts.machineID,
		sessionID: opts.sessionID,
		span:      span,
	}
	frame, err := marshalItems(buildItemsFrameMap(resetOpts, []proto.Item{}, span, false, false, false))
	if err != nil {
		return nil, err
	}
	return [][]byte{frame}, nil
}

func marshalItemsFrames(opts itemsFrameOpts) ([][]byte, error) {
	frames, _, err := marshalItemsFramesWithLimits(opts, wsItemsFrameBudgetBytes, wsRewriteBroadcastMaxBytes, wsRewriteBroadcastMaxFrames)
	return frames, err
}

func marshalItemsFramesWithBudget(opts itemsFrameOpts, budget int) ([][]byte, error) {
	frames, _, err := marshalItemsFramesWithLimits(opts, budget, wsRewriteBroadcastMaxBytes, wsRewriteBroadcastMaxFrames)
	return frames, err
}

func marshalItemsFramesWithLimits(opts itemsFrameOpts, budget, maxRewriteBytes, maxRewriteFrames int) ([][]byte, bool, error) {
	items := opts.items
	if items == nil {
		items = []proto.Item{}
	}
	full, err := marshalItems(buildItemsFrameMap(opts, items, opts.span, true, true, opts.batchMore))
	if err != nil {
		return nil, false, err
	}
	resetSeq, canDowngrade := canDowngradeRewriteBroadcast(opts, items)
	if canDowngrade && maxRewriteBytes > 0 && len(full) > maxRewriteBytes {
		frames, err := marshalRewriteResetFrame(opts, resetSeq)
		return frames, err == nil, err
	}
	if budget <= 0 || len(full) <= budget || len(items) <= 1 {
		return [][]byte{full}, false, nil
	}

	itemSizes := make([]int, len(items))
	for i := range items {
		b, err := marshalItems(items[i])
		if err != nil {
			return nil, false, err
		}
		itemSizes[i] = len(b)
	}

	sampleSpan := opts.span
	if sampleSpan.ToSeq != nil && sampleSpan.FromSeq == nil {
		zero := 0
		sampleSpan.FromSeq = &zero
	}
	baseFrame, err := marshalItems(buildItemsFrameMap(opts, []proto.Item{}, sampleSpan, true, true, true))
	if err != nil {
		return nil, false, err
	}
	// Reserve 64 bytes of slack for multi-digit from_seq/to_seq values.
	baseBytes := len(baseFrame) + 64

	// Avoid splitting blocks of the same seq across adjacent frames whenever the preceding items form a non-empty
	// chunk; only split inside a seq when that single seq alone exceeds the frame budget.
	backOffToSeqBoundary := func(start, end int) int {
		if end >= len(items) || end <= start+1 || items[end-1].Seq != items[end].Seq {
			return end
		}
		boundary := end - 1
		for boundary > start && items[boundary-1].Seq == items[end].Seq {
			boundary--
		}
		if boundary > start {
			return boundary
		}
		return end
	}

	var frames [][]byte
	var prevTo int
	for start := 0; start < len(items); {
		first := start == 0
		end := start + 1
		est := baseBytes + itemSizes[start]
		for end < len(items) && est+1+itemSizes[end] <= budget {
			est += 1 + itemSizes[end]
			end++
		}
		end = backOffToSeqBoundary(start, end)
		for {
			last := end == len(items)
			chunk := items[start:end]
			chunkSpan := splitChunkSpan(opts.span, chunk, first, last, prevTo)
			frame, err := marshalItems(buildItemsFrameMap(opts, chunk, chunkSpan, first, last, !last || opts.batchMore))
			if err != nil {
				return nil, false, err
			}
			if len(frame) <= budget || end-start == 1 {
				if chunkSpan.ToSeq != nil {
					prevTo = *chunkSpan.ToSeq
				}
				frames = append(frames, frame)
				start = end
				break
			}
			end = backOffToSeqBoundary(start, end-1)
		}
	}
	if canDowngrade && maxRewriteFrames > 0 && len(frames) > maxRewriteFrames {
		resetFrames, err := marshalRewriteResetFrame(opts, resetSeq)
		return resetFrames, err == nil, err
	}
	return frames, false, nil
}

func (c *client) warnOversizedFrame(b []byte) {
	c.warnOversizedFrameAt(b, wsLargeFrameWarnBytes)
}

func (c *client) warnOversizedFrameAt(b []byte, threshold int) {
	if threshold <= 0 || len(b) < threshold || c.hub == nil || c.hub.logger == nil {
		return
	}
	var meta struct {
		Type      string            `json:"type"`
		MachineID string            `json:"machine_id"`
		SessionID string            `json:"session_id"`
		Sessions  []json.RawMessage `json:"sessions"`
	}
	_ = json.Unmarshal(b, &meta)
	if meta.Type != "sessions" {
		c.hub.logf("warn: oversized websocket frame type=%q machine_id=%q session_id=%q bytes=%d", meta.Type, meta.MachineID, meta.SessionID, len(b))
		return
	}
	// A whole list is big for its row count or for a few big rows: say which, with the biggest row's session.
	rows, biggest, biggestID := oversizedListRows(meta.Sessions)
	c.hub.logf("warn: oversized websocket frame type=%q machine_id=%q session_id=%q bytes=%d rows=%d largest_row_bytes=%d largest_row_session_id=%q",
		meta.Type, meta.MachineID, meta.SessionID, len(b), rows, biggest, biggestID)
}

// oversizedListRows is how many rows a whole session list has, its biggest row's size and that row's session.
func oversizedListRows(rows []json.RawMessage) (int, int, string) {
	biggest := -1
	for i, row := range rows {
		if biggest < 0 || len(row) > len(rows[biggest]) {
			biggest = i
		}
	}
	if biggest < 0 {
		return 0, 0, ""
	}
	var id struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(rows[biggest], &id)
	return len(rows), len(rows[biggest]), id.SessionID
}
