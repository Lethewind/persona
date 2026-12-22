package kbport

import (
	"context"
	"errors"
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
