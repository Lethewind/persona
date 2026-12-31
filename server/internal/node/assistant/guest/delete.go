package guest

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Deletion is an authorized room cleanup. A rejected request cannot cancel
// recovery, revoke a runtime start or touch the transcript.
type Deletion struct {
	rows                             *record.Store
	session, dir, transcript, revoke string
	runtime                          bool
}

func (r Deletion) SessionID() string { return r.session }

// CheckDeletion verifies both the path and the session's ownership.
func (d Sessions) CheckDeletion(params json.RawMessage, runtimeIDs *lazyre.Regexp, transcriptPath func(string) string) (Deletion, error) {
	rawDir, sessionID, err := nodekit.ParseGuestDelete(params, execassistant.MeetingRoomDir, nodeclient.ValidSessionID, runtimeIDs.MatchString)
	if err != nil {
		return Deletion{}, err
	}
	dir := AssistantDirOf(d.paths.dir, d.paths.home, rawDir)
	isRuntime := !nodeclient.ValidSessionID(sessionID)
	transcript := ""
	if !isRuntime {
		transcript = transcriptPath(sessionID)
	}
	stCwd, _, _, stRoom, known := d.row(sessionID)
	revokedInfoForRoom := func() (string, string, bool) { return d.rows.RevokedGuestInfo(sessionID) }
	listedInfo := func() (string, bool, bool) { return d.runtime.GuestLocation(sessionID, true) }
	listedMatched, listedRowCwd, revokedMatched, err := nodekit.CheckGuestDeleteRoom(
		dir, execassistant.GuestMeeting, transcript, execassistant.ClaudeProjectName(dir), isRuntime, known, stRoom, stCwd,
		revokedInfoForRoom, listedInfo, execassistant.FoldGuestPath)
	if err != nil {
		return Deletion{}, err
	}
	r := Deletion{rows: d.rows, session: sessionID, dir: dir, transcript: transcript, runtime: isRuntime}
	if isRuntime && (known || listedMatched || revokedMatched) {
		r.revoke = cmp.Or(stCwd, listedRowCwd, dir)
	}
	return r, nil
}

// Remove runs after recovery has been cancelled. Claude writes its last lines
// as it exits, so removing the transcript before stopping it can restore the
// owner's last question (#4665).
func (r Deletion) Remove(stop func(string, bool) bool) error {
	if r.runtime {
		if r.revoke != "" {
			r.rows.RevokeGuest(r.session, execassistant.GuestMeeting, r.revoke)
			stop(r.session, true)
		}
	} else {
		if stop(r.session, false) {
			return errors.New("the room's process is still running")
		}
		if err := nodekit.RemoveClaudeTranscriptFiles(r.transcript, r.session); err != nil {
			return err
		}
	}
	return os.RemoveAll(r.dir)
}
