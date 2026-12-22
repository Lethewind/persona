package voice

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func drainOutFrames(ch chan outFrame) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// When c.out is full, onTTSFrame must not hold c.mu while backpressured, and cancelling the turn
// (e.g. app interrupt) must immediately unblock onTTSFrame even while c.ctx is still live.
func TestTTSBackpressureAllowsInterruptWithoutHoldingMutex(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		pl := New(Config{}, "http://127.0.0.1:1", "t", log.New(io.Discard, "", 0))
		bridge := newTTSBridge(ttsBridgeConfig{outputRate: 24000})
		c := &conversation{
			pl:      pl,
			ctx:     ctx,
			cancel:  cancel,
			out:     make(chan outFrame, 2),
			version: 2,
			outRate: 24000,
			tts:     bridge,
			pending: map[string]*time.Timer{},
		}

		c.mu.Lock()
		c.feedTTSLocked(event{kind: evAssistant, text: "hi"})
		gen := c.ttsLastGen
		c.mu.Unlock()

		// Open the reply (occupies slot 1 of c.out) and fill slot 2 so c.out is full.
		c.onTTSStart(gen)
		c.out <- outFrame{text: []byte(`{"type":"pad"}`)}

		frameDone := make(chan struct{})
		go func() {
			defer close(frameDone)
			c.onTTSFrame(gen, taggedPCM(480, 7))
		}()
		defer func() {
			cancel()
			drainOutFrames(c.out)
			<-frameDone
			bridge.Close()
		}()

		synctest.Wait()

		if !c.mu.TryLock() {
			t.Fatal("onTTSFrame held c.mu while backpressured on full c.out")
		}
		c.cancelTTSLocked(false)
		c.mu.Unlock()

		select {
		case <-frameDone:
		case <-time.After(time.Second):
			t.Fatal("onTTSFrame remained blocked on full c.out after turn cancellation")
		}
	})
}

// Calling c.shutdown() while c.ctx is still live (as converse()'s defer and Plugin.endOpenCalls() do)
// must not deadlock when the TTS bridge worker is blocked in onTTSFrame on a full c.out.
func TestTTSBackpressureShutdownDoesNotDeadlock(t *testing.T) {
	ttsSrv := newMockTTSServer(t, `{"voices":["af_heart"],"default":"af_heart"}`, func(w http.ResponseWriter, _ *http.Request, _ ttsSpeechRequest) {
		w.Header().Set("Content-Type", "audio/pcm")
		w.Header().Set("X-Audio-Sample-Rate", "24000")
		// 40 frames (800 ms) of 24 kHz PCM so the bridge immediately hits backpressure on a 2-slot c.out.
		_, _ = w.Write(taggedPCM(480*40, 1234))
	})

	ctx, cancel := context.WithCancel(context.Background())
	pl := New(Config{
		TTSURL:          ttsSrv.srv.URL,
		TTSModel:        "kokoro-test",
		TTSDefaultVoice: "af_heart",
		TTSKey:          "sk-test",
	}, "http://127.0.0.1:1", "t", log.New(io.Discard, "", 0))
	c := &conversation{
		pl:      pl,
		ctx:     ctx,
		cancel:  cancel,
		out:     make(chan outFrame, 2),
		version: 1,
		outRate: 24000,
		pending: map[string]*time.Timer{},
	}
	c.tts = c.newCallTTSBridge(pl.cfg.TTS(), 24000)

	var calls atomic.Int32
	frame3Entered := make(chan struct{})
	origOnFrame := c.tts.onFrame
	c.tts.onFrame = func(gen uint64, pcm []byte) {
		if calls.Add(1) == 3 {
			close(frame3Entered)
		}
		origOnFrame(gen, pcm)
	}

	c.mu.Lock()
	c.feedTTSLocked(event{kind: evAssistant, text: "Hello world.", final: true})
	c.mu.Unlock()

	select {
	case <-frame3Entered:
	case <-time.After(3 * time.Second):
		cancel()
		drainOutFrames(c.out)
		c.shutdown()
		t.Fatal("TTS bridge did not reach third frame")
	}

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		c.shutdown()
	}()

	defer func() {
		cancel()
		drainOutFrames(c.out)
		<-shutdownDone
	}()

	select {
	case <-shutdownDone:
	case <-time.After(time.Second):
		t.Fatal("c.shutdown() deadlocked while TTS bridge was backpressured on full c.out")
	}
}

// When c.out is full on a non-TTS call, readUpstream handling evAudio must not hold c.mu while
// backpressured, and c.shutdown() with a live c.ctx must complete and unblock readUpstream.
func TestUpstreamAudioBackpressureShutdownDoesNotDeadlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		pl := New(Config{}, "http://127.0.0.1:1", "t", log.New(io.Discard, "", 0))
		up := &fakeLink{out: make(chan []byte, 4), closed: make(chan struct{})}
		c := &conversation{
			pl:         pl,
			ctx:        ctx,
			cancel:     cancel,
			out:        make(chan outFrame, 1),
			w:          liveWire{},
			up:         up,
			gen:        1,
			version:    1,
			outRate:    24000,
			reconnects: maxReconnects,
			pending:    map[string]*time.Timer{},
		}
		// Fill c.out so the incoming evAudio frame hits backpressure.
		c.out <- outFrame{text: []byte(`{"type":"pad"}`)}

		raw, err := json.Marshal(audioDelta(taggedPCM(480, 9)))
		if err != nil {
			t.Fatal(err)
		}
		up.out <- raw

		readerDone := make(chan struct{})
		go func() {
			defer close(readerDone)
			c.readUpstream(up, 1)
		}()
		defer func() {
			cancel()
			drainOutFrames(c.out)
			<-readerDone
		}()

		synctest.Wait()

		if !c.mu.TryLock() {
			t.Fatal("readUpstream held c.mu while backpressured on full c.out")
		}
		c.mu.Unlock()

		c.shutdown()

		select {
		case <-readerDone:
		case <-time.After(time.Second):
			t.Fatal("readUpstream remained blocked on full c.out after c.shutdown()")
		}
	})
}
