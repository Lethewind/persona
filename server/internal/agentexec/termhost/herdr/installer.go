// AutoInstaller is the single-flight state machine for downloading and
// installing the pinned classic Herdr release. The node owns the release
// pin/digests, the install directory, the downloader and the post-install
// start; this core owns "one install at a time", the waiting askers and the
// background goroutine that starts the server once installed. The state and
// timing are a faithful move of the node herdrInstaller.
//
// The package is application layer: every field is unexported and state is
// reached through the methods below, so no exported record shape is added.

package herdr

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// ErrInstalling is returned to an asker whose wait elapsed while the download
// still runs. The node translates it to its localized, version-bearing message.
var ErrInstalling = errors.New("herdr install in progress")

// InstallJob performs the actual download/checksum/install and reports whether
// the binary is now resolvable. It runs in the background goroutine.
type InstallJob func(ctx context.Context) error

// Installer serializes Herdr installs for one Node.
type Installer struct {
	auto atomic.Bool // hub.json machines[].herdr_autoinstall: node starts may install too

	mu   sync.Mutex
	done chan struct{}  // the install running, nil when none
	err  error          // the last install's error
	bg   sync.WaitGroup // background installs (the start included); tests wait on it

	// installTimeout bounds one background install.
	installTimeout time.Duration
}

// NewInstaller returns an Installer bounded by installTimeout for one download.
func NewInstaller(installTimeout time.Duration) *Installer {
	if installTimeout <= 0 {
		installTimeout = 15 * time.Minute
	}
	return &Installer{installTimeout: installTimeout}
}

// SetAuto records the hub's herdr_autoinstall word.
func (i *Installer) SetAuto(on bool) { i.auto.Store(on) }

// Auto reports whether node-driven starts may install.
func (i *Installer) Auto() bool { return i.auto.Load() }

// Status reports whether an install runs now and the last one's error ("" when
// none).
func (i *Installer) Status() (running bool, err error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.done != nil, i.err
}

// WaitBackground waits for every background install (and its post-install
// start) to finish. Tests use it to keep fakes alive until the install is done.
func (i *Installer) WaitBackground() { i.bg.Wait() }

// Ensure starts the install job once when none runs, then waits up to wait for
// it. It returns the job's error when the install finishes in time,
// ErrInstalling when the wait elapses first, or the context error. After a
// successful install the background goroutine runs afterInstall (the node
// starts the freshly installed server for askers that stopped waiting).
func (i *Installer) Ensure(ctx context.Context, wait time.Duration, job InstallJob, afterInstall func(context.Context)) error {
	i.mu.Lock()
	done := i.done
	if done == nil {
		done = make(chan struct{})
		i.done, i.err = done, nil
		i.bg.Add(1)
		go i.run(job, afterInstall, done)
	}
	i.mu.Unlock()

	if wait <= 0 {
		wait = 15 * time.Second
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
		i.mu.Lock()
		defer i.mu.Unlock()
		return i.err
	case <-timer.C:
		return ErrInstalling
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run performs one install, publishes the outcome and releases waiters, then
// starts the server in the background when the install succeeded.
func (i *Installer) run(job InstallJob, afterInstall func(context.Context), done chan struct{}) {
	defer i.bg.Done()
	timeout := i.installTimeout
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	err := job(ctx)
	i.mu.Lock()
	i.err, i.done = err, nil
	i.mu.Unlock()
	close(done)
	if err == nil && afterInstall != nil {
		afterInstall(ctx)
	}
}
