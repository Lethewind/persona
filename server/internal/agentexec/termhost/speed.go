// Pure decision/record helpers for the Claude terminal /fast speed toggle.
// These are the execution-domain halves of the node's terminal_speed.go: the
// model/version gate, the bounded transcript confirmation read, the screen
// diff that recognises a refused /fast command and the typed-command
// confirmation state machine. They take primitives and a narrow port so the
// node keeps the live state and IO.

package termhost

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Speed errors the node maps onto its RPC/refusal vocabulary.
var (
	// ErrSpeedUnsupported is the generic "this session does not offer speed".
	ErrSpeedUnsupported = errors.New("session speed unsupported")
	// ErrSpeedUnconfirmed means the terminal never confirmed the change.
	ErrSpeedUnconfirmed = errors.New("session speed unconfirmed")
)

// SpeedRefused is the terminal's own refusal line for the requested tier.
type SpeedRefused struct{ reason string }

// NewSpeedRefused builds a refusal carrying the terminal's reason line.
func NewSpeedRefused(reason string) *SpeedRefused { return &SpeedRefused{reason: reason} }

// Reason is the terminal's refusal line.
func (e *SpeedRefused) Reason() string { return e.reason }

func (e *SpeedRefused) Error() string { return e.reason }

// SpeedRecordMost is the trailing transcript suffix scanned for a speed
// confirmation (matches the node's modelRecordMost).
const SpeedRecordMost = 4 << 20

// FastModel reports whether model on the given version can offer /fast in the
// observed environment. fastUnavailable/vertex mirror the node's procEnv.
func FastModel(model, version string, fastUnavailable, vertex bool) bool {
	model, _, _ = strings.Cut(model, "[")
	if i := strings.LastIndexAny(model, "-@"); i >= 0 && len(model[i+1:]) == 8 &&
		strings.IndexFunc(model[i+1:], func(r rune) bool { return r < '0' || r > '9' }) == -1 {
		model = model[:i]
	}
	if fastUnavailable {
		return false
	}
	switch model {
	case "claude-fable-5-2":
		return VersionAtLeast(version, [3]int{2, 1, 321})
	case "claude-opus-5-5", "claude-opus-5", "claude-opus-4-8":
		// On Vertex, /fast can switch an Opus session to Fable.
		return !vertex && VersionAtLeast(version, [3]int{2, 1, 205})
	default:
		return false
	}
}

// VersionAtLeast says whether version v ("2.1.318", "2.1.0-beta") is min or
// later; false when it is not one.
func VersionAtLeast(v string, min [3]int) bool {
	parts := strings.SplitN(strings.SplitN(v, "-", 2)[0], ".", 3)
	if len(parts) != 3 {
		return false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		if n != min[i] {
			return n > min[i]
		}
	}
	return true
}

// SpeedRecorded reports whether the trailing transcript suffix records an
// applied speed change for tier at or after started.
func SpeedRecorded(path string, size int64, tier string, started time.Time) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	start := max(size-SpeedRecordMost, 0)
	r := bufio.NewReader(io.NewSectionReader(f, start, size-start))
	if start > 0 {
		_, _ = r.ReadBytes('\n') // partial first record
	}
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return false
		}
		s := transcript.SessionSpeed(line)
		if s.Applied && s.Tier == tier && !s.At.Before(started.Truncate(time.Millisecond)) {
			return true
		}
	}
}

// TerminalSpeedRefusal diffs the pre-command screen against the post-command
// screen and returns the first "Fast mode ..." refusal line, "" when none.
func TerminalSpeedRefusal(before, shown string) string {
	lines := func(s string) []string {
		return strings.Split(screen.Plain(s), "\n")
	}
	old := make(map[string]int)
	clean := func(s string) string {
		return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(s), "■•⎿"))
	}
	for _, line := range lines(before) {
		old[clean(line)]++
	}
	for _, line := range lines(shown) {
		line = clean(line)
		if old[line] > 0 {
			old[line]--
			continue
		}
		if strings.HasPrefix(line, "Fast mode ") {
			if strings.HasPrefix(line, "Fast mode is not available") || strings.HasPrefix(line, "Fast mode has been disabled") ||
				strings.HasPrefix(line, "Fast mode requires") || strings.HasPrefix(line, "Fast mode unavailable") ||
				strings.HasPrefix(line, "Fast mode needs") {
				return line
			}
		}
	}
	return ""
}

// ClaudeSpeedDeps supplies the live node seams the /fast toggle confirmation
// loop needs. The node owns transcript metadata, pane reading/typing, delivery
// classification and the RPC error vocabulary; the core owns the ordered
// stat→type→poll state machine and the pure record/screen decisions.
type ClaudeSpeedDeps interface {
	TranscriptPath(id string) string
	// TierAllowed reports whether tier is an offered choice for the session's
	// current model/version at the observed transcript state.
	TierAllowed(id, path string, st os.FileInfo, tier string) bool
	// CheckPaneReady runs the pre-type pane/box checks (checkPaneFor).
	CheckPaneReady(ctx context.Context, pane string) error
	// PlainDraftRefusal returns the input-draft refusal when a plain screen's
	// box holds a draft, else nil.
	PlainDraftRefusal(ctx context.Context, pane string) error
	ReadPane(ctx context.Context, pane string) (string, error)
	Prompt(ctx context.Context, pane, cmd string) error
	DeliveryRefusal(err error) error
	Uncertain(err error) error
	Typed(pane, cmd string)
	RefreshMeta(path string, st os.FileInfo)
	NotifySessionsSoon()
	WaitTimeout() time.Duration
	PollInterval() time.Duration
}

// SetClaudeSpeed types /fast on|off into the Claude pane and confirms the
// change from the transcript record or the terminal's own refusal. It returns
// ErrSpeedUnsupported for a tier the model does not offer, ErrSpeedUnconfirmed
// when the wait expires without confirmation, or *SpeedRefused for the
// terminal's refusal line; other seam errors propagate unchanged.
func SetClaudeSpeed(d ClaudeSpeedDeps, ctx context.Context, id, pane, tier string) error {
	path := d.TranscriptPath(id)
	st, err := os.Stat(path)
	if err != nil {
		return ErrSpeedUnsupported
	}
	if !d.TierAllowed(id, path, st, tier) {
		return ErrSpeedUnsupported
	}
	if err := d.CheckPaneReady(ctx, pane); err != nil {
		return err
	}
	if err := d.PlainDraftRefusal(ctx, pane); err != nil {
		return err
	}
	before, err := d.ReadPane(ctx, pane)
	if err != nil {
		return err
	}
	cmd := "/fast off"
	if tier == "priority" {
		cmd = "/fast on"
	}
	started := time.Now()
	if err := d.Prompt(ctx, pane, cmd); err != nil {
		if r := d.DeliveryRefusal(err); r != nil {
			return r
		}
		return d.Uncertain(err)
	}
	d.Typed(pane, cmd)
	wait, cancel := context.WithTimeout(ctx, d.WaitTimeout())
	defer cancel()
	tick := time.NewTicker(d.PollInterval())
	defer tick.Stop()
	for {
		if now, err := os.Stat(path); err == nil && (now.Size() != st.Size() || !now.ModTime().Equal(st.ModTime())) {
			st = now
			if SpeedRecorded(path, st.Size(), tier, started) {
				d.RefreshMeta(path, st)
				d.NotifySessionsSoon()
				return nil
			}
		}
		if shown, err := d.ReadPane(wait, pane); err == nil {
			if reason := TerminalSpeedRefusal(before, shown); reason != "" {
				return NewSpeedRefused(reason)
			}
		}
		select {
		case <-wait.Done():
			return ErrSpeedUnconfirmed
		case <-tick.C:
		}
	}
}
