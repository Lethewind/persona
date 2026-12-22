package workspace

import (
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/machineops/local/fileinfo"
	"github.com/nwverse/persona/server/internal/node/larkgate"
)

// fileInfoSys reads the platform owner/timestamp core. The implementation and its per-OS statx /
// birth-time handling live in machineops/local/fileinfo; this maps that core value onto the
// larkgate.FileOwner shape the node shares with the Lark gate engine.
func FileInfoSys(info os.FileInfo, path string) FileOwner {
	o := fileinfo.Sys(info, path)
	return larkgate.FileOwner{
		UID:        o.UID(),
		GID:        o.GID(),
		OK:         o.OK(),
		Ctime:      o.ChangeTime(),
		Birth:      o.Birth(),
		BirthKnown: o.BirthKnown(),
	}
}

// fileChangeTime is the platform status-change time (ctime).
func FileChangeTime(info os.FileInfo) time.Time { return fileinfo.ChangeTime(info) }
