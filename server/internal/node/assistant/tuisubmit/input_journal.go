package tuisubmit

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/secretkey"
	"github.com/nwverse/persona/server/internal/wireids"
)

type tuiInputStatus = devicewire.ModelInputState

const (
	tuiInputRead        = devicewire.ModelInputRead
	tuiInputUnconfirmed = devicewire.ModelInputUnconfirmed
	tuiInputCancelled   = devicewire.ModelInputCancelled
)

const tuiRecoveryWait = time.Second

type tuiPendingInput struct {
	Launch    string          `json:"launch,omitempty"`
	Order     time.Time       `json:"order,omitzero"`
	ID        string          `json:"id"`
	Token     string          `json:"token"`
	Line      json.RawMessage `json:"line,omitempty"`
	Sent      time.Time       `json:"sent"`
	HubAt     time.Time       `json:"hub_input_at,omitzero"`
	Path      string          `json:"path,omitempty"`
	Offset    int64           `json:"offset,omitempty"`
	Anchor    [32]byte        `json:"anchor"`
	PanePID   int             `json:"pane_pid,omitempty"`
	PaneStart string          `json:"pane_start,omitempty"`
	PaneBoot  string          `json:"pane_boot,omitempty"`
	Retried   bool            `json:"retried,omitempty"`
	Waiting   bool            `json:"waiting,omitempty"` // accepted, never typed
	Status    tuiInputStatus  `json:"status,omitempty"`
	ModelLine string          `json:"model_line,omitempty"`
	// Earlier attempts typed under the same delivery ID, newest first: only where their read would show.
	Earlier []tuiPendingInput `json:"earlier,omitempty"`
}

// earlierKeep bounds the earlier attempts of one message.
const earlierKeep = 4

// A bridge holds the session lock for its lifetime. Its child must also be
// gone before a replacement can conclude that the transcript stopped growing.
type InputJournal struct {
	launch      string
	mu          sync.Mutex
	path        string
	lock        *os.File
	inputs      []tuiPendingInput
	quarantined bool
}

func OpenInputJournal(path string) (*InputJournal, error) {
	return OpenInputJournalContext(context.Background(), path)
}

func OpenInputJournalContext(ctx context.Context, path string) (*InputJournal, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*tuiRecoveryWait)
	defer cancel()
	lock, err := lockTUIInputs(ctx, path+".lock")
	if err != nil {
		return nil, err
	}
	j := &InputJournal{path: path, lock: lock}
	if err := j.load(); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return j, nil
}

// PrepareInputJournal leaves the bridge holding the journal only when it can
// safely track new inputs. The bridge can start without recovery on error.
func PrepareInputJournal(ctx context.Context, path string) (*InputJournal, [][]byte, []devicewire.ModelInputReport, error) {
	return PrepareBridgeInputs(ctx, path, "", time.Time{})
}

// PrepareBridgeInputs leaves inputs addressed to this launch for stdin, including
// when the interactive launch fails and print mode takes over.
func PrepareBridgeInputs(ctx context.Context, path string, launch string, started time.Time) (*InputJournal, [][]byte, []devicewire.ModelInputReport, error) {
	begun := time.Now()
	j, err := OpenInputJournalContext(ctx, path)
	if err != nil {
		if ctx.Err() == nil {
			err = errors.Join(err, PassInputs(path, begun))
		}
		return nil, nil, nil, err
	}
	j.launch = launch
	lines, outcomes, err := j.Recover(ctx)
	j.launch = ""
	if err != nil {
		if ctx.Err() == nil {
			err = errors.Join(err, PassInputs(path, begun))
		}
		_ = j.Close()
		return nil, nil, nil, err
	}
	if launch == "" {
		lines = SentBefore(lines, started)
	}
	return j, lines, outcomes, nil
}

func readTUIInputs(path string) ([]tuiPendingInput, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("input journal is not a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var inputs []tuiPendingInput
	if err := json.Unmarshal(data, &inputs); err != nil {
		return nil, err
	}
	return inputs, nil
}

func (j *InputJournal) load() error {
	inputs, err := readTUIInputs(j.path)
	switch {
	case err == nil:
		j.inputs = inputs
	case errors.Is(err, os.ErrNotExist):
	default:
		damaged := j.path + ".damaged-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		if err := os.Rename(j.path, damaged); err != nil {
			return fmt.Errorf("preserve damaged input journal: %w", err)
		}
		j.quarantined = true
		return secretkey.SyncDir(filepath.Dir(j.path))
	}
	return nil
}

func (j *InputJournal) Quarantined() bool { return j.quarantined }

func writeTUIInputFile(path string, data []byte) error {
	return publishInputFile(path, data, os.Rename)
}

func publishInputFile(path string, data []byte, publish func(string, string) error) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".input-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := publish(f.Name(), path); err != nil {
		return err
	}
	return secretkey.SyncDir(dir)
}

func (j *InputJournal) save(inputs []tuiPendingInput) error {
	inputs = unacknowledgedInputs(j.path, inputs)
	raw, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	if err := writeTUIInputFile(j.path, raw); err != nil {
		return err
	}
	j.inputs = inputs
	return nil
}

func (j *InputJournal) stopped(in tuiPendingInput) bool {
	return inputStopped(j.path, in)
}

func inputStopped(path string, in tuiPendingInput) bool {
	at, err := readInputMark(path + ".stop")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return true
	}
	if !in.HubAt.IsZero() {
		mark, readErr := readHubStop(path)
		if readErr != nil {
			return true
		}
		// A later local-only Stop adds a cutoff. It cannot revoke a hub Stop.
		// The paired local time itself is only for messages without hub time.
		if !mark.Hub.IsZero() {
			if !in.HubAt.After(mark.Hub) {
				return true
			}
			if err != nil || !at.After(mark.Local) {
				return false
			}
		}
	}
	return err == nil && !in.Sent.After(at)
}

// stage takes the replay budget durably before the first keystroke. If the
// process dies between this write and the paste, its successor leaves the
// outcome unconfirmed.
func (j *InputJournal) stage(in tuiPendingInput, path string, pane InputPane) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	next := append([]tuiPendingInput(nil), j.inputs...)
	i := slices.IndexFunc(next, func(prior tuiPendingInput) bool { return prior.ID == in.ID })
	stopped := j.stopped(in)
	if i >= 0 && in.olderThan(next[i]) || in.behindAccepted(j.path) {
		in.releaseAccepted(j.path)
		if stopped {
			return false, ErrInputStopped
		}
		return false, nil
	}
	if held, ok := readAccepted(j.path, in.ID); ok && held.Token == in.Token {
		in.Order = held.Order
	} else if i >= 0 && next[i].Token == in.Token {
		in.Order = next[i].Order
	}
	fresh := i < 0 || j.sentAgain(next[i], in)
	switch {
	case fresh && in.Retried:
		// Cleanup can remove the original row while an earlier recovery still
		// holds a replay candidate. Only an existing pending row authorizes a
		// replay, or a message still accepted: that one was never typed, so
		// this is its first try.
		if held, ok := readAccepted(j.path, in.ID); !ok || held.Token != in.Token {
			return false, nil
		}
		in.Retried = false
	case fresh:
	case in.Retried:
		if prior := next[i]; prior.Retried || prior.Status != "" || prior.Token != in.Token {
			return false, nil
		}
	default:
		// The same message again. It goes in only when its earlier copy was
		// given up on without being typed.
		if prior := next[i]; !stopped && (prior.Status != tuiInputUnconfirmed || !prior.Waiting) {
			in.releaseAccepted(j.path)
			return false, nil
		}
	}
	if stopped {
		if i >= 0 && next[i].Status == tuiInputRead {
			return false, nil
		}
		in.Waiting = true
		if i >= 0 {
			in = in.after(next[i])
		}
		in.Status, in.Line = tuiInputCancelled, nil
	} else {
		if i >= 0 {
			in.Earlier = in.after(next[i]).Earlier
		}
		in.Path, in.PanePID, in.PaneStart, in.PaneBoot = path, pane.pid, pane.start, pane.boot
		in.Offset, in.Anchor = tuiTranscriptAnchor(path)
	}
	if i < 0 {
		next = append(next, in)
	} else {
		next[i] = in
	}
	if err := j.save(next); err != nil {
		return false, err
	}
	in.releaseAccepted(j.path)
	if stopped {
		return false, ErrInputStopped
	}
	return true, nil
}

func (j *InputJournal) recover(ctx context.Context, gone func(InputPane) bool) ([]tuiPendingInput, []tuiPendingInput, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	wait, cancel := context.WithTimeout(ctx, tuiRecoveryWait)
	defer cancel()
	panes := make(map[InputPane]struct{})
	for _, in := range j.inputs {
		if in.Status == "" && in.PanePID > 1 && !j.stopped(in) {
			panes[InputPane{pid: in.PanePID, start: in.PaneStart, boot: in.PaneBoot}] = struct{}{}
		}
	}
	settled := waitTUIRecovery(wait, func() bool {
		for pane := range panes {
			if gone(pane) {
				delete(panes, pane)
			}
		}
		return len(panes) == 0
	})
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	next := append([]tuiPendingInput(nil), j.inputs...)
	changed := len(upgradeReads(next)) != 0
	verdicts := make([]inputEvidence, len(next))
	var lastRead time.Time
	for i, in := range next {
		if in.Status == "" {
			verdicts[i].read, verdicts[i].cancelled, verdicts[i].queued = in.inspect()
		}
		if in.Status == tuiInputRead || verdicts[i].read != "" {
			if order := in.readOrder(); order.After(lastRead) {
				lastRead = order
			}
		}
	}
	// A message never goes in after a newer one that was read.
	late := func(in tuiPendingInput) bool { return j.passed(in) || in.orderTime().Before(lastRead) }
	var retry []tuiPendingInput
	for i, in := range next {
		if in.Status != "" {
			continue
		}
		switch seen := verdicts[i]; {
		case seen.read != "":
			in.Status, in.ModelLine = tuiInputRead, seen.read
		case seen.cancelled || j.stopped(in):
			in.Status = tuiInputCancelled
		case settled && seen.queued && in.PanePID > 1 && !in.Retried && !late(in):
			in.Retried = true
			retry = append(retry, in)
			continue
		default:
			in.Status = tuiInputUnconfirmed
		}
		in.Line = nil
		next[i], changed = in, true
	}
	var moved []tuiPendingInput
	for _, in := range j.accepted() {
		if j.launch != "" && in.Launch == j.launch {
			continue
		}
		i := slices.IndexFunc(next, func(prior tuiPendingInput) bool { return prior.ID == in.ID })
		switch {
		case i >= 0 && !j.sentAgain(next[i], in):
			moved = append(moved, in)
			continue
		case j.stopped(in):
			in.Status = tuiInputCancelled
		case !settled || late(in):
			in.Status = tuiInputUnconfirmed
		default:
			retry = append(retry, in)
			continue
		}
		in.Line, changed, moved = nil, true, append(moved, in)
		if i >= 0 {
			next[i] = in.after(next[i])
		} else {
			next = append(next, in)
		}
	}
	orderInputs(retry)
	kept := unacknowledgedInputs(j.path, slices.Clone(next))
	if changed || len(kept) != len(next) {
		if err := j.save(next); err != nil {
			return nil, nil, err
		}
	}
	for _, in := range moved {
		in.releaseAccepted(j.path)
	}
	return retry, unreportedInputs(j.path, kept), nil
}

// sentAgain says in is a new send of the settled prior under the same delivery ID, not a copy of it. After a
// cancellation only one that comes once the hub has the cancellation counts.
func (j *InputJournal) sentAgain(prior, in tuiPendingInput) bool {
	return prior.Token != in.Token && !in.olderThan(prior) && (prior.Status == tuiInputUnconfirmed ||
		prior.Status == tuiInputCancelled && reportedInputs(j.path)(prior))
}

// after is in, which takes the place of prior, with what can still show that prior or an attempt before it was read. A
// copy of prior is still the same attempt.
func (in tuiPendingInput) after(prior tuiPendingInput) tuiPendingInput {
	if in.Token == prior.Token {
		return prior
	}
	in.Earlier = slices.Clone(prior.Earlier)
	if !prior.Waiting {
		typed := tuiPendingInput{ID: prior.ID, Token: prior.Token, Sent: prior.Sent, Order: prior.Order, Path: prior.Path, Offset: prior.Offset, Anchor: prior.Anchor}
		in.Earlier = slices.Insert(in.Earlier, 0, typed)
	}
	in.Earlier = in.Earlier[:min(len(in.Earlier), earlierKeep)]
	return in
}

// lateRead says a read of the settled in can still show: it or an attempt before it was typed, and no read was found yet.
func (in tuiPendingInput) lateRead() bool {
	return in.Status == tuiInputUnconfirmed || in.Status == tuiInputCancelled && (!in.Waiting || len(in.Earlier) != 0)
}

// modelLine is the row's ID when it is the model input of any attempt.
func (in tuiPendingInput) modelLine(row tuiDeliveryRow) string {
	id := row.modelLine("Persona delivery reference: " + in.Token)
	for _, e := range in.Earlier {
		id = cmp.Or(id, e.modelLine(row))
	}
	return id
}

// inspect looks for the attempt in, and for a read of the ones before it.
func (in tuiPendingInput) inspect() (read string, cancelled, queued bool) {
	read, cancelled, queued, _ = in.inspectAttempt()
	for _, e := range in.Earlier {
		if read == "" {
			read, _, _, _ = e.inspectAttempt()
		}
	}
	return read, cancelled, queued
}

// Use the recovery order of the newest attempt known to have been read.
// If its transcript is unavailable, conservatively use the last attempt.
func (in tuiPendingInput) readOrder() time.Time {
	if len(in.Earlier) == 0 {
		return in.orderTime()
	}
	for _, attempt := range slices.Insert(slices.Clone(in.Earlier), 0, in) { // newest first
		read, _, _, checked := attempt.inspectAttempt()
		if read != "" {
			return attempt.orderTime()
		}
		if !checked && !attempt.Waiting { // it can have been read; one never typed cannot
			break
		}
	}
	return in.orderTime()
}

type inputEvidence struct {
	read              string
	cancelled, queued bool
}

func waitTUIRecovery(ctx context.Context, ready func() bool) bool {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		if ready() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
	return false
}

func tuiTranscriptAnchor(path string) (int64, [32]byte) {
	f, err := os.Open(path)
	if err != nil {
		return -1, [32]byte{}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return -1, [32]byte{}
	}
	digest, ok := tuiAnchorAt(f, st.Size())
	if !ok {
		return -1, [32]byte{}
	}
	return st.Size(), digest
}

func tuiAnchorAt(f *os.File, end int64) ([32]byte, bool) {
	buf := make([]byte, min(4096, end))
	_, err := f.ReadAt(buf, end-int64(len(buf)))
	return sha256.Sum256(buf), err == nil && (len(buf) == 0 || buf[len(buf)-1] == '\n')
}

func tuiDeliveryMarker(token string) string {
	return "<persona-context>\nPersona delivery reference: " + token + "\n</persona-context>"
}

type tuiDeliveryRow struct {
	Type, Operation, Reason, UUID string
	Timestamp                     time.Time
	Sidechain                     bool `json:"isSidechain"`
	Meta                          bool `json:"isMeta"`
	Content                       string
	Message                       struct {
		Model   string
		Content json.RawMessage
	}
	Attachment struct {
		Type, CommandMode string
		Prompt            json.RawMessage
	}
}

func (r tuiDeliveryRow) modelLine(marker string) string {
	if r.Meta || r.Sidechain || r.UUID == "" {
		return ""
	}
	switch {
	case r.Type == "user" && tuiModelTextHasMarker(r.Message.Content, marker):
		return r.UUID
	case r.Type == "attachment" && r.Attachment.Type == "queued_command" &&
		r.Attachment.CommandMode == "prompt" && tuiModelTextHasMarker(r.Attachment.Prompt, marker):
		return r.UUID
	default:
		return ""
	}
}

// tuiDequeue follows a dequeue, which names no message, to what it took. Claude Code writes the turn's user rows before
// the model's answer, so once the turn has an answer, an input none of its rows carried is still waiting.
type tuiDequeue struct {
	open, opened bool
	at           time.Time
}

func (d *tuiDequeue) take(at time.Time) { *d = tuiDequeue{open: true, at: at} }

func (d *tuiDequeue) follow(r tuiDeliveryRow) {
	switch {
	case !d.open || r.Meta || r.Sidechain:
	case r.Type == "user":
		d.opened = d.opened || tuiModelTextHasMarker(r.Message.Content, "")
	case r.Type == "assistant" && d.opened && r.Timestamp.After(d.at) && r.Message.Model != "" && r.Message.Model != "<synthetic>":
		*d = tuiDequeue{}
	}
}

func tuiModelTextHasMarker(raw json.RawMessage, marker string) bool {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.Contains(text, marker)
	}
	var blocks []tuiBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return false
	}
	for _, block := range blocks {
		if block.Type == "text" && strings.Contains(block.Text, marker) {
			return true
		}
	}
	return false
}

// inspectAttempt requires a complete transcript tail from before the paste. Enqueue
// is evidence of waiting only until a queue mutation or a model input takes it.
// checked is false when the tail could not be read, so nothing is known.
func (in tuiPendingInput) inspectAttempt() (read string, cancelled, queued, checked bool) {
	if in.Offset < 0 {
		return "", false, false, false
	}
	f, err := os.Open(in.Path)
	if err != nil {
		return "", false, false, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() < in.Offset || st.Size()-in.Offset > 64<<20 {
		return "", false, false, false
	}
	if digest, ok := tuiAnchorAt(f, in.Offset); !ok || digest != in.Anchor {
		return "", false, false, false
	}
	tail := bufio.NewReader(io.NewSectionReader(f, in.Offset, st.Size()-in.Offset))
	marker := "Persona delivery reference: " + in.Token
	ambiguous := false
	var dequeue tuiDequeue
	for {
		line, err := tail.ReadBytes('\n')
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return "", cancelled, queued && !ambiguous && !dequeue.open, true
		}
		if err != nil {
			return "", false, false, false
		}
		ours := bytes.Contains(line, []byte(marker))
		evidence := ours || bytes.Contains(line, []byte("queue-operation"))
		if !evidence && !dequeue.open {
			continue
		}
		var row tuiDeliveryRow
		if json.Unmarshal(line, &row) != nil {
			if !evidence {
				continue // another kind of row; the dequeue stays open
			}
			return "", false, false, false
		}
		if id := row.modelLine(marker); id != "" {
			return id, false, false, true
		}
		if row.Type != "queue-operation" {
			if (row.Type == "user" || row.Type == "attachment") && ours {
				ambiguous = true
			}
			dequeue.follow(row)
			continue
		}
		switch row.Operation {
		case "enqueue":
			queued = queued || strings.Contains(row.Content, marker)
		case "remove":
			if strings.Contains(row.Content, marker) {
				cancelled, queued = row.Reason != "absorbed_mid_turn", false
				ambiguous = true
			} else if row.Content == "" && queued {
				ambiguous = true
			}
		case "dequeue":
			if queued {
				dequeue.take(row.Timestamp)
			}
		default:
			ambiguous = ambiguous || queued
		}
	}
}

func (j *InputJournal) observe(line []byte) []tuiPendingInput {
	if !bytes.Contains(line, []byte("Persona delivery reference:")) {
		return nil
	}
	var row tuiDeliveryRow
	if json.Unmarshal(line, &row) != nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	next := append([]tuiPendingInput(nil), j.inputs...)
	var outcomes []tuiPendingInput
	for i, in := range next {
		if in.Status == tuiInputRead { // final; a cancelled one can still turn out read
			continue
		}
		if id := in.modelLine(row); id != "" {
			in.Status, in.ModelLine, in.Line = tuiInputRead, id, nil
			next[i] = in
			outcomes = append(outcomes, in)
		}
	}
	if len(outcomes) == 0 || j.save(next) != nil {
		return nil // recovery can still verify the durable transcript
	}
	return outcomes
}

func (j *InputJournal) Close() error { return j.lock.Close() }

// StageLine persists the input and then tells the bridge what identity to put
// in the prompt. Messages without an owner delivery ID pass through unchanged.
func (j *InputJournal) StageLine(line []byte, path string, pane InputPane, retry bool) (string, bool, error) {
	in, ok := ownedInput(line)
	if !ok {
		return "", true, nil
	}
	in.Retried = retry
	send, err := j.stage(in, path, pane)
	return tuiDeliveryMarker(in.Token), send, err
}

// Recover checks the former pane's process and transcript before the bridge
// starts another Claude. The caller stages each returned line before typing.
func (j *InputJournal) Recover(ctx context.Context) ([][]byte, []devicewire.ModelInputReport, error) {
	retry, outcomes, err := j.recover(ctx, tuiPaneProcessGone)
	lines := make([][]byte, 0, len(retry))
	for _, in := range retry {
		lines = append(lines, in.Line)
	}
	return lines, inputReports(outcomes), err
}

func (j *InputJournal) Observe(line []byte) []devicewire.ModelInputReport {
	return inputReports(j.observe(line))
}

func (in tuiPendingInput) report() devicewire.ModelInputReport {
	return devicewire.ModelInputReport{
		ClientMsgID: wireids.ClientMsgID(in.ID), State: in.Status, ModelLine: in.ModelLine,
	}
}

func inputReports(inputs []tuiPendingInput) []devicewire.ModelInputReport {
	var out []devicewire.ModelInputReport
	for _, in := range inputs {
		if in.Status != "" {
			out = append(out, in.report())
		}
	}
	return out
}
