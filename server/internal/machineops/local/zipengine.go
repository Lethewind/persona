package local

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ZipTempMaxAge is how long a download zip in the temp dir is retained.
const ZipTempMaxAge = time.Hour

// zipPaths zips paths (files and folders, each under its own name) into dir as name (a taken name gets " 2"…, as
// Finder names a copy), or with no dir into a temporary file for a download (removed after an hour). Links are stored
// as links, never followed; what the read guard refuses (keys, credentials) is left out.
func (e *ZipEngine) ZipPaths(ctx context.Context, paths []string, cwd, dir, name string, report Progress) (*ZipResult, error) {
	if len(paths) == 0 {
		return nil, errors.New("paths is required")
	}
	if name == "" {
		name = "Archive.zip"
	}
	if !strings.HasSuffix(strings.ToLower(name), ".zip") {
		name += ".zip"
	}
	if err := machinefile.CheckEntryName(name); err != nil {
		return nil, err
	}
	type item struct {
		real string
		name string
	}
	items := make([]item, 0, len(paths))
	for _, p := range paths {
		e, err := e.host.ReadEntry(p, cwd)
		if err != nil {
			return nil, err
		}
		items = append(items, item{real: e, name: filepath.Base(e)})
	}

	// Count source metadata before writing so progress has a real total and cancellation checks the scan too.
	scanFiles, scanBytes := 0, int64(0)
	scan := func(real string, d fs.DirEntry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.host.OffLimitsResolved(real) != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(real)
		if err != nil {
			return nil // gone meanwhile
		}
		if !info.IsDir() && info.Mode()&fs.ModeSymlink == 0 && !info.Mode().IsRegular() {
			return nil // sockets, devices, pipes are skipped by add
		}
		if scanFiles++; scanFiles > CopyMaxFiles {
			return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d files to zip", CopyMaxFiles)}
		}
		if info.Mode().IsRegular() {
			if info.Size() > CopyMaxBytes-scanBytes {
				return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d GB to zip", CopyMaxBytes>>30)}
			}
			scanBytes += info.Size()
		}
		return nil
	}
	for _, it := range items {
		info, err := os.Lstat(it.real)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			if err := scan(it.real, nil); err != nil {
				return nil, err
			}
			continue
		}
		err = filepath.WalkDir(it.real, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if d != nil && d.IsDir() && path != it.real {
					return filepath.SkipDir
				}
				return err
			}
			return scan(path, d)
		})
		if err != nil {
			return nil, err
		}
	}
	report.Totals(scanFiles, scanBytes)

	var outDir, shown string
	tempOutDir := false
	if dir == "" {
		base := e.host.ZipTempBase()
		CleanOldZips(base)
		var err error
		if err = os.MkdirAll(base, 0o700); err != nil {
			return nil, err
		}
		if outDir, err = os.MkdirTemp(base, "z-"); err != nil {
			return nil, err
		}
		tempOutDir = true
		shown = outDir
	} else {
		var err error
		if shown, outDir, err = e.host.WritableDir(dir, cwd); err != nil {
			return nil, err
		}
	}
	ok := false
	var target, tmpPath string
	var tmp *os.File
	defer func() {
		// Close tmp before removing files/dirs so Windows does not fail removal with sharing violations.
		if tmp != nil {
			_ = tmp.Close()
		}
		if !ok {
			if tmpPath != "" {
				_ = os.Remove(tmpPath)
			}
			if target != "" {
				_ = os.Remove(target)
			}
			if tempOutDir && outDir != "" {
				_ = os.RemoveAll(outDir)
			}
		}
	}()
	var err error
	target, err = reserveNumberedZip(outDir, name, true)
	if err != nil {
		return nil, err
	}
	tmp, err = os.CreateTemp(outDir, ".persona-zip-*")
	if err != nil {
		return nil, err
	}
	tmpPath = tmp.Name()
	targetInfo, err := os.Lstat(target)
	if err != nil {
		return nil, err
	}
	tmpInfo, err := tmp.Stat()
	if err != nil {
		return nil, err
	}
	var outDirInfo os.FileInfo
	if tempOutDir {
		outDirInfo, _ = os.Lstat(outDir)
	}
	normSelfPath := func(p string) string {
		if runtime.GOOS == "windows" {
			return filepath.Clean(localLongPath(p))
		}
		return filepath.Clean(p)
	}
	sameSelfPath := func(a, b string) bool {
		if runtime.GOOS == "windows" {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	targetClean := normSelfPath(target)
	tmpClean := normSelfPath(tmpPath)
	outDirClean := ""
	if tempOutDir {
		outDirClean = normSelfPath(outDir)
	}
	isSelfDir := func(real string, info os.FileInfo) bool {
		if !tempOutDir {
			return false
		}
		if sameSelfPath(normSelfPath(real), outDirClean) {
			return true
		}
		return info != nil && outDirInfo != nil && os.SameFile(info, outDirInfo)
	}
	isSelf := func(real string, info os.FileInfo) bool {
		clean := normSelfPath(real)
		if sameSelfPath(clean, targetClean) || sameSelfPath(clean, tmpClean) {
			return true
		}
		if info != nil {
			if os.SameFile(info, targetInfo) || os.SameFile(info, tmpInfo) {
				return true
			}
		}
		return false
	}
	zw := zip.NewWriter(tmp)
	files, total := 0, int64(0)
	add := func(real, inZip string, d fs.DirEntry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.host.OffLimitsResolved(real) != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(real)
		if err != nil {
			return nil // gone meanwhile
		}
		if isSelfDir(real, info) {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if isSelf(real, info) {
			return nil
		}
		switch {
		case info.IsDir():
			if files++; files > CopyMaxFiles {
				return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d files to zip", CopyMaxFiles)}
			}
			h, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			h.Name = filepath.ToSlash(inZip) + "/"
			if _, err = zw.CreateHeader(h); err != nil {
				return err
			}
			report.FileDone()
			return nil
		case info.Mode()&fs.ModeSymlink != 0:
			linkTarget, err := os.Readlink(real)
			if err != nil {
				return nil
			}
			if files++; files > CopyMaxFiles {
				return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d files to zip", CopyMaxFiles)}
			}
			h, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			h.Name = filepath.ToSlash(inZip)
			w, err := zw.CreateHeader(h)
			if err != nil {
				return err
			}
			if _, err = io.WriteString(w, linkTarget); err != nil {
				return err
			}
			report.FileDone()
			return nil
		case !info.Mode().IsRegular():
			return nil // sockets, devices, pipes
		}
		// Open without blocking or following symlinks before emitting a zip header so unreadable,
		// FIFO-swapped, or symlink-swapped entries neither hang nor leave bogus empty entries,
		// and stream through a strict LimitReader for CopyMaxBytes.
		f, err := openNoBlockFile(real)
		if err != nil {
			return nil // unreadable or swapped to symlink: left out
		}
		defer f.Close()
		fst, err := f.Stat()
		if err != nil || !fst.Mode().IsRegular() || !os.SameFile(info, fst) || isSelf(real, fst) {
			return nil
		}
		remaining := CopyMaxBytes - total
		if remaining < 0 || fst.Size() > remaining {
			return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d GB to zip", CopyMaxBytes>>30)}
		}
		if files++; files > CopyMaxFiles {
			return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d files to zip", CopyMaxFiles)}
		}
		h, err := zip.FileInfoHeader(fst)
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(inZip)
		h.Method = zip.Deflate
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		written, err := copyProgressContents(ctx, w, io.LimitReader(f, remaining+1), report)
		if err != nil {
			return err
		}
		if written > remaining {
			return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d GB to zip", CopyMaxBytes>>30)}
		}
		total += written
		report.FileDone()
		return nil
	}
	for _, it := range items {
		info, err := os.Lstat(it.real)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			if err := add(it.real, it.name, nil); err != nil {
				return nil, err
			}
			continue
		}
		err = filepath.WalkDir(it.real, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if d != nil && d.IsDir() && path != it.real {
					return filepath.SkipDir
				}
				return err
			}
			rel, _ := filepath.Rel(it.real, path)
			return add(path, filepath.Join(it.name, rel), d)
		})
		if err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if err := tmp.Chmod(0o644); err != nil {
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		tmp = nil
		return nil, err
	}
	tmp = nil
	if err := os.Rename(tmpPath, target); err != nil {
		return nil, err
	}
	ok = true
	report.Totals(files, total)
	st, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	return &zipResult{Path: filepath.Join(shown, filepath.Base(target)), Name: filepath.Base(target), Size: st.Size(), Files: files}, nil
}

// ZipResult is the typed zip outcome.
type zipResult struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Files int    `json:"files"`
}

// ZipResult is the construction alias for zipResult.
type ZipResult = zipResult

// ZipEngine builds archives under the same guard/limit rules as the node zip RPC.
type ZipEngine struct{ host CopyHost }

// NewZipEngine builds the zip engine for a host.
func NewZipEngine(host CopyHost) *ZipEngine { return &ZipEngine{host: host} }

func localLongPath(p string) string { return p }

// CleanOldZips removes download zips older than ZipTempMaxAge.
func CleanOldZips(base string) {
	ents, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, ent := range ents {
		if info, err := ent.Info(); err == nil && time.Since(info.ModTime()) > ZipTempMaxAge {
			_ = os.RemoveAll(filepath.Join(base, ent.Name()))
		}
	}
}

// reserveNumberedZip creates a new exclusive file numbered "name 2".. like Finder.
func reserveNumberedZip(dir, name string, keep bool) (string, error) {
	stem, ext := copySplitName(name)
	for i := 1; i < 1000; i++ {
		n := name
		if i > 1 {
			n = fmt.Sprintf("%s %d%s", stem, i, ext)
		}
		p := filepath.Join(dir, n)
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_ = f.Close()
			return p, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		if !keep {
			return "", copyExistsError(name)
		}
	}
	return "", copyExistsError(name)
}
