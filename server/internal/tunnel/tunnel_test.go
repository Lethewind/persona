package tunnel

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/update/updatetest"
	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

func listenLocal(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	return ln
}

func dialLocal(t *testing.T, ln net.Listener) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", ln.Addr().String())
	requireNoError(t, err)
	return c
}

func hubKey(t *testing.T) (*HubKey, string) {
	t.Helper()
	k, err := LoadOrCreateHubKey(filepath.Join(t.TempDir(), "tailcat-hub.json"))
	requireNoError(t, err)
	return k, k.Public()
}

// A node with a region already picked: InitNodeKey needs no network then.
func nodeKeyFile(t *testing.T, region int) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "tailcat.json")
	requireNoError(t, publishKey(p, &NodeKey{Key: key.NewNode(), PresharedKey: tailcat.NewPresharedKey(), RegionID: region}, os.Rename))
	return p
}

func TestKeyFilesAreFixedAndPrivate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tailcat-hub.json")
	a, err := LoadOrCreateHubKey(p)
	requireNoError(t, err)
	b, err := LoadOrCreateHubKey(p)
	requireNoError(t, err)
	if a.Public() != b.Public() || !strings.HasPrefix(a.Public(), "nodekey:") {
		t.Fatalf("hub key changed or malformed: %s vs %s", a.Public(), b.Public())
	}
	if fi, _ := os.Stat(p); osproc.PosixFileMode && fi.Mode().Perm() != 0o600 {
		t.Fatalf("hub key file mode %v, want 0600", fi.Mode().Perm())
	}
}

func TestInitNodeKeyAddsHubsAndKeepsTheAddress(t *testing.T) {
	p := nodeKeyFile(t, 7)
	_, hub1 := hubKey(t)
	_, hub2 := hubKey(t)
	if _, err := LoadNodeKey(p); err == nil || !strings.Contains(err.Error(), "no hub key") {
		t.Fatalf("a node with no hub key loaded (tailcat would let everyone in): %v", err)
	}
	k1, err := InitNodeKey(context.Background(), p, hub1, "")
	requireNoError(t, err)
	k2, err := InitNodeKey(context.Background(), p, hub2, "")
	requireNoError(t, err)
	if _, err := InitNodeKey(context.Background(), p, hub2, ""); err != nil { // again: no duplicate
		t.Fatal(err)
	}
	k, err := LoadNodeKey(p)
	requireNoError(t, err)
	requiref(t, k1.Addr() == k2.Addr() && k.Addr() == k1.Addr(), "adding a hub changed the address")
	if len(k.Hubs) != 2 {
		t.Fatalf("hubs %v, want the two", k.Hubs)
	}
	if fi, _ := os.Stat(p); osproc.PosixFileMode && fi.Mode().Perm() != 0o600 {
		t.Fatalf("node key file mode %v, want 0600", fi.Mode().Perm())
	}
	ci, err := tailcat.ParseAddr(k.Addr())
	requireNoError(t, err)
	if ci.RegionID != 7 || len(ci.Region) != 0 || ci.PresharedKey.IsZero() || ci.ServerPublic.NodePublic != k.Key.Public() {
		t.Fatalf("address %+v: want region id 7 only, the PSK and the node key", ci)
	}
	if _, err := InitNodeKey(context.Background(), p, "not-a-key", ""); err == nil {
		t.Fatal("took a malformed hub key")
	}
}

// fakeBinary is a "personad" build that runs here and says it is fakeBuild(version) when run with "version": a shell
// script, or on Windows, whose CreateProcess starts no #! script, a small real program (#32714).
func fakeBinary(t *testing.T, dir, version string) string {
	t.Helper()
	p := filepath.Join(dir, "personad-"+version)
	if runtime.GOOS == "windows" {
		return writeProgram(t, p+".exe", fakeBuild(version))
	}
	requireNoError(t, os.WriteFile(p, []byte("#!/bin/sh\necho "+fakeBuild(version)+"\n"), 0o755))
	return p
}

// fakeBuild is what fakeBinary's build of version says and holds. It names the build in full, so that a check finds
// it in a compiled program, which holds many other short strings.
func fakeBuild(version string) string { return "tunnel-test-build-" + version }

// isBuild says whether the file at path is fakeBinary's build of version.
func isBuild(path, version string) bool {
	b, err := os.ReadFile(path)
	return err == nil && bytes.Contains(b, []byte(fakeBuild(version)))
}

// pipeListener serves in-memory connections, so a test in a synctest bubble waits on virtual time.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	end    func()
}

func newPipeListener() *pipeListener {
	l := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	l.end = sync.OnceFunc(func() { close(l.closed) })
	return l
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error   { l.end(); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.UnixAddr{Net: "pipe"} }

func (l *pipeListener) dial() net.Conn {
	c, peer := net.Pipe()
	l.conns <- peer
	return c
}

// uploadOver uploads src to ServeUpload in memory: the waits around the answer and the restart take no real time.
func uploadOver(t *testing.T, exe, src string) (err error, restarted bool) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		ln := newPipeListener()
		err, restarted = uploadThrough(ln, ln.dial, exe, src)
	})
	return err, restarted
}

// uploadThrough runs ServeUpload behind ln and uploads src: what the hub does over tailcat.
func uploadThrough(ln net.Listener, dial func() net.Conn, exe, src string) (error, bool) {
	defer ln.Close()
	done := make(chan struct{}, 1)
	go ServeUpload(ln, exe, func() { done <- struct{}{} })
	c := dial()
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := Upload(ctx, c, src)
	select {
	case <-done:
		return err, true
	case <-time.After(3 * time.Second):
	}
	if err == nil {
		return nil, false
	}
	// The refused connection is read for refuseLinger more: a restart after that is one too.
	select {
	case <-done:
		return err, true
	case <-time.After(refuseLinger):
		return err, false
	}
}

func TestUploadReplacesTheBinary(t *testing.T) {
	const stageFor = "TEST_TUNNEL_ABANDON_UPLOAD"
	if exe := os.Getenv(stageFor); exe != "" {
		_, err := newUploadStage(exe) // process exit closes this stage without unlinking it
		requireNoError(t, err)
		return
	}
	dir := t.TempDir()
	exe := fakeBinary(t, dir, "v1")
	live, err := newUploadStage(exe)
	requireNoError(t, err)
	_, err = live.WriteString("still validating")
	requireNoError(t, err)
	requireNoError(t, live.Close())
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestUploadReplacesTheBinary$")
	child.Env = append(os.Environ(), stageFor+"="+exe)
	requireNoError(t, child.Run())
	requireNoError(t, os.WriteFile(exe+".new", []byte("another deployment"), 0o700))
	err, restarted := uploadOver(t, exe, fakeBinary(t, t.TempDir(), "v2"))
	requiref(t, err == nil && restarted, "upload: %v, restarted %v", err, restarted)
	if !isBuild(exe, "v2") {
		t.Fatal("exe is not the v2 build")
	}
	if staged, err := os.ReadFile(exe + ".new"); err != nil || string(staged) != "another deployment" {
		t.Fatalf("successful upload disturbed another staged file: %q, %v", staged, err)
	}
	if b, err := os.ReadFile(live.Name()); err != nil || string(b) != "still validating" {
		t.Fatalf("active upload disturbed: %q, %v", b, err)
	}
	entries, err := os.ReadDir(dir)
	requireNoError(t, err)
	var others []string
	for _, e := range entries {
		switch path := filepath.Join(dir, e.Name()); {
		case path == exe, path == exe+".new", path == live.Name():
		case runtime.GOOS == "windows" && isBuild(path, "v1"):
			// Windows keeps the replaced build aside, under a retired name the node's next start deletes (#32712).
		default:
			others = append(others, e.Name())
		}
	}
	if len(others) != 0 {
		t.Fatalf("upload left staging files: %v", others)
	}
}

// The file a tailcat upload replaces is the running node's own. Windows refuses a rename over a running program's
// file, so the upload failed there at its last step with "Access is denied" (#32712).
func TestUploadReplacesTheRunningNode(t *testing.T) {
	exe := runnableNode(t, t.TempDir(), "tunnel-test-node-v1")
	node := exec.Command(exe)
	requireNoError(t, node.Start())
	t.Cleanup(func() {
		_ = node.Process.Kill()
		_ = node.Wait()
	})
	v2 := runnableNode(t, t.TempDir(), "tunnel-test-node-v2")
	ln := listenLocal(t) // real sockets, where the other uploads here are in memory
	err, restarted := uploadThrough(ln, func() net.Conn { return dialLocal(t, ln) }, exe, v2)
	requiref(t, err == nil && restarted, "upload over the running node: %v, restarted %v", err, restarted)
	if b, err := os.ReadFile(exe); err != nil || !bytes.Contains(b, []byte("tunnel-test-node-v2")) {
		t.Fatalf("the running node's file was not replaced by v2: %v", err)
	}
}

// runnableNode is a real program at dir/personad (personad.exe on Windows, which runs no other name from a path), as
// writeProgram makes it.
func runnableNode(t *testing.T, dir, version string) string {
	t.Helper()
	name := "personad"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return writeProgram(t, filepath.Join(dir, name), version)
}

// writeProgram writes a real program at path: it prints version when the upload's check runs it with "version", and
// otherwise stays up as a node does.
func writeProgram(t *testing.T, path, version string) string {
	t.Helper()
	src := "package main\n\nimport (\n\t\"os\"\n\t\"time\"\n)\n\nfunc main() {\n" +
		"\tif len(os.Args) > 1 && os.Args[1] == \"version\" {\n\t\tos.Stdout.WriteString(" + strconv.Quote(version+"\n") + ")\n\t\treturn\n\t}\n" +
		"\ttime.Sleep(time.Minute)\n}\n"
	b, err := os.ReadFile(updatetest.ProgramSource(t, "personad", "", "", src))
	requireNoError(t, err)
	requireNoError(t, os.WriteFile(path, b, 0o755))
	return path
}

// A binary that does not run here (another architecture, truncated) never replaces the working one.
func TestUploadRefusesABinaryThatDoesNotRun(t *testing.T) {
	dir := t.TempDir()
	exe := fakeBinary(t, dir, "v1")
	bad := filepath.Join(t.TempDir(), "bad")
	requireNoError(t, os.WriteFile(bad, []byte("\x7fELF not really"), 0o755))
	err, restarted := uploadOver(t, exe, bad)
	requiref(t, err != nil && strings.Contains(err.Error(), "does not run here") && !restarted, "upload of a broken binary: %v, restarted %v", err, restarted)
	if !isBuild(exe, "v1") {
		t.Fatal("exe is not the v1 build it was")
	}
}

// A personad (it may run a hub or a manager too) never becomes persona-node over tailcat, whatever the hub sends.
func TestUploadKeepsPersonad(t *testing.T) {
	exe := updatetest.Program(t, "personad", "", "")
	before, _ := os.ReadFile(exe)
	err, restarted := uploadOver(t, exe, updatetest.Program(t, "persona-node", "", ""))
	if err == nil || !strings.Contains(err.Error(), "not replacing it with persona-node") || restarted {
		t.Fatalf("persona-node over personad: %v, restarted %v", err, restarted)
	}
	if after, _ := os.ReadFile(exe); !bytes.Equal(after, before) {
		t.Fatal("persona-node replaced personad")
	}
}

// A wrong checksum (or a short stream) is refused before anything is replaced.
func TestUploadChecksTheHeader(t *testing.T) {
	dir := t.TempDir()
	exe := fakeBinary(t, dir, "v1")
	staged := exe + ".new"
	requireNoError(t, os.WriteFile(staged, []byte("another deployment"), 0o700))
	for _, head := range []string{
		`{"size":10,"sha256":"00"}`,
		`{"size":0,"sha256":"` + strings.Repeat("0", 64) + `"}`,
		`{"size":5,"sha256":"` + strings.Repeat("0", 64) + `"}`,
	} {
		if err := install(bufio.NewReader(strings.NewReader(head+"\n")), exe); err == nil {
			t.Fatalf("installed invalid upload header %s", head)
		}
	}
	if got, err := os.ReadFile(staged); err != nil || string(got) != "another deployment" {
		t.Fatalf("interrupted upload disturbed the staged deployment: %q, %v", got, err)
	}
	if !isBuild(exe, "v1") {
		t.Fatal("exe is not the v1 build it was")
	}
}

type stagedBuffer struct {
	bytes.Buffer
	closeErr error
}

func (b *stagedBuffer) Close() error { return b.closeErr }

func TestReceiveReportsStagingCloseBeforeSizeOrDigest(t *testing.T) {
	var frame bytes.Buffer
	zw := gzip.NewWriter(&frame)
	_, err := zw.Write([]byte("x"))
	requireNoError(t, err)
	requireNoError(t, zw.Close())
	zr, err := gzip.NewReader(&frame)
	requireNoError(t, err)
	defer zr.Close()
	dst := &stagedBuffer{closeErr: errors.New("staging close failed")}
	if err := receiveBinary(zr, dst, 2, nil); !errors.Is(err, dst.closeErr) || err.Error() != "receive: staging close failed" {
		t.Fatalf("receive error = %v", err)
	}
}

// PERSONA_TEST_TAILCAT=1 exercises authorized and unauthorized peers over public DERP.
func TestTailcatEndToEnd(t *testing.T) {
	if os.Getenv("PERSONA_TEST_TAILCAT") != "1" {
		t.Skip("needs the network: PERSONA_TEST_TAILCAT=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	hk, hub := hubKey(t)
	p := filepath.Join(t.TempDir(), "tailcat.json")
	k, err := InitNodeKey(ctx, p, hub, "") // picks the closest region: the network part
	requireNoError(t, err)
	s := k.Server(t.Logf)
	s.Logf = Logf(t.Logf)
	defer s.Close()
	ln, err := s.Listen(ctx, "tcp", ":18662")
	requireNoError(t, err)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	up, err := s.Listen(ctx, "tcp", ":18663")
	requireNoError(t, err)
	exe := fakeBinary(t, t.TempDir(), "v1")
	upgraded := make(chan struct{}, 1)
	go ServeUpload(up, exe, func() { upgraded <- struct{}{} })

	// The address the node prints (no relay details in it) is the one its server answers to.
	ci, err := tailcat.ParseAddr(s.TailcatAddr())
	requireNoError(t, err)
	mine, _ := tailcat.ParseAddr(k.Addr())
	if !ci.ServerPublic.Equal(mine.ServerPublic) || !ci.ServerDiscoPublic.Equal(mine.ServerDiscoPublic) || !ci.PresharedKey.Equal(mine.PresharedKey) {
		t.Fatal("the printed address does not match the server's keys")
	}

	d := &Dialer{Key: hk.Key, Logf: t.Logf}
	defer d.Close()
	start := time.Now()
	c, err := d.Dial(ctx, string(k.Addr()), NodePort)
	requiref(t, err == nil, "hub dial: %v", err)
	t.Logf("tunnel up in %s", time.Since(start).Round(time.Millisecond))
	_, _ = io.WriteString(c, "{\"id\":\"1\"}\n")
	line, err := bufio.NewReader(c).ReadString('\n')
	requiref(t, err == nil && line == "{\"id\":\"1\"}\n", "echo: %q %v", line, err)
	c.Close()
	if path, err := d.Path(ctx, string(k.Addr())); err != nil {
		t.Errorf("path: %v", err)
	} else {
		t.Logf("path: %s", path)
	}

	uc, err := d.Dial(ctx, string(k.Addr()), UploadPort)
	requireNoError(t, err)
	if err := Upload(ctx, uc, fakeBinary(t, t.TempDir(), "v2")); err != nil {
		t.Fatalf("upload: %v", err)
	}
	uc.Close()
	select {
	case <-upgraded:
	case <-time.After(10 * time.Second):
		t.Fatal("no restart after the upload")
	}

	// Ports other than the node's two are not served.
	pctx, pcancel := context.WithTimeout(ctx, 10*time.Second) // filtered ports time out rather than refuse
	defer pcancel()
	if c, err := d.Dial(pctx, string(k.Addr()), 22); err == nil {
		c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err == nil {
			t.Fatal("port 22 answered on the node's address")
		}
		c.Close()
	}

	// A client with any other key: never let in.
	stranger := &Dialer{Key: key.NewNode(), Logf: t.Logf}
	defer stranger.Close()
	sctx, scancel := context.WithTimeout(ctx, 30*time.Second)
	defer scancel()
	if c, err := stranger.Dial(sctx, string(k.Addr()), NodePort); err == nil {
		c.Close()
		t.Fatal("a key the node does not list got in")
	}
}

// The hub and `personad hub tailcat-key` creating the key at once agree on one.
func TestHubKeyCreatedOnce(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tailcat-hub.json")
	const n = 8
	keys := make(chan string, n)
	for range n {
		go func() {
			k, err := LoadOrCreateHubKey(p)
			if err != nil {
				keys <- "error: " + err.Error()
				return
			}
			keys <- k.Public()
		}()
	}
	first := <-keys
	for range n - 1 {
		if k := <-keys; k != first {
			t.Fatalf("two keys: %s and %s", first, k)
		}
	}
	if k, _ := LoadOrCreateHubKey(p); k.Public() != first {
		t.Fatal("the file holds another key than the one handed out")
	}
}

// A key file copied in by hand (cp keeps 0644) is made the owner's only when read. Windows has no mode bits for that
// (#32500): the key is still read.
func TestKeyFileMadePrivate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tailcat-hub.json")
	if _, err := LoadOrCreateHubKey(p); err != nil {
		t.Fatal(err)
	}
	requireNoError(t, os.Chmod(p, 0o644))
	if _, err := LoadOrCreateHubKey(p); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); osproc.PosixFileMode && fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v after reading, want 0600", fi.Mode().Perm())
	}
}

// bigBinary is size bytes gzip cannot shrink: far more than the socket buffers hold, like a real personad.
func bigBinary(t *testing.T, size int) string {
	t.Helper()
	b := make([]byte, size)
	_, _ = rand.Read(b)
	p := filepath.Join(t.TempDir(), "personad-big")
	requireNoError(t, os.WriteFile(p, b, 0o755))
	return p
}

// A second upload receives the busy refusal even when its binary exceeds socket buffers.
func TestUploadOneAtATime(t *testing.T) {
	exe := fakeBinary(t, t.TempDir(), "v1")
	ln := listenLocal(t)
	defer ln.Close()
	go ServeUpload(ln, exe, nil)
	slow := dialLocal(t, ln) // holds the upload: never sends its header
	defer slow.Close()
	time.Sleep(200 * time.Millisecond)
	c := dialLocal(t, ln)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := Upload(ctx, c, bigBinary(t, 16<<20)); err == nil || !strings.Contains(err.Error(), "in progress") {
		t.Fatalf("second upload: %v, want turned away", err)
	}
}

// Draining a refused upload prevents a reset from swallowing its reply.
func TestRefusedUploadIsDrained(t *testing.T) {
	ln := listenLocal(t)
	defer ln.Close()
	go ServeUpload(ln, fakeBinary(t, t.TempDir(), "v1"), nil)
	c := dialLocal(t, ln)
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	body, _ := os.ReadFile(bigBinary(t, 16<<20))
	if _, err := c.Write(append([]byte(`{"size":-1,"sha256":""}`+"\n"), body...)); err != nil {
		t.Fatalf("send after the refusal: %v, want read and dropped", err)
	}
	if line, _ := bufio.NewReader(c).ReadString('\n'); !strings.Contains(line, "out of range") {
		t.Fatalf("answer %q, want the size refused", line)
	}
}

// The hub reads the answer while it sends: a node that refuses and closes at once (an older one) still says why.
func TestUploadHearsAnEarlyRefusal(t *testing.T) {
	ln := listenLocal(t)
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		_, _ = bufio.NewReader(c).ReadString('\n')
		_, _ = io.WriteString(c, `{"error":"size 1 out of range"}`+"\n")
		c.Close() // with the binary unread: a reset
	}()
	c := dialLocal(t, ln)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := Upload(ctx, c, bigBinary(t, 16<<20)); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Fatalf("upload: %v, want the node's reason", err)
	}
}

// The idle deadline frees a stalled upload so the next binary can install.
func TestStalledUploadIsDropped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exe := fakeBinary(t, t.TempDir(), "v1")
		// Made before the connection: on Windows it is a build that takes longer than the idle deadline (#32714).
		next := fakeBinary(t, t.TempDir(), "v2")
		ln := newPipeListener()
		defer ln.Close()
		go serveUpload(ln, exe, nil, 300*time.Millisecond)
		stalled := ln.dial()
		defer stalled.Close()
		_, _ = io.WriteString(stalled, `{"size":100,"sha256":"`+strings.Repeat("0", 64)+`"}`+"\n") // then nothing
		time.Sleep(time.Second)
		c := ln.dial()
		defer c.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := Upload(ctx, c, next); err != nil {
			t.Fatalf("upload after a stalled one: %v", err)
		}
		if !isBuild(exe, "v2") {
			t.Fatal("exe is not the v2 build")
		}
	})
}

func requireNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requiref(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
