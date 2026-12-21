package usageledger

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/usagemeter"
)

// Resplit timing constants.
const (
	ResplitPassTemp = "temp"
	ResplitPasses   = 2
	ResplitStep     = 10 * time.Minute
)

// ResplitDelay is overridable in tests.
var ResplitDelay = 4 * time.Minute

// ResplitStatus is the manager's usage.resplit.status answer.
type resplitStatus struct {
	Range
	Pass string `json:"pass"`
}

// ResplitRequests builds the ten-minute re-split requests: only buckets with a
// directory, in time order, with the last ten-minute boundary adjusted.
func ResplitRequests(buckets []proto.UsageBucket, end time.Time) []Request {
	keep := slices.DeleteFunc(slices.Clone(buckets), func(b proto.UsageBucket) bool { return b.Dir == "" })
	out := RequestsSized(keep, end, true, BackfillChunk)
	step := int64(ResplitStep / time.Second)
	for i := range out {
		if !out[i].Done {
			continue
		}
		out[i].Through = end.Unix() - step
	}
	return out
}

// Label names a pass in logs ("" for the first).
func Label(pass string) string {
	if pass == "" {
		return ""
	}
	return " (" + pass + ")"
}

// FilterTemp keeps only buckets whose directory is a temporary folder.
func FilterTemp(buckets []proto.UsageBucket, home string) []proto.UsageBucket {
	temp := map[string]bool{}
	return slices.DeleteFunc(buckets, func(b proto.UsageBucket) bool {
		is, seen := temp[b.Dir]
		if !seen {
			is = TempKey(b.Dir, home)
			temp[b.Dir] = is
		}
		return !is
	})
}

// MeteredFiles filters backfill files to metered agents.
func MeteredFiles(files []BackfillFile) []BackfillFile {
	return slices.DeleteFunc(files, func(f BackfillFile) bool { return !usagemeter.FileMetered(f.Source.Agent()) })
}

// MeteredQueries filters queries to metered agents.
func MeteredQueries(queries []Query) []Query {
	return slices.DeleteFunc(queries, func(q Query) bool { return !usagemeter.FileMetered(q.Agent()) })
}

// ScanHorizon runs one meter over files and database queries for a window,
// returning sorted whole buckets. The meter is configured with the directory
// ports by the caller.
func ScanHorizon(
	ctx context.Context,
	m *Meter,
	files []BackfillFile,
	queries []Query,
	qenv QueryEnv,
	start, end, horizon time.Time,
	lim *Limiter,
	step int64,
) ([]proto.UsageBucket, error) {
	m.Step, m.Until, m.Seen = step, end, map[uint64]struct{}{}
	for i := range files {
		if !files[i].Overlaps(start, end) {
			continue
		}
		var err error
		if Host.Zst.IsZst(files[i].Path.Path) {
			_, err = m.ScanZstSlice(ctx, &files[i], start, end, horizon, lim)
		} else {
			_, err = m.ScanSlice(ctx, files[i].Path, start, end, lim)
		}
		if err != nil {
			return nil, err
		}
	}
	for _, q := range queries {
		recs, err := q.Between(ctx, qenv, start, end)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			m.Add(&File{Dir: m.DirOfRecord(q, r.Session)}, r, start)
		}
	}
	out := make([]proto.UsageBucket, 0, len(m.Buckets))
	for _, b := range m.Buckets {
		out = append(out, b.UsageBucket)
	}
	SortBuckets(out)
	return out, nil
}

// DirOfRecord names a database row session's start directory.
func (m *Meter) DirOfRecord(q Query, session string) string {
	if m.RecordDir == nil {
		return ""
	}
	return m.RecordDir(q, session)
}
