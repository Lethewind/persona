package assistantwire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"
)

// stringHealthArchiveTime writes a HealthArchiveTime as it was written before: formatted to a string, then encoded.
type stringHealthArchiveTime struct{ HealthArchiveTime }

func (t stringHealthArchiveTime) MarshalJSON() ([]byte, error) {
	if t.IsZero() {
		return []byte("null"), nil
	}
	return json.Marshal(t.Time().UTC().Format(HealthArchiveTimeLayout))
}

func marshalHealthArchive(t testing.TB, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// checkHealthArchiveTime compares the method's bytes for at with the string version's.
func checkHealthArchiveTime(t *testing.T, at time.Time) {
	t.Helper()
	now, before := HealthArchiveTime(at), stringHealthArchiveTime{HealthArchiveTime(at)}
	got, err := now.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	want, err := before.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("method on %v: got %s, want %s", at, got, want)
	}
}

func TestHealthArchiveTimeMatchesStringEncoding(t *testing.T) {
	east, west := time.FixedZone("east", 5*3600+45*60), time.FixedZone("west", -8*3600-37)
	for _, tc := range []struct {
		at   time.Time
		want string
	}{
		{time.Time{}, `null`},
		{time.Time{}.In(east), `null`},
		{time.Time{}.Add(1), `"0001-01-01T00:00:00.000Z"`},
		{time.Unix(0, 0), `"1970-01-01T00:00:00.000Z"`},
		{time.Date(2026, 11, 27, 0, 2, 3, 999_999, time.UTC), `"2026-11-27T00:02:03.000Z"`},
		{time.Date(2026, 11, 27, 0, 2, 3, 456_789_012, time.UTC), `"2026-11-27T00:02:03.456Z"`},
		{time.Date(2026, 11, 27, 0, 2, 3, 999_999_999, time.UTC), `"2026-11-27T00:02:03.999Z"`},
		{time.Date(2026, 11, 27, 1, 2, 3, 0, east), `"2026-11-26T19:17:03.000Z"`},
		{time.Date(2026, 12, 31, 20, 0, 0, 0, west), `"2027-01-01T04:00:37.000Z"`},
		{time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), `"0000-01-01T00:00:00.000Z"`},
		{time.Date(0, 1, 1, 0, 0, 0, 0, east), `"-0001-12-31T18:15:00.000Z"`},
		{time.Date(-12345, 6, 7, 8, 9, 10, 0, time.UTC), `"-12345-06-07T08:09:10.000Z"`},
		{time.Date(9999, 12, 31, 23, 59, 59, 999_999_999, time.UTC), `"9999-12-31T23:59:59.999Z"`},
		{time.Date(9999, 12, 31, 23, 0, 0, 0, west), `"10000-01-01T07:00:37.000Z"`},
		{time.Date(1234567, 6, 7, 8, 9, 10, 0, time.UTC), `"1234567-06-07T08:09:10.000Z"`},
	} {
		if got := marshalHealthArchive(t, HealthArchiveTime(tc.at)); string(got) != tc.want {
			t.Errorf("%v: got %s, want %s", tc.at, got, tc.want)
		}
		checkHealthArchiveTime(t, tc.at)
	}
}

// Random instants from about 15,000 BC to AD 19,000, to the nanosecond and in any whole-second zone.
func TestHealthArchiveTimeMatchesStringEncodingOnRandomInstants(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for range 20_000 {
		zone := time.FixedZone("z", rng.IntN(2*14*3600)-14*3600)
		checkHealthArchiveTime(t, time.Unix(rng.Int64N(1<<40)-1<<39, rng.Int64N(1e9)).In(zone))
	}
}

func healthArchivePage(n int) HealthArchiveSamplePage {
	at := time.Date(2026, 11, 27, 0, 2, 3, 456_000_000, time.UTC)
	page := HealthArchiveSamplePage{NextCursor: "next", HasMore: true, HighWater: "high"}
	for i := range n {
		value := 60 + float64(i%40)
		start := at.Add(time.Duration(i) * 5 * time.Second)
		page.Samples = append(page.Samples, HealthArchiveSample{
			Seq: HealthArchiveSeq(i + 1), Op: HealthArchiveUpsert,
			UUID: HealthArchiveSampleUUID(fmt.Sprintf("3C1E0000-0000-4000-8000-%012d", i)), Revision: 1,
			Of: "heart_rate", Class: HealthArchiveKindQuantity,
			Start: HealthArchiveAt(start), End: HealthArchiveAt(start.Add(time.Second)),
			TZ: "Europe/Berlin", TZSource: HealthArchiveTZFromSample, Value: &value, Unit: "count/min",
			SourceBundle: "com.apple.health.example", SourceName: "Apple Watch", SourceVer: "0.0",
			Device:   HealthArchiveDevice{Name: "Apple Watch", Model: "Watch", Hardware: "Watch0,0", ProductType: "Watch0,0"},
			Metadata: HealthArchiveMetadata(`{"HKMetadataKeyHeartRateMotionContext":1}`), Stream: "s", Generation: 2,
			ReceivedAt: HealthArchiveAt(at.Add(time.Hour)),
		})
	}
	return page
}

// TestHealthArchivePageMarshalsConcurrently encodes one shared page from several readers.
func TestHealthArchivePageMarshalsConcurrently(t *testing.T) {
	page := healthArchivePage(20)
	want := marshalHealthArchive(t, page)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				if got, err := json.Marshal(page); err != nil || !bytes.Equal(got, want) {
					t.Errorf("a concurrent encoding differs: %v", err)
				}
			}
		})
	}
	wg.Wait()
}

// BenchmarkHealthArchiveSamplePageMarshal: json.Marshal of a full page of live samples, three times in each.
func BenchmarkHealthArchiveSamplePageMarshal(b *testing.B) {
	page := healthArchivePage(200)
	b.ReportAllocs()
	for b.Loop() {
		marshalHealthArchive(b, page)
	}
}
