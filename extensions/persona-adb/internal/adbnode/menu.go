package adbnode

import (
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
)

// uiNode is the subset of a uiautomator dump <node> we need. Nodes nest, so
// Children recurses through the whole hierarchy.
type uiNode struct {
	XMLName   xml.Name `xml:"node"`
	Text      string   `xml:"text,attr"`
	Desc      string   `xml:"content-desc,attr"`
	Class     string   `xml:"class,attr"`
	Bounds    string   `xml:"bounds,attr"`
	Clickable string   `xml:"clickable,attr"`
	Focused   string   `xml:"focused,attr"`
	Children  []uiNode `xml:"node"`
}

type uiHierarchy struct {
	XMLName xml.Name `xml:"hierarchy"`
	Nodes   []uiNode `xml:"node"`
}

// menuTarget is a tappable center point for the Paste menu item.
type menuTarget struct {
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Label  string `json:"label"`
	Source string `json:"source"` // text|content-desc
}

// pasteLabels are the system menu labels that mean "paste" across locales
// observed on MIUI/HyperOS and AOSP.
var pasteLabels = []string{
	"粘贴", "貼上", "Paste", "PASTE",
}

// FindPasteMenu parses a uiautomator XML dump and returns the best Paste menu
// target. It prefers exact text/desc matches, then case-insensitive contains.
func FindPasteMenu(xmlDoc string) (*menuTarget, error) {
	var h uiHierarchy
	if err := xml.Unmarshal([]byte(xmlDoc), &h); err != nil {
		return nil, fmt.Errorf("parse ui xml: %w", err)
	}
	var nodes []uiNode
	var walk func(n uiNode)
	walk = func(n uiNode) {
		nodes = append(nodes, n)
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, n := range h.Nodes {
		walk(n)
	}
	var exact, fuzzy *menuTarget
	for _, n := range nodes {
		label := strings.TrimSpace(n.Text)
		source := "text"
		if label == "" {
			label = strings.TrimSpace(n.Desc)
			source = "content-desc"
		}
		if label == "" {
			continue
		}
		cx, cy, ok := boundsCenter(n.Bounds)
		if !ok {
			continue
		}
		t := &menuTarget{X: cx, Y: cy, Label: label, Source: source}
		for _, want := range pasteLabels {
			if label == want {
				exact = t
				break
			}
			if strings.EqualFold(label, want) {
				if exact == nil {
					exact = t
				}
			}
		}
		if exact != nil {
			continue
		}
		low := strings.ToLower(label)
		if strings.Contains(low, "paste") || strings.Contains(label, "粘贴") || strings.Contains(label, "貼上") {
			if fuzzy == nil {
				fuzzy = t
			}
		}
	}
	if exact != nil {
		return exact, nil
	}
	if fuzzy != nil {
		return fuzzy, nil
	}
	return nil, ErrPasteMenuNotFound
}

// ErrPasteMenuNotFound means the dump did not contain a Paste entry.
var ErrPasteMenuNotFound = &menuError{msg: "paste menu not found in UI tree"}

type menuError struct{ msg string }

func (e *menuError) Error() string { return e.msg }

// boundsCenter parses "[x1,y1][x2,y2]" into its center.
func boundsCenter(b string) (int, int, bool) {
	b = strings.TrimSpace(b)
	// Expect two bracket pairs.
	if !strings.HasPrefix(b, "[") {
		return 0, 0, false
	}
	parts := strings.Split(b, "][")
	if len(parts) != 2 {
		return 0, 0, false
	}
	first := strings.TrimPrefix(parts[0], "[")
	second := strings.TrimSuffix(parts[1], "]")
	a := strings.Split(first, ",")
	c := strings.Split(second, ",")
	if len(a) != 2 || len(c) != 2 {
		return 0, 0, false
	}
	x1, err1 := strconv.Atoi(strings.TrimSpace(a[0]))
	y1, err2 := strconv.Atoi(strings.TrimSpace(a[1]))
	x2, err3 := strconv.Atoi(strings.TrimSpace(c[0]))
	y2, err4 := strconv.Atoi(strings.TrimSpace(c[1]))
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || x2 <= x1 || y2 <= y1 {
		return 0, 0, false
	}
	return (x1 + x2) / 2, (y1 + y2) / 2, true
}
