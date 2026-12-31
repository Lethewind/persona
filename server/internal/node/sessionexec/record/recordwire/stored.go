//persona:layer contract
package recordwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// GoalPause is the durable ledger needed after a node restart (goalpause). It stores no goal text.
// Offset/Digest identify the exact rollout update that proved the guard's pause. Released says the guard holds no
// pause on this goal, so a pause found now is the owner's own; an older node reads that as "not the guard's pause".
type GoalPause struct {
	Turn       string `json:"turn,omitempty"`
	Offset     int64  `json:"offset,omitempty"`
	Digest     string `json:"digest,omitempty"`
	Generation string `json:"generation,omitempty"`
	Released   bool   `json:"released,omitempty"`
}

// OrcaTerminal ties the session to the original terminal.create receipt
// and birth of the local PTY's root process. The shell environment alone
// cannot identify the terminal because other processes can inherit it.
type OrcaTerminal struct {
	Pane        string               `json:"pane"`
	Workspace   string               `json:"workspace"`
	Handle      string               `json:"handle"`
	Incarnation string               `json:"incarnation"`
	RootPID     int                  `json:"root_pid"`
	RootStart   string               `json:"root_start"`
	TaskID      assistantwire.TaskID `json:"task_id,omitempty"` // Set only when this task created the terminal.
	TaskToken   string               `json:"task_token,omitempty"`
}

// UltracodeSwitch is what a process's switch was last seen at; without one it was not seen yet.
type UltracodeSwitch bool

// UltracodeLoss is when a resume was found to have lost the switch its process before had on. Without one there is
// nothing to tell the user of.
type UltracodeLoss struct{ time.Time }

// Ultracode is independent of effort in Claude Code 2.1.284 and later. Only the
// slash command changes it: neither launch flags nor settings carry a choice.
// The record is an observation of one process, never a preference for a resume.
// It is kept in the session's record only for a session Persona started; of the
// user's own sessions it stays in memory, so they never read as Persona's (#5510).
type Ultracode struct {
	Since  time.Time        `json:"since"`
	Value  *UltracodeSwitch `json:"value,omitempty"`
	At     time.Time        `json:"at,omitempty"`
	LostAt *UltracodeLoss   `json:"lost_at,omitempty"`
	// LostDismissed also cancels a delayed history scan after dismissal or reopening.
	LostDismissed bool `json:"lost_dismissed,omitempty"`
}
