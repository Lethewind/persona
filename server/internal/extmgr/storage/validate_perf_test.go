package storage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
)

// The old* functions are the code before validation stopped re-encoding and
// copying every value, kept verbatim as the reference.

func oldDecodeData(value string, most int) ([]byte, error) {
	if len(value) > base64.StdEncoding.EncodedLen(most) {
		return nil, ErrQuota
	}
	data, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || base64.StdEncoding.EncodeToString(data) != value {
		return nil, ErrInvalid
	}
	if len(data) > most {
		return nil, ErrQuota
	}
	return data, nil
}

func oldDecodeRecordWireBytes(text string, limit int) ([]byte, error) {
	if len(text) > base64.StdEncoding.EncodedLen(limit) {
		return nil, extension.ErrRecordInvalid
	}
	data, err := base64.StdEncoding.Strict().DecodeString(text)
	if err != nil || base64.StdEncoding.EncodeToString(data) != text || len(data) > limit {
		return nil, extension.ErrRecordInvalid
	}
	return data, nil
}

func oldValidate(s *State) error {
	if s.Version != Version || s.Entries == nil || s.Queues == nil || s.Blobs == nil || s.Receipts == nil {
		return ErrCorrupt
	}
	if len(s.Entries) > EntriesMost || len(s.Queues) > EntriesMost || len(s.Blobs) > BlobsMost || len(s.Receipts) > ReceiptsMost {
		return ErrQuota
	}
	total, jobs, jsonUpperBound := 0, 0, 128
	for key, value := range s.Entries {
		if !extension.ValidStorageKey(key) || value.Revision == "" {
			return ErrCorrupt
		}
		data, err := oldDecodeData(value.Data, ValueMost)
		if err != nil {
			return err
		}
		total += len(data) + len(key) + len(value.Revision)
		jsonUpperBound += 6*len(key) + 6*len(value.Revision) + len(value.Data) + 48
	}
	for key, queue := range s.Queues {
		if !extension.ValidStorageKey(key) || queue == nil {
			return ErrCorrupt
		}
		total += len(key)
		jsonUpperBound += 6*len(key) + 16
		for id, job := range queue {
			jobs++
			if job == nil || job.ID != id || id == "" || len(job.Dedup) > extension.StorageKeyMost || job.Attempts < 0 {
				return ErrCorrupt
			}
			switch job.State {
			case "pending", "leased", "unknown", "completed":
			default:
				return ErrCorrupt
			}
			data, err := oldDecodeData(job.Data, ValueMost)
			if err != nil {
				return err
			}
			total += len(data) + len(id) + len(job.Dedup) + len(job.Lease) + len(job.Run)
			jsonUpperBound += 6*(2*len(id)+len(job.Dedup)+len(job.State)+len(job.Lease)+len(job.Run)) + len(job.Data) + 224
		}
	}
	if jobs > JobsMost {
		return ErrQuota
	}
	for handle, blob := range s.Blobs {
		if handle == "" || blob == nil || !extension.ValidStorageKey(blob.Key) || blob.Bytes < 0 || blob.Bytes > DataMost || len(blob.Chunks) > DataMost/ChunkMost+1 {
			return ErrCorrupt
		}
		bytes := 0
		jsonUpperBound += 6*(len(handle)+len(blob.Key)) + 80
		for _, chunk := range blob.Chunks {
			data, err := oldDecodeData(chunk, ChunkMost)
			if err != nil {
				return err
			}
			bytes += len(data)
			jsonUpperBound += len(chunk) + 4
		}
		if bytes != blob.Bytes {
			return ErrCorrupt
		}
		total += bytes + len(handle) + len(blob.Key)
	}
	for id, receipt := range s.Receipts {
		if _, err := requestTime(id); err != nil || receipt.Fingerprint == "" || !json.Valid(receipt.Result) {
			return ErrCorrupt
		}
		total += len(id) + len(receipt.Fingerprint) + len(receipt.Result)
		jsonUpperBound += 6*(len(id)+len(receipt.Fingerprint)) + 6*len(receipt.Result) + 64
	}
	if total > DataMost {
		return ErrQuota
	}
	if jsonUpperBound > DocumentMost {
		encoded, err := json.Marshal(s)
		if err != nil || len(encoded) > DocumentMost {
			return ErrQuota
		}
	}
	return nil
}

func oldLoad(data json.RawMessage) (State, error) {
	var state State
	if len(data) > DocumentMost || json.Unmarshal(data, &state) != nil {
		return state, ErrCorrupt
	}
	return state, oldValidate(&state)
}

func oldCallUpdate(scope Scope, method string, params json.RawMessage) func(json.RawMessage, string) (json.RawMessage, any, bool, error) {
	return func(raw json.RawMessage, previousRun string) (json.RawMessage, any, bool, error) {
		state, err := oldLoad(raw)
		if err != nil {
			return nil, nil, false, err
		}
		if previousRun != scope.Run {
			return nil, nil, false, ErrStale
		}
		value, changed, err := Execute(&state, scope, method, params, time.Now())
		if err != nil {
			return nil, nil, false, err
		}
		encoded, err := json.Marshal(value)
		if err != nil || wire.ValidateResult(method, encoded) != nil {
			return nil, nil, false, ErrCorrupt
		}
		if !changed {
			return raw, value, false, nil
		}
		next, err := json.Marshal(state)
		return next, value, true, err
	}
}

func randomBase64(r *rand.Rand, size int) string {
	data := make([]byte, size)
	r.Read(data)
	return base64.StdEncoding.EncodeToString(data)
}

// One character of each kind the decoder tells apart: zero bits, a low bit that
// is not allowed before padding, the last digit, padding, line breaks, garbage.
const base64Kinds = "AB/=\n\r-"

func mutated(r *rand.Rand, value string) string {
	at := r.Intn(len(value) + 1)
	kind := string(base64Kinds[r.Intn(len(base64Kinds))])
	if at < len(value) && r.Intn(2) == 0 {
		return value[:at] + kind + value[at+1:]
	}
	return value[:at] + kind + value[at:]
}

func TestValuePerfDecodingMatchesOldCode(t *testing.T) {
	check := func(value string, most int) {
		t.Helper()
		want, wantErr := oldDecodeData(value, most)
		if got, err := decodeData(value, most); err != wantErr || !reflect.DeepEqual(got, want) {
			t.Fatalf("decodeData(%.80q, %d) = %d bytes, nil %t, %v; want %d bytes, nil %t, %v", value, most, len(got), got == nil, err, len(want), want == nil, wantErr)
		}
		want, wantErr = oldDecodeRecordWireBytes(value, most)
		if got, err := DecodeRecordWireBytes(value, most); err != wantErr || !reflect.DeepEqual(got, want) {
			t.Fatalf("DecodeRecordWireBytes(%.80q, %d) = %d bytes, nil %t, %v; want %d bytes, nil %t, %v", value, most, len(got), got == nil, err, len(want), want == nil, wantErr)
		}
	}
	// Every text of up to five characters, at every limit around its length.
	texts := []string{""}
	for from := 0; len(texts[from]) < 5; from++ {
		for _, kind := range base64Kinds {
			texts = append(texts, texts[from]+string(kind))
		}
	}
	for _, text := range texts {
		for most := range 5 {
			check(text, most)
		}
	}
	r := rand.New(rand.NewSource(1))
	for range 5000 {
		size := r.Intn(200)
		value := randomBase64(r, size)
		most := max(0, size-3+r.Intn(7))
		check(value, most)
		check(mutated(r, value), most)
		check(mutated(r, mutated(r, value)), most)
	}
	// 65536 to 65538 bytes encode to the same length, so only the decoded size
	// tells the last two from a value that fits.
	for size := ValueMost - 1; size <= ValueMost+3; size++ {
		value := randomBase64(r, size)
		check(value, ValueMost)
		check(value[:len(value)-1]+"-", ValueMost)
		check(value+"\n", ValueMost)
	}
}

// placed returns a valid document with every kind of value in it, and value in
// the named place.
func placed(r *rand.Rand, place, value string, size int) State {
	state := NewState()
	for i := range 3 {
		state.Entries[fmt.Sprintf("state/%d", i)] = Entry{Revision: "fixture-revision", Data: randomBase64(r, r.Intn(300))}
	}
	job := &Job{ID: "fixture-job", Dedup: "fixture", Data: randomBase64(r, r.Intn(300)), State: "pending"}
	state.Queues["queue/a"] = map[string]*Job{job.ID: job}
	sizes := []int{r.Intn(300), r.Intn(300), r.Intn(300)}
	blob := &Blob{Key: "media/a", Complete: true}
	for _, size := range sizes {
		blob.Chunks = append(blob.Chunks, randomBase64(r, size))
		blob.Bytes += size
	}
	state.Blobs["fixture-blob"] = blob
	switch place {
	case "entry":
		state.Entries["state/1"] = Entry{Revision: "fixture-revision", Data: value}
	case "job":
		job.Data = value
	case "chunk":
		blob.Chunks[1] = value
		blob.Bytes += size - sizes[1]
	}
	return state
}

var valuePlaces = []string{"entry", "job", "chunk"}

func TestValuePerfValidateMatchesOldCode(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	for _, place := range valuePlaces {
		check := func(value string, size int) {
			t.Helper()
			state := placed(r, place, value, size)
			if got, want := state.Validate(), oldValidate(&state); got != want {
				t.Fatalf("%s holding %.80q: Validate() = %v, want %v", place, value, got, want)
			}
		}
		for range 1000 {
			size := r.Intn(300)
			value := randomBase64(r, size)
			check(value, size)
			check(value, size+1) // a blob that miscounts its bytes
			check(mutated(r, value), size)
		}
		for size := ValueMost - 1; size <= ValueMost+3; size++ {
			value := randomBase64(r, size)
			check(value, size)
			check(value[:len(value)-1]+"-", size)
		}
	}
}

// A document may hold exactly DataMost decoded bytes, wherever they are.
func TestValuePerfValidateCountsDecodedBytes(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	full := randomBase64(r, ChunkMost)
	for _, place := range valuePlaces {
		for extra, want := range []error{nil, ErrQuota} {
			state := NewState()
			blob := &Blob{Key: "media/a", Chunks: []string{}}
			for range DataMost/ChunkMost - 1 {
				blob.Chunks = append(blob.Chunks, full)
				blob.Bytes += ChunkMost
			}
			state.Blobs["fixture-blob"] = blob
			left := DataMost + extra - blob.Bytes - len("fixture-blob") - len(blob.Key)
			switch place {
			case "entry":
				left -= len("state/a") + len("fixture-revision")
				state.Entries["state/a"] = Entry{Revision: "fixture-revision", Data: randomBase64(r, left)}
			case "job":
				left -= len("queue/a") + len("fixture-job-a")
				state.Queues["queue/a"] = map[string]*Job{"fixture-job-a": {ID: "fixture-job-a", State: "pending", Data: randomBase64(r, left)}}
			case "chunk":
				blob.Chunks = append(blob.Chunks, randomBase64(r, left))
				blob.Bytes += left
			}
			if err := state.Validate(); err != want {
				t.Fatalf("%d bytes over the limit in %s: Validate() = %v, want %v", extra, place, err, want)
			}
		}
	}
}

func perfScope() Scope {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	return Scope{Plugin: "fixture-storage", InstalledAt: at, Run: "fixture-run", Granted: &extension.StoragePermission{Patterns: []string{"state/*", "queue/*", "media/*"}, Queues: true, Blobs: true}}
}

func mustJSON(t testing.TB, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// perCall is what two runs of one call may differ in: the names it draws and the
// deadlines it takes from the clock.
var perCall = regexp.MustCompile(`[A-Z2-7]{26}|[0-9]{13}`)

func TestValuePerfCallUpdateMatchesOldCode(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	good := placed(r, "entry", encoded("fixture value"), 0)
	good.Blobs["fixture-open"] = &Blob{Key: "media/b", Chunks: []string{}}
	replayed := Transaction{RequestID: NewRequestID(time.Now()), Operations: []Operation{{Kind: "put", Key: "state/2", Data: encoded("kept")}}}
	if _, _, err := Execute(&good, perfScope(), "storage.transaction", mustJSON(t, replayed), time.Now()); err != nil {
		t.Fatal(err)
	}
	full := cloneState(&good)
	for i := len(full.Entries); i < EntriesMost; i++ {
		full.Entries[fmt.Sprintf("state/more-%d", i)] = Entry{Revision: "fixture-revision"}
	}
	documents := map[string]json.RawMessage{
		"good": mustJSON(t, good), "full": mustJSON(t, full), "not JSON": json.RawMessage(`{`), "old version": json.RawMessage(`{"version":0}`),
	}
	for _, place := range valuePlaces {
		documents["line break in "+place] = mustJSON(t, placed(r, place, "Zg==\n", 1))
		documents["long "+place] = mustJSON(t, placed(r, place, randomBase64(r, ValueMost+1), ValueMost+1))
	}
	scopes := map[string]Scope{"ready": perfScope()}
	for name, spoil := range map[string]func(*Scope){
		"no grant": func(s *Scope) { s.Granted = nil }, "no plugin": func(s *Scope) { s.Plugin = "" },
		"no run": func(s *Scope) { s.Run = "" }, "no installation": func(s *Scope) { s.InstalledAt = time.Time{} },
	} {
		scope := perfScope()
		spoil(&scope)
		scopes[name] = scope
	}
	id := func() string { return NewRequestID(time.Now()) }
	put := func(key, data string) Transaction {
		return Transaction{RequestID: id(), Operations: []Operation{{Kind: "put", Key: key, Data: data}}}
	}
	calls := []struct {
		method string
		params any
	}{
		{"storage.request", struct{}{}},
		{"storage.get", KeyParams{Key: "state/1"}},
		{"storage.get", KeyParams{Key: "state/missing"}},
		{"storage.get", KeyParams{Key: "private/a"}},
		{"storage.list", ListParams{Prefix: "state/", Limit: 2}},
		{"storage.transaction", put("state/1", encoded("next"))},
		{"storage.transaction", put("state/new", encoded("one more entry"))},
		{"storage.transaction", put("state/new", "Zg==\n")},
		{"storage.transaction", put("state/new", randomBase64(r, ValueMost+1))},
		{"storage.transaction", replayed},
		{"storage.queue.enqueue", Enqueue{RequestID: id(), Key: "queue/a", Dedup: "next", Data: encoded("job")}},
		{"storage.queue.claim", Claim{RequestID: id(), Key: "queue/a", LeaseSeconds: 30}},
		{"storage.queue.list", QueueList{Key: "queue/a"}},
		{"storage.blob.create", CreateBlob{RequestID: id(), Key: "media/c"}},
		{"storage.blob.write", WriteBlob{RequestID: id(), Key: "media/b", Handle: "fixture-open", Data: encoded("chunk")}},
		{"storage.blob.read", ReadBlob{Key: "media/a", Handle: "fixture-blob", Limit: ChunkMost}},
		{"storage.unknown", struct{}{}},
	}
	changes := 0
	for documentName, document := range documents {
		for scopeName, scope := range scopes {
			// TestValuePerfErrorOrder covers a bad document in a bad scope.
			if documentName != "good" && scopeName != "ready" {
				continue
			}
			for _, previousRun := range []string{scope.Run, "another-run"} {
				for i, call := range calls {
					params := mustJSON(t, call.params)
					next, value, changed, err := CallUpdate(scope, call.method, params)(document, previousRun)
					wantNext, wantValue, wantChanged, wantErr := oldCallUpdate(scope, call.method, params)(document, previousRun)
					at := fmt.Sprintf("%s document, %s, previous run %q, call %d %s", documentName, scopeName, previousRun, i, call.method)
					if err != wantErr || changed != wantChanged || (next == nil) != (wantNext == nil) {
						t.Fatalf("%s: changed %t, %v; want %t, %v", at, changed, err, wantChanged, wantErr)
					}
					if fmt.Sprintf("%T", value) != fmt.Sprintf("%T", wantValue) {
						t.Fatalf("%s returned a %T, want %T", at, value, wantValue)
					}
					got := perCall.ReplaceAllString(string(mustJSON(t, value))+string(next), "?")
					if want := perCall.ReplaceAllString(string(mustJSON(t, wantValue))+string(wantNext), "?"); got != want {
						t.Fatalf("%s:\n got %.400s\nwant %.400s", at, got, want)
					}
					if err == nil && !changed && &next[0] != &document[0] {
						t.Fatalf("%s: an unchanged document was copied", at)
					}
					if changed {
						changes++
					}
				}
			}
		}
	}
	if changes == 0 {
		t.Fatal("no call changed the document")
	}
}

func TestValuePerfErrorOrder(t *testing.T) {
	good := placed(rand.New(rand.NewSource(5)), "", "", 0)
	// ErrQuota from the document, to tell it from the unknown method's ErrInvalid.
	bad := cloneState(&good)
	bad.Entries["state/1"] = Entry{Revision: "fixture-revision", Data: encoded(strings.Repeat("x", ValueMost+1))}
	ready, denied := perfScope(), perfScope()
	denied.Granted = nil
	for _, row := range []struct {
		name        string
		state       State
		previousRun string
		scope       Scope
		want        error
	}{
		{"document first", bad, "another-run", denied, ErrQuota},
		{"then the run", good, "another-run", denied, ErrStale},
		{"then the scope", good, denied.Run, denied, ErrDenied},
		{"then the method", good, ready.Run, ready, ErrInvalid},
	} {
		if _, _, _, err := CallUpdate(row.scope, "storage.unknown", nil)(mustJSON(t, row.state), row.previousRun); err != row.want {
			t.Errorf("CallUpdate, %s: %v, want %v", row.name, err, row.want)
		}
	}
	// Execute takes a state nobody has validated, and checks the scope before it.
	if _, _, err := Execute(&bad, denied, "storage.unknown", nil, time.Now()); err != ErrDenied {
		t.Errorf("Execute without a grant: %v, want %v", err, ErrDenied)
	}
	if _, _, err := Execute(&bad, ready, "storage.unknown", nil, time.Now()); err != ErrQuota {
		t.Errorf("Execute on an invalid state: %v, want %v", err, ErrQuota)
	}
	// The state a call leaves is validated too: this put adds one entry too many.
	for i := len(good.Entries); i < EntriesMost; i++ {
		good.Entries[fmt.Sprintf("state/more-%d", i)] = Entry{Revision: "fixture-revision"}
	}
	put := mustJSON(t, Transaction{RequestID: NewRequestID(time.Now()), Operations: []Operation{{Kind: "put", Key: "state/new"}}})
	if _, _, _, err := CallUpdate(ready, "storage.transaction", put)(mustJSON(t, good), ready.Run); err != ErrQuota {
		t.Errorf("CallUpdate past the entry limit: %v, want %v", err, ErrQuota)
	}
}

// memoryDocument stands in for the installation row: readers share the stored
// bytes, and a writer holds the row while its update runs.
type memoryDocument struct {
	mu  sync.RWMutex
	raw json.RawMessage
	run string
}

func (d *memoryDocument) read(_ context.Context, _ Scope, update func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error) {
	d.mu.RLock()
	raw := d.raw
	d.mu.RUnlock()
	_, value, _, err := update(raw, d.run)
	return value, err
}

func (d *memoryDocument) write(_ context.Context, _ Scope, _ json.RawMessage, update func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	next, value, changed, err := update(d.raw, d.run)
	if changed {
		d.raw = next
	}
	return value, err
}

// Each field of a record frame keeps its own bytes after the next is decoded.
func TestValuePerfRecordFieldsOwnTheirBytes(t *testing.T) {
	ops := make([]wire.RecordOperation, 3)
	for i := range ops {
		sortKey, data := encoded(fmt.Sprintf("key %d", i)), encoded(fmt.Sprintf("data %d", i))
		ops[i] = wire.RecordOperation{Op: "put", Collection: "events", Key: fmt.Sprintf("event-%d", i), ExpectedRevision: "0", SortKeyB64: &sortKey, DataB64: &data}
	}
	got, err := CommitOperations(ops, &extension.StoragePermission{Records: []string{"events"}})
	if err != nil {
		t.Fatal(err)
	}
	for i, op := range got {
		if string(op.SortKey) != fmt.Sprintf("key %d", i) || string(op.Data) != fmt.Sprintf("data %d", i) {
			t.Errorf("operation %d holds %q and %q", i, op.SortKey, op.Data)
		}
	}
}

// Several installations call at once through one gate, as in the manager, each
// with readers beside a writer. Under -race, a buffer shared between calls shows as
// a data race.
func TestValuePerfConcurrentCalls(t *testing.T) {
	const installations, readers, rounds = 3, 3, 12
	gate := NewPerPluginGate(readers, readers+1, time.Minute)
	var wg sync.WaitGroup
	documents := make([]*memoryDocument, installations)
	for n := range installations {
		scope := perfScope()
		scope.Plugin = fmt.Sprintf("fixture-%d", n)
		r := rand.New(rand.NewSource(int64(n)))
		state := placed(r, "", "", 0)
		document := &memoryDocument{raw: mustJSON(t, state), run: scope.Run}
		documents[n] = document
		call := func(method string, params any) (any, error) {
			raw, err := json.Marshal(params)
			if err != nil {
				return nil, err
			}
			return RunCall(t.Context(), gate, scope, method, raw, nil, document.read, document.write)
		}
		for range readers {
			wg.Go(func() {
				for i := range rounds {
					key := fmt.Sprintf("state/%d", i%3)
					if value, err := call("storage.get", KeyParams{Key: key}); err != nil || value != state.Entries[key] {
						t.Errorf("get %s = %v, %v; want %v", key, value, err, state.Entries[key])
					}
				}
			})
		}
		wg.Go(func() {
			for i := range rounds {
				data := encoded(strings.Repeat("x", n*100+i))
				put := Transaction{RequestID: NewRequestID(time.Now()), Operations: []Operation{{Kind: "put", Key: fmt.Sprintf("state/put-%d", i), Data: data}}}
				if _, err := call("storage.transaction", put); err != nil {
					t.Error("put", i, err)
				}
			}
		})
	}
	wg.Wait()
	for n, document := range documents {
		state, err := Load(document.raw)
		if err != nil {
			t.Fatal(err)
		}
		for i := range rounds {
			if got, want := state.Entries[fmt.Sprintf("state/put-%d", i)].Data, encoded(strings.Repeat("x", n*100+i)); got != want {
				t.Errorf("installation %d kept %q from put %d, want %q", n, got, i, want)
			}
		}
	}
}

// perfDocuments are the shapes extensions keep: a few settings; a cache of small
// items with a busy receipt list; and a history of 26 reports, as many as the
// weekly review extension keeps, at 48 KB each, for a document of about 1.7 MB.
func perfDocuments() []struct {
	name  string
	state State
} {
	r := rand.New(rand.NewSource(6))
	entries := func(count, size, receipts int) State {
		state := NewState()
		for i := range count {
			state.Entries[fmt.Sprintf("state/%d", i)] = Entry{Revision: strings.Repeat("R", 26), Data: randomBase64(r, size)}
		}
		for i := range receipts {
			state.Receipts[NewRequestID(time.Now())] = Receipt{Fingerprint: fmt.Sprintf("%064d", i), Result: json.RawMessage(`{"items":[{"key":"state/1","revision":"RRRRRRRRRRRRRRRRRRRRRRRRRR"}]}`)}
		}
		return state
	}
	history := entries(5, 1<<10, 4)
	for i := range 26 {
		history.Blobs[fmt.Sprintf("fixture-%d", i)] = &Blob{Key: fmt.Sprintf("media/%d", i), Chunks: []string{randomBase64(r, 48<<10)}, Bytes: 48 << 10, Complete: true}
	}
	return []struct {
		name  string
		state State
	}{{"settings-8x1KB", entries(8, 1<<10, 4)}, {"cache-64x4KB", entries(64, 4<<10, 32)}, {"history-26x48KB", history}}
}

func BenchmarkValuePerfValidate(b *testing.B) {
	for _, document := range perfDocuments() {
		b.Run(document.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := document.state.Validate(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkValuePerfCallUpdate(b *testing.B) {
	for _, document := range perfDocuments() {
		scope, raw := perfScope(), mustJSON(b, document.state)
		b.Run("get/"+document.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, _, err := CallUpdate(scope, "storage.get", json.RawMessage(`{"key":"state/1"}`))(raw, scope.Run); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("put/"+document.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				params := fmt.Sprintf(`{"request_id":%q,"operations":[{"kind":"put","key":"state/1","data":"aGVsbG8="}]}`, NewRequestID(time.Now()))
				if _, _, _, err := CallUpdate(scope, "storage.transaction", json.RawMessage(params))(raw, scope.Run); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// One commit frame of 128 records, the most a frame may carry, with a date-like
// sort key and a value of a short note or a longer one.
func BenchmarkValuePerfCommitOperations(b *testing.B) {
	r := rand.New(rand.NewSource(7))
	grant := &extension.StoragePermission{Records: []string{"events"}}
	for _, size := range []int{256, 1 << 10} {
		ops := make([]wire.RecordOperation, extension.RecordFrameOperations)
		for i := range ops {
			sortKey, data := encoded(fmt.Sprintf("2026-12-01/%04d", i)), randomBase64(r, size)
			ops[i] = wire.RecordOperation{Op: "put", Collection: "events", Key: fmt.Sprintf("event-%04d", i), ExpectedRevision: "0", SortKeyB64: &sortKey, DataB64: &data}
		}
		b.Run(fmt.Sprintf("128x%dB", size), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := CommitOperations(ops, grant); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
