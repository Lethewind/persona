package summarywriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	sw "github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

const testRecID = "00000000-0000-4000-8000-000000000001"

var fixedNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func seedMeeting(t *testing.T, st *fakeStore, id string, mutate func(map[string]any)) {
	t.Helper()
	start := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	meta := map[string]any{
		"id": id, "name": "发布评审", "title": "发布评审", "revision": float64(1),
		"started_at": start.Format(time.RFC3339Nano), "ended_at": start.Add(50 * time.Second).Format(time.RFC3339Nano),
		"duration": 50.0, "language": "zh-CN", "device": "phone", "complete": true,
		"segments": 5, "chars": 120, "kind": "meeting", "updated": fixedNow.Format(time.RFC3339Nano),
	}
	if mutate != nil {
		mutate(meta)
	}
	rawMeta, _ := json.MarshalIndent(meta, "", "  ")
	segs := []map[string]any{
		{"start": 0, "end": 10, "text": "大家好，今天评审导出", "n": 1},
		{"start": 10, "end": 20, "text": "Ada 说导出超过 4 MB 的条目会被丢掉", "n": 2},
		{"start": 20, "end": 30, "text": "那这一版先保留上限", "n": 3},
		{"start": 30, "end": 40, "text": "Bo 你周五前补上回归测试", "n": 4},
		{"start": 40, "end": 50, "text": "上限按条还是按录音算还没定", "n": 5},
	}
	rawSegs, _ := json.MarshalIndent(segs, "", "  ")
	if _, err := st.Commit(context.Background(), kbdoc.Commit{
		DomainID:     kbdoc.DomainID(id),
		BaseRevision: 0,
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')},
			{Kind: kbdoc.DocSegments, Content: append(rawSegs, '\n')},
		},
	}); err != nil {
		t.Fatalf("seed commit: %v", err)
	}
}

func newTestService(t *testing.T, st *fakeStore, model sw.ModelCompleter, notifier *fakeNotifier, opts ...sw.Option) *sw.Service {
	t.Helper()
	all := []sw.Option{sw.WithClock(func() time.Time { return fixedNow })}
	if notifier != nil {
		all = append(all, sw.WithNotifier(sw.Notifier{
			OnMinutesWritten:  notifier.onMinutesWritten,
			OnMinutesFailed:   notifier.onMinutesFailed,
			OnDayRecapWritten: notifier.onRecapWritten,
		}))
	}
	all = append(all, opts...)
	return sw.New(st, model, all...)
}

const validMinutesAnswer = `{
  "title": "发布评审",
  "where": "",
  "attendees": ["Ada", "Bo"],
  "headline": "评审导出上限并安排回归测试",
  "conclusions": [{"text": "这一版先保留 4 MB 上限", "line": 3}],
  "topics": [
    {"title": "导出上限", "group": "发布", "icon": "release",
     "points": [{"text": "超过 4 MB 的条目会被丢掉", "line": 2, "who": "Ada"}],
     "decisions": [{"text": "这一版先保留上限", "line": 3}]}
  ],
  "actions": [{"who": "Bo", "what": "补上回归测试", "by": "周五前", "due_date": "2026-11-13", "line": 4}],
  "open": [{"text": "上限按条还是按录音", "line": 5}],
  "debates": []
}`

func TestMinutesSinglePartEquivalence(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
	note := &fakeNotifier{}
	svc := newTestService(t, st, model, note)
	seedMeeting(t, st, testRecID, nil)

	n, err := svc.WriteMinutes(ctx, 5)
	if err != nil {
		t.Fatalf("WriteMinutes: %v", err)
	}
	if n != 1 {
		t.Fatalf("wrote %d minutes, want 1", n)
	}
	calls := model.Calls()
	if len(calls) != 1 {
		t.Fatalf("model calls = %d, want 1", len(calls))
	}
	if calls[0].Purpose != sw.PurposeMeetingMinutes {
		t.Fatalf("purpose = %q", calls[0].Purpose)
	}
	if !contains(calls[0].System, "你在为 档案主人 整理一场线下会议") {
		t.Fatalf("system prompt head mismatch:\n%s", calls[0].System[:120])
	}
	if !contains(calls[0].User, "[2] 14:00:10 Ada 说导出超过 4 MB") {
		t.Fatalf("user prompt missing numbered line:\n%s", calls[0].User)
	}
	raw := st.partBytes(kbdoc.DomainID(testRecID), kbdoc.DocMinutes)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["version"].(float64) != 1 || doc["title"] != "发布评审" {
		t.Fatalf("minutes doc head: %+v", doc)
	}
	if doc["markdown"] == "" {
		t.Fatal("markdown empty")
	}
	if !contains(doc["markdown"].(string), "补上回归测试") {
		t.Fatalf("markdown missing action:\n%s", doc["markdown"])
	}
	meta := st.meta(kbdoc.DomainID(testRecID))
	if meta["minutes_state"] != "ready" || meta["minutes_version"].(float64) != 1 {
		t.Fatalf("meta minutes state: %+v", meta)
	}
	if len(note.minutesWritten) != 1 {
		t.Fatalf("OnMinutesWritten events = %d", len(note.minutesWritten))
	}
}

func TestMinutesModelFailureConvergesFailed(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	// Two unusable then a third round hits the cap.
	model.setError(sw.PurposeMeetingMinutes, sw.ErrModelNoObject)
	model.setError(sw.PurposeMeetingMinutes, sw.ErrModelNoObject)
	model.setError(sw.PurposeMeetingMinutes, sw.ErrModelNoObject)
	note := &fakeNotifier{}
	svc := newTestService(t, st, model, note)
	seedMeeting(t, st, testRecID, nil)

	for i := 0; i < 3; i++ {
		if _, err := svc.WriteMinutes(ctx, 5); err != nil {
			t.Fatalf("round %d: %v", i+1, err)
		}
	}
	meta := st.meta(kbdoc.DomainID(testRecID))
	if meta["minutes_state"] != "failed" {
		t.Fatalf("state = %v, want failed", meta["minutes_state"])
	}
	if len(note.minutesFailed) != 1 {
		t.Fatalf("failed events = %d, want 1", len(note.minutesFailed))
	}
}

func TestMinutesModelOutageLeavesRecordPending(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.setError(sw.PurposeMeetingMinutes, sw.ErrModelPaused)
	model.setError(sw.PurposeMeetingMinutes, sw.ErrModelUnavailable)
	model.setError(sw.PurposeMeetingMinutes, sw.ErrModelPaused)
	model.setError(sw.PurposeMeetingMinutes, sw.ErrModelUnavailable)
	model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
	note := &fakeNotifier{}
	svc := newTestService(t, st, model, note)
	seedMeeting(t, st, testRecID, nil)

	for i := 0; i < 4; i++ {
		n, err := svc.WriteMinutes(ctx, 5)
		if err != nil {
			t.Fatalf("outage round %d: unexpected error %v", i+1, err)
		}
		if n != 0 {
			t.Fatalf("outage round %d: wrote %d, want 0", i+1, n)
		}
	}
	meta := st.meta(kbdoc.DomainID(testRecID))
	if fails, _ := meta["minutes_fails"].(float64); fails != 0 {
		t.Fatalf("minutes_fails = %v after outages, want 0", fails)
	}
	if meta["minutes_state"] == "failed" {
		t.Fatalf("minutes_state = failed after outages, want record to remain pending")
	}
	if len(note.minutesFailed) != 0 {
		t.Fatalf("failed events = %d after outages, want 0", len(note.minutesFailed))
	}

	// Once the outage clears, the next round generates minutes normally.
	n, err := svc.WriteMinutes(ctx, 5)
	if err != nil || n != 1 {
		t.Fatalf("recovery round: n=%d err=%v, want n=1 err=nil", n, err)
	}
	if got := st.meta(kbdoc.DomainID(testRecID))["minutes_state"]; got != "ready" {
		t.Fatalf("state after recovery = %v, want ready", got)
	}
}

func TestMinutesCanceledContextLeavesFailureCountUntouched(t *testing.T) {
	st := newFakeStore()
	model := newFakeModel()
	model.setError(sw.PurposeMeetingMinutes, context.Canceled)
	svc := newTestService(t, st, model, nil)
	seedMeeting(t, st, testRecID, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.AskMinutes(ctx, testRecID); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled AskMinutes: want context.Canceled, got %v", err)
	}
	if fails, _ := st.meta(kbdoc.DomainID(testRecID))["minutes_fails"].(float64); fails != 0 {
		t.Fatalf("minutes_fails = %v after cancellation, want 0", fails)
	}
}

func TestMinutesTimeoutBackoffSkipsDue(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.setError(sw.PurposeMeetingMinutes, sw.ErrModelTimeout)
	svc := newTestService(t, st, model, nil)
	seedMeeting(t, st, testRecID, nil)
	if _, err := svc.WriteMinutes(ctx, 5); err != nil {
		t.Fatal(err)
	}
	meta := st.meta(kbdoc.DomainID(testRecID))
	if meta["minutes_timeouts"].(float64) != 1 || meta["minutes_state"] != "pending" {
		t.Fatalf("after timeout: %+v", meta)
	}
	// The retry-at is in the future relative to fixedNow, so the record is not due.
	callsBefore := len(model.Calls())
	if _, err := svc.WriteMinutes(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if len(model.Calls()) != callsBefore {
		t.Fatal("backoff must skip the record")
	}
}

func TestSetMinutesTodosVersionGuard(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
	svc := newTestService(t, st, model, nil)
	seedMeeting(t, st, testRecID, nil)
	if _, err := svc.WriteMinutes(ctx, 1); err != nil {
		t.Fatal(err)
	}
	// Wrong version without byTask -> stale error.
	if _, err := svc.SetMinutesTodos(ctx, testRecID, 99, map[string]string{"a1": "todo-1"}, nil); !errors.Is(err, sw.ErrMinutesStale) {
		t.Fatalf("want ErrMinutesStale, got %v", err)
	}
	doc, err := svc.SetMinutesTodos(ctx, testRecID, 1, map[string]string{"a1": "todo-42"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Actions) != 1 || doc.Actions[0].TodoID != "todo-42" {
		t.Fatalf("todo not set: %+v", doc.Actions)
	}
	raw := st.partBytes(kbdoc.DomainID(testRecID), kbdoc.DocMinutes)
	if !contains(string(raw), "todo-42") {
		t.Fatal("todo id not persisted")
	}
}

func TestSilentRefreshDoesNotNotify(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.defaultForPurpose[sw.PurposeMeetingMinutes] = validMinutesAnswer
	note := &fakeNotifier{}
	svc := newTestService(t, st, model, note)
	seedMeeting(t, st, testRecID, nil)

	if _, err := svc.AskMinutes(ctx, testRecID); err != nil {
		t.Fatal(err)
	}
	if len(note.minutesWritten) != 1 {
		t.Fatalf("manual ask should notify once, got %d", len(note.minutesWritten))
	}
	// A photo/material-triggered silent regeneration must not push again.
	if _, err := svc.AskMinutesSilent(ctx, testRecID, true); err != nil {
		t.Fatal(err)
	}
	if len(note.minutesWritten) != 1 {
		t.Fatalf("silent refresh must not notify, events=%d", len(note.minutesWritten))
	}
	// Non-silent silent=false is a manual ask and notifies.
	if _, err := svc.AskMinutesSilent(ctx, testRecID, false); err != nil {
		t.Fatal(err)
	}
	if len(note.minutesWritten) != 2 {
		t.Fatalf("explicit non-silent ask should notify, events=%d", len(note.minutesWritten))
	}
}

func TestAskMinutesSilentGuardsAndNonSilentPreservation(t *testing.T) {
	t.Run("rejects day recording without mutating meta", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		svc := newTestService(t, st, model, &fakeNotifier{})
		const dayID = "00000000-0000-4000-8000-000000000071"
		seedEnglishDay(t, st, dayID, 1, []map[string]any{
			{"start": 0, "end": 60, "text": "hello day", "n": 1},
		})
		revBefore := st.revision(kbdoc.DomainID(dayID))

		_, err := svc.AskMinutesSilent(ctx, dayID, true)
		if err == nil {
			t.Fatal("AskMinutesSilent on day recording succeeded, want error")
		}
		if gotRev := st.revision(kbdoc.DomainID(dayID)); gotRev != revBefore {
			t.Fatalf("AskMinutesSilent on day recording mutated meta revision %d -> %d", revBefore, gotRev)
		}
		meta := st.meta(kbdoc.DomainID(dayID))
		if state, _ := meta["minutes_state"].(string); state != "" {
			t.Fatalf("day minutes_state mutated to %q, want empty", state)
		}
	})

	t.Run("returns ErrTranscriptExpired for trimmed recording without mutating meta", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		svc := newTestService(t, st, model, &fakeNotifier{})
		const recID = "00000000-0000-4000-8000-000000000072"
		seedMeeting(t, st, recID, func(m map[string]any) {
			m["trimmed_at"] = fixedNow.Add(24 * time.Hour).Format(time.RFC3339Nano)
		})
		revBefore := st.revision(kbdoc.DomainID(recID))

		_, err := svc.AskMinutesSilent(ctx, recID, true)
		if !errors.Is(err, sw.ErrTranscriptExpired) {
			t.Fatalf("AskMinutesSilent on trimmed recording err = %v, want ErrTranscriptExpired", err)
		}
		if gotRev := st.revision(kbdoc.DomainID(recID)); gotRev != revBefore {
			t.Fatalf("AskMinutesSilent on trimmed recording mutated meta revision %d -> %d", revBefore, gotRev)
		}
	})

	t.Run("does not downgrade an already-pending non-silent request", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		model.defaultForPurpose[sw.PurposeMeetingMinutes] = validMinutesAnswer
		note := &fakeNotifier{}
		svc := newTestService(t, st, model, note)
		const recID = "00000000-0000-4000-8000-000000000073"
		seedMeeting(t, st, recID, func(m map[string]any) {
			m["minutes_asked"] = true
			m["minutes_asks"] = float64(1)
			m["minutes_quiet"] = float64(0)
			m["minutes_state"] = "pending"
		})

		res, err := svc.AskMinutesSilent(ctx, recID, true)
		if err != nil {
			t.Fatalf("AskMinutesSilent: %v", err)
		}
		if res.Quiet {
			t.Fatalf("res.Quiet = true, want false when a non-silent ask was already pending")
		}
		if len(note.minutesWritten) != 1 {
			t.Fatalf("OnMinutesWritten calls = %d, want 1", len(note.minutesWritten))
		}
	})

	t.Run("does not suppress notification when manual ask arrives mid-generation", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		const recID = "00000000-0000-4000-8000-000000000074"
		seedMeeting(t, st, recID, func(m map[string]any) {
			m["minutes_state"] = "ready"
			m["minutes_rev"] = float64(1)
			m["minutes_version"] = float64(1)
		})
		hook := minutesHookModel{fn: func(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
			// Simulate a concurrent manual AskMinutes bumping minutes_asks while
			// the silent refresh's model call is in flight.
			did := kbdoc.DomainID(recID)
			meta := st.meta(did)
			meta["minutes_asked"] = true
			meta["minutes_asks"] = meta["minutes_asks"].(float64) + 1
			raw, err := json.MarshalIndent(meta, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Commit(ctx, kbdoc.Commit{
				DomainID:     did,
				BaseRevision: st.revision(did),
				Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(raw, '\n')}},
			}); err != nil {
				t.Fatal(err)
			}
			return []byte(validMinutesAnswer), nil
		}}
		note := &fakeNotifier{}
		svc := sw.New(st, hook,
			sw.WithClock(func() time.Time { return fixedNow }),
			sw.WithNotifier(sw.Notifier{OnMinutesWritten: note.onMinutesWritten}),
		)

		res, err := svc.AskMinutesSilent(ctx, recID, true)
		if err != nil {
			t.Fatalf("AskMinutesSilent: %v", err)
		}
		if res.Quiet {
			t.Fatalf("res.Quiet = true, want false after concurrent manual ask")
		}
		if len(note.minutesWritten) != 1 {
			t.Fatalf("OnMinutesWritten calls = %d, want 1", len(note.minutesWritten))
		}
	})

	t.Run("aborts commit if retention trims recording mid-generation", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		const recID = "00000000-0000-4000-8000-000000000075"
		seedMeeting(t, st, recID, nil)
		hook := minutesHookModel{fn: func(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
			did := kbdoc.DomainID(recID)
			meta := st.meta(did)
			meta["trimmed_at"] = fixedNow.Add(24 * time.Hour).Format(time.RFC3339Nano)
			raw, err := json.MarshalIndent(meta, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Commit(ctx, kbdoc.Commit{
				DomainID:     did,
				BaseRevision: st.revision(did),
				Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(raw, '\n')}},
			}); err != nil {
				t.Fatal(err)
			}
			return []byte(validMinutesAnswer), nil
		}}
		svc := sw.New(st, hook, sw.WithClock(func() time.Time { return fixedNow }))

		_, err := svc.AskMinutes(ctx, recID)
		if !errors.Is(err, sw.ErrTranscriptExpired) {
			t.Fatalf("AskMinutes after mid-flight trim err = %v, want ErrTranscriptExpired", err)
		}
		if got := st.partBytes(kbdoc.DomainID(recID), kbdoc.DocMinutes); len(got) != 0 {
			t.Fatalf("minutes.json written after mid-flight trim: %s", string(got))
		}
	})

	t.Run("preserves push expectation when first automatic generation is pending", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			id    string
			state string
		}{
			{name: "pending with zero counters", id: "00000000-0000-4000-8000-000000000076", state: "pending"},
			{name: "unplanned first generation", id: "00000000-0000-4000-8000-000000000077", state: ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := context.Background()
				st := newFakeStore()
				model := newFakeModel()
				model.defaultForPurpose[sw.PurposeMeetingMinutes] = validMinutesAnswer
				note := &fakeNotifier{}
				svc := newTestService(t, st, model, note)
				seedMeeting(t, st, tc.id, func(m map[string]any) {
					if tc.state != "" {
						m["minutes_state"] = tc.state
					}
					m["minutes_asks"] = float64(0)
					m["minutes_quiet"] = float64(0)
				})

				res, err := svc.AskMinutesSilent(ctx, tc.id, true)
				if err != nil {
					t.Fatalf("AskMinutesSilent: %v", err)
				}
				if res.Quiet {
					t.Fatalf("res.Quiet = true, want false when first automatic generation is pending")
				}
				if len(note.minutesWritten) != 1 {
					t.Fatalf("OnMinutesWritten calls = %d, want 1", len(note.minutesWritten))
				}
			})
		}
	})

	t.Run("overlapping quiet refreshes stay silent regardless of commit order", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			id          string
			secondFirst bool
		}{
			{name: "first-armed commits first", id: "00000000-0000-4000-8000-000000000078", secondFirst: false},
			{name: "second-armed commits first", id: "00000000-0000-4000-8000-000000000079", secondFirst: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := context.Background()
				st := newFakeStore()
				seedMeeting(t, st, tc.id, func(m map[string]any) {
					m["minutes_state"] = "ready"
					m["minutes_rev"] = float64(1)
					m["minutes_version"] = float64(1)
					m["minutes_asks"] = float64(1)
				})

				var callSeq atomic.Int32
				aInModel := make(chan struct{})
				bInModel := make(chan struct{})
				releaseA := make(chan struct{})
				releaseB := make(chan struct{})

				hook := minutesHookModel{fn: func(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
					switch callSeq.Add(1) {
					case 1:
						close(aInModel)
						<-releaseA
					case 2:
						close(bInModel)
						<-releaseB
					}
					return []byte(validMinutesAnswer), nil
				}}
				note := &fakeNotifier{}
				svc := sw.New(st, hook,
					sw.WithClock(func() time.Time { return fixedNow }),
					sw.WithNotifier(sw.Notifier{OnMinutesWritten: note.onMinutesWritten}),
				)

				type outcome struct {
					res *sw.MinutesResult
					err error
				}
				resA := make(chan outcome, 1)
				resB := make(chan outcome, 1)

				go func() {
					res, err := svc.AskMinutesSilent(ctx, tc.id, true)
					resA <- outcome{res, err}
				}()
				<-aInModel

				go func() {
					res, err := svc.AskMinutesSilent(ctx, tc.id, true)
					resB <- outcome{res, err}
				}()
				<-bInModel

				var outA, outB outcome
				if tc.secondFirst {
					close(releaseB)
					outB = <-resB
					close(releaseA)
					outA = <-resA
				} else {
					close(releaseA)
					outA = <-resA
					close(releaseB)
					outB = <-resB
				}

				if outA.err != nil {
					t.Fatalf("first silent refresh err = %v", outA.err)
				}
				if outB.err != nil {
					t.Fatalf("second silent refresh err = %v", outB.err)
				}
				if !outA.res.Quiet || !outB.res.Quiet {
					t.Fatalf("Quiet flags = (%v, %v), want (true, true)", outA.res.Quiet, outB.res.Quiet)
				}
				if len(note.minutesWritten) != 0 {
					t.Fatalf("OnMinutesWritten calls = %d, want 0 for overlapping quiet refreshes", len(note.minutesWritten))
				}
				if quiet, _ := st.meta(kbdoc.DomainID(tc.id))["minutes_quiet"].(float64); quiet != 0 {
					t.Fatalf("minutes_quiet after both settled = %v, want 0", quiet)
				}
			})
		}
	})
}

// TestMinutesSpeakerChangeReRender verifies a speaker relabel on the segments
// is read by a fresh generation's prompt and the minutes version advances.
func TestMinutesSpeakerChangeReRender(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.defaultForPurpose[sw.PurposeMeetingMinutes] = validMinutesAnswer
	svc := newTestService(t, st, model, nil)
	seedMeeting(t, st, testRecID, nil)
	if _, err := svc.AskMinutes(ctx, testRecID); err != nil {
		t.Fatal(err)
	}
	callsAfterFirst := len(model.Calls())

	// Relabel line 2's speaker from empty to s2 and re-run.
	segs := []map[string]any{
		{"start": 0, "end": 10, "text": "大家好，今天评审导出", "n": 1},
		{"start": 10, "end": 20, "text": "Ada 说导出超过 4 MB 的条目会被丢掉", "n": 2, "speaker": "s2"},
		{"start": 20, "end": 30, "text": "那这一版先保留上限", "n": 3},
		{"start": 30, "end": 40, "text": "Bo 你周五前补上回归测试", "n": 4},
		{"start": 40, "end": 50, "text": "上限按条还是按录音算还没定", "n": 5},
	}
	raw, _ := json.MarshalIndent(segs, "", "  ")
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID: kbdoc.DomainID(testRecID), BaseRevision: st.revision(kbdoc.DomainID(testRecID)),
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: append(raw, '\n')}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AskMinutes(ctx, testRecID); err != nil {
		t.Fatal(err)
	}
	calls := model.Calls()
	if len(calls) <= callsAfterFirst {
		t.Fatal("second generation did not call the model")
	}
	lastUser := calls[len(calls)-1].User
	if !contains(lastUser, "〔S2〕") {
		t.Fatalf("re-rendered prompt missing speaker tag:\n%s", lastUser)
	}
	meta := st.meta(kbdoc.DomainID(testRecID))
	if meta["minutes_version"].(float64) != 2 {
		t.Fatalf("minutes version = %v, want 2", meta["minutes_version"])
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
