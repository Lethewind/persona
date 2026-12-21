//go:build unix

package orchestrator

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nwverse/persona/server/internal/proto"
)

func readLocalUsageFiles(ctx context.Context, stateDir string, now time.Time) map[string]proto.UsageNodeAccount {
	if ctx.Err() != nil {
		return nil
	}
	const dirFlags = unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_RDONLY
	usage, err := unix.Open(filepath.Join(stateDir, "usage"), dirFlags, 0)
	if err != nil {
		return nil
	}
	usageDir := os.NewFile(uintptr(usage), "usage")
	defer usageDir.Close()
	if _, ok := statLocalUsageFile(usageDir, os.ModeDir|0o700); !ok || ctx.Err() != nil {
		return nil
	}
	sources, err := unix.Openat(usage, "sources", dirFlags, 0)
	if err != nil {
		return nil
	}
	dir := os.NewFile(uintptr(sources), "sources")
	defer dir.Close()
	if _, ok := statLocalUsageFile(dir, os.ModeDir|0o700); !ok || ctx.Err() != nil {
		return nil
	}
	entries, err := dir.ReadDir(LocalFileMaxEntries)
	if err != nil && err != io.EOF {
		return nil
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	out := make(map[string]proto.UsageNodeAccount)
	read := 0
	for _, entry := range entries {
		if read == LocalFileMaxSources || ctx.Err() != nil {
			break
		}
		name := entry.Name()
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !LocalSlug.MatchString(id) || !entry.Type().IsRegular() {
			continue
		}
		read++
		if account, ok := readRegisteredUsageSnapshot(sources, name, now); ok {
			key := LocalFileKey(name)
			out[key] = proto.UsageNodeAccount{UsageAccount: account, SourceKey: key}
		}
	}
	return out
}

func readRegisteredUsageSnapshot(dir int, name string, now time.Time) (proto.UsageAccount, bool) {
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return proto.UsageAccount{}, false
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	info, ok := statLocalUsageFile(f, 0o600)
	if !ok || info.Size() > LocalFileMaxBytes {
		return proto.UsageAccount{}, false
	}
	data, err := io.ReadAll(io.LimitReader(f, LocalFileMaxBytes+1))
	if err != nil {
		return proto.UsageAccount{}, false
	}
	return ParseLocalUsageFile(data, now)
}

func statLocalUsageFile(f *os.File, mode os.FileMode) (os.FileInfo, bool) {
	info, err := f.Stat()
	if err != nil || info.Mode() != mode {
		return nil, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || (!info.IsDir() && stat.Nlink != 1) {
		return nil, false
	}
	return info, true
}
