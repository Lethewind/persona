package adbnode

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// fakeADBPath points Runner at the POSIX fake adb script in testdata.
func fakeADBPath(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake adb script is POSIX shell")
	}
	p := filepath.Join("testdata", "fake_adb.sh")
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func newTestRunner(t *testing.T, uiMode string) *Runner {
	t.Helper()
	t.Setenv("FAKE_UI_MODE", uiMode)
	r := New(fakeADBPath(t))
	r.Sleep = func(ctx context.Context, d time.Duration) error { return nil }
	return r
}

func TestDevicesParse(t *testing.T) {
	r := newTestRunner(t, "menu")
	res := r.Devices(context.Background())
	if !res.OK {
		t.Fatalf("devices failed: %s", res.Message)
	}
	if len(res.Devices) != 2 {
		t.Fatalf("got %d devices: %+v", len(res.Devices), res.Devices)
	}
	if res.Devices[1].Serial != "10.0.0.5:37123" || res.Devices[1].Model != "Mi_Test" {
		t.Fatalf("second device wrong: %+v", res.Devices[1])
	}
	if res.ADBVersion == "" {
		t.Fatal("adb version not captured")
	}
}

func TestShellArgv(t *testing.T) {
	r := newTestRunner(t, "menu")
	res := r.Shell(context.Background(), "emulator-5554", []string{"input", "tap", "100", "200"}, 5, 4096)
	if !res.OK {
		t.Fatalf("shell failed: %v %s", res.ExitCode, res.Message)
	}
}

func TestScreenshotPNG(t *testing.T) {
	r := newTestRunner(t, "menu")
	res := r.Screenshot(context.Background(), "emulator-5554")
	if !res.OK {
		t.Fatalf("screenshot failed: %s", res.Message)
	}
	if res.DataKind != "png" || len(res.DataB64) < 40 {
		t.Fatalf("bad screenshot result kind=%s len=%d", res.DataKind, len(res.DataB64))
	}
}

func TestInputTextMenuFlow(t *testing.T) {
	r := newTestRunner(t, "menu")
	rep := r.InputText(context.Background(), TextOptions{
		Serial: "10.0.0.5:37123", Text: "年终总结", X: 540, Y: 1200,
	})
	if !rep.OK {
		t.Fatalf("text flow failed: %s steps=%+v", rep.Message, rep.Steps)
	}
	if rep.Path != "menu" {
		t.Fatalf("path = %s want menu", rep.Path)
	}
	if rep.Menu == nil || rep.Menu.X != 270 || rep.Menu.Y != 1730 {
		t.Fatalf("menu target wrong: %+v", rep.Menu)
	}
	if rep.Clipboard != "cmd_clipboard" {
		t.Fatalf("clipboard method = %q", rep.Clipboard)
	}
}

func TestInputTextMenuMissingFallsBackToADBKeyboard(t *testing.T) {
	r := newTestRunner(t, "nomenu")
	rep := r.InputText(context.Background(), TextOptions{
		Serial: "d", Text: "abc", X: 1, Y: 2, UseADBKeyboard: true,
	})
	if !rep.OK {
		t.Fatalf("expected adbkeyboard fallback success, got %s", rep.Message)
	}
	if rep.Path != "adbkeyboard" {
		t.Fatalf("path = %s want adbkeyboard", rep.Path)
	}
}

func TestMissingADB(t *testing.T) {
	r := New("/nonexistent/adb-bin")
	res := r.Devices(context.Background())
	if res.OK || res.Error != "adb_missing" {
		t.Fatalf("expected adb_missing, got %+v", res)
	}
}

func TestResolveADBWellKnownHomePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	adb := filepath.Join(home, "Android/Sdk/platform-tools/adb")
	if err := os.MkdirAll(filepath.Dir(adb), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adb, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := New("")
	r.LookPath = func(string) (string, error) { return "", ErrADBMissing }
	got, err := r.resolveADB()
	if err != nil {
		t.Fatalf("resolveADB: %v", err)
	}
	if got != adb {
		t.Fatalf("resolved %q want %q", got, adb)
	}
}

func TestResolveADBExplicitWins(t *testing.T) {
	r := New("/custom/adb")
	r.LookPath = func(string) (string, error) {
		t.Fatal("LookPath must not be called when ADBPath is set")
		return "", nil
	}
	got, err := r.resolveADB()
	if err != nil || got != "/custom/adb" {
		t.Fatalf("got %q %v", got, err)
	}
}

func TestParseMDNSServices(t *testing.T) {
	raw := "List of discovered mdns services\n" +
		"adb-ABCD1234._adb-tls-connect._tcp\t_adb-tls-connect._tcp\t10.254.72.195:37123\n" +
		"adb-PAIR99._adb-tls-pairing._tcp _adb-tls-pairing._tcp 10.254.72.195:39999\n" +
		"garbage line without endpoint\n"
	got := parseMDNSServices(raw)
	if len(got) != 2 {
		t.Fatalf("got %d services: %+v", len(got), got)
	}
	if got[0].Address != "10.254.72.195:37123" || got[0].Type != "_adb-tls-connect._tcp" {
		t.Fatalf("first service wrong: %+v", got[0])
	}
	if got[1].Address != "10.254.72.195:39999" {
		t.Fatalf("pairing service wrong: %+v", got[1])
	}
	// dedupe
	if len(parseMDNSServices(raw+"adb-X _adb-tls-connect._tcp 10.254.72.195:37123\n")) != 2 {
		t.Fatal("duplicate endpoint not deduped")
	}
}

func TestMDNServicesFakeADB(t *testing.T) {
	r := newTestRunner(t, "menu")
	res := r.MDNServices(context.Background())
	if !res.OK {
		t.Fatalf("mdns failed: %s %s", res.Error, res.Message)
	}
	if len(res.Services) != 2 {
		t.Fatalf("expected 2 services, got %+v", res.Services)
	}
}

func TestConnectValidatesEndpoint(t *testing.T) {
	r := New(fakeADBPath(t))
	for _, bad := range []string{"", "192.168.1.5", "192.168.1.5:abc", ":34897", "192.168.1.5:"} {
		res := r.Connect(context.Background(), bad)
		if res.OK || res.Error != "bad_args" {
			t.Fatalf("Connect(%q) = %+v, want bad_args", bad, res)
		}
	}
	res := r.Connect(context.Background(), "10.254.72.195:34897")
	if !res.OK {
		t.Fatalf("Connect valid endpoint failed: %s %s", res.Error, res.Message)
	}
}
