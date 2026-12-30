package tuisubmit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// The node writes an owner's message down before it answers the send, one file per message next to the journal. The
// bridge types one message at a time, so the ones behind it exist nowhere else. The process that holds the journal's
// lock moves an accepted message into the journal when it types or settles it.

// ErrInputStopped: the message was sent before the owner pressed Stop, so it is not typed.
var ErrInputStopped = errors.New("it was sent before the conversation was stopped")

// lateReadKeep is how long after its send an unconfirmed or cancelled input stays in the journal once the hub has its
// outcome, for a read that shows later.
const lateReadKeep = 24 * time.Hour

func acceptedDir(path string) string { return strings.TrimSuffix(path, ".json") + ".accepted" }

func acceptedFile(path, id string) string {
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(acceptedDir(path), hex.EncodeToString(sum[:16])+".json")
}

// ownedInput reads the identity the node gave an owner's message; false for any other line.
func ownedInput(line []byte) (tuiPendingInput, bool) {
	var u struct {
		ID    string    `json:"client_msg_id"`
		UUID  string    `json:"uuid"`
		Sent  time.Time `json:"sent_at"`
		HubAt time.Time `json:"hub_input_at"`
	}
	if json.Unmarshal(line, &u) != nil || u.ID == "" || u.UUID == "" || u.Sent.IsZero() {
		return tuiPendingInput{}, false
	}
	return tuiPendingInput{ID: u.ID, Token: u.UUID, Line: slices.Clone(line), Sent: u.Sent, HubAt: u.HubAt}, true
}

// Compare attempts on the same clock. When the hub time survives a
// rewrite, a new local write cannot promote an older receipt.
func (in tuiPendingInput) olderThan(prior tuiPendingInput) bool {
	if !in.HubAt.IsZero() && !prior.HubAt.IsZero() {
		return in.HubAt.Before(prior.HubAt)
	}
	return in.Sent.Before(prior.Sent)
}

func (in tuiPendingInput) behindAccepted(path string) bool {
	held, ok := readAccepted(path, in.ID)
	return ok && in.olderThan(held)
}

func (in tuiPendingInput) releaseAccepted(path string) {
	if held, ok := readAccepted(path, in.ID); ok && held.Token == in.Token {
		ReleaseOwner(path, in.ID)
	}
}

// AcceptInput makes an owner's message durable before anything answers for it. Another line is left alone.
func AcceptInput(path string, line []byte) error {
	return AcceptBridgeInput(path, line, "")
}

// AcceptBridgeInput records the destination of a live write locally. A
// replacement can recover any attempt except those on its own stdin.
func AcceptBridgeInput(path string, line []byte, launch string) error {
	in, ok := ownedInput(line)
	if path == "" || !ok {
		return nil
	}
	if err := os.MkdirAll(acceptedDir(path), 0o700); err != nil {
		return err
	}
	held, exists := readAccepted(path, in.ID)
	if exists && in.olderThan(held) {
		return nil
	}
	in.Launch = launch
	if exists && held.Token == in.Token {
		in.Order = held.Order
		if launch == "" {
			in.Launch = held.Launch
		}
	} else {
		in.Order = nextInputOrder(path, launch, in.Sent)
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return publishInputFile(acceptedFile(path, in.ID), raw, func(tmp, name string) error {
		// Serialize publication with the final check before quarantine.
		unlock, err := managerconf.LockDir(acceptedDir(path))
		if err != nil {
			return err
		}
		defer unlock()
		return os.Rename(tmp, name)
	})
}

// ReleaseInput forgets an accepted message that is answered for elsewhere: refused, or handed to a process that tracks
// nothing.
func ReleaseInput(path string, line []byte) {
	if in, ok := ownedInput(line); ok && path != "" {
		in.releaseAccepted(path)
	}
}

// ReleaseOwner is ReleaseInput by the message's delivery ID.
func ReleaseOwner(path, id string) {
	if path != "" && id != "" {
		_ = os.Remove(acceptedFile(path, id))
	}
}

func readAccepted(path, id string) (in tuiPendingInput, ok bool) {
	raw, err := os.ReadFile(acceptedFile(path, id))
	return in, err == nil && json.Unmarshal(raw, &in) == nil && in.ID == id
}

// accepted lists the messages no one typed yet, oldest first. An unreadable file is set aside, not dropped.
func (j *InputJournal) accepted() []tuiPendingInput {
	dir := acceptedDir(j.path)
	files, _ := os.ReadDir(dir)
	var out []tuiPendingInput
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		name := filepath.Join(dir, f.Name())
		raw, err := os.ReadFile(name)
		var in tuiPendingInput
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || json.Unmarshal(raw, &in) != nil || in.ID == "" {
			_ = os.Rename(name, name+".damaged")
			j.quarantined = true
			continue
		}
		in.Waiting = true
		out = append(out, in)
	}
	orderInputs(out)
	return out
}

// HasInputs says whether the session has a journal or accepted messages to look at.
func HasInputs(path string) bool {
	if path == "" {
		return false
	}
	if _, err := os.Lstat(path); err == nil {
		return true
	}
	files, _ := os.ReadDir(acceptedDir(path))
	return len(files) != 0
}

// SentBefore handles legacy launch specs only. An earlier hub receipt can
// rescue a send after a clock rollback, but clock skew makes this approximate.
// New launches match the destination bridge instead.
func SentBefore(lines [][]byte, start time.Time) [][]byte {
	if start.IsZero() {
		return lines
	}
	return slices.DeleteFunc(lines, func(l []byte) bool {
		in, ok := ownedInput(l)
		return ok && !in.Sent.Before(start) && (in.HubAt.IsZero() || !in.HubAt.Before(start))
	})
}

func readInputMark(name string) (time.Time, error) {
	raw, err := os.ReadFile(name)
	if err != nil {
		return time.Time{}, err
	}
	ns, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, ns), nil
}

// raiseInputMark never moves a mark back, and leaves a later one alone.
func raiseInputMark(name string, at time.Time) error {
	if prior, err := readInputMark(name); err == nil && !prior.Before(at) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	return writeTUIInputFile(name, []byte(strconv.FormatInt(at.UnixNano(), 10)))
}

// StopInputs cancels what was sent up to at, the moment the owner stopped the conversation. Recovery repeats it with
// the recorded moment, which leaves messages sent since alone.
func StopInputs(path string, at time.Time) error {
	if path == "" {
		return nil
	}
	if _, err := os.Stat(path + ".lock"); errors.Is(err, os.ErrNotExist) && !HasInputs(path) {
		return nil
	}
	stopMu.Lock()
	defer stopMu.Unlock()
	return raiseInputMark(path+".stop", at)
}

// PassInputs says that a process without the journal takes messages from at on. What waited until then is not replayed
// after them: it is reported unconfirmed.
func PassInputs(path string, at time.Time) error {
	if !HasInputs(path) {
		return nil
	}
	return raiseInputMark(path+".passed", at)
}

func (j *InputJournal) passed(in tuiPendingInput) bool {
	at, err := readInputMark(j.path + ".passed")
	return err == nil && !in.Sent.After(at)
}

// Settle gives up on messages the owner was told about: they are not replayed, now or after newer ones. A new send under
// the delivery ID of a settled one is an attempt of its own, and takes that one's place.
func (j *InputJournal) Settle(lines [][]byte) ([]devicewire.ModelInputReport, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	next := slices.Clone(j.inputs)
	var settled, told []tuiPendingInput
	for _, line := range lines {
		in, ok := ownedInput(line)
		if !ok {
			continue
		}
		told = append(told, in)
		i := slices.IndexFunc(next, func(p tuiPendingInput) bool { return p.ID == in.ID })
		if i >= 0 && in.olderThan(next[i]) || in.behindAccepted(j.path) {
			continue
		}
		if i < 0 {
			in.Waiting = true
			next, i = append(next, in), len(next)
		}
		if prior := next[i]; prior.Token != in.Token && (prior.Status == tuiInputUnconfirmed || prior.Status == tuiInputCancelled) {
			in.Waiting = true
			next[i] = in.after(prior)
		}
		if next[i].Status == "" {
			next[i].Status, next[i].Line = tuiInputUnconfirmed, nil
			if j.stopped(next[i]) {
				next[i].Status = tuiInputCancelled
			}
			settled = append(settled, next[i])
		}
	}
	if len(settled) != 0 {
		if err := j.save(next); err != nil {
			return nil, err
		}
	}
	for _, in := range told {
		in.releaseAccepted(j.path)
	}
	return inputReports(settled), nil
}

// Reinspect looks again for reads of unconfirmed and cancelled inputs: the process before may have read one after Recover
// looked and before this one began to watch the transcript.
func (j *InputJournal) Reinspect() []devicewire.ModelInputReport {
	j.mu.Lock()
	defer j.mu.Unlock()
	next := slices.Clone(j.inputs)
	found := upgradeReads(next)
	if len(found) == 0 || j.save(next) != nil {
		return nil
	}
	return inputReports(found)
}

func upgradeReads(inputs []tuiPendingInput) (found []tuiPendingInput) {
	for i, in := range inputs {
		if !in.lateRead() {
			continue
		}
		if read, _, _ := in.inspect(); read != "" {
			in.Status, in.ModelLine = tuiInputRead, read
			inputs[i] = in
			found = append(found, in)
		}
	}
	return found
}

// RecoverSession settles a session's journal between processes and says whether anything waits for a new one. It
// changes nothing while a bridge holds the journal (ok is false).
func RecoverSession(ctx context.Context, path string) (waiting, settled, quarantined, ok bool) {
	j, err := OpenInputJournalContext(ctx, path)
	if err != nil {
		return false, false, false, false
	}
	defer j.Close()
	retry, outcomes, err := j.Recover(ctx)
	return len(retry) != 0, len(outcomes) != 0, j.Quarantined(), err == nil
}
