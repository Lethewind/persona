//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReadonlyTaskSafeBashNoCard(t *testing.T) {
	t.Run("safe readonly bash on a strong-readonly claude task needs no card", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, f := readonlyTaskService(t)
			f.launcherList = companionLaunchers()
			setSettings(t, s, func(v *Settings) { v.Main = "readonly-chat" })
			task := readonlyTestTask("")
			task.Launcher = "claude"
			if _, err := s.toolTaskPlan(context.Background(), "readonly-chat", readonlyTaskArgs(t, task)); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			todo := onlyTodo(s)
			if len(todo.Agents) != 1 {
				t.Fatalf("expected dispatched agy agent: %+v", todo)
			}
			agent := todo.Agents[0]
			for _, cmd := range []string{
				"git show HEAD", "find . -name '*.go'", "gh pr checks 42 | head -n 3",
				"docker ps", "jq .status data.json",
				"git diff origin/main...HEAD",
				"git log -n 5 --oneline",
				"gh pr view 123 --json title,body",
				"rg -n readonly server/internal/assistant",
				"git diff | head -n 40",
			} {
				raw, _ := json.Marshal(map[string]string{"command": cmd})
				ix := proto.Interaction{
					ID: "ro-bash-" + cmd, MachineID: agent.MachineID, SessionID: agent.SessionID,
					Cwd: "/code/app", Kind: proto.IxPermission, ToolName: "Bash", ToolInput: raw, ReadPathsVerified: true,
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				r, err := s.nodeInteraction(ctx, ix)
				cancel()
				got, _ := json.Marshal(r)
				if err != nil || string(got) != `{"allow":true}` {
					t.Fatalf("cmd %q: got %s, err=%v, want single-call allow", cmd, got, err)
				}
			}
			if cards := s.workCards(); len(cards) != 0 {
				t.Fatalf("safe readonly bash created cards: %+v", cards)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, ev := range f.told {
				if ev.event == assistantwire.EventFleetInteraction {
					t.Fatal("safe readonly bash emitted a user permission card")
				}
			}
		})
	})

	// Step 1 of a card's route (card_route.go capabilityDecide): a read-only task's write is refused at once with the
	// reason and never becomes a card; a command with no text, an inbox-origin command and an inspection its computer did
	// not check are not the level's to settle, so they still ask. (A writable agent's level: card_route_test.go TestCapabilityDecidesBeforeACard.)
	t.Run("unsafe bash is refused, inbox origin still asks", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			inbox, unproven bool
			cmd, want       string
		}{ // want "deny" or "card"
			{"git commit", false, false, `git commit -m "x"`, "deny"},
			{"gh pr merge", false, false, `gh pr merge 123 --squash`, "deny"},
			{"redirect write", false, false, `git show HEAD > /tmp/out`, "deny"},
			{"credential cat", false, false, `cat .env`, "deny"},
			{"empty command", false, false, ``, "card"},
			{"inbox origin git diff", true, false, `git diff`, "card"},
			{"unchecked git diff", false, true, `git diff`, "card"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s, f := readonlyTaskService(t)
					f.launcherList = companionLaunchers()
					setSettings(t, s, func(v *Settings) { v.Main = "readonly-chat" })
					task := readonlyTestTask("")
					task.Launcher = "claude"
					ctx := context.Background()
					if _, err := s.toolTaskPlan(ctx, "readonly-chat", readonlyTaskArgs(t, task)); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					agent := onlyTodo(s).Agents[0]
					var raw json.RawMessage
					if tc.cmd != "" {
						raw, _ = json.Marshal(map[string]string{"command": tc.cmd})
					}
					ix := proto.Interaction{
						ID: "guarded-bash", MachineID: agent.MachineID, SessionID: agent.SessionID,
						Cwd: "/code/app", Kind: proto.IxPermission, ToolName: "Bash", ToolInput: raw, ReadPathsVerified: !tc.unproven,
					}
					callCtx, cancel := context.WithCancel(ctx)
					defer cancel()
					if tc.inbox {
						callCtx = withInteractionOrigin(callCtx, OriginInbox)
					}
					done := make(chan proto.Resolution, 1)
					go func() {
						r, _ := s.nodeInteraction(callCtx, ix)
						done <- r
					}()
					synctest.Wait()
					s.fleet.mu.Lock()
					card := s.fleet.interactions[ix.ID]
					s.fleet.mu.Unlock()
					switch tc.want {
					case "deny":
						var r proto.Resolution
						select {
						case r = <-done:
						default:
							t.Fatalf("bash %q waited for a card, want refused at once", tc.cmd)
						}
						if card != nil {
							t.Fatalf("bash %q registered a card", tc.cmd)
						}
						if r.Allow == nil || *r.Allow || r.Message == "" {
							t.Fatalf("bash %q: %+v, want refused with its reason", tc.cmd, r)
						}
					default:
						select {
						case r := <-done:
							t.Fatalf("guarded bash %q returned directly: %+v", tc.cmd, r)
						default:
						}
						if card == nil || card.ix.ReadPathsUnconfirmed != tc.unproven {
							t.Fatalf("guarded bash %q did not register an approval card (or got the wrong unconfirmed note)", tc.cmd)
						}
						cancel()
						synctest.Wait()
						if r := <-done; r.Allow != nil || r.Approve != nil {
							t.Fatalf("cancellation granted permissions: %+v", r)
						}
					}
				})
			})
		}
	})
}
