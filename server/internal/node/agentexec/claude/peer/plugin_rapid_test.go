package peer

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

// TestRapidPluginReqIDBoundary pins the plugin request-id grammar: the bridge
// accepts 1..128 ASCII letters/digits/'_'/'-' and nothing else.
func TestRapidPluginReqIDBoundary(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id := rapid.StringMatching(`[A-Za-z0-9_-]{1,128}`).Draw(t, "id")
		if !ValidReqID(id) {
			t.Fatalf("valid-looking id rejected: %q", id)
		}
		if ValidReqID("") {
			t.Fatal("empty id accepted")
		}
		tooLong := rapid.StringMatching(`[A-Za-z0-9]{129,200}`).Draw(t, "tooLong")
		if ValidReqID(tooLong) {
			t.Fatalf("over-long id accepted (len %d)", len(tooLong))
		}
		bad := rapid.StringMatching(`[A-Za-z0-9_ -]{1,40}`).Draw(t, "bad")
		// The generated class includes spaces (not allowed); reject unless the
		// draw happened to contain only legal characters.
		for _, r := range bad {
			if r == ' ' || r == '.' || r == '/' || r == ':' {
				if ValidReqID(bad) {
					t.Fatalf("illegal id accepted: %q", bad)
				}
				break
			}
		}
	})
}

// TestRapidPluginPermissionBoundary models the permission authorization
// decision the poll path makes: a session is permission-capable only while it
// polls from the right pid, advertises the capability, is authorized, and its
// poll is live (or seen inside the stale window). Classic bypass withholds
// authorization even when the capability is advertised.
func TestRapidPluginPermissionBoundary(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := time.Unix(1_700_000_000, 0)
		r := &PluginRegistry{}
		sid := rapid.SampledFrom([]string{"s1", "s2"}).Draw(t, "sid")
		pid := rapid.IntRange(1000, 9999).Draw(t, "pid")
		otherPID := pid + 1
		now := base

		// First poll: draw the capability/authorization inputs.
		caps := PluginCaps{
			Permissions: rapid.Bool().Draw(t, "capsPerm"),
		}
		allowPerms := rapid.Bool().Draw(t, "allowPerms")
		classicOver := rapid.Bool().Draw(t, "classicOver")
		_, _, _, authChanged, _ := r.Polled(sid, pid, "1", "2", caps, allowPerms, classicOver, PluginEffort{}, now)
		wantAuth := caps.Permissions && allowPerms

		if got := r.PermissionsAuthorized(sid, pid); got != wantAuth {
			t.Fatalf("authorized=%v want %v", got, wantAuth)
		}
		// The zero-value session is unauthorized, so the first poll reports a
		// change exactly when it grants authorization.
		if authChanged != wantAuth {
			t.Fatalf("first poll authChanged=%v want %v", authChanged, wantAuth)
		}

		// The capability gate additionally needs the fresh poll/stale window.
		wantCapable := wantAuth
		if got := r.PermissionsCapable(sid, pid, now); got != wantCapable {
			t.Fatalf("capable at t0=%v want %v", got, wantCapable)
		}

		// A different pid never inherits the authorization.
		if r.PermissionsAuthorized(sid, otherPID) {
			t.Fatal("foreign pid authorized")
		}
		if r.PermissionsCapable(sid, otherPID, now) {
			t.Fatal("foreign pid capable")
		}

		// Age past the stale window with no waiting poll removes capability,
		// while the raw authorization flag remains until a new poll changes it.
		later := now.Add(PluginStale + time.Second)
		if r.PermissionsCapable(sid, pid, later) {
			t.Fatal("stale session still capable")
		}
		if r.PermissionsAuthorized(sid, pid) != wantAuth {
			t.Fatal("raw authorization changed with age")
		}

		// A fresh poll from the same pid inside the window restores capability.
		r.Polled(sid, pid, "1", "2", caps, allowPerms, classicOver, PluginEffort{}, later)
		if got := r.PermissionsCapable(sid, pid, later); got != wantCapable {
			t.Fatalf("refreshed capable=%v want %v", got, wantCapable)
		}
	})
}

// TestRapidPluginAckOneShotScoped verifies ack delivery is scoped to
// (session, pid, mid), each channel receives at most one word, and unknown
// items are not acknowledged.
func TestRapidPluginAckOneShotScoped(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		r := &PluginRegistry{}
		const sid, pid = "s", 42
		now := time.Unix(1_700_000_000, 0)
		r.Polled(sid, pid, "", "", PluginCaps{}, false, false, PluginEffort{}, now)
		mid := rapid.StringMatching(`m-[a-z0-9]{1,8}`).Draw(t, "mid")
		ch := r.Expect(sid, mid)
		a := PluginAck{Submitted: rapid.Bool().Draw(t, "submitted"), Reason: "r"}
		if !r.Acked(sid, pid, mid, a) {
			t.Fatal("ack for expected item rejected")
		}
		// The channel is buffered one: a second ack before the word is consumed
		// is dropped, so the waiter sees at most one value.
		if r.Acked(sid, pid, mid, PluginAck{Submitted: !a.Submitted}) {
			select {
			case extra := <-ch:
				// The first value is still buffered; this receives it. A second
				// value must not exist.
				if extra != a {
					t.Fatalf("buffered ack %+v want %+v", extra, a)
				}
			default:
				t.Fatal("first ack missing from buffer")
			}
			select {
			case extra := <-ch:
				t.Fatalf("second ack delivered: %+v", extra)
			default:
			}
		} else {
			t.Fatal("expected Acked to accept the second write attempt")
		}
		// A different pid cannot ack the item.
		ch2 := r.Expect(sid, mid+"-2")
		if r.Acked(sid, pid+1, mid+"-2", a) {
			t.Fatal("foreign pid acked")
		}
		select {
		case <-ch2:
			t.Fatal("foreign ack delivered")
		default:
		}
		r.Settle(sid, mid)
		if r.Acked(sid, pid, mid, a) {
			t.Fatal("acked a settled item")
		}
	})
}

// TestRapidCompactionOwnershipAndExpiry models the compaction report state
// machine against an independent map: only the owning pid ends a report, and
// old reports are evicted on the next begin.
func TestRapidCompactionOwnershipAndExpiry(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		r := &PluginRegistry{}
		base := time.Unix(1_700_000_000, 0)
		type rep struct {
			pid     int
			started time.Time
		}
		want := map[string]rep{}
		for step := 0; step < rapid.IntRange(1, 80).Draw(t, "steps"); step++ {
			now := base.Add(time.Duration(step) * time.Minute)
			id := rapid.SampledFrom([]string{"a", "b", "c"}).Draw(t, "id")
			pid := rapid.IntRange(1, 20).Draw(t, "pid")
			switch rapid.IntRange(0, 2).Draw(t, "op") {
			case 0: // begin
				c := PluginCompaction{Pid: pid, Started: now}
				r.BeginCompaction(id, c, now)
				for k, v := range want {
					if now.Sub(v.started) >= PluginCompactionTTL {
						delete(want, k)
					}
				}
				want[id] = rep{pid: pid, started: now}
			case 1: // end with a random pid
				endPID := rapid.SampledFrom([]int{pid, pid + 1}).Draw(t, "endPID")
				r.EndCompaction(id, endPID)
				if cur, ok := want[id]; ok && cur.pid == endPID {
					delete(want, id)
				}
			case 2: // read
				got, ok := r.Compaction(id)
				cur, exists := want[id]
				if exists {
					if !ok || got.Pid != cur.pid {
						t.Fatalf("step %d compaction %s = %+v/%v want %+v", step, id, got, ok, cur)
					}
				} else if ok {
					t.Fatalf("step %d stale compaction %+v present", step, got)
				}
			}
		}
	})
}

// TestRapidHandOverDeliversOnce verifies a handed delivery is consumed exactly
// once by the waiting poll and the poll slot is cleared.
func TestRapidHandOverDeliversOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type virtualTB struct{ *testing.T }
		rapid.Check(virtualTB{t}, func(t *rapid.T) {
			r := &PluginRegistry{}
			const sid, pid = "s", 7
			now := time.Unix(1_700_000_000, 0)
			poll, _, _, _, _ := r.Polled(sid, pid, "", "", PluginCaps{}, false, false, PluginEffort{}, now)
			d := PluginDelivery{Messages: []PluginMessage{{ID: "m1"}}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if !r.HandOver(ctx, sid, pid, d, time.Second) {
				t.Fatal("HandOver rejected a waiting poll")
			}
			select {
			case got := <-poll:
				if len(got.Messages) != 1 || got.Messages[0].ID != "m1" {
					t.Fatalf("delivery %+v", got)
				}
			case <-time.After(time.Second):
				t.Fatal("poll did not receive the delivery")
			}
			if r.HandOver(ctx, sid, pid, d, 10*time.Millisecond) {
				t.Fatal("second HandOver succeeded without a waiting poll")
			}
		})
	})
}

func TestRapidClampPollWait(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var waitMS int64
		switch rapid.IntRange(0, 3).Draw(rt, "bucket") {
		case 0:
			waitMS = rapid.Int64Range(-1000, 30_000).Draw(rt, "small")
		case 1:
			waitMS = rapid.Int64().Draw(rt, "any")
		case 2:
			waitMS = rapid.SampledFrom([]int64{
				math.MinInt64, -1, 0, 1,
				pluginPollMost.Milliseconds(),
				pluginPollMost.Milliseconds() + 1,
				math.MaxInt64 / int64(time.Millisecond),
				math.MaxInt64/int64(time.Millisecond) + 1,
				18_446_744_073_710,
				math.MaxInt64,
			}).Draw(rt, "edge")
		case 3:
			// Explicitly target signed 64-bit multiplication wrap-around near 2^64 / 1e6.
			k := rapid.Int64Range(1, 500).Draw(rt, "k")
			offset := rapid.Int64Range(-5, 50_000).Draw(rt, "off")
			waitMS = k*(math.MaxInt64/int64(time.Millisecond)+1)*2 + offset
		}
		got := ClampPollWait(waitMS)
		if got <= 0 || got > pluginPollMost {
			rt.Fatalf("ClampPollWait(%d) = %v, out of (0, %v]", waitMS, got, pluginPollMost)
		}
		want := pluginPollMost
		if waitMS > 0 && waitMS <= pluginPollMost.Milliseconds() {
			want = time.Duration(waitMS) * time.Millisecond
		}
		if got != want {
			rt.Fatalf("ClampPollWait(%d) = %v, want %v", waitMS, got, want)
		}
	})
}

func TestRapidArgvHasPersonaHooks(t *testing.T) {
	base := filepath.Join(t.TempDir(), ".persona")
	other := filepath.Join(t.TempDir(), "other")
	same := func(a, b string) bool { return filepath.Clean(a) == filepath.Clean(b) }
	sep := string(filepath.Separator)

	managedHooks := []string{
		filepath.Join(base, "claude-hooks"),
		filepath.Join(base, "assistant-hooks"),
	}
	managedSettings := []string{
		filepath.Join(base, "claude-settings.json"),
		filepath.Join(base, "assistant-settings.json"),
		filepath.Join(base, "launcher-settings", "readonly-1.json"),
		filepath.Join(base, "launcher-settings", "readonly-2.json") + sep,
		filepath.Join(base, "launcher-settings") + sep + "." + sep + "readonly-3.json",
	}
	unmanagedVals := []string{
		"",
		"--",
		"--plugin-dir",
		"--settings",
		filepath.Join(other, "claude-hooks"),
		filepath.Join(other, "claude-settings.json"),
		filepath.Join(base, "launcher-settings", "custom.json"),
	}

	rapid.Check(t, func(rt *rapid.T) {
		args := []string{"claude"}
		want := false
		terminated := false
		steps := rapid.IntRange(0, 8).Draw(rt, "steps")
		for range steps {
			switch rapid.IntRange(0, 5).Draw(rt, "kind") {
			case 0: // --plugin-dir <val>
				isManaged := rapid.Bool().Draw(rt, "mHook")
				val := rapid.SampledFrom(unmanagedVals).Draw(rt, "uHook")
				if isManaged {
					val = rapid.SampledFrom(managedHooks).Draw(rt, "gHook")
				}
				if rapid.Bool().Draw(rt, "eq") {
					args = append(args, "--plugin-dir="+val)
				} else {
					args = append(args, "--plugin-dir", val)
				}
				if !terminated && isManaged {
					want = true
				}
			case 1: // --settings <val>
				isManaged := rapid.Bool().Draw(rt, "mSet")
				val := rapid.SampledFrom(unmanagedVals).Draw(rt, "uSet")
				if isManaged {
					val = rapid.SampledFrom(managedSettings).Draw(rt, "gSet")
				}
				if rapid.Bool().Draw(rt, "eq") {
					args = append(args, "--settings="+val)
				} else {
					args = append(args, "--settings", val)
				}
				if !terminated && isManaged {
					want = true
				}
			case 2: // unrelated flag/positional
				args = append(args, rapid.SampledFrom([]string{"--verbose", "-p", "prompt", filepath.Join(base, "claude-hooks"), filepath.Join(base, "claude-settings.json")}).Draw(rt, "pos"))
			case 3: // -- terminator
				args = append(args, "--")
				terminated = true
			case 4: // dangling flag at end
				if rapid.Bool().Draw(rt, "tail") {
					args = append(args, rapid.SampledFrom([]string{"--plugin-dir", "--settings"}).Draw(rt, "df"))
					steps = 0 // no more tokens after dangling flag
				}
			case 5: // pass managed value directly as positional
				args = append(args, rapid.SampledFrom(managedHooks).Draw(rt, "posHook"))
			}
			if steps == 0 {
				break
			}
		}
		if got := ArgvHasPersonaHooks(args, base, same); got != want {
			rt.Fatalf("ArgvHasPersonaHooks(%q) = %v, want %v", args, got, want)
		}
	})
}

func TestRapidSeenEmptyNeedleNeverMatches(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		body := rapid.String().Draw(rt, "body")
		var payload map[string]any
		switch rapid.IntRange(0, 2).Draw(rt, "kind") {
		case 0:
			payload = map[string]any{"type": "queue-operation", "operation": "enqueue", "content": body}
		case 1:
			payload = map[string]any{"type": "user", "origin": map[string]any{"kind": "peer", "body": body}}
		case 2:
			payload = map[string]any{
				"type":    "user",
				"message": map[string]any{"content": body},
				"origin":  map[string]any{"kind": "plugin", "name": pluginName, "asUser": true},
			}
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			rt.Fatal(err)
		}
		if lineSeen(raw, "") {
			rt.Fatalf("lineSeen matched empty needle on %s", raw)
		}
		if pluginLineSeen(raw, "") {
			rt.Fatalf("pluginLineSeen matched empty needle on %s", raw)
		}
	})
}
