package db

import (
	"cmp"
	"context"
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The former statements of StoredInboxSources and StoredInboxSourceLabels, which read every retained item.
const (
	inboxSourcesDistinct      = `SELECT DISTINCT source FROM inbox_items WHERE source IS NOT NULL ORDER BY source`
	inboxSourceLabelsDistinct = `SELECT DISTINCT source, data->>'source_label' FROM inbox_items
		WHERE (data->>'source_label') <> '' AND source IS NOT NULL`
)

// Sources come back equal and in the same order as from SELECT DISTINCT; labels, which it never ordered, as the same set.
func TestStoredInboxSourcesAndLabelsMatchDistinct(t *testing.T) {
	d, ctx := open(t), context.Background()
	rng := rand.New(rand.NewPCG(20, 26))
	values := []any{nil, "", 5, "a", "A", "b", "B", "a b", "a-b", "a_b", "'", `\`, "\u00e9", "e\u0301", "\u00c9", "\u4e2d"}
	for _, items := range append(slices.Repeat([]int{0, 1, 2, 8}, 15), 500) {
		execTest(t, d, `TRUNCATE inbox_items`)
		rows := make([]InboxRow, items)
		for i := range rows {
			item := map[string]any{}
			for _, field := range []string{"source", "source_label"} {
				if rng.IntN(4) > 0 {
					item[field] = pick(rng, values...)
				}
			}
			data, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			rows[i] = InboxRow{ID: strconv.Itoa(i), Data: data, UpdatedAt: time.Now()}
		}
		if err := d.PutInboxItems(ctx, rows); err != nil {
			t.Fatal(err)
		}

		sources, err := d.StoredInboxSources(ctx)
		if err != nil {
			t.Fatal(err)
		}
		stored, _ := d.pool.Query(ctx, inboxSourcesDistinct)
		wantSources, err := pgx.CollectRows(stored, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(sources, wantSources) {
			t.Fatalf("sources of %d items:\n got %q\nwant %q", items, sources, wantSources)
		}

		labels, err := d.StoredInboxSourceLabels(ctx)
		if err != nil {
			t.Fatal(err)
		}
		stored, _ = d.pool.Query(ctx, inboxSourceLabelsDistinct)
		wantLabels, err := pgx.CollectRows(stored, pgx.RowToStructByPos[InboxSourceLabel])
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range [][]InboxSourceLabel{labels, wantLabels} {
			slices.SortFunc(l, func(a, b InboxSourceLabel) int {
				return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Label, b.Label))
			})
		}
		if !reflect.DeepEqual(labels, wantLabels) {
			t.Fatalf("labels of %d items:\n got %q\nwant %q", items, labels, wantLabels)
		}
	}
}

// seedInboxSources stores items of 12 sources, 1 in 20 of them with one of 5 labels.
func seedInboxSources(t testing.TB, d *DB, items int) {
	t.Helper()
	execTest(t, d, `INSERT INTO inbox_items (id, data, updated_at, done_at)
		SELECT 'item-' || g, json_build_object('source', 'source-' || g % 12, 'title', 'Item ' || g, 'preview', repeat(md5(g::text), 20),
			'source_label', CASE WHEN g % 20 = 0 THEN 'label-' || g / 20 % 5 ELSE '' END), now(), CASE WHEN g % 75 <> 0 THEN now() END
		FROM generate_series(1, $1::int) g`, items)
	execTest(t, d, `VACUUM ANALYZE inbox_items`)
}

// The reads step from one distinct value to the next and do not pass over every item.
func TestStoredInboxSourcesReadOneRowPerSource(t *testing.T) {
	d, url := historyDB(t)
	seedInboxSources(t, d, 5000)
	ctx := context.Background()
	sources := openPlanned(t, url, "auto")
	if got, err := sources.StoredInboxSources(ctx); err != nil || len(got) != 12 {
		t.Fatalf("StoredInboxSources = %q, %v", got, err)
	}
	if n := cachedRowsRead(t, sources, "inbox_items", ""); n > 50 {
		t.Errorf("StoredInboxSources read %.0f rows for 12 sources", n)
	}
	labels := openPlanned(t, url, "auto")
	if got, err := labels.StoredInboxSourceLabels(ctx); err != nil || len(got) != 15 {
		t.Fatalf("StoredInboxSourceLabels = %q, %v", got, err)
	}
	if n := cachedRowsRead(t, labels, "inbox_items", ""); n > 50 {
		t.Errorf("StoredInboxSourceLabels read %.0f rows for 15 labels", n)
	}
}

func BenchmarkStoredInboxSourcesOf30000Items(b *testing.B) {
	seedInboxSources(b, open(b), 30000)
	benchmarkSettled(b, func(d *DB) error {
		_, err := d.StoredInboxSources(b.Context())
		return err
	})
}

func BenchmarkStoredInboxSourceLabelsOf30000Items(b *testing.B) {
	seedInboxSources(b, open(b), 30000)
	benchmarkSettled(b, func(d *DB) error {
		_, err := d.StoredInboxSourceLabels(b.Context())
		return err
	})
}
