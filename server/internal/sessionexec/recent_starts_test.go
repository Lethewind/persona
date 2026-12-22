package sessionexec

import (
	"context"
	"testing"
	"time"
)

func TestObserveIdleFencesInputAndReconnect(t *testing.T) {
	d := NewDirectory()
	const id = "session"
	free := func(context.Context) bool { return true }
	for _, q := range []*Queue{d.Writes(), d.Recovery()} {
		release := q.Take(id)
		if d.ObserveIdle(t.Context(), id, free) {
			t.Error("occupied queue passed")
		}
		release()
	}
	if d.ObserveIdle(t.Context(), id, func(context.Context) bool {
		d.Input().Arrive(id)()
		return true
	}) {
		t.Fatal("missed overlapping input")
	}
	if d.ObserveIdle(t.Context(), id, func(ctx context.Context) bool {
		d.Connect(ctx)
		return true
	}) {
		t.Fatal("crossed a reconnect")
	}
	if !d.ObserveIdle(t.Context(), id, func(context.Context) bool {
		d.Input().Arrive("other")()
		return true
	}) {
		t.Fatal("unrelated input vetoed a stop")
	}
}

func TestRecentStartsWithdrawOnlyTheirOwnAttempt(t *testing.T) {
	var starts RecentStarts
	then := time.Unix(1000, 0)
	now := then.Add(time.Second)
	drop := starts.Begin("agent", then, time.Minute)
	starts.Begin("agent", now, time.Minute)
	drop()
	if !starts.Within("agent", now, time.Minute, now.UnixNano()) || starts.Within("agent", now, time.Minute, now.UnixNano()+1) ||
		starts.Within("agent", now.Add(time.Minute), time.Minute, 0) {
		t.Fatal("wrong start window or stop ordering")
	}
	drop = starts.Begin("agent", now, time.Minute)
	starts.Begin("agent", now, time.Minute)
	drop()
	if !starts.Within("agent", now, time.Minute, 0) {
		t.Fatal("withdrew a later attempt with the same timestamp")
	}
	starts.Seen("agent")
	if starts.Within("agent", now, time.Minute, 0) {
		t.Fatal("start still held after observation")
	}
}
