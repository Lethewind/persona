package nodebrowser

// ego lite on this Mac, the agent browser the assistant drives (the built-in plugin ego, docs/plans/plan-ego-browser.md):
// what is there (browser.status), installing it from its official DMG and opening it for its first-run setup
// (browser.install, browser.open, browser.cancel), and running a script in it (browser.call). The hub asks only about
// a machine while the plugin is on.

import (
	"bytes"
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/browsersite"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// egoTeam is Citro Labs' Developer ID team: an app that is not signed by it is not installed.
	egoTeam                 = "JGQLC6YQYJ"
	egoName                 = "ego lite"
	egoMinMacOS             = "13.0"
	egoUnsupportedOSMessage = "当前 macOS %s 低于 ego lite 要求的 %s，无法运行" // i18n-ignore: canonical node text localized by hub-browser.rpc_unsupported_os
	// egoBootstrapFailure is ego-browser's line when it could not reach ego lite's browser service. The note it adds
	// speaks of an agent sandbox and Full Access, which the node never runs it in: the node says what it found instead
	// (egoUnreachable).
	egoBootstrapFailure    = "Failed to connect to ego_cli bootstrap"
	egoTouchIDMessage      = "ego lite 起不来：这台 Mac 的触控 ID 系统服务（biometrickitd）没有响应，ego lite 启动时要等它。重启这台 Mac（或在终端运行 sudo killall biometrickitd）后再试" // i18n-ignore: canonical node text localized by hub-browser.rpc_ego_touch_id
	egoNotAnsweringMessage = "ego lite 没有响应：它在运行，但它的浏览器服务一直没起来。在这台 Mac 上退出 ego lite（不响应就强制退出）再试；还不行就重启这台 Mac"                                    // i18n-ignore: canonical node text localized by hub-browser.rpc_ego_not_answering
	// touchIDWait is how long bioutil may take to read the Touch ID settings before the service counts as stuck.
	touchIDWait = 5 * time.Second
)

// egoUnreachable is what the node says instead of ego-browser's out when ego-browser could not reach ego lite (its
// line egoBootstrapFailure, or, timedOut, nothing at all before the caller's deadline); "" for any other failure.
// While it starts, ego lite asks macOS on its main thread whether passkeys are set up, and that waits on the Touch ID
// service: one that stopped answering leaves ego lite running with no browser service, which only a restart of that
// service or of the Mac brings back. Otherwise ego lite itself is stuck, and quitting it is the first thing to try.
func egoUnreachable(ctx context.Context, out string, timedOut bool) string {
	if !timedOut && !strings.Contains(out, egoBootstrapFailure) {
		return ""
	}
	if touchIDStuck(ctx) {
		return egoTouchIDMessage
	}
	return egoNotAnsweringMessage
}

// touchIDStuck says whether macOS's Touch ID service does not answer: bioutil, which reads this user's Touch ID
// settings from it, has not finished after touchIDWait. No bioutil, or one that answers (even with an error): false.
var touchIDStuck = func(ctx context.Context) bool {
	const bioutil = "/usr/bin/bioutil"
	if _, err := os.Stat(bioutil); err != nil {
		return false
	}
	tctx, cancel := context.WithTimeout(ctx, touchIDWait)
	defer cancel()
	_ = exec.CommandContext(tctx, bioutil, "-r").Run() // its output is the user's settings: not kept
	return errors.Is(tctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
}

var macOSProductVersion = func(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "/usr/bin/sw_vers", "-productVersion").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// egoDMG is the official DMG for this Mac's chip (the download link the project's README gives).
var egoDMG = func() string {
	arch := "arm64"
	if runtime.GOARCH == "amd64" {
		arch = "x64"
	}
	return "https://cdn.ego.app/setup/macos/" + arch + "/egolite-Y7MbxKIuhzFB.dmg"
}

// egoHome is where ego keeps its things; tests point it elsewhere.
var egoHome = func() string { h, _ := os.UserHomeDir(); return h }

// installOS is the OS ego installs on (tests say darwin); a package var so tests can exercise the macOS gate on Linux.
var installOS = runtime.GOOS

func browserDownloadsDir() string { return filepath.Join(egoHome(), ".persona", "browser-downloads") }

func ensureBrowserDownloadsDir() (string, error) {
	dir := browserDownloadsDir()
	if !filepath.IsAbs(dir) {
		return "", errors.New("cannot locate Persona browser downloads: the home directory is unavailable")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create Persona browser downloads directory: %w", err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("locate Persona browser downloads: %w", err)
	}
	return real, nil
}

func validDownloadFilename(filename string) bool {
	return filename != "" && filename != "." && filename != ".." &&
		!strings.ContainsAny(filename, "/\\\x00") && filepath.Base(filename) == filename
}

func browserDownloadCandidates(filename string) []string {
	candidates := []string{filename}
	if escaped := url.PathEscape(filename); escaped != filename && validDownloadFilename(escaped) {
		candidates = append(candidates, escaped)
	}
	if unescaped, err := url.PathUnescape(filename); err == nil && unescaped != filename && validDownloadFilename(unescaped) && !slices.Contains(candidates, unescaped) {
		candidates = append(candidates, unescaped)
	}
	return candidates
}

func resolveBrowserDownload(filename string) (string, os.FileInfo, error) {
	if !validDownloadFilename(filename) {
		return "", nil, errors.New("give the exact filename in Persona browser downloads, without a directory")
	}
	dir := browserDownloadsDir()
	if !filepath.IsAbs(dir) {
		return "", nil, errors.New("cannot locate Persona browser downloads: the home directory is unavailable")
	}
	dirReal, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", nil, fmt.Errorf("locate Persona browser downloads: %w", err)
	}
	var firstErr error
	for _, cand := range browserDownloadCandidates(filename) {
		path := filepath.Join(dir, cand)
		info, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			return "", nil, fmt.Errorf("find %q in Persona browser downloads: %w", filename, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", nil, errors.New("only regular files in Persona browser downloads can be retrieved")
		}
		parent, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return "", nil, fmt.Errorf("check Persona browser downloads directory: %w", err)
		}
		if parent != dirReal {
			return "", nil, errors.New("the Persona browser downloads directory changed")
		}
		if info.Size() > proto.MaxTerminalUploadBytes {
			return "", nil, fmt.Errorf("the download is larger than %d bytes", proto.MaxTerminalUploadBytes)
		}
		return filepath.Join(dirReal, cand), info, nil
	}
	return "", nil, fmt.Errorf("find %q in Persona browser downloads: %w", filename, firstErr)
}

func openBrowserDownload(filename string) (*os.File, os.FileInfo, error) {
	path, info, err := resolveBrowserDownload(filename)
	if err != nil {
		return nil, nil, err
	}
	f, err := nodekit.OpenNoBlock(path)
	if err != nil {
		return nil, nil, fmt.Errorf("open %q in Persona browser downloads: %w", filename, err)
	}
	if err := checkBrowserDownload(f, info); err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

func checkBrowserDownload(f *os.File, info os.FileInfo) error {
	current, err := f.Stat()
	if err != nil {
		return err
	}
	if !nodekit.SameFileRead(info, current) {
		return nodekit.ErrFileChanged
	}
	return nil
}

func browserDownloadInfo(params json.RawMessage) (proto.BrowserDownloadInfo, error) {
	var p struct {
		Filename string `json:"filename"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return proto.BrowserDownloadInfo{}, fmt.Errorf("bad download info params: %w", err)
	}
	f, info, err := openBrowserDownload(p.Filename)
	if err != nil {
		return proto.BrowserDownloadInfo{}, err
	}
	defer f.Close()
	digest := sha256.New()
	size, err := io.Copy(digest, io.LimitReader(f, info.Size()+1))
	if err != nil {
		return proto.BrowserDownloadInfo{}, fmt.Errorf("read %q in Persona browser downloads: %w", p.Filename, err)
	}
	if size != info.Size() {
		return proto.BrowserDownloadInfo{}, nodekit.ErrFileChanged
	}
	if err := checkBrowserDownload(f, info); err != nil {
		return proto.BrowserDownloadInfo{}, err
	}
	return proto.BrowserDownloadInfo{Name: p.Filename, Path: f.Name(), Size: size, SHA256: hex.EncodeToString(digest.Sum(nil))}, nil
}

func browserDownloadChunk(params json.RawMessage) (proto.BrowserDownloadChunk, error) {
	var p struct {
		Filename string `json:"filename"`
		Offset   int64  `json:"offset"`
		Length   int    `json:"length"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return proto.BrowserDownloadChunk{}, fmt.Errorf("bad download chunk params: %w", err)
	}
	if p.Offset < 0 {
		return proto.BrowserDownloadChunk{}, errors.New("download offset cannot be negative")
	}
	f, info, err := openBrowserDownload(p.Filename)
	if err != nil {
		return proto.BrowserDownloadChunk{}, err
	}
	defer f.Close()
	if p.Offset > info.Size() {
		return proto.BrowserDownloadChunk{}, errors.New("download offset is outside the file")
	}
	if p.Length <= 0 || p.Length > proto.FileDownloadChunkBytes {
		p.Length = proto.FileDownloadChunkBytes
	}
	data := make([]byte, min(int64(p.Length), info.Size()-p.Offset))
	n, err := f.ReadAt(data, p.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return proto.BrowserDownloadChunk{}, fmt.Errorf("read %q in Persona browser downloads: %w", p.Filename, err)
	}
	if n != len(data) {
		return proto.BrowserDownloadChunk{}, nodekit.ErrFileChanged
	}
	if err := checkBrowserDownload(f, info); err != nil {
		return proto.BrowserDownloadChunk{}, err
	}
	return proto.BrowserDownloadChunk{
		Name: p.Filename, Offset: p.Offset, Size: info.Size(), Data: data, EOF: p.Offset+int64(n) == info.Size(),
	}, nil
}

// egoApp is the installed app, "" when there is none.
var egoApp = func() string {
	for _, dir := range []string{"/Applications", filepath.Join(egoHome(), "Applications")} {
		p := filepath.Join(dir, egoName+".app")
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			return p
		}
	}
	return ""
}

// egoBin is the ego-browser CLI its first-run setup registers, "" before that.
func egoBin() string {
	p := filepath.Join(egoHome(), ".local", "bin", "ego-browser")
	if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
		return p
	}
	return ""
}

func egoData() string {
	return filepath.Join(egoHome(), "Library", "Application Support", "Citro Labs", egoName)
}

// egoJob is ego lite's one background install/open job; the shared slot lives in node/nodekit.
var egoJob nodekit.JobSlot

// egoProbe is the last read-only probe through ego-browser, kept a minute: status is asked often, and the probe starts Node.
var egoProbe struct {
	mu   sync.Mutex
	at   time.Time
	ok   bool
	note string
}

// Status is ego lite's own state: installation, first-run setup, reachability and its job. The node root enriches the
// returned value with the machine-wide screen/peripheral fields (ScreenSharing, displays, screen video/input, phone
// screen) and the Checked timestamp, because those probes are shared with the Cua/computer status and stay in core.
func Status(ctx context.Context) proto.Browser {
	if browserOS == "linux" {
		return cdpStatus(ctx)
	}
	b := proto.Browser{}
	app := egoApp()
	if app != "" {
		b.Installed = true
		b.Version = plistString(ctx, filepath.Join(app, "Contents", "Info.plist"), "CFBundleShortVersionString")
	}
	b.SetUp, b.Imported, b.Analytics = egoSetUp()
	if cur, req, bad := egoUnsupportedOS(ctx, app); bad {
		b.Note = fmt.Sprintf(egoUnsupportedOSMessage, cur, req)
	} else {
		if b.Installed && b.SetUp && egoBin() != "" {
			b.Ready, b.Note = probeEgo(ctx)
		}
		b.Note = browserNote(b, b.Note)
	}
	b.Job = egoJob.Current()
	return b
}

// egoSetUp reads ego's Local State: whether its first-run setup ran (ego.welcome_page_shown), whether that imported
// another browser's data, and Chromium's usage statistics (on while its consent file is there).
func egoSetUp() (setUp, imported bool, analytics string) {
	analytics = "unknown"
	data := egoData()
	raw, err := os.ReadFile(filepath.Join(data, "Local State"))
	if err != nil {
		return false, false, analytics
	}
	var state struct {
		Ego struct {
			Welcome  bool `json:"welcome_page_shown"`
			Imported int  `json:"onboarding_imported_browser_data"`
		} `json:"ego"`
	}
	_ = json.Unmarshal(raw, &state)
	analytics = "off"
	if _, err := os.Stat(filepath.Join(data, "Consent To Send Stats")); err == nil {
		analytics = "on"
	}
	return state.Ego.Welcome && egoBin() != "", state.Ego.Imported > 0, analytics
}

// probeEgo lists ego's task spaces through ego-browser (reads nothing of any page).
func probeEgo(ctx context.Context) (bool, string) {
	egoProbe.mu.Lock()
	defer egoProbe.mu.Unlock()
	if time.Since(egoProbe.at) < time.Minute {
		return egoProbe.ok, egoProbe.note
	}
	if ctx.Err() != nil {
		return false, ""
	}
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, egoBin(), "nodejs", "-e", `console.log("ready " + (await listTaskSpaces()).length)`)
	out, err := cmd.CombinedOutput()
	ok := err == nil && bytes.Contains(out, []byte("ready "))
	if !ok && ctx.Err() != nil {
		return false, ""
	}
	note := ""
	if !ok {
		note = "ego-browser 没跑通：" + nodekit.OneLine(string(out), 2)
		timedOut := errors.Is(pctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil && strings.TrimSpace(string(out)) == ""
		if why := egoUnreachable(ctx, string(out), timedOut); why != "" {
			note = why
		}
		if ctx.Err() != nil {
			return false, ""
		}
	}
	egoProbe.at, egoProbe.ok, egoProbe.note = time.Now(), ok, note
	return egoProbe.ok, egoProbe.note
}

func browserNote(b proto.Browser, probe string) string {
	switch {
	case !b.Installed:
		return "这台 Mac 上没有装 ego lite"
	case !b.SetUp:
		return "ego lite 还没做完首次设置"
	case probe != "":
		return probe
	case !b.Ready:
		return "还不知道 ego-browser 能不能用"
	}
	return ""
}

// plistString reads one key from a macOS plist; the shared reader is in nodekit because the node's screen/input
// status helpers read the same kind of plist.
func plistString(ctx context.Context, plist, key string) string {
	return nodekit.PlistString(ctx, plist, key)
}

// versionLess compares dotted numeric versions, treating omitted components as zero.
// An unreadable version does not establish incompatibility.
func versionLess(cur, req string) bool {
	parse := func(version string) []uint64 {
		parts := strings.Split(strings.TrimSpace(version), ".")
		numbers := make([]uint64, len(parts))
		for i, part := range parts {
			n, err := strconv.ParseUint(part, 10, 64)
			if err != nil {
				return nil
			}
			numbers[i] = n
		}
		for len(numbers) > 0 && numbers[len(numbers)-1] == 0 {
			numbers = numbers[:len(numbers)-1]
		}
		return numbers
	}
	a, b := parse(cur), parse(req)
	return a != nil && b != nil && slices.Compare(a, b) < 0
}

func egoUnsupportedOS(ctx context.Context, app string) (cur, req string, unsupported bool) {
	if installOS != "darwin" {
		return "", "", false
	}
	if app != "" {
		req = plistString(ctx, filepath.Join(app, "Contents", "Info.plist"), "LSMinimumSystemVersion")
	}
	if req == "" {
		req = egoMinMacOS
	}
	cur = macOSProductVersion(ctx)
	return cur, req, versionLess(cur, req)
}

// ---- install and open ----

// installEgo downloads the official DMG, checks the app in it (signed by Citro Labs' team, notarized), copies it into
// /Applications and checks it there again. What node downloads carries no quarantine (as with curl), so Gatekeeper's
// check is verifyEgoApp's spctl, before and after the copy.
func installEgo(ctx context.Context, step func(string)) error {
	if installOS != "darwin" {
		return errors.New("只能装在 Mac 上")
	}
	if egoApp() != "" {
		return errors.New("已经装好了")
	}
	if cur, req, bad := egoUnsupportedOS(ctx, ""); bad {
		return fmt.Errorf(egoUnsupportedOSMessage, cur, req)
	}
	app, done, err := fetchEgo(ctx, step)
	if err != nil {
		return err
	}
	defer done()
	if cur, req, bad := egoUnsupportedOS(ctx, app); bad {
		return fmt.Errorf(egoUnsupportedOSMessage, cur, req)
	}
	step("装进「应用程序」")
	dest := filepath.Join("/Applications", egoName+".app")
	if out, err := exec.CommandContext(ctx, "/usr/bin/ditto", app, dest).CombinedOutput(); err != nil {
		return fmt.Errorf("没装进「应用程序」：%s", nodekit.OneLine(string(out), 2))
	}
	if err := verifyEgoApp(ctx, dest); err != nil {
		_ = os.RemoveAll(dest)
		return err
	}
	return nil
}

// fetchEgo downloads ego's DMG, mounts it read-only and checks the app in it (verifyEgoApp); done unmounts it and
// removes the download.
var fetchEgo = func(ctx context.Context, step func(string)) (app string, done func(), err error) {
	dir, err := os.MkdirTemp("", "persona-ego-install-")
	if err != nil {
		return "", nil, err
	}
	step("下载 ego lite")
	dmg := filepath.Join(dir, "egolite.dmg")
	if err := download(ctx, egoDMG(), dmg); err != nil {
		os.RemoveAll(dir)
		return "", nil, fmt.Errorf("下载安装包：%w", err)
	}
	step("校验签名和公证")
	mount := filepath.Join(dir, "mnt")
	if out, err := exec.CommandContext(ctx, "/usr/bin/hdiutil", "attach", "-readonly", "-nobrowse", "-noautoopen", "-mountpoint", mount, dmg).CombinedOutput(); err != nil {
		os.RemoveAll(dir)
		return "", nil, fmt.Errorf("打不开安装包：%s", nodekit.OneLine(string(out), 2))
	}
	done = func() {
		_ = exec.Command("/usr/bin/hdiutil", "detach", "-force", mount).Run()
		os.RemoveAll(dir)
	}
	app = filepath.Join(mount, egoName+".app")
	if err := verifyEgoApp(ctx, app); err != nil {
		done()
		return "", nil, err
	}
	return app, done, nil
}

// verifyEgoApp: the app's signature is whole, it is Citro Labs' team's, and Gatekeeper takes it as notarized. Not
// codesign's --strict: it fails on a Finder attribute inside the shipped app (2026-11-04, 0.6.2).
var verifyEgoApp = func(ctx context.Context, app string) error {
	if out, err := exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--deep", app).CombinedOutput(); err != nil {
		return fmt.Errorf("签名校验没通过：%s", nodekit.OneLine(string(out), 2))
	}
	info, _ := exec.CommandContext(ctx, "/usr/bin/codesign", "-dv", "--verbose=2", app).CombinedOutput()
	if !strings.Contains(string(info), "TeamIdentifier="+egoTeam) {
		return errors.New("签名不是 Citro Labs 的，没有安装")
	}
	gk, _ := exec.CommandContext(ctx, "/usr/sbin/spctl", "-a", "-vv", "-t", "exec", app).CombinedOutput()
	if !strings.Contains(string(gk), "accepted") || !strings.Contains(string(gk), "Notarized") {
		return fmt.Errorf("没有通过公证检查：%s", nodekit.OneLine(string(gk), 2))
	}
	return nil
}

// download fetches url to path (the DMG is a few hundred MB at most).
func download(ctx context.Context, url, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, io.LimitReader(resp.Body, 1<<30))
	return err
}

// openEgo brings ego lite up on the Mac's screen: its first-run setup is answered there (or over its live screen).
func openEgo(ctx context.Context, step func(string)) error {
	app := egoApp()
	if app == "" {
		return errors.New("这台 Mac 上没有装 ego lite")
	}
	if cur, req, bad := egoUnsupportedOS(ctx, app); bad {
		return fmt.Errorf(egoUnsupportedOSMessage, cur, req)
	}
	step("在那台 Mac 上打开 ego lite")
	if out, err := exec.CommandContext(ctx, "/usr/bin/open", app).CombinedOutput(); err != nil {
		return fmt.Errorf("打不开 ego lite：%s", nodekit.OneLine(string(out), 2))
	}
	return nil
}

// ---- running a script ----

// browserMost: the most of a script's output the model gets back.
const browserMost = 60000

// browserCall runs the assistant's script in ego (browser.call): in the conversation's own task space (its name is
// the hub's session label, so its tabs carry from one call to the next; ego's snapshot refs may not, staleRefHint),
// with `task` and `page` (its tab p1) at hand; look takes the page's snapshot instead. A screenshot of the page comes
// back beside the output.
func browserCall(ctx context.Context, params json.RawMessage) (*proto.ComputerResult, error) {
	if browserOS == "linux" {
		return cdpBrowserCall(ctx, params)
	}
	var p struct {
		Session    string `json:"session"`
		Script     string `json:"script"`
		Look       bool   `json:"look"`
		Full       bool   `json:"full"`
		Screenshot bool   `json:"screenshot"`
		TimeoutMS  int    `json:"timeout_ms"`
		SitePolicy string `json:"site_policy"`
		// AllowedSites are canonical exact HTTPS origins. They are internal to browser.call; browser.run does not
		// expose them to an extension.
		AllowedSites []string `json:"allowed_sites"`
		// Probe answers the page's address and title only: the site a fill's card names (browser_fill.go).
		Probe bool `json:"probe"`
		// Secrets are the call's fills, staged after the user approved them (browser_fill.go); a node without
		// nodeproto.BrowserSecretFill is never sent them.
		Secrets *proto.BrowserSecretFill `json:"secrets"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	bin := egoBin()
	if bin == "" {
		return nil, errors.New("ego-browser 不在：先装 ego lite 并做完首次设置")
	}
	if p.Session == "" || (!p.Look && !p.Probe && strings.TrimSpace(p.Script) == "") {
		return nil, errors.New("browser.call: need a session and a script")
	}
	if p.Secrets != nil && (p.Look || p.Probe) {
		return nil, errors.New("browser.call: secrets go with a script")
	}
	switch p.SitePolicy {
	case "", "legacy":
	case "allowlist":
		if len(p.AllowedSites) == 0 {
			return nil, errors.New("browser.call: site_policy allowlist needs allowed_sites")
		}
		sites := make([]string, 0, len(p.AllowedSites))
		for _, raw := range p.AllowedSites {
			origin, err := browsersite.ParseOrigin(raw)
			if err != nil {
				return nil, fmt.Errorf("browser.call: allowed_sites %q: %w", raw, err)
			}
			if slices.Contains(sites, origin) {
				continue
			}
			sites = append(sites, origin)
		}
		p.AllowedSites = sites
	default:
		return nil, errors.New("browser.call: site_policy must be legacy or allowlist")
	}
	var dlDir string
	if !p.Look {
		var err error
		dlDir, err = ensureBrowserDownloadsDir()
		if err != nil {
			return nil, err
		}
	}
	dir, err := os.MkdirTemp("", "persona-browser-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	shot := filepath.Join(dir, "page.png")
	mode := scriptMode{probe: p.Probe}
	// Fields an earlier call of this conversation filled and could not clear: cleared before anything else runs, and
	// until they are, a script runs restricted (browser_fill.go).
	var clearNote string
	if browserFillMemory.IsUnclear(p.Session) {
		if _, err := clearFills(ctx, bin, p.Session, ""); err == nil {
			browserFillMemory.SetUnclear(p.Session, false)
		} else {
			clearNote = "fields a secret was filled into by an earlier call could not be cleared yet (" + err.Error() + ")"
			if !p.Look && !p.Probe {
				mode.secret = secretModeJS("", nil, false)
			}
		}
	}
	var fill *browserFill
	if p.Secrets != nil {
		fill, err = startBrowserFill(bin, dir, p.Session, *p.Secrets)
		if err != nil {
			var gone *fillGone
			if errors.As(err, &gone) {
				return nil, &rpc.Error{Code: proto.CodeSecretEnvGone, Message: err.Error()}
			}
			return nil, err
		}
		go fill.serve(ctx)
		defer fill.stop()
		refs := make([]string, 0, len(p.Secrets.Items))
		for _, it := range p.Secrets.Items {
			refs = append(refs, it.Ref)
		}
		mode.secret = secretModeJS(fill.sock, refs, len(fill.frameSites) > 0)
	}
	// With secrets, the node takes the screenshot itself once the fields are emptied (clearScript).
	wrapped := browserScriptMode(p.Session, p.Script, p.Look, p.Full, (p.Screenshot || p.Look) && fill == nil && !p.Probe, shot, dlDir,
		p.SitePolicy, p.AllowedSites, mode)
	timeout := time.Duration(p.TimeoutMS) * time.Millisecond
	if timeout <= 0 || timeout > 2*time.Minute {
		timeout = time.Minute
	}
	cctx, cancel := context.WithTimeout(ctx, timeout+10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, "nodejs")
	cmd.Stdin = strings.NewReader(wrapped) // not in the process list, no length limit
	cmd.Dir = dir
	out := osproc.NewBoundedOutput(browserHeadMost, browserTailMost)
	cmd.Stdout, cmd.Stderr = out, out // the same writer: exec calls its Write from one goroutine at a time
	runErr := cmd.Run()
	var cleared int
	var clearErr error
	if fill != nil { // stop accepting fills before clearing so no late request can refill a cleared field
		fill.stop()
		cleared, clearErr = clearFills(context.WithoutCancel(ctx), bin, p.Session, shotIf(p.Screenshot, shot))
		browserFillMemory.SetUnclear(p.Session, clearErr != nil)
	}
	scrub := browserFillMemory.Scrubber(p.Session)
	text, result := splitBrowserOutput(scrubText(scrub, out.String()))
	if result == nil {
		if cctx.Err() != nil {
			return nil, fmt.Errorf("超时（%s）", timeout)
		}
		if why := egoUnreachable(ctx, text, false); why != "" {
			return nil, errors.New(why)
		}
		if detail := nodekit.OneLine(text, 4); detail != "" {
			return nil, fmt.Errorf("ego-browser：%s", withStaleRefHint(detail))
		}
		if runErr != nil {
			return nil, fmt.Errorf("ego-browser：%v", runErr)
		}
		return nil, errors.New("ego-browser 没有给出结果")
	}
	if text != "" {
		result["console"] = clipOutput(text, browserMost/4)
	}
	if msg, ok := result["error"].(string); ok {
		result["error"] = withStaleRefHint(msg)
	}
	if fill != nil {
		result["secret_fills"], result["secret_fields_cleared"] = fill.count(), cleared
		if clearErr != nil {
			result["secret_clear_error"] = "the filled fields could not all be cleared (" + clearErr.Error() + "); the next call clears them first"
		}
	}
	if clearNote != "" {
		result["secret_clear_error"] = clearNote
	}
	if result["code"] == browsersite.CodeDenied {
		origin, _ := result["origin"].(string)
		data, _ := json.Marshal(map[string]string{"origin": origin})
		return nil, &rpc.Error{Code: browsersite.CodeDenied, Message: "browser_site_denied: " + origin, Data: data}
	}
	raw, _ := json.Marshal(result)
	if scrub != nil { // the values hidden before anything is cut, so no part of one is left at the cut
		raw = scrub.Line(raw)
	}
	res := &proto.ComputerResult{Output: json.RawMessage(clipJSON(raw))}
	res.Image = nodekit.ScreenshotImage(shot)
	return res, nil
}

// staleRefHint follows an ego error about a stale ref: ego's snapshot refs need not outlive the call that took them.
const staleRefHint = "refs from an earlier browser_run call may be stale: call page.snapshot() in this call and use its refs, or CSS / text targets"

// withStaleRefHint is msg with staleRefHint after it when it names a stale ref.
func withStaleRefHint(msg string) string {
	if strings.Contains(msg, "Stale ref") {
		return msg + " (" + staleRefHint + ")"
	}
	return msg
}

// shotIf is path when a screenshot was asked for.
func shotIf(want bool, path string) string {
	if want {
		return path
	}
	return ""
}

// What of a script's output is kept while it runs: the start of what it printed (the model gets a quarter of
// browserMost of it), and the end, where its result line is (a page's snapshot in it is cut to browserMost later).
// The rest is dropped as it comes, so a script or a page that prints without end does not grow the node (#3980).
const (
	browserHeadMost = 64 << 10
	browserTailMost = 16 << 20
)

// browserMark starts the line the wrapped script prints its result on.
const browserMark = "@@persona-browser@@"

// browserSiteGuardJS is prepended to every browser.call. With site_policy "allowlist" it pins page navigation and
// top-level document loads to the declared HTTPS origins. It intercepts only Document requests, so scripts, images,
// XHR and other subresources remain the page's own business. It is plain JS in the node's wrapper because ego exposes
// the browser through page.goto / Page.navigate / Fetch, not through a host-side navigation hook.
const browserSiteGuardJS = `
function __personaBrowserSiteInit(policy, sites, session) {
  const enabled = policy === "allowlist";
  const nativeApply = Reflect.apply;
  const nativeGet = Reflect.get;
  const nativeArrayIsArray = Array.isArray;
  const nativeError = Error;
  const nativeMap = Map;
  const nativeMapGet = Map.prototype.get;
  const nativeMapHas = Map.prototype.has;
  const nativeMapSet = Map.prototype.set;
  const nativeObjectCreate = Object.create;
  const nativeObjectKeys = Object.keys;
  const nativeObjectPrototype = Object.prototype;
  const nativePromise = Promise;
  const nativeProxy = Proxy;
  const nativeSet = Set;
  const nativeSetAdd = Set.prototype.add;
  const nativeSetHas = Set.prototype.has;
  const nativeString = String;
  const nativeStartsWith = String.prototype.startsWith;
  const nativeSymbolToPrimitive = Symbol.toPrimitive;
  const nativeTrim = String.prototype.trim;
  const nativeURL = URL;
  const nativeURLOrigin = Object.getOwnPropertyDescriptor(URL.prototype, "origin").get;
  const nativeURLPassword = Object.getOwnPropertyDescriptor(URL.prototype, "password").get;
  const nativeURLProtocol = Object.getOwnPropertyDescriptor(URL.prototype, "protocol").get;
  const nativeURLUsername = Object.getOwnPropertyDescriptor(URL.prototype, "username").get;
  const nativeWeakMap = WeakMap;
  const nativeWeakMapGet = WeakMap.prototype.get;
  const nativeWeakMapSet = WeakMap.prototype.set;
  const nativeClearTimeout = clearTimeout;
  const nativeSetTimeout = setTimeout;
  const taskSpaceName = nativeString(session || "");
  const allowed = new nativeSet(nativeArrayIsArray(sites) ? sites : []);
  const pages = new nativeWeakMap();
  const pageProxies = new nativeWeakMap();
  const pageRaw = new nativeWeakMap();
  const nestedProxies = new nativeWeakMap();
  const taskProxies = new nativeWeakMap();
  const states = [];
  let denied = null;

  const apply = (fn, self, args) => nativeApply(fn, self, args);
  const mapGet = (map, key) => apply(nativeMapGet, map, [key]);
  const mapHas = (map, key) => apply(nativeMapHas, map, [key]);
  const mapSet = (map, key, value) => apply(nativeMapSet, map, [key, value]);
  const setAdd = (set, value) => apply(nativeSetAdd, set, [value]);
  const setHas = (set, value) => apply(nativeSetHas, set, [value]);
  const weakGet = (map, key) => apply(nativeWeakMapGet, map, [key]);
  const weakSet = (map, key, value) => apply(nativeWeakMapSet, map, [key, value]);
  const textOf = (value) => nativeString(value || "");
  const trimmed = (value) => apply(nativeTrim, textOf(value), []);
  const startsWith = (value, prefix) => apply(nativeStartsWith, nativeString(value), [prefix]);
  const urlPart = (url, getter) => apply(getter, url, []);
  const leaksRaw = (prop) => prop === "valueOf" || prop === "toJSON" || prop === "__proto__" ||
    prop === "__defineGetter__" || prop === "__defineSetter__" || prop === "__lookupGetter__" ||
    prop === "__lookupSetter__" || prop === nativeSymbolToPrimitive;
  const guardRequired = (message) => {
    const error = new nativeError("browser_site_guard_required: " + message);
    error.code = "browser_site_guard_required";
    return error;
  };
  const ownTaskSpace = (args) => args.length === 0 || textOf(args[0]) === taskSpaceName;
  function ownTaskSpaceArgs(args, message) {
    if (!ownTaskSpace(args)) throw guardRequired(message);
    const out = [];
    if (args.length > 0) {
      out[0] = taskSpaceName;
      for (let i = 1; i < args.length; i++) out[i] = args[i];
    }
    return out;
  }
  function sanitizeURLParams(params, targetURL) {
    const safe = nativeObjectCreate(null);
    safe.url = targetURL;
    const src = params && typeof params === "object" ? params : {};
    const keys = nativeObjectKeys(src);
    for (let i = 0; i < keys.length; i++) {
      const key = keys[i];
      if (key === "url" || leaksRaw(key)) continue;
      const value = nativeGet(src, key, src);
      if (value !== undefined) safe[key] = value;
    }
    return safe;
  }

  function refused(value, base) {
    let origin = textOf(value);
    try {
      const parsed = new nativeURL(origin, base || undefined);
      origin = urlPart(parsed, nativeURLOrigin) === "null" ? urlPart(parsed, nativeURLProtocol) : urlPart(parsed, nativeURLOrigin);
    } catch (_) {}
    const error = new nativeError("browser_site_denied: " + origin);
    error.code = "browser_site_denied";
    error.origin = origin;
    denied = { origin: origin, url: textOf(value) };
    return error;
  }

  function navigationAllowed(value, base) {
    const text = trimmed(value);
    if (text === "about:blank") return true;
    try {
      const u = new nativeURL(text, base || undefined);
      return urlPart(u, nativeURLProtocol) === "https:" && !urlPart(u, nativeURLUsername) &&
        !urlPart(u, nativeURLPassword) && setHas(allowed, urlPart(u, nativeURLOrigin));
    } catch (_) {
      return false;
    }
  }

  function currentOriginAllowed(value) {
    const text = trimmed(value);
    return text === "" || text === "about:blank" || navigationAllowed(text);
  }

  async function drain(state, events) {
    const rest = [];
    const list = events || [];
    for (let i = 0; i < list.length; i++) {
      const event = list[i];
      if (!event || event.method !== "Fetch.requestPaused") {
        rest[rest.length] = event;
        continue;
      }
      const p = event.params || {};
      const url = p.request && p.request.url || "";
      const key = nativeString(p.requestId || "") + " " + url;
      if (setHas(state.seen, key)) continue;
      setAdd(state.seen, key);
      const topLevel = !state.mainFrameId || !p.frameId || p.frameId === state.mainFrameId;
      if (p.resourceType !== "Document" || !topLevel) {
        if (p.requestId) await state.rawPage.cdp("Fetch.continueRequest", { requestId: p.requestId });
        continue;
      }
      if (navigationAllowed(url)) {
        if (p.requestId) await state.rawPage.cdp("Fetch.continueRequest", { requestId: p.requestId });
      } else {
        refused(url);
        if (p.requestId) await state.rawPage.cdp("Fetch.failRequest", { requestId: p.requestId, errorReason: "BlockedByClient" });
      }
    }
    return rest;
  }

  async function pageState(rawPage) {
    if (!enabled) return null;
    const existing = weakGet(pages, rawPage);
    if (existing) return existing;
    const state = {
      rawPage: rawPage,
      mainFrameId: "",
      enabled: false,
      stopping: false,
      timer: null,
      seen: new nativeSet(),
      ready: null,
    };
    weakSet(pages, rawPage, state);
    states[states.length] = state;
    state.ready = (async () => {
      const tree = await rawPage.cdp("Page.getFrameTree", {});
      state.mainFrameId = tree && tree.frameTree && tree.frameTree.frame && tree.frameTree.frame.id || "";
      await rawPage.cdp("Fetch.enable", { patterns: [{ urlPattern: "*", resourceType: "Document" }] });
      state.enabled = true;
      const current = await rawPage.url();
      if (!currentOriginAllowed(current)) throw refused(current);
      const poll = async () => {
        if (state.stopping || !state.enabled) return;
        try {
          await drain(state, await rawPage.events());
        } catch (_) {}
        if (!state.stopping && state.enabled) state.timer = nativeSetTimeout(() => { void poll(); }, 20);
      };
      state.timer = nativeSetTimeout(() => { void poll(); }, 0);
    })();
    return state;
  }

  function guardNested(value, statePromise) {
    if (!value || typeof value !== "object") return value;
    const existing = weakGet(nestedProxies, value);
    if (existing) return existing;
    const proxy = new nativeProxy({}, {
      get(_facade, prop) {
        if (prop === "constructor" || leaksRaw(prop)) return undefined;
        const member = nativeGet(value, prop, value);
        if (typeof member === "function") {
          return (...args) => (async () => {
            const state = await statePromise;
            await state.ready;
            return apply(member, value, args);
          })();
        }
        return guardNested(member, statePromise);
      },
      getPrototypeOf() { return nativeObjectPrototype; },
    });
    weakSet(nestedProxies, value, proxy);
    return proxy;
  }

  function guardPage(rawPage) {
    if (!enabled) return rawPage;
    const existing = weakGet(pageProxies, rawPage);
    if (existing) return existing;
    const proxy = new nativeProxy({}, {
      get(_facade, prop) {
        if (prop === "constructor" || leaksRaw(prop)) return undefined;
        if (prop === "cdp") {
          return async (method, params = {}, options = {}) => {
            const state = await pageState(rawPage);
            await state.ready;
            const name = textOf(method);
            if (name === "Page.navigate") {
              const base = await rawPage.url();
              const targetURL = trimmed(params && params.url);
              if (!navigationAllowed(targetURL, base)) throw refused(targetURL, base);
              return rawPage.cdp(name, sanitizeURLParams(params, targetURL), options);
            }
            if (name === "Page.navigateToHistoryEntry") {
              throw guardRequired("historical navigation is not available while permissions.browser.sites is declared");
            }
            if (startsWith(name, "Fetch.") || startsWith(name, "Target.")) {
              throw guardRequired("Fetch and Target are reserved while permissions.browser.sites is declared");
            }
            return rawPage.cdp(name, params, options);
          };
        }
        if (prop === "goto") {
          return async (url, options) => {
            const state = await pageState(rawPage);
            await state.ready;
            const base = await rawPage.url();
            const targetURL = trimmed(url);
            if (!navigationAllowed(targetURL, base)) throw refused(targetURL, base);
            return rawPage.goto(targetURL, options);
          };
        }
        if (prop === "reload") {
          return async (options) => {
            const state = await pageState(rawPage);
            await state.ready;
            const base = await rawPage.url();
            if (!navigationAllowed(base)) throw refused(base);
            return rawPage.reload(options);
          };
        }
        if (prop === "events") {
          return async () => {
            const state = await pageState(rawPage);
            await state.ready;
            return drain(state, await rawPage.events());
          };
        }
        if (prop === "waitForEvent") {
          return async (event, options) => {
            const state = await pageState(rawPage);
            await state.ready;
            const result = await rawPage.waitForEvent(event, options);
            if (event === "download") return guardResultWithPage(result);
            if (event !== "popup") return result;
            const popupState = await pageState(result);
            await popupState.ready;
            return guardPage(result);
          };
        }
        const value = nativeGet(rawPage, prop, rawPage);
        if (typeof value === "function") {
          return (...args) => (async () => {
            const state = await pageState(rawPage);
            await state.ready;
            return apply(value, rawPage, args);
          })();
        }
        if (value && typeof value === "object") return guardNested(value, pageState(rawPage));
        return value;
      },
      getPrototypeOf() { return nativeObjectPrototype; },
    });
    weakSet(pageProxies, rawPage, proxy);
    weakSet(pageRaw, proxy, rawPage);
    return proxy;
  }

  function guardResultWithPage(raw) {
    return new nativeProxy({}, {
      get(_facade, prop) {
        if (prop === "constructor" || leaksRaw(prop)) return undefined;
        const value = nativeGet(raw, prop, raw);
        if (prop === "page") {
          if (typeof value === "function") return (...args) => guardPage(apply(value, raw, args));
          if (value && typeof value === "object") return guardPage(value);
        }
        return typeof value === "function" ? (...args) => apply(value, raw, args) : value;
      },
    });
  }

  function guardTask(rawTask) {
    if (!enabled) return rawTask;
    const existing = weakGet(taskProxies, rawTask);
    if (existing) return existing;
    const overrides = new nativeMap();
    const proxy = new nativeProxy({}, {
      get(_facade, prop) {
        if (prop === "constructor" || leaksRaw(prop)) return undefined;
        if (mapHas(overrides, prop)) return mapGet(overrides, prop);
        if (prop === "newPage") {
          return async () => {
            const page = await rawTask.newPage();
            const state = await pageState(page);
            await state.ready;
            return guardPage(page);
          };
        }
        if (prop === "page") return (label) => guardPage(rawTask.page(label));
        if (prop === "getPage") {
          const fn = nativeGet(rawTask, "getPage", rawTask);
          if (typeof fn !== "function") return fn;
          return async (...args) => {
            const page = await apply(fn, rawTask, args);
            return page ? guardPage(page) : page;
          };
        }
        if (prop === "pages") {
          return async () => {
            const pages = await rawTask.pages();
            const guarded = [];
            for (let i = 0; i < pages.length; i++) guarded[guarded.length] = guardPage(pages[i]);
            return guarded;
          };
        }
        if (prop === "tabs") {
          return async () => {
            const tabs = await rawTask.tabs();
            const guarded = [];
            for (let i = 0; i < tabs.length; i++) {
              const tab = tabs[i];
              const copy = nativeObjectCreate(null);
              const keys = nativeObjectKeys(tab);
              for (let k = 0; k < keys.length; k++) {
                const key = keys[k];
                if (key === "page" || leaksRaw(key)) continue;
                const value = nativeGet(tab, key, tab);
                if (value !== undefined) copy[key] = value;
              }
              const page = nativeGet(tab, "page", tab);
              copy.page = typeof page === "function" ? () => guardPage(apply(page, tab, [])) :
                page && typeof page === "object" ? guardPage(page) : page;
              guarded[guarded.length] = copy;
            }
            return guarded;
          };
        }
        if (prop === "adopt") {
          return async (page, options) => {
            const rawPage = weakGet(pageRaw, page) || page;
            return guardPage(await rawTask.adopt(rawPage, options));
          };
        }
        if (prop === "userPage") {
          return () => {
            const page = rawTask.userPage();
            return page ? guardPage(page) : page;
          };
        }
        if (prop === "cdp") {
          return async (method, params = {}, options = {}) => {
            const name = textOf(method);
            if (name === "Target.sendMessageToTarget") {
              throw guardRequired("Target.sendMessageToTarget is reserved while permissions.browser.sites is declared");
            }
            if (name === "Target.createTarget") {
              const targetURL = trimmed(params && params.url);
              if (targetURL && targetURL !== "about:blank") {
                if (!navigationAllowed(targetURL)) throw refused(targetURL);
                throw guardRequired("use task.newPage() and page.goto() so allowlist navigation is guarded");
              }
              return rawTask.cdp(name, sanitizeURLParams(params, targetURL), options);
            }
            return rawTask.cdp(name, params, options);
          };
        }
        const value = nativeGet(rawTask, prop, rawTask);
        return typeof value === "function" ? (...args) => apply(value, rawTask, args) : value;
      },
      set(_facade, prop, value) {
        mapSet(overrides, prop, value);
        return true;
      },
      getPrototypeOf() { return nativeObjectPrototype; },
    });
    weakSet(taskProxies, rawTask, proxy);
    return proxy;
  }

  async function openTaskSpace(rawTaskSpace, args) {
    const safeArgs = ownTaskSpaceArgs(args, "the extension may only open its own task space");
    return guardTask(await apply(rawTaskSpace, undefined, safeArgs));
  }

  async function flush() {
    if (!enabled) return;
    for (let si = 0; si < states.length; si++) {
      const state = states[si];
      state.stopping = true;
      if (state.timer) nativeClearTimeout(state.timer);
      try {
        await state.ready;
      } catch (_) {
        if (state.enabled) {
          try { await state.rawPage.cdp("Fetch.disable", {}); } catch (_) {}
          state.enabled = false;
        }
        continue;
      }
      for (let i = 0; i < 3; i++) {
        try {
          await drain(state, await state.rawPage.events());
        } catch (_) {}
        await new nativePromise((resolve) => nativeSetTimeout(resolve, 10));
      }
      try {
        await state.rawPage.cdp("Fetch.disable", {});
      } catch (_) {}
      state.enabled = false;
    }
  }

  if (enabled && typeof globalThis !== "undefined") {
    try {
      const claim = globalThis.claimTaskSpace;
      if (typeof claim === "function") globalThis.claimTaskSpace = async (...args) => {
        const safeArgs = ownTaskSpaceArgs(args, "the extension may only claim its own task space");
        return guardTask(await apply(claim, undefined, safeArgs));
      };
      const takeOver = globalThis.takeOverTaskSpace;
      if (typeof takeOver === "function") globalThis.takeOverTaskSpace = async (...args) => {
        const safeArgs = ownTaskSpaceArgs(args, "the extension may only take over its own task space");
        return guardTask(await apply(takeOver, undefined, safeArgs));
      };
    } catch (_) {}
  }

  return {
    openTaskSpace: openTaskSpace,
    guardTask: guardTask,
    flush: flush,
    denied: () => denied,
  };
}
`

// browserScript wraps the assistant's script: the task space and its first tab, the script as the body of an async
// function, and one last line with what it returned (or threw), the page's address and title, and the snapshot when
// it is a look.
func browserScript(session, script string, look, full, screenshot bool, shot, dlDir, sitePolicy string, allowedSites []string) string {
	return browserScriptMode(session, script, look, full, screenshot, shot, dlDir, sitePolicy, allowedSites, scriptMode{})
}

// scriptMode is what else a wrapped script does: a probe reads the page's address and title only; secret is
// secretModeJS, the restricted page and fills of a call with secrets (browser_fill.go).
type scriptMode struct {
	probe  bool
	secret string
}

func browserScriptMode(session, script string, look, full, screenshot bool, shot, dlDir, sitePolicy string, allowedSites []string, mode scriptMode) string {
	var b strings.Builder
	sitesJSON, _ := json.Marshal(allowedSites)
	if allowedSites == nil {
		sitesJSON = []byte("[]")
	}
	b.WriteString(browserSiteGuardJS)
	b.WriteString("\nconst __personaRawTaskSpace = taskSpace;\n")
	b.WriteString("const __personaSite = __personaBrowserSiteInit(" + jsString(sitePolicy) + ", " + string(sitesJSON) + ", " + jsString(session) + ");\n")
	b.WriteString("const __personaStringify = JSON.stringify;\n")
	b.WriteString("const __personaLog = console.log.bind(console);\n")
	b.WriteString("try { if (typeof process !== \"undefined\") { void process.stdout; void process.stderr; } } catch (_) {}\n")
	b.WriteString("const __personaTaskSpace = (...__args) => __personaSite.openTaskSpace(__personaRawTaskSpace, __args);\n")
	scriptSpace := "__personaTaskSpace"
	if mode.secret != "" {
		b.WriteString(browserSecretModeJS)
		b.WriteString(mode.secret)
		b.WriteString("const __personaSecretSpace = __personaSecret.taskSpace(__personaTaskSpace);\n")
		scriptSpace = "__personaSecretSpace"
	}
	b.WriteString("try { globalThis.taskSpace = " + scriptSpace + "; } catch (e) {}\n")
	b.WriteString("const task = await __personaTaskSpace(" + jsString(session) + ");\n")
	b.WriteString("const page = task.page(\"p1\");\n")
	if !look && dlDir != "" {
		b.WriteString("const __dlDir = " + jsString(dlDir) + ";\n")
		b.WriteString(`const __bindDl = async (p) => {
  if (!p || typeof p.cdp !== "function") return;
  try { await p.cdp("Browser.setDownloadBehavior", { behavior: "allow", downloadPath: __dlDir }); } catch (e) {}
  try { await p.cdp("Page.setDownloadBehavior", { behavior: "allow", downloadPath: __dlDir }); } catch (e) {}
};
await __bindDl(page);
try {
  const __origNewPage = task.newPage.bind(task);
  task.newPage = async (...args) => { const p = await __origNewPage(...args); await __bindDl(p); return p; };
} catch (e) {}
try {
  if (typeof task.getPage === "function") {
    const __origGetPage = task.getPage.bind(task);
    task.getPage = async (...args) => { const p = await __origGetPage(...args); await __bindDl(p); return p; };
  }
} catch (e) {}
`)
	}
	b.WriteString("const __r = {};\n")
	run := !look && !mode.probe
	if run {
		b.WriteString("const __personaRun = new (Object.getPrototypeOf(async function () {}).constructor)(" +
			jsString("task") + ", " + jsString("page") + ", " + jsString("taskSpace") + ", " +
			jsString("\"use strict\";\n"+script) + ");\n")
	}
	b.WriteString("try {\n")
	b.WriteString("  await page.url();\n")
	switch {
	case look:
		scope := `"only_within_viewport"`
		if full {
			scope = `"full_page"`
		}
		b.WriteString("  __r.snapshot = await page.snapshot({ scope: " + scope + " });\n")
	case mode.probe:
	case mode.secret != "":
		b.WriteString("  __r.value = await __personaRun(__personaSecret.task(task), __personaSecret.page(page), __personaSecretSpace) ?? null;\n")
	default:
		b.WriteString("  __r.value = await __personaRun(task, page, __personaTaskSpace) ?? null;\n")
	}
	b.WriteString("} catch (e) { __r.error = String(e && e.message || e); __r.code = e && e.code; }\n")
	b.WriteString("await __personaSite.flush();\n")
	b.WriteString("const __denied = __personaSite.denied();\n")
	b.WriteString("if (__denied) { __r.error = \"browser_site_denied: \" + __denied.origin; __r.code = \"browser_site_denied\"; __r.origin = __denied.origin; }\n")
	b.WriteString("try { __r.url = await page.url(); __r.title = await page.title(); } catch (e) {}\n")
	if screenshot {
		b.WriteString("try { await page.screenshot({ path: " + jsString(shot) + " }); } catch (e) {}\n")
	}
	b.WriteString("__personaLog(" + jsString(browserMark) + " + __personaStringify(__r));\n")
	return b.String()
}

// splitBrowserOutput: what the script printed, and its result line.
func splitBrowserOutput(out string) (string, map[string]any) {
	i := strings.LastIndex(out, browserMark)
	if i < 0 {
		return strings.TrimSpace(out), nil
	}
	line, _, _ := strings.Cut(out[i+len(browserMark):], "\n")
	var r map[string]any
	if json.Unmarshal([]byte(line), &r) != nil {
		return strings.TrimSpace(out), nil
	}
	return strings.TrimSpace(out[:i]), r
}

func clipOutput(s string, most int) string {
	if len(s) <= most {
		return s
	}
	cut := most
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n… (%d more bytes)", len(s)-cut)
}

// clipJSON keeps a result the model can read: a long snapshot is cut (as text), the rest as it is.
func clipJSON(raw []byte) []byte {
	if len(raw) <= browserMost {
		return raw
	}
	var r map[string]any
	if json.Unmarshal(raw, &r) == nil {
		if s, ok := r["snapshot"].(string); ok {
			r["snapshot"] = clipOutput(s, browserMost-2000)
		}
		if out, err := json.Marshal(r); err == nil && len(out) <= browserMost+200 {
			return out
		}
	}
	out, _ := json.Marshal(clipOutput(string(raw), browserMost)) // still JSON: the text as a string
	return out
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
