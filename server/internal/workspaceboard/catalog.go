package workspaceboard

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Directory canonicalizes a project path on the owning computer's platform.
func Directory(p string) string {
	if canonical, err := CanonicalCwd(p); err == nil {
		return canonical
	}
	return p
}

// Qualify binds a catalog entry to its computer and canonical project directory.
func Qualify(machine string, w proto.Workspace) proto.Workspace {
	w.Cwd = Directory(w.Cwd)
	if w.Source == "" {
		w.Source = "workspace"
	}
	if w.SourceID == "" {
		w.SourceID = w.ID
	}
	if w.SourceID == "" {
		w.SourceID = w.Cwd
	}
	identity := machine + "\x00" + w.Source + "\x00" + w.SourceID
	if w.Source == "codex_app" || w.Source == proto.SourceClaudeDesktop {
		// A native desktop project can have several roots, each selectable on the board.
		identity += "\x00" + CwdKey(w.Cwd)
	}
	sum := sha256.Sum256([]byte(identity))
	w.ID, w.MachineID = "ws_"+hex.EncodeToString(sum[:12]), machine
	w.HiddenByDirectory = false
	return w
}

// NumberNativePins keeps one computer's native pins (proto.Workspace.PinOrder) numbered 1, 2, … in one order, whatever
// mix of rows the catalog was merged from: the order its node decided (node's rankNativePins), the pins an older node
// gave only a time (pinned_at) after those, newest first, and the rows of a source that failed this time (kept, from the
// snapshot) after the rows listed now, each in its own order. Numbering a catalog that is already consistent changes
// nothing, so a snapshot read back while its computer is unreachable keeps its order.
func NumberNativePins(rows []proto.Workspace, kept map[string]bool) {
	type pin struct {
		row   int
		kept  bool
		order int
		at    time.Time
	}
	var pins []pin
	for i := range rows {
		at, err := time.Parse(time.RFC3339Nano, rows[i].PinnedAt)
		if err != nil {
			at = time.Time{}
		}
		if rows[i].PinOrder <= 0 && at.IsZero() {
			rows[i].PinOrder = 0
			continue
		}
		pins = append(pins, pin{row: i, kept: kept[rows[i].ID], order: max(rows[i].PinOrder, 0), at: at})
	}
	slices.SortStableFunc(pins, func(a, b pin) int {
		switch {
		case a.kept != b.kept:
			if b.kept {
				return -1
			}
			return 1
		case (a.order > 0) != (b.order > 0):
			if a.order > 0 {
				return -1
			}
			return 1
		case a.order > 0:
			return cmp.Compare(a.order, b.order)
		}
		return b.at.Compare(a.at)
	})
	for i, p := range pins {
		rows[p.row].PinOrder = i + 1
	}
}
