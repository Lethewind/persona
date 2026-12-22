package analogy

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
)

// AuditFinding describes one invariant violation discovered during read-only audit.
type AuditFinding struct {
	Layer  string `json:"layer"` // "stance_v2" | "analogy"
	Code   string `json:"code"`
	Target string `json:"target,omitempty"`
	Detail string `json:"detail"`
}

// StoreStatus summarizes lock-free read-only state of <dataDir>/analogy/.
type StoreStatus struct {
	DirExists               bool         `json:"dir_exists"`
	FramesFileBytes         int64        `json:"frames_file_bytes"`
	FramesIndexFileBytes    int64        `json:"frames_index_file_bytes"`
	RulersFileBytes         int64        `json:"rulers_file_bytes"`
	ProcessedPositionsBytes int64        `json:"processed_positions_bytes"`
	ProcessedPositionsTotal int          `json:"processed_positions_total"`
	PendingForgetsCount     int          `json:"pending_forgets_count"`
	Frames                  FrameSummary `json:"frames"`
	Rulers                  RulerSummary `json:"rulers"`
}

// LoadStatusReadOnly inspects <dataDir>/analogy/ without locking or mutating disk.
func LoadStatusReadOnly(dataDir string) (StoreStatus, error) {
	var st StoreStatus
	sub := StoreDir(dataDir)
	if sub == "" {
		return st, nil
	}
	if _, err := os.Stat(sub); err == nil {
		st.DirExists = true
	} else if !os.IsNotExist(err) {
		return st, err
	}

	st.FramesFileBytes = fileSizeOrZero(FramesPath(dataDir))
	st.FramesIndexFileBytes = fileSizeOrZero(FramesIndexPath(dataDir))
	st.RulersFileBytes = fileSizeOrZero(RulersPath(dataDir))
	st.ProcessedPositionsBytes = fileSizeOrZero(ProcessedPositionsPath(dataDir))

	frames, _, err := LoadFramesReadOnly(dataDir)
	if err != nil {
		return st, err
	}
	idxSnap := BuildFramesIndex(frames, "", nil)
	st.Frames = idxSnap.Summary

	diskIdx, _, err := loadFramesIndexWithExistence(dataDir)
	if err != nil {
		return st, err
	}
	rulSnap, err := LoadRulers(dataDir)
	if err != nil {
		return st, err
	}
	st.Rulers = SummarizeRulers(rulSnap.Rulers)
	st.PendingForgetsCount = len(diskIdx.PendingForgets) + len(rulSnap.PendingForgets)

	proc, err := LoadProcessedPositions(dataDir)
	if err != nil {
		return st, err
	}
	st.ProcessedPositionsTotal = len(proc.Positions)
	return st, nil
}

// AuditReadOnly checks all analogy invariants without acquiring any lock or
// writing to disk. When positions is non-nil, it also verifies every active
// Frame derives only from an eligible held stancev2 position.
func AuditReadOnly(dataDir string, positions map[string]*stancev2.Position) ([]AuditFinding, int, int, error) {
	var findings []AuditFinding
	add := func(code, target, detail string) {
		findings = append(findings, AuditFinding{
			Layer:  "analogy",
			Code:   code,
			Target: target,
			Detail: detail,
		})
	}

	frames, hasCorrupt, err := LoadFramesReadOnly(dataDir)
	if err != nil {
		return nil, 0, 0, err
	}
	if hasCorrupt {
		add("analogy_corrupt_stream", FramesFile, "frames.jsonl contains a torn tail or corrupt line")
	}

	for _, fp := range ListLegacyRawQuarantineFiles(dataDir) {
		add("analogy_raw_quarantine_leak", filepath.Base(fp), "quarantine file contains non-metadata fields or raw content")
	}

	frameMap := make(map[string]Frame, len(frames))
	for _, f := range frames {
		if f.FrameID != "" {
			frameMap[f.FrameID] = f
		}
		if IsHealthDomain(f.Domain) {
			add("health_domain_violation", f.FrameID, "frame uses forbidden health domain")
			continue
		}
		if !IsAllowedDomain(f.Domain) {
			add("invalid_domain", f.FrameID, fmt.Sprintf("frame domain %q is outside work|life", f.Domain))
		}
		if len(f.CompactSummary) > MaxCompactSummaryBytes {
			add("compact_summary_overflow", f.FrameID, fmt.Sprintf("compact_summary is %d bytes > %d", len(f.CompactSummary), MaxCompactSummaryBytes))
		}
		if NormalizeFrameStatus(f.Status) == FrameStatusActive {
			outcome := GuardFrame(f, SourceContextFromFrame(f))
			if !outcome.Accepted {
				add("frame_guard_violation", f.FrameID, fmt.Sprintf("%s: %s", outcome.Reason, outcome.Details))
			}
			if positions != nil && f.PositionID != "" {
				pos, ok := positions[f.PositionID]
				if !ok || pos == nil {
					add("dangling_frame_source", f.FrameID, fmt.Sprintf("source position %s is missing from positions snapshot", f.PositionID))
				} else if IsHealthDomain(pos.Domain) {
					add("health_domain_violation", f.FrameID, "frame references health-domain position")
				} else if eligible, _ := PositionEligibleForFrame(pos); !eligible {
					add("non_held_frame_source", f.FrameID, fmt.Sprintf("source position %s is ineligible (status=%q epistemic_auth=%q commitment=%q)", pos.PositionID, pos.Status, pos.EpistemicAuth, pos.Commitment))
				}
			}
		}
	}

	rulSnap, err := LoadRulers(dataDir)
	if err != nil {
		return nil, len(frames), 0, err
	}

	activeCount := 0
	activeBytes := 0
	for _, r := range rulSnap.Rulers {
		if r == nil {
			continue
		}
		if IsHealthDomain(r.Domain) {
			add("health_domain_violation", r.RulerID, "ruler uses forbidden health domain")
		} else if !IsAllowedDomain(r.Domain) {
			add("invalid_domain", r.RulerID, fmt.Sprintf("ruler domain %q is outside work|life", r.Domain))
		}
		if r.Status == RulerStatusActive {
			activeCount++
			activeBytes += RulerSummaryBytes(r)
			if !isValidFailureBoundary(r.FailureBoundary) {
				add("ruler_missing_failure_boundary", r.RulerID, "active ruler lacks a concrete failure_boundary")
			}
			if r.ConsecutiveFails >= RulerFailDemoteThreshold {
				add("ruler_unhandled_consecutive_fails", r.RulerID, fmt.Sprintf("active ruler has consecutive_fails=%d >= %d", r.ConsecutiveFails, RulerFailDemoteThreshold))
			}
			eval := EvaluateRulerAdmission(r, frameMap)
			if !eval.AdmitActive {
				add("ruler_insufficient_contexts", r.RulerID, fmt.Sprintf("active ruler failed admission recheck: reason=%s distinct_contexts=%d", eval.Reason, eval.DistinctContexts))
			}
		}
	}
	if activeCount > MaxActiveRulers {
		add("active_rulers_count_exceeded", RulersFile, fmt.Sprintf("active rulers=%d exceeds cap %d", activeCount, MaxActiveRulers))
	}
	if activeBytes > MaxActiveRulersBytes {
		add("active_rulers_bytes_exceeded", RulersFile, fmt.Sprintf("active rulers summary bytes=%d exceeds cap %d", activeBytes, MaxActiveRulersBytes))
	}

	return findings, len(frames), len(rulSnap.Rulers), nil
}

func fileSizeOrZero(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}
