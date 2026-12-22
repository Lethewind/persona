package portrait

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ApplicabilityMergeOff    = "off"
	ApplicabilityMergeShadow = "shadow"
	ApplicabilityMergeOn     = "on"
	ApplicabilityMergeEnv    = "ENKEEP_APPLICABILITY_MERGE"
	// ShadowFile receives one append-only snapshot line each time a portrait
	// built under shadow is saved; no other package writes it.
	ShadowFile = "applicability-merge-shadow-portrait.jsonl"
)

// envOnFolded counts the times an ENKEEP_APPLICABILITY_MERGE=on was read and
// run as shadow; the warning is logged once per process.
var (
	envOnFolded     atomic.Int64
	envOnFoldedWarn sync.Once
)

// EnvOnFoldedToShadow is how many times this package read an
// ENKEEP_APPLICABILITY_MERGE=on and ran it as shadow.
func EnvOnFoldedToShadow() int64 { return envOnFolded.Load() }

func normalizeApplicabilityMerge(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ApplicabilityMergeShadow:
		return ApplicabilityMergeShadow
	case ApplicabilityMergeOn:
		return ApplicabilityMergeOn
	default:
		return ApplicabilityMergeOff
	}
}

// resolveApplicabilityMerge is the mode in effect: the environment wins over
// configured. on is not open from outside the code, so an on read from the
// environment runs as shadow (counted, warned once); configured is taken as
// given, so code and tests that pass the on constant keep it (the app folds a
// configured on before it gets here).
func resolveApplicabilityMerge(configured string) string {
	if env := strings.TrimSpace(os.Getenv(ApplicabilityMergeEnv)); env != "" {
		mode := normalizeApplicabilityMerge(env)
		if mode == ApplicabilityMergeOn {
			envOnFolded.Add(1)
			envOnFoldedWarn.Do(func() {
				log.Printf("enkeep-memory: portrait: %s=on is not available yet; running shadow", ApplicabilityMergeEnv)
			})
			return ApplicabilityMergeShadow
		}
		return mode
	}
	return normalizeApplicabilityMerge(configured)
}

// foldedGuardrailOrigin is the source space of guardrail claims folded into one
// under on: kept only when every folded claim was said in that same space,
// otherwise empty (what off carries). A fold never narrows a guardrail said
// without a space, and never picks one space over another.
func foldedGuardrailOrigin(kept []PortraitClaim, idxs []int, cl PortraitClaim) string {
	origin := strings.TrimSpace(cl.OriginSpace)
	for _, i := range idxs {
		if strings.TrimSpace(kept[i].OriginSpace) != origin {
			return ""
		}
	}
	return origin
}

// ShadowSnapshot is one line of ShadowFile: the guardrail claims of a saved
// portrait that on would keep with their source space (claim ids only, no
// user text).
type ShadowSnapshot struct {
	At                  string         `json:"at"`
	Pass                string         `json:"pass"`
	GuardrailOriginKept []string       `json:"guardrail_origin_kept,omitempty"`
	Counts              map[string]int `json:"counts"`
}

var shadowLast = struct {
	mu   sync.Mutex
	last map[string]string
}{last: map[string]string{}}

func shadowDigest(ids []string) string {
	sum := sha256.Sum256([]byte(strings.Join(ids, "\n")))
	return hex.EncodeToString(sum[:])
}

// lastShadowDigest reads the file once and returns the digest of its last
// snapshot.
func lastShadowDigest(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	rd := bufio.NewReader(f)
	last, ok := "", false
	for {
		line, err := rd.ReadBytes('\n')
		if len(line) > 0 {
			var snap ShadowSnapshot
			if json.Unmarshal(line, &snap) == nil && snap.Pass != "" {
				last, ok = shadowDigest(snap.GuardrailOriginKept), true
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return last, ok
			}
			break
		}
	}
	return last, ok
}

// RecordShadowSnapshot appends the shadow snapshot of p, a portrait built under
// shadow and just saved, to dir. It writes nothing for a portrait built under
// off or on, for an empty dir, or when the snapshot equals the last one. Call
// it only where the portrait is saved; read paths never call it.
func RecordShadowSnapshot(dir string, p *Portrait, now time.Time) error {
	if p == nil || !p.shadowBuilt || strings.TrimSpace(dir) == "" {
		return nil
	}
	ids := slices.Clone(p.shadowOrigins)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	path := filepath.Join(dir, ShadowFile)
	d := shadowDigest(ids)
	shadowLast.mu.Lock()
	defer shadowLast.mu.Unlock()
	prev, ok := shadowLast.last[path]
	if !ok {
		prev, ok = lastShadowDigest(path)
	}
	if ok && prev == d {
		return nil
	}
	snap := ShadowSnapshot{At: now.UTC().Format(time.RFC3339), Pass: "portrait_save", GuardrailOriginKept: ids,
		Counts: map[string]int{"guardrail_origin_kept": len(ids)}}
	b, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(b, '\n'))
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		return err
	}
	shadowLast.last[path] = d
	return nil
}
