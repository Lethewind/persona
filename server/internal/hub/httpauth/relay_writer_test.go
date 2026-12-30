package httpauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/causaltrace"
)

type stalledResponse struct {
	http.ResponseWriter
	deadlines chan time.Time
}

func (w *stalledResponse) SetWriteDeadline(d time.Time) error {
	w.deadlines <- d
	return nil
}

func (w *stalledResponse) Write([]byte) (int, error) { return 0, w.FlushError() }
func (w *stalledResponse) FlushError() error {
	select {
	case <-time.After(time.Until(<-w.deadlines)):
	case d := <-w.deadlines:
		if d.IsZero() || d.After(time.Now()) {
			return errors.New("expected an expired deadline")
		}
	}
	return os.ErrDeadlineExceeded
}

func TestRelayWriterInterruptsStalledIO(t *testing.T) {
	for _, method := range []string{"write", "flush"} {
		for _, revoke := range []bool{false, true} {
			t.Run(method, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					raw := &stalledResponse{httptest.NewRecorder(), make(chan time.Time, 2)}
					stream, finish := newRelayWriter(ctx, raw, 30*time.Second)
					began := time.Now()
					done := make(chan error, 1)
					go func() {
						if method == "flush" {
							done <- http.NewResponseController(stream).Flush()
						} else {
							_, err := stream.Write([]byte("event"))
							done <- err
						}
					}()
					synctest.Wait()
					want := 30 * time.Second
					if revoke {
						cancel()
						want = 0
					}
					if err := <-done; !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(began) != want {
						t.Fatalf("after %v, got %v, want a deadline at %v", time.Since(began), err, want)
					}
					if d := <-raw.deadlines; !d.IsZero() {
						t.Fatalf("deadline leaked: %v", d)
					}
					finish()
					cancel()
					synctest.Wait()
					if len(raw.deadlines) != 0 {
						t.Fatal("touched writer after handler return")
					}
				})
			})
		}
	}
}

func TestRelayWriterSupportsPlainWritersAndKeptResponses(t *testing.T) {
	raw := httptest.NewRecorder()
	stream, finish := newRelayWriter(t.Context(), raw, 30*time.Second)
	defer finish()
	raw.Header().Set("X-Request-Id", "current")
	hdr := http.Header{"X-Request-Id": {"old"}, causaltrace.HeaderTraceID: {"old"}, "Content-Type": {"text/plain"}}
	WriteKeptResponse(stream, hdr, []byte("body"))
	if raw.Body.String() != "body" || raw.Header().Get("X-Request-Id") != "current" || raw.Header().Get(causaltrace.HeaderTraceID) != "" {
		t.Fatal("kept response lost the body or reused trace metadata")
	}
}
