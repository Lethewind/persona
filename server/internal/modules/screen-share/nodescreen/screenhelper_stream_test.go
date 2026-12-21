package nodescreen

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

// The fake helper: this test binary re-executed with PERSONA_STREAM_HELPER set. In "stream" mode it connects back to
// the node's address, says the token as its first line, then echoes what it reads; in "wrongtoken" it says the wrong
// one; in "silent" it exits at once; in "preflight" it answers the --preflight lines.
func TestStreamHelperProcess(t *testing.T) {
	mode := os.Getenv("PERSONA_STREAM_HELPER")
	if mode == "" {
		return
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	flag := func(name string) string {
		for i, a := range args {
			if a == name && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	switch mode {
	case "preflight":
		_, _ = os.Stdout.WriteString("screen_recording: " + os.Getenv("PERSONA_STREAM_HELPER_PERMISSION") + "\n")
		_, _ = os.Stdout.WriteString("codecs: " + os.Getenv("PERSONA_STREAM_HELPER_CODECS") + "\n")
		os.Exit(0)
	case "silent":
		os.Exit(0)
	}
	conn, err := net.Dial("tcp", flag("--connect"))
	if err != nil {
		os.Exit(3)
	}
	defer conn.Close()
	if mode == "wrongtoken" {
		_, _ = io.WriteString(conn, "not-the-token\n")
		// Hold the connection until the node closes it (or the deadline passes), so the node reads the line itself
		// instead of an immediate end of stream. No fixed sleep.
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	if _, err := io.WriteString(conn, flag("--token")+"\n"); err != nil {
		os.Exit(4)
	}
	// Echo, so the test can prove the stream carries bytes after the token line.
	buf := make([]byte, 4096)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if _, werr := conn.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// fakeStreamHelper makes streamHelperCommand run this test binary as the helper, and counts how often it ran.
func fakeStreamHelper(t *testing.T, mode string, env ...string) *atomic.Int32 {
	t.Helper()
	old := streamHelperCommand
	runs := &atomic.Int32{}
	streamHelperCommand = func(_ string, args ...string) *exec.Cmd {
		runs.Add(1)
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=TestStreamHelperProcess", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "PERSONA_STREAM_HELPER="+mode)
		cmd.Env = append(cmd.Env, env...)
		return cmd
	}
	t.Cleanup(func() { streamHelperCommand = old })
	return runs
}

func TestDialStreamHelperCarriesTheStreamAfterTheToken(t *testing.T) {
	fakeStreamHelper(t, "stream")
	conn, err := dialStreamHelper(context.Background(), "persona-screen")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "ping\n"); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || line != "ping\n" {
		t.Fatalf("echo: %q %v", line, err)
	}
}

func TestDialStreamHelperRefusesAWrongToken(t *testing.T) {
	fakeStreamHelper(t, "wrongtoken")
	if _, err := dialStreamHelper(context.Background(), "persona-screen"); err == nil {
		t.Fatal("a helper that does not say the token is refused")
	}
}

func TestDialStreamHelperFailsWhenNothingConnects(t *testing.T) {
	fakeStreamHelper(t, "silent")
	swap(t, &streamHelperWait, 400*time.Millisecond)
	if _, err := dialStreamHelper(context.Background(), "persona-screen"); err == nil {
		t.Fatal("no connection within the wait: an error, not a stream")
	}
}

func TestRunStreamPreflightReadsPermissionAndCodecs(t *testing.T) {
	fakeStreamHelper(t, "preflight", "PERSONA_STREAM_HELPER_PERMISSION=granted", "PERSONA_STREAM_HELPER_CODECS=hevc, h264")
	answer := runStreamPreflight(context.Background(), "persona-screen")
	if answer.permission != "granted" {
		t.Fatalf("permission: %q", answer.permission)
	}
	if len(answer.codecs) != 2 || answer.codecs[0] != "hevc" || answer.codecs[1] != "h264" {
		t.Fatalf("codecs: %v", answer.codecs)
	}

	fakeStreamHelper(t, "preflight", "PERSONA_STREAM_HELPER_PERMISSION=missing", "PERSONA_STREAM_HELPER_CODECS=")
	if a := runStreamPreflight(context.Background(), "persona-screen"); a.permission != "missing" || len(a.codecs) != 1 {
		t.Fatalf("missing permission, the default codec: %+v", a)
	}

	fakeStreamHelper(t, "silent")
	if a := runStreamPreflight(context.Background(), "persona-screen"); a.permission != "unknown" {
		t.Fatalf("no answer is unknown, never a guess: %+v", a)
	}
}

func TestStreamScreenVideoReportIsCachedAndNilWithoutAHelper(t *testing.T) {
	runs := fakeStreamHelper(t, "preflight", "PERSONA_STREAM_HELPER_PERMISSION=granted", "PERSONA_STREAM_HELPER_CODECS=h264")
	swap(t, &screenStreamHelper, func() string { return "persona-screen" })
	swap(t, &streamPreflights, &streamPreflightCache{ttl: time.Minute})
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		v := streamScreenVideoReport(ctx)
		if v == nil || v.Version != screenVideoVersion || v.Permission != "granted" || len(v.Codecs) != 1 || v.Codecs[0] != "h264" {
			t.Fatalf("screen_video: %+v", v)
		}
	}
	if runs.Load() != 1 {
		t.Fatalf("preflight ran %d times for two asks", runs.Load())
	}

	swap(t, &screenStreamHelper, func() string { return "" })
	if v := streamScreenVideoReport(ctx); v != nil {
		t.Fatalf("no helper: no screen_video, got %+v", v)
	}
}

func TestServiceWiresTheStreamHelperWhereItIsSupported(t *testing.T) {
	swap(t, &streamHelperSupported, func() bool { return false })
	if s := New(nil); s.screenStart != nil {
		t.Fatal("not supported: no video helper starter")
	}
	swap(t, &streamHelperSupported, func() bool { return true })
	if s := New(nil); s.screenStart == nil {
		t.Fatal("supported: the stream helper starter is wired")
	}
}
