package repositorystore

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestWorkspaceMergeProofRequiresCurrentDeliveryBinding(t *testing.T) {
	st := backendDB(t)
	ctx := t.Context()
	const todo, op = "backend", "op_delivery"
	set, err := st.TodoRepositories(ctx, todo)
	requireWorkspaceOK(t, err)
	identity := set.Repositories[0].SourceSnapshot.Identity
	links := repositorywire.LinksInput{ExpectedRevision: &set.Revision}
	for number, role := range map[string]string{"1": "delivery", "2": "reference", "3": "delivery"} {
		links.Links = append(links.Links, repositorywire.LinkInput{URL: identity.CanonicalURL + "/pull/" + number, Role: role})
	}
	_, err = st.SetTodoRepositoryLinks(ctx, todo, "web", links)
	requireWorkspaceOK(t, err)
	backendPlan(t, st, op, nil)
	r, err := st.BeginTaskWorkspace(ctx, todo, op, "assistant")
	requireWorkspaceOK(t, err)
	// The delivery evidence survives even if preparation was interrupted.
	r.State = "failed"
	r, err = st.SaveTaskWorkspaceResult(ctx, todo, op, r.Revision, *r)
	requireWorkspaceOK(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	proof := taskworkspace.MergeProof{Repository: identity, PRURL: identity.CanonicalURL + "/pull/1",
		HeadOID: repositorywire.CommitOID(strings.Repeat("1", 40)), ResultOID: repositorywire.CommitOID(strings.Repeat("2", 40)), MergedAt: now.Add(-time.Minute)}
	reference, short, wrong := proof, proof, proof
	reference.PRURL = identity.CanonicalURL + "/pull/2"
	short.HeadOID = short.HeadOID[:7]
	wrong.Repository.Path = "example/other"
	for _, p := range []taskworkspace.MergeProof{reference, short, wrong} {
		if changed, err := st.SaveWorkspaceDeliveryMerge(ctx, "assistant", todo, p); changed || err != nil {
			t.Fatalf("accepted inadequate proof %+v: %v %v", p, changed, err)
		}
	}
	if changed, err := st.SaveWorkspaceDeliveryMerge(ctx, "assistant", todo, proof); !changed || err != nil {
		t.Fatalf("record delivery: %v %v", changed, err)
	}
	setting := taskworkspace.RetentionSetting{Since: now.Add(-time.Hour), Override: "immediate"}
	requireWorkspaceOK(t, st.PutSetting(ctx, taskworkspace.RetentionSettingKey, setting))
	window := taskworkspace.ReclaimWindow{Setting: setting, Cutoff: now}
	if rows, err := st.ReclaimCandidates(ctx, "assistant", window); len(rows) != 0 || err != nil {
		t.Fatalf("a delivery merge made an open task eligible: %+v %v", rows, err)
	}
	_, err = st.UpdateTodo(ctx, todo, nil, nil, new(true), now)
	requireWorkspaceOK(t, err)
	wantProbe := []string{identity.CanonicalURL + "/pull/3"}
	if urls, err := st.TakeWorkspaceMergeProbes(ctx, singleReclaimCandidate(t, st, window)); err != nil || !slices.Equal(urls, wantProbe) {
		t.Fatalf("targeted lookups: %v %v", urls, err)
	}
	if urls, err := st.TakeWorkspaceMergeProbes(ctx, singleReclaimCandidate(t, st, window)); err != nil || len(urls) != 0 {
		t.Fatalf("repeated targeted lookups: %v %v", urls, err)
	}
	claim := func(want ...taskworkspace.MergeProof) {
		t.Helper()
		claimed, got, err := st.ClaimWorkspaceReclaim(ctx, singleReclaimCandidate(t, st, window), window)
		if err != nil || !slices.EqualFunc(want, got, func(a, b taskworkspace.MergeProof) bool {
			return a.HeadOID == b.HeadOID && a.ResultOID == b.ResultOID && a.Repository == b.Repository &&
				a.PRURL == b.PRURL && a.MergedAt.Equal(b.MergedAt)
		}) {
			t.Fatalf("claim evidence: %+v %v, want %+v", got, err, want)
		}
		reply := *claimed
		reply.NodeOperationID, reply.ReclaimAttempt = op, claimed.ReclaimClaim.Attempt
		reply.Error = taskworkspace.Failure("worktree_dirty", "reclaim", op, "web", "")
		requireWorkspaceOK(t, st.SaveWorkspaceReclaim(ctx, singleReclaimCandidate(t, st, window), reply))
	}
	claim(proof)
	_, err = st.SetTodoRepositoryLinkRole(ctx, todo, proof.PRURL, "reference")
	requireWorkspaceOK(t, err)
	claim()
	_, err = st.SetTodoRepositoryLinkRole(ctx, todo, proof.PRURL, "delivery")
	requireWorkspaceOK(t, err)
	conflict := proof
	conflict.HeadOID = repositorywire.CommitOID(strings.Repeat("3", 40))
	if changed, err := st.SaveWorkspaceDeliveryMerge(ctx, "assistant", todo, conflict); err != nil || !changed {
		t.Fatalf("record conflict: %v %v", changed, err)
	}
	claim()
	if saved, _ := singleReclaimCandidate(t, st, window).Snapshot(); len(saved.DeliveryMerges) != 2 || saved.DeliveryMerges[0].HeadOID != proof.HeadOID || saved.ReclaimError == nil || saved.ReclaimError.Code != "worktree_dirty" {
		t.Fatalf("merge history or refusal lost: %+v", saved)
	}
}

func TestReclaimDeadLetterStopsAutomaticCandidates(t *testing.T) {
	st := backendDB(t)
	ctx := t.Context()
	const todo, op = "backend", "op_blocked"
	backendPlan(t, st, op, nil)
	r, err := st.BeginTaskWorkspace(ctx, todo, op, "assistant")
	requireWorkspaceOK(t, err)
	r.State = "failed"
	_, err = st.SaveTaskWorkspaceResult(ctx, todo, op, r.Revision, *r)
	requireWorkspaceOK(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	_, err = st.UpdateTodo(ctx, todo, nil, nil, new(true), now)
	requireWorkspaceOK(t, err)
	window := taskworkspace.ReclaimWindow{Setting: taskworkspace.RetentionSetting{Since: now.Add(-time.Hour)}, Cutoff: now}
	requireWorkspaceOK(t, st.PutSetting(ctx, taskworkspace.RetentionSettingKey, window.Setting))
	for range 10 {
		skip := taskworkspace.Record{Error: taskworkspace.Failure("node_unavailable", "inspect", op, "web", "checkout")}
		requireWorkspaceOK(t, st.SaveWorkspaceReclaim(ctx, singleReclaimCandidate(t, st, window), skip))
	}
	if saved, _ := singleReclaimCandidate(t, st, window).Snapshot(); saved.ReclaimFailures != nil {
		t.Fatal("unclaimed offline skips consumed the retry budget")
	}
	for i := 0; i < 8; i++ {
		claimed, _, err := st.ClaimWorkspaceReclaim(ctx, singleReclaimCandidate(t, st, window), window)
		requireWorkspaceOK(t, err)
		reply := *claimed
		reply.NodeOperationID, reply.ReclaimAttempt = op, claimed.ReclaimClaim.Attempt
		reply.Error = taskworkspace.Failure("inspection_failed", "reclaim", op, "web", "checkout")
		reply.Error.Reason = "output_limit"
		requireWorkspaceOK(t, st.SaveWorkspaceReclaim(ctx, singleReclaimCandidate(t, st, window), reply))
	}
	if rows, err := st.ReclaimCandidates(ctx, "assistant", window); err != nil || len(rows) != 0 {
		t.Fatalf("scheduled dead letter: %v %v", rows, err)
	}
	saved, err := st.TaskWorkspace(ctx, todo, op)
	if err != nil || saved == nil || !saved.ReclaimPaused(now) || saved.ReclaimError == nil || saved.ReclaimError.Reason != "output_limit" || saved.ReclaimError.Path != "checkout" {
		t.Fatalf("lost dead letter: %+v %v", saved, err)
	}
}

func singleReclaimCandidate(t *testing.T, st *Store, window taskworkspace.ReclaimWindow) taskworkspace.ReclaimCandidate {
	t.Helper()
	rows, err := st.ReclaimCandidates(t.Context(), "assistant", window)
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected one closed candidate: %v %v", rows, err)
	}
	return rows[0]
}
