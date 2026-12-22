package store

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const cdRecord = 46

// endRecord locates the end-of-central-directory record exactly as zipfile
// will read it (ZIP64 aware). Returns (declared entries, cd size, cd offset,
// record absolute offset).
func endRecord(data []byte) (declared uint64, cdSize uint64, cdOffset uint64, location int64, ok bool) {
	size := len(data)
	tailLen := size
	if tailLen > 22+65535 {
		tailLen = 22 + 65535
	}
	tailStart := size - tailLen
	tail := data[tailStart:]
	pos := bytes.LastIndex(tail, []byte("PK\x05\x06"))
	if pos < 0 || pos+22 > len(tail) {
		return 0, 0, 0, 0, false
	}
	rec := tail[pos : pos+22]
	declared = uint64(binary.LittleEndian.Uint16(rec[10:12]))
	cdSize = uint64(binary.LittleEndian.Uint32(rec[12:16]))
	cdOffset = uint64(binary.LittleEndian.Uint32(rec[16:20]))
	location = int64(tailStart + pos)

	// ZIP64 end-of-central-directory locator immediately before the EOCD.
	if pos >= 20 && bytes.Equal(tail[pos-20:pos-16], []byte("PK\x06\x07")) {
		z64 := int64(binary.LittleEndian.Uint64(tail[pos-12 : pos-4]))
		if z64 >= 0 && z64+56 <= int64(size) {
			r64 := data[z64 : z64+56]
			if bytes.Equal(r64[:4], []byte("PK\x06\x06")) {
				declared = binary.LittleEndian.Uint64(r64[32:40])
				cdSize = binary.LittleEndian.Uint64(r64[40:48])
				cdOffset = binary.LittleEndian.Uint64(r64[48:56])
				return declared, cdSize, cdOffset, location, true
			}
		}
		// Data prepended to the zip: the record sits right before its locator.
		z64 = location - 20 - 56
		if z64 >= 0 && z64+56 <= int64(size) {
			r64 := data[z64 : z64+56]
			if bytes.Equal(r64[:4], []byte("PK\x06\x06")) {
				declared = binary.LittleEndian.Uint64(r64[32:40])
				cdSize = binary.LittleEndian.Uint64(r64[40:48])
				cdOffset = binary.LittleEndian.Uint64(r64[48:56])
			}
		}
	}
	return declared, cdSize, cdOffset, location, true
}

// zipIndex bounds the central directory before archive/zip parses it and
// counts its records.
func (s *Store) zipIndex(data []byte) (int, error) {
	declared, sizeCD, _, location, ok := endRecord(data)
	if !ok {
		return 0, refuse(problem("not_zip", nil, nil))
	}
	if declared > uint64(s.limits.Entries) {
		return 0, refuse(problem("too_many_files", nil, map[string]any{
			"got": declared, "limit": s.limits.Files,
		}))
	}
	start := location - int64(sizeCD)
	if start < 0 || sizeCD < 0 || start+int64(sizeCD) > int64(len(data)) {
		return 0, refuse(problem("not_zip", nil, nil))
	}
	if sizeCD > uint64(s.limits.ZipIndex) {
		return 0, refuse(problem("zip_index_too_big", nil, map[string]any{
			"got": sizeText(int64(sizeCD)), "limit": sizeText(s.limits.ZipIndex),
		}))
	}
	cd := data[start : start+int64(sizeCD)]
	pos := 0
	records := 0
	for pos < len(cd) {
		if pos+cdRecord > len(cd) || !bytes.Equal(cd[pos:pos+4], []byte("PK\x01\x02")) {
			return 0, refuse(problem("not_zip", nil, nil))
		}
		nLen := int(binary.LittleEndian.Uint16(cd[pos+28 : pos+30]))
		xLen := int(binary.LittleEndian.Uint16(cd[pos+30 : pos+32]))
		cLen := int(binary.LittleEndian.Uint16(cd[pos+32 : pos+34]))
		pos += cdRecord + nLen + xLen + cLen
		records++
		if records > s.limits.Entries {
			return 0, refuse(problem("too_many_entries", nil, map[string]any{
				"got": s.limits.Entries, "limit": s.limits.Files,
			}))
		}
	}
	return records, nil
}

// member validates one zip entry. Returns segments or a problem code.
func member(f *zip.File) ([]string, string) {
	name := f.Name
	if name == "" || len(name) > 1024 {
		return nil, "unsafe_path"
	}
	for _, r := range name {
		if r < 32 {
			return nil, "unsafe_path"
		}
	}
	if strings.Contains(name, "\\") {
		return nil, "unsafe_path"
	}
	if strings.HasPrefix(name, "/") || driveRe.MatchString(name) {
		return nil, "unsafe_path"
	}
	trimmed := strings.TrimSuffix(name, "/")
	segs := strings.Split(trimmed, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || len([]byte(seg)) > 255 {
			return nil, "unsafe_path"
		}
	}
	mode := f.Mode()
	if mode&os.ModeSymlink != 0 {
		return nil, "symlink"
	}
	if mode&os.ModeType != 0 && !mode.IsDir() {
		return nil, "special_file"
	}
	if f.Flags&0x1 != 0 {
		return nil, "encrypted"
	}
	return segs, ""
}

var driveRe = regexp.MustCompile(`^[A-Za-z]:`)

func isJunk(segs []string) bool {
	if len(segs) == 0 {
		return false
	}
	if segs[0] == "__MACOSX" {
		return true
	}
	last := segs[len(segs)-1]
	return skipNames[last] || strings.HasPrefix(last, "._")
}

type zipPlan struct {
	file *zip.File
	segs []string
	rel  string
}

// extract validates every entry and extracts the files into d/tree (via
// d/tree.tmp). Returns the sorted extracted relative paths.
func (s *Store) extract(data []byte, d string) ([]string, error) {
	if _, err := s.zipIndex(data); err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, refuse(problem("not_zip", nil, nil))
	}
	infos := zr.File
	if len(infos) > s.limits.Entries {
		return nil, refuse(problem("too_many_files", nil, map[string]any{
			"got": len(infos), "limit": s.limits.Files,
		}))
	}
	var refused []Problem
	var plan []zipPlan
	fileKeys := map[string]string{}
	dirKeys := map[string]bool{}
	var total int64
	for _, f := range infos {
		segs, code := member(f)
		if code != "" {
			refused = append(refused, problem(code, displayName(f.Name), nil))
			continue
		}
		if isJunk(segs) {
			continue
		}
		for i := 1; i < len(segs); i++ {
			dirKeys[nameKey(strings.Join(segs[:i], "/"))] = true
		}
		if f.FileInfo().IsDir() {
			dirKeys[nameKey(strings.Join(segs, "/"))] = true
			continue
		}
		key := nameKey(strings.Join(segs, "/"))
		if _, dup := fileKeys[key]; dup {
			refused = append(refused, problem("duplicate", displayName(f.Name), nil))
			continue
		}
		fileKeys[key] = f.Name
		total += int64(f.UncompressedSize64)
		plan = append(plan, zipPlan{file: f, segs: segs, rel: strings.Join(segs, "/")})
	}
	for key, name := range fileKeys {
		if dirKeys[key] {
			refused = append(refused, problem("duplicate", displayName(name), nil))
		}
	}
	if len(refused) > 0 {
		return nil, refuse(refused...)
	}
	if len(plan) == 0 {
		return nil, refuse(problem("not_a_pack", nil, nil))
	}
	if len(plan) > s.limits.Files {
		return nil, refuse(problem("too_many_files", nil, map[string]any{
			"got": len(plan), "limit": s.limits.Files,
		}))
	}
	if total > s.limits.Unpacked {
		return nil, refuse(problem("unpacked_too_big", nil, map[string]any{
			"got": sizeText(total), "limit": sizeText(s.limits.Unpacked),
		}))
	}
	free, err := diskFree(d)
	if err == nil && int64(free) < total+64*MiB {
		return nil, refuse(problem("disk_full", nil, map[string]any{
			"need": sizeText(total + 64*MiB), "free": sizeText(int64(free)),
		}))
	}

	tmp := filepath.Join(d, "tree.tmp")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return nil, err
	}
	written := int64(0)
	outFiles := []string{}
	for _, p := range plan {
		dest := filepath.Join(append([]string{tmp}, p.segs...)...)
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return nil, err
		}
		fd, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				return nil, refuse(problem("duplicate", displayName(p.file.Name), nil))
			}
			return nil, err
		}
		src, err := p.file.Open()
		if err != nil {
			_ = fd.Close()
			return nil, refuse(problem("zip_corrupt", displayName(p.file.Name), nil))
		}
		n, copyErr := copyBounded(fd, src, s.limits, &written, int64(p.file.UncompressedSize64), displayName(p.file.Name))
		closeErr := src.Close()
		_ = fd.Close()
		if copyErr != nil {
			return nil, copyErr
		}
		if closeErr != nil {
			return nil, refuse(problem("zip_corrupt", displayName(p.file.Name), nil))
		}
		if n != int64(p.file.UncompressedSize64) {
			return nil, refuse(problem("zip_corrupt", displayName(p.file.Name), nil))
		}
		outFiles = append(outFiles, p.rel)
	}
	if err := os.Rename(tmp, filepath.Join(d, "tree")); err != nil {
		return nil, err
	}
	sort.Strings(outFiles)
	return outFiles, nil
}

// copyBounded streams one entry, enforcing per-entry declared size and the
// aggregate unpacked cap.
func copyBounded(dst io.Writer, src io.Reader, lim Limits, written *int64, declared int64, display string) (int64, error) {
	buf := make([]byte, copyChunk)
	var n int64
	for {
		rn, err := src.Read(buf)
		if rn > 0 {
			n += int64(rn)
			*written += int64(rn)
			if n > declared {
				return n, refuse(problem("zip_corrupt", display, nil))
			}
			if *written > lim.Unpacked {
				return n, refuse(problem("unpacked_too_big", nil, map[string]any{
					"got": sizeText(*written), "limit": sizeText(lim.Unpacked),
				}))
			}
			if _, werr := dst.Write(buf[:rn]); werr != nil {
				return n, werr
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return n, refuse(problem("zip_corrupt", display, nil))
		}
	}
	return n, nil
}

// pngInfo returns width, height and bit depth from the IHDR of a file that
// starts with the PNG signature, without decoding it.
func pngInfo(path string) (w, h int, depth int, ok bool) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return 0, 0, 0, false
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, false
	}
	defer f.Close()
	head := make([]byte, 26)
	n, err := io.ReadFull(f, head)
	if err != nil || n < 25 {
		return 0, 0, 0, false
	}
	if !bytes.HasPrefix(head, []byte(pngSignature)) || string(head[12:16]) != "IHDR" {
		return 0, 0, 0, false
	}
	w = int(binary.BigEndian.Uint32(head[16:20]))
	h = int(binary.BigEndian.Uint32(head[20:24]))
	depth = int(head[24])
	return w, h, depth, true
}

type imgInfo struct {
	rel   string
	w     int
	h     int
	depth int
}

func (s *Store) pngTable(tree string, files []string) []imgInfo {
	var table []imgInfo
	for _, rel := range files {
		full := filepath.Join(tree, filepath.FromSlash(rel))
		if w, h, d, ok := pngInfo(full); ok {
			table = append(table, imgInfo{rel: rel, w: w, h: h, depth: d})
		}
	}
	return table
}

func (s *Store) checkSides(images []imgInfo) error {
	var refused []Problem
	for _, im := range images {
		if im.w > s.limits.Side || im.h > s.limits.Side {
			what := imageName(describeFile(im.rel))
			refused = append(refused, problem("image_too_big", im.rel, map[string]any{
				"what": what, "got": dims(im.w, im.h), "limit": s.limits.Side,
			}))
		}
	}
	if len(refused) > 0 {
		return refuse(refused...)
	}
	return nil
}

func (s *Store) checkImages(tree string, files []string) ([]imgInfo, error) {
	images := s.pngTable(tree, files)
	if err := s.checkSides(images); err != nil {
		return nil, err
	}
	return images, nil
}

func checkTextSizes(root, prefix string, names ...string) error {
	for _, name := range names {
		st, err := os.Stat(filepath.Join(root, name))
		if err != nil {
			continue
		}
		if st.Size() > maxTextBytes {
			return refuse(problem("text_too_big", prefix+name, map[string]any{
				"got": sizeText(st.Size()), "limit": sizeText(maxTextBytes),
			}))
		}
	}
	return nil
}
