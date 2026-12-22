package voice

import (
	"encoding/binary"
	"math"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/voice/voicetest"
)

// The speech the adapter hears is where the script's sentences are, to a frame or two, in recording samples, wherever
// the audio starts and however it is cut into frames.
func TestTranscriptionVADFindsTheSentences(t *testing.T) {
	pcm := voicetest.PCM(voicetest.Script{Sentences: trScript}, trScriptLength)
	var v trVAD
	at := int64(0)
	for off := 0; off < len(pcm); {
		n := min(3000+off%7*2, len(pcm)-off) // frames of uneven length
		v.add(at, pcm[off:off+n])
		at += int64(n / 2)
		off += n
	}
	spans := v.speech(0, at)
	if len(spans) != len(trScript) {
		t.Fatalf("spans %v", spans)
	}
	for i, s := range spans {
		l := trScript[i]
		if math.Abs(trSeconds(s[0])-l.Start) > 0.05 || math.Abs(trSeconds(s[1])-l.End) > 0.1 {
			t.Errorf("span %d %.2f-%.2f, said %.1f-%.1f", i, trSeconds(s[0]), trSeconds(s[1]), l.Start, l.End)
		}
	}
	if q := v.quiet(at); trSeconds(q) < 1.9 {
		t.Errorf("quiet %.2f", trSeconds(q))
	}
	if got := v.silenceAfter(trSamples(4e9), trSamples(5e8), at); math.Abs(trSeconds(got)-5.6) > 0.1 {
		t.Errorf("silence after 4 s at %.2f", trSeconds(got))
	}
	if got := v.speechIn(0, trSamples(6e9)); math.Abs(got-(2.5+1.8)) > 0.2 {
		t.Errorf("speech in the first 6 s: %.2f", got)
	}
	v.prune(trSamples(10e9))
	if len(v.speech(0, at)) != 3 {
		t.Errorf("pruned %v", v.speech(0, at))
	}
}

// Silence and a quiet room are no speech; a steady noise louder than a voice stops counting once the floor knows it;
// a jump in the audio ends the speech before it.
func TestTranscriptionVADFloorAndJumps(t *testing.T) {
	var v trVAD
	v.add(0, make([]byte, 2*trRate*3))
	if len(v.speech(0, 3*trRate)) != 0 || v.quiet(3*trRate) != 3*trRate {
		t.Fatalf("silence: %v", v.speech(0, 3*trRate))
	}
	noise := make([]byte, 2*trRate*10)
	for k := 0; k < len(noise)/2; k++ {
		binary.LittleEndian.PutUint16(noise[2*k:], uint16(int16(600*(1-2*(k%2)))))
	}
	var w trVAD
	w.add(0, noise)
	spans := w.speech(0, 10*trRate)
	if len(spans) != 1 || trSeconds(spans[0][1]) > 6.5 {
		t.Errorf("steady noise: %v", spans)
	}
	pcm := voicetest.PCM(voicetest.Script{Sentences: trScript[:1]}, 3)
	var x trVAD
	x.add(0, pcm[:2*trRate*2])        // half the sentence
	x.add(5*trRate, pcm[2*trRate*2:]) // the rest comes after a hole
	if s := x.speech(0, 6*trRate); len(s) != 2 || s[0][1] > 2*trRate {
		t.Errorf("jump: %v", s)
	}
}

func TestNoiseFloorEpochZeroBackwardAndNegative(t *testing.T) {
	t.Run("epoch_zero_recorded_for_vad_starting_at_sample_zero", func(t *testing.T) {
		var f noiseFloor
		for s := int64(0); s < floorSeconds; s++ {
			got := f.add(time.Unix(s, 0), 360000)
			if s < floorSeconds-1 && got != 0 {
				t.Fatalf("second %d: floor = %v, want 0 before %d seconds observed", s, got, floorSeconds)
			}
			if s == floorSeconds-1 && got != 360000 {
				t.Fatalf("second %d: floor = %v, want 360000 (second 0 must be recorded)", s, got)
			}
		}

		noise := make([]byte, 2*trRate*10)
		for k := 0; k < len(noise)/2; k++ {
			binary.LittleEndian.PutUint16(noise[2*k:], uint16(int16(600*(1-2*(k%2)))))
		}
		var v trVAD
		v.add(0, noise)
		spans := v.speech(0, 10*trRate)
		if len(spans) != 1 {
			t.Fatalf("expected 1 initial noise span, got %v", spans)
		}
		if endSec := trSeconds(spans[0][1]); endSec > 5.05 {
			t.Fatalf("steady noise stayed marked as speech until %.2fs, want <= 5.05s", endSec)
		}
	})

	t.Run("backward_clock_jump_does_not_reuse_future_slots", func(t *testing.T) {
		var f noiseFloor
		for s := int64(200); s < 200+floorSeconds; s++ {
			f.add(time.Unix(s, 0), 500000)
		}
		// Step backward 100 seconds (e.g., NTP adjustment or backward seek).
		for off := int64(0); off < floorSeconds-1; off++ {
			if got := f.add(time.Unix(100+off, 0), 100000); got != 0 {
				t.Fatalf("after backward jump +%ds: floor = %v, want 0 until %d fresh seconds arrive", off, got, floorSeconds)
			}
		}
		if got := f.add(time.Unix(100+floorSeconds-1, 0), 100000); got != 100000 {
			t.Fatalf("after %d fresh seconds post-jump: floor = %v, want 100000", floorSeconds, got)
		}
	})

	t.Run("negative_unix_timestamps_do_not_panic", func(t *testing.T) {
		var f noiseFloor
		for s := int64(-10); s < -10+floorSeconds; s++ {
			got := f.add(time.Unix(s, 0), 250000)
			if s < -10+floorSeconds-1 && got != 0 {
				t.Fatalf("second %d: floor = %v, want 0", s, got)
			}
			if s == -10+floorSeconds-1 && got != 250000 {
				t.Fatalf("second %d: floor = %v, want 250000", s, got)
			}
		}
		// Zero time.Time has a large negative Unix second and must not panic.
		var zero noiseFloor
		if got := zero.add(time.Time{}, 100000); got != 0 {
			t.Fatalf("zero time first frame: floor = %v, want 0", got)
		}
	})
}
