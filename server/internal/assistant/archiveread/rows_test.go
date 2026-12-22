package archiveread

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type archiveRecord struct{ title string }

func TestAppendArchiveRowsUsesOnlyTheSameSnapshot(t *testing.T) {
	records := map[string]archiveRecord{"a": {title: "first"}}
	snapshot := &records
	keys := []string{"a"}
	reads := 0
	makeRow := func(record archiveRecord) proto.Session {
		reads++
		return proto.Session{SessionID: "a", Title: record.title, Archived: true}
	}
	first := AppendArchiveRows(nil, snapshot, records, keys, makeRow)
	first[0].Title = "caller edit"
	second := AppendArchiveRows(nil, snapshot, records, keys, makeRow)
	if second[0].Title != "first" || reads != 1 {
		t.Fatalf("cached row = %q, projections = %d", second[0].Title, reads)
	}
	updated := map[string]archiveRecord{"a": {title: "second"}}
	third := AppendArchiveRows(nil, &updated, updated, keys, makeRow)
	if third[0].Title != "second" || reads != 2 {
		t.Fatalf("new snapshot row = %q, projections = %d", third[0].Title, reads)
	}
}

func TestAppendArchiveRowsTailIdentityDoesNotFreezeOrder(t *testing.T) {
	records := map[string]archiveRecord{"a": {title: "a"}, "b": {title: "b"}}
	snapshot := &records
	reads := 0
	makeRow := func(record archiveRecord) proto.Session {
		reads++
		return proto.Session{SessionID: record.title}
	}
	first := AppendArchiveRows(nil, snapshot, records, []string{"a", "b"}, makeRow)
	second := AppendArchiveRows(nil, snapshot, records, []string{"b", "a"}, makeRow)
	third := AppendArchiveRows(nil, snapshot, records, []string{"b"}, makeRow)
	if first[0].SessionID != "a" || second[0].SessionID != "b" || second[1].SessionID != "a" || len(third) != 1 || third[0].SessionID != "b" || reads != 2 {
		t.Fatalf("tail order first=%v second=%v third=%v projections=%d", first, second, third, reads)
	}
}

func TestAppendArchiveRowsNilSnapshotAndCallerOwnership(t *testing.T) {
	records := map[string]archiveRecord{"a": {title: "row"}}
	listed := []proto.Session{{SessionID: "listed"}}
	got := AppendArchiveRows(listed, nil, records, []string{"a"}, func(record archiveRecord) proto.Session {
		return proto.Session{SessionID: "a", Title: record.title}
	})
	if len(got) != 2 || got[0].SessionID != "listed" || got[1].Title != "row" {
		t.Fatalf("append = %#v", got)
	}
}

func benchmarkArchiveRecords(n int) (map[string]archiveRecord, []string) {
	records := make(map[string]archiveRecord, n)
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("session-%04d", i)
		records[keys[i]] = archiveRecord{title: "archived row"}
	}
	return records, keys
}

func benchmarkArchiveRow(record archiveRecord) proto.Session {
	row := proto.Session{Title: record.title, Archived: true, State: proto.StateUnread, AwaitsReply: true,
		Work: &proto.WorkState{JustFinished: true}}
	row.SetArchiveSource(&proto.ArchiveSource{Kind: proto.ArchiveSourceUser, Action: proto.ArchiveActionArchive})
	Settle(&row)
	return row
}

func BenchmarkAppend5000Cached(b *testing.B) {
	records, keys := benchmarkArchiveRecords(5000)
	snapshot := &records
	makeRow := benchmarkArchiveRow
	AppendArchiveRows(nil, snapshot, records, keys, makeRow)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got := AppendArchiveRows(nil, snapshot, records, keys, makeRow)
		if len(got) != len(keys) {
			b.Fatal(len(got))
		}
	}
}

func BenchmarkAppend5000Direct(b *testing.B) {
	records, keys := benchmarkArchiveRecords(5000)
	makeRow := benchmarkArchiveRow
	b.ReportAllocs()
	for b.Loop() {
		got := make([]proto.Session, 0, len(keys))
		for _, key := range keys {
			got = append(got, makeRow(records[key]))
		}
		if len(got) != len(keys) {
			b.Fatal(len(got))
		}
	}
}

func TestAppendArchiveRowsTypedNilSnapshotIsNeverShared(t *testing.T) {
	var none *map[string]archiveRecord
	makeRow := func(record archiveRecord) proto.Session { return proto.Session{Title: record.title} }
	first := AppendArchiveRows(nil, none, map[string]archiveRecord{"a": {title: "one"}}, []string{"a"}, makeRow)
	second := AppendArchiveRows(nil, none, map[string]archiveRecord{"a": {title: "two"}}, []string{"a"}, makeRow)
	if first[0].Title != "one" || second[0].Title != "two" {
		t.Fatalf("typed nil snapshot shared rows: %q then %q", first[0].Title, second[0].Title)
	}
}
