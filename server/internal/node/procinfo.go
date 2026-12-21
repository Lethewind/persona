package node

import (
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// alive says whether the process behind a pid file this user's claude or a compatible CLI wrote still runs. A pid now held by
// another user's process is a reused one, not the program that wrote the file (#2141). The cost: a claude run as
// another user that still writes into this user's home (`sudo claude`, sudo keeping HOME on macOS) counts as gone.
func alive(pid int) bool { return osproc.AliveMine(pid) }

// parentPID is pid's parent process.
func parentPID(pid int) (int, error) { return procinfo.Parent(pid) }

// procStartMark is when pid started ("" where the system does not tell, or the process is gone): procinfo.StartMark.
func procStartMark(pid int) string { return procinfo.StartMark(pid) }

// procStartMarkOf is procStartMark where a check on an assistant's pid reads it (localAssistantRoots); tests replace it
// to stand for a pid the system gave to another process.
var procStartMarkOf = procStartMark
