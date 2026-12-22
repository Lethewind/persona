package entry

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// buildSampleClaimsForNoLoss builds a well-formed multi-group Claims store
// using synthetic garden/library scenarios and computes Seen against ev.
func buildSampleClaimsForNoLoss(t *testing.T, ev []Evidence) *Claims {
	t.Helper()
	c := NewClaims()
	k1 := ClaimKey{
		Sc: []ClaimScope{{K: ScopeProject, N: "Greenhouse"}},
		Ss: ClaimStated,
		D:  true,
		R:  ReachProject,
		To: []string{"main", "worker"},
		T:  &ClaimTime{F: "2026-12-08", U: "2026-12-31", H: "months", Lt: true},
	}
	o1, err := NewClaimObs(k1, "morning watering", "freezing night", "chats/garden-club", "2026-12-01", true, []ClaimCoord{
		{
			S:   SrcChat,
			Sp:  "greenhouse",
			Ws:  "garden-ws",
			Cls: string(SessionDirectHuman),
			Au:  string(AuthDirectSelfStatement),
			Ro:  "user",
		},
	})
	if err != nil {
		t.Fatalf("NewClaimObs 1: %v", err)
	}
	if _, err := c.Observe(o1); err != nil {
		t.Fatalf("Observe 1: %v", err)
	}

	k2 := ClaimKey{
		Sc: []ClaimScope{{K: ScopeGlobal}},
		Ss: ClaimDefaulted,
		D:  false,
	}
	o2, err := NewClaimObs(k2, "shelf return", "", "chats/library-desk", "2026-12-02", false, []ClaimCoord{
		{
			S:   SrcChat,
			Sp:  "library",
			Ws:  "reading-ws",
			Cls: string(SessionDirectHuman),
			Ro:  "user",
		},
	})
	if err != nil {
		t.Fatalf("NewClaimObs 2: %v", err)
	}
	if _, err := c.Observe(o2); err != nil {
		t.Fatalf("Observe 2: %v", err)
	}
	c.SetSeen(ev)
	if ok, why := c.ReadableFor(ev); !ok {
		t.Fatalf("sample claims not readable: %s", why)
	}
	return c
}

// fillReflectValue populates every exported field of v recursively with
// deterministic non-zero synthetic values.
func fillReflectValue(v reflect.Value, depth int) {
	if !v.CanSet() || depth > 8 {
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("synth-garden")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(3)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(3)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1.5)
	case reflect.Slice:
		sl := reflect.MakeSlice(v.Type(), 1, 1)
		fillReflectValue(sl.Index(0), depth+1)
		v.Set(sl)
	case reflect.Map:
		m := reflect.MakeMapWithSize(v.Type(), 1)
		k := reflect.New(v.Type().Key()).Elem()
		val := reflect.New(v.Type().Elem()).Elem()
		fillReflectValue(k, depth+1)
		fillReflectValue(val, depth+1)
		m.SetMapIndex(k, val)
		v.Set(m)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fillReflectValue(p.Elem(), depth+1)
		v.Set(p)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				fillReflectValue(v.Field(i), depth+1)
			}
		}
	}
}

// fillEveryEntryFieldReflect builds an Entry whose every exported field is
// populated via reflection, then installs a valid well-formed Claims store
// matching Evidence and asserts zero exported fields remain zero.
func fillEveryEntryFieldReflect(t *testing.T) *Entry {
	t.Helper()
	e := &Entry{}
	fillReflectValue(reflect.ValueOf(e).Elem(), 0)
	e.ID = "e-noloss-garden"
	e.Facet = Interaction
	e.Grain = Action
	e.Status = Candidate
	e.Origin = Behavior
	e.Evidence = []Evidence{
		{
			Source:       SrcChat,
			Ref:          "chats/garden-club",
			Day:          "2026-12-01",
			N:            1,
			Seq:          1,
			Speaker:      "gardener",
			Who:          WhoSelf,
			Role:         "user",
			Quote:        "water the greenhouse tomatoes in the morning",
			SessionClass: SessionDirectHuman,
			Authority:    AuthDirectSelfStatement,
			Workspace:    "garden-ws",
			Space:        "greenhouse",
		},
		{
			Source:       SrcChat,
			Ref:          "chats/library-desk",
			Day:          "2026-12-02",
			N:            2,
			Seq:          1,
			Speaker:      "librarian",
			Who:          WhoSelf,
			Role:         "user",
			Quote:        "return botanical manuals to shelf B",
			SessionClass: SessionDirectHuman,
			Workspace:    "reading-ws",
			Space:        "library",
		},
	}
	e.Claims = buildSampleClaimsForNoLoss(t, e.Evidence)

	rv := reflect.ValueOf(e).Elem()
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		if !sf.IsExported() {
			continue
		}
		if rv.Field(i).IsZero() {
			t.Fatalf("Entry.%s is still zero after reflective fill", sf.Name)
		}
	}
	return e
}

func TestEntryClaimsNoLossCloneAndJSON(t *testing.T) {
	orig := fillEveryEntryFieldReflect(t)
	wantClaims, err := json.Marshal(orig.Claims)
	if err != nil {
		t.Fatal(err)
	}

	// 1. JSON marshal/unmarshal round-trip preserves Claims byte-for-byte.
	raw, err := json.Marshal(orig)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Entry
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	gotDecoded, err := json.Marshal(decoded.Claims)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotDecoded) != string(wantClaims) {
		t.Fatalf("JSON round-trip altered Claims:\ngot=%s\nwant=%s", gotDecoded, wantClaims)
	}

	// 2. Entry.Clone must deep-copy Claims with byte-for-byte parity and zero aliasing.
	cp := orig.Clone()
	if cp.Claims == nil {
		t.Fatal("Clone dropped Entry.Claims")
	}
	if cp.Claims == orig.Claims {
		t.Fatal("Clone aliased Entry.Claims pointer instead of deep-copying")
	}
	gotCloned, err := json.Marshal(cp.Claims)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotCloned) != string(wantClaims) {
		t.Fatalf("Clone altered Claims:\ngot=%s\nwant=%s", gotCloned, wantClaims)
	}

	// Mutate every nested layer of cp.Claims and confirm orig.Claims is byte-identical.
	cp.Claims.Seen = "mutated"
	cp.Claims.G[0].K.Sc[0].N = "mutated"
	if len(cp.Claims.G[0].SN) > 0 {
		cp.Claims.G[0].SN[0] = "mutated"
	}
	cp.Claims.G[0].P[0].Sp = "mutated"
	cp.Claims.G[0].U[0].X[0].D = "2099-01-01:0"
	afterMut, err := json.Marshal(orig.Claims)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterMut) != string(wantClaims) {
		t.Fatalf("mutating Clone().Claims corrupted orig.Claims:\ngot=%s\nwant=%s", afterMut, wantClaims)
	}
}

func TestEntryLegacyJSONWithoutClaimsOmitsField(t *testing.T) {
	legacy := `{"id":"e-legacy-kitchen","facet":"world","grain":"action","text":"pantry flour bin sits on the lower shelf","domain":"life","scopes":[{"kind":"global"}],"impact":{"moment":"kb_lookup","action":"locate pantry flour"},"evidence":[{"source":"S8","ref":"chats/kitchen-notes","day":"2026-12-01","n":1,"speaker":"cook","who":"self","role":"user","quote":"flour bin is on the lower shelf"}],"first":"2026-12-01","last":"2026-12-01","count":1,"status":"candidate","origin":"behavior","updated":"2026-12-01T08:00:00Z"}`
	var e Entry
	if err := json.Unmarshal([]byte(legacy), &e); err != nil {
		t.Fatal(err)
	}
	if e.Claims != nil {
		t.Fatalf("legacy entry without claims must decode Claims=nil, got %+v", e.Claims)
	}
	out, err := json.Marshal(&e)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), `"claims"`) {
		t.Fatalf("legacy entry without claims must omit claims field, got: %s", out)
	}
}
