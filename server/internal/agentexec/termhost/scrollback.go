package termhost

import "strings"

// AboveScreen returns the output older than the screen, then the screen. The
// output ends with what the screen shows, so it is cut where the screen's rows
// start: the place in it where most of the screen's rows follow in order (the
// latest of equals). Blank lines are passed over, since a screen read may leave
// them out, and the screen's last rows may differ (a prompt the read shows
// without the text typed into it). No such place: all the output, then the
// screen.
func AboveScreen(out, shown []string) []string {
	var rows []string // the screen's rows with text
	for _, s := range shown {
		if s = strings.TrimRight(s, " "); s != "" {
			rows = append(rows, s)
		}
	}
	if len(rows) == 0 {
		return out
	}
	var text []int // where out has text
	for i, l := range out {
		if strings.TrimSpace(l) != "" {
			text = append(text, i)
		}
	}
	cut, best := len(out), 0
	for c := len(text) - 1; c >= 0; c-- {
		run := 0
		for run < len(rows) && c+run < len(text) && strings.TrimRight(out[text[c+run]], " ") == rows[run] {
			run++
		}
		if run > best {
			cut, best = text[c], run
		}
	}
	if best < min(2, len(rows)) {
		cut = len(out)
	}
	return append(append(make([]string, 0, cut+len(shown)), out[:cut]...), shown...)
}
