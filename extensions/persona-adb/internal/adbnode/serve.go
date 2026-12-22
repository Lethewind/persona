package adbnode

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

// Serve handles one node-side connector call. The hub forwards a single
// "call" method carrying adbwire.Call; the node answers the matching result.
// It also answers "ping" for the doctor/online check.
func Serve(ctx context.Context, r *Runner, method string, params json.RawMessage) (any, error) {
	switch method {
	case "ping":
		return map[string]any{"ok": true, "pong": true}, nil
	case "call":
		var c adbwire.Call
		if len(params) > 0 {
			if err := json.Unmarshal(params, &c); err != nil {
				return nil, fmt.Errorf("invalid call params: %w", err)
			}
		}
		return Dispatch(ctx, r, c), nil
	default:
		return nil, fmt.Errorf("unknown node method %q", method)
	}
}

// Dispatch executes one adbwire.Call.
func Dispatch(ctx context.Context, r *Runner, c adbwire.Call) any {
	switch c.Op {
	case "ping":
		return adbwire.Result{OK: true, ExitCode: 0, Stdout: "pong"}
	case "devices":
		return r.Devices(ctx)
	case "mdns":
		return r.MDNServices(ctx)
	case "shell":
		return r.Shell(ctx, c.Serial, c.Args, c.TimeoutSeconds, c.MaxOutputBytes)
	case "screenshot":
		return r.Screenshot(ctx, c.Serial)
	case "ui_tree":
		return r.UIXML(ctx, c.Serial)
	case "tap":
		return r.Tap(ctx, c.Serial, c.X, c.Y)
	case "key":
		return r.Key(ctx, c.Serial, c.KeyCode)
	case "swipe":
		return r.Swipe(ctx, c.Serial, c.X, c.Y, c.X2, c.Y2, c.DurationMs)
	case "longpress":
		return r.LongPress(ctx, c.Serial, c.X, c.Y, c.DurationMs)
	case "text":
		useKB := true
		if c.UseADBKeyboard != nil {
			useKB = *c.UseADBKeyboard
		}
		rep := r.InputText(ctx, TextOptions{
			Serial:            c.Serial,
			Text:              c.Text,
			X:                 c.X,
			Y:                 c.Y,
			LongPressMs:       c.DurationMs,
			TryKey279First:    c.TryKey279First,
			UseADBKeyboard:    useKB,
			PasteX:            c.PasteX,
			PasteY:            c.PasteY,
			ClipboardExternal: c.ClipboardExternal,
			TimeoutS:          c.TimeoutSeconds,
		})
		out := adbwire.TextResult{
			Result:    rep.Result,
			Clipboard: rep.Clipboard,
			Path:      rep.Path,
			Readback:  rep.Readback,
		}
		if rep.Menu != nil {
			out.Menu = &adbwire.MenuTarget{
				X: rep.Menu.X, Y: rep.Menu.Y, Label: rep.Menu.Label, Source: rep.Menu.Source,
			}
		}
		for _, s := range rep.Steps {
			out.Steps = append(out.Steps, adbwire.TextStep{Name: s.Name, OK: s.OK, Detail: s.Detail})
		}
		return out
	case "install":
		return install(ctx, r, c)
	case "connect":
		return r.Connect(ctx, c.Address)
	case "disconnect":
		return r.Shell(ctx, "", []string{"disconnect"}, 15, 4096)
	default:
		return adbwire.Result{OK: false, Error: "unknown_op", Message: "unknown op " + c.Op}
	}
}

func install(ctx context.Context, r *Runner, c adbwire.Call) adbwire.Result {
	if c.Path == "" {
		return adbwire.Result{OK: false, Error: "bad_args", Message: "install requires a local apk path on the node"}
	}
	args := []string{"install"}
	if c.Reinstall {
		args = append(args, "-r")
	}
	args = append(args, c.Path)
	return r.Shell(ctx, c.Serial, args, 300, 8192)
}
