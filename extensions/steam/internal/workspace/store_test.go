package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/local"
)

func testStores(tb *testing.T, run func(*testing.T, string)) {
	tb.Helper()
	tb.Run("memory", func(tb *testing.T) { run(tb, "") })
	tb.Run("disk", func(tb *testing.T) { run(tb, tb.TempDir()) })
}

func increment(value *int, delta int) (ChangeSummary, error) {
	*value += delta
	return ChangeSummary{ChangedIDs: []ObjectID{"item_1"}, Summary: fmt.Sprintf("total: %d", *value)}, nil
}

func TestStoreScopesAndObjectKeys(tb *testing.T) {
	testStores(tb, func(tb *testing.T, dir string) {
		store := NewStore[int](dir, "objects")
		owner, other, public := account(tb, accountA), account(tb, accountB), PublicScope()
		private := object(tb, owner, "guide", "id")
		shared := object(tb, public, "guide", "id")
		if _, _, err := store.Read(owner, private); !errors.Is(err, ErrNotFound) {
			tb.Fatalf("missing object: %v", err)
		}
		refs := []ObjectRef{private, object(tb, other, "guide", "id"), shared, object(tb, owner, "collection", "id"), object(tb, owner, "guide", "id2")}
		for index, ref := range refs {
			edit := Edit[int]{RequestID: "create", Operation: index + 1}
			if _, committed, err := Commit(store, ref.Scope(), ref, edit, increment); err != nil || !committed {
				tb.Fatalf("create %v: %v, %v", ref, committed, err)
			}
		}
		parsed, err := ParseObjectRef(owner, private.String())
		if err != nil {
			tb.Fatal(err)
		}
		for _, caller := range []Scope{other, public, {}} {
			if value, revision, err := store.Read(caller, parsed); !errors.Is(err, ErrScope) || value != 0 || revision != 0 {
				tb.Fatalf("private read: %d, %d, %v", value, revision, err)
			}
			for _, edit := range []Edit[int]{{RequestID: "create", Operation: 1}, {RequestID: "write", ExpectedRevision: 1, Operation: 2}} {
				result, committed, err := Commit(store, caller, parsed, edit, func(*int, int) (ChangeSummary, error) {
					tb.Fatal("unauthorized callback")
					return ChangeSummary{}, nil
				})
				if !errors.Is(err, ErrScope) || committed || !reflect.DeepEqual(result, ChangeSummary{}) {
					tb.Fatalf("private commit or replay: %+v, %v, %v", result, committed, err)
				}
			}
		}
		if value, _, err := store.Read(other, shared); err != nil || value != 3 {
			tb.Fatalf("public read: %d, %v", value, err)
		}
		for index, ref := range refs {
			if value, revision, err := store.Read(ref.Scope(), ref); err != nil || value != index+1 || revision != 1 {
				tb.Fatalf("object %v: %d, %d, %v", ref, value, revision, err)
			}
		}
	})
}

func TestRestartReplaysOriginalReceiptWithoutRewriting(tb *testing.T) {
	dir := tb.TempDir()
	store := NewStore[int](dir, "objects")
	owner := account(tb, accountA)
	ref := object(tb, owner, "collection", "list")
	first := Edit[string]{RequestID: "first", Operation: "private request detail"}
	apply := func(value *int, operation string) (ChangeSummary, error) { return increment(value, len(operation)) }
	original, committed, err := Commit(store, owner, ref, first, apply)
	if err != nil || !committed || original.Revision != 1 {
		tb.Fatalf("first commit: %+v, %v, %v", original, committed, err)
	}
	second := Edit[string]{RequestID: "second", ExpectedRevision: 1, Operation: "next"}
	if result, committed, err := Commit(store, owner, ref, second, apply); err != nil || !committed || result.Revision != 2 {
		tb.Fatalf("second commit: %+v, %v, %v", result, committed, err)
	}
	path := filepath.Join(dir, local.Directory, "objects.json")
	before, err := os.Stat(path)
	if err != nil {
		tb.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || bytes.Contains(raw, []byte(first.Operation)) || bytes.Contains(raw, []byte(accountA)) {
		tb.Fatalf("snapshot contains private input or is unreadable: %v", err)
	}
	store = NewStore[int](dir, "objects")
	never := func(*int, string) (ChangeSummary, error) {
		tb.Fatal("reapplied an old request")
		return ChangeSummary{}, nil
	}
	replay, committed, err := Commit(store, owner, ref, first, never)
	if err != nil || committed || !reflect.DeepEqual(replay, original) {
		tb.Fatalf("replay: %+v, %v, %v", replay, committed, err)
	}
	first.Operation = "different private detail"
	if _, _, err := Commit(store, owner, ref, first, never); !errors.Is(err, ErrIdempotencyConflict) {
		tb.Fatalf("request ID reuse: %v", err)
	}
	first.RequestID = "new"
	var conflict *ErrRevisionConflict
	if _, _, err := Commit(store, owner, ref, first, never); !errors.As(err, &conflict) || conflict.Current != 2 || conflict.Expected != 0 {
		tb.Fatalf("new stale edit: %v", err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		tb.Fatalf("replay or conflict replaced the snapshot: %v", err)
	}
}

func TestStoreIsolatesMutableValuesAndFailedEdits(tb *testing.T) {
	testStores(tb, func(tb *testing.T, dir string) {
		type state struct{ Values map[string][]float64 }
		store := NewStore[state](dir, "objects")
		owner := account(tb, accountA)
		ref := object(tb, owner, "guide", "game")
		edit := Edit[int]{RequestID: "create", Operation: 1}
		var escaped *state
		_, _, err := Commit(store, owner, ref, edit, func(value *state, amount int) (ChangeSummary, error) {
			value.Values = map[string][]float64{"key": {float64(amount)}}
			escaped = value
			return ChangeSummary{}, nil
		})
		if err != nil {
			tb.Fatal(err)
		}
		escaped.Values["key"][0] = 100
		read, _, err := store.Read(owner, ref)
		if err != nil {
			tb.Fatal(err)
		}
		read.Values["key"][0] = 200
		edit.RequestID, edit.ExpectedRevision = "retry", 1
		refused := errors.New("refused")
		for _, failure := range []string{"domain", "summary", "encode", "success"} {
			result, committed, err := Commit(store, owner, ref, edit, func(value *state, amount int) (ChangeSummary, error) {
				if got := value.Values["key"][0]; got != 1 {
					tb.Fatalf("leaked mutation before %s: %v", failure, got)
				}
				value.Values["key"][0] += float64(amount)
				switch failure {
				case "domain":
					return ChangeSummary{Summary: "discard"}, refused
				case "summary":
					return ChangeSummary{ChangedIDs: []ObjectID{".."}}, nil
				case "encode":
					value.Values["key"][0] = math.NaN()
				}
				return ChangeSummary{Revision: 999}, nil
			})
			if failure == "success" {
				if err != nil || !committed || result.Revision != 2 {
					tb.Fatalf("retry: %+v, %v, %v", result, committed, err)
				}
			} else if err == nil || committed || !reflect.DeepEqual(result, ChangeSummary{}) || failure == "domain" && !errors.Is(err, refused) {
				tb.Fatalf("%s: %+v, %v, %v", failure, result, committed, err)
			}
		}
	})
}

func TestConcurrentCASAndRetries(tb *testing.T) {
	testStores(tb, func(tb *testing.T, dir string) {
		store := NewStore[int](dir, "objects")
		owner := account(tb, accountA)
		ref := object(tb, owner, "guide", "game")
		for _, base := range []Revision{0, 1} {
			var calls, commits atomic.Int32
			var workers sync.WaitGroup
			start := make(chan struct{})
			for index := range 16 {
				workers.Go(func() {
					writer := store
					if dir != "" {
						writer = NewStore[int](dir, "objects")
					}
					edit := Edit[int]{ExpectedRevision: base, RequestID: "retry", Operation: 1}
					if base == 0 {
						edit.RequestID = fmt.Sprintf("writer-%d", index)
					}
					<-start
					result, committed, err := Commit(writer, owner, ref, edit, func(value *int, delta int) (ChangeSummary, error) {
						calls.Add(1)
						return increment(value, delta)
					})
					if committed {
						commits.Add(1)
					} else if base == 0 {
						var conflict *ErrRevisionConflict
						if !errors.As(err, &conflict) || conflict.Current != 1 || conflict.Expected != 0 {
							tb.Errorf("losing writer: %v", err)
						}
						return
					}
					if err != nil || result.Revision != base+1 || result.Summary != fmt.Sprintf("total: %d", base+1) {
						tb.Errorf("writer: %+v, %v", result, err)
					}
				})
			}
			close(start)
			workers.Wait()
			if calls.Load() != 1 || commits.Load() != 1 {
				tb.Fatalf("base %d: %d callbacks, %d commits", base, calls.Load(), commits.Load())
			}
		}
		if value, revision, err := store.Read(owner, ref); err != nil || value != 2 || revision != 2 {
			tb.Fatalf("final state: %d, %d, %v", value, revision, err)
		}
	})
}

func TestOversizedSnapshotDoesNotPublishReceipt(tb *testing.T) {
	store := NewStore[string](tb.TempDir(), "objects")
	public := PublicScope()
	ref := object(tb, public, "guide", "game")
	edit := Edit[int]{RequestID: "create", Operation: 1}
	write := func(value *string, size int) (ChangeSummary, error) {
		*value = strings.Repeat("x", size)
		return ChangeSummary{Summary: "saved"}, nil
	}
	if _, _, err := Commit(store, public, ref, edit, write); err != nil {
		tb.Fatal(err)
	}
	edit = Edit[int]{RequestID: "grow", ExpectedRevision: 1, Operation: local.MaxSize}
	if result, committed, err := Commit(store, public, ref, edit, write); err == nil || committed || !reflect.DeepEqual(result, ChangeSummary{}) {
		tb.Fatalf("oversized commit: %+v, %v, %v", result, committed, err)
	}
	if value, revision, err := store.Read(public, ref); err != nil || value != "x" || revision != 1 {
		tb.Fatalf("lost prior snapshot: %d bytes, %d, %v", len(value), revision, err)
	}
	edit.Operation = 2
	if result, committed, err := Commit(store, public, ref, edit, write); err != nil || !committed || result.Revision != 2 {
		tb.Fatalf("retry: %+v, %v, %v", result, committed, err)
	}
}

func TestInvalidRecordIsNotTreatedAsNew(tb *testing.T) {
	dir := tb.TempDir()
	store := NewStore[int](dir, "objects")
	owner := account(tb, accountA)
	ref := object(tb, owner, "guide", "game")
	path := filepath.Join(dir, local.Directory, "objects.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		tb.Fatal(err)
	}
	for _, invalid := range []string{`{"value":5}`, `{"revision":1,"value":"private"}`, `null`} {
		snapshot := fmt.Sprintf(`{"version":1,"entries":{%q:%s}}`, ref.String(), invalid)
		if err := os.WriteFile(path, []byte(snapshot), 0o600); err != nil {
			tb.Fatal(err)
		}
		if value, revision, err := store.Read(owner, ref); err == nil || errors.Is(err, ErrNotFound) || value != 0 || revision != 0 {
			tb.Fatalf("invalid read: %d, %d, %v", value, revision, err)
		}
		if _, committed, err := Commit(store, owner, ref, Edit[int]{RequestID: "create"}, increment); err == nil || committed {
			tb.Fatalf("replaced invalid object: %v", err)
		}
		if after, err := os.ReadFile(path); err != nil || string(after) != snapshot {
			tb.Fatalf("modified invalid snapshot: %v", err)
		}
	}
}
