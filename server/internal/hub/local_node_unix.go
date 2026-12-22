//go:build linux || darwin

package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/update"
	"golang.org/x/sys/unix"
)

// residentHandoverGap is how long to wait after attempts signals before asking
// again. The first follow-up is short enough to catch a hub switch that dropped
// the ack; later asks back off so a busy drain is not signaled on every tick.
var residentHandoverGap = func(attempts int) time.Duration {
	switch {
	case attempts <= 1:
		return 10 * time.Second
	case attempts == 2:
		return 30 * time.Second
	default:
		return 5 * time.Minute
	}
}

// residentHandoverNow is the clock for the receipt throttle. Tests replace it.
var residentHandoverNow = time.Now

func signalResident(root, target string, proc *os.Process, drift func() (string, error), repeat bool) (residentHandover, error) {
	runDir := filepath.Join(root, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return residentHandover{}, err
	}
	name := "resident-" + filepath.Base(target) + ".reload"
	fd, err := unix.Open(filepath.Join(runDir, name), unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return residentHandover{}, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return residentHandover{}, errors.New("invalid resident reload receipt")
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return residentHandover{}, nil
		}
		return residentHandover{}, err
	}
	key, err := drift()
	if err != nil || key == "" {
		return residentHandover{}, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return residentHandover{}, err
	}
	prev, err := io.ReadAll(io.LimitReader(f, 512))
	if err != nil {
		return residentHandover{}, err
	}
	recorded, attempts := residentReceipt(prev)
	now := residentHandoverNow()
	if recorded == key {
		if attempts < 1 {
			attempts = 1
		}
		info, err := f.Stat()
		if err != nil {
			return residentHandover{}, err
		}
		due := info.ModTime().Add(residentHandoverGap(attempts))
		if !repeat || now.Before(due) {
			return residentHandover{behind: true, next: due}, nil
		}
		attempts++
	} else {
		attempts = 1
	}
	// On Linux Go pins the process with a pidfd where available. No process
	// group or service cgroup is signaled on either platform.
	if err := proc.Signal(syscall.SIGHUP); err != nil {
		if errors.Is(err, os.ErrProcessDone) {
			return residentHandover{}, nil
		}
		return residentHandover{}, err
	}
	body := key + strconv.Itoa(attempts) + "\n"
	n, err := f.WriteAt([]byte(body), 0)
	if err != nil {
		return residentHandover{}, err
	}
	if err := f.Truncate(int64(n)); err != nil {
		return residentHandover{}, err
	}
	return residentHandover{behind: true, signaled: true, next: now.Add(residentHandoverGap(attempts))}, nil
}

// residentReceipt splits a reload receipt. A file written before attempt counts
// is one signal for the pair on its first line.
func residentReceipt(prev []byte) (key string, attempts int) {
	text := string(prev)
	line, rest, found := strings.Cut(text, "\n")
	if !found {
		if text == "" {
			return "", 0
		}
		return text, 0
	}
	key = line + "\n"
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return key, 1
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 1 {
		return key, 1
	}
	return key, n
}

func preferResidentHandover(have, next residentHandover) residentHandover {
	if next.signaled {
		return next
	}
	if next.behind && !have.signaled && (have.next.IsZero() || !next.next.IsZero() && next.next.Before(have.next)) {
		return next
	}
	return have
}

func residentHandoverLine(st residentHandover) string {
	if !st.behind || st.next.IsZero() {
		return ""
	}
	when := st.next.UTC().Format(time.RFC3339)
	if st.signaled {
		return "resident node handover was not taken; requested another idle restart; next check at " + when
	}
	return "resident node handover was not taken; the node is still the previous executable; next idle restart request at " + when
}

func startResidentHandoverWatchLoop(ctx context.Context, version string, build int64, logf func(string, ...any)) {
	root := identity.HomeDir()
	want := &update.Manifest{Version: version, Build: build}
	go watchResidentHandover(ctx, root, want, logf)
}

// watchResidentHandover asks again while the managed resident is still the
// previous executable. The first wait leaves room for the deploy's one-shot signal.
func watchResidentHandover(ctx context.Context, root string, want *update.Manifest, logf func(string, ...any)) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	timer := time.NewTimer(residentHandoverGap(1))
	defer timer.Stop()
	var logged string
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		st, err := retryLocalNode(ctx, root, systemServices(), want)
		wait := residentHandoverGap(3)
		if err != nil {
			line := fmt.Sprintf("resident node handover: %v", err)
			if line != logged {
				logf("%s", line)
				logged = line
			}
		} else {
			line := residentHandoverLine(st)
			if line != "" && line != logged {
				logf("%s", line)
				logged = line
			}
			if line == "" {
				logged = ""
			}
			if st.behind && !st.next.IsZero() {
				if d := st.next.Sub(residentHandoverNow()); d > 0 {
					wait = d
				} else {
					wait = residentHandoverGap(1)
				}
			}
		}
		timer.Reset(wait)
	}
}
