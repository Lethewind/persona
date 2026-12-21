package termhost

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/charmbracelet/x/vt"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
)

func gateFrame(data string, full bool) host.Frame {
	return host.Frame{Data: base64.StdEncoding.EncodeToString([]byte(data)), Full: full, Width: 40, Height: 2}
}

func gateBytes(t *testing.T, frames []host.Frame) []byte {
	t.Helper()
	var joined []byte
	for _, frame := range frames {
		var err error
		joined, err = base64.StdEncoding.AppendDecode(joined, []byte(frame.Data))
		if err != nil {
			t.Fatal(err)
		}
	}
	return joined
}

func TestFrameGateProfileCadence(t *testing.T) {
	for _, tc := range []struct {
		pace devicewire.TerminalPace
		gap  time.Duration
	}{
		{devicewire.TerminalPaceDesktopLocal, 8 * time.Millisecond},
		{devicewire.TerminalPaceDesktopRemote, 16 * time.Millisecond},
		{devicewire.TerminalPaceMobile, 30 * time.Millisecond},
	} {
		t.Run(string(tc.pace), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sent := make(chan time.Time, 5)
				g := &FrameGate{minGap: tc.pace.Gap(), send: func(host.Frame) { sent <- time.Now() }}
				defer g.Close()
				last := time.Now()
				g.Put(gateFrame("initial", true))
				synctest.Wait()
				select {
				case first := <-sent:
					if !first.Equal(last) {
						t.Fatalf("first frame waited %v", first.Sub(last))
					}
				default:
					t.Fatal("first frame was not sent immediately")
				}
				for i := 2; i <= 5; i++ {
					g.Put(gateFrame("diff", false))
					<-time.After(tc.gap - time.Nanosecond)
					synctest.Wait()
					if len(sent) != 0 {
						t.Fatalf("write %d was sent before %v", i, tc.gap)
					}
					<-time.After(time.Nanosecond)
					synctest.Wait()
					select {
					case at := <-sent:
						if at.Sub(last) != tc.gap {
							t.Fatalf("write %d waited %v, want %v", i, at.Sub(last), tc.gap)
						}
						last = at
					default:
						t.Fatalf("write %d was still pending after %v", i, tc.gap)
					}
				}
			})
		})
	}
}

func TestFrameGateQuietEchoAfterCongestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var sent []time.Time
		g := &FrameGate{minGap: 8 * time.Millisecond, send: func(host.Frame) {
			sent = append(sent, time.Now())
			if len(sent) == 1 {
				<-time.After(20 * time.Millisecond)
			}
		}}
		defer g.Close()
		g.Put(gateFrame("screen", true))
		g.Put(gateFrame("queued", false))
		<-time.After(200 * time.Millisecond)
		synctest.Wait()
		if len(sent) != 2 {
			t.Fatalf("expected two writes and no idle traffic, got %v", sent)
		}
		echoAt := time.Now()
		g.Put(gateFrame("echo", false))
		synctest.Wait()
		if len(sent) != 3 || !sent[2].Equal(echoAt) {
			t.Fatalf("typing echo after idle waited: %v, want %v", sent, echoAt)
		}
		g.Put(gateFrame("next", false))
		<-time.After(8 * time.Millisecond)
		synctest.Wait()
		if len(sent) != 4 || sent[3].Sub(echoAt) != 8*time.Millisecond {
			t.Fatalf("write times %v, want original profile after idle", sent)
		}
	})
}

func TestFrameGateWidensAndRecoversUnderSlowWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sent := make(chan time.Time, 1)
		g := &FrameGate{minGap: 8 * time.Millisecond, send: func(f host.Frame) {
			sent <- time.Now()
			if f.Full {
				<-time.After(40 * time.Millisecond)
			}
		}}
		defer g.Close()
		g.Put(gateFrame("first, slow write", true))
		last := <-sent
		g.Put(gateFrame("queued during the write", false))
		<-time.After(59 * time.Millisecond)
		synctest.Wait()
		if len(sent) != 0 {
			t.Fatal("contended writer did not widen its pacing interval")
		}
		at := <-sent
		gap := at.Sub(last)
		if gap != 60*time.Millisecond {
			t.Fatalf("backpressure gap = %v, want the 60ms cap", gap)
		}
		for range 9 {
			synctest.Wait()
			g.Put(gateFrame("fast write", false))
			next := <-sent
			if diff := next.Sub(at); diff > gap || diff < 8*time.Millisecond {
				t.Fatalf("recovery gap %v following %v", diff, gap)
			}
			gap, at = next.Sub(at), next
		}
		if gap != 8*time.Millisecond {
			t.Fatalf("gap after recovery = %v, want 8ms", gap)
		}
	})
}

func TestFrameGateBurstRefreshConvergesOnFinalScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const initial = "\x1b[2J\x1b[Hstarting"
		const tail = "\x1b[2;1Hdone"
		const paints = 400
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		redraw := make(chan struct{}, paints)
		var sent []host.Frame
		g := &FrameGate{minGap: 8 * time.Millisecond, refresh: func() { redraw <- struct{}{} }, send: func(frame host.Frame) {
			sent = append(sent, frame)
			if len(sent) == 1 {
				<-release
			}
		}}
		g.Put(gateFrame(initial, true))
		var reference strings.Builder
		reference.WriteString(initial)
		for i := range paints {
			paint := fmt.Sprintf("\x1b[H\x1b[0m\x1b[1m\x1b[22m\x1b[Kscreen %03d", i)
			// Repeat an attribute toggle to exercise a burst above the redraw budget without changing the screen.
			paint += strings.Repeat("\x1b[0m", 10)
			reference.WriteString(paint)
			g.Put(gateFrame(paint, false))
		}
		synctest.Wait()
		if len(redraw) != 1 {
			t.Fatalf("redraw requests = %d, want one", len(redraw))
		}
		g.Put(gateFrame(fmt.Sprintf("\x1b[2J\x1b[Hscreen %03d", paints-1), true))
		g.Put(gateFrame(tail, false))
		reference.WriteString(tail)
		unblock()
		synctest.Wait()
		<-time.After(8 * time.Millisecond)
		synctest.Wait()
		g.Close()
		if len(sent) != 2 || !sent[1].Full || len(sent[1].Data) >= GateBudget {
			t.Fatalf("expected two compact full frames, got %d frames", len(sent))
		}
		actual, expected := vt.NewEmulator(40, 2), vt.NewEmulator(40, 2)
		defer actual.Close()
		defer expected.Close()
		_, _ = actual.Write(gateBytes(t, sent))
		_, _ = expected.Write([]byte(reference.String()))
		if actual.Render() != expected.Render() || actual.CursorPosition() != expected.CursorPosition() {
			t.Fatalf("screen or cursor diverged\ngot:  %q %v\nwant: %q %v", actual.Render(), actual.CursorPosition(), expected.Render(), expected.CursorPosition())
		}
	})
}

func TestFrameGateBoundsBacklogWithoutRedraw(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const chunks = 160
		const chunkSize = 4 << 10
		release, produced := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		var sent []host.Frame
		g := &FrameGate{minGap: 8 * time.Millisecond, send: func(f host.Frame) {
			sent = append(sent, f)
			if f.Full {
				<-release
			}
		}}
		g.Put(gateFrame("full", true))
		go func() {
			defer close(produced)
			for i := range chunks {
				g.Put(gateFrame(strings.Repeat(string(rune('a'+i%26)), chunkSize), false))
			}
		}()
		synctest.Wait()
		select {
		case <-produced:
			t.Fatal("the producer exceeded the backlog budget without backpressure")
		default:
		}
		waiting := g.pending.size()
		if waiting < ReplayLimit || waiting > ReplayLimit+base64.StdEncoding.EncodedLen(chunkSize) {
			t.Fatalf("queued bytes = %d, want the backlog cap plus at most one chunk", waiting)
		}
		unblock()
		<-produced
		g.Close()
		var expected strings.Builder
		expected.WriteString("full")
		for i := range chunks {
			expected.WriteString(strings.Repeat(string(rune('a'+i%26)), chunkSize))
		}
		if actual := gateBytes(t, sent); string(actual) != expected.String() {
			t.Fatalf("byte stream diverged after backpressure, got %d bytes, want %d", len(actual), expected.Len())
		}
	})
}

func TestFrameGateMergesEveryByteBoundary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const stream = "\u754c\U0001f680\x1b[1;38;5;42m\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\\x1b[0m"
		var sent []host.Frame
		g := &FrameGate{minGap: 8 * time.Millisecond, send: func(f host.Frame) { sent = append(sent, f) }}
		g.Put(gateFrame("full", true))
		for i := 0; i < len(stream); i++ {
			f := gateFrame(stream[i:i+1], false)
			f.Width += i
			g.Put(f)
		}
		<-time.After(8 * time.Millisecond)
		synctest.Wait()
		g.Close()
		if len(sent) != 2 || sent[1].Full || sent[1].Width != 40+len(stream)-1 {
			t.Fatalf("expected one merged diff with the latest width, got %v", sent)
		}
		if got := gateBytes(t, sent[1:]); !bytes.Equal(got, []byte(stream)) {
			t.Fatalf("joined VT bytes = %q, want %q", got, stream)
		}
	})
}

func TestFrameGateDiscardReleasesBackpressuredProducer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release, produced, discarded := make(chan struct{}), make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		var sent int
		g := &FrameGate{send: func(host.Frame) {
			sent++
			if sent == 1 {
				<-release
			}
		}}
		g.Put(gateFrame("first", true))
		g.Put(gateFrame(strings.Repeat("X", ReplayLimit), false))
		go func() {
			g.Put(gateFrame("waiting for room", false))
			close(produced)
		}()
		synctest.Wait()
		if g.space == nil {
			t.Fatal("producer was not waiting for room")
		}
		go func() {
			g.Discard()
			close(discarded)
		}()
		synctest.Wait()
		select {
		case <-produced:
		default:
			t.Error("discard did not release the waiting producer")
		}
		unblock()
		<-discarded
		if sent != 1 {
			t.Fatalf("discard sent %d frames, want only the in-flight frame", sent)
		}
	})
}

func TestFrameGateCloseWaitsForRedrawBeforePaneRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		g := &FrameGate{send: func(host.Frame) {}, refresh: func() {
			close(started)
			<-release
		}}
		g.Put(gateFrame("screen", true))
		synctest.Wait()
		g.Put(gateFrame(strings.Repeat("X", GateBudget), false))
		synctest.Wait()
		if g.pending == nil || g.pending.size() != base64.StdEncoding.EncodedLen(GateBudget) {
			t.Fatal("expected the diff to be waiting behind the pacing timer")
		}
		select {
		case <-started:
		default:
			t.Fatal("redraw did not start")
		}
		go func() {
			g.Close() // controlLoop calls letGo, which restores the pane's size, after close returns.
			close(closed)
		}()
		synctest.Wait()
		select {
		case <-closed:
			t.Error("close returned while the redraw could still resize the pane")
		default:
		}
		unblock()
		<-closed
	})
}
