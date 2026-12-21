package runtimeextras

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestUsageRetryAndNegotiation(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	b := proto.UsageBucket{Minute: now.Unix(), Agent: "runtime", Model: "exact-id", Launcher: "local", Dir: "~/repo",
		Input: 7, Output: 17, CacheRead: 11, CacheWrite: 13, Requests: 1}
	var u UsageReports
	u.Record(1, "first", "req", now, now, b)
	u.Record(1, "first", "req", now, now, b)
	u.Record(1, "second", "req", now, now, b)
	sends := 0
	u.Flush(false, func(bs []proto.UsageReportBucket) error {
		sends++
		if len(bs) != 1 || bs[0].Sessions != nil || bs[0].Requests != 2 {
			t.Fatalf("legacy retry: %+v", bs)
		}
		return errors.New("disconnected")
	})
	u.Flush(true, func(bs []proto.UsageReportBucket) error {
		sends++
		want := proto.UsageCounts{Input: 7, Output: 17, CacheRead: 11, CacheWrite: 13, Requests: 1}
		if len(bs) != 1 || len(bs[0].Sessions) != 2 || bs[0].Sessions["first"] != want || bs[0].Sessions["second"] != want || bs[0].Requests != 2 || bs[0].Output != 34 {
			t.Fatalf("partition on retry: %+v", bs)
		}
		return nil
	})
	u.Flush(true, func([]proto.UsageReportBucket) error { t.Fatal("duplicate flush"); return nil })
	if sends != 2 {
		t.Fatalf("got %d flushes", sends)
	}
}
