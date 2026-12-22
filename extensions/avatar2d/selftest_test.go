package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

// Unit tests do not need a paced measurement; TestCallCost restores it.
func init() { selfTestFrames, selfTestPace = 4, 0 }

func TestSelfTestFramesMove(t *testing.T) {
	svc := testService(t)
	v, err := svc.active.Load().view(448, 768)
	if err != nil {
		t.Fatal(err)
	}
	states := selfTestStates(v.pack, 16)
	var pitch, roll [2]float64
	mouths := map[string]bool{}
	blink := false
	for _, s := range states {
		pitch = [2]float64{min(pitch[0], s.HeadPitch), max(pitch[1], s.HeadPitch)}
		roll = [2]float64{min(roll[0], s.HeadRoll), max(roll[1], s.HeadRoll)}
		mouths[s.Mouth] = true
		blink = blink || s.Eyes >= .75
	}
	if pitch[1]-pitch[0] < 1 || roll[1]-roll[0] == 0 {
		t.Fatal("the head does not move", pitch, roll)
	}
	if !mouths["X"] || len(mouths) < 4 {
		t.Fatal("the mouth does not open and close", mouths)
	}
	if !blink {
		t.Fatal("no blink")
	}
	// Consecutive frames differ, unlike the old still pose.
	r := rig.NewRenderer(v.pack)
	first := bytes.Clone(r.Render(states[0]).Pix)
	if bytes.Equal(first, r.Render(states[8]).Pix) {
		t.Fatal("self-test frames are identical")
	}
}

// fakeRoom accepts the LiveKit join and holds it until released, then fails
// it, like a room that goes away while the avatar is still joining.
func fakeRoom(t *testing.T) (url string, arrived <-chan struct{}, release func()) {
	in, out := make(chan struct{}, 8), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "validate") {
			http.Error(w, "gone", http.StatusNotFound)
			return
		}
		in <- struct{}{}
		select {
		case <-out:
		case <-r.Context().Done():
		}
		http.Error(w, "gone", http.StatusServiceUnavailable)
	}))
	var once sync.Once
	release = func() { once.Do(func() { close(out) }) }
	t.Cleanup(func() { release(); srv.Close() })
	return srv.URL, in, release
}
func launchCall(t *testing.T, svc *service, room, url string, video Doc) Doc {
	t.Helper()
	b, _ := json.Marshal(Doc{"room_name": room, "url": url, "token": "t", "agent_identity": "voice", "video": video})
	w := httptest.NewRecorder()
	svc.launch(w, httptest.NewRequest("POST", "/launch", bytes.NewReader(b)))
	var out Doc
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatal("launch", w.Code, w.Body.String())
	}
	return out
}
func waitRecord(t *testing.T, svc *service, n int) Doc {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for len(svc.history(50)) < n {
		if time.Now().After(deadline) {
			t.Fatal("the call was not recorded")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return svc.history(1)[0]
}

func TestEndedWhileJoining(t *testing.T) {
	svc := testService(t)
	url, arrived, release := fakeRoom(t)
	launchCall(t, svc, "room-a", url, Doc{"width": 448, "height": 768})
	<-arrived
	r := httptest.NewRequest("DELETE", "/launch/room-a", nil)
	r.SetPathValue("sid", "room-a")
	w := httptest.NewRecorder()
	svc.end(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	release()
	if rec := waitRecord(t, svc, 1); rec["end"] != "ended" {
		t.Fatal("a call ended while joining was recorded as", rec["end"])
	}
	// A join that fails on its own is still an error.
	url, arrived, release = fakeRoom(t)
	launchCall(t, svc, "room-b", url, Doc{"width": 448, "height": 768})
	<-arrived
	release()
	if rec := waitRecord(t, svc, 2); rec["end"] != "error" {
		t.Fatal("a failed join was recorded as", rec["end"])
	}
}

func TestBudgetDoesNotShrinkTheSizeAskedFor(t *testing.T) {
	svc := testService(t)
	c := svc.active.Load()
	c.quality["ms_per_mpx"] = 1000. // far over any budget
	url, arrived, release := fakeRoom(t)
	out := launchCall(t, svc, "room-c", url, Doc{"width": 448, "height": 768, "max_side": 768})
	video := out["video"].(Doc)
	if video["width"] != 448. || video["height"] != 768. || video["capped"] != nil {
		t.Fatal("the budget changed the size", video)
	}
	health := svc.status(false, false)["video"].(Doc)
	if health["over_budget_calls"] != int64(1) {
		t.Fatal("over-budget call not reported", health)
	}
	<-arrived
	release()
	if rec := waitRecord(t, svc, 1); rec["over_budget_ms"] == nil || rec["size"].([]int)[0] != 448 {
		t.Fatal("over-budget call not recorded", rec)
	}
	// Squares that ask for no size keep the self-test's pick.
	if v, capped, _, err := c.selectView(Doc{"max_side": 720}); err != nil || capped != nil || v.pack.W != c.side {
		t.Fatal("square size", v.pack.W, c.side, capped, err)
	}
}

// i420Before is the conversion this package used before, verbatim; i420
// must produce the same bytes.
func i420Before(dst, src []byte, w, h int) {
	n := w * h
	uv := n
	// Adjacent flat blocks share luma and chroma. Reuse the conversion
	// only when all four RGBA pixels are bit-for-bit equal.
	var last uint64
	var luma uint16
	var cb, cr byte
	valid := false
	for y := 0; y < h; y += 2 {
		for x := 0; x < w; x += 2 {
			k := y*w + x
			top := binary.LittleEndian.Uint64(src[k*4:])
			bottom := binary.LittleEndian.Uint64(src[(k+w)*4:])
			if top == bottom && uint32(top) == uint32(top>>32) {
				if !valid || top != last {
					r, g, b := int(byte(top)), int(byte(top>>8)), int(byte(top>>16))
					luma = uint16(16+((66*r+129*g+25*b+128)>>8)) * 257
					cb = byte(128 + ((-38*r - 74*g + 112*b + 128) >> 8))
					cr = byte(128 + ((112*r - 94*g - 18*b + 128) >> 8))
					last = top
					valid = true
				}
				binary.LittleEndian.PutUint16(dst[k:], luma)
				binary.LittleEndian.PutUint16(dst[k+w:], luma)
				dst[uv] = cb
				dst[uv+n/4] = cr
				uv++
				continue
			}
			r, g, b := 0, 0, 0
			for _, i := range [4]int{y*w + x, y*w + x + 1, (y+1)*w + x, (y+1)*w + x + 1} {
				c := src[i*4:]
				a, d, e := int(c[0]), int(c[1]), int(c[2])
				dst[i] = byte(16 + ((66*a + 129*d + 25*e + 128) >> 8))
				r += a
				g += d
				b += e
			}
			dst[uv] = byte(128 + ((-38*r - 74*g + 112*b + 512) >> 10))
			dst[uv+n/4] = byte(128 + ((112*r - 94*g - 18*b + 512) >> 10))
			uv++
		}
	}
}
func TestI420MatchesBefore(t *testing.T) {
	w, h := 96, 64
	src := make([]byte, w*h*4)
	rng := rand.New(rand.NewSource(9))
	for i := range w * h {
		if i%w < w/2 { // flat blocks of a few colours, then noise
			copy(src[i*4:], []byte{byte(i / w % 3 * 90), 40, 200, 255})
		} else {
			rng.Read(src[i*4 : i*4+4])
		}
	}
	got, want := make([]byte, w*h*3/2), make([]byte, w*h*3/2)
	i420(got, src, w, h)
	i420Before(want, src, w, h)
	if !bytes.Equal(got, want) {
		t.Fatal("colour conversion changed")
	}
}
