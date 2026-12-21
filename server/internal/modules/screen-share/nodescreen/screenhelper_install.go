package nodescreen

// screen.helper_install: the hub hands the node the release's helper build for this computer (addresses, sizes,
// hashes) and the node downloads it, checks it and installs it in the helper copy directory, where
// screenStreamHelper finds it. Modelled on the iPhone bridge installer
// (internal/modules/phone-extra/iphone/install.go): verify first, swap in one rename, never leave half a file.

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/rpc"
)

// streamInstallSource is a release's helper build for this computer, as the hub found it in the manifest.
type streamInstallSource struct {
	URLs         []string `json:"urls"`
	Size         int64    `json:"size"`
	SHA256       string   `json:"sha256"`
	BinarySHA256 string   `json:"binary_sha256"`
}

// streamHelperState is what the sidecar file records about the installed helper.
type streamHelperState struct {
	Version     string    `json:"version"`
	SHA256      string    `json:"sha256"`
	InstalledAt time.Time `json:"installed_at"`
}

const (
	streamHelperBase     = "persona-screen"
	streamInstallMax     = 128 << 20
	streamInstallTimeout = 10 * time.Minute
	streamVersionTimeout = 20 * time.Second
)

var (
	streamInstallClient = &http.Client{Timeout: 0, CheckRedirect: checkStreamInstallRedirect}
	// streamHelperName is the installed file name: persona-screen.exe on Windows.
	streamHelperName = func() string {
		if runtime.GOOS == "windows" {
			return streamHelperBase + ".exe"
		}
		return streamHelperBase
	}
	// streamHelperRename swaps the verified binary into place; a seam so a test can stand in a busy target.
	streamHelperRename = os.Rename
	// streamHelperVersion runs a binary's `version` and returns its line; a seam so tests need no Windows binary.
	streamHelperVersion = runStreamHelperVersion
	// streamHelperBusy says whether a failed swap means the target is in use (the hub retries) or a permanent fault;
	// a seam so tests on any host can stand in either answer.
	streamHelperBusy = streamHelperInUse
	// streamSidecarRename moves the staged install record into place once the binary is swapped in; a seam so a
	// test can fail that step alone.
	streamSidecarRename = os.Rename
	// streamInstallLock serializes installs: they share fixed staging paths. A caller that finds it taken answers
	// busy without touching a file.
	streamInstallLock = make(chan struct{}, 1)
)

func streamHelperTarget() string {
	return filepath.Join(screenport.HelperCopyDir(), streamHelperName())
}
func streamHelperSidecarPath() string { return streamHelperTarget() + ".json" }

// streamHelperStagedName is the unpacked binary's name before it is swapped in. It ends in .exe on Windows so the
// self-identification step can run it.
func streamHelperStagedName() string {
	if runtime.GOOS == "windows" {
		return "." + streamHelperBase + ".new.exe"
	}
	return "." + streamHelperBase + ".new"
}

// InstallHelper answers screen.helper_install.
func (s *Service) InstallHelper(ctx context.Context, params json.RawMessage) (any, error) {
	if !streamHelperSupported() {
		return nil, &rpc.Error{Code: "video_unavailable", Message: "this computer has no live-screen video helper"}
	}
	if strings.TrimSpace(os.Getenv(screenStreamHelperEnv)) != "" {
		return nil, &rpc.Error{Code: "externally_managed", Message: screenStreamHelperEnv + " names the helper; the hub leaves it alone"}
	}
	var src streamInstallSource
	if err := json.Unmarshal(params, &src); err != nil {
		return nil, &rpc.Error{Code: "bad_request", Message: "screen.helper_install: bad params"}
	}
	state, err := streamHelperInstall(ctx, src)
	if err != nil {
		if s.logf != nil {
			s.logf("screen helper install: %v", err)
		}
		return nil, err
	}
	streamPreflights.reset()
	streamHelperIdentities.reset()
	return map[string]any{"version": state.Version, "sha256": state.SHA256}, nil
}

// streamHelperInstall downloads, verifies and installs the helper described by src. A malformed request is refused on
// its own merits, before the lock; a well-formed one that finds an install running is told the computer is busy before
// it touches a file, because the staging paths are fixed.
func streamHelperInstall(ctx context.Context, src streamInstallSource) (streamHelperState, error) {
	sha, okSHA := normalizeStreamSHA256(src.SHA256)
	binSHA, okBin := normalizeStreamSHA256(src.BinarySHA256)
	if len(src.URLs) == 0 || src.Size <= 0 || src.Size > streamInstallMax || !okSHA || !okBin {
		return streamHelperState{}, &rpc.Error{Code: "bad_request", Message: "screen.helper_install: no build to install"}
	}
	// The parsed addresses are the ones the download uses: what was validated is what is fetched.
	urls := make([]*url.URL, 0, len(src.URLs))
	for _, raw := range src.URLs {
		u, err := streamInstallURL(raw)
		if err != nil {
			return streamHelperState{}, &rpc.Error{Code: "bad_request", Message: err.Error()}
		}
		urls = append(urls, u)
	}
	select {
	case streamInstallLock <- struct{}{}:
		defer func() { <-streamInstallLock }()
	default:
		return streamHelperState{}, &rpc.Error{Code: "busy", Message: "a helper install is already running; the hub retries later"}
	}
	// The node looks for the helper next to its own executable before the copy directory, so a build installed into
	// the copy directory is never used while another persona-screen shadows it.
	if resolved := screenStreamHelper(); resolved != "" && !streamSameHelper(resolved, streamHelperTarget()) {
		return streamHelperState{}, &rpc.Error{Code: "externally_managed", Message: "this computer runs " + resolved + ", not the hub's copy of persona-screen; the hub leaves it alone"}
	}
	ctx, cancel := context.WithTimeout(ctx, streamInstallTimeout)
	defer cancel()
	dir := screenport.HelperCopyDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return streamHelperState{}, &rpc.Error{Code: "install_failed", Message: err.Error()}
	}
	// The staged binary keeps an .exe suffix: Windows only executes files whose name ends in .exe, and the
	// self-identification step runs it before it is swapped in.
	archive := filepath.Join(dir, "."+streamHelperBase+".download.gz")
	staged := filepath.Join(dir, streamHelperStagedName())
	defer os.Remove(archive)
	defer os.Remove(staged)

	// Several addresses are tried in order; the class of the last failure is the answer.
	var lastErr error
	lastCode := "download_failed"
	for _, u := range urls {
		if err := ctx.Err(); err != nil {
			return streamHelperState{}, &rpc.Error{Code: "download_failed", Message: err.Error()}
		}
		lastCode, lastErr = fetchStreamArchive(ctx, u, archive, src.Size, sha)
		if lastErr == nil {
			break
		}
	}
	if lastErr != nil {
		if err := ctx.Err(); err != nil {
			return streamHelperState{}, &rpc.Error{Code: "download_failed", Message: err.Error()}
		}
		return streamHelperState{}, &rpc.Error{Code: lastCode, Message: lastErr.Error()}
	}
	if err := gunzipStreamArchive(archive, staged, binSHA, streamInstallMax); err != nil {
		// A file error is this computer's fault; a hash mismatch or a corrupt archive is the build's.
		code := "checksum_mismatch"
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			code = "install_failed"
		}
		return streamHelperState{}, &rpc.Error{Code: code, Message: err.Error()}
	}
	if err := ctx.Err(); err != nil {
		return streamHelperState{}, &rpc.Error{Code: "download_failed", Message: err.Error()}
	}
	line, err := streamHelperVersion(ctx, staged)
	if err != nil {
		// A probe that was cancelled or ran out of time says nothing about the build: that is not a bad_helper.
		if ended := streamInstallEnded(ctx, err); ended != nil {
			return streamHelperState{}, &rpc.Error{Code: "download_failed", Message: ended.Error()}
		}
		return streamHelperState{}, &rpc.Error{Code: "bad_helper", Message: "the download does not run: " + err.Error()}
	}
	version, ok := streamVersionField(line)
	if !ok {
		return streamHelperState{}, &rpc.Error{Code: "bad_helper", Message: "the download does not say it is persona-screen"}
	}
	if wire, ok := streamWireField(line); !ok || wire != screenVideoVersion {
		return streamHelperState{}, &rpc.Error{Code: "bad_helper", Message: "the download does not speak this node's video wire (wire " + strconv.Itoa(screenVideoVersion) + "): " + line}
	}
	state := streamHelperState{Version: version, SHA256: binSHA, InstalledAt: time.Now().UTC()}
	// The sidecar is staged before the swap, so a record that cannot be written leaves the running binary alone
	// and the swap is the last step that can fail.
	sidecarTmp, err := stageStreamSidecar(state)
	if err != nil {
		return streamHelperState{}, &rpc.Error{Code: "install_failed", Message: "the install record could not be staged: " + err.Error()}
	}
	defer os.Remove(sidecarTmp)
	if err := streamHelperRename(staged, streamHelperTarget()); err != nil {
		// The swap's own class comes first: a target that is busy at the moment the install's context ends is still
		// busy, and the hub must retry rather than download again. Only a swap error that is itself a context error
		// says the install was cut short.
		if streamHelperBusy(err) {
			return streamHelperState{}, &rpc.Error{Code: "busy", Message: "persona-screen is in use; the hub retries later: " + err.Error()}
		}
		if ended := streamStepEnded(err); ended != nil {
			return streamHelperState{}, &rpc.Error{Code: "download_failed", Message: ended.Error()}
		}
		return streamHelperState{}, &rpc.Error{Code: "install_failed", Message: "the new persona-screen could not be swapped in: " + err.Error()}
	}
	if err := streamSidecarRename(sidecarTmp, streamHelperSidecarPath()); err != nil {
		// The new binary is already in place, so an old record would describe a binary that is gone: drop it instead of
		// leaving a sidecar that disagrees with what runs, and forget what the status answers cached about the old one.
		_ = os.Remove(streamHelperSidecarPath())
		streamPreflights.reset()
		streamHelperIdentities.reset()
		return streamHelperState{}, &rpc.Error{Code: "install_failed", Message: "the new persona-screen is installed, but its record could not be written: " + err.Error()}
	}
	return state, nil
}

// streamVersionField reads the version out of a `persona-screen <version> (wire <n>)` line.
func streamVersionField(line string) (string, bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 || fields[0] != streamHelperBase {
		return "", false
	}
	return fields[1], true
}

// streamWireField reads the wire number out of a `persona-screen <version> (wire <n>)` line.
func streamWireField(line string) (int, bool) {
	fields := strings.Fields(line)
	if len(fields) < 4 || fields[2] != "(wire" {
		return 0, false
	}
	digits, ok := strings.CutSuffix(fields[3], ")")
	if !ok {
		return 0, false
	}
	wire, err := strconv.Atoi(digits)
	if err != nil || wire <= 0 {
		return 0, false
	}
	return wire, true
}

// streamInstallURL parses a build address: http or https (in any case) with a host, nothing else.
func streamInstallURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	if scheme := strings.ToLower(u.Scheme); scheme != "http" && scheme != "https" {
		return nil, errors.New("a build's address must be http(s)")
	}
	if u.Host == "" {
		return nil, errors.New("a build's address has no host")
	}
	return u, nil
}

// checkStreamInstallRedirect re-applies the address rule to every redirect target and refuses to step down from
// https to http: the bytes must keep the protection the manifest's address promised.
func checkStreamInstallRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if _, err := streamInstallURL(req.URL.String()); err != nil {
		return err
	}
	for _, prev := range via {
		if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
			return errors.New("a build's address must not step down from https to http")
		}
	}
	return nil
}

// streamSameHelper compares two helper paths, cleaned and case-insensitively (a Windows path is case-insensitive).
func streamSameHelper(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// streamInstallEnded reports the context error that ended an install step, or nil when the step failed on its own
// account: the install's own context if it is done, else a context error the step returned (a probe that ran out of
// its time surfaces that way).
func streamInstallEnded(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return streamStepEnded(err)
}

// streamStepEnded reports the context error a step itself returned (wrapped or not), or nil when it failed on its own
// account. It does not look at the install's context: a step that failed with an ordinary OS error keeps that class
// even when the install ended meanwhile.
func streamStepEnded(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	}
	return nil
}

func normalizeStreamSHA256(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != sha256.Size*2 {
		return "", false
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		return "", false
	}
	return hex.EncodeToString(b), true
}

// fetchStreamArchive downloads one address into dest and checks it against the release's size and sha256. It returns
// the contract code of a failure, so the caller reports the class of the last address it tried.
func fetchStreamArchive(ctx context.Context, u *url.URL, dest string, size int64, sha string) (string, error) {
	if err := downloadStreamArchive(ctx, u, dest, size); err != nil {
		return "download_failed", err
	}
	sum, n, err := streamFileSHA256(dest)
	if err != nil {
		return "install_failed", err
	}
	if n != size || sum != sha {
		return "checksum_mismatch", errors.New("the download is not the release's build (size or sha256)")
	}
	return "", nil
}

func downloadStreamArchive(ctx context.Context, u *url.URL, dest string, size int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	// Ask for the bytes as they are: a site that serves the .gz with Content-Encoding: gzip must not have it
	// unpacked on the way in, or the size and hash checks would see the binary instead of the archive.
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := streamInstallClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, size+1))
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n != size {
		return fmt.Errorf("download: got %d bytes, want %d", n, size)
	}
	return nil
}

func streamFileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func gunzipStreamArchive(archive, dest, wantSHA string, max int64) error {
	in, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	defer zr.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(zr, max+1))
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n > max {
		return fmt.Errorf("the archive unpacks to more than %d bytes", max)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA {
		return errors.New("the archive does not unpack to the binary the manifest lists")
	}
	return nil
}

func runStreamHelperVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, streamVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	streamHelperSysProcAttr(cmd)
	cmd.WaitDelay = time.Second // a wrapper's child that keeps stdout open does not hold the answer past the timeout
	out, err := cmd.Output()
	if err != nil {
		// A probe that was cancelled or ran out of its time says nothing about the binary: surface the context error.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// stageStreamSidecar writes the sidecar to its temp file and returns that path; the caller renames it into place
// once the binary is swapped in. A temp file that cannot be written is removed.
func stageStreamSidecar(state streamHelperState) (string, error) {
	data, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	tmp := streamHelperSidecarPath() + ".new"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return tmp, nil
}

// readStreamSidecar reads what the last install recorded; an error means no hub-installed helper is known.
func readStreamSidecar() (streamHelperState, error) {
	data, err := os.ReadFile(streamHelperSidecarPath())
	if err != nil {
		return streamHelperState{}, err
	}
	var state streamHelperState
	if err := json.Unmarshal(data, &state); err != nil {
		return streamHelperState{}, err
	}
	return state, nil
}
