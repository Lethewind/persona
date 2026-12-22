package voice

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	extwire "github.com/nwverse/persona/sdk/go/wire"
)

// trCaptionJob is a live job with one open window and its caption session, to give caption frames to caption() as
// the session's reader does. Nothing reaches a manager: the job has not sent ready.
func trCaptionJob() (*trJob, *trSession) {
	j := &trJob{windows: []*trWin{{n: 0, from: 0, to: -1}}, nextWin: 1}
	sl := &trSlot{kind: trCaption}
	s := &trSession{j: j, kind: trCaption, slot: sl, last: -1, passed: map[int]time.Time{}}
	sl.cur = s
	j.slots = []*trSlot{sl}
	return j, s
}

// trAt is recording second at in samples.
func trAt(at float64) int64 { return int64(math.Round(at * trRate)) }

func TestFirstCaptionAtSpeechOnsetBelongsToTheNewWindow(t *testing.T) {
	j, session := trCaptionJob()
	cut, onset := trAt(6.1), trAt(6.4)
	j.windows[0].to = cut
	j.windows = append(j.windows, &trWin{n: 1, from: cut, to: -1})
	j.nextWin = 2
	j.vad.spans = [][2]int64{{trAt(3.8), trAt(5.6)}}
	j.vad.open, j.vad.from, j.vad.last = true, onset, trAt(6.5)

	// The reader can receive the first words while the sending goroutine still reports exactly the onset.
	// A timestamp one sample earlier is still in silence and must not adopt a future utterance.
	if start := j.captionStart(session, onset-1); start >= cut {
		t.Fatalf("caption before the new speech starts at sample %d, past the cut %d", start, cut)
	}
	j.caption(session, tevent{kind: tevCaption, item: "third", text: "下周三"}, onset, onset)
	if got := j.captionText(session, j.windows[0]); got != "" {
		t.Fatalf("the preceding window took the first words of the next sentence: %q", got)
	}
	if got := j.captionText(session, j.windows[1]); got != "下周三" {
		t.Fatalf("next window caption = %q", got)
	}
}

func TestRollingCaptionKeepsTheFirstWordsOfItsFirstWindow(t *testing.T) {
	j, s := trCaptionJob()
	// The replacement hears the tail of the preceding window while its old peer still owns it.
	s.window, s.feed = 3, trAt(15.9)
	j.windows = []*trWin{{n: 2, from: trAt(10.1), to: trAt(16.5)}, {n: 3, from: trAt(16.5), to: -1}}
	j.nextWin = 4
	j.vad.spans = [][2]int64{{trAt(13.2), trAt(16)}, {trAt(17), trAt(19)}}
	const item = "one-upstream-item"
	j.caption(s, tevent{kind: tevCaption, item: item, text: "Finishing the earlier discussion."}, trAt(16.2), trAt(.3))
	j.caption(s, tevent{kind: tevCaption, item: item, text: "Can we get the dashboard"}, trAt(17.1), trAt(1.2))
	j.windows = j.windows[1:] // the old peer finished its window before the new sentence was complete
	const whole = "Can we get the dashboard numbers before Friday?"
	j.caption(s, tevent{kind: tevCaption, item: item, text: whole}, trAt(18.9), trAt(3))
	if got := j.captionText(s, j.windows[0]); got != whole {
		t.Fatalf("the replacement's first window got %q, want %q", got, whole)
	}
}

// trFrameAt is one caption frame and where the session's audio was when it came, in recording seconds.
type trFrameAt struct {
	at    float64
	item  string
	text  string
	final bool
}

// feedCaptions gives frames to caption session s of j in order and returns its captions' texts.
func feedCaptions(j *trJob, s *trSession, frames []trFrameAt) []string {
	for _, f := range frames {
		j.caption(s, tevent{kind: tevCaption, item: f.item, text: f.text, final: f.final}, trAt(f.at), trAt(f.at))
	}
	var out []string
	for _, it := range s.items {
		out = append(out, it.text)
	}
	return out
}

// The measured caption session's frames (one item, never final): the service revised a caption's first words at the
// moment it began ("好人", then "how 人" at once), and the next sentence's text replaced the last one's. The revised
// hypothesis is part of its caption, not a caption of its own: the window's captions are what was said, once.
func TestCaptionRevisedAsMeasured(t *testing.T) {
	const item = "029f54e8"
	frames := []trFrameAt{
		{2.50, item, "好人", false},
		{2.50, item, "how 人", false},
		{2.66, item, "how 人都", false},
		{5.37, item, "how 人都到齐了我们开始今天的发布评审", false},
		{9.60, item, "先说 ios 这边离线编辑基本做完了", false},
		{14.09, item, "the back end merge a", false},
		{17.49, item, "the back end merge a p an now returns the conflicting paragraphs so the client can", false},
		{21.18, item, "help 这词还是", false},
		{59.37, item, "andrea 那边", false},
		{61.89, item, "android 那边的 built 昨天挂了是 graded cache 的", false},
		{65.46, item, "i already filed a fix it should land before", false},
	}
	want := []string{
		"how 人都到齐了我们开始今天的发布评审",
		"先说 ios 这边离线编辑基本做完了",
		"the back end merge a p an now returns the conflicting paragraphs so the client can",
		"help 这词还是",
		"android 那边的 built 昨天挂了是 graded cache 的",
		"i already filed a fix it should land before",
	}
	j, s := trCaptionJob()
	if got := feedCaptions(j, s, frames); !reflect.DeepEqual(got, want) {
		t.Fatalf("captions:\n%q\nwant:\n%q", got, want)
	}
	if got := j.captionText(s, j.windows[0]); got != strings.Join(want, "") {
		t.Errorf("the window's captions %q", got)
	}
	// The revised caption keeps the start its first frame gave it.
	if s.items[0].start != trAt(2.50-trCaptionLag.Seconds()) {
		t.Errorf("the first caption starts at %.2f s", trSeconds(s.items[0].start))
	}
}

// A final frame of the caption's item replaces its interim text, however unlike it is: a service that marks a
// sentence's last caption final may write it in another form ("twenty five", then the final "25."). The final text
// is the window's captions, and sessions that wrote it are trusted against them.
func TestCaptionFinalRevises(t *testing.T) {
	for _, tt := range []struct {
		name   string
		frames []trFrameAt
		want   []string
	}{
		{"its own item", []trFrameAt{{1.0, "it-1", "twenty", false}, {1.4, "it-1", "twenty five", false}, {3.0, "it-1", "25.", true},
			{5.0, "it-2", "Bo owns", false}, {6.0, "it-2", "Bo owns it.", true}}, []string{"25.", "Bo owns it."}},
		{"one item", []trFrameAt{{1.0, "it", "twenty", false}, {1.4, "it", "twenty five", false}, {3.0, "it", "25.", true},
			{5.0, "it", "Bo owns", false}, {6.0, "it", "Bo owns it.", true}}, []string{"25.", "Bo owns it."}},
		{"withdrawn", []trFrameAt{{1.0, "it-1", "twenty five", false}, {3.0, "it-1", "", true}}, []string{""}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			j, s := trCaptionJob()
			if got := feedCaptions(j, s, tt.frames); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("captions %q, want %q", got, tt.want)
			}
			caption := j.captionText(s, j.windows[0])
			if caption != strings.Join(tt.want, "") {
				t.Errorf("the window's captions %q", caption)
			}
			if !trHasText(caption) {
				return
			}
			if pick, dropped := pickLive(caption, []string{caption, caption}); pick != 0 || dropped[0] || dropped[1] {
				t.Errorf("sessions that wrote the final text: %d %v", pick, dropped)
			}
		})
	}
}

// trAssignStep is a reply that begins when the session's audio is at second at, while the job's audio (and its speech
// detection) is ahead seconds further; window is the window it is of.
type trAssignStep struct {
	at, ahead float64
	window    int
}

// assignReplies has a verbatim session begin a reply at each step, in order, in a live job whose speech is spans
// (recording seconds) and whose first window closes at cut: at each step the job has heard what was said up to its
// audio's end (a span going on then is open, up to there), and the windows are as far as that.
func assignReplies(t *testing.T, spans [][2]float64, cut float64, steps []trAssignStep) {
	t.Helper()
	j := &trJob{}
	s := &trSession{j: j, kind: trVerbatim, slot: &trSlot{kind: trVerbatim}, last: -1}
	for _, st := range steps {
		edge := trAt(st.at + st.ahead)
		j.edge, j.vad = edge, trVAD{}
		for _, sp := range spans {
			from, to := trAt(sp[0]), trAt(sp[1])
			switch {
			case from >= edge:
			case to+trMergeGap <= edge:
				j.vad.spans = append(j.vad.spans, [2]int64{from, to})
			default:
				j.vad.open, j.vad.from, j.vad.last = true, from, min(to, edge)
			}
		}
		j.windows, j.nextWin = []*trWin{{n: 0, from: 0, to: -1}}, 1
		if edge >= trAt(cut) {
			j.windows[0].to = trAt(cut)
			j.windows, j.nextWin = append(j.windows, &trWin{n: 1, from: trAt(cut), to: -1}), 2
		}
		if got := j.assign(s, trAt(st.at)); got != st.window {
			t.Errorf("a reply at %.2f s (the job %.1f s ahead): window %d, want %d", st.at, st.ahead, got, st.window)
		}
	}
}

// A reply is of the speech that ended before it began, however soon after: the measured service replied 0.05-0.3 s
// after each sentence, and a reply that claimed the sentence before its own fell a sentence behind and, across a
// window's end, landed in the window before. Replies 1.5-3 s after their sentence (the next one under way) are still
// of their own; so is one whose sentence the job's speech detection, ahead of the session, heard run on a moment.
func TestTrAssignReplies(t *testing.T) {
	spans := [][2]float64{{1, 3}, {8, 14.8}, {16, 18}}
	for _, tt := range []struct {
		name  string
		steps []trAssignStep
	}{
		{"0.1 s after", []trAssignStep{{3.1, 0, 0}, {14.9, 0, 0}, {18.1, 0, 1}}},
		{"0.05 s after", []trAssignStep{{3.05, 0, 0}, {14.85, 0, 0}, {18.05, 0, 1}}},
		{"0.3 s after", []trAssignStep{{3.3, 0, 0}, {15.1, 0, 0}, {18.3, 0, 1}}},
		{"1.5 to 3 s after", []trAssignStep{{5.0, 0, 0}, {16.3, 0, 0}, {20.5, 0, 1}}},
		{"3 s after, the next sentence under way", []trAssignStep{{6.0, 0, 0}, {17.8, 0, 0}, {21.0, 0, 1}}},
		{"the detection ahead", []trAssignStep{{3.1, 0.1, 0}, {14.9, 0.1, 0}, {17.9, 0.2, 1}}},
	} {
		t.Run(tt.name, func(t *testing.T) { assignReplies(t, spans, 15.5, tt.steps) })
	}
}

// newLiveFinalizeJob sets up a hermetic live trJob connected to an in-process manager WebSocket
// so finalizeOne can be driven deterministically without wall-clock sleeps or external dials.
func newLiveFinalizeJob(t *testing.T) (*trJob, func() []extwire.TranscriptionFrame) {
	t.Helper()
	var mu sync.Mutex
	var frames []extwire.TranscriptionFrame
	accepted := make(chan *websocket.Conn, 1)
	mgrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		accepted <- c
		<-r.Context().Done()
	}))
	t.Cleanup(mgrSrv.Close)

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(upSrv.Close)

	clientConn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(mgrSrv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	serverConn := <-accepted

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			_, b, err := clientConn.Read(t.Context())
			if err != nil {
				return
			}
			var f extwire.TranscriptionFrame
			if json.Unmarshal(b, &f) == nil {
				mu.Lock()
				frames = append(frames, f)
				mu.Unlock()
			}
		}
	}()

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		_ = serverConn.CloseNow()
		_ = clientConn.CloseNow()
		<-readDone
	})

	j := &trJob{
		pl:     &Plugin{logger: log.New(io.Discard, "", 0)},
		c:      serverConn,
		ctx:    ctx,
		cancel: cancel,
		p:      &Provider{ID: "test-drops", URL: "ws" + strings.TrimPrefix(upSrv.URL, "http") + "/v1/live", Dialect: DialectLive, Key: "k"},
		model:  "m1",
		mode:   modeLive,
		lang:   "en",
		ups:    make(chan trUp, 8),
	}
	getFrames := func() []extwire.TranscriptionFrame {
		_ = serverConn.Close(websocket.StatusNormalClosure, "")
		<-readDone
		mu.Lock()
		defer mu.Unlock()
		return append([]extwire.TranscriptionFrame(nil), frames...)
	}
	return j, getFrames
}

func newSettledLiveSession(j *trJob, kind string, sl *trSlot, firstWin, lastWin int, upto int64) *trSession {
	s := newTrSession(j, kind, sl, firstWin, "test")
	s.started = true
	s.last = lastWin
	s.pos.Store(upto)
	s.clock.Store(upto)
	s.claimed = upto
	s.marks = []trMark{{clock: 0, at: 0, n: upto}}
	return s
}

func settleWindowFor(s *trSession, w *trWin) {
	s.passed[w.n] = time.Now().Add(-time.Minute)
}

// Consecutive untrusted window drops belong to each session, not the slot: a retiring rolled-over
// session failing its final window must not kill its fresh replacement (sl.cur), and a fresh
// session after rollover or reconnect must not inherit a prior session's drop count.
func TestLiveUntrustedDropsTrackedPerSession(t *testing.T) {
	const (
		goodText  = "Let us review the release checklist and sign off today."
		rogueText = "Completely unrelated hallucinated transcript words here."
	)

	t.Run("retiring rollover session does not replace fresh current", func(t *testing.T) {
		j, getFrames := newLiveFinalizeJob(t)
		upto := trAt(20)
		j.edge = upto
		j.vad.spans = [][2]int64{{trAt(1), trAt(4)}, {trAt(6), trAt(9)}}

		capSlot := &trSlot{kind: trCaption}
		vSlot0 := &trSlot{kind: trVerbatim}
		vSlot1 := &trSlot{kind: trVerbatim}
		j.slots = []*trSlot{capSlot, vSlot0, vSlot1}

		capSess := newSettledLiveSession(j, trCaption, capSlot, 0, -1, upto)
		capSlot.cur = capSess
		s1 := newSettledLiveSession(j, trVerbatim, vSlot0, 0, -1, upto)
		vSlot0.cur = s1
		peer := newSettledLiveSession(j, trVerbatim, vSlot1, 0, -1, upto)
		vSlot1.cur = peer

		w0 := &trWin{n: 0, from: 0, to: trAt(5)}
		w1 := &trWin{n: 1, from: trAt(5), to: trAt(10)}
		j.windows, j.nextWin = []*trWin{w0, w1, {n: 2, from: trAt(10), to: -1}}, 3

		capSess.items = []*trItem{
			{id: "c0", start: trAt(1), text: goodText, parts: []trPart{{window: 0, from: 0}}, closed: true},
			{id: "c1", start: trAt(6), text: goodText, parts: []trPart{{window: 1, from: 0}}, closed: true},
		}
		s1.replies = []*trReply{
			{window: 0, whole: rogueText, done: true},
			{window: 1, whole: rogueText, done: true},
		}
		peer.replies = []*trReply{
			{window: 0, whole: goodText, done: true},
			{window: 1, whole: goodText, done: true},
		}
		for _, s := range []*trSession{capSess, s1, peer} {
			settleWindowFor(s, w0)
			settleWindowFor(s, w1)
		}

		// Window 0: s1 is untrusted once (below the 2-drop replacement threshold).
		if !j.finalizeOne(w0) {
			t.Fatal("window 0 did not finalize")
		}
		if j.replaced != 0 || vSlot0.cur != s1 {
			t.Fatalf("after 1 drop: replaced=%d cur=%v, want 0 and s1", j.replaced, vSlot0.cur)
		}

		// Rollover completes before window 1 finalizes: s1 retires in old (last=1), fresh s2 owns window 2+.
		s1.last = 1
		vSlot0.old = []*trSession{s1}
		s2 := newSettledLiveSession(j, trVerbatim, vSlot0, 2, -1, upto)
		vSlot0.cur = s2

		// Window 1: retiring s1 is untrusted a second time, but s2 is already the active replacement.
		if !j.finalizeOne(w1) {
			t.Fatal("window 1 did not finalize")
		}
		if vSlot0.cur != s2 || s2.closing.Load() || j.replaced != 0 {
			t.Fatalf("retiring session replaced healthy rolled-over session: cur_is_s2=%v s2_closing=%v replaced=%d",
				vSlot0.cur == s2, s2.closing.Load(), j.replaced)
		}
		for _, f := range getFrames() {
			if f.Type == extwire.TFWarning && f.Code == extwire.TWSessionDropped {
				t.Fatalf("unexpected session_dropped warning for retiring rollover session: %+v", f)
			}
		}
	})

	t.Run("fresh session gets full two-drop budget after rollover", func(t *testing.T) {
		j, _ := newLiveFinalizeJob(t)
		upto := trAt(25)
		j.edge = upto
		j.vad.spans = [][2]int64{{trAt(1), trAt(4)}, {trAt(6), trAt(9)}, {trAt(11), trAt(14)}}

		capSlot := &trSlot{kind: trCaption}
		vSlot0 := &trSlot{kind: trVerbatim}
		vSlot1 := &trSlot{kind: trVerbatim}
		j.slots = []*trSlot{capSlot, vSlot0, vSlot1}

		capSess := newSettledLiveSession(j, trCaption, capSlot, 0, -1, upto)
		capSlot.cur = capSess
		s1 := newSettledLiveSession(j, trVerbatim, vSlot0, 0, -1, upto)
		vSlot0.cur = s1
		peer := newSettledLiveSession(j, trVerbatim, vSlot1, 0, -1, upto)
		vSlot1.cur = peer

		w0 := &trWin{n: 0, from: 0, to: trAt(5)}
		w1 := &trWin{n: 1, from: trAt(5), to: trAt(10)}
		w2 := &trWin{n: 2, from: trAt(10), to: trAt(15)}
		j.windows, j.nextWin = []*trWin{w0, w1, w2, {n: 3, from: trAt(15), to: -1}}, 4

		capSess.items = []*trItem{
			{id: "c0", start: trAt(1), text: goodText, parts: []trPart{{window: 0, from: 0}}, closed: true},
			{id: "c1", start: trAt(6), text: goodText, parts: []trPart{{window: 1, from: 0}}, closed: true},
			{id: "c2", start: trAt(11), text: goodText, parts: []trPart{{window: 2, from: 0}}, closed: true},
		}
		s1.replies = []*trReply{{window: 0, whole: rogueText, done: true}}
		peer.replies = []*trReply{
			{window: 0, whole: goodText, done: true},
			{window: 1, whole: goodText, done: true},
			{window: 2, whole: goodText, done: true},
		}
		for _, s := range []*trSession{capSess, s1, peer} {
			settleWindowFor(s, w0)
			settleWindowFor(s, w1)
			settleWindowFor(s, w2)
		}

		// Window 0: s1 is untrusted once.
		if !j.finalizeOne(w0) {
			t.Fatal("window 0 did not finalize")
		}

		// Fresh session s2 takes over slot 0 (e.g. after reconnect or rollover) starting at window 1.
		s2 := newSettledLiveSession(j, trVerbatim, vSlot0, 1, -1, upto)
		s2.replies = []*trReply{
			{window: 1, whole: rogueText, done: true},
			{window: 2, whole: rogueText, done: true},
		}
		settleWindowFor(s2, w1)
		settleWindowFor(s2, w2)
		vSlot0.cur = s2

		// Window 1: s2's first untrusted window must not replace it (must not inherit s1's drop count).
		if !j.finalizeOne(w1) {
			t.Fatal("window 1 did not finalize")
		}
		if vSlot0.cur != s2 || s2.closing.Load() || j.replaced != 0 {
			t.Fatalf("fresh session replaced after only 1 untrusted window: cur_is_s2=%v s2_closing=%v replaced=%d",
				vSlot0.cur == s2, s2.closing.Load(), j.replaced)
		}

		// Window 2: s2's second consecutive untrusted window must replace s2.
		if !j.finalizeOne(w2) {
			t.Fatal("window 2 did not finalize")
		}
		if j.replaced != 1 || vSlot0.cur != nil || !s2.closing.Load() {
			t.Fatalf("session not replaced after 2 consecutive untrusted windows: replaced=%d cur=%v s2_closing=%v",
				j.replaced, vSlot0.cur, s2.closing.Load())
		}
	})
}
