package node

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/node/screenport"
)

// swap replaces a package var for the test and restores it on cleanup; many staying node tests share it.
func swap[T any](t *testing.T, v *T, to T) {
	t.Helper()
	old := *v
	*v = to
	t.Cleanup(func() { *v = old })
}

// mustErr fails the test with err when it is non-nil, keeping setup blocks to one call.
func mustErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// testScreenShareWrap is the set-aware parser fake: present only while screen-share is on, mirroring screenport.InputWrapFor.
func testScreenShareWrap(s moduleswitch.Set) screenport.InputWrap {
	if s.On("screen-share") {
		return func(c net.Conn, _ screenport.InputSink) net.Conn { return c }
	}
	return nil
}

// Wire constants mirror nodescreen.rfbinput's RFB record parser; raw records hand the core Input session without importing the module.
const (
	testInputRecordType    = 200
	testInputRecordVersion = 1
	testInputRecordSize    = 16
	testInputKindScroll    = 1
)

// record builds one 16-byte pixel-scroll record with the same wire layout the module parser decodes.
func record(kind, phase, momentum uint8, dy, dx float32) []byte {
	b := []byte{testInputRecordType, testInputRecordVersion, kind, phase, momentum, 0, 0, 0}
	b = binary.BigEndian.AppendUint32(b, math.Float32bits(dy))
	return binary.BigEndian.AppendUint32(b, math.Float32bits(dx))
}

// fakeSigner signs by writing a marker into the bundle, as codesign's signature does.
type fakeSigner struct {
	signs atomic.Int32
	fail  error
}

func (f *fakeSigner) Sign(_ context.Context, path string) error {
	f.signs.Add(1)
	if f.fail != nil {
		return f.fail
	}
	return os.WriteFile(filepath.Join(path, "Contents", "signed"), []byte("yes"), 0o644)
}

func (f *fakeSigner) Meets(_ context.Context, path string) bool {
	_, err := os.Stat(filepath.Join(path, "Contents", "signed"))
	return err == nil
}

// fakeInputBundle makes a minimal Persona Input.app in dir: its executable and Info.plist, as Persona Link installs.
func fakeInputBundle(t *testing.T, dir, bundleID, code string) string {
	t.Helper()
	app := filepath.Join(dir, inputHelperName)
	mustErr(t, os.MkdirAll(filepath.Join(app, "Contents", "MacOS"), 0o755))
	mustErr(t, os.WriteFile(filepath.Join(app, "Contents", "MacOS", inputHelperExec), []byte(code), 0o755))
	plist := `<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>` + bundleID + `</string></dict></plist>`
	mustErr(t, os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), []byte(plist), 0o644))
	return app
}

// inputWorld is a Mac with Persona Input installed at `permission`, tracking launches, starts and helper sockets.
type inputWorld struct {
	inputs   *screenInputs
	app      string
	mu       sync.Mutex
	launched [][]string
	starts   atomic.Int32
	helpers  []net.Conn
	says     bool // what a started helper says: granted (true) or missing
	signed   atomic.Bool
}

func newInputWorld(t *testing.T, permission string) *inputWorld {
	t.Helper()
	w := &inputWorld{says: true}
	w.signed.Store(true)
	bin := t.TempDir()
	w.app = fakeInputBundle(t, t.TempDir(), "com.example.persona.link.input", "v1")
	swap(t, &screenport.HelperCopyDir, func() string { return bin })
	swap(t, &inputHelperSource, func() string { w.mu.Lock(); defer w.mu.Unlock(); return w.app })
	swap(t, &inputHelpers, &inputResolver{})
	swap(t, &inputAsks, screenport.NewAskRecord(func() string { return filepath.Join(bin, "Persona Input.asked") }))
	swap(t, &screenport.SignMacHelper, func(string) (screenport.HelperSigner, error) { return nil, nil })
	swap(t, &inputPermissions, &inputPermissionCache{ttl: time.Minute})
	swap(t, &inputPreflight, func(context.Context, string) string { return "post_event: " + permission })
	swap(t, &screenport.LaunchHelper, func(_ context.Context, helper string, args ...string) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.launched = append(w.launched, append([]string{filepath.Base(helper)}, args...))
		return nil
	})
	swap(t, &inputStart, func(context.Context, string) (net.Conn, bool, error) {
		w.starts.Add(1)
		node, helper := net.Pipe()
		w.mu.Lock()
		w.helpers = append(w.helpers, helper)
		says := w.says
		w.mu.Unlock()
		if !says {
			_ = node.Close()
			return nil, false, nil
		}
		return node, true, nil
	})
	w.inputs = &screenInputs{logf: t.Logf, signed: func(string) bool { return w.signed.Load() }}
	// Unconditional parser so status/permission tests stay focused under a tag-cut build with no registered port.
	swap(t, &inputWrapFor, func(moduleswitch.Set) screenport.InputWrap {
		return func(c net.Conn, _ screenport.InputSink) net.Conn { return c }
	})
	return w
}

// count is how many helpers run now.
func (s *screenInputs) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

func (w *inputWorld) asks() [][]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([][]string(nil), w.launched...)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(3 * time.Second)
	for !ok() {
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("never: %s", what)
		}
	}
}

// helloNow runs hello's start synchronously: hello starts on a goroutine, so a no-start check calls start itself.
func helloNow(s *inputSession) {
	s.mu.Lock()
	if s.started || s.closed {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	s.start()
}

// With permission, hello starts the helper once; records reach it in order and stream end frees its place.
func TestHelloStartsPersonaInputAndRecordsReachIt(t *testing.T) {
	w := newInputWorld(t, "granted")
	s := &inputSession{inputs: w.inputs, pair: "K"}
	first := record(testInputKindScroll, 1, 0, -3, 0)
	if s.Scroll(first) {
		t.Fatal("a record before hello went to no helper and must fall back")
	}
	s.Hello()
	eventually(t, "the helper takes records", func() bool { return s.Scroll(first) })
	s.Hello() // again: nothing more
	second := record(testInputKindScroll, 2, 0, -4.5, 1)
	if !s.Scroll(second) {
		t.Fatal("the second record was not taken")
	}
	w.mu.Lock()
	helper := w.helpers[0]
	w.mu.Unlock()
	got := make([]byte, 2*testInputRecordSize)
	_, err := io.ReadFull(helper, got)
	mustErr(t, err)
	if string(got) != string(first)+string(second) {
		t.Fatalf("the helper got %x", got)
	}
	if n := w.starts.Load(); n != 1 {
		t.Fatalf("started %d times, want once", n)
	}
	s.Close()
	if _, err := helper.Read(make([]byte, 1)); err == nil {
		t.Fatal("the helper's socket is still open after the stream ended")
	}
	if s.Scroll(second) {
		t.Fatal("a record after the end was taken")
	}
	if w.inputs.count() != 0 {
		t.Fatalf("%d helpers still counted as running", w.inputs.count())
	}
	if len(w.asks()) != 0 {
		t.Fatalf("asked macOS with the permission there: %v", w.asks())
	}
}

// Without permission hello asks macOS once per helper version, records fall back to notches, and a new version asks again.
func TestWithoutThePermissionHelloAsksOncePerVersion(t *testing.T) {
	w := newInputWorld(t, "missing")
	ctx := context.Background()
	if st := screenInputStatus(ctx); st == nil || st.Version != screenInputVersion || st.Permission != "missing" || st.Asked {
		t.Fatalf("before asking: %+v", st)
	}
	s := &inputSession{inputs: w.inputs, pair: "K"}
	s.Hello()
	eventually(t, "macOS asked", func() bool { return len(w.asks()) == 1 })
	if got := strings.Join(w.asks()[0], " "); got != inputHelperName+" --request-permission" {
		t.Fatalf("launched %q", got)
	}
	if s.Scroll(record(testInputKindScroll, 2, 0, 1, 0)) {
		t.Fatal("a record was taken without the permission")
	}
	if st := screenInputStatus(ctx); st == nil || !st.Asked {
		t.Fatalf("after asking: %+v", st)
	}
	other := &inputSession{inputs: w.inputs, pair: "L"}
	helloNow(other)
	if len(w.asks()) != 1 || w.starts.Load() != 0 {
		t.Fatalf("asked %d times and started %d: want one ask, no helper", len(w.asks()), w.starts.Load())
	}

	app := fakeInputBundle(t, t.TempDir(), "com.example.persona.link.input", "v2") // Persona Link updated it
	w.mu.Lock()
	w.app = app
	w.mu.Unlock()
	third := &inputSession{inputs: w.inputs, pair: "M"}
	third.Hello()
	eventually(t, "the new version asked once more", func() bool { return len(w.asks()) == 2 })
}

// Unsigned streams start nothing; a helper that may not post is released and re-asked; at most inputHelpersMost run.
func TestPersonaInputOnlyForASignedInStreamAndWithinItsCount(t *testing.T) {
	w := newInputWorld(t, "granted")
	w.signed.Store(false)
	s := &inputSession{inputs: w.inputs, pair: "K"}
	helloNow(s)
	if w.starts.Load() != 0 || len(w.asks()) != 0 {
		t.Fatal("a stream that hadn't signed in started or asked for something")
	}

	w.signed.Store(true)
	w.mu.Lock()
	w.says = false
	w.mu.Unlock()
	var preflights atomic.Int32
	swap(t, &inputPreflight, func(context.Context, string) string { preflights.Add(1); return "post_event: granted" })
	s = &inputSession{inputs: w.inputs, pair: "K"}
	helloNow(s)
	if n := w.starts.Load(); n != 1 {
		t.Fatalf("started %d times, want once", n)
	}
	if s.Scroll(record(testInputKindScroll, 2, 0, 1, 0)) || w.inputs.count() != 0 {
		t.Fatalf("a helper that said missing took a record, or still counts (%d)", w.inputs.count())
	}
	before := preflights.Load()
	_ = screenInputStatus(context.Background())
	if preflights.Load() != before+1 {
		t.Fatal("the cached answer was kept after the helper said otherwise")
	}

	w.mu.Lock()
	w.says = true
	w.mu.Unlock()
	var sessions []*inputSession
	for _, pair := range []string{"A", "B", "C"} {
		s := &inputSession{inputs: w.inputs, pair: pair}
		helloNow(s)
		sessions = append(sessions, s)
	}
	if n := w.starts.Load(); n != 3 || w.inputs.count() != inputHelpersMost {
		t.Fatalf("started %d (one earlier), %d running; want two more, %d running", n, w.inputs.count(), inputHelpersMost)
	}
	for _, s := range sessions {
		s.Close()
	}
	if w.inputs.count() != 0 {
		t.Fatalf("%d still running", w.inputs.count())
	}
}

func TestParseInputPreflight(t *testing.T) {
	for out, want := range map[string]string{
		"": "", "post_event: granted\n": "granted", "post_event: missing": "missing", "noise\npost_event: what\n": "unknown",
	} {
		if got := parseInputPreflight(out); got != want {
			t.Errorf("%q: %q, want %q", out, got, want)
		}
	}
	swap(t, &inputHelperSource, func() string { return "" })
	swap(t, &inputHelpers, &inputResolver{})
	if st := screenInputStatus(context.Background()); st != nil {
		t.Fatalf("no helper, yet a status: %+v", st)
	}
}

// TestScreenInputStatusFollowsTheInputWrapSwitch pins P2 #1: the InputWrap port gates screen_input; off set or nil lookup hides it.
func TestScreenInputStatusFollowsTheInputWrapSwitch(t *testing.T) {
	newInputWorld(t, "granted")
	ctx := context.Background()
	t.Cleanup(func() { hubModules.Store(nil) })
	swap(t, &inputWrapFor, testScreenShareWrap)
	hubModules.Store(nil)
	if screenInputStatus(ctx) == nil {
		t.Fatal("default on hid screen_input")
	}
	off := moduleswitch.Off("screen-share")
	hubModules.Store(&off)
	if screenInputStatus(ctx) != nil {
		t.Fatal("runtime off still advertised screen_input")
	}
	swap(t, &inputWrapFor, func(moduleswitch.Set) screenport.InputWrap { return nil }) // tag-cut build
	if screenInputStatus(ctx) != nil {
		t.Fatal("tag-cut build still advertised screen_input")
	}
}

// With node signing on, the node runs its own signed copy, remade when Persona Link updates the helper, never signing in place.
func TestTheSignedInputCopy(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("copies with ditto and reads the bundle id with plutil, both macOS")
	}
	app := fakeInputBundle(t, t.TempDir(), "com.example.persona.link.input", "v1")
	copies := t.TempDir()
	signer := &fakeSigner{}
	var signedAs string
	swap(t, &inputHelperSource, func() string { return app })
	swap(t, &screenport.HelperCopyDir, func() string { return copies })
	swap(t, &screenport.SignMacHelper, func(id string) (screenport.HelperSigner, error) { signedAs = id; return signer, nil })
	r := &inputResolver{}
	ctx := context.Background()
	logf := func(string, ...any) {}
	want := filepath.Join(copies, inputHelperName)
	if got, _ := r.current(ctx, logf); got != want || signedAs != "com.example.persona.link.input" {
		t.Fatalf("helper %q signed as %q; want the signed copy under the helper's own id", got, signedAs)
	}
	if got, _ := (&inputResolver{}).current(ctx, logf); got != want || signer.signs.Load() != 1 {
		t.Fatalf("after a restart: %q, signed %d times", got, signer.signs.Load())
	}
	mustErr(t, os.WriteFile(filepath.Join(app, "Contents", "MacOS", inputHelperExec), []byte("v2"), 0o755))
	if got, _ := r.current(ctx, logf); got != want || signer.signs.Load() != 2 {
		t.Fatalf("after an update: %q, signed %d times", got, signer.signs.Load())
	}
	signer.fail = errors.New("errSecInternalComponent")
	mustErr(t, os.WriteFile(filepath.Join(app, "Contents", "MacOS", inputHelperExec), []byte("v3"), 0o755))
	if got, _ := r.current(ctx, logf); got != app {
		t.Fatalf("signing failed: %q, want the installed helper", got)
	}
}

func TestOfficialSignedInputHelperSkipsCopy(t *testing.T) {
	app := fakeInputBundle(t, t.TempDir(), "com.example.persona.link.input", "v1")
	copies := t.TempDir()
	signer := &fakeSigner{}
	swap(t, &inputHelperSource, func() string { return app })
	swap(t, &screenport.HelperCopyDir, func() string { return copies })
	swap(t, &screenport.SignMacHelper, func(string) (screenport.HelperSigner, error) { return signer, nil })
	swap(t, &screenport.OfficialSigned, func(context.Context, string) bool { return true })

	r := &inputResolver{}
	got, stamp := r.current(context.Background(), func(string, ...any) {})
	if got != app || stamp == "" {
		t.Fatalf("current = (%q, %q), want (%q, non-empty)", got, stamp, app)
	}
	if signer.signs.Load() != 0 {
		t.Fatalf("official signed input helper should not be re-signed (signs=%d)", signer.signs.Load())
	}
	if _, err := os.Stat(filepath.Join(copies, inputHelperName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected copied input helper bundle in %s: %v", copies, err)
	}
}

// wrap routes only paired streams through the InputWrap port with *inputSession as InputSink; without a wrapper it passes
// through untouched. Byte-level parsing lives in nodescreen; here we pin core wiring.
func TestScreenInputsWrapRoutesThroughTheInputWrapPort(t *testing.T) {
	w := newInputWorld(t, "granted")
	plain, _ := net.Pipe()
	if got := w.inputs.wrap("", plain); got != plain {
		t.Fatal("an unpaired stream was wrapped")
	}

	// No module wrapper: passthrough.
	swap(t, &inputWrapFor, func(moduleswitch.Set) screenport.InputWrap { return nil })
	if got := w.inputs.wrap("K", plain); got != plain {
		t.Fatal("a stream without the module wrapper was not passed through")
	}

	// A wrapper receives the connection and an InputSink backed by this screenInputs/pair session.
	wrapped, _ := net.Pipe()
	var gotSink screenport.InputSink
	var gotPair string
	swap(t, &inputWrapFor, func(moduleswitch.Set) screenport.InputWrap {
		return func(c net.Conn, sink screenport.InputSink) net.Conn {
			gotSink = sink
			gotPair = "K"
			return wrapped
		}
	})
	if got := w.inputs.wrap("K", plain); got != wrapped {
		t.Fatal("wrap did not return the module wrapper's connection")
	}
	if gotSink == nil {
		t.Fatal("the module wrapper got no InputSink")
	}
	sess, ok := gotSink.(*inputSession)
	if !ok || sess.inputs != w.inputs || sess.pair != gotPair {
		t.Fatalf("sink = %#v, want the pair's *inputSession", gotSink)
	}
	// The sink implements the port and drives the same lifecycle the parser calls.
	if gotSink.Scroll(record(testInputKindScroll, 1, 0, -7, 0)) {
		t.Fatal("a record before hello must not be queued")
	}
	gotSink.Hello()
	eventually(t, "the helper started", func() bool { return w.inputs.count() == 1 })
	gotSink.Close()
	eventually(t, "the helper let go", func() bool { return w.inputs.count() == 0 })
}
