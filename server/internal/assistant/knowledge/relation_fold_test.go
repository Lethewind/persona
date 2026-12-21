package knowledge

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/kb"
)

func relationFoldMeta(t *testing.T, ids []string) []byte {
	t.Helper()
	people, err := json.Marshal(ids)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(fmt.Sprintf(`{"slug":"big","people":%s,"name":"Big"}`, people))
}

func relationFoldIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("person-%02d", i)
	}
	return ids
}

func decodedPeople(t *testing.T, raw []byte) []string {
	t.Helper()
	var obj struct {
		People []string `json:"people"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	return obj.People
}

func TestFoldPeopleRelationThenSelfThenLinks(t *testing.T) {
	ids := relationFoldIDs(21)
	meta := relationFoldMeta(t, ids)
	links := []kb.Entry{{Kind: kb.KindPerson, ID: ids[17]}}
	key := []string{ids[20], ids[19]}
	self := []string{ids[18]}
	got, note := FoldPeople(meta, links, "/data/projects/big/meta.json", key, self)
	people := decodedPeople(t, got)
	wantFirst := []string{ids[20], ids[19], ids[18], ids[17], ids[0]}
	for i, want := range wantFirst {
		if people[i] != want {
			t.Fatalf("person %d = %s, want %s (order %v)", i, people[i], want, people[:8])
		}
	}
	if !strings.Contains(note, "2 relation-priority people") || !strings.Contains(note, "kb_graph entity=projects/big") {
		t.Fatalf("relation note = %q", note)
	}

	// Without a visible key edge, self and relation ordering must not alter the old result.
	oldMeta, oldNote := FoldPeople(meta, links, "/data/projects/big/meta.json")
	noKey, noKeyNote := FoldPeople(meta, links, "/data/projects/big/meta.json", nil, self)
	if string(noKey) != string(oldMeta) || noKeyNote != oldNote {
		t.Fatal("self priority changed output without a visible key edge")
	}
}

func TestFoldPeopleCapsRelationSeatsAtTwelve(t *testing.T) {
	ids := relationFoldIDs(25)
	key := []string{ids[24], ids[23], ids[22], ids[21], ids[20], ids[19], ids[18], ids[17], ids[16], ids[15], ids[14], ids[13], ids[12], ids[11], ids[10]}
	got, note := FoldPeople(relationFoldMeta(t, ids), nil, "/data/meta.json", key, nil)
	people := decodedPeople(t, got)
	for i := 0; i < 12; i++ {
		if people[i] != key[i] {
			t.Fatalf("position %d = %s, want %s", i, people[i], key[i])
		}
	}
	if people[12] != ids[0] {
		t.Fatalf("relation cap did not end at 12: position 12 = %s, want %s", people[12], ids[0])
	}
	if !strings.Contains(note, "12 relation-priority people") {
		t.Fatalf("note = %q", note)
	}
}

func TestCompactFoldPeopleCapsRelationSeatsAtFive(t *testing.T) {
	ids := relationFoldIDs(10)
	raw := relationFoldMeta(t, ids)
	links := []kb.Entry{{Kind: kb.KindPerson, ID: ids[1]}}
	key := []string{ids[9], ids[8], ids[7], ids[6], ids[5], ids[4]}
	self := []string{ids[3]}
	out, note := compactMetaJSON(raw, kb.KindProject, false, links, key, self)
	people := decodedPeople(t, out)
	wantFirst := []string{ids[9], ids[8], ids[7], ids[6], ids[5], ids[3], ids[1]}
	for i, want := range wantFirst {
		if people[i] != want {
			t.Fatalf("compact position %d = %s, want %s (%v)", i, people[i], want, people)
		}
	}
	if !strings.Contains(note, "5 relation-priority first") || !strings.Contains(note, "kb_graph entity=projects/big") {
		t.Fatalf("compact note = %q", note)
	}
	oldOut, oldNote := compactMetaJSON(raw, kb.KindProject, false, links)
	noKeyOut, noKeyNote := compactMetaJSON(raw, kb.KindProject, false, links, nil, self)
	if string(noKeyOut) != string(oldOut) || noKeyNote != oldNote {
		t.Fatal("compact output changed without a visible key edge")
	}
}
