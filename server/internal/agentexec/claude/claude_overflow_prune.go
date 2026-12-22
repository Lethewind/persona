package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A context-overflow turn poisons the Claude Code transcript the same way a refused turn does: the last effective
// prompt turn ends on a synthetic <synthetic> assistant entry carrying the gateway's overflow text (for example
// "prompt length <N> exceeds max length <M>", #24951). Because the user already clicked a failed /compact, Claude
// Code then appends a short local-command tail: a queue-operation for "/compact …", an isMeta user row with the
// <local-command-caveat>, a non-meta user row whose string content starts with "<command-name>/compact</command-name>"
// (the local-command invocation, never a new prompt turn), and a system/local_command row with the compaction
// stderr. A failed /compact can also write its "<local-command-stderr>Error during compaction: …</local-command-stderr>"
// as a non-meta type:"user" row, so every <command-name>/<local-command-*> wrapper on a user string is treated as a
// local-command record. Resuming or compacting on this tail re-meets the overflow; truncating the overflow prompt
// turn (its queue-operation prefix included) and the whole failed-compact tail back to the end of the last clean
// turn makes the next compaction or resume start on clean history. Every earlier line stays byte-for-byte intact.
//
// A successful compaction after the overflow writes a main-chain compact_boundary system row and/or an
// isCompactSummary user row. That barrier closes the poisoned tail: the overflow turn is now behind a valid compacted
// prefix, so the scan clears its trailing-overflow candidate and a later compaction never truncates across the
// barrier and removes the successful summary.
//
// The scan is a line-oriented full pass with a bounded 64 KiB reader (the same shape and cost as the refusal
// prune's turn scan): unlike a fixed tail peek it stays correct when a large tool_result in the poisoned turn pushes
// the synthetic overflow entry beyond the last 512 KiB.

// OverflowBackupSuffix is the overflow backup's suffix. It must not end in .jsonl: the projects scan
// (globProjects("*.jsonl")) and claude --resume take any file named <id>.jsonl as a session. The convention mirrors
// the refusal prune's ".refusal.bak": the complete pre-mutation original is written to a same-directory 0600 temp
// file and atomically renamed over the prior backup, so the newest heal always leaves one recoverable copy and a
// failed copy never destroys the previous backup.
const OverflowBackupSuffix = ".overflow.bak"

// overflowPruneTurn is one prompt turn of a transcript for the overflow healer: where it starts (its
// queue-operation prefix included) and whether its last non-sidechain assistant entry is a synthetic overflow.
type overflowPruneTurn struct {
	startOffset   int64 // the turn's first line, its queue-operation prefix included
	afterBarrier  bool  // a main-chain compaction barrier preceded this turn
	sawAssistant  bool
	lastSynthetic bool
	lastOverflow  bool
}

// terminalOverflow reports whether the turn ends on a synthetic assistant record whose text is a context overflow.
func (t overflowPruneTurn) terminalOverflow() bool {
	return t.sawAssistant && t.lastSynthetic && t.lastOverflow
}

// overflowLine is the part of a transcript line the overflow prune reads.
type overflowLine struct {
	Type           string `json:"type"`
	Subtype        string `json:"subtype"`
	Sidechain      bool   `json:"isSidechain"`
	Meta           bool   `json:"isMeta"`
	Virtual        bool   `json:"isVirtual"`
	CompactSummary bool   `json:"isCompactSummary"`
	Message        *struct {
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// prompt says the line starts a real prompt turn. It follows the refusal prune's roundLine rule (a string content
// or non-tool_result content blocks) and additionally rejects Claude Code's local-command records: a non-meta
// user record whose string content begins with one of the <command-name>/<local-command-*> wrapper tags is the
// record of a slash command, its caveat or its stdout/stderr (for example the failed /compact stderr written as a
// type:"user" row), never a prompt the model should answer.
func (l overflowLine) prompt() bool {
	if l.Type != "user" || l.Sidechain || l.Meta || l.Virtual || l.CompactSummary || l.Message == nil {
		return false
	}
	c := bytes.TrimSpace(l.Message.Content)
	if len(c) == 0 {
		return false
	}
	if c[0] == '"' {
		var text string
		if json.Unmarshal(c, &text) != nil {
			return true // an unreadable quoted string follows the established string-content rule
		}
		return !IsLocalCommandRecord(text)
	}
	var blocks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(c, &blocks) != nil {
		return false
	}
	for _, b := range blocks {
		if b.Type == "tool_result" {
			return false
		}
	}
	return len(blocks) > 0
}

// localCommandTags are the wrapper tags Claude Code writes around a locally executed slash command and its
// input/output in a user string: the invocation (<command-name>), the press-enter caveat, and the command's
// stdout/stderr. A failed /compact can carry its stderr as a non-meta type:"user" row, so all four are local
// command records rather than new prompt turns.
var localCommandTags = []string{
	"<command-name>",
	"<local-command-stderr>",
	"<local-command-stdout>",
	"<local-command-caveat>",
}

// IsLocalCommandRecord reports whether a user string is Claude Code's record of a locally executed slash command
// or its output: after trimming whitespace and a leading UTF-8 BOM its content starts with one of the
// local-command wrapper tags.
func IsLocalCommandRecord(text string) bool {
	t := strings.TrimSpace(text)
	t = strings.TrimPrefix(t, "\ufeff") // a leading UTF-8 BOM must not hide the tag
	for _, tag := range localCommandTags {
		if strings.HasPrefix(t, tag) {
			return true
		}
	}
	return false
}

// isCompactBarrier reports a main-chain record that marks a successful Claude Code compaction: the system
// compact_boundary row or the user row carrying isCompactSummary (the compaction summary itself). Either is a
// barrier the overflow prune must not cut across: an overflow tail before it is already closed by the compaction.
func isCompactBarrier(l overflowLine) bool {
	return l.CompactSummary || l.Type == "system" && l.Subtype == "compact_boundary"
}

// overflowReplyText concatenates the text blocks of an assistant entry's content for the overflow classifier.
func overflowReplyText(content json.RawMessage) string {
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	var b strings.Builder
	for _, blk := range blocks {
		if blk.Type == "text" {
			b.WriteString(blk.Text)
			b.WriteString("\n")
		}
	}
	return b.String()
}

// HasTrailingClaudeContextOverflowFile reports (read-only) whether path's last prompt turn ends on a synthetic
// context-overflow assistant entry. Missing, unreadable or unparseable files report false.
func HasTrailingClaudeContextOverflowFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	turns, _, err := overflowTurns(f)
	if err != nil || len(turns) == 0 {
		return false
	}
	return turns[len(turns)-1].terminalOverflow()
}

// PruneClaudeContextOverflowFile cuts the trailing context-overflow turn(s) of transcript path back to the end of
// its last clean turn. pruned says whether the file changed; hasCleanTurns says whether a prior valid prompt turn
// or compaction barrier remains after truncation (false when the very first turn overflowed and the file was removed).
// The full original is copied to path+".overflow.bak" with mode 0600 before anything changes, so a removal is always
// recoverable. A clean transcript or one ending on another synthetic error (500/429/auth/non-overflow text) is
// untouched and creates no backup.
func PruneClaudeContextOverflowFile(path string) (pruned bool, hasCleanTurns bool, err error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return false, false, err
	}
	defer f.Close()

	turns, sawBarrier, err := overflowTurns(f)
	if err != nil {
		return false, len(turns) > 0 || sawBarrier, err
	}
	if len(turns) == 0 || !turns[len(turns)-1].terminalOverflow() {
		return false, len(turns) > 0 || sawBarrier, nil
	}
	firstOverflow := len(turns) - 1
	for firstOverflow > 0 && turns[firstOverflow-1].terminalOverflow() {
		firstOverflow-- // a session that accumulated several overflow turns heals to its last clean one
	}
	if err := BackupOverflowFile(f, path); err != nil {
		return false, true, err
	}
	if firstOverflow > 0 || turns[firstOverflow].afterBarrier {
		if err := f.Truncate(turns[firstOverflow].startOffset); err != nil {
			return false, true, err
		}
		if err := f.Sync(); err != nil {
			return false, true, err
		}
		return true, true, nil
	}
	// The very first prompt turn overflowed: no clean turn remains to compact or resume. The backup is the
	// session's only copy of the file; remove the poisoned transcript as the refusal prune does.
	if err := f.Close(); err != nil {
		return false, false, err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, false, err
	}
	return true, false, nil
}

// overflowTurns reads f into its prompt turns with each turn's start offset. A queue-operation line immediately
// before a prompt is that prompt's prefix (its offset becomes the turn's start); any other line clears the pending
// prefix. The failed-/compact tail's local-command user rows (command invocation, caveat, stdout/stderr) are not
// prompts (overflowLine.prompt), so the whole tail is attributed to the overflow turn it follows and is cut with
// it. A main-chain compact_boundary/isCompactSummary barrier is a hard, non-reversible boundary: every prompt turn
// before it is sealed (its trailing-overflow flags cleared and the active-turn reference dropped), so a synthetic
// overflow reply that arrives after the summary — even before the next real user prompt — can never be re-attached
// to a pre-barrier turn and make a later heal truncate before the summary or, when the old turn was the first,
// remove the whole JSONL. Such a post-barrier orphan overflow is modeled as its own tail turn starting at the
// synthetic line itself, strictly after the barrier: the prune then removes only that error line and the records
// following it, while the compact boundary, the summary and all earlier history stay byte-for-byte. A later real
// prompt after the barrier starts a fresh turn whose own start offset is used for the cut.
func overflowTurns(f *os.File) ([]overflowPruneTurn, bool, error) {
	var turns []overflowPruneTurn
	var offset int64
	queueStart := int64(-1) // the offset of a queue-operation run right before a prompt, -1 when there is none
	active := -1            // index of the prompt turn assistant records attribute to; -1 right after a barrier
	sawBarrier := false
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		start, end := offset, offset+int64(len(line))
		offset = end
		if len(bytes.TrimSpace(line)) > 0 {
			var l overflowLine
			if json.Unmarshal(line, &l) == nil {
				switch {
				case !l.Sidechain && isCompactBarrier(l):
					// A successful compaction boundary/summary is a hard barrier: seal every turn before it and
					// drop the active reference. Later assistant records (including a synthetic overflow before the
					// next user prompt) must not re-mark a pre-barrier turn as overflow.
					queueStart = -1
					active = -1
					sawBarrier = true
					for i := range turns {
						turns[i].lastOverflow = false
						turns[i].lastSynthetic = false
					}
				case l.prompt():
					begin := start
					if queueStart >= 0 {
						begin = queueStart
					}
					turns = append(turns, overflowPruneTurn{startOffset: begin, afterBarrier: sawBarrier})
					active = len(turns) - 1
					queueStart = -1
				case l.Type == "queue-operation":
					if queueStart < 0 {
						queueStart = start
					}
				default:
					queueStart = -1
				}
				if !l.Sidechain && l.Type == "assistant" && l.Message != nil {
					syntheticOverflow := l.Message.Model == "<synthetic>" &&
						assistantwire.ContextTooLongErrorText(overflowReplyText(l.Message.Content))
					if active < 0 {
						// No active prompt turn (immediately after a compact barrier, before the next real user
						// prompt). A synthetic overflow is an orphan tail of the post-barrier continuation: model
						// it as its own turn starting at this line, so any truncation stays strictly after the
						// barrier and removes only the orphan error and what follows it. A non-overflow assistant
						// record has no prunable tail and is left unattributed.
						if syntheticOverflow {
							turns = append(turns, overflowPruneTurn{
								startOffset:   start,
								afterBarrier:  sawBarrier,
								sawAssistant:  true,
								lastSynthetic: true,
								lastOverflow:  true,
							})
							active = len(turns) - 1
						}
					} else {
						t := &turns[active]
						t.sawAssistant = true
						t.lastSynthetic = l.Message.Model == "<synthetic>"
						t.lastOverflow = t.lastSynthetic &&
							assistantwire.ContextTooLongErrorText(overflowReplyText(l.Message.Content))
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return turns, sawBarrier, err
		}
	}
	return turns, sawBarrier, nil
}

// BackupOverflowFile copies all of f to path+OverflowBackupSuffix with mode 0600, atomically replacing any prior
// backup. The copy is written to a temp file in filepath.Dir(path) (same filesystem, so the rename is atomic),
// created with mode 0600 and explicitly chmod'ed, synced and closed before the rename. A copy/sync/close/rename
// failure removes the temp file and leaves the previous backup (and its permissions) untouched: an old complete
// backup is never truncated by a failed new copy.
func BackupOverflowFile(f *os.File, path string) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".overflow-bak-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil { // CreateTemp already uses 0600; make the guarantee explicit
		_ = tmp.Close()
		return err
	}
	if _, err := io.Copy(tmp, f); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path+OverflowBackupSuffix); err != nil {
		return err
	}
	renamed = true
	return nil
}
