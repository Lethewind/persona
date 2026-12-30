package termhost

import (
	"context"
	"encoding/base64"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
)

type fakePacingHost struct {
	streams chan func(host.Frame)
}

func (h *fakePacingHost) Kind() string                                             { return host.Herdr }
func (h *fakePacingHost) Version(context.Context) string                           { return "" }
func (h *fakePacingHost) Snapshot(context.Context) (*host.Layout, error)           { return nil, nil }
func (h *fakePacingHost) Agents(context.Context) ([]host.Agent, error)             { return nil, nil }
func (h *fakePacingHost) Agent(context.Context, host.PaneRef) (*host.Agent, error) { return nil, nil }
func (h *fakePacingHost) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	return "", nil
}
func (h *fakePacingHost) SendText(context.Context, host.PaneRef, string) error       { return nil }
func (h *fakePacingHost) SendKeys(context.Context, host.PaneRef, ...string) error    { return nil }
func (h *fakePacingHost) Prompt(context.Context, host.PaneRef, string) error         { return nil }
func (h *fakePacingHost) PaneProcesses(context.Context, host.PaneRef) ([]int, error) { return nil, nil }
func (h *fakePacingHost) PaneEnv() string                                            { return "" }
func (h *fakePacingHost) CanObserve() bool                                           { return true }
func (h *fakePacingHost) PaneSize(context.Context, host.PaneRef) (int, int, error) {
	return 120, 40, nil
}
func (h *fakePacingHost) Observe(ctx context.Context, _ host.PaneRef, _, _ int, put func(host.Frame)) error {
	h.streams <- put
	<-ctx.Done()
	return ctx.Err()
}

func TestTerminalWatchUsesDefaultPaceForLegacyOrUnknownProfile(t *testing.T) {
	for _, tc := range []struct {
		name string
		pace devicewire.TerminalPace
	}{
		{name: "legacy watch"},
		{name: "unknown profile", pace: devicewire.TerminalPace("future_profile")},
		{name: "mobile", pace: devicewire.TerminalPaceMobile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				h := &fakePacingHost{streams: make(chan func(host.Frame), 2)}
				d := newTestTerminals("")
				d.hosts = []host.Host{h}
				d.paneOf["s1"] = "w1:p1"
				events := make(chan recordedTermEvent, 8)
				d.onFrame = func(ev recordedTermEvent) { events <- ev }
				d.onEnd = func(ev recordedTermEvent) { events <- ev }

				out, err := d.manager().WatchWithOutput(ctx, "s1", nil, tc.pace, nil)
				if err != nil {
					t.Fatal(err)
				}
				if out.Cols() != 120 || out.Rows() != 40 || out.Control() {
					t.Fatalf("WatchWithOutput = %+v, want observe at the pane's size", out)
				}
				put := <-h.streams
				started := time.Now()
				put(host.Frame{Data: b64Text("screen"), Full: true, Width: 44, Height: 30})
				synctest.Wait()

				select {
				case first := <-events:
					text, _ := base64.StdEncoding.DecodeString(first.Data)
					if first.Event != FrameEvent || first.SessionID != "s1" || first.Epoch == "" || first.Seq != 1 || !first.Full || string(text) != "screen" {
						t.Fatalf("first event = %+v text=%q", first, text)
					}
					if !first.At.Equal(started) {
						t.Fatalf("idle frame delayed by %v", first.At.Sub(started))
					}
					put(host.Frame{Data: b64Text("split "), Full: false, Width: 44, Height: 30})
					<-time.After(29 * time.Millisecond)
					synctest.Wait()
					select {
					case unexpected := <-events:
						t.Fatalf("unexpected early event: %+v", unexpected)
					default:
					}
					put(host.Frame{Data: b64Text("diff"), Full: false, Width: 44, Height: 30})
					<-time.After(time.Millisecond)
					synctest.Wait()
					select {
					case diff := <-events:
						diffText, _ := base64.StdEncoding.DecodeString(diff.Data)
						if diff.Epoch != first.Epoch || diff.Seq != 2 || diff.Full || string(diffText) != "split diff" || diff.At.Sub(first.At) != 30*time.Millisecond {
							t.Fatalf("diff = %+v text=%q after %v", diff, diffText, diff.At.Sub(first.At))
						}
					default:
						t.Fatal("missing coalesced diff frame at 30ms")
					}
				default:
					t.Fatal("missing first full frame")
				}
				d.streams.Unwatch("s1")
				synctest.Wait()
			})
		})
	}
}
