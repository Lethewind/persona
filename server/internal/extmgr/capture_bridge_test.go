package extmgr

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestCaptureBridgeSeamConfigFailClosed(t *testing.T) {
	if _, err := NewCaptureBridge("", "token"); !errors.Is(err, ErrCaptureBridgeConfig) {
		t.Fatalf("empty socket error = %v", err)
	}
	if _, err := NewCaptureBridge("capture.sock", ""); !errors.Is(err, ErrCaptureBridgeConfig) {
		t.Fatalf("empty token error = %v", err)
	}

	capture, err := NewCaptureBridge("unused.sock", "token")
	if err != nil {
		t.Fatal(err)
	}
	var _ recordinghost.Capture = capture
	if err := capture.(interface{ Close() error }).Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureBridgeReverseDispatchThroughManagerPort(t *testing.T) {
	capture, err := NewCaptureBridge("unused.sock", "token",
		WithCaptureAskFromCaptions(), WithCaptureMarkOwnerAsked())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := capture.(interface{ Close() error }).Close(); err != nil {
			t.Fatal(err)
		}
	}()

	// The optional capability wrappers still expose the reverse-dispatch port.
	if _, ok := capture.(interface {
		AskFromCaptions(context.Context, string, string, float64) (recordingwire.LiveAsk, error)
	}); !ok {
		t.Fatal("ask-capable wrapper lost AskFromCaptions")
	}
	if _, ok := capture.(interface {
		MarkCaptureOwnerAsked(context.Context, string, time.Time) error
	}); !ok {
		t.Fatal("owner-asked wrapper lost MarkCaptureOwnerAsked")
	}

	ctx := context.Background()
	kind := recordingwire.CaptureKindLark
	rec := recordingwire.Recording{ID: "rec-1"}
	minutes := recordingwire.Minutes{Title: "Minutes"}
	capture.RegisterMinutesHandler(kind, func(_ context.Context, gotRec recordingwire.Recording, gotMinutes recordingwire.Minutes) bool {
		if gotRec.ID != rec.ID || gotMinutes.Title != minutes.Title {
			t.Errorf("minutes callback = %+v %+v", gotRec, gotMinutes)
		}
		return true
	})
	if !capture.DispatchMinutes(ctx, kind, rec, minutes) {
		t.Fatal("DispatchMinutes did not reach the registered handler")
	}

	capture.RegisterDocReader(kind, func(_ context.Context, in recordingwire.CaptureDocRead) (recordingwire.CaptureDoc, bool, error) {
		if in.URL != "https://example.test/doc" {
			t.Errorf("doc read URL = %q", in.URL)
		}
		return recordingwire.CaptureDoc{Title: "Doc", Content: "body"}, true, nil
	})
	doc, ok, err := capture.ReadCaptureDoc(ctx, kind, recordingwire.CaptureDocRead{URL: "https://example.test/doc"})
	if err != nil || !ok || doc.Title != "Doc" || doc.Content != "body" {
		t.Fatalf("ReadCaptureDoc = %+v, %v, %v", doc, ok, err)
	}
}
