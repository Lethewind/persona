package main

import (
	"fmt"
	"math"
	"strings"
)

const (
	// Two identical taps after going back are tolerated (the second may be a deliberate
	// re-check); the third is a detour loop and is blocked.
	hubVisualDetourMaxTaps       = 2
	hubVisualDetourTapTolerance  = 96
	visualDetourMeanLuma         = 2.5
	visualDetourChangedCellRatio = 0.06
)

// fingerprintsNearIdentical treats minor overlay motion (capsule drag, clock/nav repaint) as the
// same list, while a scroll to different rows still counts as a different screen.
func fingerprintsNearIdentical(a, b screenshotFingerprint) bool {
	if len(a.Cells) == 0 || len(b.Cells) == 0 || len(a.Cells) != len(b.Cells) {
		return false
	}
	var total float64
	changedCells := 0
	for i := range a.Cells {
		diff := math.Abs(a.Cells[i] - b.Cells[i])
		total += diff
		if diff >= visualChangeCellLuma {
			changedCells++
		}
	}
	meanDiff := total / float64(len(a.Cells))
	changedFraction := float64(changedCells) / float64(len(a.Cells))
	return meanDiff <= visualDetourMeanLuma && changedFraction <= visualDetourChangedCellRatio
}

// visualDetourGuard tracks "tap -> wait* -> back -> tap the same card" loops on a visually
// near-identical list. It is only fed from visual steps, so text-mode actions are untouched.
type visualDetourGuard struct {
	hasLastTap   bool
	lastX        int
	lastY        int
	lastFP       screenshotFingerprint
	backSinceTap bool
	repeatTaps   int
}

func (g *visualDetourGuard) reset() {
	*g = visualDetourGuard{}
}

func (g *visualDetourGuard) sameTapContext(x, y int, fp screenshotFingerprint) bool {
	if !g.hasLastTap || !g.backSinceTap {
		return false
	}
	if !fingerprintsNearIdentical(fp, g.lastFP) {
		return false
	}
	dx := x - g.lastX
	dy := y - g.lastY
	if dx < 0 {
		dx = -dx
	}
	if dy < 0 {
		dy = -dy
	}
	return dx <= hubVisualDetourTapTolerance && dy <= hubVisualDetourTapTolerance
}

// wouldBlock reports whether this tap would be the third identical detour. It does not mutate.
func (g *visualDetourGuard) wouldBlock(x, y int, fp screenshotFingerprint) bool {
	return g.sameTapContext(x, y, fp) && g.repeatTaps+1 >= hubVisualDetourMaxTaps
}

// note records an action that the phone accepted. Waits keep the state; back marks a return;
// scroll/swipe or a different tap starts a new context.
func (g *visualDetourGuard) note(action string, x, y int, hasPoint bool, fp screenshotFingerprint) {
	switch action {
	case "wait", "inspect_screen":
		return
	case "press_back":
		if g.hasLastTap {
			g.backSinceTap = true
		}
		return
	case "tap", "tap_xy", "double_tap", "long_press":
		if !hasPoint {
			g.reset()
			return
		}
		if g.sameTapContext(x, y, fp) {
			g.repeatTaps++
		} else {
			g.repeatTaps = 0
		}
		g.hasLastTap = true
		g.lastX, g.lastY = x, y
		g.lastFP = fp
		g.backSinceTap = false
		return
	case "scroll", "swipe", "input_text", "fill_verification_code",
		"launch_app", "press_home", "press_recents", "list_apps":
		g.reset()
	}
}

// actionTapPoint returns the physical tap point for a plan, including ref-based taps.
func actionTapPoint(action string, params map[string]any, obs screenObserveResponse) (int, int, bool) {
	switch action {
	case "tap_xy", "tap", "double_tap", "long_press":
	default:
		return 0, 0, false
	}
	if x, okX := intParam(params, "x"); okX {
		if y, okY := intParam(params, "y"); okY {
			return x, y, true
		}
	}
	ref, _ := params["ref"].(string)
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return 0, 0, false
	}
	for _, el := range obs.Elements {
		if !strings.EqualFold(el.Ref, ref) {
			continue
		}
		if el.CenterX > 0 || el.CenterY > 0 {
			return el.CenterX, el.CenterY, true
		}
		if len(el.Bounds) == 4 {
			return (el.Bounds[0] + el.Bounds[2]) / 2, (el.Bounds[1] + el.Bounds[3]) / 2, true
		}
	}
	return 0, 0, false
}

func visualDetourFeedback() string {
	return "Detour loop blocked: you already tapped this same spot on a near-identical list after going back. Do not tap this card again. The wanted item is probably above the clipped top: scroll up / swipe down to reveal earlier rows, scan both directions, and compare the FULL title rather than a similar premium/variant item. If it is not there, stop and call ask_user or hand_to_user instead of repeating the same detour."
}

// visualStaticRowMax is the largest number of non-scrolling app/overlay controls that still
// counts as "no list evidence": a screen with system bars and one or two static controls does
// not expose usable rows for the native-list comparison.
const visualStaticRowMax = 2

// sparseScrollVisualChange decides whether a scroll/swipe attempt on a screen without a list
// must be judged by the fresh frame instead of the fixed accessibility rows. It is deliberately
// narrow: a detected scrollable container or more than a couple of rows keeps the row/hash
// comparison from the native-list scroll guard authoritative, so unrelated image or overlay
// motion cannot dismiss a genuinely stalled native list. The returned signal only says the
// frame changed; it is never proof that the wanted content became visible.
func sparseScrollVisualChange(attempt *scrollAttempt, obs screenObserveResponse, visualChanged bool) bool {
	if attempt == nil || !visualChanged || attempt.area != nil || len(attempt.rows) > visualStaticRowMax {
		return false
	}
	return visualSparseCoordinateMode(obs)
}

// scrollVisualChangedFeedback accompanies a scroll whose rows were unavailable but whose fresh
// frame changed. It must not claim that the gesture succeeded or that the target was found.
func scrollVisualChangedFeedback(s *scrollAttempt) string {
	if s == nil {
		return "The accessibility tree has no usable list rows and did not change, but the fresh screenshot changed. The gesture may have taken effect; verify the intended content in the current frame, and continue scrolling if it is not visible yet."
	}
	return fmt.Sprintf("%s %s: the accessibility tree has no usable list rows and did not change, but the fresh screenshot changed. The gesture may have taken effect; verify the intended content in the current frame, and continue scrolling if it is not visible yet.", s.action, s.target)
}
