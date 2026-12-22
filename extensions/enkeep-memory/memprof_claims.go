package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// memprofClaimsReport measures the live heap memory delta, serialized JSON
// footprint, structural cardinality, and event-archive retention span for
// per-group claims on an offline copy of a state directory.
type memprofClaimsReport struct {
	StateDir          string               `json:"state_dir"`
	StateFileMiB      float64              `json:"state_file_mib"`
	GuardrailLimitMiB int                  `json:"guardrail_limit_mib"`
	GuardrailGOGC     int                  `json:"guardrail_gogc"`
	EntriesScanned    int                  `json:"entries_scanned"`
	ExistingClaims    int                  `json:"existing_claims"`
	FrozenForEst      int                  `json:"frozen_for_estimate"`
	FreezeRefused     int                  `json:"freeze_refused"`
	TotalGroups       int                  `json:"total_groups"`
	TotalCoords       int                  `json:"total_coords"`
	TotalUnits        int                  `json:"total_units"`
	TotalSightings    int                  `json:"total_sightings"`
	MaxGroupsEntry    int                  `json:"max_groups_per_entry"`
	ClaimsJSONBytes   int64                `json:"claims_json_bytes"`
	ClaimsJSONMiB     float64              `json:"claims_json_mib"`
	HeapDeltaBytes    int64                `json:"heap_alloc_delta_bytes"`
	HeapDeltaMiB      float64              `json:"heap_alloc_delta_mib"`
	InuseDeltaMiB     float64              `json:"heap_inuse_delta_mib"`
	Within15MiB       bool                 `json:"within_15mib_budget"`
	EventArchive      memprofEventArchive  `json:"event_archive"`
	Stages            []memprofStageSample `json:"stages"`
}

type memprofEventArchive struct {
	ActiveBytes     int64  `json:"active_bytes"`
	ArchiveSegments int    `json:"archive_segments"`
	ArchiveGzBytes  int64  `json:"archive_gz_bytes"`
	ArchiveRawBytes int64  `json:"archive_raw_bytes"`
	OldestAt        string `json:"oldest_at,omitempty"`
	NewestAt        string `json:"newest_at,omitempty"`
}

// runMemprofClaims measures the live heap delta attributable to Entry.Claims
// (freezing legacy entries in memory when Claims is not yet populated) and
// inspects events-archive/*.meta.json retention span. Always run against an
// offline copy of a state directory, matching other memprof -state-dir modes.
func runMemprofClaims(stateDir string, applyServeGuard bool) (*memprofClaimsReport, error) {
	t0 := time.Now()
	stateFile := filepath.Join(stateDir, "state.json")
	fi, err := os.Stat(stateFile)
	if err != nil {
		return nil, fmt.Errorf("stat state.json: %w", err)
	}
	rep := &memprofClaimsReport{
		StateDir:     stateDir,
		StateFileMiB: toMiBi(fi.Size()),
	}
	if applyServeGuard {
		stGuard := memguard.Apply(memguard.Config{LimitMiB: memguard.DefaultLimitMiB, GOGC: memguard.DefaultGOGC})
		rep.GuardrailLimitMiB = stGuard.LimitMiB
		rep.GuardrailGOGC = stGuard.GOGC
	} else {
		stGuard := memguard.Current()
		rep.GuardrailLimitMiB = stGuard.LimitMiB
		rep.GuardrailGOGC = stGuard.GOGC
	}

	rep.Stages = append(rep.Stages, sampleMemprofStage("00_claims_baseline_empty", t0, true, "before store.Open"))

	// Open without calling Save or rollback recovery; run only on a copied state directory.
	st, err := store.Open(stateDir)
	if err != nil {
		return nil, fmt.Errorf("store.Open: %w", err)
	}
	defer func() { _ = st.Close() }()

	// Collect read-only event archive retention metadata before mutating in-memory copies.
	rep.EventArchive = inspectEventArchiveReadOnly(st)

	// Measure baseline live heap with every entry's Claims cleared in memory.
	savedClaims := make(map[string]*entry.Claims, len(st.S.Entries))
	for id, e := range st.S.Entries {
		if e == nil {
			continue
		}
		rep.EntriesScanned++
		if e.Claims != nil {
			savedClaims[id] = e.Claims
			e.Claims = nil
		}
	}
	withoutClaims := sampleMemprofStage("01_state_without_claims", t0, true, "loaded hot state with Entry.Claims cleared")
	rep.Stages = append(rep.Stages, withoutClaims)

	// Restore existing Claims or freeze legacy entries in memory, then intern.
	for id, e := range st.S.Entries {
		if e == nil {
			continue
		}
		cl := savedClaims[id]
		if cl != nil {
			rep.ExistingClaims++
		} else if st.S.EntryEvidenceCount(e) > 0 {
			lc, lerr := entry.LegacyClaimsWithEvidence(e, st.S.EntryEvidence(e), entry.ClaimBirthChannel(e))
			if lerr != nil {
				rep.FreezeRefused++
				continue
			}
			cl = lc
			rep.FrozenForEst++
		}
		if cl == nil {
			continue
		}
		if b, merr := json.Marshal(cl); merr == nil {
			rep.ClaimsJSONBytes += int64(len(b))
			var decoded entry.Claims
			if json.Unmarshal(b, &decoded) == nil {
				cl = &decoded
			}
		}
		e.Claims = cl
		store.InternEntry(e)

		if len(cl.G) > rep.MaxGroupsEntry {
			rep.MaxGroupsEntry = len(cl.G)
		}
		rep.TotalGroups += len(cl.G)
		for _, g := range cl.G {
			rep.TotalCoords += len(g.P)
			rep.TotalUnits += len(g.U)
			rep.TotalSightings += g.Sightings()
		}
	}
	savedClaims = nil

	withClaims := sampleMemprofStage("02_state_with_interned_claims", t0, true, "loaded hot state with interned Entry.Claims")
	rep.Stages = append(rep.Stages, withClaims)
	runtime.KeepAlive(st)

	if withClaims.HeapAllocBytes > withoutClaims.HeapAllocBytes {
		rep.HeapDeltaBytes = int64(withClaims.HeapAllocBytes - withoutClaims.HeapAllocBytes)
	}
	rep.HeapDeltaMiB = toMiBi(rep.HeapDeltaBytes)
	if withClaims.HeapInuseBytes > withoutClaims.HeapInuseBytes {
		rep.InuseDeltaMiB = toMiB(withClaims.HeapInuseBytes - withoutClaims.HeapInuseBytes)
	}
	rep.ClaimsJSONMiB = toMiBi(rep.ClaimsJSONBytes)
	rep.Within15MiB = rep.HeapDeltaMiB <= 15.0
	return rep, nil
}

func inspectEventArchiveReadOnly(st *store.Store) memprofEventArchive {
	stats := st.EventStats()
	out := memprofEventArchive{
		ActiveBytes:     stats.ActiveBytes,
		ArchiveSegments: stats.ArchiveCount,
		ArchiveGzBytes:  stats.ArchiveBytes,
		ArchiveRawBytes: stats.ArchiveRawSum,
	}
	segs, err := st.EventArchiveSegments()
	if err != nil {
		return out
	}
	for _, seg := range segs {
		metaPath := strings.TrimSuffix(seg, ".jsonl.gz") + ".meta.json"
		raw, rerr := os.ReadFile(metaPath)
		if rerr != nil {
			continue
		}
		var meta store.EventArchiveMeta
		if json.Unmarshal(raw, &meta) != nil {
			continue
		}
		if meta.FirstAt != "" && (out.OldestAt == "" || meta.FirstAt < out.OldestAt) {
			out.OldestAt = meta.FirstAt
		}
		if meta.LastAt != "" && (out.NewestAt == "" || meta.LastAt > out.NewestAt) {
			out.NewestAt = meta.LastAt
		}
	}
	return out
}
