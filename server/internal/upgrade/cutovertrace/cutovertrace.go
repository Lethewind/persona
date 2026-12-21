// Package cutovertrace records normalized, secret-free state checkpoints from
// controlled-cutover drill tests as JSONL. The checkpoints are the input to
// the TLA+ refinement check in server/internal/upgrade/spec/tools.
//
// The seam is opt-in: when PERSONA_UPGRADE_TRACE_OUT is empty every Recorder is
// a no-op and no file is created. The output location is either a directory
// (one <scenario>.jsonl per Recorder) or a single .jsonl file.
//
// Privacy by construction: State contains only closed vocabulary tokens
// (topology, phase, marker, image, process posture, receipt/evidence kinds),
// small sets of track names and bounded integers. It never carries paths,
// IDs, URLs, SQL row values, credentials or free text. Drill tests map the
// real journal/filesystem observation into these tokens; they must not copy
// raw strings into State.
//
//persona:layer testkit
package cutovertrace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// EnvOut is the opt-in output location. Empty disables recording entirely.
const EnvOut = "PERSONA_UPGRADE_TRACE_OUT"

// BoolInt renders a boolean as the stable 0/1 token used in scenario names.
func BoolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// State is the normalized projection of one drill checkpoint. Zero values
// mean "not observed by this drill" and are treated as wildcards by the
// refinement validator; observed booleans use *bool so false is distinct
// from unobserved.
type State struct {
	Site      string   `json:"site,omitempty"`
	Phase     string   `json:"phase,omitempty"`
	Marker    string   `json:"marker,omitempty"`
	Image     string   `json:"image,omitempty"`
	Run       string   `json:"run,omitempty"`
	Work      string   `json:"work,omitempty"`
	Receipt   string   `json:"receipt,omitempty"`
	Evidence  string   `json:"evidence,omitempty"`
	GuardPrev *bool    `json:"guard_prev,omitempty"`
	Backup    *bool    `json:"backup,omitempty"`
	Count     int      `json:"count,omitempty"`
	Crashes   int      `json:"crashes,omitempty"`
	OldW      []string `json:"old_writers,omitempty"`
	NewW      []string `json:"new_writers,omitempty"`
	Decisions []string `json:"decisions,omitempty"`
}

// Checkpoint is one JSONL line. Actions is the ordered TLA+ action-base-name
// delta that took the previous checkpoint to this one (for example
// ["Claim","RenameWatch"]). Seq is per-recorder and starts at 0 for the
// initial observation. Seed marks a journal-level fixture that constructs its
// durable precondition through the real API; the validator seeds the frontier
// at every graph node matching the projection instead of replaying from Init.
type Checkpoint struct {
	Scenario string   `json:"scenario"`
	Seq      int      `json:"seq"`
	Actions  []string `json:"actions"`
	Seed     bool     `json:"seed,omitempty"`
	State    State    `json:"state"`
}

// Recorder appends checkpoints to one scenario JSONL stream.
type Recorder struct {
	mu       sync.Mutex
	enabled  bool
	scenario string
	seq      int
	f        *os.File
}

// Open reads PERSONA_UPGRADE_TRACE_OUT and returns a ready Recorder. The
// returned Recorder is safe to use when the environment variable is unset:
// all Checkpoint calls are no-ops and Close is harmless.
func Open(scenario string) *Recorder {
	out := strings.TrimSpace(os.Getenv(EnvOut))
	r := &Recorder{scenario: sanitize(scenario)}
	if out == "" {
		return r
	}
	if strings.HasSuffix(out, ".jsonl") {
		if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
			return r
		}
		f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return r
		}
		r.enabled, r.f = true, f
		return r
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return r
	}
	path := filepath.Join(out, r.scenario+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return r
	}
	r.enabled, r.f = true, f
	return r
}

// Enabled reports whether this recorder writes.
func (r *Recorder) Enabled() bool { return r != nil && r.enabled }

// Checkpoint records one normalized checkpoint. A nil Recorder is safe.
func (r *Recorder) Checkpoint(actions []string, st State) {
	r.record(false, actions, st)
}

// CheckpointSeed records a checkpoint whose durable precondition was built by
// the drill through the real journal API rather than replayed from Init.
func (r *Recorder) CheckpointSeed(st State) {
	r.record(true, nil, st)
}

// Seed records a compact seed checkpoint from the common reference-drill
// projection. Empty tokens are omitted by State's omitempty and act as
// unobserved wildcards during refinement.
func (r *Recorder) Seed(site, phase, image, run, receipt string) {
	r.CheckpointSeed(State{Site: site, Phase: phase, Image: image, Run: run, Receipt: receipt})
}

func (r *Recorder) record(seed bool, actions []string, st State) {
	if r == nil || !r.enabled || r.f == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := Checkpoint{Scenario: r.scenario, Seq: r.seq, Actions: []string{}, Seed: seed, State: st}
	if len(actions) > 0 {
		cp.Actions = append([]string(nil), actions...)
	}
	r.seq++
	b, err := json.Marshal(cp)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = r.f.Write(b)
}

// Close flushes and closes the underlying file.
func (r *Recorder) Close() error {
	if r == nil || r.f == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.f.Close()
	r.f = nil
	r.enabled = false
	return err
}

func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "trace"
	}
	return b.String()
}
