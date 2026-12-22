package analogy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// Feedback triggers accepted by memory.ledger_feedback.
const (
	FeedbackTriggerTopicClose      = "topic_close"
	FeedbackTriggerPreCompact      = "pre_compact"
	FeedbackTriggerExplicitConfirm = "explicit_confirm"
)

// Feedback event types accepted by memory.ledger_feedback.
const (
	FeedbackEventConfirmedDecision = "confirmed_decision"
	FeedbackEventExplicitSupersede = "explicit_supersede"
	FeedbackEventNegativeTransfer  = "negative_transfer"
)

// Feedback actor roles and origin types for verified_self authorization.
const (
	FeedbackActorOwner     = "owner"
	FeedbackActorAssistant = "assistant"
	FeedbackActorSystem    = "system"

	FeedbackOriginDirectUserTurn   = "direct_user_turn"
	FeedbackOriginAssistantSummary = "assistant_summary"
	FeedbackOriginAutoCompact      = "auto_compact"
)

// MaxNegativeTransferTensionBytes is the shared UTF-8 byte ceiling applied on
// both storage and lookup of negative-transfer tension keys so long forks and
// pole combinations match symmetrically.
const MaxNegativeTransferTensionBytes = 160

// Feedback rejection codes.
const (
	FeedbackRejectUnverified         = "rejected_unverified"
	FeedbackRejectSideBySideNotShown = "rejected_side_by_side_not_shown"
	FeedbackRejectMissingRetractCue  = "rejected_missing_retract_signal"
	FeedbackRejectHealthDomain       = "rejected_health_domain"
	FeedbackRejectPrivacyKeyword     = "rejected_privacy_keyword"
	FeedbackRejectInvalidPayload     = "rejected_invalid_payload"
	FeedbackRejectModeOff            = "stance_v2_mode_off"
)

// testBeforeStanceV2Commit is an unexported test seam for fault injection
// between Step 1 (analogy side effects) and Step 2 (stance-v2 event commit).
var testBeforeStanceV2Commit func(ctx context.Context, events []stancev2.StanceEvent) error

// RejectAllFeedbackModeOff builds a deterministic receipt when stance_v2_mode
// is "off", explicitly rejecting every event with code stance_v2_mode_off so
// at-least-once callers do not misinterpret accepted=0 as successful delivery.
func RejectAllFeedbackModeOff(req LedgerFeedbackRequest) LedgerFeedbackResponse {
	resp := LedgerFeedbackResponse{
		BatchID:       strings.TrimSpace(req.BatchID),
		Mode:          "off",
		AppliedToLive: false,
	}
	if len(req.Events) > 0 {
		resp.Rejected = make([]FeedbackRejection, 0, len(req.Events))
		for _, ev := range req.Events {
			resp.Rejected = append(resp.Rejected, FeedbackRejection{
				IdempotencyKey: strings.TrimSpace(ev.IdempotencyKey),
				Code:           FeedbackRejectModeOff,
				Detail:         "stance_v2_mode is off",
			})
		}
	}
	return resp
}

// FeedbackAuth carries Hub-verified provenance for a delayed feedback batch.
type FeedbackAuth struct {
	ActorRole   string `json:"actor_role"`  // owner | assistant | system
	OriginType  string `json:"origin_type"` // direct_user_turn | assistant_summary | auto_compact
	HubVerified bool   `json:"hub_verified"`
}

// ConfirmedDecisionPayload carries a confirmed decision event from a session ledger.
type ConfirmedDecisionPayload struct {
	Topic       string `json:"topic"`
	Proposition string `json:"proposition"`
	Condition   string `json:"condition,omitempty"`
	Commitment  string `json:"commitment"`           // hard_decision | conditional
	SpeechAct   string `json:"speech_act,omitempty"` // decide | veto | condition | assert
}

// ExplicitSupersedePayload carries an explicit supersede confirmation.
type ExplicitSupersedePayload struct {
	TargetID        string `json:"target_id"`
	Basis           string `json:"basis"` // ledger_target_id | side_by_side_confirmed | self_retract
	SideBySideShown bool   `json:"side_by_side_shown,omitempty"`
	NewProposition  string `json:"new_proposition"`
	NewCondition    string `json:"new_condition,omitempty"`
}

// NegativeTransferPayload records an analogy that failed or mismatched on a fork.
type NegativeTransferPayload struct {
	FrameID        string `json:"frame_id"`
	TargetTension  string `json:"target_tension"`
	Reason         string `json:"reason"`
	BreakCondition string `json:"break_condition,omitempty"`
	TraceID        string `json:"trace_id,omitempty"`
}

// LedgerFeedbackEvent is one event inside MemoryLedgerFeedbackParams.Events.
type LedgerFeedbackEvent struct {
	IdempotencyKey    string                    `json:"idempotency_key"`
	EventType         string                    `json:"event_type"` // confirmed_decision | explicit_supersede | negative_transfer
	Domain            string                    `json:"domain"`     // work | life | general
	OriginSpace       string                    `json:"origin_space,omitempty"`
	Projects          []string                  `json:"projects,omitempty"`
	RecordedAt        string                    `json:"recorded_at"`
	SourceRef         string                    `json:"source_ref,omitempty"`
	OwnerQuote        string                    `json:"owner_quote,omitempty"`
	PrimedByFrameID   string                    `json:"primed_by_frame_id,omitempty"`
	ConfirmedDecision *ConfirmedDecisionPayload `json:"confirmed_decision,omitempty"`
	ExplicitSupersede *ExplicitSupersedePayload `json:"explicit_supersede,omitempty"`
	NegativeTransfer  *NegativeTransferPayload  `json:"negative_transfer,omitempty"`
}

// LedgerFeedbackRequest matches the memory.ledger_feedback RPC request schema.
type LedgerFeedbackRequest struct {
	Contribution string                `json:"contribution"`
	BatchID      string                `json:"batch_id"`
	SessionID    string                `json:"session_id"`
	Trigger      string                `json:"trigger"`
	EmittedAt    string                `json:"emitted_at"`
	Auth         FeedbackAuth          `json:"auth"`
	Events       []LedgerFeedbackEvent `json:"events"`
}

// FeedbackRejection reports one rejected event in a feedback batch receipt.
type FeedbackRejection struct {
	IdempotencyKey string `json:"idempotency_key"`
	Code           string `json:"code"`
	Detail         string `json:"detail,omitempty"`
}

// LedgerFeedbackResponse is the deterministic receipt returned by memory.ledger_feedback.
type LedgerFeedbackResponse struct {
	BatchID       string              `json:"batch_id"`
	Mode          string              `json:"mode"`
	AppliedToLive bool                `json:"applied_to_live"`
	Accepted      int                 `json:"accepted"`
	Deduped       int                 `json:"deduped"`
	Rejected      []FeedbackRejection `json:"rejected,omitempty"`
}

// LedgerFeedbackRecord is one persisted audit row in <dataDir>/analogy/ledger-feedback.jsonl.
type LedgerFeedbackRecord struct {
	BatchID         string `json:"batch_id"`
	SessionHash     string `json:"session_hash,omitempty"`
	Trigger         string `json:"trigger"`
	Mode            string `json:"mode"`
	RecordedAt      string `json:"recorded_at"`
	IdempotencyKey  string `json:"idempotency_key"`
	EventType       string `json:"event_type"`
	Domain          string `json:"domain"`
	SourceRef       string `json:"source_ref,omitempty"`
	EpistemicAuth   string `json:"epistemic_auth"` // verified_self | unverified_recap | unverified
	Status          string `json:"status"`         // accepted | downgraded_unverified
	PrimedByFrameID string `json:"primed_by_frame_id,omitempty"`
	TargetID        string `json:"target_id,omitempty"`
	FrameID         string `json:"frame_id,omitempty"`
	TargetTension   string `json:"target_tension,omitempty"`
	BreakCondition  string `json:"break_condition,omitempty"`
	TraceID         string `json:"trace_id,omitempty"`
}

// NegativeTransferRecord is one active negative-transfer blocklist entry persisted
// in <dataDir>/analogy/negative-transfers.jsonl.
type NegativeTransferRecord struct {
	IdempotencyKey string `json:"idempotency_key"`
	FrameID        string `json:"frame_id"`
	TargetTension  string `json:"target_tension"`
	Reason         string `json:"reason"`
	BreakCondition string `json:"break_condition,omitempty"`
	TraceID        string `json:"trace_id,omitempty"`
	SourceRef      string `json:"source_ref,omitempty"`
	EpistemicAuth  string `json:"epistemic_auth"`
	RecordedAt     string `json:"recorded_at"`
}

// FeedbackOptions controls ApplyLedgerFeedback execution.
type FeedbackOptions struct {
	PrivateKeywords []string
	Now             func() time.Time
}

// ValidateLedgerFeedbackRequest validates top-level memory.ledger_feedback parameters.
func ValidateLedgerFeedbackRequest(req *LedgerFeedbackRequest) error {
	if req == nil {
		return errors.New("feedback request is nil")
	}
	req.Contribution = strings.TrimSpace(req.Contribution)
	req.BatchID = strings.TrimSpace(req.BatchID)
	if len(req.BatchID) < 8 || len(req.BatchID) > 128 {
		return errors.New("batch_id must be 8 to 128 characters")
	}
	req.SessionID = strings.TrimSpace(req.SessionID)
	if len(req.SessionID) < 4 || len(req.SessionID) > 128 {
		return errors.New("session_id must be 4 to 128 characters")
	}
	req.Trigger = strings.ToLower(strings.TrimSpace(req.Trigger))
	switch req.Trigger {
	case FeedbackTriggerTopicClose, FeedbackTriggerPreCompact, FeedbackTriggerExplicitConfirm:
	default:
		return fmt.Errorf("invalid trigger %q", req.Trigger)
	}
	req.EmittedAt = strings.TrimSpace(req.EmittedAt)
	if req.EmittedAt == "" {
		return errors.New("emitted_at is required")
	}
	if _, err := time.Parse(time.RFC3339, req.EmittedAt); err != nil {
		return fmt.Errorf("emitted_at must be RFC 3339: %w", err)
	}
	req.Auth.ActorRole = strings.ToLower(strings.TrimSpace(req.Auth.ActorRole))
	switch req.Auth.ActorRole {
	case FeedbackActorOwner, FeedbackActorAssistant, FeedbackActorSystem:
	default:
		return fmt.Errorf("invalid auth.actor_role %q", req.Auth.ActorRole)
	}
	req.Auth.OriginType = strings.ToLower(strings.TrimSpace(req.Auth.OriginType))
	switch req.Auth.OriginType {
	case FeedbackOriginDirectUserTurn, FeedbackOriginAssistantSummary, FeedbackOriginAutoCompact:
	default:
		return fmt.Errorf("invalid auth.origin_type %q", req.Auth.OriginType)
	}
	if len(req.Events) == 0 || len(req.Events) > 32 {
		return errors.New("events must contain 1 to 32 items")
	}
	return nil
}

// ApplyLedgerFeedback processes a delayed batch of DiscussionLedger feedback events
// with idempotency deduplication, strict verified_self authorization, immediate
// negative-transfer blocking, and complete shadow isolation (never modifying
// stances-state.json or state.json, and never nesting analogy.lock with stance-v2.lock).
func ApplyLedgerFeedback(
	ctx context.Context,
	dataDir string,
	mode string,
	req LedgerFeedbackRequest,
	opts FeedbackOptions,
) (LedgerFeedbackResponse, error) {
	if err := ValidateLedgerFeedbackRequest(&req); err != nil {
		return LedgerFeedbackResponse{}, err
	}
	modeNorm := strings.ToLower(strings.TrimSpace(mode))
	if modeNorm == "" {
		modeNorm = "shadow"
	}
	resp := LedgerFeedbackResponse{
		BatchID:       req.BatchID,
		Mode:          modeNorm,
		AppliedToLive: false, // feedback writes isolated shadow/analogy sidecars only until live cutover
	}
	if modeNorm == "off" {
		return RejectAllFeedbackModeOff(req), nil
	}
	if strings.TrimSpace(dataDir) == "" {
		return resp, nil
	}
	if ctx != nil && ctx.Err() != nil {
		return resp, ctx.Err()
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	nowTime := nowFn().UTC()
	nowStr := nowTime.Format(time.RFC3339)

	// Step 1: Acquire analogy.lock, deduplicate against committed ledger-feedback.jsonl,
	// validate/classify every event, and persist analogy side effects
	// (negative-transfers.jsonl + verified Ruler counterexamples) with idempotent
	// per-key deduplication BEFORE releasing analogy.lock.
	// IMPORTANT: ledger-feedback.jsonl (the idempotency commit index) is NOT written
	// until Step 3 after ALL side effects (including Step 2 stance-v2 events) succeed,
	// so any Step 2 failure or ctx cancellation leaves retries safe without event loss.
	var sv2Events []stancev2.StanceEvent
	var newFBRecords []LedgerFeedbackRecord
	err := func() error {
		rel, lerr := AcquireFileLock(dataDir)
		if lerr != nil {
			return lerr
		}
		defer rel()

		if derr := drainPendingForgetsLocked(dataDir); derr != nil {
			return derr
		}

		existingFB, _, ferr := loadLedgerFeedbackFile(LedgerFeedbackPath(dataDir))
		if ferr != nil {
			return ferr
		}
		seenIdem := make(map[string]bool, len(existingFB)+len(req.Events))
		for _, rec := range existingFB {
			if rec.IdempotencyKey != "" {
				seenIdem[rec.IdempotencyKey] = true
			}
		}

		var newNegRecords []NegativeTransferRecord
		type rulerCE struct {
			frameID string
			ce      Counterexample
		}
		var rulerCEs []rulerCE

		reject := func(idem, code, detail string) {
			resp.Rejected = append(resp.Rejected, FeedbackRejection{
				IdempotencyKey: idem,
				Code:           code,
				Detail:         detail,
			})
		}

		sessionHash := hashSessionID(req.SessionID)

		for _, ev := range req.Events {
			idem := strings.TrimSpace(ev.IdempotencyKey)
			if len(idem) < 16 || len(idem) > 128 {
				reject(idem, FeedbackRejectInvalidPayload, "idempotency_key must be 16 to 128 characters")
				continue
			}
			if seenIdem[idem] {
				resp.Deduped++
				continue
			}

			evType := strings.ToLower(strings.TrimSpace(ev.EventType))
			dom := strings.ToLower(strings.TrimSpace(ev.Domain))
			if IsHealthDomain(dom) {
				reject(idem, FeedbackRejectHealthDomain, "health domain is strictly forbidden")
				continue
			}
			switch dom {
			case DomainWork, DomainLife, DomainGeneral:
			default:
				reject(idem, FeedbackRejectInvalidPayload, fmt.Sprintf("invalid domain %q", ev.Domain))
				continue
			}

			recAt := strings.TrimSpace(ev.RecordedAt)
			if recAt == "" {
				recAt = nowStr
			} else if _, perr := time.Parse(time.RFC3339, recAt); perr != nil {
				reject(idem, FeedbackRejectInvalidPayload, "recorded_at must be RFC 3339")
				continue
			}

			if len(opts.PrivateKeywords) > 0 && feedbackEventMatchesPrivacy(ev, opts.PrivateKeywords) {
				reject(idem, FeedbackRejectPrivacyKeyword, "event matched private keyword filter")
				continue
			}

			ownerQuote := collapseSpaces(ev.OwnerQuote)
			isVerifiedSelf := req.Auth.HubVerified &&
				req.Auth.ActorRole == FeedbackActorOwner &&
				req.Auth.OriginType == FeedbackOriginDirectUserTurn &&
				ownerQuote != ""

			day := extractDay(recAt, nowStr)
			srcRef := TruncateUTF8Bytes(strings.TrimSpace(ev.SourceRef), 160)
			if srcRef == "" {
				srcRef = "conv/" + TruncateUTF8Bytes(req.SessionID, 96)
			}
			projects := cleanUniqueStrings(ev.Projects, 8)
			originSpace := TruncateUTF8Bytes(strings.TrimSpace(ev.OriginSpace), 128)
			primedBy := TruncateUTF8Bytes(strings.TrimSpace(ev.PrimedByFrameID), 64)

			switch evType {
			case FeedbackEventExplicitSupersede:
				p := ev.ExplicitSupersede
				if p == nil {
					reject(idem, FeedbackRejectInvalidPayload, "explicit_supersede payload is required")
					continue
				}
				targetID := strings.TrimSpace(p.TargetID)
				basis := strings.ToLower(strings.TrimSpace(p.Basis))
				newProp := collapseSpaces(p.NewProposition)
				if len(targetID) < 4 || len(targetID) > 64 || newProp == "" {
					reject(idem, FeedbackRejectInvalidPayload, "explicit_supersede requires target_id and new_proposition")
					continue
				}
				switch basis {
				case stancev2.SupersedeBasisLedgerTargetID, stancev2.SupersedeBasisSideBySideConfirmed, stancev2.SupersedeBasisSelfRetract:
				default:
					reject(idem, FeedbackRejectInvalidPayload, fmt.Sprintf("invalid supersede basis %q", p.Basis))
					continue
				}
				if !isVerifiedSelf {
					reject(idem, FeedbackRejectUnverified, "explicit_supersede requires hub_verified owner direct_user_turn with owner_quote")
					continue
				}
				if basis == stancev2.SupersedeBasisSideBySideConfirmed && !p.SideBySideShown {
					reject(idem, FeedbackRejectSideBySideNotShown, "side_by_side_confirmed requires side_by_side_shown=true")
					continue
				}
				if basis == stancev2.SupersedeBasisSelfRetract && !stancev2.HasExplicitSelfRetractSignal(ownerQuote) {
					reject(idem, FeedbackRejectMissingRetractCue, "self_retract requires explicit self-referential retraction wording in owner_quote")
					continue
				}

				speechAct := stancev2.ActDecide
				if basis == stancev2.SupersedeBasisSelfRetract {
					speechAct = stancev2.ActRetract
				}
				sv2Events = append(sv2Events, stancev2.StanceEvent{
					Kind:             stancev2.EventKindSupersedeConfirmed,
					Day:              day,
					RecordedAt:       recAt,
					Source:           "live_ledger",
					Ref:              srcRef,
					Domain:           dom,
					OriginSpace:      originSpace,
					Projects:         projects,
					SpeechAct:        speechAct,
					EpistemicAuth:    stancev2.AuthVerifiedSelf,
					Commitment:       stancev2.CommitHardDecision,
					ReactionQuote:    TruncateUTF8Bytes(ownerQuote, 240),
					Proposition:      TruncateUTF8Bytes(newProp, 240),
					Condition:        TruncateUTF8Bytes(collapseSpaces(p.NewCondition), 160),
					ExplicitTargetID: targetID,
					LinkedPositionID: targetID,
					LinkerRelation:   stancev2.RelExplicitSupersede,
					SupersedeBasis:   basis,
					SideBySideShown:  p.SideBySideShown,
					IdempotencyKey:   idem,
				})
				newFBRecords = append(newFBRecords, LedgerFeedbackRecord{
					BatchID:         req.BatchID,
					SessionHash:     sessionHash,
					Trigger:         req.Trigger,
					Mode:            modeNorm,
					RecordedAt:      recAt,
					IdempotencyKey:  idem,
					EventType:       evType,
					Domain:          dom,
					SourceRef:       srcRef,
					EpistemicAuth:   stancev2.AuthVerifiedSelf,
					Status:          "accepted",
					PrimedByFrameID: primedBy,
					TargetID:        targetID,
				})
				seenIdem[idem] = true
				resp.Accepted++

			case FeedbackEventConfirmedDecision:
				p := ev.ConfirmedDecision
				if p == nil {
					reject(idem, FeedbackRejectInvalidPayload, "confirmed_decision payload is required")
					continue
				}
				topic := TruncateUTF8Bytes(collapseSpaces(p.Topic), 120)
				prop := TruncateUTF8Bytes(collapseSpaces(p.Proposition), 240)
				commit := strings.ToLower(strings.TrimSpace(p.Commitment))
				if topic == "" || prop == "" {
					reject(idem, FeedbackRejectInvalidPayload, "confirmed_decision requires topic and proposition")
					continue
				}
				if commit != stancev2.CommitHardDecision && commit != stancev2.CommitConditional {
					reject(idem, FeedbackRejectInvalidPayload, fmt.Sprintf("invalid commitment %q", p.Commitment))
					continue
				}
				act := strings.ToLower(strings.TrimSpace(p.SpeechAct))
				if act == "" {
					act = stancev2.ActDecide
				}
				switch act {
				case stancev2.ActDecide, stancev2.ActVeto, stancev2.ActCondition, stancev2.ActAssert:
				default:
					reject(idem, FeedbackRejectInvalidPayload, fmt.Sprintf("invalid speech_act %q", p.SpeechAct))
					continue
				}

				epAuth := stancev2.AuthVerifiedSelf
				fbStatus := "accepted"
				if !isVerifiedSelf {
					// Strict invariant: unverified/assistant/compact confirmed decisions
					// are downgraded to unverified_recap and NEVER promoted to held.
					epAuth = stancev2.AuthUnverifiedRecap
					fbStatus = "downgraded_unverified"
				}
				sv2Events = append(sv2Events, stancev2.StanceEvent{
					Kind:           stancev2.EventKindExtract,
					Day:            day,
					RecordedAt:     recAt,
					Source:         "live_ledger",
					Ref:            srcRef,
					Domain:         dom,
					Topic:          topic,
					OriginSpace:    originSpace,
					Projects:       projects,
					SpeechAct:      act,
					EpistemicAuth:  epAuth,
					Commitment:     commit,
					ReactionQuote:  TruncateUTF8Bytes(ownerQuote, 240),
					Proposition:    prop,
					Condition:      TruncateUTF8Bytes(collapseSpaces(p.Condition), 160),
					LinkerRelation: stancev2.RelNew,
					IdempotencyKey: idem,
				})
				newFBRecords = append(newFBRecords, LedgerFeedbackRecord{
					BatchID:         req.BatchID,
					SessionHash:     sessionHash,
					Trigger:         req.Trigger,
					Mode:            modeNorm,
					RecordedAt:      recAt,
					IdempotencyKey:  idem,
					EventType:       evType,
					Domain:          dom,
					SourceRef:       srcRef,
					EpistemicAuth:   epAuth,
					Status:          fbStatus,
					PrimedByFrameID: primedBy,
				})
				seenIdem[idem] = true
				resp.Accepted++

			case FeedbackEventNegativeTransfer:
				p := ev.NegativeTransfer
				if p == nil {
					reject(idem, FeedbackRejectInvalidPayload, "negative_transfer payload is required")
					continue
				}
				frameID := strings.TrimSpace(p.FrameID)
				tension := TruncateUTF8Bytes(collapseSpaces(p.TargetTension), MaxNegativeTransferTensionBytes)
				reason := TruncateUTF8Bytes(collapseSpaces(p.Reason), 200)
				breakCond := TruncateUTF8Bytes(collapseSpaces(p.BreakCondition), 160)
				traceID := TruncateUTF8Bytes(strings.TrimSpace(p.TraceID), 64)
				if len(frameID) < 4 || len(frameID) > 64 ||
					utf8.RuneCountInString(tension) < 4 ||
					utf8.RuneCountInString(reason) < 4 {
					reject(idem, FeedbackRejectInvalidPayload, "negative_transfer requires frame_id, target_tension, and reason")
					continue
				}

				epAuth := "unverified"
				fbStatus := "downgraded_unverified"
				if isVerifiedSelf {
					epAuth = stancev2.AuthVerifiedSelf
					fbStatus = "accepted"
				}
				newNegRecords = append(newNegRecords, NegativeTransferRecord{
					IdempotencyKey: idem,
					FrameID:        frameID,
					TargetTension:  tension,
					Reason:         reason,
					BreakCondition: breakCond,
					TraceID:        traceID,
					SourceRef:      srcRef,
					EpistemicAuth:  epAuth,
					RecordedAt:     recAt,
				})
				if isVerifiedSelf && breakCond != "" {
					rulerCEs = append(rulerCEs, rulerCE{
						frameID: frameID,
						ce: Counterexample{
							ID:                "nt:" + idem,
							BoundaryNarrowing: breakCond,
							At:                recAt,
						},
					})
				}
				newFBRecords = append(newFBRecords, LedgerFeedbackRecord{
					BatchID:        req.BatchID,
					SessionHash:    sessionHash,
					Trigger:        req.Trigger,
					Mode:           modeNorm,
					RecordedAt:     recAt,
					IdempotencyKey: idem,
					EventType:      evType,
					Domain:         dom,
					SourceRef:      srcRef,
					EpistemicAuth:  epAuth,
					Status:         fbStatus,
					FrameID:        frameID,
					TargetTension:  tension,
					BreakCondition: breakCond,
					TraceID:        traceID,
				})
				seenIdem[idem] = true
				resp.Accepted++

			default:
				reject(idem, FeedbackRejectInvalidPayload, fmt.Sprintf("invalid event_type %q", ev.EventType))
			}
		}

		sub := StoreDir(dataDir)
		if len(newNegRecords) > 0 {
			if err := os.MkdirAll(sub, 0o700); err != nil {
				return err
			}
			_ = os.Chmod(sub, 0o700)
			existingNeg, _, nerr := loadNegativeTransfersFile(NegativeTransfersPath(dataDir))
			if nerr != nil {
				return nerr
			}
			seenNegKey := make(map[string]bool, len(existingNeg))
			for _, ex := range existingNeg {
				if ex.IdempotencyKey != "" {
					seenNegKey[ex.IdempotencyKey] = true
				}
			}
			combined := existingNeg
			addedNeg := 0
			for _, nr := range newNegRecords {
				if nr.IdempotencyKey != "" && seenNegKey[nr.IdempotencyKey] {
					continue
				}
				if nr.IdempotencyKey != "" {
					seenNegKey[nr.IdempotencyKey] = true
				}
				combined = append(combined, nr)
				addedNeg++
			}
			if addedNeg > 0 {
				if err := writeNegativeTransfersJSONLAtomic(sub, combined); err != nil {
					return err
				}
			}
		}
		if len(rulerCEs) > 0 {
			rulSnap, rulExists, rerr := loadRulersWithExistence(dataDir)
			if rerr != nil {
				return fmt.Errorf("load %s for negative transfer counterexample: %w", RulersFile, rerr)
			}
			if rulExists {
				changed := false
				for _, item := range rulerCEs {
					for _, r := range rulSnap.Rulers {
						if r == nil || r.Status == RulerStatusRetired {
							continue
						}
						if slices.Contains(r.SupportingFrames, item.frameID) {
							if ApplyRulerCounterexample(r, item.ce) {
								changed = true
							}
						}
					}
				}
				if changed {
					EnforceActiveRulerBudget(rulSnap.Rulers)
					sortRulersDeterministic(rulSnap.Rulers)
					rulSnap.UpdatedAt = nowStr
					if serr := SaveRulersLocked(dataDir, rulSnap); serr != nil {
						return serr
					}
				}
			}
		}
		return nil
	}()
	if err != nil {
		return resp, err
	}

	// Step 2: Persist accepted stance-v2 feedback events strictly OUTSIDE analogy.lock
	// under stance-v2.lock so the two locks are never held simultaneously.
	// stance-v2 deduplicates by IdempotencyKey so retries after partial failure are safe.
	if len(sv2Events) > 0 {
		if testBeforeStanceV2Commit != nil {
			if hookErr := testBeforeStanceV2Commit(ctx, sv2Events); hookErr != nil {
				return resp, hookErr
			}
		}
		relSV2, lerr := stancev2.AcquireFileLock(dataDir)
		if lerr != nil {
			return resp, lerr
		}
		_, _, _, aerr := stancev2.AppendAndFoldIncrementalLocked(ctx, dataDir, sv2Events, nowTime)
		relSV2()
		if aerr != nil {
			return resp, aerr
		}
	}

	// Step 3: Commit the idempotency index (ledger-feedback.jsonl) LAST under analogy.lock
	// only after every side effect in Steps 1 and 2 succeeded. Re-check committed keys
	// so concurrent identical batches never double-append or double-report accepted.
	if len(newFBRecords) > 0 {
		if cerr := func() error {
			rel, lerr := AcquireFileLock(dataDir)
			if lerr != nil {
				return lerr
			}
			defer rel()

			sub := StoreDir(dataDir)
			if err := os.MkdirAll(sub, 0o700); err != nil {
				return err
			}
			_ = os.Chmod(sub, 0o700)

			existingFB, _, ferr := loadLedgerFeedbackFile(LedgerFeedbackPath(dataDir))
			if ferr != nil {
				return ferr
			}
			committed := make(map[string]bool, len(existingFB))
			for _, rec := range existingFB {
				if rec.IdempotencyKey != "" {
					committed[rec.IdempotencyKey] = true
				}
			}
			for _, rec := range newFBRecords {
				if rec.IdempotencyKey != "" && committed[rec.IdempotencyKey] {
					if resp.Accepted > 0 {
						resp.Accepted--
					}
					resp.Deduped++
					continue
				}
				if err := appendJSONLineLocked(sub, LedgerFeedbackFile, rec); err != nil {
					return err
				}
				if rec.IdempotencyKey != "" {
					committed[rec.IdempotencyKey] = true
				}
			}
			return nil
		}(); cerr != nil {
			return resp, cerr
		}
	}

	return resp, nil
}

// LoadNegativeTransfersReadOnly reads negative-transfers.jsonl without locking or writing.
func LoadNegativeTransfersReadOnly(dataDir string) ([]NegativeTransferRecord, bool, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, false, nil
	}
	return loadNegativeTransfersFile(NegativeTransfersPath(dataDir))
}

func loadNegativeTransfersFile(path string) ([]NegativeTransferRecord, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()

	br := bufio.NewReaderSize(f, 32*1024)
	var out []NegativeTransferRecord
	hasCorrupt := false
	for {
		line, rerr := readRawLineBounded(br, maxFrameLineBytes)
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var rec NegativeTransferRecord
			if uerr := json.Unmarshal(trimmed, &rec); uerr != nil {
				hasCorrupt = true
			} else {
				out = append(out, rec)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return out, true, rerr
		}
	}
	return out, hasCorrupt, nil
}

func writeNegativeTransfersJSONLAtomic(subDir string, recs []NegativeTransferRecord) error {
	var buf bytes.Buffer
	for _, r := range recs {
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return writeBytesAtomic(subDir, NegativeTransfersFile, buf.Bytes())
}

// LoadLedgerFeedbackReadOnly reads ledger-feedback.jsonl without locking or writing.
func LoadLedgerFeedbackReadOnly(dataDir string) ([]LedgerFeedbackRecord, bool, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, false, nil
	}
	return loadLedgerFeedbackFile(LedgerFeedbackPath(dataDir))
}

func loadLedgerFeedbackFile(path string) ([]LedgerFeedbackRecord, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()

	br := bufio.NewReaderSize(f, 32*1024)
	var out []LedgerFeedbackRecord
	hasCorrupt := false
	for {
		line, rerr := readRawLineBounded(br, maxFrameLineBytes)
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var rec LedgerFeedbackRecord
			if uerr := json.Unmarshal(trimmed, &rec); uerr != nil {
				hasCorrupt = true
			} else {
				out = append(out, rec)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return out, true, rerr
		}
	}
	return out, hasCorrupt, nil
}

// NormalizeTensionKey normalizes a fork or target_tension string for exact
// negative-transfer matching.
func NormalizeTensionKey(s string) string {
	return strings.ToLower(collapseSpaces(s))
}

// normalizeNegTransferKey applies the canonical 160-byte UTF-8 truncation
// before case/whitespace normalization so negative-transfer storage and lookup
// always compare identical canonical keys (including long >160 B forks and
// multibyte UTF-8 text).
func normalizeNegTransferKey(s string) string {
	return NormalizeTensionKey(TruncateUTF8Bytes(collapseSpaces(s), MaxNegativeTransferTensionBytes))
}

// IsNegativeTransferBlocked reports whether (frameID, fork/poles) matches any
// recorded negative transfer entry using normalized exact equality on fork or
// tension poles (case-, whitespace-, and 160-byte UTF-8 truncation-normalized,
// without substring or token subset over-blocking).
func IsNegativeTransferBlocked(records []NegativeTransferRecord, frameID, fork string, poles []string) (bool, NegativeTransferRecord) {
	fid := strings.TrimSpace(frameID)
	if fid == "" || len(records) == 0 {
		return false, NegativeTransferRecord{}
	}
	targets := make(map[string]bool, 5)
	if forkNorm := normalizeNegTransferKey(fork); forkNorm != "" {
		targets[forkNorm] = true
	}
	if len(poles) >= 2 {
		p0, p1 := strings.TrimSpace(poles[0]), strings.TrimSpace(poles[1])
		for _, cand := range []string{
			p0 + " vs " + p1,
			p1 + " vs " + p0,
			p0 + " " + p1,
			p1 + " " + p0,
		} {
			if k := normalizeNegTransferKey(cand); k != "" {
				targets[k] = true
			}
		}
	} else if len(poles) == 1 {
		if k := normalizeNegTransferKey(poles[0]); k != "" {
			targets[k] = true
		}
	}
	if len(targets) == 0 {
		return false, NegativeTransferRecord{}
	}

	for _, rec := range records {
		if strings.TrimSpace(rec.FrameID) != fid {
			continue
		}
		ntNorm := normalizeNegTransferKey(rec.TargetTension)
		if ntNorm == "" {
			continue
		}
		if targets[ntNorm] {
			return true, rec
		}
	}
	return false, NegativeTransferRecord{}
}

func feedbackEventMatchesPrivacy(ev LedgerFeedbackEvent, privateKeywords []string) bool {
	if len(privateKeywords) == 0 {
		return false
	}
	check := func(s string) bool {
		return s != "" && triage.PrivateLine(s, privateKeywords)
	}
	if check(ev.OriginSpace) || check(ev.OwnerQuote) || check(ev.SourceRef) {
		return true
	}
	for _, p := range ev.Projects {
		if check(p) {
			return true
		}
	}
	if ev.ConfirmedDecision != nil {
		if check(ev.ConfirmedDecision.Topic) || check(ev.ConfirmedDecision.Proposition) || check(ev.ConfirmedDecision.Condition) {
			return true
		}
	}
	if ev.ExplicitSupersede != nil {
		if check(ev.ExplicitSupersede.NewProposition) || check(ev.ExplicitSupersede.NewCondition) {
			return true
		}
	}
	if ev.NegativeTransfer != nil {
		if check(ev.NegativeTransfer.TargetTension) || check(ev.NegativeTransfer.Reason) || check(ev.NegativeTransfer.BreakCondition) {
			return true
		}
	}
	return false
}

func extractDay(timestamps ...string) string {
	for _, ts := range timestamps {
		t := strings.TrimSpace(ts)
		if len(t) >= 10 && t[4] == '-' && t[7] == '-' {
			if isASCIIAllDigits(t[:4]) && isASCIIAllDigits(t[5:7]) && isASCIIAllDigits(t[8:10]) {
				return t[:10]
			}
		}
	}
	return ""
}

// countForgetHitsInFeedbackAndNegTransfers scans ledger-feedback.jsonl and
// negative-transfers.jsonl read-only to preserve ForgetSources zero-hit zero-write.
func countForgetHitsInFeedbackAndNegTransfers(dataDir string, match func(ref string) bool, removedFrameIDs map[string]bool) (int, error) {
	hits := 0
	fbRecs, _, err := loadLedgerFeedbackFile(LedgerFeedbackPath(dataDir))
	if err != nil {
		return 0, err
	}
	for _, r := range fbRecs {
		if (r.SourceRef != "" && match(r.SourceRef)) || (r.FrameID != "" && removedFrameIDs[r.FrameID]) {
			hits++
		}
	}
	negRecs, _, err := loadNegativeTransfersFile(NegativeTransfersPath(dataDir))
	if err != nil {
		return 0, err
	}
	for _, r := range negRecs {
		if (r.SourceRef != "" && match(r.SourceRef)) || (r.FrameID != "" && removedFrameIDs[r.FrameID]) {
			hits++
		}
	}
	return hits, nil
}

// purgeFeedbackAndNegTransfersLocked removes forgotten source_ref or deleted frame_id
// rows from ledger-feedback.jsonl and negative-transfers.jsonl. Caller MUST hold analogy.lock.
func purgeFeedbackAndNegTransfersLocked(dataDir string, match func(ref string) bool, removedFrameIDs map[string]bool) (int, error) {
	sub := StoreDir(dataDir)
	totalRemoved := 0

	fbRecs, _, err := loadLedgerFeedbackFile(LedgerFeedbackPath(dataDir))
	if err != nil {
		return 0, err
	}
	if len(fbRecs) > 0 {
		keptFB := make([]LedgerFeedbackRecord, 0, len(fbRecs))
		removedFB := 0
		for _, r := range fbRecs {
			if (r.SourceRef != "" && match(r.SourceRef)) || (r.FrameID != "" && removedFrameIDs[r.FrameID]) {
				removedFB++
				continue
			}
			keptFB = append(keptFB, r)
		}
		if removedFB > 0 {
			var buf bytes.Buffer
			for _, r := range keptFB {
				b, merr := json.Marshal(r)
				if merr != nil {
					return 0, merr
				}
				buf.Write(b)
				buf.WriteByte('\n')
			}
			if err := writeBytesAtomic(sub, LedgerFeedbackFile, buf.Bytes()); err != nil {
				return 0, err
			}
			totalRemoved += removedFB
		}
	}

	negRecs, _, err := loadNegativeTransfersFile(NegativeTransfersPath(dataDir))
	if err != nil {
		return 0, err
	}
	if len(negRecs) > 0 {
		keptNeg := make([]NegativeTransferRecord, 0, len(negRecs))
		removedNeg := 0
		for _, r := range negRecs {
			if (r.SourceRef != "" && match(r.SourceRef)) || (r.FrameID != "" && removedFrameIDs[r.FrameID]) {
				removedNeg++
				continue
			}
			keptNeg = append(keptNeg, r)
		}
		if removedNeg > 0 {
			if err := writeNegativeTransfersJSONLAtomic(sub, keptNeg); err != nil {
				return 0, err
			}
			totalRemoved += removedNeg
		}
	}

	return totalRemoved, nil
}
