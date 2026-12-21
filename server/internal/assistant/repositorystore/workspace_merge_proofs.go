package repositorystore

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// deliveryRepositories returns unambiguous delivery links from the current
// bindings. Historical stage URLs and reference links confer no delete rights.
func deliveryRepositories(set repositorywire.TaskSet) map[string]repositorywire.Identity {
	links := make(map[string]repositorywire.Identity)
	for _, repo := range set.Repositories {
		for _, link := range repo.Links {
			if link.Kind != "pull_request" {
				continue
			}
			id := repo.SourceSnapshot.Identity
			role, _ := repositorywire.NormalizeLinkRole(link.Role)
			if previous, exists := links[link.CanonicalURL]; role != repositorywire.LinkRoleDelivery || exists && previous != id {
				id = repositorywire.Identity{}
			}
			links[link.CanonicalURL] = id
		}
	}
	return links
}

func workspaceUsesRepository(r *taskworkspace.Record, identity repositorywire.Identity) bool {
	return identity.Provider != "" && slices.ContainsFunc(r.Plan.Source.Repositories.Repositories, func(repo repositorywire.PreparationRepository) bool {
		return repo.SourceSnapshot.Identity == identity
	})
}

func workspaceDeliveryProofs(ctx context.Context, tx pgx.Tx, r *taskworkspace.Record) ([]taskworkspace.MergeProof, error) {
	if len(r.DeliveryMerges) == 0 {
		return nil, nil
	}
	set, err := ReadTodoRepositoriesTx(ctx, tx, r.Plan.Source.TodoID, nil)
	if err != nil {
		return nil, err
	}
	delivery := deliveryRepositories(set)
	counts := make(map[string]int, len(r.DeliveryMerges))
	for _, proof := range r.DeliveryMerges {
		counts[proof.PRURL]++
	}
	var proofs []taskworkspace.MergeProof
	for _, proof := range r.DeliveryMerges {
		if proof.Valid() && counts[proof.PRURL] == 1 && delivery[proof.PRURL] == proof.Repository && workspaceUsesRepository(r, proof.Repository) {
			proofs = append(proofs, proof)
		}
	}
	return proofs, nil
}

// SaveWorkspaceDeliveryMerge records a trusted terminal observation on each
// applicable operation. A conflicting terminal sample disables that PR's
// evidence. Both observations remain immutable for diagnosis.
func (d *Store) SaveWorkspaceDeliveryMerge(ctx context.Context, manager, todo string, proof taskworkspace.MergeProof) (bool, error) {
	if !proof.Valid() {
		return false, nil
	}
	var changed bool
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		set, err := ReadTodoRepositoriesTx(ctx, tx, todo, nil)
		if err != nil || deliveryRepositories(set)[proof.PRURL] != proof.Repository {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT revision, record FROM task_workspace_operations WHERE todo_id=$1
			AND record->'plan'->'source'->>'manager'=$2 AND record->>'state'<>'removed'`, todo, manager)
		if err != nil {
			return err
		}
		workspaces, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskworkspace.Record, error) {
			var r taskworkspace.Record
			var raw []byte
			var revision int64
			if err := row.Scan(&revision, &raw); err != nil {
				return r, err
			}
			err := json.Unmarshal(raw, &r)
			r.Revision = revision
			return r, err
		})
		if err != nil {
			return err
		}
		for _, r := range workspaces {
			if !workspaceUsesRepository(&r, proof.Repository) {
				continue
			}
			var samples []taskworkspace.MergeProof
			for _, p := range r.DeliveryMerges {
				if p.PRURL == proof.PRURL {
					samples = append(samples, p)
				}
			}
			if len(samples) > 1 || len(samples) == 1 && samples[0].Repository == proof.Repository &&
				samples[0].HeadOID == proof.HeadOID && samples[0].ResultOID == proof.ResultOID && samples[0].MergedAt.Equal(proof.MergedAt) {
				continue
			}
			r.DeliveryMerges = append(r.DeliveryMerges, proof)
			// New merge evidence can resolve an earlier refusal.
			if r.ReclaimError != nil && (r.ReclaimError.Code == "worktree_unmerged" || r.ReclaimError.Code == "upstream_unverified") {
				r.ReclaimFailures = nil
			}
			if err := writeTaskWorkspace(ctx, tx, &r); err != nil {
				return err
			}
			changed = true
		}
		return nil
	})
	return changed && err == nil, err
}

// TakeWorkspaceMergeProbes reserves one targeted lookup per task and delivery
// link. Normal PR observations can still fill evidence after a failed probe.
func (d *Store) TakeWorkspaceMergeProbes(ctx context.Context, candidate taskworkspace.ReclaimCandidate) ([]string, error) {
	var urls []string
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		r, err := lockReclaimCandidate(ctx, tx, candidate)
		if err != nil {
			return err
		}
		set, err := ReadTodoRepositoriesTx(ctx, tx, r.Plan.Source.TodoID, nil)
		if err != nil {
			return err
		}
		for url, identity := range deliveryRepositories(set) {
			if !workspaceUsesRepository(r, identity) || slices.ContainsFunc(r.DeliveryMerges, func(p taskworkspace.MergeProof) bool { return p.PRURL == url }) {
				continue
			}
			var attempted bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM task_workspace_operations WHERE todo_id=$1
				AND (record->'merge_probes') ? $2)`, r.Plan.Source.TodoID, url).Scan(&attempted); err != nil {
				return err
			}
			if !attempted {
				urls = append(urls, url)
			}
		}
		if len(urls) == 0 {
			return nil
		}
		slices.Sort(urls)
		r.MergeProbes = append(r.MergeProbes, urls...)
		return writeTaskWorkspace(ctx, tx, r)
	})
	return urls, err
}
