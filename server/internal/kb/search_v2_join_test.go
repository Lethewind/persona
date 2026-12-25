package kb

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestHybridRecheckLinkedInputs(t *testing.T) {
	for _, spill := range []bool{false, true} {
		t.Run(fmt.Sprint(spill), func(t *testing.T) {
			e, dir := tierTestEngine(t)
			pad := ""
			if spill {
				pad = strings.Repeat(" ", 65537)
			}
			tierWrite(t, dir, "projects/reef/meta.json", pad+`{"slug":"reef","name":"Violet","aliases":["Anther"],"chats":["bay","dock"],"status":"active","tags":["seabird"],"note":"garnet spindle"}`)
			tierWrite(t, dir, "topics/palm/meta.json", pad+`{"slug":"palm","name":"Palm","points":3,"chats":["bay","dock"],"note":"garnet spindle"}`)
			tierWrite(t, dir, "chats/bay/meta.json", `{"id":"bay","kind":"group","name":"Bay","relevance":40}`)
			tierWrite(t, dir, "chats/dock/meta.json", `{"id":"dock","kind":"group","state":"reserved","relevance":90}`)
			tierWrite(t, dir, "chats/bay/messages/2025-01-04.md", "Violet bulletin")
			for _, rel := range []string{"projects/reef/summary.md", "topics/palm/summary.md"} {
				tierWrite(t, dir, rel, "amber current")
			}
			if err := ageFiles(dir, time.Hour); err != nil {
				t.Fatal(err)
			}
			if _, err := e.UpdateSearchIndex(t.Context()); err != nil {
				t.Fatal(err)
			}
			denied := false
			skip := func(p string) bool { return denied && p == "chats/dock/meta.json" }
			for _, kind := range []string{KindProject, KindTopic} {
				full := e.SearchTieredResults("amber current", kind, true, 1, nil)
				if len(full) != 1 || kind == KindProject && len(full[0].Entry.Sources) != 2 || kind == KindTopic && full[0].Entry.Relevance == 0 {
					t.Fatal(full)
				}
				for _, denied = range []bool{false, true, false} {
					for _, query := range []string{"garnet", "garnet spindle"} {
						text, n, ids, cut, a := e.SearchCoverage(query, kind, true, 10, skip)
						if n != map[bool]int{true: 0, false: 1}[denied] || len(ids) != 0 || a || cut || strings.Contains(text, "garnet spindle") == denied {
							t.Fatal(kind, query, denied, n, text)
						}
					}
					got := e.SearchTieredResults("amber current", kind, true, 1, skip)
					if !denied {
						if !reflect.DeepEqual(got, full) {
							t.Fatalf("visible %s: %+v != %+v", kind, got, full)
						}
						continue
					}
					if len(got) != 1 || got[0].Entry.Name != full[0].Entry.Name || got[0].Count != 1 {
						t.Fatal(got)
					}
					entry := got[0].Entry
					if kind == KindProject && (len(entry.Sources) != 1 || entry.Sources[0].ID != "chats/bay" || entry.Freshness != nil) || kind == KindTopic && (entry.Relevance != 0 || entry.Importance != "") {
						t.Fatal(entry)
					}
				}
			}
			if !spill {
				for _, denied = range []bool{false, true, false} {
					text, _, _, _, _ := e.SearchOutwardCoverage("Anther", "", true, 10, skip)
					if strings.Contains(text, "Violet bulletin") == denied {
						t.Fatal(denied, text)
					}
				}
			}
		})
	}
}

func TestHybridPurgeFencesRefill(t *testing.T) {
	e, _ := tierTestEngine(t)
	ix := &e.Store.search
	st := fileStat{path: "summary.md", size: 4}
	for range 2 {
		epoch := ix.purgeEpoch.Load()
		ix.rememberHybrid(epoch, st, "text")
		if ix.hybrid.sources[st] != "text" {
			t.Fatal("missing handoff")
		}
		e.Store.SearchIndexPurge()
		ix.rememberHybrid(epoch, st, "text")
		ix.publishHybrid(&v2Snapshot{}, epoch)
		if ix.purgeEpoch.Load() != epoch+1 || !ix.purge.Load() || ix.hybrid.slots[0] != nil || len(ix.hybrid.sources) != 0 || ix.hybrid.bytes != 0 {
			t.Fatal("stale publication")
		}
	}
}
