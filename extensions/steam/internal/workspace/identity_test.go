package workspace

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	accountA = "76561197960265729"
	accountB = "76561197960265730"
)

func account(tb *testing.T, id string) Scope {
	tb.Helper()
	scope, err := AccountScope(id)
	if err != nil {
		tb.Fatal(err)
	}
	return scope
}

func object(tb *testing.T, scope Scope, kind ObjectKind, id ObjectID) ObjectRef {
	tb.Helper()
	ref, err := NewObjectRef(scope, kind, id)
	if err != nil {
		tb.Fatal(err)
	}
	return ref
}

func TestScopeIsolation(tb *testing.T) {
	owner, other, public := account(tb, accountA), account(tb, accountB), PublicScope()
	if !SameScope(owner, account(tb, accountA)) || SameScope(owner, other) || SameScope(public, owner) || SameScope(Scope{}, Scope{}) {
		tb.Fatal("scope equality must require a valid, exact identity")
	}
	for _, caller := range []Scope{owner, other, public, {}} {
		if owner.Allows(caller) != (caller == owner) || public.Allows(caller) != (caller != Scope{}) || (Scope{}).Allows(caller) {
			tb.Fatalf("incorrect access for caller %v", caller)
		}
	}
	account(tb, "76561202255233023")
	for _, invalid := range []string{"", "public", "vanity", "123", "00000000000000000", "76561197960265728", "76561202255233024", "7656119796026572a", " " + accountA, accountA + "\n"} {
		scope, err := AccountScope(invalid)
		if !errors.Is(err, ErrScope) || scope != (Scope{}) || invalid != "" && strings.Contains(err.Error(), invalid) {
			tb.Fatalf("invalid account %q: scope %v, error %v", invalid, scope, err)
		}
	}
}

func TestObjectIdentity(tb *testing.T) {
	for _, invalid := range []string{"", ".", "..", "a..b", "a/b", `a\b`, "a:b", "a b", "a\t", "a\n", "\x00", "é", "_abc", strings.Repeat("a", 129)} {
		if _, err := NewObjectRef(PublicScope(), "guide", ObjectID(invalid)); err == nil {
			tb.Errorf("accepted ID %q", invalid)
		}
		if _, err := NewObjectRef(PublicScope(), ObjectKind(invalid), "id"); err == nil {
			tb.Errorf("accepted kind %q", invalid)
		}
	}
	for _, kind := range []ObjectKind{"Guide", "1abc", ObjectKind(strings.Repeat("a", 33))} {
		if _, err := NewObjectRef(PublicScope(), kind, "id"); err == nil {
			tb.Errorf("accepted kind %q", kind)
		}
	}
	if _, err := NewObjectRef(Scope{}, "guide", "id"); err == nil {
		tb.Fatal("accepted zero scope")
	}
	owner := account(tb, accountA)
	refs := []ObjectRef{
		object(tb, owner, "guide", "A-1"), object(tb, owner, "guide", "a-1"),
		object(tb, owner, "collection", "A-1"), object(tb, PublicScope(), "guide", "A-1"),
		object(tb, account(tb, accountB), "guide", "A-1"),
		object(tb, owner, ObjectKind(strings.Repeat("a", 32)), ObjectID(strings.Repeat("1", 128))),
	}
	seen := make(map[string]bool)
	for _, ref := range refs {
		encoded := ref.String()
		parsed, err := ParseObjectRef(ref.Scope(), encoded)
		if err != nil || parsed != ref || parsed.String() != encoded || seen[encoded] {
			tb.Fatalf("reference round trip %q: %v, %v", encoded, parsed, err)
		}
		seen[encoded] = true
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(encoded, "obj1_"))
		if err != nil || strings.Contains(string(raw), accountA) || strings.Contains(string(raw), accountB) {
			tb.Fatalf("reference must not embed account IDs: %q, %v", raw, err)
		}
	}
	if refs[0].Scope() != owner || refs[0].Kind() != "guide" || refs[0].ID() != "A-1" {
		tb.Fatal("lost object identity")
	}
}

func TestParseRejectsNonCanonicalAndPrivateInput(tb *testing.T) {
	valid := object(tb, PublicScope(), "guide", "game_1").String()
	if valid != "obj1_cHVibGljOmd1aWRlOmdhbWVfMQ" {
		tb.Fatalf("stable reference changed: %q", valid)
	}
	bad := []string{"", "obj1_!", valid + "=", valid + "\n", valid[:len(valid)-1] + "R", strings.Replace(valid, "obj1_", "obj2_", 1), strings.Repeat("a", 4096)}
	for _, raw := range []string{"public:guide", "public:guide:../game", "public:guide:id:private note", "public:BAD:id", accountA + ":guide:id", ":guide:id"} {
		bad = append(bad, "obj1_"+base64.RawURLEncoding.EncodeToString([]byte(raw)))
	}
	for _, encoded := range bad {
		if ref, err := ParseObjectRef(PublicScope(), encoded); err == nil || ref != (ObjectRef{}) {
			tb.Fatalf("parsed invalid object reference %q: %v, %v", encoded, ref, err)
		}
	}
	private := object(tb, account(tb, accountA), "guide", "game_1").String()
	for _, caller := range []Scope{account(tb, accountB), PublicScope(), {}} {
		if ref, err := ParseObjectRef(caller, private); !errors.Is(err, ErrScope) || ref != (ObjectRef{}) {
			tb.Fatalf("private reference granted access: %v, %v", ref, err)
		}
	}
}

func TestContextRefBindsFocusTargetCallerAndLifetime(tb *testing.T) {
	now := time.Unix(1700000000, 0)
	owner, other := account(tb, accountA), account(tb, accountB)
	target := object(tb, owner, "guide", "game_1")
	first, err := NewContextRef(target, "chapter_1", now, time.Minute)
	if err != nil {
		tb.Fatal(err)
	}
	second, err := NewContextRef(target, "chapter_2", now, time.Minute)
	if err != nil {
		tb.Fatal(err)
	}
	if first == second {
		tb.Fatal("different focuses collapsed into one reference")
	}
	for ref, want := range map[ContextRef]ObjectID{first: "chapter_1", second: "chapter_2"} {
		if got, err := ref.Resolve(owner, target, now); err != nil || got != want {
			tb.Fatalf("focus: %q, %v, want %q", got, err, want)
		}
	}
	for _, test := range []struct {
		caller Scope
		target ObjectRef
		at     time.Time
	}{
		{other, target, now}, {owner, object(tb, owner, "guide", "game_2"), now},
		{owner, object(tb, PublicScope(), "guide", "game_1"), now},
		{owner, target, now.Add(-time.Second)}, {owner, target, now.Add(time.Minute)},
	} {
		if got, err := first.Resolve(test.caller, test.target, test.at); err == nil || got != "" {
			tb.Fatalf("unexpected disclosure: %q, %v", got, err)
		}
	}
	for _, ttl := range []time.Duration{-time.Second, 0, 24*time.Hour + time.Second} {
		if _, err := NewContextRef(target, "chapter", now, ttl); err == nil {
			tb.Errorf("accepted lifetime %v", ttl)
		}
	}
	if _, err := NewContextRef(target, "private note", now, time.Minute); err == nil {
		tb.Fatal("accepted free text as focus")
	}
	if _, err := NewContextRef(ObjectRef{}, "chapter", now, time.Minute); err == nil {
		tb.Fatal("accepted empty target")
	}
}
