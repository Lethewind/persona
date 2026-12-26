//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestCriterionReferencePRDoesNotHoldDeliveryOrLegacyPark(t *testing.T) {
	const delivery = "https://github.com/example/demo/pull/12"
	const reference = "https://github.com/example/demo/pull/99"
	now := time.Now().UTC()
	task := Todo{
		PRURL: delivery, PRs: []string{delivery},
		PRStatus:    &TodoPRStatus{URL: delivery, State: "merged", CheckedAt: now},
		Delivery:    &TodoDelivery{State: deliveryPR, At: now.Add(-time.Hour)},
		Supervision: &Supervision{Criteria: []db.TodoCriterion{{Criterion: "Reference", Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: reference, HeadOid: "checked-head"}}}}},
	}
	if got := currentDelivery(task); got.State != deliveryMerged {
		t.Errorf("criterion reference held merged delivery: %+v", got)
	}
	wait := &TaskReview{WaitingOn: parkExternalEvent, Reason: "Waiting for #12", At: now.Add(-time.Minute)}
	if !parkPRsResolved(task, wait, delivery, nil) {
		t.Error("criterion reference prevented terminal legacy park from resolving")
	}
	if got := polledPRs(task); !slices.Equal(got, []string{delivery}) {
		t.Errorf("reference changed delivery decision set: %v", got)
	}
}

func TestCriterionObservationPRsDoNotJoinDeliveryPolling(t *testing.T) {
	const delivery = "https://github.com/example/demo/pull/12"
	const reference = "https://github.com/example/demo/pull/99"
	task := Todo{PRURL: delivery, PRs: []string{delivery}, Supervision: &Supervision{Criteria: []db.TodoCriterion{{Criterion: "Reference"}}}}
	artifacts := []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: delivery}}
	for i := 99; i < 105; i++ {
		artifacts = append(artifacts, assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: fmt.Sprintf("https://github.com/example/demo/pull/%d", i)})
	}
	task.Supervision.Criteria[0].Artifacts = artifacts
	excluded := map[string]bool{normalizePRKey(reference): true}
	before := polledPRsExcept(task, excluded)
	got := observedPRsExcept(task, excluded, 1)
	if !slices.Equal(got, before) || slices.Contains(got, reference) {
		t.Fatalf("criterion-only PR joined scheduled provider reads: before=%v after=%v", before, got)
	}
}

func TestCriterionInboxCommentDoesNotClearConflictOnSameHead(t *testing.T) {
	s, _, task := newSupervisedService(t)
	task = seedCriterionEvidence(t, s, task)
	const reference = "https://github.com/example/demo/pull/12"
	at := time.Now().UTC()
	observation := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: reference,
		CurrentHeadOid: "current-head", ObservedState: "conflicts", ObservedAt: at.Format(time.RFC3339Nano)}
	if err := s.recordCriterionObservation(context.Background(), task.ID, observation); err != nil {
		t.Fatal(err)
	}
	comment := observation
	comment.ObservedState = "review"
	comment.ObservedAt = at.Add(time.Minute).Format(time.RFC3339Nano)
	if err := s.recordCriterionObservation(context.Background(), task.ID, comment); err != nil {
		t.Fatal(err)
	}
	got := formatTodo(todoNow(s, task.ID)).Supervision.Criteria[0]
	if got.Artifacts[0].ObservedState != "conflicts" {
		t.Fatalf("an ordinary comment cleared a known conflict on the same head: %+v", got.Artifacts[0])
	}
	comment.CurrentHeadOid = "new-head"
	comment.ObservedAt = at.Add(2 * time.Minute).Format(time.RFC3339Nano)
	if err := s.recordCriterionObservation(context.Background(), task.ID, comment); err != nil {
		t.Fatal(err)
	}
	got = formatTodo(todoNow(s, task.ID)).Supervision.Criteria[0]
	if got.Artifacts[0].ObservedState != "review" || got.Artifacts[0].CurrentHeadOid != "new-head" {
		t.Fatalf("a new head inherited the old conflict state: %+v", got.Artifacts[0])
	}
}

func TestCriterionInboxSettledTerminalEventIsNotFilteredAsHistory(t *testing.T) {
	s, _, task := newSupervisedService(t)
	task = seedCriterionEvidence(t, s, task)
	const reference = "https://github.com/example/demo/pull/12"
	proofAt := *todoNow(s, task.ID).Supervision.Criteria[0].EvidenceAt
	updatedAt := proofAt.Add(-time.Minute)
	doneAt := proofAt.Add(time.Minute)
	item := &InboxItem{ID: "github:settled", Source: "github", Kind: "author", UpdatedAt: updatedAt, DoneAt: &doneAt,
		Connector: &InboxConnector{URL: reference, HeadOID: "old-head", ThreadState: "merged"}}
	s.observeCriterionInboxEvents(context.Background(), []*InboxItem{item})
	got := formatTodo(todoNow(s, task.ID)).Supervision.Criteria[0]
	if got.Artifacts[0].ObservedState != "merged" || got.State != "met" || got.Artifacts[0].Stale {
		t.Fatalf("settled merge was discarded as history: %+v", got.Artifacts[0])
	}
}

func TestCriterionInboxEventUpdatesEvidenceWithoutPollingOrAgentDelivery(t *testing.T) {
	var writes atomic.Int32 // the store's writes of the observation book
	st := &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}, onPut: func(key string, _ any) {
		if key == criterionObservationsKey {
			writes.Add(1)
		}
	}}
	s, f, task := newSupervisedServiceOn(t, planUpdateStore{st})
	s.stopSuperviseTimers()
	s.stopQuietTimers()
	task = seedCriterionEvidence(t, s, task)
	const reference = "https://github.com/example/demo/pull/12"
	forge := &prsForge{byNumber: map[int]TodoPRStatus{12: {State: "open", HeadOID: "changed-head"}}}
	s.deploy.forge = forge
	beforeSends := len(sentToAgent(f))
	s.sweepPRStatuses(context.Background(), time.Now().UTC())
	if forge.calls[12] != 0 {
		t.Fatalf("criterion-only PR was polled without an Inbox event: %v", forge.calls)
	}
	proofAt := *todoNow(s, task.ID).Supervision.Criteria[0].EvidenceAt
	eventAt := proofAt.Add(time.Minute)
	item := &InboxItem{ID: "github:event1", Source: "github", Kind: "author", UpdatedAt: eventAt,
		Connector: &InboxConnector{URL: reference, HeadOID: "changed-head", ThreadState: "open"}}
	s.observeCriterionInboxEvents(context.Background(), []*InboxItem{item})
	writesAfterChange := writes.Load()
	if writesAfterChange != 1 {
		t.Fatalf("changed observation wrote %d times, want 1", writesAfterChange)
	}
	view := formatTodo(todoNow(s, task.ID))
	if got := view.Supervision.Criteria[0]; got.State != "pending" || !got.Artifacts[0].Stale || got.Artifacts[0].HeadOid != "old-head" {
		t.Fatalf("changed event head did not expire only the checked proof: %+v", got)
	}
	if got := view.Supervision.Criteria[1]; got.State != "met" || got.Artifacts[0].Stale {
		t.Fatalf("event expiry crossed into another criterion: %+v", got)
	}
	s.observeCriterionInboxEvents(context.Background(), []*InboxItem{item})
	if writes.Load() != writesAfterChange {
		t.Fatal("same facts with a newer timestamp wrote the observation book again")
	}
	// A repeated event at a newer time refreshes only the served observation timestamp, not the durable book.
	progressBefore := todoNow(s, task.ID).Supervision.UpdatedAt
	item.UpdatedAt = eventAt.Add(30 * time.Second)
	s.observeCriterionInboxEvents(context.Background(), []*InboxItem{item})
	if got := todoNow(s, task.ID).criterionObservations[0].ObservedAt; got != item.UpdatedAt.Format(time.RFC3339Nano) {
		t.Fatalf("unchanged facts did not refresh the served observation time: %q", got)
	}
	if writes.Load() != writesAfterChange {
		t.Fatal("timestamp-only refresh wrote the observation book")
	}
	if got := todoNow(s, task.ID).Supervision.UpdatedAt; !got.Equal(progressBefore) {
		t.Fatal("timestamp-only refresh moved supervision progress")
	}
	item.Connector.HeadOID = ""
	item.UpdatedAt = item.UpdatedAt.Add(time.Minute)
	s.observeCriterionInboxEvents(context.Background(), []*InboxItem{item})
	if writes.Load() != writesAfterChange {
		t.Fatal("an event without provider head details was guessed or fetched")
	}
	item.Connector.HeadOID = "changed-head"
	if len(sentToAgent(f)) != beforeSends {
		t.Fatal("an evidence event was forwarded to the Agent")
	}
	item.Connector.ThreadState = "merged"
	item.UpdatedAt = eventAt.Add(time.Minute)
	s.observeCriterionInboxEvents(context.Background(), []*InboxItem{item})
	got := formatTodo(todoNow(s, task.ID)).Supervision.Criteria[0]
	if got.State != "met" || got.Artifacts[0].Stale || got.Artifacts[0].ObservedState != "merged" {
		t.Fatalf("terminal merged event did not preserve the checked proof: %+v", got)
	}
	if forge.calls[12] != 0 {
		t.Fatalf("Inbox evidence event made a provider request: %v", forge.calls)
	}
	if polledPRs(todoNow(s, task.ID)) != nil {
		t.Fatal("reference PR entered delivery/park polling")
	}

	// A recheck newer than the queued event must not be rewritten by its late replay.
	recheckedAt := eventAt.Add(2 * time.Minute)
	_, _, err := s.updateSupervision(context.Background(), task.ID, func(v *Supervision) bool {
		for i := range v.Criteria {
			if v.Criteria[i].EvidenceAt != nil {
				v.Criteria[i].EvidenceAt = &recheckedAt
			}
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	late := &InboxItem{ID: "github:old", Source: "github", Kind: "author", UpdatedAt: eventAt,
		Connector: &InboxConnector{URL: reference, HeadOID: "older-head", ThreadState: "open"}}
	s.observeCriterionInboxEvents(context.Background(), []*InboxItem{late})
	if got := formatTodo(todoNow(s, task.ID)).Supervision.Criteria[0]; got.Artifacts[0].CurrentHeadOid == "older-head" || got.Artifacts[0].Stale {
		t.Fatalf("late Inbox history rewrote a newer recheck: %+v", got)
	}
}
