package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

type discovery struct {
	*continuityFeed
	cancel context.CancelFunc
}

func (h discovery) Archives(ctx context.Context) ([]history.ArchiveSource, error) {
	if h.cancel != nil {
		h.cancel()
	} else if err := h.assets.WriteStop(history.KBHistoryStop{By: "tool", Code: "asked"}); err != nil {
		return nil, err
	}
	return h.continuityFeed.Archives(ctx)
}
func TestHistoryStopDuringDiscoveryPreventsListing(t *testing.T)     { checkDiscovery(t, false) }
func TestHistoryShutdownDuringDiscoveryPreventsListing(t *testing.T) { checkDiscovery(t, true) }
func checkDiscovery(t *testing.T, shutdown bool) {
	p, _ := directHistory(t, 1, "a")
	h := discovery{continuityFeed: &continuityFeed{pairSource: p.h}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if shutdown {
		h.cancel = cancel
	}
	d := &controls{host: h}
	_, err := d.listChats(ctx, p.dir, "source0")
	var stopped *halt
	if shutdown && !errors.Is(err, context.Canceled) || !shutdown && (!errors.As(err, &stopped) || stopped.why.Code != "asked") || h.listed != 0 {
		t.Fatal(err, h.listed)
	}
	if !d.calls.TryLock() {
		t.Fatal("listing held call lock")
	}
	d.calls.Unlock()
}

func TestHistoryToolCallRejectsMalformedOrWrongTypedArgs(t *testing.T) {
	p, h := directHistory(t, 2, "a")
	a := h.assets
	plan, _, _ := a.LoadPlan("source0")
	if err := plan.Regenerate([]history.HistoryChat{{ID: "next", Kind: "group"}}, p.now); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.RevokeIfWidened(); err != nil {
		t.Fatal(err)
	}
	if err := a.WriteStop(history.KBHistoryStop{At: p.now, Code: "asked", By: "tool"}); err != nil {
		t.Fatal(err)
	}
	d, _ := New(h)
	slot := runProgram(t)
	for op, args := range map[string]string{"resume": `{"source":"source0","slow":"true"}`, "status": `{bad json`, "stop": `{"reason":123}`} {
		if _, err := d.Call(t.Context(), slot, "kb_history_"+op, json.RawMessage(args)); err == nil {
			t.Fatalf("accepted malformed %s", op)
		}
	}
	if _, stopped := a.ReadStop(); !stopped {
		t.Fatal("invalid resume cleared stop")
	}
	if plan, _, _ := a.LoadPlan("source0"); plan == nil || plan.ApprovedAt() != nil {
		t.Fatal("invalid resume approved plan")
	}
	if out, err := d.Call(t.Context(), slot, "kb_history_status", nil); err != nil || out == "" {
		t.Fatal(out, err)
	}
}
func TestHistoryDeferredRequeueArgument(t *testing.T)   { checkRequeue(t, false) }
func TestHistoryResumeRequeueWaitsForLock(t *testing.T) { checkRequeue(t, true) }
func checkRequeue(t *testing.T, busy bool) {
	p, h := directHistory(t, 60, "a")
	h.config.Sources[0].PageLimit = 15
	h.limit = 15
	h.hook = func(i int, _ history.HistoryQuery, pg *history.HistoryPage) error {
		if i == 2 {
			*pg = history.HistoryPage{Deferred: true, DeferredReason: "local_gap"}
		}
		return nil
	}
	d, do := New(h)
	slot := runProgram(t)
	if err := do(t.Context(), slot, nil); err != nil {
		t.Fatal(err)
	}
	if st := p.state(t, "a"); st.State != history.HistoryDeferred || st.Cursor != "45" {
		t.Fatal("setup", st)
	}
	var l *historyLock
	if busy {
		var err error
		l, err = lockHistory(p.dir, "other", p.now)
		if err != nil {
			t.Fatal(err)
		}
	}
	out, err := d.Call(t.Context(), slot, "kb_history_resume", json.RawMessage(`{"source":"source0","requeue_deferred":true}`))
	if l != nil {
		l.release()
	}
	if err != nil {
		t.Fatal(err)
	}
	want, key := history.HistoryRunning, "resume_requeued"
	if busy {
		want, key = history.HistoryDeferred, "resume_requeue_pending"
	}
	if !strings.Contains(out, i18n.T("en", "assistant-kb_history."+key, i18n.Args{"count": "1"})) {
		t.Fatal("answer", out)
	}
	if st := p.state(t, "a"); st.State != want || st.Cursor != "45" {
		t.Fatal("cursor", st)
	}
	if busy && !readStatus(p.dir)["source0"].RequeueDeferred {
		t.Fatal("missing pending marker")
	}
	if err := do(t.Context(), slot, nil); err != nil {
		t.Fatal(err)
	}
	p.done(t, "a")
	p.kept(t, "a", pairSpan(0, 59))
	if readStatus(p.dir)["source0"].RequeueDeferred {
		t.Fatal("pending marker survived release")
	}
}

func TestHistoryWaitReleasesDriverOnStopShutdownOrRevocation(t *testing.T) {
	for _, action := range []string{"stop", "shutdown", "revoke"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			p, h := directHistory(t, 30, "a")
			h.limit = 15
			h.config.Sources[0].PageLimit = 15
			h.setLocalPageInterval(1)
			var before string
			h.hook = func(i int, q history.HistoryQuery, _ *history.HistoryPage) error {
				if i == 2 {
					before = q.Before
				}
				return nil
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			waiting, release := make(chan struct{}), make(chan struct{})
			prog := interceptProgram{runProgram(t), func(op *engineOp) {
				if op.Op == "wait" && h.pages == 1 {
					select {
					case <-waiting:
					default:
						close(waiting)
						<-release
						if action != "shutdown" {
							op.Args = json.RawMessage("0") // the action came during the wait; its rest adds nothing
						}
					}
				}
			}}
			c := &controls{host: h, instance: "test"}
			done := make(chan error, 1)
			go func() { err := c.dispatch(ctx, prog, nil); done <- err }()
			select {
			case <-waiting:
			case err := <-done:
				t.Fatal("no wait before second page", err)
			}
			if !c.busy(p.dir) {
				t.Error("active import reported idle")
			}
			var err error
			switch action {
			case "stop":
				_, err = c.Call(ctx, prog, "kb_history_stop", nil)
			case "shutdown":
				cancel()
			case "revoke":
				path := filepath.Join(historyDir(p.dir), "plan-source0.json")
				var plan map[string]json.RawMessage
				var raw []byte
				raw, err = os.ReadFile(path)
				if err == nil {
					err = json.Unmarshal(raw, &plan)
				}
				if err == nil {
					delete(plan, "approved_at")
					delete(plan, "approved")
					err = writeJSONFile(path, plan)
				}
			}
			close(release)
			finished := <-done
			if err != nil || action == "shutdown" && !errors.Is(finished, context.Canceled) {
				t.Fatal(err, finished)
			}
			if st := p.state(t, "a"); h.pages != 1 || st.Cursor != "15" || st.Written != 15 {
				t.Fatal("checkpoint", h.pages, st)
			}
			if c.busy(p.dir) || !c.calls.TryLock() {
				t.Fatal("still busy")
			}
			c.calls.Unlock()
			p.open(t)
			h.setLocalPageInterval(.000001) // only the wait above is under test
			_, do := New(h)
			slot := runProgram(t)
			if action != "shutdown" {
				_ = do(t.Context(), slot, nil)
				if h.pages != 1 {
					t.Fatal("read before resume")
				}
				if err := h.assets.RemoveStop(); err != nil {
					t.Fatal(err)
				}
				plan, _, _ := h.assets.LoadPlan("source0")
				if _, err := plan.Approve(p.now); err != nil {
					t.Fatal(err)
				}
				if ok, err := h.assets.Handoff(t.Context(), "source0", "owner", false, plan.ApprovedAt(), h.assets.HistoryRevision()); !ok || err != nil {
					t.Fatal(err)
				}
			}
			if err := do(t.Context(), slot, nil); err != nil {
				t.Fatal(err)
			}
			p.done(t, "a")
			p.kept(t, "a", pairSpan(0, 29))
			if h.pages != 2 || before != "15" || c.busy(p.dir) {
				t.Fatal(h.pages, before)
			}
		})
	}
}

type tallyArchive struct {
	assistantwire.KBHistoryAssets
	pages int
}

func (a *tallyArchive) CommitPage(ctx context.Context, p assistantwire.KBHistoryCommit) error {
	if p.SaveSource == nil {
		a.pages++
	}
	return a.KBHistoryAssets.CommitPage(ctx, p)
}

func TestEngineBridgeDisabled(t *testing.T) {
	for _, why := range []string{"disabled", "absent", "uninstalled", "stopped"} {
		t.Run(why, func(t *testing.T) {
			p, h := directHistory(t, 33, "a")
			slot := runProgram(t)
			_, do := New(h)
			_ = do(t.Context(), interceptProgram{slot, func(op *engineOp) {
				if op.Op == "commit" && h.pages == 2 {
					h.config.Enabled = false
				}
			}}, nil)
			st := p.state(t, "a")
			if st.Written != 10 {
				t.Fatal(st)
			}
			h.config.Enabled = why != "disabled"
			if why == "stopped" {
				if err := h.assets.WriteStop(history.KBHistoryStop{At: p.now, Code: "asked", By: "tool"}); err != nil {
					t.Fatal(err)
				}
			}
			if why == "uninstalled" {
				slot.kill()
			}
			var saved string
			for _, wake := range []string{"timer", "approval", "restart"} {
				if wake == "restart" {
					p.open(t)
					_, do = New(h)
				}
				tap := &tallyArchive{KBHistoryAssets: h.assets}
				h.assets = tap
				n := h.pages
				if why == "absent" || why == "uninstalled" {
					_ = do(t.Context(), nil, errVersion)
				} else {
					_ = do(t.Context(), slot, nil)
				}
				if got := p.state(t, "a"); got.Cursor != st.Cursor || got.UpdatedAt != st.UpdatedAt || h.pages != n || h.searched != 0 || len(h.images) != 0 || tap.pages != 0 {
					t.Fatal(wake, got, h.pages, n, tap.pages)
				}
				store, err := kb.NewStore(p.dir)
				if err != nil {
					t.Fatal(err)
				}
				raw := store.Since("source0-a", time.Time{}, 1<<20)
				store.CloseArchive()
				if strings.Count(raw, "SECRET text") != 10 || saved != "" && saved != raw {
					t.Fatal("old archive changed", wake)
				}
				saved = raw
				t.Logf("%s: pages=0 searches=0 images=0 commits=0 previous=10", wake)
			}
		})
	}
}
