package federation

import (
	"errors"

	"github.com/nwverse/persona/server/internal/db"
)

// ErrDRSelfFenced is returned when a stale primary observes a newer term or
// distinct incarnation of its own hub identity and enters STONITH self-fencing.
var ErrDRSelfFenced = errors.New("dr_self_fenced")

// DRFenceAction is the closed STONITH-lite decision set returned by EvaluateDRFence.
type DRFenceAction struct{ code string }

var (
	// DRFenceIgnore leaves the current mesh group and quarantine state unchanged.
	DRFenceIgnore = DRFenceAction{code: "ignore"}
	// DRFenceSelfFence halts the local hub into persistent self_fenced quarantine.
	DRFenceSelfFence = DRFenceAction{code: "self_fence"}
	// DRFenceDemote allows clean demotion to a distinct center hub with a newer election.
	DRFenceDemote = DRFenceAction{code: "demote"}
	// DRFenceAdopt allows adopting a higher term for this same hub instance (e.g. pairing or remote setCenter).
	DRFenceAdopt = DRFenceAction{code: "adopt"}
)

func (a DRFenceAction) String() string {
	if a.code == "" {
		return DRFenceIgnore.code
	}
	return a.code
}

// DRFenceResult describes the STONITH-lite decision and audit fields for one observed peer claim.
type DRFenceResult struct {
	action       DRFenceAction
	reason       string
	localTerm    int64
	observedTerm int64
	observedFrom string
}

func (r DRFenceResult) Action() DRFenceAction { return r.action }
func (r DRFenceResult) Reason() string        { return r.reason }
func (r DRFenceResult) LocalTerm() int64      { return r.localTerm }
func (r DRFenceResult) ObservedTerm() int64   { return r.observedTerm }
func (r DRFenceResult) ObservedFrom() string  { return r.observedFrom }

// EvaluateDRFence decides whether an observed center/term/instance claim from peerHubID
// requires STONITH-lite self-fencing, clean demotion, same-instance term adoption, or no action.
func EvaluateDRFence(selfHubID, selfInstance string, cur Group, selfFenced bool, peerHubID, proposalCenter string, proposalTerm int64, proposalInstance string) DRFenceResult {
	return evaluateDRFence(selfHubID, selfInstance, cur, selfFenced, peerHubID, proposalCenter, proposalTerm, proposalInstance, false)
}

func evaluateDRFence(selfHubID, selfInstance string, cur Group, selfFenced bool, peerHubID, proposalCenter string, proposalTerm int64, proposalInstance string, sameHubRecord bool) DRFenceResult {
	if selfHubID == "" || proposalCenter == "" {
		return DRFenceResult{action: DRFenceIgnore}
	}
	if selfFenced {
		return DRFenceResult{
			action:       DRFenceIgnore,
			reason:       "already_self_fenced",
			localTerm:    cur.Term,
			observedTerm: proposalTerm,
			observedFrom: peerHubID,
		}
	}
	if proposalCenter == selfHubID {
		if proposalInstance != "" && selfInstance != "" {
			if proposalInstance == selfInstance {
				if proposalTerm > cur.Term {
					return DRFenceResult{
						action:       DRFenceAdopt,
						reason:       "observed_higher_term_same_instance",
						localTerm:    cur.Term,
						observedTerm: proposalTerm,
						observedFrom: peerHubID,
					}
				}
				return DRFenceResult{action: DRFenceIgnore}
			}
			if proposalTerm >= cur.Term {
				reason := "observed_different_instance_same_hub_id"
				if proposalTerm > cur.Term {
					reason = "observed_higher_term_different_instance_same_hub_id"
				}
				return DRFenceResult{
					action:       DRFenceSelfFence,
					reason:       reason,
					localTerm:    cur.Term,
					observedTerm: proposalTerm,
					observedFrom: peerHubID,
				}
			}
			return DRFenceResult{action: DRFenceIgnore}
		}
		// N-1 peer (missing instance ID): only self-fence when currently acting as center
		// and either a peer relayed a record authored by our own hub_id at a higher term,
		// or the observed term jumped by at least DRPromoteEpochBump (+100). Never false-fence
		// on a normal +1 pairing bump or remote setCenter(self) when cur.Center != selfHubID.
		if cur.Center == selfHubID {
			if sameHubRecord && proposalTerm > cur.Term {
				return DRFenceResult{
					action:       DRFenceSelfFence,
					reason:       "observed_higher_term_same_hub_record",
					localTerm:    cur.Term,
					observedTerm: proposalTerm,
					observedFrom: peerHubID,
				}
			}
			if proposalTerm >= cur.Term+db.DRPromoteEpochBump {
				return DRFenceResult{
					action:       DRFenceSelfFence,
					reason:       "observed_dr_epoch_jump_same_hub_id",
					localTerm:    cur.Term,
					observedTerm: proposalTerm,
					observedFrom: peerHubID,
				}
			}
		}
		if proposalTerm > cur.Term {
			return DRFenceResult{
				action:       DRFenceAdopt,
				reason:       "observed_higher_term_n_minus_1_peer",
				localTerm:    cur.Term,
				observedTerm: proposalTerm,
				observedFrom: peerHubID,
			}
		}
		return DRFenceResult{action: DRFenceIgnore}
	}
	if proposalTerm > cur.Term || (proposalTerm == cur.Term && (cur.Center == "" || proposalCenter < cur.Center)) {
		return DRFenceResult{
			action:       DRFenceDemote,
			reason:       "observed_newer_other_center",
			localTerm:    cur.Term,
			observedTerm: proposalTerm,
			observedFrom: peerHubID,
		}
	}
	return DRFenceResult{action: DRFenceIgnore}
}

// EvaluateDRRecordFence applies STONITH-lite fence evaluation to a topology record relayed from peerHubID.
// When rec.HubID == selfHubID, rec.Instance identifies that incarnation of selfHubID (when it is center);
// for any other peer's record, rec.CenterInstance identifies the center's incarnation.
func EvaluateDRRecordFence(selfHubID, selfInstance string, cur Group, selfFenced bool, peerHubID string, rec *Record) DRFenceResult {
	if rec == nil || selfHubID == "" {
		return DRFenceResult{action: DRFenceIgnore}
	}
	if rec.HubID == selfHubID {
		center := rec.Center
		if center == "" {
			center = selfHubID
		}
		inst := rec.Instance
		if center != selfHubID {
			inst = rec.CenterInstance
		}
		return evaluateDRFence(selfHubID, selfInstance, cur, selfFenced, peerHubID, center, rec.Term, inst, true)
	}
	return evaluateDRFence(selfHubID, selfInstance, cur, selfFenced, peerHubID, rec.Center, rec.Term, rec.CenterInstance, false)
}
