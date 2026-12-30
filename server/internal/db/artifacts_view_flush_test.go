package db

import (
	"math"
	"testing"
	"time"
)

// FlushArtifactViewCounts adds every delta, including repeated IDs, keeps the latest view time and skips empty ones.
func TestFlushArtifactViewCountsMergesRepeatedIDs(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	for _, id := range []string{"art_a", "art_b", "art_c"} {
		if _, err := d.pool.Exec(ctx, `INSERT INTO published_artifacts (artifact_id, issuer, owner_subject, token_hash,
			token_sealed, title, status, network_level, manifest_json, content_sha256)
			VALUES ($1, 'iss', 'owner', $1 || '_tok', 'sealed', $1, 'active', 'standard', '[]'::jsonb, 'sha')`, id); err != nil {
			t.Fatal(err)
		}
	}
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	if err := d.FlushArtifactViewCounts(ctx, []ArtifactViewDelta{
		{ArtifactID: "art_a", Count: 2, LastAt: t2},
		{ArtifactID: "art_b", Count: 1, LastAt: t1},
		{ArtifactID: "art_a", Count: 3, LastAt: t1},
		{ArtifactID: "", Count: 7, LastAt: t2},
		{ArtifactID: "art_c", Count: 0, LastAt: t2},
		{ArtifactID: "art_c", Count: -1, LastAt: t2},
		{ArtifactID: "art_missing", Count: 4, LastAt: t2},
	}); err != nil {
		t.Fatal(err)
	}
	// A second flush only moves last_viewed_at forward.
	if err := d.FlushArtifactViewCounts(ctx, []ArtifactViewDelta{{ArtifactID: "art_b", Count: 1, LastAt: t1.Add(-time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	// Neither a merged delta nor its addition to the stored value may wrap.
	// The other target in a rejected batch must also keep its previous value.
	for _, extra := range []int64{0, 1} {
		err := d.FlushArtifactViewCounts(ctx, []ArtifactViewDelta{
			{ArtifactID: "art_a", Count: 1, LastAt: t2},
			{ArtifactID: "art_b", Count: math.MaxInt64, LastAt: t2},
			{ArtifactID: "art_b", Count: extra, LastAt: t2},
		})
		if err == nil {
			t.Fatalf("accepted overflowing batch with extra count %d", extra)
		}
	}
	want := map[string]struct {
		n    int64
		last *time.Time
	}{"art_a": {5, &t2}, "art_b": {2, &t1}, "art_c": {0, nil}}
	for id, w := range want {
		var n int64
		var last *time.Time
		if err := d.pool.QueryRow(ctx, `SELECT view_count, last_viewed_at FROM published_artifacts WHERE artifact_id = $1`, id).Scan(&n, &last); err != nil {
			t.Fatal(err)
		}
		if n != w.n || (last == nil) != (w.last == nil) || last != nil && !last.Equal(*w.last) {
			t.Fatalf("%s: view_count=%d last=%v, want %d %v", id, n, last, w.n, w.last)
		}
	}
}
