package upgrade

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestHubChainNegotiation(t *testing.T) {
	for _, tc := range []struct {
		name               string
		live, from, target int64
		reply              string
		exit2, reject      bool
	}{
		{"direct", 1, 0, 1, "", false, false},
		{"one hop", 1, 1, 2, "", false, false},
		{"at target", 4, 3, 4, "", false, false},
		{"past target", 5, 3, 5, "", false, false},
		{"one to four", 1, 3, 4, `,"checked_chain":true`, false, false},
		{"wrong type", 1, 3, 4, `,"checked_chain":"yes"`, false, true},
		{"unsolicited proof", 1, 1, 2, `,"checked_chain":true`, false, true},
		{"missing proof", 1, 3, 4, "", false, true},
		{"negative proof", 1, 3, 4, `,"checked_chain":false`, false, true},
		{"unknown capability", 1, 3, 4, `,"checked_chain":true,"future":true`, false, true},
		{"exit two", 1, 3, 4, "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy, err := ParseHubPolicy(fmt.Appendf(nil, `{"format":1,"hub_from_generation":%d}`, tc.from))
			if err != nil {
				t.Fatal(err)
			}
			s := policy.NewSnapshot(10, 1)
			s.RequireDatabaseStartup(db.HubMigrationTrack(), tc.target, db.MigrationCompatibilitySnapshot{Generation: tc.live, LatestMigration: 419})
			bin := filepath.Join(t.TempDir(), "candidate")
			script := "#!/bin/sh\ncat >> requests\necho >> requests\n"
			if tc.exit2 {
				script += "[ \"$#\" = 2 ] || exit 2\n"
			}
			script += `echo '{"format":1,"checks":[],"checked_database_writes":true` + tc.reply + `}'`
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			_, err = RunHubPreflight(t.Context(), bin, policy, s)
			if (err != nil) != tc.reject {
				t.Errorf("verdict: %v, want rejection %v", err, tc.reject)
			}
			got, err := os.ReadFile(filepath.Join(filepath.Dir(bin), "requests"))
			if err != nil {
				t.Fatal(err)
			}
			want, _ := json.Marshal(struct {
				Format   int             `json:"format"`
				Policy   hubPolicyWire   `json:"policy"`
				Snapshot hubSnapshotWire `json:"snapshot"`
				Chain    bool            `json:"require_chain,omitempty"`
			}{1, policy.rules, s.data, tc.from > tc.live})
			if !bytes.Equal(bytes.TrimSpace(got), want) {
				t.Fatalf("expected a single request %s, got %s", want, got)
			}
		})
	}
}

func TestCandidateProvesHubChain(t *testing.T) {
	const source = `{"format":1,"hub_from_generation":3}`
	for _, tc := range []struct {
		name                                                                    string
		gap, unsafe, missingMilestone, wrongWindow, omitFlag, wrongTarget, pass bool
	}{
		{name: "one to four", pass: true},
		{name: "gap", gap: true},
		{name: "unexecutable step", unsafe: true},
		{name: "missing milestone", missingMilestone: true},
		{name: "wrong window", wrongWindow: true},
		{name: "missing flag", omitFlag: true},
		{name: "wrong target", wrongTarget: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := registryFromCatalog(bridgeCatalog)
			for i := int64(2); i <= 3; i++ {
				if i == 2 && tc.gap {
					continue
				}
				u := pipelineUnit(i, fmt.Sprintf("hub-%d", i))
				u.migration.Track = db.HubMigrationTrack()
				if i == 2 && tc.unsafe {
					u.needsStoppedBackup = false
				}
				if i == 2 && tc.missingMilestone {
					u.migration.RequiredMigrations = []string{"0999_missing.sql"}
				}
				if err := r.RegisterMigration(u); err != nil {
					t.Fatal(err)
				}
			}
			compat := func(track db.MigrationTrack) db.CompatibilityPolicy {
				p := bridgeCompatibility(track)
				if track == db.HubMigrationTrack() && !tc.wrongWindow {
					p.Read = db.GenerationRange{Min: 4, Max: 4}
					p.Write = p.Read
				}
				return p
			}
			declared, err := compiledHubPolicy([]byte(source), r)
			if err != nil {
				t.Fatal(err)
			}
			payload := fmt.Sprintf(`{"format":1,"policy":%s,"snapshot":{"build":10,"protocol":%d,"database_generations":{"hub":4},"database_ledgers":{"hub":{"generation":1,"latest_migration":419}}},"require_chain":true}`, declared, proto.Protocol)
			if tc.omitFlag {
				payload = strings.Replace(payload, `,"require_chain":true`, "", 1)
			}
			if tc.wrongTarget {
				payload = strings.Replace(payload, `"hub":4`, `"hub":3`, 1)
			}
			var out bytes.Buffer
			err = ServeHubPreflightWithRegistry(t.Context(), strings.NewReader(payload), &out, 10, []byte(source), r, compat)
			success := tc.pass
			if success && err != nil {
				t.Fatal(err)
			}
			if tc.omitFlag {
				if err == nil {
					t.Fatal("accepted missing chain flag")
				}
				return
			}
			var response candidateResponse
			if err != nil || decodePreflight(out.Bytes(), &response) != nil || response.CheckedChain != success ||
				!response.CheckedDatabaseWrites || (DecideHubUpgrade(response.Checks, nil) == "") != success {
				t.Fatalf("candidate proof %s, %v", &out, err)
			}
			if !success && (response.BridgeVersion != "" || len(response.Checks) != 1 || response.Checks[0].Code != proto.HubUpgradeCodeDatabaseIncompatible) {
				t.Fatalf("lost the database failure: %s", &out)
			}
		})
	}
}

func TestCandidateDirectStartupUsesLiveGeneration(t *testing.T) {
	for _, tc := range []struct {
		live, target int
		block        bool
	}{
		{1, 1, true}, {1, 2, true}, {2, 2, false}, {3, 3, true}, {3, 2, true},
	} {
		// The request policy carries the compiled client floor, matching the
		// release manifest injection; the embedded source argument stays raw.
		payload := fmt.Sprintf(`{"format":1,"policy":{"format":1,"client":{"min_client_protocol":%d}},"snapshot":{"build":10,"database_generations":{"hub":%d},"database_ledgers":{"hub":{"generation":%d,"latest_migration":419}}}}`, proto.MinClientProtocol, tc.target, tc.live)
		compat := func(track db.MigrationTrack) db.CompatibilityPolicy {
			p := bridgeCompatibility(track)
			p.Write.Min = 2
			return p
		}
		var out bytes.Buffer
		err := ServeHubPreflightWithRegistry(t.Context(), strings.NewReader(payload), &out, 10, []byte(`{"format":1}`), registryFromCatalog(bridgeCatalog), compat)
		var resp candidateResponse
		if err != nil || decodePreflight(out.Bytes(), &resp) != nil || !resp.CheckedDatabaseWrites ||
			strings.Contains(out.String(), "chain") || (DecideHubUpgrade(resp.Checks, nil) == proto.HubUpgradeRiskHardBlock) != tc.block {
			t.Fatalf("direct startup at %d projected to %d: %s, %v", tc.live, tc.target, &out, err)
		}
	}
}

func TestPreflightRechecksManagerHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d, err := db.Open(ctx, pipelineDatabase(t), db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	hub, manager := db.HubMigrationTrack(), db.ManagerMigrationTrack()
	r := registryFromCatalog(bridgeCatalog)
	for i, id := range []string{"first", "second", "third"} {
		if err := r.RegisterMigration(pipelineUnit(int64(i+1), id)); err != nil {
			t.Fatal(err)
		}
	}
	const source = `{"format":1,"manager_from_generation":3}`
	p, err := ParseHubPolicy([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	// The running Hub adds the candidate's client floors to its declaration, as a release manifest carries them.
	p = p.WithClientFloors(proto.MinAppBuild, proto.MinClientProtocol)
	compat := func(track db.MigrationTrack) db.CompatibilityPolicy {
		if track == hub {
			return bridgeCompatibility(track)
		}
		window := db.GenerationRange{Min: 4, Max: 4}
		return db.CompatibilityPolicy{Track: track, Read: window, Write: window}
	}
	for _, tc := range []struct {
		change string
		pass   bool
	}{
		{"", true},
		{`INSERT INTO schema_migrations(version,name,part) VALUES (-2,'upgrade:first','upgrade:manager')`, true},
		{`UPDATE schema_migrations SET name='upgrade:wrong' WHERE part='upgrade:manager'`, false},
	} {
		if tc.change != "" {
			if err := d.Transaction(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, tc.change); return err }); err != nil {
				t.Fatal(err)
			}
		}
		l, err := db.ReadMigrationLedger(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		// This build has no Manager step, so as the sender it explains only a history without receipts.
		explained := len(l.Receipts(manager)) == 0
		var plan CutoverPlan
		if err := plan.Select(ctx, d, l, manager, 3); (err == nil) != explained {
			t.Fatalf("select after %q: %v", tc.change, err)
		}
		s := p.NewSnapshot(10, proto.Protocol)
		if err := s.RecordStartup(hub, 1, l); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordStartup(manager, 4, l); (err == nil) != explained {
			t.Fatalf("record after %q: %v", tc.change, err)
		}
		// The candidate checks whatever history it receives against its own catalog.
		s.RequireDatabaseStartup(manager, 4, l.CompatibilitySnapshot(manager))
		for _, r := range l.Receipts(manager) {
			s.data.DatabaseLedgers.Manager.Receipts = append(s.data.DatabaseLedgers.Manager.Receipts, candidateReceipt{r.Generation, r.UnitID})
		}
		req := candidateRequest{Format: 1, Policy: p.rules, Snapshot: s.data}
		req.RequireChain = req.needsChain()
		payload, err := json.Marshal(req)
		if err != nil || !req.RequireChain {
			t.Fatalf("chain request: %v, %v", req.RequireChain, err)
		}
		var out bytes.Buffer
		err = ServeHubPreflightWithRegistry(ctx, bytes.NewReader(payload), &out, 10, []byte(source), r, compat)
		var response candidateResponse
		if err != nil || decodePreflight(out.Bytes(), &response) != nil || response.CheckedChain != tc.pass ||
			(DecideHubUpgrade(response.Checks, nil) == "") != tc.pass {
			t.Fatalf("after %q: %s, %v", tc.change, &out, err)
		}
	}
}

func TestCandidateSingleHopChecksUnitMilestone(t *testing.T) {
	const source = `{"format":1,"hub_from_generation":2}`
	var registry Registry
	unit := pipelineUnit(2, "second", "0428_manager_moved.sql")
	unit.migration.Track = db.HubMigrationTrack()
	if err := registry.RegisterMigration(unit); err != nil {
		t.Fatal(err)
	}
	compat := func(track db.MigrationTrack) db.CompatibilityPolicy {
		window := db.GenerationRange{Min: 3, Max: 3}
		return db.CompatibilityPolicy{Track: track, Read: window, Write: window}
	}
	for _, present := range []bool{true, false} {
		// A single-hop caller has no receipt array, even above the baseline.
		facts := db.MigrationCompatibilitySnapshot{Generation: 2, LatestMigration: 500}
		if present {
			facts.Migrations = []string{"0428_manager_moved.sql"}
		}
		policy, err := ParseHubPolicy([]byte(source))
		if err != nil {
			t.Fatal(err)
		}
		// A release manifest injects the compiled client floors, so the
		// candidate declaration carries them before the exact-match check.
		policy = policy.WithClientFloors(proto.MinAppBuild, proto.MinClientProtocol)
		s := policy.NewSnapshot(10, proto.Protocol)
		s.RequireDatabaseStartup(db.HubMigrationTrack(), 3, facts)
		raw, err := json.Marshal(candidateRequest{Format: 1, Policy: policy.rules, Snapshot: s.data})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = ServeHubPreflightWithRegistry(t.Context(), bytes.NewReader(raw), &out, 10, []byte(source), registry, compat)
		var response candidateResponse
		if err != nil || decodePreflight(out.Bytes(), &response) != nil || (DecideHubUpgrade(response.Checks, nil) == "") != present {
			t.Fatalf("milestone present=%v: %s, %v", present, &out, err)
		}
	}
}
