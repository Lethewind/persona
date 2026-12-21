//go:build windows && (!node_shard || node_runtime)

package node

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/windows"
)

func TestRuntimeEndpointNameValidation(t *testing.T) {
	for _, suffix := range []string{strings.Repeat("a", 16), strings.Repeat("f", 64)} {
		if !validRuntimePipeName(runtimePipePrefix + suffix) {
			t.Fatalf("rejected %q", suffix)
		}
	}
	for _, name := range []string{"", "runtime.sock", runtimePipePrefix + strings.Repeat("a", 15),
		runtimePipePrefix + strings.Repeat("a", 65), runtimePipePrefix + strings.Repeat("A", 16),
		runtimePipePrefix + "0123456789abcdeg", runtimePipePrefix + "0123456789abcdef\n",
		runtimePipePrefix + "0123456789abcdef\r\n", runtimePipePrefix + "0123456789abcdef/other",
		runtimePipePrefix + "0123456789abcdef\x00", `\\server\pipe\persona-runtime-0123456789abcdef`} {
		if validRuntimePipeName(name) {
			t.Fatalf("accepted %q", name)
		}
	}
}

func TestRuntimeEndpointPublishAndCleanup(t *testing.T) {
	for _, kind := range []string{"directory", "symlink", "junction"} {
		t.Run(kind, func(t *testing.T) {
			testRuntimeEndpointPublishAndCleanup(t, runtimeEndpointStateDir(t, kind))
		})
	}
}

func testRuntimeEndpointPublishAndCleanup(t *testing.T, dir string) {
	path := filepath.Join(dir, "runtime.pipe")
	first := runtimePipePrefix + "0123456789abcdef"
	next := runtimePipePrefix + "fedcba9876543210"
	for _, name := range []string{first, next} {
		if err := publishRuntimePipe(path, name); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != name {
			t.Fatalf("endpoint = %q, %v", data, err)
		}
		if err := VerifyPrivateDirDACL(openWorkspaceDirectory(dir)); err != nil {
			t.Fatal(err)
		}
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		user, err := windows.GetCurrentProcessToken().GetTokenUser()
		if err != nil {
			t.Fatal(err)
		}
		if err := verifyDACLSIDs(sd.String(), map[string]bool{user.User.Sid.String(): true}, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := publishRuntimePipe(path, "arbitrary-path"); err == nil {
		t.Fatal("accepted invalid endpoint")
	}
	if err := clearRuntimePipe(path, first); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != next {
		t.Fatalf("old owner removed successor: %q, %v", data, err)
	}
	if err := clearRuntimePipe(path, next); err != nil {
		t.Fatal(err)
	}
	if err := clearRuntimePipe(path, next); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("endpoint still present: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "runtime.pipe.tmp-") {
			t.Fatalf("left temporary file %s", e.Name())
		}
	}
}

func TestRuntimeEndpointAtomicPublicationAndConcurrentCleanup(t *testing.T) {
	for _, kind := range []string{"directory", "symlink", "junction"} {
		t.Run(kind, func(t *testing.T) {
			testRuntimeEndpointAtomicPublicationAndConcurrentCleanup(t, runtimeEndpointStateDir(t, kind))
		})
	}
}

func testRuntimeEndpointAtomicPublicationAndConcurrentCleanup(t *testing.T, dir string) {
	path := filepath.Join(dir, "runtime.pipe")
	realPath := filepath.Join(openWorkspaceDirectory(dir), "runtime.pipe")
	first := runtimePipePrefix + "0123456789abcdef"
	next := runtimePipePrefix + "fedcba9876543210"
	if err := publishRuntimePipe(path, first); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			data, err := readRuntimeEndpointShared(path)
			if err != nil {
				t.Errorf("read during publication: %v", err)
				return
			}
			if string(data) != first && string(data) != next {
				t.Errorf("partial endpoint: %q", data)
				return
			}
		}
	}()
	for i := 0; i < 30; i++ {
		if err := publishRuntimePipe(path, next); err != nil {
			t.Error(err)
			break
		}
	}
	close(done)
	wg.Wait()
	for i := 0; i < 30; i++ {
		if err := publishRuntimePipe(path, first); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := clearRuntimePipe(realPath, first); err != nil {
				t.Error(err)
			}
		}()
		if err := publishRuntimePipe(path, next); err != nil {
			t.Error(err)
		}
		wg.Wait()
		data, err := os.ReadFile(path)
		if err != nil || string(data) != next {
			t.Fatalf("successor lost: %q, %v", data, err)
		}
	}
}

func TestRuntimeEndpointPublishFailurePreservesPrevious(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime.pipe")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := publishRuntimePipe(path, runtimePipePrefix+"0123456789abcdef"); err == nil {
		t.Fatal("replaced a directory")
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Fatalf("destination changed: %v, %v", info, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "runtime.pipe.tmp-") {
			t.Fatalf("left temporary file %s", e.Name())
		}
	}
}

func TestRuntimeEndpointListenerLifecycle(t *testing.T) {
	for _, kind := range []string{"directory", "symlink", "junction"} {
		t.Run(kind, func(t *testing.T) {
			testRuntimeEndpointListenerLifecycle(t, runtimeEndpointStateDir(t, kind))
		})
	}
}

func testRuntimeEndpointListenerLifecycle(t *testing.T, dir string) {
	rh := NewRuntimeHost("test", dir, filepath.Join(dir, "runtime.sock"))
	rh.logger = log.New(io.Discard, "", 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rh.listenPipe(ctx)
	path := filepath.Join(dir, "runtime.pipe")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != rh.PipeName() || !validRuntimePipeName(string(data)) {
		t.Fatalf("listener endpoint: %q, %v", data, err)
	}
	cancel()
	rh.WaitClosed()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("shutdown left endpoint: %v", err)
	}
	next := NewRuntimeHost("test", dir, filepath.Join(dir, "runtime.sock"))
	next.logger = rh.logger
	next.SetHandoverPipe(rh.PipeName())
	nextCtx, nextCancel := context.WithCancel(context.Background())
	defer func() { nextCancel(); next.WaitClosed() }()
	next.listenPipe(nextCtx)
	data, err = os.ReadFile(path)
	if err != nil || string(data) != next.PipeName() || next.PipeName() != rh.PipeName() {
		t.Fatalf("handover endpoint: %q, %v", data, err)
	}
}

// Match Node.js: its Windows file reads permit replacement while the old file is open.
func readRuntimeEndpointShared(path string) ([]byte, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	return io.ReadAll(f)
}
