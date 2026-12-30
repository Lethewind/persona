package bot

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
)

var (
	errConflict      = errSentinel("record revision conflict")
	errUnknownCommit = errSentinel("commit outcome unknown")
)

type errSentinel string

func (e errSentinel) Error() string { return string(e) }

// fakeRecords is an in-memory structured-records backend with CAS revisions.
type fakeRecords struct {
	mu       sync.Mutex
	records  map[string]map[string]fakeRecord
	requests int
	// commitFail makes every commit fail (simulates an unknown outcome).
	commitFail bool
}

type fakeRecord struct {
	revision int64
	data     []byte
}

func newFakeRecords() *fakeRecords {
	return &fakeRecords{records: map[string]map[string]fakeRecord{}}
}

func (f *fakeRecords) StorageRequest(_ context.Context) (wire.StorageRequestResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	return wire.StorageRequestResult{RequestID: "req-" + strconv.Itoa(f.requests)}, nil
}

func (f *fakeRecords) RecordsGet(_ context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := wire.RecordsGetResult{Results: []wire.RecordLookup{}}
	for _, key := range p.Keys {
		lookup := wire.RecordLookup{Key: key}
		if coll, ok := f.records[p.Collection]; ok {
			if rec, ok := coll[key]; ok {
				lookup.Found = true
				lookup.Record = &wire.StorageRecord{
					Key: key, Revision: strconv.FormatInt(rec.revision, 10),
					DataB64: base64.StdEncoding.EncodeToString(rec.data),
				}
			}
		}
		out.Results = append(out.Results, lookup)
	}
	return out, nil
}

func (f *fakeRecords) RecordsCommit(_ context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.commitFail {
		return wire.RecordsCommitResult{}, errUnknownCommit
	}
	for _, op := range batch.Ops {
		if op.Op == "put" {
			expected, _ := strconv.ParseInt(op.ExpectedRevision, 10, 64)
			coll := f.records[op.Collection]
			rev := int64(0)
			existing, ok := coll[op.Key]
			if ok {
				rev = existing.revision
			}
			if rev != expected {
				return wire.RecordsCommitResult{}, errConflict
			}
			data, _ := base64.StdEncoding.DecodeString(*op.DataB64)
			if f.records[op.Collection] == nil {
				f.records[op.Collection] = map[string]fakeRecord{}
			}
			f.records[op.Collection][op.Key] = fakeRecord{revision: rev + 1, data: data}
		}
	}
	return wire.RecordsCommitResult{State: "committed"}, nil
}

// seed inserts a record directly (simulating a previous process that crashed).
func (f *fakeRecords) seed(collection, key string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.records[collection] == nil {
		f.records[collection] = map[string]fakeRecord{}
	}
	rev := int64(1)
	if existing, ok := f.records[collection][key]; ok {
		rev = existing.revision + 1
	}
	f.records[collection][key] = fakeRecord{revision: rev, data: data}
}

func (f *fakeRecords) get(collection, key string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rec, ok := f.records[collection][key]; ok {
		return rec.data
	}
	return nil
}

// feishuFake is an HTTP stand-in for the platform's tenant token, send/reply,
// update and upload endpoints.
type feishuFake struct {
	t *testing.T

	server *httptest.Server
	mu     sync.Mutex

	sendCalls   []sendCallRecord
	replyCalls  []sendCallRecord
	updateCalls []updateCallRecord
	uuidSeen    map[string]string
	dedupCalls  int
	imageCalls  int
	fileCalls   int

	// sendMode controls the first /messages answer.
	sendMode string // "ok" (default), "500", "malformed", "400"

	order         []string
	failImageSend bool
	failCardSend  bool
	uploadFail    bool
	// messageReads counts GET /im/v1/messages/:id. The default app has send scopes only, so reads are denied.
	messageReads int
}

type sendCallRecord struct {
	path string
	body map[string]any
}

type updateCallRecord struct {
	path    string
	method  string
	msgType string
	content string
}

func newFeishuFake(t *testing.T) *feishuFake {
	t.Helper()
	f := &feishuFake{t: t, sendMode: "ok", uuidSeen: map[string]string{}}
	mux := http.NewServeMux()

	mux.HandleFunc("/open-apis/auth/v3/tenant_access_token/internal", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"tenant_access_token":"tenant-token","expire":7200}`)
	})

	handleSend := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		uuid, _ := parsed["uuid"].(string)
		f.mu.Lock()
		if uuid != "" {
			if mid, ok := f.uuidSeen[uuid]; ok {
				f.dedupCalls++
				f.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"code":0,"data":{"message_id":"`+mid+`"}}`)
				return
			}
		}
		rec := sendCallRecord{path: r.URL.Path, body: parsed}
		if stringsContains(r.URL.Path, "/reply") {
			f.replyCalls = append(f.replyCalls, rec)
		} else {
			f.sendCalls = append(f.sendCalls, rec)
		}
		mode := f.sendMode
		msgType := toString(parsed["msg_type"])
		f.order = append(f.order, "send:"+msgType)
		failImage := f.failImageSend
		f.mu.Unlock()
		if failImage && msgType == "image" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"code":230001,"msg":"image rejected"}`)
			return
		}
		if f.failCardSend && msgType == "interactive" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"code":230001,"msg":"card rejected"}`)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "500":
			w.WriteHeader(500)
			_, _ = io.WriteString(w, `{"code":99991400,"msg":"busy"}`)
		case "malformed":
			w.WriteHeader(200)
			_, _ = io.WriteString(w, `{not json`)
		case "400":
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"code":230001,"msg":"bad request"}`)
		default:
			if uuid != "" {
				f.mu.Lock()
				f.uuidSeen[uuid] = "om_sent_1"
				f.mu.Unlock()
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"message_id":"om_sent_1"}}`)
		}
	}
	mux.HandleFunc("/open-apis/im/v1/messages", handleSend)
	mux.HandleFunc("/open-apis/im/v1/messages/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			f.mu.Lock()
			f.messageReads++
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			// The paired app is granted send scopes only (im:message:send_as_bot); reading a message
			// needs im:message:readonly and must never be required to reply.
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"code":99991672,"msg":"no permission to read message"}`)
			return
		}
		if r.Method == http.MethodPatch || r.Method == http.MethodPut {
			body, _ := io.ReadAll(r.Body)
			var parsed map[string]any
			_ = json.Unmarshal(body, &parsed)
			f.mu.Lock()
			f.updateCalls = append(f.updateCalls, updateCallRecord{
				path: r.URL.Path, method: r.Method, msgType: toString(parsed["msg_type"]),
				content: toString(parsed["content"]),
			})
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
			return
		}
		handleSend(w, r)
	})
	mux.HandleFunc("/open-apis/im/v1/images", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.imageCalls++
		f.order = append(f.order, "upload:image")
		fail := f.uploadFail
		f.mu.Unlock()
		if fail {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"code":230001,"msg":"upload rejected"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"data":{"image_key":"img_key_1"}}`)
	})
	mux.HandleFunc("/open-apis/im/v1/files", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.fileCalls++
		f.order = append(f.order, "upload:file")
		fail := f.uploadFail
		f.mu.Unlock()
		if fail {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"code":230001,"msg":"upload rejected"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"data":{"file_key":"file_key_1"}}`)
	})

	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *feishuFake) counts() (send, reply, update, images, files int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sendCalls), len(f.replyCalls), len(f.updateCalls), f.imageCalls, f.fileCalls
}

func (f *feishuFake) eventOrder() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.order...)
}

func (f *feishuFake) updates() []updateCallRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]updateCallRecord, len(f.updateCalls))
	copy(out, f.updateCalls)
	return out
}

func (f *feishuFake) distinctUUIDs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.uuidSeen)
}

func (f *feishuFake) messageReadCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.messageReads
}

func (f *feishuFake) dedupCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dedupCalls
}

func (f *feishuFake) setMode(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendMode = mode
}

func toString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func stringsContains(s, sub string) bool {
	return len(s) >= len(sub) && indexOfStr(s, sub) >= 0
}

func indexOfStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// buildService wires a bot service to the fake platform HTTP server and records backend.
func buildService(t *testing.T, feishu *feishuFake, recs *fakeRecords, host Host) *Service {
	t.Helper()
	client := larkauth.NewClient(http.DefaultClient, time.Now, larkauth.App{
		AppID: testAppID, AppSecret: "secret", Open: feishu.server.URL,
	}, nil)
	id := &fakeIdentity{owner: testOwnerOpenID, ownerChat: "oc_dm", groups: map[string]bool{"oc_group_1": true}}
	cfg := config{
		appID:        testAppID,
		domain:       feishu.server.URL,
		contribution: "feishu",
		platform:     client,
		host:         host,
		identity:     id.read,
		httpClient:   http.DefaultClient,
		records:      recs,
		now:          time.Now,
		wait:         func(context.Context, time.Duration) error { return nil },
		logf:         func(string, ...any) {},
	}
	return newService(cfg)
}

var _ = strings.Contains
