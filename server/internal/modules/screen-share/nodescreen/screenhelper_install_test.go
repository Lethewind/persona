package nodescreen

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The module's service is the optional installer capability the node dispatches screen.helper_install to.
var _ screenport.HelperInstaller = (*Service)(nil)

func gzipForTest(t *testing.T, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func gunzipForTest(t *testing.T, gz []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(zr); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// serveHelper stands in for the release site and returns the install source the hub would hand the node.
func serveHelper(t *testing.T, gz []byte) (streamInstallSource, func()) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(gz) }))
	bin := gunzipForTest(t, gz)
	sum := sha256.Sum256(gz)
	binSum := sha256.Sum256(bin)
	return streamInstallSource{
		URLs:         []string{srv.URL + "/persona-screen-windows-amd64.exe.gz"},
		Size:         int64(len(gz)),
		SHA256:       hex.EncodeToString(sum[:]),
		BinarySHA256: hex.EncodeToString(binSum[:]),
	}, srv.Close
}

// withInstallSandbox points the installer at a temp dir and makes it believe it runs on Windows.
func withInstallSandbox(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldDir, oldName, oldVersion, oldRename := screenport.HelperCopyDir, streamHelperName, streamHelperVersion, streamHelperRename
	oldBusy, oldResolve, oldSupported := streamHelperBusy, screenStreamHelper, streamHelperSupported
	oldSidecarRename := streamSidecarRename
	oldEnv, hadEnv := os.LookupEnv(screenStreamHelperEnv)
	screenport.HelperCopyDir = func() string { return dir }
	streamHelperName = func() string { return "persona-screen.exe" }
	streamHelperVersion = func(context.Context, string) (string, error) {
		return fmt.Sprintf("persona-screen 0.1.0 (wire %d)", screenVideoVersion), nil
	}
	streamHelperRename = os.Rename
	streamSidecarRename = os.Rename
	streamHelperBusy = func(error) bool { return false }
	// The sandbox has no helper of its own, but PERSONA_SCREEN_HELPER still names one, as it does on a real computer.
	screenStreamHelper = func() string {
		if p := strings.TrimSpace(os.Getenv(screenStreamHelperEnv)); p != "" && streamHelperFile(p) {
			return p
		}
		return ""
	}
	streamHelperSupported = func() bool { return true }
	_ = os.Unsetenv(screenStreamHelperEnv)
	t.Cleanup(func() {
		screenport.HelperCopyDir, streamHelperName, streamHelperVersion, streamHelperRename = oldDir, oldName, oldVersion, oldRename
		streamHelperBusy, screenStreamHelper, streamHelperSupported = oldBusy, oldResolve, oldSupported
		streamSidecarRename = oldSidecarRename
		if hadEnv {
			_ = os.Setenv(screenStreamHelperEnv, oldEnv)
		} else {
			_ = os.Unsetenv(screenStreamHelperEnv)
		}
		streamPreflights.reset()
		streamHelperIdentities.reset()
	})
	return dir
}

// installErrorCode returns the rpc error code of a failed install, insisting the error is one.
func installErrorCode(t *testing.T, err error) string {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want *rpc.Error", err)
	}
	return re.Code
}

// seedStreamPreflight puts an answer in the preflight cache, as a node that has already probed its helper holds it.
func seedStreamPreflight(t *testing.T) {
	t.Helper()
	streamPreflights.mu.Lock()
	defer streamPreflights.mu.Unlock()
	streamPreflights.helper, streamPreflights.at = "persona-screen.exe", time.Now()
	streamPreflights.value = streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
}

func streamPreflightIsReset() bool {
	streamPreflights.mu.Lock()
	defer streamPreflights.mu.Unlock()
	return streamPreflights.helper == "" && streamPreflights.at.IsZero() && streamPreflights.value.permission == ""
}

// seedStreamIdentity puts an identity in the cache, as a status answer that has already learned one holds it.
func seedStreamIdentity(t *testing.T) {
	t.Helper()
	streamHelperIdentities.mu.Lock()
	defer streamHelperIdentities.mu.Unlock()
	streamHelperIdentities.key = streamHelperFileKey{path: "persona-screen.exe", size: 1, modTime: time.Now()}
	streamHelperIdentities.sum, streamHelperIdentities.hashed = strings.Repeat("a", 64), true
	streamHelperIdentities.line, streamHelperIdentities.probed = "persona-screen 0.1.0 (wire 1)", true
}

func streamIdentityIsReset() bool {
	streamHelperIdentities.mu.Lock()
	defer streamHelperIdentities.mu.Unlock()
	c := streamHelperIdentities
	return c.key == (streamHelperFileKey{}) && c.sum == "" && c.line == "" && !c.hashed && !c.probed
}

func TestStreamHelperInstallVerifiesThenInstalls(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()

	state, err := streamHelperInstall(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if state.Version != "0.1.0" || state.SHA256 != src.BinarySHA256 {
		t.Fatalf("state = %+v", state)
	}
	got, err := os.ReadFile(filepath.Join(dir, "persona-screen.exe"))
	if err != nil || string(got) != "MZ fake helper" {
		t.Fatalf("installed bytes = %q, %v", got, err)
	}
	side, err := readStreamSidecar()
	if err != nil || side.SHA256 != src.BinarySHA256 {
		t.Fatalf("sidecar = %+v, %v", side, err)
	}
}

func TestStreamHelperInstallRefusesAWrongArchiveHash(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	src.SHA256 = strings.Repeat("0", 64)

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "checksum_mismatch" {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "persona-screen.exe")); !os.IsNotExist(statErr) {
		t.Fatalf("nothing may be installed, stat = %v", statErr)
	}
}

func TestStreamHelperInstallRefusesAWrongBinaryHash(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	src.BinarySHA256 = strings.Repeat("0", 64)

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "checksum_mismatch" {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "persona-screen.exe")); !os.IsNotExist(statErr) {
		t.Fatalf("nothing may be installed, stat = %v", statErr)
	}
	// The download and the unpacked binary are cleaned up: a refused install leaves nothing behind.
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("left behind = %v, %v", entries, err)
	}
}

func TestStreamHelperInstallRefusesAnotherBinary(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	streamHelperVersion = func(context.Context, string) (string, error) { return "something-else 1.0", nil }

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "bad_helper" {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamHelperInstallReportsBusyWhenTheTargetIsInUse(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	streamHelperRename = func(string, string) error { return errors.New("The process cannot access the file") }
	streamHelperBusy = func(error) bool { return true }

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "busy" {
		t.Fatalf("err = %v", err)
	}
}

// A swap that is not a sharing problem is permanent: answering busy would make the hub retry forever.
func TestStreamHelperInstallReportsInstallFailureOnAnUnclassifiedSwapError(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	swapErr := errors.New("a directory sits where persona-screen.exe should go")
	streamHelperRename = func(string, string) error { return swapErr }
	streamHelperBusy = func(error) bool { return false }

	_, err := streamHelperInstall(context.Background(), src)
	if installErrorCode(t, err) != "install_failed" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), swapErr.Error()) {
		t.Fatalf("err = %v, want the OS error text", err)
	}
}

// Either swap failure reaches the node's log with the OS error text, so a stuck install can be diagnosed.
func TestInstallHelperLogsTheSwapError(t *testing.T) {
	for _, tc := range []struct {
		name string
		busy bool
		want string
	}{
		{"in use", true, "busy"},
		{"permanent", false, "install_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withInstallSandbox(t)
			src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
			defer closeSrv()
			swapErr := errors.New("swap: the process cannot access the file")
			streamHelperRename = func(string, string) error { return swapErr }
			streamHelperBusy = func(error) bool { return tc.busy }
			var logged []string
			s := &Service{logf: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }}
			raw, err := json.Marshal(src)
			if err != nil {
				t.Fatal(err)
			}

			_, err = s.InstallHelper(context.Background(), raw)
			if installErrorCode(t, err) != tc.want {
				t.Fatalf("err = %v, want %s", err, tc.want)
			}
			if !strings.Contains(err.Error(), swapErr.Error()) {
				t.Fatalf("err = %v, want the OS error text", err)
			}
			if !strings.Contains(strings.Join(logged, "\n"), swapErr.Error()) {
				t.Fatalf("logged = %q, want the OS error text", logged)
			}
		})
	}
}

// Two installs share fixed staging paths, so the second one is refused before it touches a file.
func TestStreamHelperInstallAnswersBusyWhileAnotherInstallRuns(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	streamInstallLock <- struct{}{}
	defer func() { <-streamInstallLock }()

	_, err := streamHelperInstall(context.Background(), src)
	if installErrorCode(t, err) != "busy" {
		t.Fatalf("err = %v", err)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("a busy install must touch nothing; left behind = %v, %v", entries, readErr)
	}
}

func TestStreamHelperInstallReleasesTheLockAfterAnInstall(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()

	for i := 0; i < 2; i++ {
		if _, err := streamHelperInstall(context.Background(), src); err != nil {
			t.Fatalf("install %d: %v", i+1, err)
		}
	}
	got, err := os.ReadFile(filepath.Join(dir, "persona-screen.exe"))
	if err != nil || string(got) != "MZ fake helper" {
		t.Fatalf("installed bytes = %q, %v", got, err)
	}
}

func TestStreamInstallURL(t *testing.T) {
	for _, tc := range []struct {
		raw string
		ok  bool
	}{
		{"https://example.com/persona-screen.exe.gz", true},
		{"http://example.com/persona-screen.exe.gz", true},
		{"HTTPS://Example.COM/persona-screen.exe.gz", true},
		{"HTTP://127.0.0.1:8080/x.gz", true},
		{"file:///tmp/persona-screen.gz", false},
		{"ftp://example.com/x.gz", false},
		{"https://", false},
		{"http:///x.gz", false},
		{"/persona-screen.exe.gz", false},
		{"", false},
	} {
		if _, err := streamInstallURL(tc.raw); (err == nil) != tc.ok {
			t.Errorf("streamInstallURL(%q) = %v, want ok=%v", tc.raw, err, tc.ok)
		}
	}
	// What the validator accepts is the trimmed address, and that is what the download must use.
	u, err := streamInstallURL(" \t" + "https://example.com/persona-screen.exe.gz" + "\n")
	if err != nil || u.String() != "https://example.com/persona-screen.exe.gz" {
		t.Errorf("streamInstallURL with surrounding whitespace = %v, %v", u, err)
	}
}

func TestStreamHelperInstallAcceptsAnUppercaseScheme(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	src.URLs = []string{"HTTP" + strings.TrimPrefix(src.URLs[0], "http")}

	if _, err := streamHelperInstall(context.Background(), src); err != nil {
		t.Fatalf("err = %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "persona-screen.exe"))
	if err != nil || string(got) != "MZ fake helper" {
		t.Fatalf("installed bytes = %q, %v", got, err)
	}
}

func TestStreamHelperInstallRefusesAnAddressWithoutAHost(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	src.URLs = []string{"https:///persona-screen-windows-amd64.exe.gz"}

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "bad_request" {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamHelperInstallRefusesANonHTTPAddress(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	src.URLs = []string{"file:///tmp/persona-screen.gz"}

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "bad_request" {
		t.Fatalf("err = %v", err)
	}
}

// A site that serves the .gz with Content-Encoding: gzip must not have it decompressed on the way in: the size and
// hash checks are about the archive.
func TestStreamHelperInstallKeepsAGzipEncodedDownloadAsItIs(t *testing.T) {
	dir := withInstallSandbox(t)
	gz := gzipForTest(t, []byte("MZ fake helper"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Accept-Encoding"); got != "identity" {
			t.Errorf("Accept-Encoding = %q, want identity", got)
		}
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(gz)
	}))
	defer srv.Close()
	sum, binSum := sha256.Sum256(gz), sha256.Sum256([]byte("MZ fake helper"))
	src := streamInstallSource{
		URLs:         []string{srv.URL + "/persona-screen-windows-amd64.exe.gz"},
		Size:         int64(len(gz)),
		SHA256:       hex.EncodeToString(sum[:]),
		BinarySHA256: hex.EncodeToString(binSum[:]),
	}

	if _, err := streamHelperInstall(context.Background(), src); err != nil {
		t.Fatalf("err = %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "persona-screen.exe"))
	if err != nil || string(got) != "MZ fake helper" {
		t.Fatalf("installed bytes = %q, %v", got, err)
	}
}

func TestCheckStreamInstallRedirect(t *testing.T) {
	for _, tc := range []struct {
		name string
		via  []string
		to   string
		ok   bool
	}{
		{"https to https", []string{"https://example.com/a"}, "https://cdn.example.com/b", true},
		{"http to http", []string{"http://example.com/a"}, "http://cdn.example.com/b", true},
		{"http up to https", []string{"http://example.com/a"}, "https://cdn.example.com/b", true},
		{"https down to http", []string{"https://example.com/a"}, "http://cdn.example.com/b", false},
		{"https down after an https hop", []string{"https://example.com/a", "https://cdn.example.com/b"}, "http://plain.example.com/c", false},
		{"to a file", []string{"https://example.com/a"}, "file:///tmp/b", false},
		{"to an address without a host", []string{"http://example.com/a"}, "http:///b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var via []*http.Request
			for _, raw := range tc.via {
				req, err := http.NewRequest(http.MethodGet, raw, nil)
				if err != nil {
					t.Fatal(err)
				}
				via = append(via, req)
			}
			req, err := http.NewRequest(http.MethodGet, tc.to, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkStreamInstallRedirect(req, via); (err == nil) != tc.ok {
				t.Fatalf("checkStreamInstallRedirect(-> %s) = %v, want ok=%v", tc.to, err, tc.ok)
			}
		})
	}
	// The redirect limit stays: a redirect loop ends instead of spinning.
	req, err := http.NewRequest(http.MethodGet, "https://example.com/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkStreamInstallRedirect(req, make([]*http.Request, 10)); err == nil {
		t.Fatal("ten redirects must stop the download")
	}
}

func TestStreamHelperInstallRefusesAnHTTPSDowngrade(t *testing.T) {
	withInstallSandbox(t)
	gz := gzipForTest(t, []byte("MZ fake helper"))
	var plainHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		plainHits.Add(1)
		_, _ = w.Write(gz)
	}))
	defer plain.Close()
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/persona-screen-windows-amd64.exe.gz", http.StatusFound)
	}))
	defer secure.Close()

	// Trust the test server's certificate but keep the package client's own redirect rule.
	oldClient := streamInstallClient
	streamInstallClient = &http.Client{Transport: secure.Client().Transport, CheckRedirect: oldClient.CheckRedirect}
	t.Cleanup(func() { streamInstallClient = oldClient })

	sum, binSum := sha256.Sum256(gz), sha256.Sum256([]byte("MZ fake helper"))
	src := streamInstallSource{
		URLs:         []string{secure.URL + "/persona-screen-windows-amd64.exe.gz"},
		Size:         int64(len(gz)),
		SHA256:       hex.EncodeToString(sum[:]),
		BinarySHA256: hex.EncodeToString(binSum[:]),
	}

	_, err := streamHelperInstall(context.Background(), src)
	if installErrorCode(t, err) != "download_failed" {
		t.Fatalf("err = %v", err)
	}
	if plainHits.Load() != 0 {
		t.Fatalf("the downgraded address was tried %d times", plainHits.Load())
	}
}

func TestStreamHelperInstallReportsDownloadFailure(t *testing.T) {
	withInstallSandbox(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}))
	defer srv.Close()
	src := streamInstallSource{
		URLs:         []string{srv.URL + "/persona-screen-windows-amd64.exe.gz"},
		Size:         10,
		SHA256:       strings.Repeat("a", 64),
		BinarySHA256: strings.Repeat("b", 64),
	}

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "download_failed" {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamHelperInstallReportsInstallFailure(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	// The helper copy directory cannot be created: its parent is a regular file.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	screenport.HelperCopyDir = func() string { return filepath.Join(blocker, "bin") }

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "install_failed" {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamHelperInstallReportsACorruptArchiveAsAChecksumMismatch(t *testing.T) {
	withInstallSandbox(t)
	notGzip := []byte("this is not a gzip archive")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(notGzip) }))
	defer srv.Close()
	sum := sha256.Sum256(notGzip)
	src := streamInstallSource{
		URLs:         []string{srv.URL + "/persona-screen-windows-amd64.exe.gz"},
		Size:         int64(len(notGzip)),
		SHA256:       hex.EncodeToString(sum[:]),
		BinarySHA256: strings.Repeat("b", 64),
	}

	if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "checksum_mismatch" {
		t.Fatalf("err = %v", err)
	}
}

// A local file error is not an integrity failure: the hub must not read it as "this build is wrong".
func TestStreamHelperInstallReportsAFileErrorAsAnInstallFailure(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	// The unpacked binary cannot be written: a directory sits at its path.
	staged := filepath.Join(dir, streamHelperStagedName())
	if err := os.MkdirAll(filepath.Join(staged, "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := streamHelperInstall(context.Background(), src)
	if installErrorCode(t, err) != "install_failed" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), staged) {
		t.Fatalf("err = %v, want the OS error text", err)
	}
}

// The unpacked size is checked against the limit itself, not left to a later hash mismatch. The limit is a parameter,
// so this test unpacks a few kilobytes instead of the production 128 MiB.
func TestGunzipStreamArchiveRefusesAnOversizedBinary(t *testing.T) {
	if streamInstallMax != 128<<20 {
		t.Fatalf("streamInstallMax = %d, want the production limit of 128 MiB", streamInstallMax)
	}
	dir := t.TempDir()
	const limit = 4096
	archive := filepath.Join(dir, "helper.gz")
	if err := os.WriteFile(archive, gzipForTest(t, make([]byte, limit+1)), 0o644); err != nil {
		t.Fatal(err)
	}

	err := gunzipStreamArchive(archive, filepath.Join(dir, "helper.exe"), strings.Repeat("a", 64), limit)
	if err == nil {
		t.Fatal("an archive that unpacks past the limit must fail")
	}
	if !strings.Contains(err.Error(), strconv.Itoa(limit)) {
		t.Fatalf("err = %v, want it to name the %d byte limit", err, limit)
	}
}

// The production limit still lets an ordinary build through.
func TestGunzipStreamArchiveUnpacksUnderTheProductionLimit(t *testing.T) {
	dir := t.TempDir()
	bin := []byte("MZ fake helper")
	archive := filepath.Join(dir, "helper.gz")
	if err := os.WriteFile(archive, gzipForTest(t, bin), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(bin)
	dest := filepath.Join(dir, "helper.exe")

	if err := gunzipStreamArchive(archive, dest, hex.EncodeToString(sum[:]), streamInstallMax); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != string(bin) {
		t.Fatalf("unpacked bytes = %q, %v", got, err)
	}
}

// The sidecar is staged before the swap, so a record that cannot be written leaves the running binary alone.
func TestStreamHelperInstallStagesTheSidecarBeforeTheSwap(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	target := filepath.Join(dir, "persona-screen.exe")
	sidecar := target + ".json"
	if err := os.WriteFile(target, []byte("old helper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sidecar, []byte(`{"version":"0.0.1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// The sidecar's temp file cannot be written: a directory sits at its path.
	if err := os.MkdirAll(filepath.Join(sidecar+".new", "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := streamHelperInstall(context.Background(), src)
	if installErrorCode(t, err) != "install_failed" {
		t.Fatalf("err = %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "old helper" {
		t.Fatalf("the binary must not be swapped: %q, %v", got, err)
	}
	if got, err := os.ReadFile(sidecar); err != nil || string(got) != `{"version":"0.0.1"}` {
		t.Fatalf("the sidecar must not change: %q, %v", got, err)
	}
}

func TestStreamHelperInstallRemovesTheStagedSidecarWhenTheSwapFails(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	sidecarTmp := streamHelperSidecarPath() + ".new"
	streamHelperRename = func(string, string) error {
		if _, err := os.Stat(sidecarTmp); err != nil {
			t.Errorf("the sidecar must be staged before the swap: %v", err)
		}
		return errors.New("swap refused")
	}

	_, err := streamHelperInstall(context.Background(), src)
	if installErrorCode(t, err) != "install_failed" {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(sidecarTmp); !os.IsNotExist(statErr) {
		t.Fatalf("the staged sidecar must be removed, stat = %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "persona-screen.exe")); !os.IsNotExist(statErr) {
		t.Fatalf("nothing may be installed, stat = %v", statErr)
	}
}

// The new binary is already in place when the sidecar cannot be renamed over: say so, and drop the cached preflight.
func TestStreamHelperInstallResetsThePreflightCacheWhenTheSidecarCannotBePlaced(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	if err := os.MkdirAll(filepath.Join(streamHelperSidecarPath(), "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	seedStreamPreflight(t)
	seedStreamIdentity(t)

	_, err := streamHelperInstall(context.Background(), src)
	if installErrorCode(t, err) != "install_failed" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "installed") {
		t.Fatalf("err = %v, want it to say the binary is already installed", err)
	}
	if got, err := os.ReadFile(streamHelperTarget()); err != nil || string(got) != "MZ fake helper" {
		t.Fatalf("the new binary stays installed: %q, %v", got, err)
	}
	if _, statErr := os.Stat(streamHelperSidecarPath() + ".new"); !os.IsNotExist(statErr) {
		t.Fatalf("the staged sidecar must be removed, stat = %v", statErr)
	}
	if !streamPreflightIsReset() {
		t.Fatal("the preflight cache must be reset: the helper changed")
	}
	if !streamIdentityIsReset() {
		t.Fatal("the identity cache must be reset: the helper changed")
	}
}

func TestInstallHelperResetsThePreflightCache(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	seedStreamPreflight(t)
	seedStreamIdentity(t)
	raw, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}

	res, err := (&Service{}).InstallHelper(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := res.(map[string]any)
	if got["version"] != "0.1.0" || got["sha256"] != src.BinarySHA256 {
		t.Fatalf("result = %+v", res)
	}
	if !streamPreflightIsReset() {
		t.Fatal("a successful install must reset the preflight cache")
	}
	if !streamIdentityIsReset() {
		t.Fatal("a successful install must reset the identity cache")
	}
}

// A persona-screen next to the node executable shadows the copy directory: installing there would never be used.
func TestStreamHelperInstallLeavesAShadowingHelperAlone(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	shadow := filepath.Join(t.TempDir(), "persona-screen.exe")
	screenStreamHelper = func() string { return shadow }

	_, err := streamHelperInstall(context.Background(), src)
	if installErrorCode(t, err) != "externally_managed" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), shadow) {
		t.Fatalf("err = %v, want it to name %s", err, shadow)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("nothing may be written; left behind = %v, %v", entries, readErr)
	}
}

// The same managed path, uncleaned and in another case, is not a shadow.
func TestStreamHelperInstallAcceptsTheManagedHelperItself(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	screenStreamHelper = func() string { return dir + "/./PERSONA-SCREEN.EXE" }

	if _, err := streamHelperInstall(context.Background(), src); err != nil {
		t.Fatalf("err = %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "persona-screen.exe")); err != nil || string(got) != "MZ fake helper" {
		t.Fatalf("installed bytes = %q, %v", got, err)
	}
}

// With several addresses the class of the LAST failure is the answer, not "any integrity failure in the loop".
func TestStreamHelperInstallReportsTheClassOfTheLastAddress(t *testing.T) {
	withInstallSandbox(t)
	good := gzipForTest(t, []byte("MZ fake helper"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/wrong-hash.gz":
			_, _ = w.Write(bytes.Repeat([]byte{0x42}, len(good))) // the release's size, another build
		case "/missing.gz":
			http.Error(w, "gone", http.StatusNotFound)
		default:
			_, _ = w.Write(good)
		}
	}))
	defer srv.Close()
	sum, binSum := sha256.Sum256(good), sha256.Sum256([]byte("MZ fake helper"))

	for _, tc := range []struct {
		name    string
		urls    []string
		want    string
		message string
	}{
		{"integrity then a download failure", []string{"/wrong-hash.gz", "/missing.gz"}, "download_failed", "404"},
		{"download failure then integrity", []string{"/missing.gz", "/wrong-hash.gz"}, "checksum_mismatch", ""},
		{"integrity then the build", []string{"/wrong-hash.gz", "/good.gz"}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := streamInstallSource{
				Size:         int64(len(good)),
				SHA256:       hex.EncodeToString(sum[:]),
				BinarySHA256: hex.EncodeToString(binSum[:]),
			}
			for _, p := range tc.urls {
				src.URLs = append(src.URLs, srv.URL+p)
			}
			_, err := streamHelperInstall(context.Background(), src)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if installErrorCode(t, err) != tc.want {
				t.Fatalf("err = %v, want %s", err, tc.want)
			}
			if tc.message != "" && !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("err = %v, want the last failure's text (%s)", err, tc.message)
			}
		})
	}
}

func TestStreamHelperInstallStopsTryingAddressesWhenTheContextEnds(t *testing.T) {
	withInstallSandbox(t)
	good := gzipForTest(t, []byte("MZ fake helper"))
	sum, binSum := sha256.Sum256(good), sha256.Sum256([]byte("MZ fake helper"))

	for _, tc := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		end  func(context.CancelFunc)
		want string
	}{
		{"cancelled", func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, func(cancel context.CancelFunc) { cancel() }, context.Canceled.Error()},
		{"timed out", func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 300*time.Millisecond)
		}, func(context.CancelFunc) {}, context.DeadlineExceeded.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{}, 1)
			release := make(chan struct{})
			var laterHits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/slow.gz" {
					select {
					case started <- struct{}{}:
					default:
					}
					select {
					case <-r.Context().Done():
					case <-release:
					}
					return
				}
				laterHits.Add(1)
				_, _ = w.Write(good)
			}))
			defer srv.Close()
			defer close(release)
			src := streamInstallSource{
				URLs:         []string{srv.URL + "/slow.gz", srv.URL + "/later.gz"},
				Size:         int64(len(good)),
				SHA256:       hex.EncodeToString(sum[:]),
				BinarySHA256: hex.EncodeToString(binSum[:]),
			}
			ctx, cancel := tc.ctx()
			defer cancel()
			errCh := make(chan error, 1)
			go func() {
				_, err := streamHelperInstall(ctx, src)
				errCh <- err
			}()
			select {
			case <-started:
			case <-time.After(10 * time.Second):
				t.Fatal("the first address was never tried")
			}
			tc.end(cancel)

			var err error
			select {
			case err = <-errCh:
			case <-time.After(10 * time.Second):
				t.Fatal("the install did not return after the context ended")
			}
			if installErrorCode(t, err) != "download_failed" {
				t.Fatalf("err = %v", err)
			}
			var re *rpc.Error
			if !errors.As(err, &re) || re.Message != tc.want {
				t.Fatalf("err = %v, want the message %q", err, tc.want)
			}
			if laterHits.Load() != 0 {
				t.Fatalf("tried %d further addresses after the context ended", laterHits.Load())
			}
		})
	}
}

func TestStreamVersionField(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		want string
		ok   bool
	}{
		{"the real line", "persona-screen 0.1.0 (wire 1)", "0.1.0", true},
		{"another program", "something-else 1.0 (wire 1)", "", false},
		{"no version", "persona-screen", "", false},
		{"empty", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := streamVersionField(tc.line)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("streamVersionField(%q) = %q, %v; want %q, %v", tc.line, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestStreamWireField(t *testing.T) {
	for _, tc := range []struct {
		line string
		want int
		ok   bool
	}{
		{"persona-screen 0.1.0 (wire 1)", 1, true},
		{"persona-screen 0.2.0 (wire 2)", 2, true},
		{"persona-screen 0.1.0", 0, false},
		{"persona-screen 0.1.0 (wire x)", 0, false},
		{"persona-screen 0.1.0 (wire 1", 0, false},
		{"", 0, false},
	} {
		got, ok := streamWireField(tc.line)
		if got != tc.want || ok != tc.ok {
			t.Errorf("streamWireField(%q) = %d, %v; want %d, %v", tc.line, got, ok, tc.want, tc.ok)
		}
	}
}

// The staged binary must speak the video wire this node serves (screenVideoVersion).
func TestStreamHelperInstallRefusesAnotherWireVersion(t *testing.T) {
	for _, line := range []string{"persona-screen 0.1.0 (wire 2)", "persona-screen 0.1.0"} {
		t.Run(line, func(t *testing.T) {
			withInstallSandbox(t)
			src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
			defer closeSrv()
			streamHelperVersion = func(context.Context, string) (string, error) { return line, nil }

			if _, err := streamHelperInstall(context.Background(), src); installErrorCode(t, err) != "bad_helper" {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestInstallHelperLeavesAnExternalHelperAlone(t *testing.T) {
	withInstallSandbox(t)
	t.Setenv(screenStreamHelperEnv, `C:\custom\persona-screen.exe`)
	raw, _ := json.Marshal(streamInstallSource{URLs: []string{"https://example.invalid/x.gz"}, Size: 1, SHA256: strings.Repeat("a", 64), BinarySHA256: strings.Repeat("b", 64)})

	if _, err := (&Service{}).InstallHelper(context.Background(), raw); installErrorCode(t, err) != "externally_managed" {
		t.Fatalf("err = %v", err)
	}
}

func TestInstallHelperNeedsAHelperCapableComputer(t *testing.T) {
	withInstallSandbox(t)
	streamHelperSupported = func() bool { return false }
	raw, _ := json.Marshal(streamInstallSource{URLs: []string{"https://example.invalid/x.gz"}, Size: 1, SHA256: strings.Repeat("a", 64), BinarySHA256: strings.Repeat("b", 64)})

	if _, err := (&Service{}).InstallHelper(context.Background(), raw); installErrorCode(t, err) != "video_unavailable" {
		t.Fatalf("err = %v", err)
	}
}

// A probe that is cancelled or runs out of time says nothing about the build: answering bad_helper would make the hub
// reject a good build.
func TestStreamHelperInstallReportsAnEndedProbeAsADownloadFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		probe func(ctx context.Context, cancel context.CancelFunc) (string, error)
		want  string
	}{
		{"cancelled probe", func(ctx context.Context, cancel context.CancelFunc) (string, error) {
			cancel()
			return "", ctx.Err()
		}, context.Canceled.Error()},
		{"install timeout during the probe", func(ctx context.Context, _ context.CancelFunc) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		}, context.DeadlineExceeded.Error()},
		{"probe timeout", func(context.Context, context.CancelFunc) (string, error) {
			return "", fmt.Errorf("version probe: %w", context.DeadlineExceeded)
		}, context.DeadlineExceeded.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := withInstallSandbox(t)
			src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
			defer closeSrv()
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			probed := false
			streamHelperVersion = func(ctx context.Context, _ string) (string, error) {
				probed = true
				return tc.probe(ctx, cancel)
			}

			_, err := streamHelperInstall(ctx, src)
			if !probed {
				t.Fatal("the probe must have run: the failure must not come from the download path")
			}
			if installErrorCode(t, err) != "download_failed" {
				t.Fatalf("err = %v, want download_failed", err)
			}
			var re *rpc.Error
			if !errors.As(err, &re) || re.Message != tc.want {
				t.Fatalf("err = %v, want the message %q", err, tc.want)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "persona-screen.exe")); !os.IsNotExist(statErr) {
				t.Fatalf("nothing may be installed, stat = %v", statErr)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The context can end once the download is in hand but before the probe: the install must stop there instead of probing
// (and judging) a binary it can no longer install.
func TestStreamHelperInstallStopsBeforeTheProbeWhenTheContextEnds(t *testing.T) {
	dir := withInstallSandbox(t)
	gz := gzipForTest(t, []byte("MZ fake helper"))
	src, closeSrv := serveHelper(t, gz)
	defer closeSrv()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The whole body is already in hand when the context ends, so the download itself still succeeds.
	oldClient := streamInstallClient
	streamInstallClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		cancel()
		return &http.Response{
			Status:        "200 OK",
			StatusCode:    http.StatusOK,
			Proto:         "HTTP/1.1",
			ProtoMajor:    1,
			ProtoMinor:    1,
			Header:        make(http.Header),
			Body:          io.NopCloser(bytes.NewReader(gz)),
			ContentLength: int64(len(gz)),
			Request:       r,
		}, nil
	})}
	t.Cleanup(func() { streamInstallClient = oldClient })

	probed := false
	streamHelperVersion = func(context.Context, string) (string, error) {
		probed = true
		return fmt.Sprintf("persona-screen 0.1.0 (wire %d)", screenVideoVersion), nil
	}

	_, err := streamHelperInstall(ctx, src)
	if installErrorCode(t, err) != "download_failed" {
		t.Fatalf("err = %v, want download_failed", err)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Message != context.Canceled.Error() {
		t.Fatalf("err = %v, want the message %q", err, context.Canceled.Error())
	}
	if probed {
		t.Fatal("the probe must not run after the context ended")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "persona-screen.exe")); !os.IsNotExist(statErr) {
		t.Fatalf("nothing may be installed, stat = %v", statErr)
	}
}

// The probe's own timeout must surface as the context error: a probe that was killed says nothing about the binary.
func TestRunStreamHelperVersionReportsAnEndedProbe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell to stand in for the helper")
	}
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("needs sleep to stand in for the helper")
	}
	for _, tc := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		end  func(context.CancelFunc)
		want error
	}{
		{"probe timeout", func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 200*time.Millisecond)
		}, func(context.CancelFunc) {}, context.DeadlineExceeded},
		{"cancelled", func() (context.Context, context.CancelFunc) {
			return context.WithCancel(context.Background())
		}, func(cancel context.CancelFunc) { time.AfterFunc(100*time.Millisecond, cancel) }, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			helper := filepath.Join(t.TempDir(), "persona-screen")
			if err := os.WriteFile(helper, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := tc.ctx()
			defer cancel()
			tc.end(cancel)

			_, err := runStreamHelperVersion(ctx, helper)
			if !errors.Is(err, tc.want) {
				var pathErr *os.PathError
				if errors.As(err, &pathErr) && ctx.Err() == nil {
					t.Skipf("this host cannot run a shell script from its temp dir: %v", err)
				}
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// A later step that fails because the context ended is the same story: not a verdict on the build.
func TestStreamHelperInstallReportsAnEndedSwapAsADownloadFailure(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	streamHelperRename = func(string, string) error { return fmt.Errorf("swap: %w", context.Canceled) }

	_, err := streamHelperInstall(context.Background(), src)
	if installErrorCode(t, err) != "download_failed" {
		t.Fatalf("err = %v, want download_failed", err)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Message != context.Canceled.Error() {
		t.Fatalf("err = %v, want the message %q", err, context.Canceled.Error())
	}
	if _, statErr := os.Stat(filepath.Join(dir, "persona-screen.exe")); !os.IsNotExist(statErr) {
		t.Fatalf("nothing may be installed, stat = %v", statErr)
	}
}

// The address is validated trimmed, so the download must use it trimmed too.
func TestStreamHelperInstallUsesTheValidatedAddress(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	src.URLs = []string{" \t" + src.URLs[0] + "\n"}

	if _, err := streamHelperInstall(context.Background(), src); err != nil {
		t.Fatalf("err = %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "persona-screen.exe")); err != nil || string(got) != "MZ fake helper" {
		t.Fatalf("installed bytes = %q, %v", got, err)
	}
}

// A malformed request is refused on its own merits, even while another install holds the lock.
func TestStreamHelperInstallRefusesAMalformedRequestWhileAnotherInstallRuns(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	streamInstallLock <- struct{}{}
	defer func() { <-streamInstallLock }()

	for _, tc := range []struct {
		name   string
		mutate func(*streamInstallSource)
	}{
		{"no address", func(s *streamInstallSource) { s.URLs = nil }},
		{"a non-http address", func(s *streamInstallSource) { s.URLs = []string{"file:///tmp/persona-screen.gz"} }},
		{"a malformed sha256", func(s *streamInstallSource) { s.SHA256 = "not-a-sha256" }},
		{"no size", func(s *streamInstallSource) { s.Size = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := src
			tc.mutate(&bad)

			if _, err := streamHelperInstall(context.Background(), bad); installErrorCode(t, err) != "bad_request" {
				t.Fatalf("err = %v, want bad_request", err)
			}
		})
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("nothing may be written; left behind = %v, %v", entries, readErr)
	}
}

// The swap succeeded, so an old sidecar would describe a binary that is gone: it must not survive the failed record
// write.
func TestStreamHelperInstallDropsAStaleSidecarWhenTheNewRecordCannotBePlaced(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	target := filepath.Join(dir, "persona-screen.exe")
	sidecar := target + ".json"
	if err := os.WriteFile(target, []byte("old helper"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := `{"version":"0.0.1","sha256":"` + strings.Repeat("0", 64) + `"}`
	if err := os.WriteFile(sidecar, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	streamSidecarRename = func(string, string) error { return errors.New("the record could not be placed") }
	seedStreamPreflight(t)

	_, err := streamHelperInstall(context.Background(), src)
	if installErrorCode(t, err) != "install_failed" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "installed") {
		t.Fatalf("err = %v, want it to say the binary is already installed", err)
	}
	if got, readErr := os.ReadFile(target); readErr != nil || string(got) != "MZ fake helper" {
		t.Fatalf("the new binary stays installed: %q, %v", got, readErr)
	}
	if _, statErr := os.Stat(sidecar); !os.IsNotExist(statErr) {
		t.Fatalf("no sidecar may be left describing the old binary, stat = %v", statErr)
	}
	if _, statErr := os.Stat(sidecar + ".new"); !os.IsNotExist(statErr) {
		t.Fatalf("the staged sidecar must be removed, stat = %v", statErr)
	}
	if !streamPreflightIsReset() {
		t.Fatal("the preflight cache must be reset: the helper changed")
	}
}

// An install whose context ends at the moment of the swap must still report the swap's own class: a busy target is
// the hub's cue to retry, and an unclassified swap error is a permanent fault, not a download to repeat.
func TestStreamHelperInstallClassifiesTheSwapErrorBeforeTheEndedContext(t *testing.T) {
	for _, tc := range []struct {
		name string
		busy bool
		want string
	}{
		{"a busy target", true, "busy"},
		{"an unclassified swap error", false, "install_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withInstallSandbox(t)
			src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
			defer closeSrv()
			swapErr := errors.New("swap: the process cannot access the file")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			streamHelperRename = func(string, string) error {
				cancel() // the install's context ends just as the swap fails
				return swapErr
			}
			streamHelperBusy = func(error) bool { return tc.busy }

			_, err := streamHelperInstall(ctx, src)
			if installErrorCode(t, err) != tc.want {
				t.Fatalf("err = %v, want %s", err, tc.want)
			}
			if !strings.Contains(err.Error(), swapErr.Error()) {
				t.Fatalf("err = %v, want the OS error text", err)
			}
		})
	}
}

func TestStreamScreenVideoReportCarriesTheHubInstalledHelper(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	if _, err := streamHelperInstall(context.Background(), src); err != nil {
		t.Fatal(err)
	}
	streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
		return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
	}
	old := screenStreamHelper
	screenStreamHelper = func() string { return streamHelperTarget() }
	t.Cleanup(func() {
		streamPreflightForTest = runStreamPreflight
		screenStreamHelper = old
	})

	video := streamScreenVideoReport(context.Background())
	if video == nil || video.Helper == nil || video.Helper.Managed != "hub" || video.Helper.Version != "0.1.0" || video.Helper.SHA256 != src.BinarySHA256 {
		t.Fatalf("video = %+v", video)
	}
}

func TestStreamScreenVideoReportMarksAnExternalHelper(t *testing.T) {
	dir := withInstallSandbox(t)
	external := filepath.Join(dir, "custom-screen.exe")
	if err := os.WriteFile(external, []byte("MZ custom"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(screenStreamHelperEnv, external)
	streamHelperVersion = func(context.Context, string) (string, error) { return "persona-screen 9.9.9 (wire 1)", nil }
	streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
		return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
	}
	t.Cleanup(func() { streamPreflightForTest = runStreamPreflight })

	video := streamScreenVideoReport(context.Background())
	if video == nil || video.Helper == nil || video.Helper.Managed != "external" || video.Helper.Version != "9.9.9" || video.Helper.SHA256 == "" {
		t.Fatalf("video = %+v", video)
	}
}

// The hub decides whether to install by comparing the reported sha256 with the release's, so a sidecar that no longer
// describes the binary on disk must report no identity instead of vouching for a stale hash.
func TestStreamScreenVideoReportIgnoresASidecarTheBinaryDisagreesWith(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	if _, err := streamHelperInstall(context.Background(), src); err != nil {
		t.Fatal(err)
	}
	streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
		return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
	}
	old := screenStreamHelper
	screenStreamHelper = func() string { return streamHelperTarget() }
	t.Cleanup(func() {
		streamPreflightForTest = runStreamPreflight
		screenStreamHelper = old
	})

	// One report first: the node has already answered a status with this helper, so the identity is warm.
	if video := streamScreenVideoReport(context.Background()); video == nil || video.Helper == nil || video.Helper.SHA256 != src.BinarySHA256 {
		t.Fatalf("before the replacement: video = %+v", video)
	}
	// The binary in the helper copy directory is replaced with other bytes (another size); the sidecar still
	// describes the previous one.
	if err := os.WriteFile(streamHelperTarget(), []byte("MZ another build, other bytes"), 0o755); err != nil {
		t.Fatal(err)
	}

	video := streamScreenVideoReport(context.Background())
	if video == nil || video.Helper != nil {
		t.Fatalf("video = %+v, want a channel with no helper identity", video)
	}
}

// Without a record that says which build the binary is, its origin is unknown and nothing is reported.
func TestStreamScreenVideoReportOmitsTheHelperWhenTheSidecarSaysNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sidecar string
	}{
		{"no sidecar", ""},
		{"a sidecar without a sha256", "{\"version\":\"0.1.0\"}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withInstallSandbox(t)
			if err := os.WriteFile(streamHelperTarget(), []byte("MZ fake helper"), 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.sidecar != "" {
				if err := os.WriteFile(streamHelperSidecarPath(), []byte(tc.sidecar), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
				return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
			}
			old := screenStreamHelper
			screenStreamHelper = func() string { return streamHelperTarget() }
			t.Cleanup(func() {
				streamPreflightForTest = runStreamPreflight
				screenStreamHelper = old
			})

			video := streamScreenVideoReport(context.Background())
			if video == nil || video.Helper != nil {
				t.Fatalf("video = %+v, want a channel with no helper identity", video)
			}
		})
	}
}

// desktop.status is asked often: for a binary that has not changed the hash and the version probe are done once.
func TestStreamScreenVideoReportCachesTheHelperIdentity(t *testing.T) {
	dir := withInstallSandbox(t)
	external := filepath.Join(dir, "custom-screen.exe")
	if err := os.WriteFile(external, []byte("MZ custom"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(screenStreamHelperEnv, external)
	var probes, hashes atomic.Int32
	streamHelperVersion = func(context.Context, string) (string, error) {
		probes.Add(1)
		return "persona-screen 9.9.9 (wire 1)", nil
	}
	oldDigest := streamHelperDigest
	streamHelperDigest = func(path string) (string, int64, error) {
		hashes.Add(1)
		return oldDigest(path)
	}
	streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
		return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
	}
	t.Cleanup(func() {
		streamPreflightForTest = runStreamPreflight
		streamHelperDigest = oldDigest
	})

	want := sha256.Sum256([]byte("MZ custom"))
	for i := 0; i < 2; i++ {
		video := streamScreenVideoReport(context.Background())
		if video == nil || video.Helper == nil || video.Helper.Managed != "external" ||
			video.Helper.Version != "9.9.9" || video.Helper.SHA256 != hex.EncodeToString(want[:]) {
			t.Fatalf("report %d: video = %+v", i+1, video)
		}
	}
	if probes.Load() != 1 || hashes.Load() != 1 {
		t.Fatalf("two asks of an unchanged binary: %d probes, %d hashes; want one of each", probes.Load(), hashes.Load())
	}
}

// A binary with other bytes is learned again: the report carries the new hash and the new version.
func TestStreamScreenVideoReportForgetsAReplacedHelper(t *testing.T) {
	dir := withInstallSandbox(t)
	external := filepath.Join(dir, "custom-screen.exe")
	if err := os.WriteFile(external, []byte("MZ custom"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(screenStreamHelperEnv, external)
	var probes, hashes atomic.Int32
	version := "9.9.9"
	streamHelperVersion = func(context.Context, string) (string, error) {
		probes.Add(1)
		return fmt.Sprintf("persona-screen %s (wire %d)", version, screenVideoVersion), nil
	}
	oldDigest := streamHelperDigest
	streamHelperDigest = func(path string) (string, int64, error) {
		hashes.Add(1)
		return oldDigest(path)
	}
	streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
		return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
	}
	t.Cleanup(func() {
		streamPreflightForTest = runStreamPreflight
		streamHelperDigest = oldDigest
	})

	first := sha256.Sum256([]byte("MZ custom"))
	if video := streamScreenVideoReport(context.Background()); video == nil || video.Helper == nil ||
		video.Helper.Version != "9.9.9" || video.Helper.SHA256 != hex.EncodeToString(first[:]) {
		t.Fatalf("first video = %+v", video)
	}

	// A new build lands on the same path with other bytes (another size) and says another version.
	replacement := []byte("MZ a different build")
	if err := os.WriteFile(external, replacement, 0o755); err != nil {
		t.Fatal(err)
	}
	version = "9.9.10"

	second := sha256.Sum256(replacement)
	video := streamScreenVideoReport(context.Background())
	if video == nil || video.Helper == nil || video.Helper.Version != "9.9.10" || video.Helper.SHA256 != hex.EncodeToString(second[:]) {
		t.Fatalf("second video = %+v", video)
	}
	if probes.Load() != 2 || hashes.Load() != 2 {
		t.Fatalf("after the replacement: %d probes, %d hashes; want two of each", probes.Load(), hashes.Load())
	}
}

// A hash or probe that failed is not remembered: the next status answer tries again.
func TestStreamScreenVideoReportDoesNotCacheAFailedIdentityStep(t *testing.T) {
	t.Run("probe", func(t *testing.T) {
		dir := withInstallSandbox(t)
		external := filepath.Join(dir, "custom-screen.exe")
		if err := os.WriteFile(external, []byte("MZ custom"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv(screenStreamHelperEnv, external)
		var probes atomic.Int32
		streamHelperVersion = func(context.Context, string) (string, error) {
			if probes.Add(1) == 1 {
				return "", errors.New("the probe did not run")
			}
			return "persona-screen 9.9.9 (wire 1)", nil
		}
		streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
			return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
		}
		t.Cleanup(func() { streamPreflightForTest = runStreamPreflight })

		if video := streamScreenVideoReport(context.Background()); video == nil || video.Helper == nil || video.Helper.Version != "" || video.Helper.SHA256 == "" {
			t.Fatalf("after a failed probe: video = %+v", video)
		}
		video := streamScreenVideoReport(context.Background())
		if video == nil || video.Helper == nil || video.Helper.Version != "9.9.9" {
			t.Fatalf("after the retry: video = %+v", video)
		}
		if probes.Load() != 2 {
			t.Fatalf("probes = %d, want a retry", probes.Load())
		}
	})
	t.Run("hash", func(t *testing.T) {
		withInstallSandbox(t)
		src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
		defer closeSrv()
		if _, err := streamHelperInstall(context.Background(), src); err != nil {
			t.Fatal(err)
		}
		var hashes atomic.Int32
		oldDigest := streamHelperDigest
		streamHelperDigest = func(path string) (string, int64, error) {
			if hashes.Add(1) == 1 {
				return "", 0, errors.New("the binary could not be read")
			}
			return oldDigest(path)
		}
		streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
			return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
		}
		old := screenStreamHelper
		screenStreamHelper = func() string { return streamHelperTarget() }
		t.Cleanup(func() {
			streamPreflightForTest = runStreamPreflight
			screenStreamHelper = old
			streamHelperDigest = oldDigest
		})

		if video := streamScreenVideoReport(context.Background()); video == nil || video.Helper != nil {
			t.Fatalf("after a failed hash: video = %+v, want no helper identity", video)
		}
		video := streamScreenVideoReport(context.Background())
		if video == nil || video.Helper == nil || video.Helper.Managed != "hub" || video.Helper.SHA256 != src.BinarySHA256 {
			t.Fatalf("after the retry: video = %+v", video)
		}
		if hashes.Load() != 2 {
			t.Fatalf("hashes = %d, want a retry", hashes.Load())
		}
	})
}

// A sidecar someone edited by hand may spell the hash in upper case: it still describes the binary on disk.
func TestStreamScreenVideoReportAcceptsAnUppercaseSidecarHash(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	if _, err := streamHelperInstall(context.Background(), src); err != nil {
		t.Fatal(err)
	}
	state, err := readStreamSidecar()
	if err != nil {
		t.Fatal(err)
	}
	state.SHA256 = strings.ToUpper(state.SHA256)
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(streamHelperSidecarPath(), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
		return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
	}
	old := screenStreamHelper
	screenStreamHelper = func() string { return streamHelperTarget() }
	t.Cleanup(func() {
		streamPreflightForTest = runStreamPreflight
		screenStreamHelper = old
	})

	video := streamScreenVideoReport(context.Background())
	if video == nil || video.Helper == nil || video.Helper.Managed != "hub" || video.Helper.SHA256 != src.BinarySHA256 {
		t.Fatalf("video = %+v", video)
	}
}

// desktop.status probes a helper's version under its own short deadline and without the identity cache's lock: a
// probe that hangs answers no version, is not remembered, and does not hold up another caller past its deadline.
func TestStreamHelperIdentityBoundsTheStatusProbe(t *testing.T) {
	dir := withInstallSandbox(t)
	external := filepath.Join(dir, "custom-screen.exe")
	if err := os.WriteFile(external, []byte("MZ custom"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(screenStreamHelperEnv, external)
	oldWait := streamIdentityProbeWait
	streamIdentityProbeWait = 100 * time.Millisecond
	streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
		return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
	}
	release := make(chan struct{})
	var probes atomic.Int32
	streamHelperVersion = func(context.Context, string) (string, error) {
		n := probes.Add(1)
		if n <= 2 {
			<-release // a helper that hangs, whatever its context says
		}
		return fmt.Sprintf("persona-screen 9.9.%d (wire %d)", n, screenVideoVersion), nil
	}
	t.Cleanup(func() {
		close(release)
		streamIdentityProbeWait = oldWait
		streamPreflightForTest = runStreamPreflight
		streamHelperIdentities.reset()
	})

	type report struct {
		version, sha256 string
		took            time.Duration
	}
	reports := make(chan report, 2)
	for i := 0; i < 2; i++ {
		go func() {
			start := time.Now()
			video := streamScreenVideoReport(context.Background())
			r := report{took: time.Since(start)}
			if video != nil && video.Helper != nil {
				r.version, r.sha256 = video.Helper.Version, video.Helper.SHA256
			}
			reports <- r
		}()
	}
	const bound = 2 * time.Second
	for i := 0; i < 2; i++ {
		select {
		case r := <-reports:
			if r.sha256 == "" {
				t.Fatalf("caller %d: report = %+v, want the hashed helper without a version", i+1, r)
			}
			if r.version != "" {
				t.Fatalf("caller %d: version = %q, want none: the probe outlived the deadline", i+1, r.version)
			}
			if r.took < streamIdentityProbeWait || r.took > bound {
				t.Fatalf("caller %d took %v, want at least the status deadline %v and no more than %v", i+1, r.took, streamIdentityProbeWait, bound)
			}
		case <-time.After(bound):
			t.Fatalf("caller %d is still blocked after %v: a hanging probe holds up a status answer", i+1, bound)
		}
	}
	if probes.Load() != 2 {
		t.Fatalf("probes = %d, want 2: a probe that timed out must not answer a later caller", probes.Load())
	}
	video := streamScreenVideoReport(context.Background())
	if video == nil || video.Helper == nil || video.Helper.Version != "9.9.3" {
		t.Fatalf("after the timeouts: video = %+v, want the version of a fresh probe", video)
	}
	if probes.Load() != 3 {
		t.Fatalf("probes = %d, want a retry: a timed-out probe is not cached", probes.Load())
	}
}

// An install swaps the binary: what a status answer learned about the previous one must not outlive it. A new build
// is learned afresh even where it lands on the same path with the same size and modtime, the one replacement the
// cache key alone cannot see.
func TestInstallHelperDropsTheIdentityCache(t *testing.T) {
	withInstallSandbox(t)
	srcA, closeA := serveHelper(t, gzipForTest(t, []byte("MZ build A")))
	defer closeA()
	if _, err := streamHelperInstall(context.Background(), srcA); err != nil {
		t.Fatal(err)
	}
	var hashes atomic.Int32
	oldDigest := streamHelperDigest
	streamHelperDigest = func(path string) (string, int64, error) {
		hashes.Add(1)
		return oldDigest(path)
	}
	old := screenStreamHelper
	screenStreamHelper = func() string { return streamHelperTarget() }
	streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
		return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
	}
	t.Cleanup(func() {
		streamHelperDigest = oldDigest
		screenStreamHelper = old
		streamPreflightForTest = runStreamPreflight
	})

	if video := streamScreenVideoReport(context.Background()); video == nil || video.Helper == nil || video.Helper.SHA256 != srcA.BinarySHA256 {
		t.Fatalf("before the install: video = %+v", video)
	}
	key, ok := streamHelperFileKeyOf(streamHelperTarget())
	if !ok {
		t.Fatal("the installed binary is missing")
	}

	srcB, closeB := serveHelper(t, gzipForTest(t, []byte("MZ build B")))
	defer closeB()
	raw, err := json.Marshal(srcB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&Service{}).InstallHelper(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	// The new build has the same size; put its modtime back too, so only the reset tells the cache it is another binary.
	if err := os.Chtimes(streamHelperTarget(), key.modTime, key.modTime); err != nil {
		t.Fatal(err)
	}
	if after, ok := streamHelperFileKeyOf(streamHelperTarget()); !ok || !after.same(key) {
		t.Fatalf("the installed binary's key is %+v (ok=%v), want the previous key %+v", after, ok, key)
	}
	if !streamIdentityIsReset() {
		t.Fatal("an install must drop the identity cache")
	}
	video := streamScreenVideoReport(context.Background())
	if video == nil || video.Helper == nil || video.Helper.SHA256 != srcB.BinarySHA256 {
		t.Fatalf("after the install: video = %+v, want the new build", video)
	}
	if hashes.Load() != 2 {
		t.Fatalf("hashes = %d, want the new build hashed afresh", hashes.Load())
	}
}

// A helper that leaves a child holding stdout must not hold the probe past the kill: exec.Cmd waits for the pipe to
// close, so the wait is bounded and Output() returns soon after the deadline.
func TestRunStreamHelperVersionBoundsTheWaitForAChildHoldingStdout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell to stand in for the helper")
	}
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("needs sleep to stand in for the helper")
	}
	helper := filepath.Join(t.TempDir(), "persona-screen")
	// The shell dies at the deadline; the sleep it left behind keeps the stdout pipe open.
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nsleep 5 &\nwait\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := runStreamHelperVersion(ctx, helper)
	took := time.Since(start)
	var pathErr *os.PathError
	if errors.As(err, &pathErr) && ctx.Err() == nil {
		t.Skipf("this host cannot run a shell script from its temp dir: %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want %v", err, context.DeadlineExceeded)
	}
	if took > 3*time.Second {
		t.Fatalf("the probe took %v: a child that keeps stdout open must not hold it past the kill", took)
	}
}

// A hash or probe that was in flight when the cache was reset must not repopulate it: what it learned is about the
// binary the install replaced. The lookup that started it still gets its answer.
func TestStreamHelperIdentityDoesNotStoreWhatOutlivesAReset(t *testing.T) {
	for _, step := range []string{"hash", "probe"} {
		t.Run(step, func(t *testing.T) {
			dir := withInstallSandbox(t)
			external := filepath.Join(dir, "custom-screen.exe")
			if err := os.WriteFile(external, []byte("MZ custom"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv(screenStreamHelperEnv, external)
			key, ok := streamHelperFileKeyOf(external)
			if !ok {
				t.Fatal("the helper file is missing")
			}
			started, release := make(chan struct{}), make(chan struct{})
			unblock := func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}
			var runs atomic.Int32
			blockFirst := func() {
				if runs.Add(1) == 1 {
					close(started)
					<-release
				}
			}
			oldDigest, oldVersion := streamHelperDigest, streamHelperVersion
			streamHelperDigest = func(path string) (string, int64, error) {
				blockFirst()
				return oldDigest(path)
			}
			streamHelperVersion = func(context.Context, string) (string, error) {
				blockFirst()
				return fmt.Sprintf("persona-screen 9.9.9 (wire %d)", screenVideoVersion), nil
			}
			t.Cleanup(func() {
				unblock()
				streamHelperDigest, streamHelperVersion = oldDigest, oldVersion
				streamHelperIdentities.reset()
			})

			lookup := func() (string, bool) {
				if step == "hash" {
					return streamHelperIdentities.digest(external, key)
				}
				return streamHelperIdentities.version(context.Background(), external, key)
			}
			type answer struct {
				value string
				ok    bool
			}
			answers := make(chan answer, 1)
			go func() { value, ok := lookup(); answers <- answer{value, ok} }()
			<-started
			streamHelperIdentities.reset()
			unblock()
			first := <-answers
			if !first.ok || first.value == "" {
				t.Fatalf("the lookup that was in flight: %+v, want its answer", first)
			}
			if !streamIdentityIsReset() {
				t.Fatal("what completed after reset() was stored: the cache must stay empty")
			}
			if value, ok := lookup(); !ok || value != first.value || runs.Load() != 2 {
				t.Fatalf("the next lookup: %q, %v after %d runs; want it learned afresh", value, ok, runs.Load())
			}
		})
	}
}

// A hash or probe in flight for an older file key must not overwrite the cache after a newer lookup rekeyed it to a
// replaced binary on disk (for example an externally managed PERSONA_SCREEN_HELPER binary updated without reset).
func TestStreamHelperIdentityDoesNotOverwriteNewerRekey(t *testing.T) {
	for _, step := range []string{"hash", "probe"} {
		t.Run(step, func(t *testing.T) {
			dir := withInstallSandbox(t)
			external := filepath.Join(dir, "custom-screen.exe")
			if err := os.WriteFile(external, []byte("MZ v1"), 0o755); err != nil {
				t.Fatal(err)
			}
			key1, ok := streamHelperFileKeyOf(external)
			if !ok {
				t.Fatal("v1 helper file missing")
			}

			started, release := make(chan struct{}), make(chan struct{})
			unblock := func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}
			var runs atomic.Int32
			oldDigest, oldVersion := streamHelperDigest, streamHelperVersion
			streamHelperDigest = func(path string) (string, int64, error) {
				if runs.Add(1) == 1 {
					close(started)
					<-release
					return strings.Repeat("1", 64), 5, nil
				}
				return strings.Repeat("2", 64), 12, nil
			}
			streamHelperVersion = func(context.Context, string) (string, error) {
				if runs.Add(1) == 1 {
					close(started)
					<-release
					return fmt.Sprintf("persona-screen 1.0.0 (wire %d)", screenVideoVersion), nil
				}
				return fmt.Sprintf("persona-screen 2.0.0 (wire %d)", screenVideoVersion), nil
			}
			t.Cleanup(func() {
				unblock()
				streamHelperDigest, streamHelperVersion = oldDigest, oldVersion
				streamHelperIdentities.reset()
			})

			lookup := func(key streamHelperFileKey) (string, bool) {
				if step == "hash" {
					return streamHelperIdentities.digest(external, key)
				}
				return streamHelperIdentities.version(context.Background(), external, key)
			}
			type answer struct {
				value string
				ok    bool
			}
			firstDone := make(chan answer, 1)
			go func() {
				v, ok := lookup(key1)
				firstDone <- answer{v, ok}
			}()
			<-started

			// Replace the binary on disk with a different size so key2 differs without calling reset().
			if err := os.WriteFile(external, []byte("MZ v2 helper"), 0o755); err != nil {
				t.Fatal(err)
			}
			key2, ok := streamHelperFileKeyOf(external)
			if !ok || key2.same(key1) {
				t.Fatalf("expected distinct key2, got %+v vs %+v", key2, key1)
			}
			wantV2, ok := lookup(key2)
			if !ok || wantV2 == "" || runs.Load() != 2 {
				t.Fatalf("v2 lookup = (%q, %v) after %d runs, want 2 runs", wantV2, ok, runs.Load())
			}

			// Let the stale v1 lookup complete; it must not revert the cache back to key1.
			unblock()
			first := <-firstDone
			if !first.ok || first.value == "" || first.value == wantV2 {
				t.Fatalf("stale v1 lookup = %+v, want distinct v1 answer", first)
			}

			streamHelperIdentities.mu.Lock()
			cachedKey := streamHelperIdentities.key
			streamHelperIdentities.mu.Unlock()
			if !cachedKey.same(key2) {
				t.Fatalf("stale lookup overwrote cached key: got %+v, want %+v", cachedKey, key2)
			}
			if got, ok := lookup(key2); !ok || got != wantV2 || runs.Load() != 2 {
				t.Fatalf("subsequent v2 lookup = (%q, %v) after %d runs, want cached (%q, true) with 2 runs", got, ok, runs.Load(), wantV2)
			}
		})
	}
}
