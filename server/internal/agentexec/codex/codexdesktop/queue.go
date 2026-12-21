// Package codexdesktop handles Desktop thread history and the native queue protocol.
//
//persona:layer library
package codexdesktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/codex"
)

// HasFlag recognizes a complete option in the bundled CLI help.
func HasFlag(help, flag string) bool {
	for _, field := range strings.Fields(help) {
		field = strings.Trim(field, "[],")
		if field == flag || strings.HasPrefix(field, flag+"=") {
			return true
		}
	}
	return false
}

// AppBundle returns the enclosing macOS app, if any.
func AppBundle(cli string) string {
	for dir := filepath.Dir(cli); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if name := filepath.Base(dir); name == "Codex.app" || name == "ChatGPT.app" {
			return dir
		}
	}
	return ""
}

// Args builds the CLI fallback only when the message identity and input can be preserved.
func Args(help, thread, id string, texts, images []string, legacyOwner func() bool) ([]string, error) {
	if id != "" && !HasFlag(help, "--client-user-message-id") {
		return nil, errors.New("This Codex queue CLI cannot preserve the message ID")
	}
	args := []string{"queue"}
	if HasFlag(help, "--thread") {
		args = append(args, "--thread", thread)
	} else {
		if legacyOwner == nil || !legacyOwner() {
			return nil, errors.New("Legacy Codex queue requires a verified desktop thread owner")
		}
		args = append(args, "--resume", thread)
	}
	for _, path := range images {
		if !HasFlag(help, "--image") {
			return nil, errors.New("This Codex queue CLI cannot deliver these attachments; update Codex")
		}
		args = append(args, "--image", path)
	}
	if id != "" {
		args = append(args, "--client-user-message-id", id)
	}
	text := strings.Join(texts, "\n\n")
	if HasFlag(help, "--message") {
		args = append(args, "--message="+text)
	} else {
		args = append(args, "--", text)
	}
	return args, nil
}

// Receipt checks whether the CLI acknowledged this specific submission.
func Receipt(output, thread, clientID string) bool {
	type receipt struct {
		ID       string `json:"id"`
		Thread   string `json:"threadId"`
		ClientID string `json:"clientUserMessageId"`
	}
	var ack struct {
		QueuedSubmission receipt `json:"queuedSubmission"`
		Result           struct {
			QueuedSubmission receipt `json:"queuedSubmission"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(output), &ack) == nil {
		r := ack.QueuedSubmission
		if r.ID == "" {
			r = ack.Result.QueuedSubmission
		}
		return r.ID != "" && (r.Thread == "" || r.Thread == thread) && (clientID == "" || r.ClientID == clientID)
	}
	if clientID != "" {
		return false
	}
	switch strings.ToLower(output) {
	case "queued", "message queued", "message queued.":
		return true
	}
	return strings.EqualFold(output, "Queued message for thread "+thread)
}

// Run distinguishes a definite rejection from an uncertain delivery after startup.
func Run(cmd *exec.Cmd, thread, id string) (rejected bool, err error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return true, fmt.Errorf("Could not start codex queue: %v", err)
	}
	err = cmd.Wait()
	diagnostic := strings.TrimSpace(stderr.String() + "\n" + stdout.String())
	lower := strings.ToLower(diagnostic)
	parserFailure := strings.HasPrefix(lower, "usage:") || strings.HasPrefix(lower, "error: unexpected argument") || strings.HasPrefix(lower, "error: unrecognized subcommand")
	if parserFailure || strings.HasPrefix(lower, "error:") {
		var rejected *exec.ExitError
		if parserFailure && errors.As(err, &rejected) && rejected.ExitCode() == 2 {
			return true, errors.New("Codex queue rejected the command: " + diagnostic)
		}
		return false, fmt.Errorf("Codex queue returned an error or help without a delivery receipt: %s", diagnostic)
	}
	if err != nil {
		// Any failure after startup can follow persistence. Exit code alone is not a receipt.
		return false, fmt.Errorf("codex queue delivery failed: %w: %s", err, diagnostic)
	}
	if !Receipt(strings.TrimSpace(stdout.String()), thread, id) {
		return false, fmt.Errorf("Codex queue returned no matching message receipt: %s", diagnostic)
	}
	return false, nil
}

// CheckSettings rejects a missing row or any mismatch in an explicitly requested setting.
func CheckSettings(found bool, model, effort, savedModel, savedEffort string) error {
	if !found || (model != "" && model != savedModel) || (effort != "" && effort != savedEffort) {
		return errors.New("Codex Desktop did not save the requested model or reasoning effort")
	}
	return nil
}

type queueInputItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Path string `json:"path"`
}

// QueueEntry is one entry of a Codex app-server thread's persistent queue (`thread/queue/list`).
type QueueEntry struct {
	id                  string
	clientUserMessageID string
	clientID            string
	input               []queueInputItem
}

// UnmarshalJSON decodes a single `thread/queue/list` entry.
func (e *QueueEntry) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID                  string           `json:"id"`
		ClientUserMessageID string           `json:"clientUserMessageId"`
		ClientID            string           `json:"client_id"`
		Input               []queueInputItem `json:"input"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	e.id, e.input = raw.ID, raw.Input
	e.clientUserMessageID, e.clientID = raw.ClientUserMessageID, raw.ClientID
	return nil
}

// ID returns the queued submission ID.
func (e QueueEntry) ID() string { return e.id }

// HasID reports whether the entry carries a submission ID.
func (e QueueEntry) HasID() bool { return e.id != "" }

// ClientMsgID returns the trimmed Persona client message id carried by the entry.
func (e QueueEntry) ClientMsgID() string {
	return FirstTrimmedNonEmpty(e.clientUserMessageID, e.clientID)
}

// Text returns the concatenated text inputs of the entry.
func (e QueueEntry) Text() string {
	out := ""
	for _, in := range e.input {
		if in.Type == "text" && in.Text != "" {
			if out != "" {
				out += "\n"
			}
			out += in.Text
		}
	}
	return out
}

// TextOnly reports whether the entry contains only text inputs.
func (e QueueEntry) TextOnly() bool {
	if len(e.input) == 0 {
		return false
	}
	for _, in := range e.input {
		if in.Type != "text" {
			return false
		}
	}
	return true
}

// QueueEntryTexts extracts non-empty text projections from queue entries.
func QueueEntryTexts(entries []QueueEntry) []string {
	texts, _ := ExtractSnapshot(entries)
	return texts
}

// SteerTextInput is one typed text element in a Codex app-server `turn/steer` input slice.
type SteerTextInput struct {
	text string
}

// MarshalJSON encodes the `turn/steer` text item with an empty `text_elements` array.
func (s SteerTextInput) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Type         string     `json:"type"`
		Text         string     `json:"text"`
		TextElements []struct{} `json:"text_elements"`
	}{Type: "text", Text: s.text, TextElements: []struct{}{}})
}

// SteerInput builds a single-text app-server turn input slice.
func SteerInput(text string) []SteerTextInput {
	return []SteerTextInput{{text: text}}
}

// AddSubmission requires a matching native receipt before reporting success.
func AddSubmission[T any](ctx context.Context, call codex.ModelCall, thread, id string, input []T) error {
	params := struct {
		ClientID string `json:"clientUserMessageId"`
		Input    []T    `json:"input"`
		ThreadID string `json:"threadId"`
	}{id, input, thread}
	var ack struct {
		QueuedSubmission struct {
			ID                  string `json:"id"`
			ClientUserMessageID string `json:"clientUserMessageId"`
		} `json:"queuedSubmission"`
	}
	if err := call(ctx, "thread/queue/add", params, &ack); err != nil {
		return err
	}
	if ack.QueuedSubmission.ID == "" || ack.QueuedSubmission.ClientUserMessageID != id {
		return errors.New("Codex returned no matching message receipt")
	}
	return nil
}

type queueListParams struct {
	Cursor   string `json:"cursor,omitempty"`
	ThreadID string `json:"threadId"`
}

// ErrQueuePaginationIncomplete reports that thread/queue/list stopped before
// reaching the end of the queue (repeated cursor, page cap, or list failure),
// so an existing submission matching the target client ID cannot be ruled out.
var ErrQueuePaginationIncomplete = errors.New("Codex queue pagination incomplete")

// SubmissionPending searches up to codexQueueMaxPages pages for an earlier
// submission matching id (accepting both clientUserMessageId and client_id).
// An empty id still probes the first page to verify queue RPC support without
// matching entries that carry no client ID.
func SubmissionPending(ctx context.Context, call codex.ModelCall, thread, id string) (bool, error) {
	target := strings.TrimSpace(id)
	params := queueListParams{ThreadID: thread}
	seen := map[string]bool{}
	for pageNum := range codexQueueMaxPages {
		var page struct {
			Data []QueueEntry `json:"data"`
			Next string       `json:"nextCursor"`
		}
		if err := call(ctx, "thread/queue/list", params, &page); err != nil {
			var rejected *codexError
			methodMissing := errors.As(err, &rejected) && rejected.Code == -32601
			if pageNum == 0 && strings.Contains(strings.ToLower(err.Error()), "method not found") {
				methodMissing = true
			}
			if pageNum > 0 || !methodMissing {
				return false, fmt.Errorf("%w: %w", ErrQueuePaginationIncomplete, err)
			}
			return false, err
		}
		if target == "" {
			return false, nil
		}
		for _, entry := range page.Data {
			if cid := entry.ClientMsgID(); cid != "" && strings.EqualFold(cid, target) {
				return true, nil
			}
		}
		if page.Next == "" {
			return false, nil
		}
		if seen[page.Next] {
			return false, fmt.Errorf("%w: cursor did not advance", ErrQueuePaginationIncomplete)
		}
		seen[page.Next] = true
		params.Cursor = page.Next
	}
	return false, fmt.Errorf("%w: exceeded pagination limit", ErrQueuePaginationIncomplete)
}
