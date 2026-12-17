package node

// Operating this Mac for the assistant through Cua Driver (the built-in plugin cua, docs/extensions/computer-use.md). The hub
// asks only about a machine the user turned it on for: a node never looks for cua-driver by itself.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	_ "image/png" // cua-driver's screenshots
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/displays"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// cuaBin is the cua-driver CLI, "" when not installed (tests set it). The resident node (launchd) has only the
// system's PATH: also where Cua's installer puts it, and the app's own copy.
var cuaBin = findCua

// cuaBundle is CuaDriver.app: opening it starts the daemon, which holds the macOS permissions (TCC) under its own name.
const cuaBundle = "com.trycua.driver"

func findCua() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	if p, err := exec.LookPath("cua-driver"); err == nil {
		return p
	}
	var places []string
	if home, err := os.UserHomeDir(); err == nil {
		places = append(places, filepath.Join(home, ".local", "bin", "cua-driver"))
	}
	places = append(places, "/Applications/CuaDriver.app/Contents/MacOS/cua-driver")
	for _, p := range places {
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

var cuaRun = nodekit.CuaRun
var driver = nodekit.CuaStarter(startCua)

// computerStatus is what this Mac has of Cua Driver now (proto.Computer; Enabled is the hub's to say).
func computerStatus(ctx context.Context) proto.Computer {
	c := proto.Computer{}
	if bin := cuaBin(); bin != "" {
		c.Installed = true
		if out, err := cuaRun(ctx, bin, "--version"); err == nil {
			c.Version = nodekit.ParseCuaVersion(out)
		}
		out, _ := cuaRun(ctx, bin, "status")
		c.Daemon = nodekit.CuaDaemonRunning(out)
		c.Accessibility, c.ScreenRecording = "unknown", "unknown"
		if c.Daemon {
			if out, err := cuaRun(ctx, bin, "permissions", "status", "--json"); err == nil {
				c.Accessibility, c.ScreenRecording = nodekit.ParseCuaPermissions(out)
			}
		}
	}
	if out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-n", "Root", "-d1").Output(); err == nil {
		c.Desktop = parseConsole(string(out), os.Getuid())
	}
	c.ScreenSharing = screenSharing(ctx)
	c.Displays = displays.ScreenDisplays(ctx, c.ScreenSharing)
	c.ScreenVideo = screenVideoStatus(ctx) // #3954: nil until advertiseScreenVideo
	c.ScreenInput = screenInputStatus(ctx) // #7775: nil without Persona Input
	c.PhoneScreen = phoneScreenStatus(ctx) // #9314: nil without a Persona Input that has it
	c.Ready, c.Note = computerReady(c)
	c.Backend = "cua"
	c.Job = currentJob()
	// Last, after the job was read: the hub keeps the answer with the latest checked, whatever order the answers of
	// questions asked at once arrive in.
	c.Checked = time.Now().UTC()
	return c
}

// screenPort is where macOS's Screen Sharing (VNC) listens; the live screen reaches it through the hub's port relay.
const screenPort = 5900

// screenSharing: macOS's Screen Sharing answers on 127.0.0.1:5900.
func screenSharing(ctx context.Context) bool {
	return answersRFB(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(screenPort)))
}

// answersRFB: what listens at addr greets with RFB's version ("RFB 003.889" from macOS).
func answersRFB(ctx context.Context, addr string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	greeting := make([]byte, 4)
	_, err = io.ReadFull(c, greeting)
	return err == nil && string(greeting) == "RFB "
}

var consoleLocked = lazyre.New(`"IOConsoleLocked" = Yes`)

// parseConsole reads `ioreg -n Root -d1`: whose desktop is on screen (IOConsoleUsers) and whether it is locked.
// active: uid's desktop is on the console and unlocked; locked; away: uid has no desktop on the console (logged out,
// another user switched in, the login window). "" when ioreg says nothing about it.
func parseConsole(out string, uid int) string {
	_, users, ok := strings.Cut(out, `"IOConsoleUsers" = (`)
	if !ok {
		return ""
	}
	mine := regexp.MustCompile(`"kCGSSessionUserIDKey"=` + strconv.Itoa(uid) + `\b`)
	for _, d := range strings.Split(users, "{") {
		if !mine.MatchString(d) || !strings.Contains(d, `"kCGSSessionOnConsoleKey"=Yes`) {
			continue
		}
		if strings.Contains(d, `"CGSSessionScreenIsLocked"=Yes`) || consoleLocked.MatchString(out) {
			return "locked"
		}
		return "active"
	}
	return "away"
}

// computerReady: whether the assistant can operate the Mac now, and if not what is missing, for the app.
func computerReady(c proto.Computer) (bool, string) {
	var missing []string
	if c.Accessibility == "missing" {
		missing = append(missing, "辅助功能")
	}
	if c.ScreenRecording == "missing" {
		missing = append(missing, "屏幕录制")
	}
	switch {
	case !c.Installed:
		return false, "这台 Mac 上没有装 Cua Driver"
	case !c.Daemon:
		return false, "Cua Driver 没在运行，助手要用时会自动打开它"
	case len(missing) > 0:
		return false, "Cua Driver 还没有" + strings.Join(missing, "、") + "权限：在这台 Mac 上运行 cua-driver permissions grant，在弹出的窗口里允许"
	case c.Accessibility != "granted" || c.ScreenRecording != "granted":
		return false, "读不到 Cua Driver 的权限"
	case c.Desktop == "locked":
		return false, "这台 Mac 锁屏了：解锁后才能操控。屏幕共享开着时，可以在它的画面上输登录密码解锁"
	case c.Desktop == "away":
		return false, "这台 Mac 现在没有你登录的桌面（退出登录或切到了别的用户），操控不了"
	}
	return true, ""
}

// computerTools are the Cua Driver tools the hub may call: reading, and run_script / run_steps, which act through the
// daemon's own checks; start_session starts the call's own label again after it ended (#7590, the hub's
// computer_session.go says when). Not its settings, updates, extensions or clipboard.
var computerTools = map[string]bool{
	"get_desktop_state": true, "get_accessibility_tree": true, "get_window_state": true, "list_apps": true, "list_windows": true,
	"run_script": true, "run_steps": true, "start_session": true,
}

// openPath opens an app (startCua); a test's stand-in records what it was asked.
var openPath = "/usr/bin/open"

// computerCall runs one Cua Driver tool (computer.call): args go to persistent `cua-driver mcp` (or fallback
// `cua-driver call`) with the hub's session label, so element tokens from one call work in the next one of the same
// conversation; a screenshot comes back as an image beside the tool's JSON, optionally diffed or zoom-cropped.
func computerCall(ctx context.Context, params json.RawMessage) (*proto.ComputerResult, error) {
	var p struct {
		Session string          `json:"session"`
		Tool    string          `json:"tool"`
		Args    json.RawMessage `json:"args"`
		// The Mac stays awake for a while after (awake.go), as the plugin's "Keep awake while operating or with VNC open" says.
		KeepAwake bool `json:"keep_awake"`
		// The plugin's "Click sound": none, foreground or all (cua_extras.go).
		ClickSound string `json:"click_sound"`
		// Secrets are run_steps' fills, staged after the user approved them (computer_fill.go); a node without
		// nodeproto.ComputerSecretFill is never sent them.
		Secrets *proto.ComputerSecretFill `json:"secrets"`
		// Diff enables static-frame dedup and dirty-rect ROI cropping on any screenshot this call returns.
		Diff bool `json:"diff,omitempty"`
		// ZoomRegion crops a lossless high-fidelity region from any screenshot this call returns.
		ZoomRegion *proto.ImageRect `json:"zoom_region,omitempty"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	if !computerTools[p.Tool] {
		return nil, fmt.Errorf("computer.call: %q is not a tool the hub may call", p.Tool)
	}
	if p.Secrets != nil && (p.Tool != "run_steps" || p.Session == "") {
		return nil, errors.New("computer.call: secrets go with run_steps under the conversation's session")
	}
	if p.KeepAwake {
		awake.operated()
	}
	bin := cuaBin()
	if bin == "" {
		return nil, &rpc.Error{Code: "not_installed", Message: "这台 Mac 上没有装 Cua Driver"}
	}
	args := map[string]any{}
	if len(p.Args) > 0 {
		if err := json.Unmarshal(p.Args, &args); err != nil {
			return nil, errors.New("computer.call: args must be an object")
		}
	}
	if args == nil { // "args": null: Unmarshal set the map to nil, and writing the session label to it would panic
		args = map[string]any{}
	}
	if p.Tool == "start_session" { // the call's own label, nothing else: no other's, no cursor or capture settings
		if p.Session == "" {
			return nil, errors.New("computer.call: start_session needs the call's session label")
		}
		args = map[string]any{}
	}
	if _, ok := args["session"]; !ok && p.Session != "" {
		args["session"] = p.Session
	}
	var res *proto.ComputerResult
	var err error
	if p.Secrets != nil {
		res, err = computerFillCall(ctx, bin, p.Session, p.ClickSound, *p.Secrets, args)
	} else {
		playClicks(p.ClickSound, p.Tool, args)
		res, err = driver.Call(ctx, bin, p.Session, p.Tool, args, p.Diff, p.ZoomRegion)
	}
	if scrub := computerFillMemory.scrubber(p.Session); scrub != nil {
		scrubComputer(scrub, res)
		if err != nil {
			err = errors.New(scrubText(scrub, err.Error()))
		}
	}
	return res, err
}

// computerFillCall is run_steps with secrets (computer_fill.go): the values taken from their ticket, the steps checked
// and run, a password only after its field proved to be a password field.
func computerFillCall(ctx context.Context, bin, session, sound string, sec proto.ComputerSecretFill, args map[string]any) (*proto.ComputerResult, error) {
	fill, err := startComputerFill(sec)
	if err != nil {
		return nil, err
	}
	defer fill.stop()
	nonce, err := randomHex(8)
	if err != nil {
		return nil, err
	}
	fills, err := fill.steps(args, nonce, time.Now())
	if err != nil {
		return nil, errors.New("Nothing was filled: " + err.Error())
	}
	// hidden from here on, in this call's answer and the conversation's next ones, failures included, also as JSON
	// writes them inside a string (Cua Driver's errors quote its input)
	for _, v := range slices.Concat(fill.values, fill.used) {
		computerFillMemory.remember(session, fillForms(v)...)
	}
	playClicks(sound, "run_steps", args)
	return fill.run(func(tool string, input []byte) (*proto.ComputerResult, error) {
		return driver.InvokeFill(ctx, bin, tool, input)
	},
		args, nonce, fills)
}

// cuaEnded: Cua Driver refused a call because its session had ended.
// startCua opens CuaDriver.app in the background (its daemon, under its own permissions) and waits for it a little;
// without the agent cursor while this node has turned that off (cua_extras.go).
func startCua(ctx context.Context, bin string) {
	open := []string{"-g", "-b", cuaBundle}
	if cursorOff.Load() {
		open = append(open, "--args", "serve", "--no-overlay")
	}
	if err := exec.CommandContext(ctx, openPath, open...).Run(); err != nil {
		return
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if out, _ := cuaRun(ctx, bin, "status"); nodekit.CuaDaemonRunning(out) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// screenshotImage lives in nodekit, shared with the subpackages.
var screenshotImage = nodekit.ScreenshotImage

// computerInspect uses the same per-session output scrubbing as computer.call.
func computerInspect(ctx context.Context, params json.RawMessage) (*proto.ComputerResult, error) {
	var req proto.ComputerInspectRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	if req.KeepAwake {
		awake.operated()
	}
	bin := cuaBin()
	if bin == "" {
		return nil, &rpc.Error{Code: "not_installed", Message: "Cua Driver is not installed on this Mac"}
	}
	res, err := driver.Inspect(ctx, bin, req)
	if scrub := computerFillMemory.scrubber(req.Session); scrub != nil {
		scrubComputer(scrub, res)
		if res != nil && res.Ambiguous != nil {
			for i := range res.Ambiguous.Candidates {
				w := &res.Ambiguous.Candidates[i]
				w.Title = scrubText(scrub, w.Title)
				w.App = scrubText(scrub, w.App)
			}
		}
		if err != nil {
			err = errors.New(scrubText(scrub, err.Error()))
		}
	}
	return res, err
}
