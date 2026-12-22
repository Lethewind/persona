package importer

import (
	"image"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// impSources looks up sprites in SPRITE_DIR: relative paths in both the
// "<prefix>_<name>.png" and "<prefix>/<name>.png" forms.
type impSources struct {
	root  string
	cache map[string]*image.NRGBA
}

func newSources(root string) *impSources {
	return &impSources{root: root, cache: map[string]*image.NRGBA{}}
}

// full joins a slash-separated relative rel path onto the root.
func (s *impSources) full(rel string) string {
	parts := append([]string{s.root}, strings.Split(rel, "/")...)
	return filepath.Join(parts...)
}

func (s *impSources) exists(rel string) bool {
	_, err := os.Stat(s.full(rel))
	return err == nil
}

// load returns the RGBA uint8 image of a sprite file (relative to
// SPRITE_DIR, or absolute).
func (s *impSources) load(rel, field string) (*image.NRGBA, error) {
	path := rel
	if !filepath.IsAbs(rel) {
		path = s.full(rel)
	}
	if img, ok := s.cache[path]; ok {
		return img, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, impFail("%s (%s): cannot read (%s)", path, field, impOSErrText(err))
	}
	img, err := impDecodePNG(data, path+" ("+field+")")
	if err != nil {
		return nil, err
	}
	s.cache[path] = img
	return img, nil
}

// discover returns {name: relpath} of "<sub><prefix>_<name>.png" and
// "<sub><folder>/<name>.png" (folder defaults to prefix). Both forms for
// one name is an error.
func (s *impSources) discover(prefix, sub string, exclude *regexp.Regexp, folder string) (map[string]string, error) {
	if folder == "" {
		folder = prefix
	}
	type candidate struct {
		name string
		rel  string
	}
	candidates := []candidate{}
	flatDir := s.root
	if sub != "" {
		flatDir = s.full(sub)
	}
	if st, err := os.Stat(flatDir); err == nil && st.IsDir() {
		if entries, err := os.ReadDir(flatDir); err == nil {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			sort.Strings(names)
			for _, fn := range names {
				if strings.HasPrefix(fn, prefix+"_") && strings.HasSuffix(strings.ToLower(fn), ".png") {
					name := fn[len(prefix)+1 : len(fn)-4]
					candidates = append(candidates, candidate{name, sub + fn})
				}
			}
		} else {
			return nil, impFail("%s: cannot list the directory (%s)", flatDir, impOSErrText(err))
		}
	} else if err != nil && !os.IsNotExist(err) {
		return nil, impFail("%s: cannot list the directory (%s)", flatDir, impOSErrText(err))
	}
	folderDir := s.full(sub + folder)
	if st, err := os.Stat(folderDir); err == nil && st.IsDir() {
		if entries, err := os.ReadDir(folderDir); err == nil {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			sort.Strings(names)
			for _, fn := range names {
				if strings.HasSuffix(strings.ToLower(fn), ".png") {
					name := fn[:len(fn)-4]
					candidates = append(candidates, candidate{name, sub + folder + "/" + fn})
				}
			}
		} else {
			return nil, impFail("%s: cannot list the directory (%s)", folderDir, impOSErrText(err))
		}
	} else if err != nil && !os.IsNotExist(err) {
		return nil, impFail("%s: cannot list the directory (%s)", folderDir, impOSErrText(err))
	}
	found := map[string]string{}
	for _, c := range candidates {
		if !impNameRE.MatchString(c.name) || (exclude != nil && exclude.MatchString(c.name)) {
			continue
		}
		if prev, ok := found[c.name]; ok {
			return nil, impFail("%s: both %s and %s exist for %s %q; keep one",
				s.root, prev, c.rel, prefix, c.name)
		}
		found[c.name] = c.rel
	}
	return found, nil
}

// impOutImage is one registered canonical output file: either an RGBA
// image or a grayscale mask.
type impOutImage struct {
	rgba *image.NRGBA
	gray *image.Gray
}

// impBuilder collects canonical output files ({relpath: image}) and the
// pack.json document.
type impBuilder struct {
	src   *impSources
	w, h  int
	files map[string]impOutImage
}

func newBuilder(src *impSources, w, h int) *impBuilder {
	return &impBuilder{src: src, w: w, h: h, files: map[string]impOutImage{}}
}

// fit accepts a rect-sized sprite as is, cuts a canvas-sized layer to the
// rect, and rejects anything else.
func (b *impBuilder) fit(img *image.NRGBA, rect [4]int, field, rel string) (*image.NRGBA, error) {
	w, h := rect[2], rect[3]
	iw, ih := img.Bounds().Dx(), img.Bounds().Dy()
	if ih == h && iw == w {
		return img, nil
	}
	if iw == b.w && ih == b.h {
		return impCropNRGBA(img, rect), nil
	}
	return nil, impFail("%s (%s): image is %dx%d, expected %dx%d (the rect) or %dx%d (a full-canvas layer)",
		b.src.full(rel), field, iw, ih, w, h, b.w, b.h)
}

// add registers an output file. Every name segment comes from a validated
// name, and the regex plus segment check guarantee nothing is written
// outside the output directory.
func (b *impBuilder) add(rel string, img any) (string, error) {
	if !impSafeOutRE.MatchString(rel) {
		return "", impFail("refusing to write %q: not a plain relative file name", rel)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "." || seg == ".." {
			return "", impFail("refusing to write %q: not a plain relative file name", rel)
		}
	}
	out := impOutImage{}
	switch t := img.(type) {
	case *image.NRGBA:
		out.rgba = t
	case *image.Gray:
		out.gray = t
	default:
		return "", impFail("refusing to write %q: unsupported image type %T", rel, img)
	}
	b.files[rel] = out
	return rel, nil
}

// partRect returns the explicit rect, or the alpha bounding box of
// canvas-sized layers when none is given.
func (b *impBuilder) partRect(given any, field string, files map[string]string) ([4]int, error) {
	if given != nil {
		return impRect(given, field, b.w, b.h)
	}
	rels := make([]string, 0, len(files))
	for _, rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	imgs := make([]*image.NRGBA, 0, len(rels))
	for _, rel := range rels {
		img, err := b.src.load(rel, field)
		if err != nil {
			return [4]int{}, err
		}
		imgs = append(imgs, img)
	}
	if len(imgs) == 0 {
		return [4]int{}, impFail("RECTS.json: %s: missing (needed unless every sprite of the part is a full-canvas %dx%d layer)",
			field, b.w, b.h)
	}
	for _, im := range imgs {
		if im.Bounds().Dx() != b.w || im.Bounds().Dy() != b.h {
			return [4]int{}, impFail("RECTS.json: %s: missing (needed unless every sprite of the part is a full-canvas %dx%d layer)",
				field, b.w, b.h)
		}
	}
	box := impAlphaBBox(imgs)
	if box[2] < 1 || box[3] < 1 {
		return [4]int{}, impFail("%s: every sprite of the part is fully transparent", field)
	}
	return box, nil
}
