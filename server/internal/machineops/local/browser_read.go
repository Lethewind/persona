package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/filemime"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
)

// Roots returns quick root shortcuts: $HOME, drive roots, workspaces and common
// config directories.
func (e *BrowserEngine) Roots(ctx context.Context) proto.MachineFileRootsResponse {
	home := e.host.Home()
	resp := proto.MachineFileRootsResponse{
		Home:  home,
		OS:    runtime.GOOS,
		Roots: []proto.MachineFileRoot{},
	}
	seen := map[string]bool{}
	add := func(id proto.MachineFileRootID, label, path string, kind proto.MachineFileRootKind) {
		if strings.TrimSpace(path) == "" {
			return
		}
		res, err := e.resolvePath(path, "", browserPathOptions{})
		if err != nil {
			return
		}
		st, err := os.Stat(res.CanonicalPath)
		if err != nil || !st.IsDir() {
			return
		}
		key := machinefile.Fold(res.CanonicalPath)
		if seen[key] {
			return
		}
		seen[key] = true
		resp.Roots = append(resp.Roots, proto.MachineFileRoot{
			ID:     id,
			Label:  label,
			Path:   res.DisplayPath,
			Kind:   kind,
			Exists: true,
		})
	}

	if home != "" {
		add(proto.MachineFileRootID("home"), "$HOME", home, proto.MachineFileRootKindHome)
	}
	for _, drive := range e.host.LogicalDriveRoots() {
		label := strings.TrimSuffix(drive, `\`)
		add(proto.MachineFileRootID("drive:"+strings.ToLower(label)), label, drive, proto.MachineFileRootKindDrive)
	}

	if ws, err := e.host.ListWorkspaces(ctx); err == nil {
		wsCount := 0
		for _, w := range ws.Workspaces {
			if w.Cwd == "" {
				continue
			}
			label := strings.TrimSpace(w.Title)
			if label == "" {
				label = filepath.Base(w.Cwd)
			}
			add(proto.MachineFileRootID("ws:"+w.ID), label, w.Cwd, proto.MachineFileRootKindWorkspace)
			wsCount++
			if wsCount >= 8 {
				break
			}
		}
	}

	for i, d := range e.host.RecentDirs() {
		if i >= 6 {
			break
		}
		add(proto.MachineFileRootID(fmt.Sprintf("recent:%d", i)), d.Name, d.Path, proto.MachineFileRootKindWorkspace)
	}

	if home != "" {
		dataDir := identity.DataDir(home)
		if dataDir != "" {
			add(proto.MachineFileRootID("cfg:persona"), filepath.Base(dataDir), dataDir, proto.MachineFileRootKindConfig)
		}
		add(proto.MachineFileRootID("cfg:config"), ".config", filepath.Join(home, ".config"), proto.MachineFileRootKindConfig)
		add(proto.MachineFileRootID("cfg:claude"), ".claude", filepath.Join(home, ".claude"), proto.MachineFileRootKindConfig)
		add(proto.MachineFileRootID("cfg:codex"), ".codex", filepath.Join(home, ".codex"), proto.MachineFileRootKindConfig)
	}
	if runtime.GOOS != "windows" {
		add(proto.MachineFileRootID("cfg:etc"), "/etc", "/etc", proto.MachineFileRootKindConfig)
	}

	return resp
}

// List performs a strictly single-level os.ReadDir listing (never recursive).
func (e *BrowserEngine) List(req proto.MachineFileListRequest) (*proto.MachineFileListResponse, error) {
	path := req.Path
	if path == "" {
		if strings.TrimSpace(req.Root) != "" {
			path = req.Root
		} else {
			path = "~"
		}
	}
	res, err := e.resolvePath(path, req.Root, browserPathOptions{})
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(res.CanonicalPath)
	if err != nil {
		return nil, e.host.ExplainDenied(res.DisplayPath, err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("path is not a directory")
	}
	ents, err := os.ReadDir(res.CanonicalPath)
	if err != nil {
		return nil, e.host.ExplainDenied(res.DisplayPath, err)
	}

	limit := req.Limit
	if limit <= 0 || limit > proto.MachineFileListMaxLimit {
		limit = proto.MachineFileListDefaultLimit
	}

	type sortable struct {
		entry proto.MachineFileEntry
		key   string
		dir   bool
	}
	all := make([]sortable, 0, len(ents))
	for _, ent := range ents {
		name := ent.Name()
		entryDisplay := filepath.Join(res.DisplayPath, name)
		entryReal := filepath.Join(res.CanonicalPath, name)
		isSymlink := ent.Type()&fs.ModeSymlink != 0

		item := proto.MachineFileEntry{
			Name:    name,
			Path:    entryDisplay,
			Symlink: isSymlink,
		}
		if info, ierr := ent.Info(); ierr == nil {
			item.Size = info.Size()
			item.Mode = info.Mode().String()
			item.Perm = uint32(info.Mode().Perm())
			item.ModTime = info.ModTime().UTC()
		}

		isDir := ent.IsDir()
		switch {
		case isSymlink:
			item.Kind = proto.MachineFileEntryKindSymlink
			if target, rerr := os.Readlink(entryReal); rerr == nil {
				item.LinkTarget = target
			}
			resolvedTarget, tst, serr := e.host.StatSafe(entryReal)
			switch {
			case serr == nil:
				if res.RootPath != "" && !machinefile.WithinCanonicalRoot(resolvedTarget, res.RootPath) {
					item.TargetKind = proto.MachineFileTargetKindOther
				} else if tst.IsDir() {
					item.TargetKind = proto.MachineFileTargetKindDir
					isDir = true
				} else if tst.Mode().IsRegular() {
					item.TargetKind = proto.MachineFileTargetKindFile
					item.Size = tst.Size()
				} else {
					item.TargetKind = proto.MachineFileTargetKindOther
				}
			case errors.Is(serr, fs.ErrNotExist), e.host.IsLinkLoopError(serr):
				item.LinkBroken = true
			}
		case isDir:
			item.Kind = proto.MachineFileEntryKindDir
		case ent.Type().IsRegular():
			item.Kind = proto.MachineFileEntryKindFile
		default:
			item.Kind = proto.MachineFileEntryKindOther
		}

		sensitive, reason := machinefile.ClassifySensitivePath(entryDisplay, entryReal)
		if !sensitive && e.host.OffLimitsResolved(entryReal) != nil {
			sensitive = true
			reason = "protected"
		}
		item.Sensitive = sensitive
		item.SensitiveReason = reason
		if item.Kind == proto.MachineFileEntryKindFile || (item.Symlink && item.TargetKind == proto.MachineFileTargetKindFile) {
			item.Binary = machinefile.IsBinaryExtension(name)
		}

		all = append(all, sortable{entry: item, key: strings.ToLower(name), dir: isDir})
	}

	slices.SortFunc(all, func(a, b sortable) int {
		if a.dir != b.dir {
			if a.dir {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a.key, b.key); c != 0 {
			return c
		}
		return strings.Compare(a.entry.Name, b.entry.Name)
	})

	total := len(all)
	truncated := total > limit
	kept := min(total, limit)
	out := make([]proto.MachineFileEntry, kept)
	for i := 0; i < kept; i++ {
		out[i] = all[i].entry
	}

	parent := filepath.Dir(res.DisplayPath)
	if parent == res.DisplayPath {
		parent = ""
	}
	if res.RootPath != "" && parent != "" {
		if pres, perr := e.resolvePath(parent, req.Root, browserPathOptions{}); perr != nil || !machinefile.WithinCanonicalRoot(pres.CanonicalPath, res.RootPath) {
			parent = ""
		}
	}

	return &proto.MachineFileListResponse{
		Path:          res.DisplayPath,
		CanonicalPath: res.CanonicalPath,
		Parent:        parent,
		Entries:       out,
		Total:         total,
		Truncated:     truncated,
	}, nil
}

// Preview returns a bounded UTF-8 text preview (hard cap 2 MiB) or refuses raw
// text for binaries.
func (e *BrowserEngine) Preview(req proto.MachineFilePreviewRequest) (*proto.MachineFilePreviewResponse, error) {
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = proto.MachineFilePreviewDefaultBytes
	}
	if maxBytes > proto.MachineFilePreviewMaxBytes {
		maxBytes = proto.MachineFilePreviewMaxBytes
	}

	const maxPreviewAttempts = 2
	for attempt := 0; attempt < maxPreviewAttempts; attempt++ {
		res, err := e.resolvePath(req.Path, req.Root, browserPathOptions{})
		if err != nil {
			return nil, err
		}
		f, st, err := e.openSafeRegularFile(res)
		if err != nil {
			return nil, err
		}

		size := st.Size()
		want := min(size, int64(maxBytes))
		buf := make([]byte, want)
		var nr int
		var readErr error
		if want > 0 {
			nr, readErr = f.ReadAt(buf, 0)
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				_ = f.Close()
				return nil, readErr
			}
			buf = buf[:nr]
		}

		more := size > int64(len(buf))
		virtualZero := false
		// Handle virtual zero-size regular files (e.g. /proc/cpuinfo) safely.
		if size == 0 {
			vbuf, verr := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
			if verr == nil && len(vbuf) > 0 {
				virtualZero = true
				if len(vbuf) > maxBytes {
					more = true
					vbuf = vbuf[:maxBytes]
				}
				buf = vbuf
				size = int64(len(buf))
			}
		}

		if hook := e.host.PreviewAfterRead(); hook != nil {
			hook()
		}

		// Verify the file was not modified or replaced while being read so
		// CAS mtime/revision/sha256 match buf.
		if !virtualZero {
			after, serr := f.Stat()
			_ = f.Close()
			if serr != nil {
				return nil, serr
			}
			pathNow, perr := os.Stat(res.CanonicalPath)
			if perr != nil {
				return nil, e.host.ExplainDenied(res.DisplayPath, perr)
			}
			if int64(len(buf)) != want || !sameFileRead(st, after) || !sameFileRead(st, pathNow) {
				if attempt+1 < maxPreviewAttempts {
					continue
				}
				return nil, browserChangedError(pathNow, "")
			}
		} else {
			_ = f.Close()
		}

		binary, mime := machinefile.IsBinaryPreviewContent(res.DisplayPath, buf, false, more)
		resp := &proto.MachineFilePreviewResponse{
			Path:            res.DisplayPath,
			CanonicalPath:   res.CanonicalPath,
			Name:            filepath.Base(res.DisplayPath),
			Size:            size,
			Mode:            st.Mode().String(),
			Perm:            uint32(st.Mode().Perm()),
			ModTime:         st.ModTime().UTC(),
			Mime:            mime,
			Revision:        fileRevision(st),
			EditMaxBytes:    proto.MachineFileEditMaxBytes,
			Symlink:         res.Symlink,
			LinkTarget:      res.LinkTarget,
			Sensitive:       res.Sensitive,
			SensitiveReason: res.SensitiveReason,
			Binary:          binary,
			BytesRead:       int64(len(buf)),
			Truncated:       more,
			MaxBytes:        maxBytes,
		}
		if binary {
			return resp, nil
		}

		if !more && !virtualZero && size <= proto.MachineFileEditMaxBytes {
			sum := sha256.Sum256(buf)
			resp.SHA256 = hex.EncodeToString(sum[:])
			resp.Editable = true
		}

		text := buf
		if more {
			text = machinefile.TrimTrailingPartialRune(text)
			if idx := bytes.LastIndexByte(text, '\n'); idx >= 0 {
				text = text[:idx+1]
			}
		}
		resp.Text = string(text)
		resp.BytesRead = int64(len(text))
		if !strings.HasPrefix(resp.Mime, "text/") && !strings.Contains(resp.Mime, "json") && !strings.Contains(resp.Mime, "xml") {
			resp.Mime = "text/plain; charset=utf-8"
		}
		return resp, nil
	}
	return nil, browserPreviewChangedError
}

// Tail reads the last N lines (bounded by MaxBytes) from the end of a file
// without reading the whole file.
func (e *BrowserEngine) Tail(req proto.MachineFileTailRequest) (*proto.MachineFileTailResponse, error) {
	res, err := e.resolvePath(req.Path, req.Root, browserPathOptions{})
	if err != nil {
		return nil, err
	}
	f, st, err := e.openSafeRegularFile(res)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	lines := req.Lines
	if lines <= 0 {
		lines = proto.MachineFileTailDefaultLines
	}
	if lines > proto.MachineFileTailMaxLines {
		lines = proto.MachineFileTailMaxLines
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = proto.MachineFileTailDefaultBytes
	}
	if maxBytes > proto.MachineFileTailMaxBytes {
		maxBytes = proto.MachineFileTailMaxBytes
	}

	size := st.Size()
	resp := &proto.MachineFileTailResponse{
		Path:            res.DisplayPath,
		CanonicalPath:   res.CanonicalPath,
		Name:            filepath.Base(res.DisplayPath),
		Size:            size,
		ModTime:         st.ModTime().UTC(),
		Revision:        fileRevision(st),
		Sensitive:       res.Sensitive,
		SensitiveReason: res.SensitiveReason,
		RequestedLines:  lines,
	}

	if size == 0 {
		resp.Mime = browserFileMime(res.DisplayPath, nil)
		return resp, nil
	}

	headLen := min(size, int64(filemime.SniffBytes))
	head := make([]byte, headLen)
	if hn, herr := f.ReadAt(head, 0); herr == nil || errors.Is(herr, io.EOF) {
		head = head[:hn]
		if bin, mime := machinefile.IsBinaryPreviewContent(res.DisplayPath, head, false, size > int64(len(head))); bin {
			resp.Binary = true
			resp.Mime = mime
			return resp, nil
		}
	}

	buf, offset, _, terr := machinefile.TailWindow(f, size, lines, maxBytes)
	if terr != nil {
		return nil, terr
	}

	binary, mime := machinefile.IsBinaryPreviewContent(res.DisplayPath, buf, offset > 0, false)
	resp.Mime = mime
	if binary {
		resp.Binary = true
		return resp, nil
	}

	text := string(buf)
	lineCount := strings.Count(text, "\n")
	if len(text) > 0 && !strings.HasSuffix(text, "\n") {
		lineCount++
	}
	resp.Text = text
	resp.Lines = lineCount
	resp.BytesRead = int64(len(buf))
	resp.Offset = offset
	resp.Truncated = offset > 0
	if !strings.HasPrefix(resp.Mime, "text/") && !strings.Contains(resp.Mime, "json") && !strings.Contains(resp.Mime, "xml") {
		resp.Mime = "text/plain; charset=utf-8"
	}
	return resp, nil
}

// Chunk serves one bounded streaming-download chunk without buffering a file.
func (e *BrowserEngine) Chunk(req proto.MachineFileChunkRequest) (*proto.MachineFileChunkResponse, error) {
	if req.Offset < 0 || req.Length < 0 || req.Length > proto.MachineFileDownloadChunkBytes {
		return nil, fmt.Errorf("invalid file chunk range")
	}
	res, err := e.resolvePath(req.Path, req.Root, browserPathOptions{})
	if err != nil {
		return nil, err
	}
	f, st, err := e.openSafeRegularFile(res)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	revision := fileRevision(st)
	if req.Revision != "" && req.Revision != revision {
		return nil, browserFileChangedMarker
	}
	if req.Offset > st.Size() {
		return nil, fmt.Errorf("offset is outside the file")
	}

	out := &proto.MachineFileChunkResponse{
		Path:          res.DisplayPath,
		CanonicalPath: res.CanonicalPath,
		Name:          filepath.Base(res.DisplayPath),
		Size:          st.Size(),
		ModTime:       st.ModTime().UTC(),
		Revision:      revision,
		Offset:        req.Offset,
	}
	if req.Length == 0 {
		out.Mime = browserFileMime(res.DisplayPath, browserReadHead(f))
		return out, nil
	}
	out.Data = make([]byte, min(int64(req.Length), st.Size()-req.Offset))
	nr, err := f.ReadAt(out.Data, req.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if nr != len(out.Data) {
		return nil, io.ErrUnexpectedEOF
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) {
		return nil, browserFileChangedMarker
	}
	return out, nil
}

// browserFileMime/ReadHead keep the read engine on the shared filemime core
// without importing node/workspace.
func browserFileMime(name string, head []byte) string { return filemime.Mime(name, head) }

func browserReadHead(f *os.File) []byte {
	buf := make([]byte, filemime.SniffBytes)
	n, err := f.ReadAt(buf, 0)
	if err != nil && err != io.EOF {
		return nil
	}
	return buf[:n]
}
