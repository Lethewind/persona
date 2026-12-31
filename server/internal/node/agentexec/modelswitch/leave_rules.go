package modelswitch

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const agentStarting = "the agent is starting"

// CodexBusy says why a switch of a live Codex terminal waits for a later message, "" when it can go now: it waits for
// the user, works (and not only by its host's stale word: turnOver), runs a turn on its app-server, or still starts.
func CodexBusy(status string, turnOver, turnRuns, starting bool) string {
	switch {
	case status == proto.StatusBlocked || status == proto.StatusWorking && !turnOver:
		return "the agent is " + status
	case turnRuns:
		return "the agent is working"
	case starting:
		return agentStarting
	}
	return ""
}

// AgyBusy is CodexBusy for an Antigravity pane, which has no turn of its own to ask: sent is a message it just received.
func AgyBusy(status string, sent, starting bool) string {
	switch {
	case status == proto.StatusBlocked || status == proto.StatusWorking || sent:
		return "the agent is " + firstNonEmpty(status, proto.StatusWorking)
	case starting:
		return agentStarting
	}
	return ""
}

// PickedEffort is the effort a pick asks a start for: none for "auto", which leaves it to the CLI.
func PickedEffort(effort string) string {
	if effort == effortAuto {
		return ""
	}
	return effort
}

// ParkedFolder is the directory an earlier session is resumed in: the first candidate that exists. why says that none
// does.
func ParkedFolder(candidates ...string) (cwd, why string) {
	for _, dir := range candidates {
		if dirExists(dir) {
			return dir, ""
		}
	}
	return "", "its folder cannot be told"
}

// MarkedConfigDir is the directory a shell printed after marker, and whether it printed the marker at all.
func MarkedConfigDir(out, marker string) (string, bool) {
	for line := range strings.SplitSeq(out, "\n") {
		if d, ok := strings.CutPrefix(strings.TrimSpace(line), marker); ok {
			return d, true
		}
	}
	return "", false
}

// A stretch's transcript is read back from the end a page at a time, at most handoffScanPages pages, and keeps at most
// HandoffItemsPerSpan items, the newest of its window.
const (
	HandoffItemsPerSpan = 3000
	handoffPageItems    = 1000
	handoffScanPages    = 20
)

// handoffWindow collects the items within (after, until], newest first.
type handoffWindow struct {
	after, until, newer time.Time
	limit               int
	picked              []proto.Item
}

// take goes through items from the newest back; done says the window is full or its start was passed. An item without a
// time takes the time of the item after it (none: it is the newest).
func (w *handoffWindow) take(items []proto.Item) (done bool) {
	for i := len(items) - 1; i >= 0; i-- {
		at := items[i].TS
		if at.IsZero() {
			at = w.newer
		} else {
			w.newer = at
		}
		if !w.until.IsZero() && (at.IsZero() || at.After(w.until)) {
			continue
		}
		if !w.after.IsZero() && !at.IsZero() && !at.After(w.after) {
			return true
		}
		if w.picked = append(w.picked, items[i]); len(w.picked) == w.limit {
			return true
		}
	}
	return false
}

func (w *handoffWindow) oldestFirst() []proto.Item {
	slices.Reverse(w.picked)
	return w.picked
}

// PickHandoffItems selects up to limit items within (after, until], oldest first.
func PickHandoffItems(items []proto.Item, after, until time.Time, limit int) []proto.Item {
	if limit <= 0 {
		return nil
	}
	w := handoffWindow{after: after, until: until, limit: limit}
	w.take(items)
	return w.oldestFirst()
}

// ReadHandoffItems are sp's items, oldest first, read with page: the items before a sequence number (0: the newest),
// and whether there are older ones.
func ReadHandoffItems(sp HandoffSpan, page func(before, limit int) ([]proto.Item, bool)) []proto.Item {
	w := handoffWindow{after: sp.After, until: sp.Until, limit: HandoffItemsPerSpan}
	before := 0
	for range handoffScanPages {
		items, more := page(before, handoffPageItems)
		if w.take(items) || !more || len(items) == 0 || items[0].Seq <= 1 {
			break
		}
		before = items[0].Seq
	}
	return w.oldestFirst()
}

// Add puts a stretch's items in the note and names its transcript at path ("": none). A session listed twice is named
// once, where it ran last.
func (n *handoffNote) Add(agent, session, path string, items []proto.Item) {
	if len(items) == 0 {
		return
	}
	n.Items = append(n.Items, items...)
	if path == "" {
		return
	}
	n.Transcripts = slices.DeleteFunc(n.Transcripts, func(t prompts.EngineHandoffTranscript) bool { return t.Session == session })
	n.Transcripts = append(n.Transcripts, prompts.EngineHandoffTranscript{Engine: EngineName(agent), Session: session, Path: path})
}
