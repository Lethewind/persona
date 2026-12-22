package volc

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/volc/volctest"
)

// speakerTimes shortens the waits of a job with speakers for a test (on top of fast).
func speakerTimes(t *testing.T) {
	t.Helper()
	fast(t)
	old := []time.Duration{replayWindow, replayWindowMost, speakerGap, speakerProbe, speakerFinalWait, speakerFinalMost, answerWait, speakerRing}
	t.Cleanup(func() {
		replayWindow, replayWindowMost, speakerGap, speakerProbe = old[0], old[1], old[2], old[3]
		speakerFinalWait, speakerFinalMost, answerWait, speakerRing = old[4], old[5], old[6], old[7]
	})
	speakerFinalWait, speakerFinalMost = 3*time.Second, 5*time.Second
}

// speakerJob starts a replay job asking for speakers at at, sent at speed; the plugin and the ready frame.
func speakerJob(t *testing.T, form settingsForm, at, speed float64) (*manager, *Plugin, wire.TranscriptionFrame) {
	t.Helper()
	pl := testPlugin(t, form, "k")
	m := dialJob(t, pl)
	m.send(wire.TranscriptionFrame{Type: wire.TFStart, Mode: "replay", Speed: speed, At: wire.F(at), Speakers: true})
	_, ready := m.until(wire.TFReady)
	return m, pl, ready
}

// finish ends the job: its frames up to done.
func (m *manager) finish() []wire.TranscriptionFrame {
	m.t.Helper()
	m.send(wire.TranscriptionFrame{Type: wire.TFEnd})
	got, _ := m.until(wire.TFDone)
	return got
}

// eventually waits for cond, failing after 10 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	timeout := time.After(10 * time.Second)
	for !cond() {
		select {
		case <-tick.C:
		case <-timeout:
			t.Fatalf("%s: not within 10 s", what)
		}
	}
}

func windowsOf(fs []wire.TranscriptionFrame) []wire.TranscriptionFrame {
	return slices.DeleteFunc(slices.Clone(fs), func(f wire.TranscriptionFrame) bool { return f.Type != wire.TFWindow })
}

func speakersOf(fs []wire.TranscriptionFrame) []string {
	var out []string
	for _, f := range sentencesOf(fs) {
		out = append(out, f.Speaker)
	}
	return out
}

// tiled: the windows cover from to to, each starting where the one before ended, and every sentence comes before
// the window it starts in.
func tiled(t *testing.T, got []wire.TranscriptionFrame, from, to float64) {
	t.Helper()
	w := windowsOf(got)
	if len(w) == 0 || !near(*w[0].From, from) || !near(*w[len(w)-1].To, to) {
		t.Fatalf("windows %s, want %.1f–%.1f", frameList(w), from, to)
	}
	for i := 1; i < len(w); i++ {
		if !near(*w[i].From, *w[i-1].To) {
			t.Errorf("window %d does not start where %d ended: %s", i, i-1, frameList(w))
		}
	}
	for i, f := range got {
		if f.Type != wire.TFSentence {
			continue
		}
		k := slices.IndexFunc(got[i:], func(f wire.TranscriptionFrame) bool { return f.Type == wire.TFWindow })
		if k < 0 {
			t.Errorf("sentence %s has no window after it", frameList(got[i:i+1]))
			continue
		}
		if win := got[i+k]; *f.Start < *win.From-0.05 || *f.Start >= *win.To+0.05 {
			t.Errorf("sentence %s goes out before window %s", frameList(got[i:i+1]), frameList([]wire.TranscriptionFrame{win}))
		}
	}
}

func TestSpeakerJob(t *testing.T) {
	speakerTimes(t)
	replayWindow = 3 * time.Second // a window every 3 s of sentences
	fv := fake(t)
	fv.Set(func(s *volctest.Script) { s.Voices = map[int]string{1: "0", 2: "1", 3: "0", 4: "1"} })
	m, _, ready := speakerJob(t, settingsForm{}, 10, 1000)
	if !slices.Equal(ready.Features, []string{"replay", "exact_times", "speakers"}) {
		t.Errorf("ready %v", ready.Features)
	}
	m.audio(volctest.PCM(line(1, 1.0, 0.6), line(2, 1.2, 0.6), line(3, 1.0, 0.6), line(4, 1.0, 0.8)))
	got := m.finish()
	if want := []string{volctest.Sentence(1), volctest.Sentence(2), volctest.Sentence(3), volctest.Sentence(4)}; !slices.Equal(texts(got), want) {
		t.Fatalf("sentences %s", frameList(got))
	}
	if want := []string{"1:0", "1:1", "1:0", "1:1"}; !slices.Equal(speakersOf(got), want) {
		t.Errorf("speakers %v, want %v", speakersOf(got), want)
	}
	s := sentencesOf(got)
	for i, want := range [][2]float64{{10, 11}, {11.6, 12.8}, {13.4, 14.4}, {15, 16}} {
		if !near(*s[i].Start, want[0]) || !near(*s[i].End, want[1]) {
			t.Errorf("sentence %d at %.2f–%.2f, want %.1f–%.1f", i+1, *s[i].Start, *s[i].End, want[0], want[1])
		}
	}
	tiled(t, got, 10, 16.8)
	if w := windowsOf(got); len(w) != 2 || w[0].Kept || w[1].Kept || !near(*w[0].To, 14.4) {
		t.Errorf("windows %s: one closes once the sentences span 3 s, the last at the end", frameList(w))
	}
	if fv.Count() != 1 {
		t.Errorf("%d sessions, want one for the whole recording", fv.Count())
	}
	r := fv.Session(0).Request.Request
	if fv.Session(0).Endpoint != endpointReplay || !r.EnableSpeakerInfo || r.SSDVersion != "200" || r.ResultType != "single" || !r.ShowUtterances {
		t.Errorf("the request: %s %+v", fv.Session(0).Endpoint, r)
	}
}

// Speakers need the job to ask and a 2.0 model; /info says which.
func TestSpeakerJobNeedsTheModel(t *testing.T) {
	speakerTimes(t)
	info := func(form settingsForm) []string {
		srv := httptest.NewServer(testPlugin(t, form, "k").Handler())
		defer srv.Close()
		res, err := http.Get(srv.URL + "/transcription/volc/info")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var v wire.TranscriptionInfo
		_ = json.NewDecoder(res.Body).Decode(&v)
		return v.Features
	}
	old := settingsForm{Advanced: advancedSettings{ASRModel: "volc.bigasr.sauc.duration"}}
	if !slices.Contains(info(settingsForm{}), "speakers") || slices.Contains(info(old), "speakers") {
		t.Errorf("info: 2.0 %v, 1.0 %v", info(settingsForm{}), info(old))
	}
	fv := fake(t)
	m, _, ready := speakerJob(t, old, 0, 1000)
	if slices.Contains(ready.Features, "speakers") {
		t.Errorf("ready with 1.0: %v", ready.Features)
	}
	m.audio(volctest.PCM(line(1, 1.0, 0.8)))
	got := m.finish()
	if r := fv.Session(0).Request.Request; r.EnableSpeakerInfo || r.SSDVersion != "" || speakersOf(got)[0] != "" {
		t.Errorf("1.0: request %+v, frames %s", r, frameList(got))
	}
}

// A hole does not end the session: it goes on after a moment of silence, its times still the recording's.
func TestSpeakerJobHole(t *testing.T) {
	speakerTimes(t)
	fv := fake(t)
	// The service's 8 s without a packet, scaled to the speed: a session that waited out the hole would end.
	fv.Set(func(s *volctest.Script) { s.Voices, s.PacketWait = map[int]string{1: "0", 2: "1"}, time.Second })
	m, _, _ := speakerJob(t, settingsForm{}, 0, 20)
	m.audio(volctest.PCM(line(1, 1.0, 0.6)))
	m.send(wire.TranscriptionFrame{Type: wire.TFSeek, At: wire.F(60.0)})
	m.audio(volctest.PCM(line(2, 1.0, 0.8)))
	got := m.finish()
	if fv.Count() != 1 || fv.Session(0).TimedOut {
		t.Fatalf("%d sessions (timed out: %v), want one across the hole", fv.Count(), fv.Count() > 0 && fv.Session(0).TimedOut)
	}
	s := sentencesOf(got)
	if len(s) != 2 || !near(*s[1].Start, 60) || !near(*s[1].End, 61) || !slices.Equal(speakersOf(got), []string{"1:0", "1:1"}) {
		t.Fatalf("sentences %s", frameList(got))
	}
	if heard, want := len(fv.Session(0).Audio), int(secToBytes(1.6+holePad+1.8)); heard < want-2 || heard > want+bytesPerSec/5 {
		t.Errorf("the session heard %d bytes, want the audio and %.0f s of silence: %d", heard, holePad, want)
	}
	tiled(t, got, 0, 61.8)
	if w := windowsOf(got); len(w) != 3 || !near(*w[1].From, 1) || !near(*w[1].To, 60) || w[1].Kept {
		t.Errorf("windows %s: the stretch without a sentence is one of its own", frameList(w))
	}
}

// A drop: the next session starts where the last sentence ended, with ids of its own; no sentence is lost or doubled
// and the windows still tile.
func TestSpeakerJobDrop(t *testing.T) {
	speakerTimes(t)
	fv := fake(t)
	fv.Set(func(s *volctest.Script) {
		s.Voices = map[int]string{1: "0", 2: "1", 3: "0"}
		s.DropN, s.DropAfter = 1, 12 // the first session's socket closes 2.4 s in: after sentence 1, during sentence 2
	})
	m, _, _ := speakerJob(t, settingsForm{}, 0, 1000)
	m.audio(volctest.PCM(line(1, 1.0, 0.6), line(2, 1.0, 0.6), line(3, 1.0, 0.8)))
	got := m.finish()
	if want := []string{volctest.Sentence(1), volctest.Sentence(2), volctest.Sentence(3)}; !slices.Equal(texts(got), want) {
		t.Fatalf("sentences %s", frameList(got))
	}
	if want := []string{"1:0", "2:1", "2:0"}; !slices.Equal(speakersOf(got), want) {
		t.Errorf("speakers %v, want %v", speakersOf(got), want)
	}
	if s := sentencesOf(got); !near(*s[1].Start, 1.6) || !near(*s[2].Start, 3.2) {
		t.Errorf("times after the drop: %s", frameList(s))
	}
	tiled(t, got, 0, 5)
	if w := windowsOf(got); len(w) != 2 || !near(*w[0].To, 1) {
		t.Errorf("windows %s: the first ends where the next session starts", frameList(w))
	}
	last := float64(lastPacketMS) / 1000 // the last packet's silence
	if fv.Count() != 2 || !near(bytesToSec(int64(len(fv.Session(1).Audio))), 4+last) || !fv.Session(1).Request.Request.EnableSpeakerInfo {
		t.Errorf("%d sessions; the second heard %.1f s", fv.Count(), bytesToSec(int64(len(fv.Session(1).Audio))))
	}
}

// A request the service refuses is asked again without ssd_version, then without speakers; a busy service is not a
// refusal of what was asked.
func TestSpeakerJobRefusals(t *testing.T) {
	for _, test := range []struct {
		name     string
		code     uint32
		msg      string
		only     string
		sessions int
		labels   bool
		ssdAgain bool // the second request still has ssd_version
	}{
		{name: "ssd_version", code: 45000001, msg: "unsupported parameter ssd_version", only: "ssd_version", sessions: 2, labels: true},
		{name: "speakers", code: 45000001, msg: "speaker separation is not granted for this resource id", only: "enable_speaker_info", sessions: 3},
		{name: "busy", code: 55000031, msg: "quota exceeded", only: "ssd_version", sessions: 3, ssdAgain: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			speakerTimes(t)
			fv := fake(t)
			fv.Set(func(s *volctest.Script) {
				s.Voices = map[int]string{1: "0", 2: "1"}
				s.RefuseRequest, s.RefuseMessage, s.RefuseOnly = test.code, test.msg, test.only
			})
			m, pl, _ := speakerJob(t, settingsForm{}, 0, 1000)
			m.audio(volctest.PCM(line(1, 1.0, 0.6), line(2, 1.0, 0.8)))
			got := m.finish()
			if !slices.Equal(texts(got), []string{volctest.Sentence(1), volctest.Sentence(2)}) {
				t.Fatalf("sentences %s", frameList(got))
			}
			if labelled := speakersOf(got)[0] != ""; fv.Count() != test.sessions || labelled != test.labels {
				t.Errorf("%d sessions, speakers %v", fv.Count(), speakersOf(got))
			}
			if r := fv.Session(1).Request.Request; (r.SSDVersion != "") != test.ssdAgain || !r.EnableSpeakerInfo {
				t.Errorf("the second request %+v", r)
			}
			if asr, _ := pl.board.get(); asr != nil && !asr.OK {
				t.Errorf("the page says recognition fails: %+v", asr)
			}
			tiled(t, got, 0, 3.4)
		})
	}
}

// Sessions with speakers that fail before any progress: the job goes on in windows without them.
func TestSpeakerJobDowngrades(t *testing.T) {
	speakerTimes(t)
	fv := fake(t)
	fv.Set(func(s *volctest.Script) { s.DropN, s.DropAfter = 2, 1 })
	m, _, _ := speakerJob(t, settingsForm{}, 0, 1000)
	m.audio(volctest.PCM(line(1, 1.0, 0.6), line(2, 1.0, 0.8)))
	got := m.finish()
	if !slices.Equal(texts(got), []string{volctest.Sentence(1), volctest.Sentence(2)}) || !slices.Equal(speakersOf(got), []string{"", ""}) {
		t.Fatalf("sentences %s", frameList(got))
	}
	if fv.Count() != 3 || fv.Session(2).Request.Request.EnableSpeakerInfo {
		t.Errorf("%d sessions; the last request %+v", fv.Count(), fv.Session(2).Request.Request)
	}
	tiled(t, got, 0, 3.4)
}

// No sentence for longer than speakerGap where the transcript of record has text: that stretch is a window of its
// own, kept, so the live text stays.
func TestSpeakerJobKeepsLiveTextWhereItHeardNothing(t *testing.T) {
	speakerTimes(t)
	fv := fake(t)
	fv.Set(func(s *volctest.Script) { s.Voices = map[int]string{1: "0", 2: "1"} })
	m, _, _ := speakerJob(t, settingsForm{}, 0, 1000)
	m.send(wire.TranscriptionFrame{Type: wire.TFReference, From: wire.F(5.0), To: wire.F(35.0),
		Text: wire.F("live captions for a stretch the final pass heard nothing in")})
	m.audio(volctest.PCM(line(1, 1.0, 40.0), line(2, 1.0, 1.0)))
	got := m.finish()
	tiled(t, got, 0, 43)
	w := windowsOf(got)
	if len(w) != 3 || w[0].Kept || !w[1].Kept || w[2].Kept || !near(*w[1].From, 1) || !near(*w[1].To, 41) {
		t.Errorf("windows %s", frameList(w))
	}
}

// No sentence in the first minutes where the transcript of record has text: the audio again, in windows without
// speakers.
func TestSpeakerJobProbe(t *testing.T) {
	speakerTimes(t)
	speakerProbe = 2 * time.Second
	fv := fake(t)
	fv.Set(func(s *volctest.Script) { s.Quiet = true })
	m, _, _ := speakerJob(t, settingsForm{}, 0, 1000)
	m.send(wire.TranscriptionFrame{Type: wire.TFReference, From: wire.F(0.0), To: wire.F(4.0), Text: wire.F("what the live pass heard")})
	m.audio(volctest.PCM(line(1, 1.0, 0.6), line(2, 1.0, 0.6), line(3, 1.0, 0.8)))
	eventually(t, "a second session", func() bool { return fv.Count() >= 2 })
	got := m.finish()
	if !slices.Equal(texts(got), []string{volctest.Sentence(1), volctest.Sentence(2), volctest.Sentence(3)}) || speakersOf(got)[0] != "" {
		t.Fatalf("sentences %s", frameList(got))
	}
	if s := fv.Session(1); s.Request.Request.EnableSpeakerInfo || !near(bytesToSec(int64(len(s.Audio))), 5+float64(lastPacketMS)/1000) {
		t.Errorf("the second session %+v heard %.1f s", s.Request.Request, bytesToSec(int64(len(s.Audio))))
	}
	tiled(t, got, 0, 5)
}

// The start of the audio a dropped session would start again from has left the buffer: the job ends (the manager
// tries again from its last window) rather than clip it.
func TestSpeakerJobRestartNotHeld(t *testing.T) {
	speakerTimes(t)
	speakerRing = 2 * time.Second
	fv := fake(t)
	fv.Set(func(s *volctest.Script) { s.DropN, s.DropAfter = 1, 30 }) // 6 s in, long after sentence 1
	m, _, _ := speakerJob(t, settingsForm{}, 0, 1000)
	m.audio(volctest.PCM(line(1, 1.0, 1.0)))
	got, first := m.until(wire.TFSentence)
	m.audio(make([]byte, secToBytes(8)))
	more, last := m.until(wire.TFError)
	got = append(append(got, first), more...)
	if !last.Fatal || last.Code != wire.TEUpstreamFailed {
		t.Errorf("error %s", frameList([]wire.TranscriptionFrame{last}))
	}
	if w := windowsOf(got); len(w) != 1 || !near(*w[0].To, 1) || len(sentencesOf(got)) != 1 {
		t.Errorf("before the error: %s", frameList(got))
	}
}

// Results recorded in the shape the service documents: incremental (single), repeated (full), ids as numbers and a
// sentence without one.
func TestSpeakerJobRecordedAnswers(t *testing.T) {
	want := []struct {
		start, end float64
		text       string
		speaker    string
	}{
		{100.3, 102.1, "Shall we start with the budget?", "1:0"},
		{102.4, 103.9, "Yes, the numbers came in this morning.", "1:1"},
		{104.2, 105, "Good, go ahead.", "1:0"},
		{105.3, 106.8, "Travel is down by a third.", "1:1"},
	}
	for _, name := range []string{"single", "full", "numbers"} {
		t.Run(name, func(t *testing.T) {
			speakerTimes(t)
			raw, err := os.ReadFile("testdata/speakers/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var fx struct {
				Answers []json.RawMessage `json:"answers"`
			}
			if err := json.Unmarshal(raw, &fx); err != nil {
				t.Fatal(err)
			}
			fv := fake(t)
			fv.Set(func(s *volctest.Script) { s.Answers = fx.Answers })
			m, _, _ := speakerJob(t, settingsForm{}, 100, 1000)
			m.audio(make([]byte, secToBytes(8)))
			got := m.finish()
			s := sentencesOf(got)
			if len(s) != len(want) {
				t.Fatalf("sentences %s", frameList(got))
			}
			for i, w := range want {
				if name == "numbers" && i == 2 {
					w.speaker = ""
				}
				if *s[i].Text != w.text || !near(*s[i].Start, w.start) || !near(*s[i].End, w.end) || s[i].Speaker != w.speaker {
					t.Errorf("sentence %d %s, want %+v", i+1, frameList(s[i:i+1]), w)
				}
			}
			tiled(t, got, 100, 108)
		})
	}
}

func TestRefusedAsk(t *testing.T) {
	for _, test := range []struct {
		err  error
		want bool
	}{
		{&failure{service: "asr", kind: failFailed, code: 45000001, request: true}, true},
		{&failure{service: "asr", kind: failNotEnabled, code: 45000030, request: true}, true},
		{&failure{service: "asr", kind: failBusy, code: 55000031, request: true}, false},
		{&failure{service: "asr", kind: failFailed, code: 55001010, request: true}, false},
		{&failure{service: "asr", kind: failFailed, code: 45000001}, false}, // mid-session, not an answer to the request
		{&failure{service: "asr", kind: failNetwork, request: true}, false},
		{errors.New("other"), false},
	} {
		if got := refusedAsk(test.err); got != test.want {
			t.Errorf("refusedAsk(%v) = %v", test.err, got)
		}
	}
	if classify(0, 45000001, "enable_speaker_info: speaker separation unavailable") != failVoice ||
		classifyASR(0, 45000001, "enable_speaker_info: speaker separation unavailable") != failFailed {
		t.Error("a recognition refusal naming a speaker reads as a synthesis voice")
	}
}

// A session that is sent audio and answers nothing for answerWait is dropped; with no progress again, the job goes on
// in windows without speakers.
func TestSpeakerJobStopsAnswering(t *testing.T) {
	speakerTimes(t)
	answerWait = 300 * time.Millisecond
	fv := fake(t)
	fv.Set(func(s *volctest.Script) { s.Quiet = true }) // no answer before the last packet
	m, _, _ := speakerJob(t, settingsForm{}, 0, 1000)
	m.audio(volctest.PCM(line(1, 1.0, 0.6), line(2, 1.0, 0.8)))
	eventually(t, "a session without speakers", func() bool {
		return fv.Count() >= 3 && !fv.Session(fv.Count()-1).Request.Request.EnableSpeakerInfo
	})
	got := m.finish()
	if !slices.Equal(texts(got), []string{volctest.Sentence(1), volctest.Sentence(2)}) || speakersOf(got)[0] != "" {
		t.Fatalf("sentences %s", frameList(got))
	}
	tiled(t, got, 0, 3.4)
}

// Even after TFEnd bounds the active speaker session and clears j.cur, speakerProbe must still fire
// while audio is being pumped, switching to a bounded non-speaker window so the job finishes cleanly.
func TestSpeakerJobProbeAfterEnd(t *testing.T) {
	speakerTimes(t)
	speakerProbe = 1 * time.Second
	answerWait = time.Minute
	fv := fake(t)
	fv.Set(func(s *volctest.Script) { s.Quiet = true })
	m, _, _ := speakerJob(t, settingsForm{}, 0, 4)
	m.send(wire.TranscriptionFrame{Type: wire.TFReference, From: wire.F(0.0), To: wire.F(5.0), Text: wire.F("what the live pass heard")})
	m.audio(volctest.PCM(line(1, 1.0, 0.6), line(2, 1.0, 0.6), line(3, 1.0, 0.8)))
	got := m.finish()
	if !slices.Equal(texts(got), []string{volctest.Sentence(1), volctest.Sentence(2), volctest.Sentence(3)}) || speakersOf(got)[0] != "" {
		t.Fatalf("sentences %s", frameList(got))
	}
	if fv.Count() != 2 || fv.Session(1).Request.Request.EnableSpeakerInfo {
		t.Fatalf("sessions = %d, want 2 with non-speaker fallback", fv.Count())
	}
	tiled(t, got, 0, 5)
}

// Even after TFEnd bounds the active speaker session and clears j.cur, answerWait must still drop an
// unresponsive speaker session while audio is being pumped and downgrade to non-speaker windows.
func TestSpeakerJobStopsAnsweringAfterEnd(t *testing.T) {
	speakerTimes(t)
	answerWait = 150 * time.Millisecond
	speakerProbe = time.Hour
	fv := fake(t)
	fv.Set(func(s *volctest.Script) { s.Quiet = true })
	m, _, _ := speakerJob(t, settingsForm{}, 0, 4)
	m.audio(volctest.PCM(line(1, 1.0, 0.6), line(2, 1.0, 0.6), line(3, 1.0, 0.8)))
	got := m.finish()
	if !slices.Equal(texts(got), []string{volctest.Sentence(1), volctest.Sentence(2), volctest.Sentence(3)}) || speakersOf(got)[0] != "" {
		t.Fatalf("sentences %s", frameList(got))
	}
	if fv.Count() < 3 || fv.Session(fv.Count()-1).Request.Request.EnableSpeakerInfo {
		t.Fatalf("sessions = %d, want >= 3 ending with non-speaker fallback", fv.Count())
	}
	tiled(t, got, 0, 5)
}

// When a replay job started with speakers records a TFSeek hole at a non-packet-aligned offset
// and then falls back to a non-speaker session, pump must still jump the hole with holePad
// silence, preserve accurate utterance timestamps, and avoid emitting false behind warnings.
func TestSpeakerJobFallbackAcrossHole(t *testing.T) {
	for _, tc := range []struct {
		name      string
		speed     float64
		firstTail float64 // total span 0 length = 1.0 + firstTail
	}{
		{name: "burst", speed: 1000, firstTail: 0.6}, // single pump loop crosses the hole
		{name: "paced", speed: 5, firstTail: 0.0},    // pace stops at span 0 end (1.0s == paceAhead), next pump starts at hole
	} {
		t.Run(tc.name, func(t *testing.T) {
			speakerTimes(t)
			speakerProbe = 2 * time.Second // > span 0 length, so speakerProbe cannot trigger before TFSeek(60.1)
			answerWait = time.Minute
			fv := fake(t)
			fv.Set(func(s *volctest.Script) { s.Quiet = true })
			m, _, _ := speakerJob(t, settingsForm{}, 0, tc.speed)
			m.send(wire.TranscriptionFrame{Type: wire.TFReference, From: wire.F(0.0), To: wire.F(62.0), Text: wire.F("what the live pass heard")})
			m.audio(volctest.PCM(line(1, 1.0, tc.firstTail)))
			m.send(wire.TranscriptionFrame{Type: wire.TFSeek, At: wire.F(60.1)})
			m.audio(volctest.PCM(line(2, 1.0, 0.8)))
			eventually(t, "a non-speaker fallback session", func() bool {
				return fv.Count() >= 2 && !fv.Session(fv.Count()-1).Request.Request.EnableSpeakerInfo
			})
			got := m.finish()

			for _, f := range got {
				if f.Type == wire.TFWarning && f.Code == wire.TWBehind {
					t.Errorf("unexpected behind warning for seek hole: %s", frameList([]wire.TranscriptionFrame{f}))
				}
			}
			s := sentencesOf(got)
			if len(s) != 2 {
				t.Fatalf("sentences %s", frameList(got))
			}
			if !near(*s[0].Start, 0) || !near(*s[0].End, 1) {
				t.Errorf("sentence 1 at %.2f–%.2f, want 0.0–1.0", *s[0].Start, *s[0].End)
			}
			if !near(*s[1].Start, 60.1) || !near(*s[1].End, 61.1) {
				t.Errorf("sentence 2 at %.2f–%.2f, want 60.1–61.1", *s[1].Start, *s[1].End)
			}
			last := fv.Session(fv.Count() - 1)
			if last.Request.Request.EnableSpeakerInfo {
				t.Fatalf("expected non-speaker fallback session, got %+v", last.Request.Request)
			}
			wantDur := 1.0 + tc.firstTail + holePad + 1.8
			if heard, want := len(last.Audio), int(secToBytes(wantDur)); heard < want-2 || heard > want+bytesPerSec/5 {
				t.Errorf("fallback session heard %d bytes, want audio plus %.0f s holePad (%d bytes)", heard, holePad, want)
			}
		})
	}
}

// When a speaker replay job downgrades to non-speaker windows (via speakerProbe, retry exhaustion, or
// request refusal) with more than replayWindowMost of bounded or buffered audio, it must split the
// remainder into replayWindow windows rather than sending all audio to one oversized nostream session.
func TestSpeakerJobDowngradeSplitsIntoReplayWindows(t *testing.T) {
	checkWindows := func(t *testing.T, got []wire.TranscriptionFrame, wantTexts []string, wantEnd float64, wantMinWindows int, fv *volctest.Service) {
		t.Helper()
		if !slices.Equal(texts(got), wantTexts) {
			t.Fatalf("sentences %s, want %v", frameList(got), wantTexts)
		}
		for _, sp := range speakersOf(got) {
			if sp != "" {
				t.Fatalf("expected empty speakers after downgrade, got %v", speakersOf(got))
			}
		}
		tiled(t, got, 0, wantEnd)
		ws := windowsOf(got)
		if len(ws) < wantMinWindows {
			t.Fatalf("got %d windows (%s), want at least %d", len(ws), frameList(ws), wantMinWindows)
		}
		maxDur := replayWindowMost.Seconds() + 0.05
		for _, w := range ws {
			if dur := *w.To - *w.From; dur > maxDur {
				t.Errorf("window %.2f-%.2f spans %.2fs, exceeds replayWindowMost (%.2fs)", *w.From, *w.To, dur, replayWindowMost.Seconds())
			}
		}
		nonSpeaker := 0
		lastPad := float64(lastPacketMS) / 1000
		for i := range fv.Count() {
			s := fv.Session(i)
			if s.Request.Request.EnableSpeakerInfo {
				continue
			}
			nonSpeaker++
			if heard := bytesToSec(int64(len(s.Audio))); heard > maxDur+lastPad+0.25 {
				t.Errorf("non-speaker session %d heard %.2fs, exceeds replayWindowMost (%.2fs)", i+1, heard, replayWindowMost.Seconds())
			}
		}
		if nonSpeaker < wantMinWindows {
			t.Fatalf("got %d non-speaker sessions, want at least %d", nonSpeaker, wantMinWindows)
		}
	}

	sendBurst := func(t *testing.T, m *manager, pcm []byte) {
		t.Helper()
		if err := m.c.Write(context.Background(), websocket.MessageBinary, pcm); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("probe_after_end", func(t *testing.T) {
		speakerTimes(t)
		replayWindow = 2 * time.Second
		replayWindowMost = 2500 * time.Millisecond
		speakerProbe = 2 * time.Second
		answerWait = time.Minute
		fv := fake(t)
		fv.Set(func(s *volctest.Script) { s.Quiet = true })
		m, _, _ := speakerJob(t, settingsForm{}, 0, 4)
		m.send(wire.TranscriptionFrame{Type: wire.TFReference, From: wire.F(0.0), To: wire.F(5.8), Text: wire.F("what the live pass heard across the recording")})
		sendBurst(t, m, volctest.PCM(line(1, 1.0, 1.0), line(2, 1.0, 1.0), line(3, 1.0, 0.8)))
		got := m.finish()
		checkWindows(t, got, []string{volctest.Sentence(1), volctest.Sentence(2), volctest.Sentence(3)}, 5.8, 3, fv)
	})

	t.Run("retry_downgrade_after_end", func(t *testing.T) {
		speakerTimes(t)
		replayWindow = 2 * time.Second
		replayWindowMost = 2500 * time.Millisecond
		fv := fake(t)
		fv.Set(func(s *volctest.Script) { s.DropN, s.DropAfter = 2, 1 })
		m, _, _ := speakerJob(t, settingsForm{}, 0, 1000)
		sendBurst(t, m, volctest.PCM(line(1, 1.0, 1.0), line(2, 1.0, 1.0), line(3, 1.0, 0.8)))
		got := m.finish()
		checkWindows(t, got, []string{volctest.Sentence(1), volctest.Sentence(2), volctest.Sentence(3)}, 5.8, 3, fv)
	})

	t.Run("refusal_after_end", func(t *testing.T) {
		speakerTimes(t)
		replayWindow = 2 * time.Second
		replayWindowMost = 2500 * time.Millisecond
		fv := fake(t)
		fv.Set(func(s *volctest.Script) {
			s.RefuseRequest = 45000001
			s.RefuseMessage = "speaker separation is not granted for this resource id"
			s.RefuseOnly = "enable_speaker_info"
		})
		m, _, _ := speakerJob(t, settingsForm{}, 0, 1000)
		sendBurst(t, m, volctest.PCM(line(1, 1.0, 1.0), line(2, 1.0, 1.0), line(3, 1.0, 0.8)))
		got := m.finish()
		checkWindows(t, got, []string{volctest.Sentence(1), volctest.Sentence(2), volctest.Sentence(3)}, 5.8, 3, fv)
	})

	t.Run("buffered_before_end", func(t *testing.T) {
		speakerTimes(t)
		replayWindow = 2 * time.Second
		replayWindowMost = 2500 * time.Millisecond
		speakerProbe = 2 * time.Second
		answerWait = time.Minute
		fv := fake(t)
		fv.Set(func(s *volctest.Script) { s.Quiet = true })
		m, _, _ := speakerJob(t, settingsForm{}, 0, 4)
		m.send(wire.TranscriptionFrame{Type: wire.TFReference, From: wire.F(0.0), To: wire.F(6.2), Text: wire.F("what the live pass heard across the recording")})
		sendBurst(t, m, volctest.PCM(line(1, 1.0, 1.0), line(2, 1.0, 1.0), line(3, 0.8, 0.2)))
		eventually(t, "a non-speaker fallback session", func() bool {
			return fv.Count() >= 2 && !fv.Session(fv.Count()-1).Request.Request.EnableSpeakerInfo
		})
		sendBurst(t, m, volctest.PCM(line(4, 0.8, 0.4)))
		got := m.finish()
		checkWindows(t, got, []string{volctest.Sentence(1), volctest.Sentence(2), volctest.Sentence(3), volctest.Sentence(4)}, 6.2, 3, fv)
	})
}
