package export

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// ErrPreviewPending is returned by Preview while the first-run replay is not
// done: a compile then writes no exit file either.
var ErrPreviewPending = errors.New("the first-run replay is not done: no exit file is written yet")

// PreviewFile is one exit file as a compile would write it.
type PreviewFile struct {
	Path    string
	Exit    string
	Content string
	// Lines are the lines the file carries, in file order, as rendered: each
	// list item (or, in the never-quote file, each line) with the id of the
	// entry it was made for, or no id for a line made from no one entry
	// (fixed hints, indexes, a project's skeleton, the contacts line).
	Lines []PreviewLine
}

// PreviewLine is one line of an exit file.
type PreviewLine struct {
	ID   string
	Text string
}

// Preview returns the exit files a compile would write, without writing
// anything, calling a model or the hub, or changing the state: the same
// selection, lines and rendering as Compile, with o.Model, o.Hub, o.Event and
// o.MutateEntry ignored (an entry the compile would update is updated on a
// copy). Lines already rewritten are reused; an entry without one carries
// its own text when it passes the check.
func Preview(ctx context.Context, st *store.State, o Options) ([]PreviewFile, error) {
	if st.Backfill != nil && st.Backfill.Finished == "" {
		return nil, ErrPreviewPending
	}
	copies := map[string]*entry.Entry{}
	o.Model, o.Hub, o.Event = nil, nil, nil
	o.Workers = 1 // preview has no model calls and must apply batches on the caller's goroutine
	o.MutateEntry = func(id string) *entry.Entry {
		if e := copies[id]; e != nil {
			return e
		}
		cp := st.Entries[id].Clone()
		if cp == nil {
			cp = &entry.Entry{}
		}
		copies[id] = cp
		return cp
	}
	c := &compiler{o: o, st: st, fw: fixed(o.Lang), madeTexts: map[string][]string{},
		rep: &Report{Files: map[string]FileReport{}, Sections: map[string]int{}, SecLines: map[string]int{}}}
	defer c.closeClaimsCaches()
	c.indexProjects()
	c.never = c.neverLines()
	p := c.plan()
	texts := c.texts(ctx, p.wants)
	if c.held != nil {
		return nil, c.held
	}
	files := c.render(p, texts)
	out := make([]PreviewFile, 0, len(files))
	for _, f := range files {
		ls, err := c.previewLines(f)
		if err != nil {
			return nil, err
		}
		out = append(out, PreviewFile{Path: f.path, Exit: f.exit, Content: f.content, Lines: ls})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// previewLines reads a rendered file back into its lines and gives each the
// id of the entry it was made for. The ids follow the file's lines in order,
// so each id is matched to the next line carrying one of the texts made for
// it; an id left over means the file could not be read back.
func (c *compiler) previewLines(f file) ([]PreviewLine, error) {
	var out []PreviewLine
	k := 0
	for _, raw := range strings.Split(f.content, "\n") {
		var t string
		switch {
		case f.path == NeverQuotePath:
			if t = strings.TrimSpace(raw); t == "" {
				continue
			}
		case strings.HasPrefix(raw, "- "):
			t = strings.TrimPrefix(raw, "- ")
		default:
			continue
		}
		l := PreviewLine{Text: t}
		if k < len(f.ids) && madeAs(c.madeTexts[f.ids[k]], t) {
			l.ID = f.ids[k]
			k++
		}
		out = append(out, l)
	}
	if k != len(f.ids) {
		return nil, fmt.Errorf("preview %s: %d of %d entry lines found in the file", f.path, k, len(f.ids))
	}
	return out, nil
}

func madeAs(texts []string, t string) bool {
	for _, x := range texts {
		if x == t {
			return true
		}
	}
	return false
}
