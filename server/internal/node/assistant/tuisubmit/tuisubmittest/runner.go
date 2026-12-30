package tuisubmittest

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
)

// CheckRunnerInput writes during startup after handing the runner to a replacement node.
func CheckRunnerInput(t *testing.T, adopt func(agentexec.ProcessStart) *assistant.Process, send func(*assistant.Process, agentexec.ProcessInput) error) {
	t.Helper()
	for _, launch := range []string{"live", ""} {
		t.Run(map[bool]string{true: "legacy", false: "current"}[launch == ""], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "inputs.json")
			started := time.Now()
			pipe := &written{}
			p := adopt(agentexec.ProcessStart{Agent: "claude", TUI: true, Stdin: pipe, InputJournal: path, InputLaunch: launch})
			if err := send(p, agentexec.ProcessInput{RecoverID: "A", Content: agentexec.MessageContent(`"A"`)}); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				id   string
				want int
			}{{launch, 0}, {"replacement", 1}} {
				j, replay, out, err := tuisubmit.PrepareBridgeInputs(t.Context(), path, tc.id, started)
				if err != nil {
					t.Fatal(err)
				}
				j.Close()
				if len(out) != 0 || len(replay) != tc.want || len(pipe.line) == 0 {
					t.Fatalf("launch %q: replay=%q reports=%v stdin=%q", tc.id, replay, out, pipe.line)
				}
			}
		})
	}
}
