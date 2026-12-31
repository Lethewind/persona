package sessionops_test

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	hi       = `{"text":"hi","text_elements":[],"type":"text"}`
	onThread = `"threadId":"` + thread + `"}`

	start   = `turn/start {"input":[` + hi + `],` + onThread
	steer   = `turn/steer {"expectedTurnId":"turn-1","input":[` + hi + `],` + onThread
	compact = `thread/compact/start {` + onThread
)

// queue is how message id waits behind the thread's turn.
func queue(id string) string {
	return `thread/queue/add {"clientUserMessageId":"` + id + `","input":[` + hi + `],` + onThread
}

// codexOn is a node connected to one app-server whose thread already runs turn, or none, and is as the changes say.
func codexOn(t *testing.T, turn string, changes ...func(*appServer)) *appServer {
	t.Helper()
	n := startNode(t, nil)
	s := n.startAppServer("one", turn)
	for _, change := range changes {
		change(s)
	}
	n.configure(s.as("one"))
	n.untilRow("the thread", thread, func(row proto.Session) bool { return row.Title == s.name })
	return s
}

// tell sends the thread message id, with more's parameters beside it.
func (n *testNode) tell(id string, more map[string]any) reply {
	params := message(id)
	maps.Copy(params, more)
	return n.ask(send, thread, params)
}

// took fails the test unless exactly these requests put something into the app-server's thread.
func (s *appServer) took(t *testing.T, want ...string) {
	t.Helper()
	if have := s.moved(); !slices.Equal(have, want) {
		t.Errorf("app-server %s got\n%s\nwant\n%s", s.name, strings.Join(have, "\n"), strings.Join(want, "\n"))
	}
}

func (s *appServer) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// count is how many requests one of the app-server's lists holds.
func (s *appServer) count(list *[]string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(*list)
}

func failure(code int, message string) map[string]any {
	return map[string]any{"error": map[string]any{"code": code, "message": message}}
}

func unknown(message string) reply { return reply{message: message, data: `{"delivered":"unknown"}`} }

var (
	uploaded = regexp.MustCompile(`"path":"[^"]*/uploads/[^"]*\.png"`)
	made     = regexp.MustCompile(`"clientUserMessageId":"[0-9a-f-]{36}"`)
)

// What an app-server is sent for a message, to the byte, and what the manager reads: a turn of its own in an idle
// thread; behind the turn in one that works, and only then is it reported as queued; into that turn when the message
// asks for it, unless the turn waits for an answer.
func TestSendCodexFields(t *testing.T) {
	picture := map[string]any{"images": []proto.Image{{Mime: "image/png", Data: "aW1n"}}}
	steering := map[string]any{"steer": true}
	const image = `{"path":"…","type":"localImage"}`
	for _, c := range []struct {
		name, turn string
		waits      bool
		more       map[string]any
		want       reply
		sent       string
	}{
		{"idle", "", false, nil, delivered, start},
		{"idle, asked to join a turn", "", false, steering, delivered, start},
		{"idle, asked to wait", "", false, map[string]any{"steer": false}, delivered, start},
		{"idle, with a mode and a model", "", false, map[string]any{"permission_mode": "plan", "model": "m", "effort": "low"}, delivered, start},
		{"idle, with a picture", "", false, picture, delivered, `turn/start {"input":[` + hi + `,` + image + `],` + onThread},
		{"idle, only a picture", "", false, map[string]any{"text": "", "images": picture["images"]}, delivered, `turn/start {"input":[` + image + `],` + onThread},
		{"working", "turn-1", false, nil, queued, queue("m-1")},
		{"working, with a picture", "turn-1", false, picture, queued,
			`thread/queue/add {"clientUserMessageId":"m-1","input":[` + hi + `,` + image + `],` + onThread},
		{"working, without an id", "turn-1", false, map[string]any{"client_msg_id": ""}, queued, queue("…")},
		{"working, joins the turn", "turn-1", false, steering, delivered, steer},
		{"waiting for an answer", "turn-1", true, nil, queued, queue("m-1")},
		{"waiting for an answer, asked to join the turn", "turn-1", true, steering, queued, queue("m-1")},
		{"compact", "", false, map[string]any{"text": " /compact "}, delivered, compact},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := codexOn(t, c.turn, func(s *appServer) { s.waits = c.waits })
			read(t, s.n.tell("m-1", c.more), c.want)
			var have []string
			for _, sent := range s.moved() {
				have = append(have, made.ReplaceAllString(uploaded.ReplaceAllString(sent, `"path":"…"`), `"clientUserMessageId":"…"`))
			}
			if !slices.Equal(have, []string{c.sent}) {
				t.Errorf("the app-server got\n%s\nwant\n%s", strings.Join(have, "\n"), c.sent)
			}
			var files []string
			if c.more["images"] != nil {
				files, _ = filepath.Glob(filepath.Join(filepath.Dir(s.n.socket), "uploads", "*", "*.png"))
				if len(files) != 1 {
					t.Fatalf("the picture is in %v", files)
				}
				if picture, _ := os.ReadFile(files[0]); string(picture) != "img" {
					t.Errorf("the picture holds %q", picture)
				}
			}
			var reports []string
			if c.want == queued {
				reports = []string{`{"session_id":"` + thread + `","client_msg_id":"m-1","queued":true}`}
				if c.more["client_msg_id"] == "" {
					reports = []string{`{"session_id":"` + thread + `","queued":true}`}
				}
			}
			s.n.until("the report of the queued message", func() bool { return len(s.n.events("session.turn")) >= len(reports) })
			if told := s.n.events("session.turn"); !slices.Equal(told, reports) {
				t.Errorf("the manager was told %v, want %v", told, reports)
			}
		})
	}
}

// The first message subscribes the node to the thread, asking for nothing else; the next one finds it subscribed. It
// waits behind the turn the first one started, although the app-server never announced that turn.
func TestSendCodexSubscribesOnce(t *testing.T) {
	s := codexOn(t, "")
	read(t, s.n.tell("m-1", nil), delivered)
	read(t, s.n.tell("m-2", nil), queued)
	s.took(t, start, queue("m-2"))
	s.set(func() {
		if want := []string{`{"excludeTurns":true,` + onThread}; !slices.Equal(s.resumed, want) {
			t.Errorf("the node subscribed with %v, want %v", s.resumed, want)
		}
	})
}

// A skill the message names goes first, as the app-server itself lists it. One another owner picked is refused.
func TestSendCodexSkill(t *testing.T) {
	const owner = "agents:helper"
	for _, c := range []struct{ name, turn, method string }{
		{"a turn of its own", "", `turn/start {"input":[`},
		{"into the turn", "turn-1", `turn/steer {"expectedTurnId":"turn-1","input":[`},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := codexOn(t, c.turn)
			file := filepath.Join(s.n.codexHome, ".agents", "skills", "review", "SKILL.md")
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("---\nname: review\n---\nInstructions\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			s.set(func() {
				s.skills = []map[string]any{{"name": "review", "path": file, "scope": "repo", "enabled": true}}
			})
			var catalog struct{ Skills []struct{ ID string } }
			found := s.n.ask("session.skills", thread, map[string]any{"skill_owner": owner})
			if json.Unmarshal([]byte(found.result), &catalog) != nil || len(catalog.Skills) != 1 {
				t.Fatalf("session.skills: %+v", found)
			}
			text := `<persona-context kind="skill" ref="` + catalog.Skills[0].ID + `">review</persona-context>` + "\nReview"
			if have := s.n.tell("m-1", map[string]any{"text": text, "skill_owner": "agents:other", "steer": true}); have.result != "" || !strings.Contains(have.data, `"delivered":"none"`) {
				t.Errorf("for another owner the manager read %+v", have)
			}
			s.took(t)
			read(t, s.n.tell("m-2", map[string]any{"text": text, "skill_owner": owner, "steer": true}), delivered)
			said, _ := json.Marshal(map[string]any{"type": "text", "text": text, "text_elements": []any{}})
			s.took(t, c.method+`{"name":"review","path":"`+file+`","type":"skill"},`+string(said)+`],`+onThread)
		})
	}
}

// What a turn takes along besides the message: the limits of a session that must only read, and the model and effort
// picked before, which this app-server does not take on their own. Once a turn took them, they are not sent again.
func TestSendCodexTurnSettings(t *testing.T) {
	t.Run("read-only", func(t *testing.T) {
		n := startNodeWith(t, nil, map[string]any{thread: map[string]any{"app_mode": proto.ModePlan}})
		s := n.startAppServer("one", "")
		n.configure(s.as("one"))
		s.joined()
		read(t, n.tell("m-1", nil), delivered)
		s.took(t, `turn/start {"approvalPolicy":"never","input":[`+hi+`],"sandboxPolicy":{"networkAccess":true,"type":"readOnly"},`+onThread)
	})
	t.Run("picked before", func(t *testing.T) {
		s := codexOn(t, "")
		s.set(func() { s.says = map[string]any{"thread/settings/update": failure(-32601, "unknown method")} })
		if picked := s.n.ask("session.modes", thread, map[string]any{"model": "m-9", "effort": "low"}); picked.result == "" {
			t.Fatalf("session.modes: %+v", picked)
		}
		read(t, s.n.tell("m-1", nil), delivered)
		s.end("turn-new")
		read(t, s.n.tell("m-2", nil), delivered)
		s.took(t, `turn/start {"effort":"low","input":[`+hi+`],"model":"m-9",`+onThread, start)
	})
}

// What the manager reads when the app-server fails, and reads again for the same message: one that may have arrived is
// not put to the app-server twice, one that surely did not is.
func TestSendCodexErrors(t *testing.T) {
	joins, waits := map[string]any{"steer": true}, map[string]any{"steer": false}
	const add = "thread/queue/add"
	refused := func(message string) reply { return notSent("codex_refused", message) }
	for _, c := range []struct {
		name, turn, method string
		says               map[string]any
		more               map[string]any
		want               reply
		sent               []string // for each time the manager sends the message
		again              bool     // the second time asks the app-server again
	}{
		{"a turn, invalid request", "", "turn/start", failure(-32600, "no"), nil, unknown("codex: no (-32600)"), []string{start}, false},
		{"a turn, unknown method", "", "turn/start", failure(-32601, "no"), nil, refused("codex: no (-32601)"), []string{start}, true},
		{"a turn, invalid parameters", "", "turn/start", failure(-32602, "no"), nil, refused("codex: no (-32602)"), []string{start}, true},
		{"joining, invalid request", "turn-1", "turn/steer", failure(-32600, "no"), joins, unknown("codex: no (-32600)"), []string{steer}, false},
		{"joining, unknown method", "turn-1", "turn/steer", failure(-32601, "no"), joins, refused("codex: no (-32601)"), []string{steer}, true},
		{"joining, the turn just ended", "turn-1", "turn/steer", failure(-32600, "no active turn to steer"), joins, delivered, []string{steer, start}, false},
		{"waiting, asked to", "turn-1", add, failure(-32600, "no"), waits, refused("codex: no (-32600)"), []string{queue("m-1")}, true},
		{"waiting, left to the node", "turn-1", add, failure(-32600, "no"), nil, delivered, []string{queue("m-1"), steer}, false},
		{"waiting, no receipt", "turn-1", add, map[string]any{"result": map[string]any{}}, nil, unknown("Codex returned no queued message receipt"), []string{queue("m-1")}, false},
		{"compact, invalid request", "", "thread/compact/start", failure(-32600, "no"), map[string]any{"text": "/compact"}, unknown("codex: no (-32600)"), []string{compact}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := codexOn(t, c.turn)
			s.set(func() { s.says = map[string]any{c.method: c.says} })
			read(t, s.n.tell("m-1", c.more), c.want)
			read(t, s.n.tell("m-1", c.more), c.want)
			want := c.sent
			if c.again {
				want = slices.Concat(want, want)
			}
			s.took(t, want...)
			if told := s.n.events("session.turn"); len(told) != 0 {
				t.Errorf("the manager was told %v of a message that does not wait", told)
			}
		})
	}
}

// lookForAppServers has a node that runs already look for the app-servers it was just given, as it does when the blocked
// directories change, and not at its next look, every few seconds. TestInterruptGoesToTheAppServerInPlace waits for that one.
func (n *testNode) lookForAppServers() {
	n.t.Helper()
	n.must("node.configure", map[string]any{"codex_dirs_blocked": []string{"/no-such-codex-home"}})
}

// An app-server that leaves while it takes a message may have it: the manager reads that, and the message goes neither
// to the app-server that is there next nor again on a repeat.
func TestSendCodexGone(t *testing.T) {
	for _, c := range []struct{ name, turn, method, sent string }{
		{"a turn", "", "turn/start", start},
		{"joining", "turn-1", "turn/steer", steer},
		{"waiting", "turn-1", "thread/queue/add", queue("m-1")},
	} {
		t.Run(c.name, func(t *testing.T) {
			more := map[string]any{"steer": c.method == "turn/steer"}
			s := codexOn(t, c.turn)
			s.http.Listener.Close() // it does not come back
			s.set(func() { s.drops = map[string]bool{c.method: true} })
			gone := unknown("codex app-server exited")
			read(t, s.n.tell("m-1", more), gone)
			read(t, s.n.tell("m-1", more), gone)
			read(t, s.n.tell("m-2", more), notSent("codex_read_only", "没有可共享的 app-server 运行入口"))
			s.took(t, c.sent)

			if c.turn != "" {
				return // the next app-server is found the same way whatever was being sent: once is enough
			}
			next := s.n.startAppServer("next", "")
			s.n.configure(next.as("next"))
			s.n.lookForAppServers()
			next.joined()
			read(t, s.n.tell("m-1", more), gone)
			next.took(t)
			read(t, s.n.tell("m-3", nil), delivered)
			next.took(t, start)
		})
	}
}

// The manager gives up on a message the app-server has not answered. The node has no limit of its own: it goes on
// waiting, and the same message sent again, several times at once, waits for that one's outcome.
func TestSendCodexSlowAnswer(t *testing.T) {
	s := codexOn(t, "")
	over := make(chan struct{})
	s.set(func() { s.holds = map[string]chan struct{}{"turn/start": over} })
	patient, giveUp := context.WithCancel(s.n.ctx)
	first := make(chan error, 1)
	params := message("m-1")
	params["session_id"] = thread
	go func() { first <- s.n.hub.Call(patient, send, params, nil) }()
	s.n.until("the turn to be asked for", func() bool { return len(s.moved()) == 1 })
	giveUp()
	if err := <-first; err == nil {
		t.Error("the manager got an answer")
	}
	replies := make(chan reply, 4)
	for range cap(replies) {
		go func() { replies <- s.n.tell("m-1", nil) }()
	}
	close(over)
	for range cap(replies) {
		read(t, <-replies, delivered)
	}
	s.took(t, start)
}

// A message refused before anything is put into the thread.
func TestSendCodexRefused(t *testing.T) {
	turns := func(status string) map[string]any {
		return map[string]any{"result": map[string]any{"thread": map[string]any{"id": thread, "status": map[string]any{"type": status}, "turns": []any{}}}}
	}
	for _, c := range []struct {
		name, turn string
		change     func(*appServer)
		more       map[string]any
		want       reply
	}{
		{"no longer loaded", "", func(s *appServer) {
			s.says = map[string]any{"thread/loaded/list": map[string]any{"result": map[string]any{"data": []string{}}}}
		}, nil, notSent("codex_read_only", "会话已不在原 app-server 中运行，未恢复或新建会话")},
		{"written by another process", "", func(s *appServer) {
			s.says = map[string]any{"thread/resume": failure(-32600, "thread already has an active writer")}
		}, nil, reply{code: "codex_writer_busy", data: `{"delivered":"none","detail":"codex: thread already has an active writer (-32600)"}`}},
		{"a subscription refused", "", func(s *appServer) {
			s.says = map[string]any{"thread/resume": failure(-32600, "no")}
		}, nil, notSent("codex_read_only", "codex: no (-32600)")},
		{"a turn without a known id", "turn-1", func(s *appServer) { s.says = map[string]any{"thread/read": turns("active")} },
			map[string]any{"steer": true}, notSent("codex_busy", "这个轮次仍在运行，但尚未收到轮次标识：稍后再发")},
		{"a bad picture", "", nil, map[string]any{"images": []proto.Image{{Mime: "image/png", Data: "?"}}}, reply{code: "bad_image", data: `{"delivered":"none"}`}},
		{"compact while it works", "turn-1", nil, map[string]any{"text": "/compact"}, notSent("codex_compact_busy", "Codex 正在运行这一轮，等它结束再压缩；这次什么都没发")},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := codexOn(t, c.turn)
			if c.change != nil {
				s.set(func() { c.change(s) })
			}
			have := s.n.tell("m-1", c.more)
			if c.want.message == "" {
				have.message = ""
			}
			read(t, have, c.want)
			s.took(t)
		})
	}
	t.Run("a subagent's thread", func(t *testing.T) {
		s := codexOn(t, "", func(s *appServer) { s.parent = "99999999-2222-4333-8444-555555555555" })
		read(t, s.n.tell("m-1", nil), notSent("codex_read_only", "这个子 Agent 由父 Agent 驱动"))
		s.took(t)
	})
	t.Run("waiting for an answer, the queue refused", func(t *testing.T) {
		s := codexOn(t, "turn-1", func(s *appServer) {
			s.waits, s.says = true, map[string]any{"thread/queue/add": failure(-32601, "no")}
		})
		read(t, s.n.tell("m-1", nil), notSent("codex_refused", "codex: no (-32601)"))
		s.took(t, queue("m-1"))
	})
	t.Run("stopped", func(t *testing.T) {
		n := startNode(t, nil)
		n.writeHistory()
		n.configure()
		n.untilRow("the thread's history", thread, func(row proto.Session) bool { return row.SessionID == thread })
		if have := n.tell("m-1", nil); have.code != "agent_stopped" || have.data != `{"delivered":"none"}` {
			t.Errorf("the manager read %+v", have)
		}
	})
}

// A message waits while the thread's settings are changed. Whoever has the thread by then is looked up again: when that
// is another app-server, or no longer one alone, the message goes to neither.
func TestSendCodexOwnerChangesMeanwhile(t *testing.T) {
	for _, c := range []struct {
		name string
		left bool // the first app-server no longer has the thread
		want reply
	}{
		{"another app-server has it", true, reply{code: proto.CodeModesCodexUnconfirmed, data: `{"delivered":"none"}`}},
		{"two app-servers have it", false, notSent("codex_read_only", "仅查看：多个 app-server 声称运行这个会话，不能确定发送目标")},
	} {
		t.Run(c.name, func(t *testing.T) {
			one, changed := codexOn(t, ""), make(chan struct{})
			n := one.n
			one.set(func() {
				one.holds = map[string]chan struct{}{"thread/settings/update": changed}
				one.says = map[string]any{"thread/settings/update": failure(-32601, "unknown method")}
			})
			picked, sent := make(chan reply, 1), make(chan reply, 1)
			go func() { picked <- n.ask("session.modes", thread, map[string]any{"model": "m-9"}) }()
			n.until("the change of settings", func() bool { return one.count(&one.settled) == 1 })
			go func() { sent <- n.tell("m-1", nil) }()
			n.until("the message to subscribe", func() bool { return one.count(&one.resumed) == 1 })

			if c.left {
				one.set(func() { one.says["thread/loaded/list"] = map[string]any{"result": map[string]any{"data": []string{}}} })
			}
			two := n.startAppServer("two", "")
			n.configure(one.as("one"), two.as("two"))
			n.lookForAppServers()
			n.untilRow("the thread's new owners", thread, func(s proto.Session) bool {
				return c.left && s.Title == "two" && len(s.Routes()) == 0 || !c.left && len(s.Routes()) == 2
			})
			close(changed)
			<-picked
			have := <-sent
			if c.want.message == "" {
				have.message = ""
			}
			read(t, have, c.want)
			one.took(t)
			two.took(t)
		})
	}
}

// The app-server took a change of the permissions but reports others: what a turn may do is not known, and no message
// starts one.
func TestSendCodexUnconfirmedPermissions(t *testing.T) {
	s := codexOn(t, "", func(s *appServer) {
		s.says = map[string]any{
			"configRequirements/read": map[string]any{"result": map[string]any{"requirements": nil}},
			"thread/resume": map[string]any{"result": map[string]any{"thread": map[string]any{"id": thread}, "model": "m", "reasoningEffort": "low",
				"approvalPolicy": "on-request", "approvalsReviewer": "user", "sandbox": map[string]any{"type": "workspaceWrite", "networkAccess": false,
					"writableRoots": []string{}, "excludeSlashTmp": true, "excludeTmpdirEnvVar": true}}},
		}
	})
	n := s.n
	read(t, n.tell("m-1", nil), delivered)
	s.end("turn-new")
	n.untilRow("a choice of permissions", thread, func(row proto.Session) bool {
		return row.Capabilities != nil && row.Capabilities.PermissionModes != 0
	})
	had, picked := s.count(&s.settled), make(chan reply, 1)
	go func() {
		picked <- n.ask("session.modes", thread, map[string]any{"permission_mode": proto.ModeBypass})
	}()
	n.until("the change of permissions", func() bool { return s.count(&s.settled) > had })
	s.tells("thread/settings/updated", map[string]any{"threadSettings": map[string]any{"model": "m", "effort": "low",
		"approvalPolicy": "on-request", "approvalsReviewer": "user", "sandboxPolicy": map[string]any{"type": "readOnly", "networkAccess": false}}})
	if have := <-picked; have.code != proto.CodeModesCodexUnconfirmed {
		t.Fatalf("session.modes: %+v", have)
	}
	have := n.tell("m-2", nil)
	have.message = ""
	read(t, have, reply{code: proto.CodeModesCodexUnconfirmed, data: `{"delivered":"none"}`})
	s.took(t, start)
}

// A turn the app-server refused to start for a message is not the next one: that one began elsewhere, and its row says so.
func TestSendCodexRefusedTurnIsOver(t *testing.T) {
	s := codexOn(t, "")
	s.set(func() { s.says = map[string]any{"turn/start": failure(-32600, "no")} })
	read(t, s.n.tell("m-1", nil), unknown("codex: no (-32600)"))
	s.begin("turn-1")
	s.n.untilRow("a turn begun elsewhere", thread, func(row proto.Session) bool { return row.ExternalTurn() })
}

// Another session's message starts a turn in an idle thread, and never waits behind one or joins it.
func TestSendCodexFromAnotherSession(t *testing.T) {
	for _, turn := range []string{"", "turn-1"} {
		t.Run("turn "+turn, func(t *testing.T) {
			s := codexOn(t, turn)
			have := s.n.ask("session.a2a.send", thread, message("m-1"))
			if turn == "" {
				read(t, have, delivered)
				s.took(t, start)
				return
			}
			read(t, have, notSent("a2a_session_busy", "A2A delivery is waiting for a live, idle session"))
			s.took(t)
		})
	}
}

// Two app-servers have the thread: neither gets a message, unless the manager names one; a name the node does not have
// leads nowhere.
func TestSendCodexThreadOnTwoAppServers(t *testing.T) {
	n := startNode(t, nil)
	one, two := n.startAppServer("one", ""), n.startAppServer("two", "turn-1")
	n.configure(one.as("one"), two.as("two"))
	n.untilRow("both routes", thread, func(s proto.Session) bool { return len(s.Routes()) == 2 })
	read(t, n.tell("m-1", nil), notSent("codex_read_only", "仅查看：多个 app-server 声称运行这个会话，不能确定发送目标"))
	read(t, n.tell("m-1", leased(proto.SessionRouteAppServer, "three")), unavailable(proto.SessionRouteAppServer, "three"))
	one.took(t)
	two.took(t)
	read(t, n.tell("m-1", leased(proto.SessionRouteAppServer, "two")), queued)
	one.took(t)
	two.took(t, queue("m-1"))
	read(t, n.tell("m-2", leased(proto.SessionRouteAppServer, "one")), delivered)
	one.took(t, start)
	two.took(t, queue("m-1"))
}

// A plugin and an app-server both have the thread. The plugin gets the message, unless the manager names the app-server.
func TestSendCodexThreadAlsoInAPlugin(t *testing.T) {
	s := codexOn(t, "")
	n := s.n
	acme := n.connect(takes("acme", nil))
	acme.list(thread)
	asked := `{"client_msg_id":"m-1","session_id":"` + thread + `","text":"hi"}`
	read(t, n.tell("m-1", nil), delivered)
	sent(t, acme, asked)
	s.took(t)
	read(t, n.tell("m-2", leased(proto.SessionRouteAppServer, "one")), delivered)
	sent(t, acme, asked)
	s.took(t, start)
}

// Codex runs in a terminal and its thread on an app-server. Until the node has subscribed there, a message is typed;
// then it goes to the app-server. When the manager names the terminal, only a message for a busy thread still goes to
// the app-server. When it names the app-server, nothing is typed. For a pane that is not the session's the manager reads
// that the agent has stopped, although it runs.
func TestSendCodexInATerminal(t *testing.T) {
	const typed = `agent.prompt {"target":"` + pane + `","text":"hi"}`
	terminal := leased(proto.SessionRouteTerminal, "herdr:"+pane)
	for _, c := range []struct {
		name, turn string
		apart      bool // the app-server refuses the subscription
		more       map[string]any
		want       reply
		sent       []string
		typed      []string
	}{
		{"not subscribed", "", true, nil, delivered, nil, []string{typed}},
		{"idle", "", false, nil, delivered, []string{start}, nil},
		{"working", "turn-1", false, nil, queued, []string{queue("m-1")}, nil},
		{"idle, by the terminal", "", false, terminal, delivered, nil, []string{typed}},
		{"working, by the terminal", "turn-1", false, terminal, queued, []string{queue("m-1")}, nil},
		{"idle, by the app-server", "", false, leased(proto.SessionRouteAppServer, "one"), delivered, []string{start}, nil},
		{"by another pane", "", false, leased(proto.SessionRouteTerminal, "herdr:w9:p9"),
			unavailable(proto.SessionRouteTerminal, "herdr:w9:p9"), nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := startNode(t, nil)
			h := n.startTerminal()
			s := n.startAppServer("one", c.turn)
			if c.apart {
				s.says = map[string]any{"thread/resume": failure(-32600, "no")}
			}
			n.configure(s.as("one"))
			n.untilRow("the thread in its pane", thread, func(row proto.Session) bool {
				if row.PaneID != pane || len(row.Routes()) != 2 {
					return false
				}
				return c.apart && strings.Contains(row.CodexRouteNote, "失败") || row.CodexRoute == "app_server"
			})
			read(t, n.tell("m-1", c.more), c.want)
			s.took(t, c.sent...)
			if have := h.got(); !slices.Equal(have, c.typed) {
				t.Errorf("the pane got %v, want %v", have, c.typed)
			}
		})
	}
}
