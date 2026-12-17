package nodekit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

func applyComputerScreenshot(res *proto.ComputerResult, rawImg []byte, session string, scopes []string, diff bool, zoom *proto.ImageRect) {
	if res == nil || len(rawImg) == 0 {
		return
	}
	var keys []string
	if session != "" {
		keys = make([]string, 0, len(scopes))
		for _, s := range scopes {
			if s != "" {
				keys = append(keys, fmt.Sprintf("%d:%s%s", len(session), session, s))
			}
		}
	}
	diffRes := defaultComputerFrames.ProcessBytes(keys, rawImg, frameDiffOptions{
		Diff:       diff,
		ZoomRegion: zoom,
	})
	res.Image = diffRes.Image
	res.Unchanged = diffRes.Unchanged
	res.DirtyRect = diffRes.DirtyRect
	res.FullWidth = diffRes.FullWidth
	res.FullHeight = diffRes.FullHeight
}

func inspectFrameScopes(app string, pid, windowID int) []string {
	var scopes []string
	if windowID > 0 {
		scopes = append(scopes, fmt.Sprintf("win:%d", windowID))
	}
	if pid > 0 {
		scopes = append(scopes, fmt.Sprintf("pid:%d", pid))
	}
	if a := strings.ToLower(strings.TrimSpace(app)); a != "" {
		scopes = append(scopes, "app:"+a)
	}
	return scopes
}

func callFrameScopes(tool string, args map[string]any, output json.RawMessage) []string {
	if tool == "get_desktop_state" {
		return []string{"desktop"}
	}
	wid := jsonArgInt(args["window_id"])
	pid := jsonArgInt(args["pid"])
	app, _ := args["app"].(string)
	if wid == 0 && len(output) > 0 {
		var r struct {
			Steps []struct {
				Target struct {
					Window struct {
						PID      int `json:"pid"`
						WindowID int `json:"window_id"`
					} `json:"window"`
				} `json:"target"`
			} `json:"steps"`
		}
		if json.Unmarshal(output, &r) == nil && len(r.Steps) > 0 {
			w := r.Steps[len(r.Steps)-1].Target.Window
			wid = w.WindowID
			if pid == 0 {
				pid = w.PID
			}
		}
	}
	return inspectFrameScopes(app, pid, wid)
}

func jsonArgInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	default:
		return 0
	}
}

// Inspect resolves the requested window locally before reading the tree and optional image.
func (startCua CuaStarter) Inspect(ctx context.Context, bin string, req proto.ComputerInspectRequest) (*proto.ComputerResult, error) {
	invoke := func(tool string, args map[string]any) (*proto.ComputerResult, []byte, error) {
		if args == nil {
			args = map[string]any{}
		}
		if _, ok := args["session"]; !ok && req.Session != "" {
			args["session"] = req.Session
		}
		input, _ := json.Marshal(args)
		return startCua.callRaw(ctx, bin, req.Session, tool, input)
	}

	// Full-screen mode: accessibility tree + optional desktop screenshot.
	if req.App == "" && req.PID == 0 && req.WindowID == 0 {
		tree, _, err := invoke("get_accessibility_tree", map[string]any{})
		if err != nil {
			return nil, err
		}
		if req.Screenshot {
			_, deskImg, err := invoke("get_desktop_state", map[string]any{})
			if err != nil {
				return nil, err
			}
			applyComputerScreenshot(tree, deskImg, req.Session, []string{"desktop"}, req.Diff, req.ZoomRegion)
		}
		return tree, nil
	}

	// App/window mode: resolve (pid, windowID) locally when window_id is not specified.
	pid, windowID := req.PID, req.WindowID
	if windowID == 0 {
		pick, lerr := inspectChooseWindow(invoke, req.App, pid)
		switch {
		case lerr != nil && pid != 0:
			return nil, lerr
		case lerr != nil:
			// Windows list could not be read for app name: fall through to run_script(getApp).
		case len(pick.Candidates) > 0:
			amb := &proto.ComputerInspectAmbiguous{
				Processes:  pick.Processes,
				Candidates: pick.Candidates,
			}
			return &proto.ComputerResult{Ambiguous: amb}, nil
		case pick.WindowID != 0:
			pid, windowID = pick.PID, pick.WindowID
		case pid != 0:
			return nil, fmt.Errorf("pid %d (%s) has no window to read", pid, req.App)
		}
	}

	if windowID == 0 {
		appLit, _ := json.Marshal(req.App)
		script := "const a = await cua.getApp(" + string(appLit) + "); return {pid: a.pid, window_id: a.windowId};"
		found, _, err := invoke("run_script", map[string]any{"script": script})
		if err != nil {
			return nil, err
		}
		var r struct {
			OK    bool `json:"ok"`
			Value struct {
				PID      int `json:"pid"`
				WindowID int `json:"window_id"`
			} `json:"value"`
		}
		if json.Unmarshal(found.Output, &r) != nil || !r.OK || r.Value.WindowID == 0 {
			msg := strings.TrimSpace(string(found.Output))
			if msg == "" {
				msg = strings.TrimSpace(found.Text)
			}
			if msg == "" {
				msg = fmt.Sprintf("could not find window for %s", req.App)
			}
			return nil, errors.New(msg)
		}
		pid, windowID = r.Value.PID, r.Value.WindowID
	}

	in := map[string]any{
		"window_id":          windowID,
		"include_screenshot": req.Screenshot,
	}
	if pid != 0 {
		in["pid"] = pid
	}
	if req.Query != "" {
		in["query"] = req.Query
	}
	state, rawImg, err := invoke("get_window_state", in)
	if err != nil {
		return nil, err
	}
	state.PID = pid
	state.WindowID = windowID
	if req.Screenshot && len(rawImg) > 0 {
		applyComputerScreenshot(state, rawImg, req.Session, inspectFrameScopes(req.App, pid, windowID), req.Diff, req.ZoomRegion)
	}
	return state, nil
}

// ---- Window disambiguation (aligned with extmgr/computer_window.go) ----

type cuaInspectWindow struct {
	WindowID int    `json:"window_id"`
	PID      int    `json:"pid"`
	AppName  string `json:"app_name"`
	Title    string `json:"title"`
	Bounds   struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"bounds"`
	Layer          int  `json:"layer"`
	ZIndex         *int `json:"z_index"`
	OnScreen       bool `json:"is_on_screen"`
	OnCurrentSpace bool `json:"on_current_space"`
}

func (w cuaInspectWindow) titled() bool { return strings.TrimSpace(w.Title) != "" }

func (w cuaInspectWindow) z() int {
	if w.ZIndex == nil {
		return -1
	}
	return *w.ZIndex
}

func betterInspectWindow(a, b cuaInspectWindow) bool {
	switch {
	case a.titled() != b.titled():
		return a.titled()
	case a.OnCurrentSpace != b.OnCurrentSpace:
		return a.OnCurrentSpace
	case a.OnScreen != b.OnScreen:
		return a.OnScreen
	}
	return a.z() > b.z()
}

type inspectWindowPick struct {
	PID, WindowID int
	Processes     int
	Candidates    []proto.ComputerWindowCandidate
}

func parseInspectWindows(raw json.RawMessage) ([]cuaInspectWindow, bool) {
	var out struct {
		Windows *[]cuaInspectWindow `json:"windows"`
	}
	if json.Unmarshal(raw, &out) != nil || out.Windows == nil {
		return nil, false
	}
	return *out.Windows, true
}

func pickInspectWindow(windows []cuaInspectWindow, app string, active func(pid int) bool) inspectWindowPick {
	exact := false
	if app != "" {
		for _, w := range windows {
			if strings.EqualFold(w.AppName, app) {
				exact = true
				break
			}
		}
	}
	best := map[int]cuaInspectWindow{}
	for _, w := range windows {
		if w.Layer != 0 || w.WindowID == 0 || (exact && !strings.EqualFold(w.AppName, app)) {
			continue
		}
		if b, ok := best[w.PID]; !ok || betterInspectWindow(w, b) {
			best[w.PID] = w
		}
	}
	left := make([]cuaInspectWindow, 0, len(best))
	for _, w := range best {
		left = append(left, w)
	}
	pick := inspectWindowPick{Processes: len(left)}
	keep := func(ok func(cuaInspectWindow) bool) {
		var kept []cuaInspectWindow
		for _, w := range left {
			if ok(w) {
				kept = append(kept, w)
			}
		}
		if len(kept) > 0 {
			left = kept
		}
	}
	if len(left) > 1 {
		keep(cuaInspectWindow.titled)
		keep(func(w cuaInspectWindow) bool { return w.OnCurrentSpace })
	}
	if len(left) > 1 && active != nil {
		keep(func(w cuaInspectWindow) bool { return active(w.PID) })
	}
	switch len(left) {
	case 0:
		return pick
	case 1:
		pick.PID, pick.WindowID = left[0].PID, left[0].WindowID
		return pick
	}
	sort.Slice(left, func(i, j int) bool { return left[i].PID < left[j].PID })
	for _, w := range left {
		pick.Candidates = append(pick.Candidates, proto.ComputerWindowCandidate{
			PID:          w.PID,
			WindowID:     w.WindowID,
			App:          w.AppName,
			Title:        w.Title,
			Width:        int(w.Bounds.Width),
			Height:       int(w.Bounds.Height),
			CurrentSpace: w.OnCurrentSpace,
		})
	}
	return pick
}

func inspectChooseWindow(
	invoke func(tool string, args map[string]any) (*proto.ComputerResult, []byte, error),
	app string,
	pid int,
) (inspectWindowPick, error) {
	in := map[string]any{"app": app}
	if pid != 0 {
		in = map[string]any{"pid": pid}
	}
	res, _, err := invoke("list_windows", in)
	if err != nil {
		return inspectWindowPick{}, err
	}
	windows, ok := parseInspectWindows(res.Output)
	if !ok {
		return inspectWindowPick{}, fmt.Errorf("the windows of %s could not be read", app)
	}
	if pid != 0 {
		windows = slices.DeleteFunc(windows, func(w cuaInspectWindow) bool { return w.PID != pid })
	}
	pick := pickInspectWindow(windows, app, nil)
	if len(pick.Candidates) > 0 {
		if active := inspectActiveApps(invoke); active != nil {
			pick = pickInspectWindow(windows, app, active)
		}
	}
	return pick, nil
}

func inspectActiveApps(invoke func(tool string, args map[string]any) (*proto.ComputerResult, []byte, error)) func(pid int) bool {
	res, _, err := invoke("list_apps", map[string]any{})
	if err != nil {
		return nil
	}
	var out struct {
		Apps []struct {
			PID    int  `json:"pid"`
			Active bool `json:"active"`
		} `json:"apps"`
	}
	if json.Unmarshal(res.Output, &out) != nil {
		return nil
	}
	on := map[int]bool{}
	for _, a := range out.Apps {
		if a.Active {
			on[a.PID] = true
		}
	}
	return func(pid int) bool { return on[pid] }
}
