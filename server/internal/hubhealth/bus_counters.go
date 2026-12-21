package hubhealth

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/causaltrace"
)

// FormatBusStatsRow formats one per-minute bus traffic summary line when PERSONA_BUS_STATS=1 is set.
func FormatBusStatsRow(minute time.Time, manager string, generation uint64, inbound bool, kindName, name, detail string, count, totalBytes, maxBytes int64) string {
	direction := "out"
	if inbound {
		direction = "in"
	}
	field, labelName := "method", name
	switch kindName {
	case "event":
		field = "event"
	case "reply":
		labelName += ":resp"
	}
	var detailPart string
	if detail != "" {
		detailLabel := "op"
		if name == assistantwire.MethodHTTP {
			detailLabel = "route"
		}
		detailPart = fmt.Sprintf(" %s=%q", detailLabel, detail)
	}
	return fmt.Sprintf("INFO bus traffic minute=%s manager=%q generation=%d direction=%s %s=%q%s count=%d frame_bytes=%d max_frame_bytes=%d",
		minute.Format(time.RFC3339), manager, generation, direction, field, labelName, detailPart, count, totalBytes, maxBytes)
}

// BusCountersSummary converts native in-memory BusCounters into the wire summary embedded in /api/v1/health/deep.
func BusCountersSummary(c *causaltrace.BusCounters) *assistantwire.BusCountersSummary {
	if c == nil {
		return nil
	}
	snap := c.Snapshot()
	src := snap.Buckets()
	buckets := make([]assistantwire.BusCounterBucket, 0, len(src))
	for _, b := range src {
		buckets = append(buckets, assistantwire.BusCounterBucket{
			Direction: assistantwire.BusFrameDirection(b.Direction()),
			Kind:      assistantwire.BusFrameCategory(b.Category()),
			Name:      b.Name(),
			Frames:    b.Frames(),
			Bytes:     b.Bytes(),
			MaxBytes:  b.MaxBytes(),
		})
	}
	return &assistantwire.BusCountersSummary{
		TotalFrames: snap.TotalFrames(),
		TotalBytes:  snap.TotalBytes(),
		Overflowed:  snap.Overflowed(),
		Buckets:     buckets,
	}
}
