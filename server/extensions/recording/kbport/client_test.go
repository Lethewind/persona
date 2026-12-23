package kbport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

func newTestBridge(t *testing.T, handler http.Handler) (*Client, *atomic.Int32) {
	t.Helper()
	dir, err := os.MkdirTemp("", "kbport-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "kb.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer test-grant" {
			writeBridgeError(w, http.StatusUnauthorized, "unauthorized", "bad grant")
			return
		}
		handler.ServeHTTP(w, r)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		_ = listener.Close()
	})
	client, err := NewClient(socket, "test-grant")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client, &calls
}

func writeBridgeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":"` + code + `","message":"` + message + `"}`))
}

func TestBridgeErrorClassification(t *testing.T) {
	client, _ := newTestBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathReadPart:
			writeBridgeError(w, http.StatusConflict, string(kbdoc.CodeConflict), "CAS failed")
		case pathAuxRead:
			writeBridgeError(w, http.StatusNotFound, string(kbdoc.CodeNotFound), "deleted")
		case pathDayAudioSeal:
			writeBridgeError(w, http.StatusConflict, "audio_changed", "spans changed")
		default:
			writeBridgeError(w, http.StatusNotFound, "unexpected_path", r.URL.Path)
		}
	}))
	ctx := context.Background()

	_, err := client.ReadPart(ctx, "rec-1", kbdoc.DocMeta)
	if kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("ReadPart error = %v, want conflict classification", err)
	}
	_, _, _, err = client.AuxRead(ctx, "rec-1", "live.json")
	if kbdoc.ErrorCodeOf(err) != kbdoc.CodeNotFound {
		t.Fatalf("AuxRead error = %v, want not-found classification", err)
	}
	_, err = client.DayAudioSeal(ctx, "rec-1")
	var bridge *Error
	if !errors.As(err, &bridge) || bridge.Code() != "audio_changed" || bridge.Status() != http.StatusConflict {
		t.Fatalf("DayAudioSeal error = %#v, want preserved audio_changed status", err)
	}
}

func TestAssetLimitIsEnforcedBeforeBridgeCall(t *testing.T) {
	client, calls := newTestBridge(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	before := calls.Load()
	_, err := client.PutAsset(context.Background(), "rec-1", kbdoc.AssetPut{
		ID: "photo-1", Data: make([]byte, kbdoc.MaxAssetBytes+1),
	})
	if kbdoc.ErrorCodeOf(err) != kbdoc.CodeInvalidParams {
		t.Fatalf("PutAsset error = %v, want invalid params", err)
	}
	if after := calls.Load(); after != before {
		t.Fatalf("bridge calls = %d after oversized asset, want no request", after-before)
	}
}

func TestAuxReadDecodesBytesAndCAS(t *testing.T) {
	client, _ := newTestBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathAuxRead {
			writeBridgeError(w, http.StatusNotFound, "unexpected_path", r.URL.Path)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"found":true,"data":"aGVsbG8=","sha256":"abc"}`))
	}))
	found, data, sha, err := client.AuxRead(context.Background(), "rec-1", "live.json")
	if err != nil {
		t.Fatal(err)
	}
	if !found || string(data) != "hello" || sha != "abc" {
		t.Fatalf("AuxRead = found %v data %q sha %q", found, data, sha)
	}
}

func TestCommitWithAuxSendsFlattenedEnvelope(t *testing.T) {
	var got map[string]json.RawMessage
	client, _ := newTestBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathCommit {
			writeBridgeError(w, http.StatusNotFound, "unexpected_path", r.URL.Path)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &got); err != nil {
			writeBridgeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"domain_id":"rec-1","revision":2}`))
	}))
	receipt, err := client.CommitWithAux(context.Background(), kbdoc.Commit{
		DomainID: "rec-1", BaseRevision: 1,
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeeting, Content: []byte("{}"), Revision: 0}},
	}, []AuxChange{{
		Kind: AuxKindSpeakerTurns, Mode: AuxModeReplace, ExpectedDigest: "", Bytes: []byte("{}\n"),
	}})
	if err != nil || receipt.Revision != 2 {
		t.Fatalf("CommitWithAux = %+v, %v", receipt, err)
	}
	if _, ok := got["domain_id"]; !ok {
		t.Fatalf("commit fields were not flattened: %v", got)
	}
	var aux []struct {
		Kind           string `json:"kind"`
		Mode           string `json:"mode"`
		ExpectedDigest string `json:"expected_digest"`
		Bytes          []byte `json:"bytes"`
	}
	if err := json.Unmarshal(got["aux"], &aux); err != nil || len(aux) != 1 ||
		aux[0].Kind != AuxKindSpeakerTurns || aux[0].Mode != AuxModeReplace || string(aux[0].Bytes) != "{}\n" {
		t.Fatalf("aux payload = %s (%v)", got["aux"], err)
	}
	// Empty aux takes the ordinary commit path with no aux field.
	got = nil
	if _, err := client.CommitWithAux(context.Background(), kbdoc.Commit{
		DomainID: "rec-1", BaseRevision: 1,
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeeting, Content: []byte("{}"), Revision: 0}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["aux"]; ok {
		t.Fatalf("empty aux sent an aux field: %v", got)
	}
}

func TestDeletedClassificationDistinguishesTombstone(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"explicit tombstone", 410, `{"error":"recording_deleted","message":"recording was deleted"}`, true},
		{"gone status with legacy code", 410, `{"error":"deleted","message":"record was removed"}`, false},
		{"deleted code with ordinary status", 404, `{"error":"deleted","message":"gone"}`, false},
		{"domain deleted message alone", 404, `{"error":"not_found","message":"domain was deleted"}`, false},
		{"ordinary missing", 404, `{"error":"not_found","message":"recording document was not found"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := newTestBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			_, err := client.ReadSnapshot(context.Background(), "rec-1")
			ae := AsError(err)
			if ae == nil {
				t.Fatalf("error = %v, want *Error", err)
			}
			if ae.Deleted() != tc.want {
				t.Fatalf("Deleted() = %v, want %v (status %d code %q message %q)", ae.Deleted(), tc.want, ae.Status(), ae.Code(), ae.Message())
			}
		})
	}
}
