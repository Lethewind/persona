package store

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

var loc = time.FixedZone("UTC+8", 8*3600)

func bkt(minute int64, model, launcher string, in, out int64) Bucket {
	return Bucket{Minute: minute, Model: model, Launcher: launcher, Input: in, Output: out, Requests: 1}
}

// day is the Unix second of midnight on a date in loc, plus the given hour and minute.
func day(date string, hour, minute int) int64 {
	t, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		panic(err)
	}
	return t.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute).Unix()
}

func TestMergeReplacesAndDedupes(t *testing.T) {
	s := Open("")
	m := day("2026-11-13", 9, 0)
	n, err := s.Merge("m1", []Bucket{bkt(m, "alpha", "cli", 100, 10), bkt(m, "alpha", "cli", 100, 10)}, loc)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("first merge changed %d, want 1 (the same minute twice is one bucket)", n)
	}
	n, err = s.Merge("m1", []Bucket{bkt(m, "alpha", "cli", 150, 20)}, loc)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("a changed minute changed %d, want 1", n)
	}
	n, err = s.Merge("m1", []Bucket{bkt(m, "alpha", "cli", 150, 20)}, loc)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("the same total again changed %d, want 0", n)
	}
	var got Bucket
	var count int
	if err := s.View(func(st *State) error {
		count = len(st.Days[0].Buckets)
		got = st.Days[0].Buckets[0]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 || got.Input != 150 || got.Output != 20 {
		t.Fatalf("stored %d buckets, in %d out %d; want the replaced totals", count, got.Input, got.Output)
	}
}

func TestMergeSkipsWriteWhenUnchanged(t *testing.T) {
	s := Open(t.TempDir())
	b := bkt(day("2026-11-13", 9, 0), "alpha", "cli", 100, 10)
	if n, err := s.Merge("m1", []Bucket{{Minute: b.Minute}}, loc); err != nil || n != 0 {
		t.Fatalf("empty merge: changed=%d, err=%v", n, err)
	}
	if _, err := os.Stat(s.path()); !os.IsNotExist(err) {
		t.Errorf("empty merge created the usage file or could not stat it: %v", err)
	}
	if _, err := s.Merge("m1", []Bucket{b}, loc); err != nil {
		t.Fatal(err)
	}
	stamp := time.Unix(1_000_000_000, 0)
	if err := os.Chtimes(s.path(), stamp, stamp); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(s.path())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.Merge("m1", []Bucket{b, {Minute: day("2026-11-12", 9, 0)}}, loc); err != nil || n != 0 {
		t.Fatalf("unchanged merge: changed=%d, err=%v", n, err)
	}
	if n, err := s.Merge("m1", []Bucket{
		bkt(b.Minute, "alpha", "cli", 999, 10), b,
		bkt(day("2025-01-01", 9, 0), "alpha", "cli", 100, 10),
	}, loc); err != nil || n != 0 {
		t.Errorf("merge with reverted and expired buckets: changed=%d, err=%v", n, err)
	}
	after, err := os.Stat(s.path())
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) || !os.SameFile(before, after) || !bytes.Equal(got, raw) {
		t.Fatal("an unchanged merge modified the usage file")
	}
}

func TestMergeCompactsOldDays(t *testing.T) {
	s := Open("")
	halfHourZone := time.FixedZone("UTC+05:30", 5*3600+30*60)
	at := func(date, hour, minute int) int64 {
		return time.Date(2026, time.November, date, hour, minute, 0, 0, halfHourZone).Unix()
	}
	first := Bucket{Minute: at(5, 0, 10), Model: "alpha", Launcher: "cli", Input: 5, CacheWrite: 7, CacheRead: 11, Output: 13, Requests: 2}
	second := Bucket{Minute: at(5, 0, 40), Model: "alpha", Launcher: "cli", Input: 17, CacheWrite: 19, CacheRead: 23, Output: 29, Requests: 3}
	nextHour := bkt(at(5, 1, 5), "alpha", "cli", 1, 2)
	otherModel := bkt(at(5, 0, 15), "beta", "cli", 3, 4)
	otherLauncher := bkt(at(5, 0, 45), "alpha", "", 5, 6)
	recent := []Bucket{bkt(at(6, 0, 10), "alpha", "cli", 7, 8), bkt(at(6, 0, 40), "alpha", "cli", 9, 10)}
	newest := bkt(at(14, 0, 10), "alpha", "cli", 11, 12)
	merge := func(machine string, buckets []Bucket) {
		t.Helper()
		if _, err := s.Merge(machine, buckets, halfHourZone); err != nil {
			t.Fatal(err)
		}
	}
	merge("m1", []Bucket{first, second, nextHour, otherModel, otherLauncher})
	merge("m2", []Bucket{first})
	merge("m1", append(recent, newest))

	nextHour.Minute = at(5, 1, 0)
	otherModel.Minute, otherLauncher.Minute = at(5, 0, 0), at(5, 0, 0)
	first.Minute = at(5, 0, 0)
	want := map[[2]string][]Bucket{
		{"2026-11-05", "m1"}: {
			{Minute: at(5, 0, 0), Model: "alpha", Launcher: "cli", Input: 22, CacheWrite: 26, CacheRead: 34, Output: 42, Requests: 5},
			nextHour, otherModel, otherLauncher,
		},
		{"2026-11-05", "m2"}: {first},
		{"2026-11-06", "m1"}: recent,
		{"2026-11-14", "m1"}: {newest},
	}
	if err := s.View(func(st *State) error {
		for _, d := range st.Days {
			id := [2]string{d.Date, d.Machine}
			if !slices.Equal(d.Buckets, want[id]) {
				t.Errorf("%v buckets = %+v, want %+v", id, d.Buckets, want[id])
			}
			delete(want, id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(want) != 0 {
		t.Fatalf("missing days: %v", want)
	}
}

func TestMergeIgnoresCompactedMinutes(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	start := day("2026-11-05", 9, 0)
	if _, err := s.Merge("m1", []Bucket{bkt(start, "alpha", "cli", 10, 20), bkt(start+60, "alpha", "cli", 30, 40)}, loc); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Merge("m1", []Bucket{bkt(day("2026-11-14", 9, 0), "alpha", "cli", 1, 2)}, loc); err != nil {
		t.Fatal(err)
	}
	s = Open(dir)
	if n, err := s.Merge("m1", []Bucket{{Minute: start, Model: "alpha", Launcher: "cli"}, bkt(start+60, "alpha", "cli", 99, 99)}, loc); err != nil || n != 0 {
		t.Fatalf("late merge: changed=%d, err=%v", n, err)
	}
	if err := s.View(func(st *State) error {
		want := []Bucket{{Minute: start, Model: "alpha", Launcher: "cli", Input: 40, Output: 60, Requests: 2}}
		if got := st.Days[0].Buckets; !slices.Equal(got, want) {
			t.Fatalf("compacted buckets = %+v, want %+v", got, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMergeCompactsShortClockHour(t *testing.T) {
	zone, err := time.LoadLocation("Australia/Lord_Howe")
	if err != nil {
		t.Fatal(err)
	}
	at := func(date, minute int) int64 {
		return time.Date(2026, time.October, date, 2, minute, 0, 0, zone).Unix()
	}
	s := Open("")
	// On October 4 the clock jumps from 01:59 to 02:30.
	if _, err := s.Merge("m1", []Bucket{
		bkt(at(4, 35), "alpha", "cli", 10, 0),
		bkt(at(4, 55), "alpha", "cli", 20, 0),
		bkt(at(13, 35), "alpha", "cli", 1, 0),
	}, zone); err != nil {
		t.Fatal(err)
	}
	if err := s.View(func(st *State) error {
		want := []Bucket{{Minute: at(4, 30), Model: "alpha", Launcher: "cli", Input: 30, Requests: 2}}
		if got := st.Days[0].Buckets; !slices.Equal(got, want) {
			t.Errorf("short clock hour buckets = %+v, want %+v", got, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMergeMigratesLegacyFileOnFirstWrite(t *testing.T) {
	s := Open(t.TempDir())
	start := day("2026-11-05", 9, 0)
	old := []Bucket{bkt(start+60, "alpha", "cli", 100, 10), bkt(start+120, "alpha", "cli", 200, 20)}
	recent := bkt(day("2026-11-14", 9, 1), "alpha", "cli", 1, 2)
	legacy := State{Format: 1, Days: []Day{
		{Date: "2026-11-05", Machine: "m1", Buckets: old},
		{Date: "2026-11-14", Machine: "m1", Buckets: []Bucket{recent}},
	}}
	raw, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.View(func(st *State) error {
		if st.Format != 1 || !slices.Equal(st.Days[0].Buckets, old) {
			t.Fatalf("legacy state = %+v", st)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Merge("m1", []Bucket{recent}, loc); err != nil || n != 0 {
		t.Fatalf("unchanged legacy merge: changed=%d, err=%v", n, err)
	}
	if got, err := os.ReadFile(s.path()); err != nil || !bytes.Equal(got, raw) {
		t.Errorf("legacy file changed before the first write: %v", err)
	}
	// The first change affects a different machine; it must also migrate existing history.
	if _, err := s.Merge("m2", []Bucket{recent}, loc); err != nil {
		t.Fatal(err)
	}
	if err := s.View(func(st *State) error {
		if st.Format != 2 {
			t.Errorf("format = %d, want 2", st.Format)
		}
		want := []Bucket{{Minute: start, Model: "alpha", Launcher: "cli", Input: 300, Output: 30, Requests: 2}}
		if got := st.Days[0].Buckets; !slices.Equal(got, want) {
			t.Errorf("migrated buckets = %+v, want %+v", got, want)
		}
		if got := st.Days[1].Buckets; !slices.Equal(got, []Bucket{recent}) {
			t.Errorf("recent buckets = %+v, want %+v", got, recent)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMergeWritesCompactJSON(t *testing.T) {
	s := Open(t.TempDir())
	if _, err := s.Merge("m1", []Bucket{bkt(day("2026-11-13", 9, 0), "alpha", "cli", 1, 2)}, loc); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(raw), compact.Bytes()) {
		t.Fatal("the usage file contains JSON formatting whitespace")
	}
}

func TestMergeSplitsByDayMachineModelLauncher(t *testing.T) {
	s := Open("")
	a := day("2026-11-12", 23, 30)
	b := day("2026-11-13", 0, 30)
	_, err := s.Merge("m1", []Bucket{
		bkt(a, "alpha", "cli", 1, 1),
		bkt(b, "alpha", "cli", 2, 2),
		bkt(b, "alpha", "", 3, 3),
		bkt(b, "beta", "cli", 4, 4),
	}, loc)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Merge("m2", []Bucket{bkt(b, "alpha", "cli", 5, 5)}, loc)
	if err != nil {
		t.Fatal(err)
	}
	days := map[string]int{}
	if err := s.View(func(st *State) error {
		for _, d := range st.Days {
			days[d.Date+" "+d.Machine] = len(d.Buckets)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"2026-11-12 m1": 1, "2026-11-13 m1": 3, "2026-11-13 m2": 1}
	for k, n := range want {
		if days[k] != n {
			t.Errorf("%s has %d buckets, want %d", k, days[k], n)
		}
	}
	if len(days) != len(want) {
		t.Fatalf("days %v, want %v", days, want)
	}
}

func TestMergeRevisitsEarlierDayAfterAppend(t *testing.T) {
	s := Open("")
	yesterday := day("2026-11-12", 9, 0)
	today := day("2026-11-13", 9, 0)
	n, err := s.Merge("m1", []Bucket{
		bkt(yesterday, "alpha", "cli", 1, 0),
		bkt(today, "alpha", "cli", 2, 0),
		bkt(yesterday, "beta", "cli", 4, 0),
	}, loc)
	if err != nil || n != 3 {
		t.Fatalf("changed=%d, err=%v; want 3 buckets", n, err)
	}
	var yesterdayInput, todayInput int64
	models := map[string]bool{}
	if err := s.View(func(st *State) error {
		for _, d := range st.Days {
			for _, b := range d.Buckets {
				switch d.Date {
				case "2026-11-12":
					yesterdayInput += b.Input
					models[b.Model] = true
				case "2026-11-13":
					todayInput += b.Input
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if yesterdayInput != 5 || todayInput != 2 || !models["alpha"] || !models["beta"] {
		t.Fatalf("lost revisited-day buckets: yesterday=%d today=%d models=%v", yesterdayInput, todayInput, models)
	}
}

func TestPruneKeeps400Days(t *testing.T) {
	s := Open("")
	old := day("2025-01-01", 1, 0)
	new := day("2026-11-13", 1, 0)
	if _, err := s.Merge("m1", []Bucket{bkt(old, "alpha", "", 1, 1), bkt(new, "alpha", "", 2, 2)}, loc); err != nil {
		t.Fatal(err)
	}
	var dates []string
	if err := s.View(func(st *State) error {
		for _, d := range st.Days {
			dates = append(dates, d.Date)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(dates) != 1 || dates[0] != "2026-11-13" {
		t.Fatalf("kept %v, want only the day inside 400 days of the newest", dates)
	}
}

func TestFileRoundTripAndRefuse(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	m := day("2026-11-13", 8, 0)
	if _, err := s.Merge("m1", []Bucket{bkt(m, "alpha", "cli", 10, 1)}, loc); err != nil {
		t.Fatal(err)
	}
	var in int64
	if err := Open(dir).View(func(st *State) error {
		in = st.Days[0].Buckets[0].Input
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if in != 10 {
		t.Fatalf("re-read input %d, want 10", in)
	}

	// A file of another format is refused and left as it is.
	bad := []byte("{\"format\": 99, \"days\": []}\n")
	if err := os.WriteFile(filepath.Join(dir, fileName), bad, 0o600); err != nil {
		t.Fatal(err)
	}
	err := Open(dir).View(func(*State) error { return nil })
	if err == nil {
		t.Fatal("an unsupported format was read")
	}
	got, err2 := os.ReadFile(filepath.Join(dir, fileName))
	if err2 != nil {
		t.Fatal(err2)
	}
	if string(got) != string(bad) {
		t.Fatalf("the refused file was changed to %s", got)
	}
}

func TestResolveAndZone(t *testing.T) {
	base := t.TempDir()
	Locator = func() string { return filepath.Join(base, "config", locName) }
	t.Cleanup(func() { Locator = func() string { return "" } })

	data := filepath.Join(base, "hub-data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	Remember(data)
	RememberZone(data, "Asia/Shanghai")

	got, err := Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if got != data {
		t.Fatalf("resolved %q, want the recorded %q", got, data)
	}
	if Zone(data).String() != "Asia/Shanghai" {
		t.Fatalf("zone %s, want Asia/Shanghai", Zone(data))
	}
	if Zone(t.TempDir()) != time.Local {
		t.Fatal("a directory without a zone file should use the local zone")
	}
}
