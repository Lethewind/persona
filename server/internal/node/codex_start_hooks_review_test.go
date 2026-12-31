//go:build !node_shard || node_codex

package node

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const reviewPane = "w1:p2"

func reviewFixture(t *testing.T, setup codexapptest.ReviewSetup) codexapptest.ReviewFixture {
	t.Helper()
	var n *Node
	var f *fakeHerdr
	var rf *remoteFixture
	var cwd, thread string
	if setup.Prepared {
		n, f, cwd, rf, _ = codexStartSettingsFixture(t)
		thread = remoteRaw
	} else {
		n, f = stalledCodexNode(t)
		cwd = filepath.Join(n.home, "proj")
	}
	withCodexWaits(t)
	oldWait := codexStartWait
	codexStartWait = cmp.Or(setup.Wait, 5*time.Second)
	t.Cleanup(func() { codexStartWait = oldWait })
	f.reply("agent.get", map[string]any{"agent": agentOf("codex", thread, proto.StatusBlocked, reviewPane, "w1:t2", "w1", cwd, "")})
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{map[string]any{"pid": os.Getpid(), "name": "codex"}}}})
	const footer = "  enter confirm · esc skip\n"
	frame := strings.Replace(codexHooksReviewScreen, "8 hooks", cmp.Or(setup.Count, "8")+" hooks", 1)
	if setup.FooterOnly {
		frame = footer
	}
	if setup.Tall {
		tallPane(f, 51)
		if setup.Prepared {
			f.handle("pane.read", func(p map[string]any) any {
				f.mu.Lock()
				text := f.screen[str(p["pane_id"])]
				f.mu.Unlock()
				if str(p["pane_id"]) == reviewPane && str(p["source"]) == "recent-unwrapped" {
					text = footer
				}
				return map[string]any{"read": map[string]any{"text": text}}
			})
		}
	}
	if setup.FailClose {
		f.reply("tab.close", herdrFail{Code: "unavailable", Message: "terminal unavailable"})
	}
	var mu sync.Mutex
	var files []codexStartFile
	show := func(text string) { f.setScreen(reviewPane, text) }
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
			if path := codexStartFilePath(str(c.Params["text"])); path != "" {
				b, _ := os.ReadFile(path)
				var file codexStartFile
				_ = json.Unmarshal(b, &file)
				mu.Lock()
				files = append(files, file)
				mu.Unlock()
			}
			show(frame)
		}
	})
	r := codexapptest.ReviewFixture{
		Thread: cmp.Or(thread, startThread), Frame: frame, Composer: cxReady, Loading: cxLoading, MCP: cxMCP,
		Trace: f.trace, Show: show, Code: rpcCode, IsWait: isCodexWaitID, IsReview: isCodexHooksReviewRefusal,
		Sent:      func(string) []map[string]any { return nil },
		Files:     func() []codexStartFile { mu.Lock(); defer mu.Unlock(); return slices.Clone(files) },
		Abandoned: func() int { return len(n.codexAbandoned) },
		Refusal:   func(err error) (string, map[string]any) { return refusalOf(t, err) },
		Release: func(prompt string) {
			if !setup.Prepared {
				writeWaitRollout(t, n.home, cwd, startThread, time.Now(), prompt)
				show("› " + prompt + "\n\n" + cxReady)
			} else {
				show(cxReady)
			}
		},
		After: func(fn func(string, []string)) {
			f.after(func(c herdrCall) {
				if str(c.Params["pane_id"]) != reviewPane {
					return
				}
				if c.Method == "pane.read" {
					fn(str(c.Params["source"]), nil)
				} else if c.Method == "pane.send_keys" {
					fn(c.Method, keysOf(c))
				}
			})
		},
		Status: func(key proto.StartIdempotencyKey) (proto.StartStatus, error) {
			return n.startRequestStatus(t.Context(), key)
		},
		Receipt: func() (string, string) {
			st, _ := recordtest.Get(n.state, startThread)
			return st.AppMode, st.StartOpID
		},
		Replace: func() {
			f.reply("agent.get", map[string]any{"agent": agentOf("claude", "", proto.StatusIdle, reviewPane, "w1:t2", "w1", cwd, "")})
		},
		LoseKeyReply: func() { f.reply("pane.send_keys", herdrFail{Code: "unavailable", Message: "lost"}) },
	}
	if setup.Owner {
		hub := withFakeHub(t, n)
		r.Answer, r.Cards = hub.answers, hub.interactions
		r.Withdrawals = func() []string {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return slices.Clone(hub.byEvent["interaction.cancel"])
		}
	}
	if rf != nil {
		r.Sent = rf.sent
		r.Used = func() {
			rf.responds(func(method string, p map[string]any) (any, bool) {
				return map[string]any{"data": []any{map[string]any{"id": "existing"}}}, method == "thread/turns/list"
			})
		}
	}
	r.Start = func(ctx context.Context, prompt string, readOnly bool, key proto.StartIdempotencyKey) (proto.Session, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		mode := ""
		if readOnly {
			mode = proto.ModePlan
		}
		if setup.Prepared {
			argv := []string{"codex"}
			if readOnly {
				rf.responds(codexapptest.ReadOnlyReviewServer(remoteRaw))

				var e error
				argv, e = n.codexReadonlyArgs("codex", argv, mode)
				mustNoErr(t, e)
			}
			s, err := n.startCodex(ctx, n.defaultHost().(host.Launcher), cwd, "codex", argv, modelExecution{Model: "example", Effort: "low"}, prompt, "w1", "", mode)
			if err != nil {
				return proto.Session{}, err
			}
			return *s, nil
		}
		res, err := requestCtx(t, ctx, n, "session.start", map[string]any{"cwd": cwd, "launcher": "codex", "permission_mode": mode, "prompt": prompt, "idempotency_key": key, "op_id": key, "todo_creation_id": "sample-todo"})
		if err != nil {
			return proto.Session{}, err
		}
		return decodeSessions(t, []any{res["session"]})[0], nil
	}
	return r
}

func TestCodexPreparedStartHooksReviewFailsPromptly(t *testing.T) {
	codexapptest.CheckPreparedReviewRefusals(t, reviewFixture)
}
func TestCodexUnpreparedStartHooksReviewFailsPromptly(t *testing.T) {
	for name, prompt := range map[string]string{"with a message": "do the task", "without a message": ""} {
		t.Run(name, func(t *testing.T) { codexapptest.CheckReviewRefusal(t, reviewFixture, false, true, false, prompt) })
	}
}
func TestCodexUnpreparedStartHooksReviewCleanupFailure(t *testing.T) {
	codexapptest.CheckReviewRefusal(t, reviewFixture, false, false, true, "do the task")
}
func TestCodexPreparedStartFooterOnlyNegativeControl(t *testing.T) {
	codexapptest.CheckReviewFooter(t, reviewFixture, true)
}
func TestCodexUnpreparedStartFooterOnlyNegativeControl(t *testing.T) {
	codexapptest.CheckReviewFooter(t, reviewFixture, false)
}
func TestCodexReviewPreparedOwnerContinues(t *testing.T) {
	codexapptest.CheckReviewPrepared(t, reviewFixture)
}
func TestCodexReviewOrdinaryStartReceipt(t *testing.T) {
	codexapptest.CheckReviewReceipt(t, reviewFixture)
}
func TestCodexReviewRejectsStaleOrAutomaticAnswers(t *testing.T) {
	codexapptest.CheckReviewFailures(t, reviewFixture)
}
func TestCodexReviewTerminalDismissesOutstandingQuestion(t *testing.T) {
	codexapptest.CheckReviewEmpty(t, reviewFixture)
}
func TestCodexReviewPreparedTerminalResolution(t *testing.T) {
	codexapptest.CheckReviewTerminal(t, reviewFixture)
}

func TestCodexHooksReviewLocalization(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		got := i18n.T(lang, "node-codex-start.hooks_review")
		if strings.TrimSpace(got) == "" || !strings.Contains(got, "Hooks need review") {
			t.Errorf("locale %s hooks_review = %q, want non-empty message mentioning Hooks need review", lang, got)
		}
	}
}

func TestCodexReviewReconnectKeepsOccurrence(t *testing.T) {
	n, _ := testNode(t)
	next, _ := testNode(t)
	share := newResidentShare()
	share.joins(n)
	share.joins(next)
	first := withFakeHub(t, n)
	second := withFakeHub(t, next)
	n.joinReviews()
	first.answers(func(ix proto.Interaction) proto.Resolution {
		n.stopReviews()
		next.joinReviews()
		next.takeReviews()
		n.takeReviews() // its state loads after it ended: the card still goes to the connection after it
		n.peer.Close(rpc.ErrClosed)
		return proto.Resolution{}
	})
	second.answers(func(ix proto.Interaction) proto.Resolution { return codexapptest.ReviewChoice(ix, 1) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	frame := codexstart.PauseReview(codexHooksReviewScreen, codexstart.HooksReview(ctx)).(*codexstart.Review)
	ix := frame.Card(ctx, "sample", remoteRaw, "")
	res := n.askCodexReview(ctx, ix)
	got := second.interactions()
	if len(first.interactions()) != 1 || len(got) != 1 || got[0].ID != ix.ID || !got[0].CreatedAt.Equal(ix.CreatedAt) || res.Answers[ix.Questions[0].Question] != ix.Questions[0].Options[1].Label {
		t.Fatalf("reconnect: %v %v", got, res)
	}
}

// Drive the Orca socket adapter through the same session.start a task uses.
// The fake only materializes the CLI's argv prompt after Escape.
func TestCodexReviewOrcaReadOnlyTask(t *testing.T) {
	withCodexWaits(t)
	f := newOrcaCodexPreferenceFixture(t, map[string][]string{"codex": {"codex"}})
	n := f.n
	h := n.hosts.Get(host.Orca).(*orcaHost)
	procs := &fakeProcs{}
	h.scan = procs.scan
	hub := withFakeHub(t, n)
	var launched, continued atomic.Int32
	hub.answers(func(ix proto.Interaction) proto.Resolution {
		if continued.Load() != 0 {
			t.Error("key before owner consent")
		}
		return codexapptest.ReviewChoice(ix, 1)
	})
	f.o.Handle("terminal.read", func(p map[string]any) any {
		text := strings.Replace(codexHooksReviewScreen, "8 hooks", "13 hooks", 1)
		if continued.Load() != 0 {
			text = "› " + orcaCodexPreferencePrompt + "\n\n" + cxReady
		}
		return orcaRead(text, "")
	})
	f.o.Handle("terminal.send", func(p map[string]any) any {
		text := str(p["text"])
		if text == "\x1b" {
			if p["expectedIncarnationId"] != "inc_1" {
				t.Errorf("unfenced write: %v", p)
			}
			continued.Add(1)
			f.recordError(f.completeRollout())
			clearRolloutCache(filepath.Join(f.home, ".codex"))
		} else {
			launched.Add(1)
			f.recordError(f.capture(text))
			procs.set("tab_1:leaf_1", orca.NewProc(os.Getpid(), "codex", f.cwd, time.Now(), procStartMark(os.Getpid())))
		}
		return map[string]any{"send": map[string]any{"handle": p["terminal"], "accepted": true, "bytesWritten": len(text)}}
	})
	key := proto.NewStartIdempotencyKey(time.Now())
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	res, err := requestCtx(t, ctx, n, "session.start", map[string]any{"launcher": "codex", "permission_mode": "plan", "cwd": f.cwd, "prompt": orcaCodexPreferencePrompt, "idempotency_key": key, "op_id": key})
	mustNoErr(t, err)
	if s := decodeSessions(t, []any{res["session"]})[0]; s.SessionID != startThread || launched.Load() != 1 || continued.Load() != 1 || len(hub.interactions()) != 1 || len(f.handlerErrors) != 0 {
		t.Fatalf("session=%v launches=%d choices=%d errors=%v", s, launched.Load(), continued.Load(), f.handlerErrors)
	}
	if st, _ := recordtest.Get(n.state, startThread); st.AppMode != proto.ModePlan || st.StartOpID != string(key) {
		t.Fatalf("mode=%s op=%s", st.AppMode, st.StartOpID)
	}
	assertNoOrcaSettingsMutations(t, f.o)
}
