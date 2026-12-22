package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestRunMemprofClaimsReadOnlyAndArchiveSpan(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("e-mp-%03d", i)
		ev := []entry.Evidence{{
			Source:       entry.SrcChat,
			Ref:          fmt.Sprintf("chats/garden-%02d", i%5),
			Day:          fmt.Sprintf("2026-11-%02d", (i%20)+1),
			N:            1,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
			Space:        "greenhouse",
			Workspace:    "garden-ws",
		}}
		e := &entry.Entry{
			ID:       id,
			Facet:    entry.Interaction,
			Grain:    entry.Action,
			Text:     fmt.Sprintf("garden check %03d", i),
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}},
			Status:   entry.Stable,
			Origin:   entry.Behavior,
			Count:    1,
			Updated:  "2026-11-20T08:00:00Z",
			Evidence: ev,
		}
		if i%2 == 0 {
			cl := entry.NewClaims()
			obs, oerr := entry.NewClaimObs(
				entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}}, Ss: entry.ClaimStated, D: true},
				"", "", ev[0].Ref, ev[0].Day, false,
				[]entry.ClaimCoord{{S: ev[0].Source, Sp: ev[0].Space, Ws: ev[0].Workspace, Cls: string(ev[0].SessionClass), Au: string(ev[0].Authority), Ro: ev[0].Role}},
			)
			if oerr != nil {
				st.Unlock()
				t.Fatal(oerr)
			}
			_, _ = cl.Observe(obs)
			cl.SetSeen(ev)
			e.Claims = cl
		}
		st.S.Entries[id] = e
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	// Create a synthetic archived event segment + meta.json to verify read-only archive span reporting.
	archDir := filepath.Join(dir, "events-archive")
	if err := os.MkdirAll(archDir, 0o700); err != nil {
		t.Fatal(err)
	}
	segPath := filepath.Join(archDir, "events-2026-10-001.jsonl.gz")
	f, err := os.Create(segPath)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	_, _ = gz.Write([]byte("{}\n"))
	_ = gz.Close()
	_ = f.Close()
	metaBytes, _ := json.Marshal(store.EventArchiveMeta{
		File:     filepath.Base(segPath),
		Lines:    1,
		RawBytes: 3,
		FirstAt:  "2026-10-01T00:00:00Z",
		LastAt:   "2026-10-31T23:59:59Z",
	})
	if err := os.WriteFile(filepath.Join(archDir, "events-2026-10-001.meta.json"), metaBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	beforeState, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	rep, err := runMemprofClaims(dir, false)
	if err != nil {
		t.Fatalf("runMemprofClaims: %v", err)
	}
	if rep.EntriesScanned != 40 || rep.ExistingClaims != 20 || rep.FrozenForEst != 20 || rep.FreezeRefused != 0 {
		t.Fatalf("unexpected counts: %+v", rep)
	}
	if rep.TotalGroups != 40 || rep.TotalSightings != 40 || !rep.Within15MiB {
		t.Fatalf("unexpected claims stats: %+v", rep)
	}
	if rep.EventArchive.ArchiveSegments != 1 || rep.EventArchive.OldestAt != "2026-10-01T00:00:00Z" || rep.EventArchive.NewestAt != "2026-10-31T23:59:59Z" {
		t.Fatalf("unexpected event archive span: %+v", rep.EventArchive)
	}

	// Strictly read-only: state.json must remain byte-for-byte unchanged.
	afterState, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(beforeState) != string(afterState) {
		t.Fatal("runMemprofClaims modified state.json on disk")
	}
}
