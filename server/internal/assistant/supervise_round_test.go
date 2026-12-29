//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/task/background"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The background supervisor's rounds start clean (#7315, supervise_round.go). i18n-ignore: the supervision message's
// own words (prompts/assistant/supervise.md); an entry names its signal, the rules for it being the static supervision
// instructions (supervision_instructions.go).
const (
	roundHeader = "这一轮通常从干净的上下文开始"
	roundIdle   = "signal=" + sigIdle
	roundReview = "signal=" + sigReview
)

// newRoundService adds an in-memory store for archiving retired supervisors.
func newRoundService(t *testing.T) (*Service, *fakeHub, Todo, Store) {
	t.Helper()
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, f, todo := newBackgroundServiceOn(t, st)
	return s, f, todo, st
}

// roundAnswers has the fake node answer each round's assistant.send with answer.
func roundAnswers(f *fakeHub, answer map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.assistantAnswer = func(a map[string]any) map[string]any {
		if a[superviseRoundParam] == true {
			return answer
		}
		return nil
	}
}

// outgrownOf is why background supervisor id is to be replaced ("" when it is not).
func outgrownOf(s *Service, id string) string {
	return s.background.Outgrown(id)
}

// By default each supervision message to the background supervisor is a round: rendered Fresh (the header, the
// marker) and sent with supervise_round. Its start is not, and neither is anything to the main
// conversation or a leader, nor another kind of message to the background supervisor. The task's last review comes
// along in the next round.
func TestBackgroundRoundStartsFresh(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	ctx := context.Background()
	failSupervisionIf(t, backgroundKeepsContext(s.settings(ctx)), "the background supervisor keeps its context by default")
	completeBackgroundWork(s, f, "做完了，PR https://github.com/o/r/pull/7 已合并")
	bg := withBackgroundBG1(t, s, f)
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigReview, Key: "legacy-review"})
	waitFor(t, "the background supervisor's round", func() bool { return len(f.noticesTo(bg)) == 1 })
	send := assistantSendsTo(f, bg)[0]
	text, _ := send["text"].(string)
	failSupervisionIf(t, send[superviseRoundParam] != true || !prompts.IsSuperviseRound(text) || !strings.Contains(text, roundHeader), "the round: %v\n%s", send[superviseRoundParam], text)
	failSupervisionIf(t, !strings.Contains(text, roundReview) || strings.Contains(text, roundIdle) || strings.Contains(text, "怎么处理") || strings.Contains(text, "上次结论（"), "a review's round names another signal, carries rules, or a review it never had:\n%s", text)
	for _, a := range conversationStarts(f) {
		_, set := a[superviseRoundParam]
		failSupervisionIf(t, set, "its start is a round: %v", a)
	}

	f.mu.Lock()
	f.known["lead1"] = true
	f.mu.Unlock()
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
	for _, to := range []string{"conv1", "lead1"} {
		requireSupervisionOK(t, s.deliverRelay(ctx, "server", to, relayMsg{From: superviseTool, Tool: superviseTool, Text: text, At: time.Now().UTC()}))
		a := lastSendTo(f, to)
		failSupervisionIf(t, a == nil || a[superviseRoundParam] != nil, "a marked message to %s: %v", to, a)
	}
	requireSupervisionOK(t, s.deliverRelay(ctx, "server", bg, relayMsg{From: "conv1", Tool: "conversation_send", Text: text, At: time.Now().UTC()}))
	a := lastSendTo(f, bg)
	failSupervisionIf(t, a[superviseRoundParam] != nil, "another conversation's message is a round: %v", a)

	// Sent back for rework: the next round says so, though it does not see the round that did it.
	_, err := runJSON(t, s, bg, "task_review", map[string]any{"todo_id": todo.ID, "verdict": "rework", "note": "补深色截图"})
	requireSupervisionOK(t, err)
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "after-rework", Detail: "改到一半"})
	waitFor(t, "the next round", func() bool { return len(f.noticesTo(bg)) == 3 })
	next := f.noticesTo(bg)[2]
	at := time.Now().In(s.location(ctx)).Format("01-02")
	failSupervisionIf(t, !strings.Contains(next, "上次结论（"+at) || !strings.Contains(next, "）：rework，补深色截图") || !strings.Contains(next, roundIdle) || strings.Contains(next, roundReview), "the next round:\n%s", next)
}

func completeBackgroundWork(s *Service, f *fakeHub, text string) {
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, text, 0)
}

func omitRoundItems(f *fakeHub, omit bool) {
	f.mu.Lock()
	f.omitSentItems = omit
	f.mu.Unlock()
}

func roundMessage(signals ...superviseSignal) relayMsg {
	msg := digestRelayMsg(signals, time.Now())
	var entries []prompts.SuperviseEntry
	for _, g := range signals {
		entries = append(entries, prompts.SuperviseEntry{ID: g.Todo, Title: "Check progress", Kind: g.Kind})
	}
	msg.Text = prompts.RenderSupervise(prompts.Supervise{Background: true, Fresh: true, Entries: entries})
	return msg
}

func closeRound(f *fakeHub, id string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	end := turnDurationItem()
	end.TS = at
	f.sentItems[id] = append(f.sentItems[id], proto.Item{Role: "assistant", Kind: proto.KindText, TS: at, Text: "Routine check complete."}, end)
}

func checkSupervisionIf(t testing.TB, failed bool, format string, args ...any) {
	t.Helper()
	if failed {
		t.Errorf(format, args...)
	}
}

func checkLeases(t *testing.T, s *Service, bg string, active, parked int) {
	t.Helper()
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	checkSupervisionIf(t, len(b.activeHolds[bg]) != active || len(b.pendingHolds[bg]) != parked || (active > 0) != b.holds[bg].active(time.Now()), "active=%v parked=%v aggregate=%v, want %d/%d", b.activeHolds[bg], b.pendingHolds[bg], b.holds[bg], active, parked)
}

func TestBackgroundRoundSettlement(t *testing.T) {
	for _, tc := range []struct{ name, first, owner string }{
		{"late-fork", "old", "fork"}, {"queued-fork", "old", "fork"}, {"back-to-base", "old", "bg1"},
		{"base-to-fork", "bg1", "fork"}, {"idle-recheck", "fork", "bg1"}, {"same-session", "bg1", "bg1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, bg, signal := setupAllStoppedBackground(t)
			ctx := t.Context()
			send := func(step int, owner string, queued bool) string {
				omitRoundItems(f, queued)
				roundAnswers(f, map[string]any{"session_id": owner, "context": "fresh", "queued": queued, "queued_durable": queued})
				msg := roundMessage(signal(step))
				requireSupervisionOK(t, s.tryDirectRelay(ctx, "server", bg, &msg))
				return msg.OnceID
			}
			send(1, tc.first, false)
			closeRound(f, tc.first, time.Now())
			queued := tc.name == "queued-fork"
			var next string
			if tc.name == "idle-recheck" || tc.first == tc.owner {
				f.listSession("server", tc.first)
				if tc.name == "idle-recheck" {
					f.mu.Lock()
					f.beforeSessionGet = func() { next = send(2, tc.owner, false) }
					f.mu.Unlock()
				}
				s.applyBackgroundBreaker(ctx, s.settings(ctx), bg, signal(3), time.Now())
				if tc.first == tc.owner {
					checkLeases(t, s, bg, 0, 0)
				}
			}
			if next == "" {
				next = send(2, tc.owner, queued)
			}
			failSupervisionIf(t, !s.isBackgroundSession(ctx, tc.first), "lost trust")
			// A first enters after B was confirmed. No saved context from A.
			s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: tc.first})
			checkBackgroundRound(t, s, todo.ID, 2, false, 1)
			if queued {
				checkLeases(t, s, bg, 0, 1)
				f.mu.Lock()
				defer f.mu.Unlock()
				failSupervisionIf(t, len(f.sentItems[tc.owner]) != 0, "queue receipt wrote a transcript")
				return
			}
			checkLeases(t, s, bg, 1, 0)
			b := &s.supervise
			b.mu.Lock()
			hold := b.holds[bg]
			b.mu.Unlock()
			failSupervisionIf(t, hold.RelayID != next || !s.supervising(bg), "second lease: %+v", hold)
			s.rememberLegacyBackground(bg, []superviseSignal{{Todo: todo.ID, Kind: sigReview, To: bg}})
			args := reviewRaw(t, todo.ID, map[string]any{"change": "Check progress", "why": "Review evidence"})
			res := s.Tool(ctx, ToolCall{MachineID: "server", SessionID: tc.owner, Name: "task_scope", Arguments: args})
			failSupervisionIf(t, res.IsError, "task_scope: %v", res)
			checkBackgroundRound(t, s, todo.ID, 2, true, 0)
			closeRound(f, tc.owner, time.Now())
			s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: tc.owner})
			checkBackgroundRound(t, s, todo.ID, 0, false, 0)
			checkLeases(t, s, bg, 0, 0)
		})
	}
}

func TestBackgroundRoundDelivery(t *testing.T) {
	for _, mode := range []string{"running", "interrupted", "before-reply", "write-failure", "crash", "crash-in-send", "crash-in-queue", "fork-retire-gap", "fork-confirm-gap", "orphan-read-retry", "ordinary", "release", "install"} {
		t.Run(mode, func(t *testing.T) {
			s, f, todo, bg, signal := setupAllStoppedBackground(t)
			ctx, msg := t.Context(), roundMessage(signal(1))
			ref := SessionRef{MachineID: "server", SessionID: "fork"}
			roundAnswers(f, map[string]any{"session_id": ref.SessionID, "context": "fresh"})
			if mode == "running" || mode == "interrupted" {
				requireSupervisionOK(t, s.tryDirectRelay(ctx, "server", bg, &msg))
				roundAnswers(f, map[string]any{"session_id": ref.SessionID, "queued": true, "queued_durable": true})
				omitRoundItems(f, true)
				next := roundMessage(signal(2))
				requireSupervisionOK(t, s.tryDirectRelay(ctx, "server", bg, &next))
				checkBackgroundRound(t, s, todo.ID, 1, false, 0)
				checkLeases(t, s, bg, 1, 1)
				if mode == "interrupted" {
					row := proto.Session{MachineID: "server", SessionID: ref.SessionID, Status: proto.StatusWorking, Assistant: true}
					s.setSessions("server", []proto.Session{row})
					f.mu.Lock()
					f.sentItems[ref.SessionID] = append(f.sentItems[ref.SessionID], proto.Item{Kind: proto.KindNotice, ID: "stop", TS: time.Now(), Text: transcript.InterruptedNotice})
					f.mu.Unlock()
					row.Status = proto.StatusInterrupted
					s.setSessions("server", []proto.Session{row})
					checkLeases(t, restartRound(t, s, f), bg, 0, 1)
					checkBackgroundRound(t, s, todo.ID, 2, false, 0)
				} else {
					closeRound(f, ref.SessionID, time.Now())
					s.TurnEnded(ctx, ref)
					checkBackgroundRound(t, s, todo.ID, 2, false, 1)
				}
				checkLeases(t, s, bg, 0, 1)
				putRoundInput(f, ref.SessionID, lastSendTo(f, bg)["text"].(string))
				closeRound(f, ref.SessionID, time.Now())
				s.TurnEnded(ctx, ref)
				if mode == "running" {
					checkBackgroundRound(t, s, todo.ID, 0, false, 2)
				} else {
					checkBackgroundRound(t, s, todo.ID, 0, false, 1)
				}
				checkLeases(t, s, bg, 0, 0)
				return
			}
			snapshotGap := mode == "fork-retire-gap" || mode == "fork-confirm-gap"
			inQueue := mode == "crash-in-queue" || snapshotGap
			if mode == "before-reply" || mode == "crash-in-send" || inQueue {
				var disk *memStore
				f.beforeNodeCall(DeviceAssistantSend, func(_ context.Context, call DeviceCall) error {
					var sent map[string]any
					requireSupervisionOK(t, json.Unmarshal(call.Params, &sent))
					omitRoundItems(f, true)
					putRoundInput(f, ref.SessionID, sent["text"].(string))
					closeRound(f, ref.SessionID, time.Now())
					failSupervisionIf(t, s.isBackgroundSession(ctx, ref.SessionID), "fork registered before reply")
					if mode != "before-reply" {
						disk = memStoreOf(s.store().(planUpdateStore).RawPrefix(""))
						return nil
					}
					s.TurnEnded(ctx, ref)
					checkLeases(t, s, bg, 1, 0)
					return nil
				})
				row := proto.Session{MachineID: "server", SessionID: bg, Assistant: true, Status: proto.StatusIdle}
				if inQueue {
					_, err := s.queueRelayDurable(bg, msg)
					requireSupervisionOK(t, err)
					head := savedRelay(t, s.store().(planUpdateStore).memStore, bg)
					_, _, err = s.tryQueuedRelay(ctx, "server", bg, &head)
					requireSupervisionOK(t, err)
				} else {
					requireSupervisionOK(t, s.tryDirectRelay(ctx, "server", bg, &msg))
				}
				if mode != "before-reply" {
					snapshot := &roundFault{planUpdateStore: planUpdateStore{&planMemStore{memStore: disk}}, mode: mode}
					recovered := newServiceOn(t, f, snapshot)
					checkLeases(t, recovered, bg, 1, 0)
					if inQueue {
						failSupervisionIf(t, disk == nil || recovered.queuedFor(bg) != 1, "lost durable head")
						recovered.noteStopped("server", ref.SessionID, msg.At)
						recovered.TurnEnded(ctx, SessionRef{MachineID: "other", SessionID: ref.SessionID})
						checkLeases(t, recovered, bg, 1, 0)
					}
					recovered.TurnEnded(ctx, ref)
					if inQueue {
						drainRelayTest(t, recovered, row)
						_, ended := recovered.stopFor("server", ref.SessionID, msg.At)
						failSupervisionIf(t, !ended, "recovered end still waiting")
						failSupervisionIf(t, recovered.queuedFor(bg) != 0 || len(assistantSendsTo(f, bg)) != 1, "recovery queued=%d sends=%d", recovered.queuedFor(bg), len(assistantSendsTo(f, bg)))
					}
					checkLeases(t, recovered, bg, 0, 0)
					checkLeases(t, restartRound(t, recovered, f), bg, 0, 0)
					if snapshotGap {
						cut := snapshot.cut.Load()
						failSupervisionIf(t, cut == nil, "missing pre-retirement snapshot")
						again := newServiceOn(t, f, cut)
						checkSupervisionQueue(t, again, bg, 1)
						drainRelayTest(t, again, row)
						checkSupervisionQueue(t, again, bg, 0)
						checkLeases(t, again, bg, 0, 0)
						checkLeases(t, restartRound(t, again, f), bg, 0, 0)
						failSupervisionIf(t, len(assistantSendsTo(f, bg)) != 1, "fork replayed")
					}
					return
				}
				checkLeases(t, s, bg, 0, 0)
				checkBackgroundRound(t, s, todo.ID, 0, false, 1)
				s.TurnEnded(ctx, ref)
				checkBackgroundRound(t, s, todo.ID, 0, false, 1)
				return
			}
			msg.OnceID, msg.TriedAt = relayMsgID(bg, msg), time.Now()
			res, fresh, err := s.sendRelay(ctx, "server", bg, msg)
			requireSupervisionOK(t, err)
			if mode == "orphan-read-retry" {
				st := &roundFault{planUpdateStore: s.store().(planUpdateStore), readKey: relayKey}
				s = newServiceOn(t, f, st)
				failSupervisionIf(t, !st.failed.Load(), "missing first read failure")
				s.noteStopped("server", ref.SessionID, msg.At)
				closeRound(f, ref.SessionID, time.Now())
				s.TurnEnded(ctx, ref)
				s.expireSupervisionHolds(ctx, time.Now())
				_, ended := s.stopFor("server", ref.SessionID, msg.At)
				failSupervisionIf(t, !ended, "orphan waiter still pending")
				checkLeases(t, s, bg, 0, 0)
				checkLeases(t, restartRound(t, s, f), bg, 0, 0)
				return
			}
			if mode == "crash" {
				closeRound(f, ref.SessionID, time.Now())
				checkLeases(t, restartRound(t, s, f), bg, 0, 0)
				return
			}
			if mode == "write-failure" {
				store := s.store().(planUpdateStore)
				store.FailPuts(errors.New("confirmation write failed"))
				ok, wait := s.confirmSupervisionRelay(ctx, "server", bg, &msg, res, fresh, false)
				store.FailPuts(nil)
				checkSupervisionIf(t, ok || wait <= 0, "failed confirmation reported success=%v wait=%v", ok, wait)
				s = restartRound(t, s, f)
				checkLeases(t, s, bg, 1, 0)
				s.TurnEnded(ctx, ref)
				checkLeases(t, s, bg, 1, 0)
				closeRound(f, ref.SessionID, time.Now())
				s.TurnEnded(ctx, ref)
				checkLeases(t, s, bg, 0, 0)
				checkLeases(t, restartRound(t, s, f), bg, 0, 0)
				return
			}
			// A normal turn closes the Stop record even while dispatch is pending.
			if mode == "ordinary" {
				putRoundInput(f, ref.SessionID, "Show the result.")
				closeRound(f, ref.SessionID, time.Now())
			}
			s.noteStopped("server", ref.SessionID, msg.At)
			s.TurnEnded(ctx, ref)
			checkLeases(t, s, bg, 1, 0)
			if mode != "ordinary" {
				_, ended := s.stopFor("server", ref.SessionID, msg.At)
				failSupervisionIf(t, ended, "missing evidence bypassed receipt")
				b := &s.supervise
				b.mu.Lock()
				for at, h := range b.activeHolds[bg] {
					h.At = at.Add(-2 * superviseHoldMax)
					b.activeHolds[bg][at] = h
				}
				b.mu.Unlock()
				if mode == "release" {
					requireSupervisionOK(t, s.releasePushes(ctx, bg))
				} else {
					next := roundMessage(signal(2))
					requireSupervisionOK(t, s.tryDirectRelay(ctx, "server", bg, &next))
				}
			}
			_, ended := s.stopFor("server", ref.SessionID, msg.At)
			failSupervisionIf(t, !ended, "turn end still waiting after %s", mode)
		})
	}
}

func forkPages(t *testing.T, f *fakeHub, owner string, paged bool, text func() string) *atomic.Int32 {
	var reads atomic.Int32
	f.answerNode(DeviceSessionItems, func(machine string, raw json.RawMessage) (any, error) {
		var args map[string]any
		_ = json.Unmarshal(raw, &args)
		if args["limit"] == nil {
			return historyPage{}, nil
		}
		if machine != "server" || args["session_id"] != owner {
			t.Errorf("recovery read %s %s", machine, raw)
			return historyPage{}, nil
		}
		read := reads.Add(1)
		before, _ := args["before_seq"].(float64)
		checkSupervisionIf(t, paged && (read == 11 && before != 0 || read == 12 && before != 2), "resume read %d before %v, want tail then page eleven", read, before)
		seq := 1
		if paged {
			seq = cmp.Or(int(before), 12) - 1
		}
		item := proto.Item{Seq: seq, TS: time.Now(), Role: "assistant", Kind: proto.KindText}
		more := seq > 1
		if seq == 1 {
			item.Role, item.Text = "user", text()
		}
		return historyPage{Items: []proto.Item{item}, HasMore: &more}, nil
	})
	return &reads
}

type roundFault struct {
	planUpdateStore
	mode    string
	readKey string
	cut     atomic.Pointer[memStore]
	queued  atomic.Bool
	failed  atomic.Bool
	writes  atomic.Int32
}

func (st *roundFault) Setting(ctx context.Context, key string, out any) (bool, error) {
	if st.readKey != "" && key == st.readKey && st.failed.CompareAndSwap(false, true) {
		return false, errors.New("setting unavailable")
	}
	return st.planUpdateStore.Setting(ctx, key, out)
}

func (st *roundFault) PutSetting(ctx context.Context, key string, value any) error {
	if key == relayKey {
		var state relayState
		if json.Unmarshal(mustJSON(value), &state) == nil {
			q := state.Queue["bg1"]
			if st.mode == "fork-retire-gap" && len(q) == 0 {
				st.cut.CompareAndSwap(nil, memStoreOf(st.RawPrefix("")))
			}
			if st.mode == "queued-accept-restart" && len(q) == 1 && q[0].DeliveryQueued && st.failed.CompareAndSwap(false, true) {
				return errors.New("queue write failed")
			}
		}
	}
	if key == supervisionHoldsKey {
		data := string(mustJSON(value))
		if st.mode == "fork-confirm-gap" && strings.Contains(data, "lease_delivered") && strings.Contains(data, "active") {
			err := st.planUpdateStore.PutSetting(ctx, key, value)
			if err == nil {
				st.cut.CompareAndSwap(nil, memStoreOf(st.RawPrefix("")))
			}
			return err
		}
		if st.mode == "after-commit" && strings.Contains(data, "lease_wakes") && st.writes.Add(1) <= 2 {
			return errors.New("compaction unavailable")
		}
		if (st.mode == "wake-save-add" && strings.Contains(data, "lease_wakes") || st.mode == "wake-save-clear" && data == "{}") && st.failed.CompareAndSwap(false, true) {
			st.cut.Store(memStoreOf(st.RawPrefix("")))
			return errors.New("wake write failed")
		}
	}
	if key == supervisionHoldsKey && st.mode == "queued-accept-restart" && st.failed.Load() {
		err := st.planUpdateStore.PutSetting(ctx, key, value)
		st.cut.CompareAndSwap(nil, memStoreOf(st.RawPrefix("")))
		return err
	}
	if st.mode != "queued-write" {
		return st.planUpdateStore.PutSetting(ctx, key, value)
	}
	if key == supervisionHoldsKey && strings.Contains(string(mustJSON(value)), `"queued":`) && st.failed.CompareAndSwap(false, true) {
		data, _ := st.Raw(relayKey)
		var state relayState
		if json.Unmarshal(data, &state) == nil && len(state.Queue["bg1"]) == 1 {
			st.queued.Store(state.Queue["bg1"][0].DeliveryQueued)
		}
		return errors.New("confirmation write failed")
	}
	return st.planUpdateStore.PutSetting(ctx, key, value)
}

func TestBackgroundRoundRecovery(t *testing.T) {
	for _, mode := range []string{"legacy", "startup", "startup-wake", "startup-wake-fork", "startup-wake-relay", "startup-interrupt", "queued-write", "queued-accept-restart", "queued-read-retry", "queued-hold-read-retry", "retry-page", "after-commit"} {
		t.Run(mode, func(t *testing.T) {
			s, f, _, bg, next := setupAllStoppedBackground(t)
			ctx, msg := t.Context(), roundMessage(next(1))
			store := &roundFault{planUpdateStore: s.store().(planUpdateStore), mode: mode}
			readKey := map[string]string{"queued-read-retry": relayKey, "queued-hold-read-retry": supervisionHoldsKey}[mode]
			if readKey != "" {
				store.mode = "queued-accept-restart"
			}
			ref := SessionRef{MachineID: "server", SessionID: bg}
			if mode == "legacy" || strings.HasPrefix(mode, "startup") {
				if mode == "legacy" {
					requireSupervisionOK(t, s.tryDirectRelay(ctx, "server", bg, &msg))
					var legacy map[string]supervisionHold
					_, err := store.Setting(ctx, supervisionHoldsKey, &legacy)
					requireSupervisionOK(t, err)
					requireSupervisionOK(t, store.PutSetting(ctx, supervisionHoldsKey, legacy))
				} else {
					requireSupervisionOK(t, s.holdPushes(ctx, bg))
					putRoundInput(f, bg, prompts.RenderSupervisorStart(prompts.SupervisorStart{}))
					f.mu.Lock()
					f.sentItems[bg][0].Source = &proto.MessageSource{Kind: proto.SourceSupervision}
					f.mu.Unlock()
				}
				s = restartRound(t, s, f)
				s.TurnEnded(ctx, ref)
				checkLeases(t, s, bg, 1, 0)
				if mode == "startup-interrupt" {
					f.mu.Lock()
					f.sentItems[bg] = append(f.sentItems[bg], proto.Item{Kind: proto.KindNotice, ID: "stop", TS: time.Now(), Text: transcript.InterruptedNotice})
					f.mu.Unlock()
				} else {
					closeRound(f, bg, time.Now())
				}
				s.TurnEnded(ctx, SessionRef{MachineID: "other", SessionID: bg})
				checkLeases(t, s, bg, 1, 0)
				if strings.HasPrefix(mode, "startup-wake") {
					end := s.endSupervisionTurn(ctx, bg, time.Now(), true)
					failSupervisionIf(t, !end.retained, "startup lost its continuation")
					s = restartRound(t, s, f)
					checkLeases(t, s, bg, 1, 0)
					if mode != "startup-wake" {
						s.registerBackgroundRoundFork(ctx, "server", "fork", bg)
						text := "Show the result."
						if mode == "startup-wake-relay" {
							text = prompts.RelayMessageText(msg.Text, msg.source(), "another-delivery")
						}
						putRoundInput(f, "fork", text)
						closeRound(f, "fork", time.Now())
						relay, _ := s.supervisionInput(ctx, "server", "fork", &proto.Session{}, time.Now())
						failSupervisionIf(t, (relay == "another-delivery") != (mode == "startup-wake-relay"), "fork delivery %q", relay)
						s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: "fork"})
						checkLeases(t, s, bg, 1, 0)
					}
					wakeRoundPage(f, bg)
				}
				s.TurnEnded(ctx, ref)
				checkLeases(t, s, bg, 0, 0)
				checkLeases(t, restartRound(t, s, f), bg, 0, 0)
				return
			}
			f.mu.Lock()
			f.settings = nil
			f.mu.Unlock()
			s = newServiceOn(t, f, store)
			if mode == "after-commit" {
				requireSupervisionOK(t, s.tryDirectRelay(ctx, "server", bg, &msg))
				closeRound(f, bg, time.Now())
				end := s.endSupervisionTurn(ctx, bg, time.Now(), true)
				var calls atomic.Int32
				end.resolved(func(done supervisionEnd) {
					checkLeases(t, s, bg, 1, 0)
					calls.Add(1)
				})
				raw, _ := store.Raw(supervisionHoldsKey)
				failSupervisionIf(t, !strings.Contains(string(raw), "lease_next") || store.writes.Load() != 2 || calls.Load() != 0, "intent=%s writes=%d callbacks=%d", raw, store.writes.Load(), calls.Load())
				s.expireSupervisionHolds(ctx, time.Now())
				failSupervisionIf(t, store.writes.Load() != 3 || calls.Load() != 1, "writes=%d callbacks=%d", store.writes.Load(), calls.Load())
				return
			}
			queued := mode != "retry-page"
			roundAnswers(f, map[string]any{"session_id": "fork", "context": "fresh", "queued": queued, "queued_durable": queued})
			omitRoundItems(f, true)
			reads := new(atomic.Int32)
			if !queued {
				msg.TriedAt, msg.ConfirmFails = time.Now(), supervisionConfirmRetryLimit-1
				reads = forkPages(t, f, "fork", true, func() string { return f.sends[len(f.sends)-1]["text"].(string) })
			}
			_, err := s.queueRelayDurable(bg, msg)
			requireSupervisionOK(t, err)
			head := savedRelay(t, store.memStore, bg)
			result, wait, err := s.tryQueuedRelay(ctx, "server", bg, &head)
			failSupervisionIf(t, err != nil || wait <= 0 || result.ConfirmFails != msg.ConfirmFails, "reads=%d fails=%d wait=%v err=%v", reads.Load(), result.ConfirmFails, wait, err)
			saved := savedRelay(t, store.memStore, bg)
			if store.mode == "queued-accept-restart" {
				failSupervisionIf(t, !store.failed.Load() || saved.DeliveryQueued, "missed initial queue write failure")
				raw, _ := store.Raw(supervisionHoldsKey)
				failSupervisionIf(t, !strings.Contains(string(raw), "queued_sending"), "missing node acceptance")
			} else if queued {
				failSupervisionIf(t, !store.failed.Load() || !store.queued.Load() || !saved.DeliveryQueued || !head.DeliveryQueued, "write failed=%v queued before=%v after=%v head=%v", store.failed.Load(), store.queued.Load(), saved.DeliveryQueued, head.DeliveryQueued)
			} else {
				failSupervisionIf(t, reads.Load() != 10 || saved.ScanFrom != 0 || saved.ReadFailures != 0 || saved.ConfirmFails != msg.ConfirmFails || !saved.ConfirmPending, "incomplete fork scan reads=%d fails=%d", reads.Load(), saved.ConfirmFails)
			}
			if store.mode == "queued-accept-restart" {
				reboot := &roundFault{planUpdateStore: planUpdateStore{&planMemStore{memStore: store.cut.Load()}}, readKey: readKey}
				s = newServiceOn(t, f, reboot)
				failSupervisionIf(t, readKey != "" && !reboot.failed.Load(), "missed startup read failure for %s", readKey)
			} else {
				s = restartRound(t, s, f)
			}
			row := proto.Session{MachineID: "server", SessionID: bg, Assistant: true, Status: proto.StatusIdle}
			if store.mode == "queued-accept-restart" {
				drainRelayTest(t, s, row)
				stopRelayTimer(s, bg)
				got := savedRelay(t, store.cut.Load(), bg)
				failSupervisionIf(t, !got.TriedAt.Equal(saved.TriedAt), "attempt changed from %v to %v", saved.TriedAt, got.TriedAt)
				failSupervisionIf(t, !got.DeliveryQueued || got.Looks != 0, "after first miss queued=%v looks=%d", got.DeliveryQueued, got.Looks)
			}
			if queued {
				for range relayLookLimit + 1 {
					recheckSupervisionRelay(t, s, row, 0)
					checkSupervisionQueue(t, s, bg, 1)
				}
				putRoundInput(f, "fork", lastSendTo(f, bg)["text"].(string))
			}
			recheckSupervisionRelay(t, s, row, 0)
			checkSupervisionQueue(t, s, bg, 0)
			failSupervisionIf(t, len(assistantSendsTo(f, bg)) != 1 || !queued && reads.Load() != 12, "sends=%d reads=%d", len(assistantSendsTo(f, bg)), reads.Load())
		})
	}
}

func restartRound(t *testing.T, s *Service, f *fakeHub) *Service {
	f.mu.Lock()
	f.settings = nil
	f.mu.Unlock()
	next := newServiceOn(t, f, s.store())
	requireSupervisionOK(t, next.ensureTodosLoaded(t.Context()))
	return next
}

func putRoundInput(f *fakeHub, owner, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sentItems = map[string][]proto.Item{owner: {{TS: time.Now(), Role: "user", Kind: proto.KindText, Text: text}}}
}

func TestBackgroundRoundLease(t *testing.T) {
	for _, mode := range []string{"in-flight", "fast", "opening", "late-page", "late-close", "empty-receipt", "in-doubt", "recovered", "route", "restart-scan", "restart-end", "restart-queued", "idle", "expired", "withdrawn", "withdrawn-partial-scan", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			s, f, todo, bg, next := setupAllStoppedBackground(t)
			ctx, msg := t.Context(), roundMessage(next(1))
			owner := "fork"
			if mode == "empty-receipt" {
				owner = ""
			}
			receiver := SessionRef{MachineID: "server", SessionID: cmp.Or(owner, bg)}
			withdrawnScan := mode == "withdrawn-partial-scan"
			if withdrawnScan {
				msg = roundMessage(next(1), superviseSignal{Kind: sigIdle, Todo: "rest", Key: "keep"})
			}
			paged := withdrawnScan || mode == "restart-scan"
			later := mode == "recovered" || paged || mode == "unrelated" || mode == "expired" || mode == "withdrawn"
			queued := mode == "restart-queued" || mode == "late-close"
			roundAnswers(f, map[string]any{"session_id": owner, "context": "fresh", "queued": later || queued, "queued_durable": queued})
			f.mu.Lock()
			f.omitSentItems = later || queued
			if mode == "in-flight" {
				f.beforeAssistantSend = func() {
					s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: bg})
					checkLeases(t, s, bg, 1, 0)
				}
			}
			f.mu.Unlock()
			var res superviseRoundReply
			var fresh bool
			if later {
				err := s.tryDirectRelay(ctx, "", bg, &msg)
				failSupervisionIf(t, err != errSupervisionRelayUnconfirmed || msg.DoubtedAt.IsZero(), "missing pending attempt: %v", err)
			} else {
				msg.OnceID, msg.TriedAt = relayMsgID(bg, msg), time.Now()
				var err error
				res, fresh, err = s.sendRelay(ctx, "", bg, msg)
				requireSupervisionOK(t, err)
			}
			if mode == "route" {
				setRoundSupervisor(t, s, "moved")
			}
			if mode == "fast" || mode == "opening" || mode == "late-page" {
				closed := time.Now()
				if mode == "fast" {
					closeRound(f, owner, time.Now())
				}
				s.TurnEnded(ctx, receiver)
				if mode == "late-page" {
					closeRound(f, owner, closed)
				}
			}
			if later {
				if mode == "withdrawn" || mode == "expired" || mode == "unrelated" {
					if mode == "withdrawn" {
						msg.Withdrawn, msg.LookAfter = true, time.Time{}
						_, err := s.queueRelayDurable(bg, msg)
						requireSupervisionOK(t, err)
						drainRelayTest(t, s, proto.Session{MachineID: "server", SessionID: bg, Assistant: true, Status: proto.StatusIdle})
						failSupervisionIf(t, s.queuedFor(bg) != 0, "withdrawn head still queued")
						checkLeases(t, s, bg, 0, 0)
					}
					if mode == "expired" {
						s.expireSupervisionHolds(ctx, time.Now().Add(superviseHoldMax+time.Minute))
						checkLeases(t, s, bg, 0, 0)
					}
					calls := []DeviceCall{}
					observed := context.WithValue(ctx, deviceCallsForTest{}, &calls)
					s.TurnEnded(observed, SessionRef{MachineID: "server", SessionID: "unrelated"})
					f.mu.Lock()
					defer f.mu.Unlock()
					for _, call := range calls {
						checkSupervisionIf(t, call.Method == DeviceSessionItems && strings.Contains(string(call.Params), "strict_read"), "read unrelated history")
					}
					return
				}
				if withdrawnScan {
					members, _ := decodeDigestSignals(msg.Signals)
					msg = superviseMail{}.Strike(msg, members[1:])
				}
				msg.LookAfter = time.Time{}
				_, err := s.queueRelayDurable(bg, msg)
				requireSupervisionOK(t, err)
				if paged {
					s = restartRound(t, s, f)
				}
				setRoundSupervisor(t, s, "moved")
				text := lastSendTo(f, bg)["text"].(string)
				reads := forkPages(t, f, owner, paged, func() string { return text })
				row := proto.Session{MachineID: "moved", SessionID: bg, Assistant: true, Status: proto.StatusIdle}
				if paged {
					drainRelayTest(t, s, row)
					stopRelayTimer(s, bg)
					saved := savedRelay(t, s.store().(planUpdateStore).memStore, bg)
					if withdrawnScan {
						checkLeases(t, s, bg, 0, 1)
						failSupervisionIf(t, !saved.Withdrawn || saved.Signals != msg.Signals, "lost withdrawn members")
					}
					checkSupervisionIf(t, reads.Load() != 10 || saved.ReadFailures != 0 || saved.Looks != msg.Looks, "first scan reads=%d failures=%d looks=%d", reads.Load(), saved.ReadFailures, saved.Looks)
					s = restartRound(t, s, f)
					advanceRelayLook(t, s, bg, saved.Looks)
				}
				drainRelayTest(t, s, row)
				failSupervisionIf(t, s.queuedFor(bg) != 0 || reads.Load() == 0 || len(assistantSendsTo(f, bg)) != 1, "recovery reads=%d queued=%d", reads.Load(), s.queuedFor(bg))
				if withdrawnScan {
					failSupervisionIf(t, reads.Load() != 12, "fork pages=%d", reads.Load())
					s.superviseOutbox().Read(ctx, func(_ map[string][]relayMsg, pending map[string]superviseSignal) {
						for _, g := range pending {
							checkSupervisionIf(t, g.Todo == "rest", "replayed the surviving member")
						}
					})
				}
				f.answerNode(DeviceSessionItems, nil)
				putRoundInput(f, owner, text)
			} else {
				if queued {
					putRoundInput(f, owner, lastSendTo(f, bg)["text"].(string))
				}
				ok, _ := s.confirmSupervisionRelay(ctx, "", bg, &msg, res, fresh, mode == "in-doubt")
				failSupervisionIf(t, !ok, "unconfirmed")
			}
			if mode != "fast" && mode != "late-page" {
				if mode != "late-close" {
					closeRound(f, receiver.SessionID, time.Now())
				}
				var calls []DeviceCall
				traced := context.WithValue(ctx, deviceCallsForTest{}, &calls)
				s.TurnEnded(traced, SessionRef{MachineID: "other", SessionID: receiver.SessionID})
				checkBackgroundRound(t, s, todo.ID, 1, false, 0)
				if mode == "late-close" {
					f.beforeNodeCall(DeviceSessionItems, func(context.Context, DeviceCall) error {
						f.beforeNodeCall(DeviceSessionItems, nil)
						closeRound(f, owner, time.Now())
						return nil
					})
					s.TurnEnded(ctx, receiver)
					checkBackgroundRound(t, s, todo.ID, 1, false, 0)
					checkLeases(t, s, bg, 0, 1)
				}
				if mode == "idle" {
					f.listSession("server", owner)
					s.applyBackgroundBreaker(ctx, s.settings(ctx), bg, next(2), time.Now())
					checkBackgroundRound(t, s, todo.ID, 0, false, 1)
					checkLeases(t, s, bg, 0, 0)
				}
				if mode == "restart-end" || mode == "restart-queued" {
					s = restartRound(t, s, f)
					if queued {
						checkLeases(t, s, bg, 0, 1)
					} else {
						failSupervisionIf(t, !s.supervising(bg), "missing persisted lease")
					}
					s.TurnEnded(ctx, receiver)
					checkLeases(t, s, bg, 0, 0)
					s = restartRound(t, s, f)
					checkLeases(t, s, bg, 0, 0)
					return
				}
				s.TurnEnded(traced, receiver)
				if mode == "recovered" || paged || mode == "route" {
					f.mu.Lock()
					var read []string
					for _, call := range calls {
						if call.Method == DeviceSessionItems && strings.Contains(string(call.Params), "strict_read") {
							var args map[string]any
							_ = json.Unmarshal(call.Params, &args)
							read = append(read, call.Device+"/"+args["session_id"].(string))
						}
					}
					f.mu.Unlock()
					failSupervisionIf(t, !slices.Equal(read, []string{"server/fork"}), "closure reads %v", read)
				}
			}
			noOps := 1
			if paged {
				_, exists := s.todoNow(todo.ID)
				failSupervisionIf(t, exists, "memory-only task survived restart")
				noOps = 0
			}
			checkBackgroundRound(t, s, todo.ID, 0, false, noOps)
			checkLeases(t, s, bg, 0, 0)
		})
	}
}

func TestBackgroundRoundIdleProof(t *testing.T) {
	for _, state := range []string{"missing", "previous", "open", "partial", "fallback", "background", "placeholder", "starting", "queued", proto.StatusUnknown, proto.StatusBlocked, proto.StatusOffline, proto.StatusWorking} {
		t.Run(state, func(t *testing.T) {
			d := newFleetDevs()
			d.add("server", "Computer")
			s, f := newQuietServiceWithOpts(t, &memStore{}, shortSuperviseTimings, Options{Devices: d})
			ctx, bg := t.Context(), withBackgroundBG1(t, s, f)
			const fork = "fork"
			signal := superviseSignal{Kind: sigIdle, Todo: "example"}
			msg := roundMessage(signal)
			roundAnswers(f, map[string]any{"session_id": fork, "queued": true, "queued_durable": true})
			omitRoundItems(f, true)
			requireSupervisionOK(t, s.tryDirectRelay(ctx, "server", bg, &msg))
			input := proto.Item{TS: time.Now(), Role: "user", Kind: proto.KindText, Text: lastSendTo(f, bg)["text"].(string)}
			end := turnDurationItem()
			end.TS = time.Now()
			row := proto.Session{MachineID: "server", SessionID: fork, Status: proto.StatusIdle}
			page := historyPage{Items: []proto.Item{input, end}}
			clean, complete := row, page
			switch state {
			case "missing":
				page.Items = nil
			case "previous":
				page.Items = []proto.Item{end}
			case "open":
				page.Items = []proto.Item{end, input}
			case "partial":
				page.Partial = true
			case "fallback":
				page.Fallback = true
			case "background":
				row.Background = []proto.BackgroundTask{{ID: "job", Kind: proto.BackgroundTaskKindAgent}}
			case "placeholder":
				logicalrow.ApplyIdentity(&row, false, &db.LogicalConversation{MachineID: "server", SessionID: fork}, "", "", true)
				row.Status = proto.StatusIdle
				d.setSessions("server", []proto.Session{row})
				actual, ok := s.nodeSession("server", fork)
				failSupervisionIf(t, !ok || !actual.LogicalPlaceholder || actual.Status != proto.StatusIdle, "lost placeholder: %v", actual)
			case "starting":
				row.Starting = true
			case "queued":
				row.Queued = []string{"parked"}
			default:
				row.Status = state
			}
			probe := func(row proto.Session, page historyPage, seq uint64) {
				t.Helper()
				d.setSessions("server", []proto.Session{row, {MachineID: "server", SessionID: bg, Status: proto.StatusIdle}})
				f.answerNode(DeviceSessionItems, func(machine string, raw json.RawMessage) (any, error) {
					checkSupervisionIf(t, machine != "server" || !strings.Contains(string(raw), `"session_id":"fork"`), "wrong lookup: %s %s", machine, raw)
					return page, nil
				})
				s.applyBackgroundBreaker(ctx, s.settings(ctx), bg, signal, time.Now())
				checkBackgroundRound(t, s, "", seq, false, 0)
			}
			probe(row, page, 1)
			checkLeases(t, s, bg, 0, 1)
			probe(clean, complete, 0)
			checkLeases(t, s, bg, 0, 0)
		})
	}
}

func wakeRoundPage(f *fakeHub, bg string) {
	f.mu.Lock()
	f.sentItems[bg] = []proto.Item{{Kind: proto.KindNotice, Wake: true, TS: time.Now(), Text: "Task finished"}}
	f.mu.Unlock()
	closeRound(f, bg, time.Now())
}

func sendRemedyRound(t *testing.T, s *Service, machine, bg, id string) func() {
	t.Helper()
	signal := superviseSignal{Kind: sigFailed, Todo: id}
	s.remedyGoesTo(bg, []superviseSignal{signal})
	msg := roundMessage(signal)
	msg.OnceID, msg.TriedAt = relayMsgID(bg, msg), time.Now()
	res, fresh, err := s.sendRelay(t.Context(), machine, bg, msg)
	requireSupervisionOK(t, err)
	return func() {
		ok, _ := s.confirmSupervisionRelay(t.Context(), machine, bg, &msg, res, fresh, false)
		failSupervisionIf(t, !ok, "missing confirmation")
	}
}

func TestBackgroundRoundCompletion(t *testing.T) {
	modes := []string{"stale", "restart-wake", "wake-save-add", "wake-save-clear"}
	for _, mode := range []string{"queued", "early-wake", "wake-before-confirm", "partial-wake", "partial-opening", "owner-before-confirm", "stale-remedy", "fast", "release-first", "confirm-first"} {
		modes = append(modes, mode, "reviewer-"+mode)
	}
	for _, name := range modes {
		runBubble(t, name, func(t *testing.T) {
			mode, reviewer := strings.CutPrefix(name, "reviewer-")
			st := &roundFault{mode: mode, planUpdateStore: planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}}
			ft := newFleetTestOn(t, st)
			s, f, ctx := ft.s, ft.f, t.Context()
			endFleetQueue(t, s)
			fastDone(ft)
			bg := withBackgroundBG1(t, s, f)
			setRoundSupervisor(t, s, "mac")
			ft.d.add("box", "Box")
			f.setSessions("box")
			superviseTimed(t, s, superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
			todo, plan := remedyingTask(t, s, f, keptRefusal(proto.CodeShellWaiting))
			started := remedyState(t, s, plan.ID)
			failSupervisionIf(t, started == nil || started.State != remedying, "expected remedy in progress: %+v", started)
			partial := strings.HasPrefix(mode, "partial-")
			late := mode == "wake-before-confirm" || mode == "owner-before-confirm" || partial
			owner := mode == "stale-remedy"
			restart := mode == "restart-wake" || strings.HasPrefix(mode, "wake-save-")
			queued := mode == "queued" || mode == "early-wake" || late || restart
			f.mu.Lock()
			f.sessions["mac"] = nil
			f.omitSentItems = queued
			f.mu.Unlock()
			roundAnswers(f, map[string]any{"session_id": bg, "queued": queued, "queued_durable": queued})
			confirm := sendRemedyRound(t, s, "mac", bg, todo.ID)
			if queued && !late || mode == "stale" || owner {
				confirm()
			}
			if queued {
				putRoundInput(f, bg, lastSendTo(f, bg)["text"].(string))
			}
			// The same receiver takes over as Main while the delivery is in flight.
			// An independent reviewer must leave a kept terminal for its owner.
			if !reviewer && !restart && mode != "stale" {
				setSettings(t, s, func(v *Settings) { v.MachineID, v.Main, v.BackgroundSupervisor = "mac", bg, "" })
			}
			work := proto.Session{MachineID: "mac", SessionID: bg, Assistant: true, Agent: "codex", Status: proto.StatusWorking, UpdatedAt: time.Now()}
			ft.sessions("mac", work)
			closeRound(f, bg, time.Now())
			var missed atomic.Bool
			if partial {
				f.mu.Lock()
				opening := slices.Clone(f.sentItems[bg])
				f.mu.Unlock()
				f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
					items := f.sentItems[bg]
					wake := items[0].Wake
					if wake {
						items = append(slices.Clone(opening), items...)
					}
					miss := wake == (mode == "partial-wake") && strings.Contains(string(raw), `"strict_read":true`) && missed.CompareAndSwap(false, true)
					return historyPage{Items: items, Partial: miss}, nil
				})
			}
			done := work
			done.Status, done.LastText = proto.StatusDone, "Routine check complete."
			if mode != "fast" && !owner {
				done.Background = []proto.BackgroundTask{{ID: "job", Kind: proto.BackgroundTaskKindAgent}}
			}
			ft.sessions("mac", done)
			synctest.Wait()
			beginOwner := func() {
				s.UserSpoke(ctx, SessionRef{MachineID: "mac", SessionID: bg})
				putRoundInput(f, bg, "Show the result.")
				work.UpdatedAt, done.UpdatedAt = time.Now(), time.Now()
				ft.sessions("mac", work)
			}
			if owner {
				checkLeases(t, s, bg, 0, 0)
				beginOwner()
			} else if queued && !late {
				checkLeases(t, s, bg, 0, 1)
			} else {
				checkLeases(t, s, bg, 1, 0)
			}
			if mode == "stale" {
				ft.sessions("mac", work)
				msg2 := roundMessage(superviseSignal{Kind: sigIdle, Todo: "next"})
				requireSupervisionOK(t, s.tryDirectRelay(ctx, "mac", bg, &msg2))
				checkLeases(t, s, bg, 2, 0)
				synctest.Wait()
				s.fleet.delayer.runs.Wait()
				checkLeases(t, s, bg, 1, 0)
				checkBackgroundRound(t, s, "", 2, false, 0)
				return
			}
			if queued {
				if mode != "early-wake" && !late && mode != "wake-save-add" {
					s.fleet.delayer.runs.Wait()
					synctest.Wait()
					checkLeases(t, s, bg, 0, 1)
				}
				failSupervisionIf(t, remedyState(t, s, plan.ID).State != remedying, "early remedy")
				var recovered *Service
				if restart {
					raw, _ := st.Raw(supervisionHoldsKey)
					checkSupervisionIf(t, !strings.Contains(string(raw), "lease_wakes"), "missing durable wake")
					if mode == "wake-save-add" {
						failSupervisionIf(t, st.cut.Load() == nil, "missing registration cut")
						recovered = newServiceOn(t, f, &roundFault{planUpdateStore: planUpdateStore{&planMemStore{memStore: st.cut.Load()}}})
					} else {
						recovered = restartRound(t, s, f)
					}
					checkLeases(t, recovered, bg, 0, 1)
				} else {
					if partial {
						<-time.After(time.Nanosecond)
					}
					work.WokeByTask, done.WokeByTask = true, true
					ft.sessions("mac", work)
				}
				wakeRoundPage(f, bg)
				done.Background, done.LastText = nil, "Job complete."
				if recovered != nil {
					recovered.TurnEnded(ctx, SessionRef{MachineID: "mac", SessionID: bg})
					checkLeases(t, recovered, bg, 0, 0)
					if mode != "restart-wake" {
						failSupervisionIf(t, !st.failed.Load(), "wake fault missed")
					}
					if mode == "wake-save-clear" {
						checkLeases(t, newServiceOn(t, f, st.cut.Load()), bg, 0, 0)
					}
					raw, _ := recovered.store().(*roundFault).Raw(supervisionHoldsKey)
					failSupervisionIf(t, strings.Contains(string(raw), "lease_wakes"), "consumed wake restored")
					checkLeases(t, restartRound(t, recovered, f), bg, 0, 0)
					return
				}
				ft.sessions("mac", done)
				synctest.Wait()
				if late {
					checkLeases(t, s, bg, 1, 0)
					if mode == "owner-before-confirm" {
						work.WokeByTask, done.WokeByTask, owner = false, false, true
						beginOwner()
						s.fleet.delayer.runs.Wait()
						synctest.Wait()
					}
					failSupervisionIf(t, partial && !missed.Load(), "missing partial read")
					failSupervisionIf(t, remedyState(t, s, plan.ID).State != remedying, "settled before confirmation")
					confirm()
				}
				if !partial {
					work.WokeByTask, done.WokeByTask = false, false
				}
			}
			done.Background = nil
			if !owner {
				ft.d.setSessions("mac", []proto.Session{done})
			}
			if mode == "release-first" || mode == "fast" {
				s.fleet.delayer.runs.Wait()
			}
			if !queued && !owner {
				confirm()
			}
			synctest.Wait() // Confirmation starts workTurnEnded, which registers another completion timer.
			s.fleet.delayer.runs.Wait()
			synctest.Wait()
			checkLeases(t, s, bg, 0, 0)
			checkBackgroundRound(t, s, "", 0, false, 0)
			pushed := ft.pushesOf(assistantwire.NotifyDone, 1, 0)
			checkSupervisionIf(t, len(pushed) != 0, "supervision pushed %v", pushed)
			checkRoundRemedy(t, s, todo.ID, plan.ID, reviewer)
			if !owner {
				work.WokeByTask, done.WokeByTask = false, false
				beginOwner()
			}
			done.LastText = "Owner request complete."
			ft.sessions("mac", done)
			got := ft.pushesOf(assistantwire.NotifyDone, 1, 2*time.Second)
			failSupervisionIf(t, len(got) != 1 || got[0].Body != done.LastText, "ordinary push %v", got)
			checkRoundRemedy(t, s, todo.ID, plan.ID, reviewer)
		})
	}
}

func TestBackgroundRoundRemedy(t *testing.T) {
	for _, name := range []string{"end-first", "confirm-first", "reviewer-end-first", "reviewer-confirm-first"} {
		t.Run(name, func(t *testing.T) {
			mode, reviewer := strings.CutPrefix(name, "reviewer-")
			s, f := newQuietServiceTimed(t, nil, superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
			ctx, bg := t.Context(), withBackgroundBG1(t, s, f)
			todo, plan := remedyingTask(t, s, f, keptRefusal(proto.CodeShellWaiting))
			confirm := sendRemedyRound(t, s, "server", bg, todo.ID)
			ref := SessionRef{MachineID: "server", SessionID: bg}
			if !reviewer {
				setSettings(t, s, func(v *Settings) { v.Main, v.BackgroundSupervisor = bg, "" })
			}
			if mode == "confirm-first" {
				confirm()
				s.TurnEnded(ctx, ref)
				failSupervisionIf(t, todoNow(s, todo.ID).DoneAt != nil, "open input triggered remedy")
			}
			closeRound(f, bg, time.Now())
			s.TurnEnded(ctx, ref)
			if mode == "end-first" {
				failSupervisionIf(t, todoNow(s, todo.ID).DoneAt != nil, "remedied before confirmation")
				confirm()
			}
			s.TurnEnded(ctx, ref)
			checkLeases(t, s, bg, 0, 0)
			checkBackgroundRound(t, s, "", 0, false, 0)
			checkRoundRemedy(t, s, todo.ID, plan.ID, reviewer)
		})
	}
}

func checkRoundRemedy(t *testing.T, s *Service, id, plan string, reviewer bool) {
	t.Helper()
	got, r := todoNow(s, id), remedyState(t, s, plan)
	if reviewer {
		failSupervisionIf(t, got.DoneAt != nil || r == nil || r.State != remedying, "reviewer ended a kept start: %+v", r)
		failSupervisionIf(t, slices.Contains(remedyHistory(t, s, id), feedStartRemedy+"/gave_up/assistant"), "reviewer gave up the start")
		return
	}
	failSupervisionIf(t, got.DoneAt == nil || got.StartError == "" || r == nil || r.State != remedyFailed || r.By != "assistant", "failed start: %+v", r)
	count := 0
	for _, entry := range remedyHistory(t, s, id) {
		if entry == feedStartRemedy+"/gave_up/assistant" {
			count++
		}
	}
	failSupervisionIf(t, count != 1, "gave up %d times", count)
}

func TestBackgroundRoundObservation(t *testing.T) {
	for _, entry := range []string{"direct", "owner", "bus", "empty", "alias", "reconnect", "observed-generation"} {
		t.Run(entry, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newMemA2AStore()
				d := newFleetDevs()
				d.add("server", "Computer")
				opts := Options{Devices: &aliasDevs{fleetDevs: d, alias: map[string]string{"previous": "server"}}}
				f := newFakeHub()
				f.ownModels = true // keep the HTTP model server outside the synchronization bubble
				s := newQuietServiceOnHub(t, f, st, shortSuperviseTimings, opts)
				ctx, bg := t.Context(), withBackgroundBG1(t, s, f)
				ref := SessionRef{MachineID: "server", SessionID: bg}
				deliver := func(label string) {
					signal := superviseSignal{Kind: sigIdle, Todo: label}
					if entry == "owner" {
						putTodo(s, Todo{ID: label, Supervision: &Supervision{}})
						signal.Kind = sigAllStopped
					}
					msg := roundMessage(signal)
					requireSupervisionOK(t, s.tryDirectRelay(ctx, "server", bg, &msg))
				}
				if entry == "alias" {
					deliver("example")
					closeRound(f, bg, time.Now())
					s.TurnEnded(ctx, SessionRef{MachineID: "other", SessionID: bg})
					checkBackgroundRound(t, s, "", 1, false, 0)
					failSupervisionIf(t, !s.supervising(bg), "foreign release")
					ref.MachineID = "previous"
					s.TurnEnded(ctx, ref)
					checkBackgroundRound(t, s, "", 0, false, 0)
					failSupervisionIf(t, s.supervising(bg), "alias failed to release")
					return
				}
				seq := uint64(1)
				if entry == "observed-generation" {
					putRoundInput(f, bg, "Owner request")
					closeRound(f, bg, time.Now())
					omitRoundItems(f, true)
					roundAnswers(f, map[string]any{"session_id": bg, "queued": true, "queued_durable": true})
					deliver("queued")
					checkLeases(t, s, bg, 0, 1)
				} else if entry != "empty" {
					deliver("first")
					closeRound(f, bg, time.Now())
					seq++
				}
				gate := make(chan struct{})
				var entered atomic.Bool
				barrier := func(context.Context) {
					entered.Store(true)
					<-gate
				}
				if entry == "reconnect" {
					row := proto.Session{SessionID: bg, Status: proto.StatusWorking, Assistant: true}
					s.setSessions("server", []proto.Session{row})
					synctest.Wait()
					d.mu.Lock()
					d.machines["server"].connected = time.Now().Add(time.Second)
					d.mu.Unlock()
					roundAnswers(f, map[string]any{"session_id": "next-fork", "context": "fresh"})
					f.beforeNodeCall(DeviceSessionItems, func(ctx context.Context, _ DeviceCall) error {
						barrier(ctx)
						return nil
					})
					row.Status = proto.StatusDone
					s.setSessions("server", []proto.Session{row})
				} else {
					st.onReady = barrier
					if entry == "bus" {
						b := &BusHub{svc: s, events: newEventQueue()}
						b.queueEvent(assistantwire.EventTurnEnded, mustJSON(ref))
						<-time.After(s.notifyTimings().doneDelay())
						deliver("next")
						ev, _ := b.events.take()
						requireSupervisionOK(t, b.event(ctx, ev))
					} else {
						go s.TurnEnded(ctx, ref)
					}
				}
				synctest.Wait()
				failSupervisionIf(t, !entered.Load(), "%s missed the entry barrier", entry)
				if entry != "bus" {
					f.beforeNodeCall(DeviceSessionItems, nil)
					<-time.After(s.notifyTimings().doneDelay())
					if entry == "observed-generation" {
						text := lastSendTo(f, bg)["text"].(string)
						f.mu.Lock()
						f.sentItems[bg] = append(f.sentItems[bg], proto.Item{Role: "user", Kind: proto.KindText, TS: time.Now(), Text: text})
						f.mu.Unlock()
						closeRound(f, bg, time.Now())
						end := s.endSupervisionTurn(ctx, bg, time.Now(), true)
						failSupervisionIf(t, !end.retained, "queued continuation not installed")
					} else if entry == "owner" {
						s.UserSpoke(ctx, ref)
						f.mu.Lock()
						f.sentItems[bg] = append(f.sentItems[bg], proto.Item{Role: "user", Kind: proto.KindText, TS: time.Now(), Text: "Show my result."})
						f.mu.Unlock()
					} else {
						deliver("next")
					}
				}
				if entry == "direct" || entry == "bus" || entry == "owner" {
					f.answerNode(DeviceSessionItems, func(machine string, raw json.RawMessage) (any, error) {
						items := f.sentItems[bg]
						var args map[string]any
						_ = json.Unmarshal(raw, &args)
						if entry == "bus" {
							// One row per page separates the end from its opening.
							before, _ := args["before_seq"].(float64)
							i := cmp.Or(int(before), len(items)+1) - 2
							items = []proto.Item{items[i]}
							items[0].Seq = i + 1
						} else if args["turns"] == float64(1) {
							items = items[len(items)-1:]
						}
						return historyPage{Items: items}, nil
					})
				}
				close(gate)
				synctest.Wait()
				if entry == "observed-generation" {
					checkLeases(t, s, bg, 0, 1)
					wakeRoundPage(f, bg)
					s.TurnEnded(ctx, ref)
					checkLeases(t, s, bg, 0, 0)
					checkBackgroundRound(t, s, "", 0, false, 0)
					return
				}
				if entry == "owner" {
					checkLeases(t, s, bg, 0, 0)
					checkBackgroundRound(t, s, "first", 0, false, 1)
					s.noteStopped("server", bg, time.Now())
					closeRound(f, bg, time.Now())
					s.TurnEnded(ctx, ref)
					_, ended := s.stopFor("server", bg, time.Now())
					failSupervisionIf(t, !ended, "owner turn still waiting")
					checkBackgroundRound(t, s, "first", 0, false, 1)
					return
				}
				checkBackgroundRound(t, s, "", seq, false, 0)
				checkLeases(t, s, bg, 1, 0)
				if entry == "direct" || entry == "bus" {
					f.answerNode(DeviceSessionItems, nil)
					checkLeases(t, restartRound(t, s, f), bg, 1, 0)
					closeRound(f, bg, time.Now())
					s.TurnEnded(ctx, ref)
					checkBackgroundRound(t, s, "", 0, false, 0)
					checkLeases(t, s, bg, 0, 0)
					checkLeases(t, restartRound(t, s, f), bg, 0, 0)
				}
			})
		})
	}
}

// Wakes during work or restart merge into a single round sent once the supervisor goes idle.
func TestBackgroundWakeWhileARoundRuns(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	bg := withBackgroundBG1(t, s, f)
	listRound(f, bg, proto.StatusWorking, false)
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigStalled, Key: "k1", Minutes: 50})
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "k2", Detail: "停在提问上"})
	listRound(f, bg, proto.StatusIdle, true) // restarting for a round: Starting
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigInterrupted, Key: "k3"})
	n := s.queuedFor(bg)
	failSupervisionIf(t, n != 1 || len(assistantSendsTo(f, bg)) != 0, "while a round runs: %d queued, %d sent", n, len(assistantSendsTo(f, bg)))
	s.drainRelays("server", listRound(f, bg, proto.StatusIdle, false))
	waitFor(t, "the round", func() bool { return len(assistantSendsTo(f, bg)) == 1 })
	settleService(t, s)
	sends := assistantSendsTo(f, bg)
	text, _ := sends[0]["text"].(string)
	failSupervisionIf(t, len(sends) != 1 || sends[0][superviseRoundParam] != true || !prompts.IsSuperviseRound(text), "sent %d: %v", len(sends), sends)
	for _, want := range []string{"50 分钟没有进展", "停在提问上", "被模型服务出错打断了", "signal=" + sigStalled, roundIdle, "signal=" + sigInterrupted} {
		checkSupervisionIf(t, !strings.Contains(text, want), "the merged round lacks %q:\n%s", want, text)
	}
}

// What the background supervisor does in a round is accepted after the next one was sent: the id is the same (a late
// call of the process before carries it), and the main conversation's announcement still counts.
func TestBackgroundReviewFromThePreviousRound(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	ctx := context.Background()
	completeBackgroundWork(s, f, "做完了")
	bg := withBackgroundBG1(t, s, f)
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigReview, Key: "legacy-review"})
	waitFor(t, "round 1", func() bool { return len(f.noticesTo(bg)) == 1 })
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigInterrupted, Key: "k2"})
	waitFor(t, "round 2", func() bool { return len(f.noticesTo(bg)) == 2 })
	for i, a := range assistantSendsTo(f, bg) {
		failSupervisionIf(t, a[superviseRoundParam] != true, "message %d is no round", i+1)
	}
	first, firstErr := runJSON(t, s, bg, "task_scope", map[string]any{"todo_id": todo.ID, "change": "the dark screenshot is enough", "why": "the light one is unchanged", "expect_minutes": 60})
	failSupervisionIf(t, firstErr != nil, "task_scope: %s %v", first, firstErr)
	second, secondErr := runJSON(t, s, bg, "task_review", map[string]any{"todo_id": todo.ID, "verdict": "rework", "note": "补测试"})
	failSupervisionIf(t, secondErr != nil || !strings.Contains(second, "Rework round 1"), "task_review: %s %v", second, secondErr)
	receipt := assistantwire.ViewErrorReceipt{ItemID: backgroundAnnounceReceipt, Digest: bg}
	s.Context(ctx, ContextParams{SessionID: "conv1", Ack: []assistantwire.ViewErrorReceipt{receipt}})
	failSupervisionIf(t, !s.settings(ctx).BackgroundSupervisorAnnounced, "the announcement's receipt no longer counts")
}

// Queued messages retain their rendered marker, but the send also checks the current setting.
func TestBackgroundSwitchFlippedWithAQueuedWake(t *testing.T) {
	checkRoundSwitch(t, true)
}

func TestBackgroundSwitchOnAfterARoundAsksForEveryTool(t *testing.T) {
	checkRoundSwitch(t, false)
}

func checkRoundSwitch(t *testing.T, queued bool) {
	s, f, todo := newBackgroundService(t)
	bg := withBackgroundBG1(t, s, f)
	signals := []superviseSignal{
		{Todo: todo.ID, Kind: sigStalled, Key: "k1", Minutes: 30},
		{Todo: todo.ID, Kind: sigIdle, Key: "k2"},
		{Todo: todo.ID, Kind: sigInterrupted, Key: "k3"},
	}
	for i, g := range signals {
		drain := queued && i < 2
		if drain {
			listRound(f, bg, proto.StatusWorking, false)
		}
		wakeRound(s, g)
		on := i == 0
		if drain {
			setSettings(t, s, func(v *Settings) { v.BackgroundSupervisorKeepsContext = &on })
			s.drainRelays("server", listRound(f, bg, proto.StatusIdle, false))
		}
		waitFor(t, g.Key, func() bool { return len(assistantSendsTo(f, bg)) == i+1 && !drainingNow(s, bg) })
		if !queued && i < 2 {
			setSettings(t, s, func(v *Settings) { v.BackgroundSupervisorKeepsContext = &on })
		}
		a := lastSendTo(f, bg)
		text, _ := a["text"].(string)
		round, asked := a[superviseRoundParam]
		wantRound := i == 2 || !queued && i == 0
		failSupervisionIf(t, asked != wantRound || asked && round != true, "%s: round=%v, want %t", g.Key, round, wantRound)
		failSupervisionIf(t, prompts.IsSuperviseRound(text) != (i != 1), "%s: unexpected marker in %s", g.Key, text)
		if !queued && i == 1 {
			failSupervisionIf(t, strings.Contains(text, roundHeader) || a[holdPushesParam] != true, "with the switch on: %s", text)
		}
	}
}

// A round queued before the manager restarted goes in as a round after it, from its persisted text, with the pushes of
// its turn held as any supervision message's.
func TestBackgroundQueuedWakeAfterManagerRestart(t *testing.T) {
	// The queue now rechecks the task ledger after restart, so persist both in a real database.
	database, err := db.Open(context.Background(), newMigratedDatabase(t, db.AllSets), db.AllSets)
	requireSupervisionOK(t, err)
	defer database.Close()
	var st Store = database
	s, f, todo := newBackgroundServiceOn(t, st)
	bg := withBackgroundBG1(t, s, f)
	listRound(f, bg, proto.StatusWorking, false)
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigStalled, Key: "k1", Minutes: 45})
	failSupervisionIf(t, s.queuedFor(bg) != 1, "not queued")
	r := &s.relays
	r.mu.Lock()
	queued := r.st.Queue[bg][0].Text
	r.mu.Unlock()
	settleService(t, s)

	f.mu.Lock()
	f.settings = nil // the new manager reads its settings from the database, as on a hub
	f.mu.Unlock()
	again := newServiceOn(t, f, st)
	again.noBackground = false
	stopHolds(t, again)
	failSupervisionIf(t, again.queuedFor(bg) != 1, "the queue did not outlive the restart")
	before := len(assistantSendsTo(f, bg))
	again.drainRelays("server", listRound(f, bg, proto.StatusIdle, false))
	waitFor(t, "the round after the restart", func() bool { return len(assistantSendsTo(f, bg)) == before+1 })
	a := lastSendTo(f, bg)
	text, _ := a["text"].(string)
	failSupervisionIf(t, a[superviseRoundParam] != true || !strings.HasSuffix(text, queued) || a[holdPushesParam] != true, "after the restart: %v", a)
	failSupervisionIf(t, !again.supervising(bg), "its turn's pushes are not held")
}

// A legacy background that cannot start from its first turn keeps its queued work while busy. Once idle, that work
// moves to main; the old conversation stays readable and no replacement is started (#5732, #7315).
func TestBackgroundWithoutAnchorMovesLegacyWorkToMain(t *testing.T) {
	s, f, todo, _ := newRoundService(t)
	ctx := context.Background()
	roundAnswers(f, map[string]any{"context": "kept", "why": "no_anchor", "transcript_bytes": 4096})
	completeBackgroundWork(s, f, "做完了")
	old := withBackgroundBG1(t, s, f)
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigReview, Key: "legacy-review"})
	waitFor(t, "the answer noted", func() bool { return outgrownOf(s, old) == "no_anchor" })

	// Working: it stays, and the explicitly legacy wake queues for it.
	listRound(f, old, proto.StatusWorking, false)
	_, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.State = ""; return true })
	requireSupervisionOK(t, err)
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigStalled, Key: "k1", Minutes: 50})
	during := s.settings(ctx).BackgroundSupervisor
	failSupervisionIf(t, during != old || len(conversationStarts(f)) != 0 || s.queuedFor(old) != 1, "retired while it works: %q, %d starts, %d queued", during, len(conversationStarts(f)), s.queuedFor(old))
	failSupervisionIf(t, s.queueRelay(old, relayMsg{From: "conv1", FromTitle: "Main", Tool: "conversation_send", Text: "顺便看看", At: time.Now().UTC()}) == 0, "could not queue")

	// Idle again: both the known signals and the message with no in-memory signals move to main.
	listRound(f, old, proto.StatusIdle, false)
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigInterrupted, Key: "k2"})
	// The moved conversation message may go in first, leaving this digest queued behind its turn. Let that turn finish,
	// as the node's next idle session list does on a hub, before requiring both parts of the moved work.
	waitFor(t, "the moved conversation message in main", func() bool { return strings.Contains(strings.Join(f.noticesTo("conv1"), "\n"), "顺便看看") })
	s.drainRelays("server", listRound(f, old, proto.StatusIdle, false))
	waitFor(t, "the moved legacy work in main", func() bool {
		got := strings.Join(f.noticesTo("conv1"), "\n")
		return strings.Contains(got, "50 分钟没有进展") && strings.Contains(got, "被模型服务出错打断了") && strings.Contains(got, "顺便看看")
	})
	after := s.settings(ctx).BackgroundSupervisor
	failSupervisionIf(t, after != old || len(conversationStarts(f)) != 0 || s.archive().Has(old), "retirement replaced or archived the old conversation: %q, %d starts, archived %v", after, len(conversationStarts(f)), s.archive().Has(old))
	failSupervisionIf(t, s.queuedFor(old) != 0 || outgrownOf(s, old) != "no_anchor", "after the move: old queue %d, outgrown %q", s.queuedFor(old), outgrownOf(s, old))
	got := f.noticesTo(old)
	failSupervisionIf(t, len(got) != 1, "the old conversation got another message after retirement: %q", got)
}

// A transcript over background.TranscriptLimit moves legacy work to main at the next idle digest; one at the limit does
// not, and background_supervisor_keeps_context keeps the existing long conversation instead.
func TestBackgroundOversizedTranscriptMovesLegacyWorkToMain(t *testing.T) {
	s, f, todo, _ := newRoundService(t)
	ctx := context.Background()
	bg := withBackgroundBG1(t, s, f)
	s.superviseRoundAnswered(bg, superviseRoundReply{Context: "fresh", TranscriptBytes: background.TranscriptLimit})
	why := outgrownOf(s, bg)
	failSupervisionIf(t, why != "", "at the limit: %q", why)
	roundAnswers(f, map[string]any{"context": "fresh", "transcript_bytes": background.TranscriptLimit + 1})
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigStalled, Key: "k1", Minutes: 50})
	waitFor(t, "the answer noted", func() bool { return outgrownOf(s, bg) == "oversized" })

	on := true
	setSettings(t, s, func(v *Settings) { v.BackgroundSupervisorKeepsContext = &on })
	id, gone := s.ensureBackground(ctx)
	failSupervisionIf(t, id != bg || gone != "", "retired with the switch on: %q %q", id, gone)
	off := false
	setSettings(t, s, func(v *Settings) { v.BackgroundSupervisorKeepsContext = &off })
	listRound(f, bg, proto.StatusIdle, false)
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "k2"})
	waitFor(t, "the oversized legacy work in main", func() bool {
		return strings.Contains(strings.Join(f.noticesTo("conv1"), "\n"), "signal="+sigIdle)
	})
	failSupervisionIf(t, len(conversationStarts(f)) != 0 || s.archive().Has(bg) || outgrownOf(s, bg) != "oversized", "after the move: %d starts, archived %v, outgrown %q", len(conversationStarts(f)), s.archive().Has(bg), outgrownOf(s, bg))
}

// mcp.tools with tool_set supervise lists only the round's tools, in the order of the whole list; without it, or with
// a set this manager does not know, the whole list.
func TestRoundToolSet(t *testing.T) {
	retry := phoneToolRetry
	phoneToolRetry = time.Millisecond // the fake has no phone: its tools are asked for briefly
	t.Cleanup(func() { phoneToolRetry = retry })
	devices := newFleetDevs()
	devices.add("server", "server")
	s, _ := newQuietServiceWithOpts(t, nil, shortSuperviseTimings, Options{Devices: devices})
	s.noBackground = false
	names := func(set string) []string {
		t.Helper()
		params := map[string]any{"session_id": "conv1", "assistant": true}
		if set != "" {
			params["tool_set"] = set
		}
		var got []string
		for _, tool := range privacyRequest(t, s, "server", "mcp.tools", params).(map[string]any)["tools"].([]proto.Tool) {
			got = append(got, tool.Name)
		}
		return got
	}
	failSupervisionIf(t, slices.Contains(names(toolSetSupervise), channelroute.ReplyTool), "a supervision round without a channel request lists channel_reply")
	s.chans.mu.Lock()
	s.chans.st.ChannelAnchor = s.chans.st.ChannelAnchor.With("server", "conv1", assistantwire.ChannelAnchor{
		Contribution: "examplechat", ChatID: "chat", ReplyTo: "request", Sequence: 1,
	})
	s.chans.mu.Unlock()
	all := names("")
	var want []string
	for _, n := range all {
		if slices.Contains(roundToolNames, n) {
			want = append(want, n)
		}
	}
	round := names(toolSetSupervise)
	failSupervisionIf(t, !slices.Equal(round, want), "the round's tools %v, want %v", round, want)
	for _, n := range roundToolNames {
		// The connector tools come with their extension or connector, not here. expand_event is listed only with a store
		// that keeps system event payloads, and this manager has none: TestExpandEventRoundTripAfterRestart checks the
		// round lists it on the database.
		checkSupervisionIf(t, !slices.Contains(roundConnectorTools, n) && n != expandEventTool && !slices.Contains(round, n), "the round lacks %s", n)
	}
	// task_decided confirms the owner's answer a decision_reply entry brings; task_list (and its legacy alias todo_list)
	// is where the snapshot sends it for the tasks it leaves out.
	for _, n := range []string{"task_decided", "task_list", "task_get", "todo_list", "todo_get", "task_review", "notify_user"} {
		checkSupervisionIf(t, !slices.Contains(round, n), "the round lacks %s", n)
	}
	for _, n := range []string{"ask_user", "conversation_send", "task_start_screen", "task_start_keys", "task_retry", "persona_settings", "todo_create"} {
		checkSupervisionIf(t, slices.Contains(round, n), "the round lists %s", n)
	}
	got := names("another")
	failSupervisionIf(t, !slices.Equal(got, all), "an unknown set: %v", got)
}

// Opting in through persona_settings keeps the conversation and sends whole messages.
func TestBackgroundKeepsContextSetting(t *testing.T) {
	ctx := context.Background()
	t.Run("persona_settings", func(t *testing.T) {
		s := newTestService(t, newFakeHub().withMachine())
		const key = "assistant.background_supervisor_keeps_context"
		tool := settingsToolAs(ctx, s, "c1")
		get := func() string { out, _ := tool(`{"action":"get","key":"` + key + `"}`); return out }
		got := get()
		failSupervisionIf(t, got != "false", "default: %s", got)
		result, isErr := tool(`{"action":"set","key":"` + key + `","value":false}`)
		failSupervisionIf(t, isErr || !strings.Contains(result, "is unchanged") || len(s.pendingQuestions()) != 0, "set to what it is: %s", result)
		card := i18n.T(i18n.Default, "assistant-settings_tool.change_background_supervisor_keeps_context",
			i18n.Args{"before": i18n.T(i18n.Default, "assistant-settings_tool.off"), "after": i18n.T(i18n.Default, "assistant-settings_tool.on")})
		testGo(t, func() {
			q, ok := awaitCard(s)
			if !ok || cardChange(q.Summary) != card {
				t.Errorf("card %q (%v), want %q", q.Summary, ok, card)
				return
			}
			allow := true
			raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
			if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: raw}); err != nil {
				t.Error(err)
			}
		})
		result, _ = tool(`{"action":"set","key":"` + key + `","value":true}`)
		failSupervisionIf(t, !strings.HasPrefix(result, key+" is true") || get() != "true", "approved: %s", result)
		title := settings.CardTitleKey(key)
		failSupervisionIf(t, title != "title_background_supervisor_keeps_context", "its title key: %q", title)
	})
	t.Run("on", func(t *testing.T) {
		s, f, todo := newBackgroundService(t)
		on := true
		setSettings(t, s, func(v *Settings) { v.BackgroundSupervisorKeepsContext = &on })
		completeBackgroundWork(s, f, "做完了")
		bg := withBackgroundBG1(t, s, f)
		wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigReview, Key: "legacy-review"})
		waitFor(t, "the message", func() bool { return len(f.noticesTo(bg)) == 1 })
		a := assistantSendsTo(f, bg)[0]
		text, _ := a["text"].(string)
		failSupervisionIf(t, a[superviseRoundParam] != nil || prompts.IsSuperviseRound(text) || strings.Contains(text, roundHeader) || !strings.Contains(text, "signal="), "with the switch on: %v\n%s", a[superviseRoundParam], text)
		s.superviseRoundAnswered(bg, superviseRoundReply{Context: "kept", Why: "no_anchor"})
		id, gone := s.ensureBackground(ctx)
		failSupervisionIf(t, id != bg || gone != "", "replaced with the switch on: %q %q", id, gone)
	})
}

// Moving outgrown legacy work to main neither drops the owner's model pick nor archives the conversation it belonged to.
func TestBackgroundOutgrownKeepsExistingModelPick(t *testing.T) {
	s, f, todo, _ := newRoundService(t)
	ctx := context.Background()
	bg := withBackgroundBG1(t, s, f)
	machine := s.settings(ctx).BackgroundSupervisorMachineID
	pick := models.ModelPick{MachineID: machine, Launcher: "claude", Model: "example-model", At: time.Now().UTC()}
	requireSupervisionOK(t, s.models().SetModelPick(ctx, bg, &pick))
	roundAnswers(f, map[string]any{"context": "fresh", "transcript_bytes": background.TranscriptLimit + 1})
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigStalled, Key: "k1", Minutes: 50})
	waitFor(t, "the answer noted", func() bool { return outgrownOf(s, bg) == "oversized" })
	listRound(f, bg, proto.StatusIdle, false)
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "k2"})
	waitFor(t, "the legacy work in main", func() bool { return len(f.noticesTo("conv1")) > 0 })
	got, ok := s.models().ModelPickOf(ctx, machine, bg)
	failSupervisionIf(t, !ok || got.Launcher != pick.Launcher || got.Model != pick.Model, "the existing conversation's pick: %+v %v, want %+v", got, ok, pick)
	failSupervisionIf(t, s.settings(ctx).BackgroundSupervisor != bg || s.archive().Has(bg) || len(conversationStarts(f)) != 0, "retirement changed the conversation: archived %v, %d starts", s.archive().Has(bg), len(conversationStarts(f)))
}
