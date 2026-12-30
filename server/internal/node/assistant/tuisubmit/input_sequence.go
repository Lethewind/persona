package tuisubmit

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/managerconf"
)

func (in tuiPendingInput) orderTime() time.Time {
	return cmp.Or(in.Order, in.Sent)
}

// Cache only the last ordering time. A collision or restart just requires
// reading the pending records again. Never use this hint for ownership.
var inputClocks [64]struct {
	sync.Mutex
	path   string
	launch string
	last   time.Time
}

func nextInputOrder(path, launch string, sent time.Time) time.Time {
	slot := &inputClocks[sha256.Sum256([]byte(path))[0]%64]
	slot.Lock()
	defer slot.Unlock()
	if slot.path != path || slot.launch != launch {
		slot.path, slot.launch, slot.last = path, launch, latestInputOrder(path)
	}
	if sent.After(slot.last) {
		slot.last = sent
		return time.Time{} // Sent already sorts correctly.
	}
	if next := slot.last.Add(time.Nanosecond); next.Year() <= 9999 {
		slot.last = next
	}
	return slot.last
}

// A best-effort seed must neither quarantine files outside the journal
// lock nor prevent accepting a tracked message when a read fails.
func latestInputOrder(path string) time.Time {
	var last time.Time
	consider := func(in tuiPendingInput) {
		if at := in.orderTime(); (in.Status == "" || in.Status == tuiInputRead) && at.After(last) {
			last = at
		}
	}
	inputs, _ := readTUIInputs(path)
	for _, in := range inputs {
		consider(in)
	}
	dir := acceptedDir(path)
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if f.Type().IsRegular() && strings.HasSuffix(f.Name(), ".json") {
			raw, err := os.ReadFile(filepath.Join(dir, f.Name()))
			var in tuiPendingInput
			if err == nil && json.Unmarshal(raw, &in) == nil {
				consider(in)
			}
		}
	}
	return last
}

// heldInput is the accepted record of line's own attempt. It is zero when there is none.
func heldInput(path string, line []byte) tuiPendingInput {
	in, ok := ownedInput(line)
	if !ok || path == "" {
		return tuiPendingInput{}
	}
	if held, ok := readAccepted(path, in.ID); ok && held.Token == in.Token {
		return held
	}
	return tuiPendingInput{}
}

// reacceptInput puts back the record held before line was released, when nothing took it after all. Accepting the line
// anew would give it a place behind the messages sent after it. A new attempt accepted meanwhile stays.
func reacceptInput(path string, line []byte, held tuiPendingInput) error {
	if held.ID == "" {
		var ok bool
		if held, ok = ownedInput(line); !ok || path == "" {
			return nil
		}
		held.Order = nextInputOrder(path, "", held.Sent)
	}
	raw, err := json.Marshal(held)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(acceptedDir(path), 0o700); err != nil {
		return err
	}
	// A resend can arrive even while the temporary file is being synced.
	// Publish only into an empty slot, without comparing either clock.
	return publishInputFile(acceptedFile(path, held.ID), raw, func(tmp, name string) error {
		if err := os.Link(tmp, name); !errors.Is(err, os.ErrExist) {
			return err
		}
		if _, ok := readAccepted(path, held.ID); ok {
			return nil
		}
		return repairAccepted(path, held.ID, tmp)
	})
}

// A resend may have replaced the unreadable file since the first check.
// Recheck under the same directory lock used by AcceptBridgeInput.
func repairAccepted(path, id, tmp string) error {
	unlock, err := managerconf.LockDir(acceptedDir(path))
	if err != nil {
		return err
	}
	defer unlock()
	if _, ok := readAccepted(path, id); ok {
		return nil
	}
	name := acceptedFile(path, id)
	if err := os.Rename(name, name+".damaged"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Link(tmp, name)
}

// Start with acceptance order. Reorder only the slots with hub times so
// mixed receipts never require a pairwise choice between different clocks.
func orderInputs(inputs []tuiPendingInput) {
	slices.SortFunc(inputs, func(a, b tuiPendingInput) int {
		return cmp.Or(a.orderTime().Compare(b.orderTime()), cmp.Compare(a.ID, b.ID))
	})
	var known []tuiPendingInput
	for _, in := range inputs {
		if !in.HubAt.IsZero() {
			known = append(known, in)
		}
	}
	slices.SortStableFunc(known, func(a, b tuiPendingInput) int { return a.HubAt.Compare(b.HubAt) })
	for i := range inputs {
		if !inputs[i].HubAt.IsZero() {
			inputs[i], known = known[0], known[1:]
		}
	}
}
