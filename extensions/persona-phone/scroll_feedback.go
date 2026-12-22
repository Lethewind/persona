package main

import (
	"fmt"
	"slices"
)

const scrollAdvice = "Try the list's scroll ref or a different swipe inside the list away from floating controls. If already at the end, report that; otherwise inspect_screen or ask_user."

// Do not keep screenshots or export row labels. Compare the visible rows, ignoring
// ephemeral refs, focus and changes outside the list (such as the status clock).
type scrollRow struct {
	role, name string
	x, y       int
}

type scrollAttempt struct {
	step                int
	action, target, pkg string
	display             int
	hash                int64
	area                []int
	rows                []scrollRow
}

func newScrollAttempt(step int, action string, params map[string]any, obs screenObserveResponse) *scrollAttempt {
	s := &scrollAttempt{step: step, action: action, target: summarizeStepTarget(action, params),
		pkg: obs.TopPackage, display: obs.DisplayID, hash: obs.UIHash}
	x, hasX := intParam(params, "x1")
	y, hasY := intParam(params, "y1")
	for _, e := range obs.Elements {
		if !e.Scrollable || len(e.Bounds) != 4 {
			continue
		}
		if (action == "scroll" && params["ref"] == e.Ref) ||
			(action == "swipe" && hasX && hasY && inScrollArea(e.Bounds, x, y)) {
			s.area = e.Bounds
			break
		}
	}
	s.rows = s.visibleRows(obs)
	return s
}

func inScrollArea(b []int, x, y int) bool {
	return x >= b[0] && x < b[2] && y >= b[1] && y < b[3]
}

func (s *scrollAttempt) visibleRows(obs screenObserveResponse) []scrollRow {
	var rows []scrollRow
	for _, e := range obs.Elements {
		if e.Secret || e.Scrollable || isSystemChromeElement(e, obs) ||
			(s.area != nil && !inScrollArea(s.area, e.CenterX, e.CenterY)) {
			continue
		}
		rows = append(rows, scrollRow{e.Role, e.Name, e.CenterX, e.CenterY})
	}
	return rows
}

func (s *scrollAttempt) outcome(obs screenObserveResponse) (string, string) {
	prefix := fmt.Sprintf("%s %s: ", s.action, s.target)
	if s.pkg == obs.TopPackage && s.display == obs.DisplayID {
		rows := s.visibleRows(obs)
		if len(s.rows) > 0 && len(rows) > 0 {
			if !slices.Equal(s.rows, rows) {
				return "scroll_changed", prefix + fmt.Sprintf("visible content changed (elements %d -> %d). Verify the intended rows.", len(s.rows), len(rows))
			}
		} else if s.hash == 0 || s.hash != obs.UIHash {
			return "scroll_unverified", prefix + "cannot verify scrolling from the available screen data. Inspect the screen."
		}
		return "scroll_unchanged", prefix + "screen unchanged (屏幕没变，未观察到滚动). Do not repeat. " + scrollAdvice
	}
	return "scroll_unverified", prefix + "app or display changed; scrolling unverified."
}
