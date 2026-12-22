package updateprogram

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/update"
)

// EdgeRefreshProof binds a successful installation to its running Edge and installed
// program. It is stored with the history entry, never used as evidence of idleness.
func EdgeRefreshProof(build update.Build, started time.Time, binary string) string {
	parent := os.Getppid()
	if parent <= 1 {
		return ""
	}
	return refreshProof(build, started, binary, parent, procinfo.StartMark(parent))
}

func refreshProof(build update.Build, started time.Time, binary string, parent int, mark string) string {
	if mark == "" || build.Number <= 0 || build.Version == "" || started.IsZero() || !filepath.IsAbs(binary) {
		return ""
	}
	before, err := os.Lstat(binary)
	if err != nil || !before.Mode().IsRegular() {
		return ""
	}
	hash, err := update.FileSHA256(binary)
	if err != nil {
		return ""
	}
	after, err := os.Lstat(binary)
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return ""
	}
	data := fmt.Sprintf("%d/%s/%d/%q/%q/%d/%q/%d/%s", parent, mark, build.Number, build.Version, build.Commit, started.UnixNano(), binary, after.ModTime().UnixNano(), hash)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
}

// ResumeEdgeRefresh is only for a new process of a previously confirmed slot.
// An older Edge tracks confirmation per child and does not advertise NativeIdle.
// The replacement slot supplies its own final native check on the original pipe.
func ResumeEdgeRefresh(dir string, status hubedge.Msg, slot string, build update.Build, started time.Time, proof, binary string) bool {
	if status.T != hubedge.MsgStatus || status.Proto != hubedge.Proto || status.ExternalSlots || status.Held || !status.RecoveryGate || !status.EdgeRefresh || !status.EdgeReplaced ||
		status.Slot != slot || (slot != "a" && slot != "b") || status.PID != os.Getpid() || status.Build != build.Number || status.Version != build.Version ||
		status.Binary != binary || proof == "" || proof != EdgeRefreshProof(build, started, binary) {
		return false
	}
	if _, err := os.Lstat(update.RolledBackPath(dir)); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	return !update.HasPendingRecovery(dir) && UnfinishedInstall(dir) == ""
}

// Confirmation is a snapshot of the last effective install, captured under the
// updater lock and revalidated outside the lock on every busy retry.
type Confirmation struct {
	started time.Time
	proof   string
}

func (s *settings) Confirmation(build update.Build) Confirmation {
	if s.EdgeRefreshProof != "" {
		for i := len(s.History) - 1; i >= 0; i-- {
			last := s.History[i]
			if last.Result == "held" {
				continue
			}
			if last.Result == "updated" && last.Reason == "" && last.ToBuild == build.Number && last.ToVersion == build.Version {
				return Confirmation{started: last.Started, proof: s.EdgeRefreshProof}
			}
			break
		}
	}
	return Confirmation{}
}

func (c Confirmation) Matches(ctx context.Context, dir, control, slot string, build update.Build, self func() (string, error)) bool {
	if c.proof == "" || self == nil || ctx.Err() != nil {
		return false
	}
	binary, err := self()
	if err != nil {
		return false
	}
	status, err := hubedge.RefreshStatus(ctx, control)
	return err == nil && ResumeEdgeRefresh(dir, status, slot, build, c.started, c.proof, binary) && ctx.Err() == nil
}

// WaitForRefresh retries only explicit busy responses. Loading a lost
// confirmation has its own bounded retry before any refresh can be sent.
func WaitForRefresh(ctx context.Context, every time.Duration, resume bool, load func(context.Context) error,
	reserve func() (Confirmation, func(), bool), attempt func(Confirmation, bool) (bool, error)) error {
	told, failures := !resume, 0
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(every):
		}
		if resume {
			if err := load(ctx); err != nil {
				failures++
				if failures >= 3 {
					return err
				}
				continue
			}
		}
		c, release, ok := reserve()
		if !ok {
			continue
		}
		var err error
		told, err = attempt(c, told)
		release()
		if !errors.Is(err, hubedge.ErrBusy) {
			return err
		}
	}
}

// RefreshAttempt constructs the per-poll action for one local slot. The existing
// Edge protocol always performs the final release check on its own pipe.
func RefreshAttempt(ctx context.Context, resume bool, dir, control, slot string, build update.Build, self func() (string, error),
	busy func() error, confirmed func(), refresh func(context.Context, string) error) func(Confirmation, bool) (bool, error) {
	return func(c Confirmation, told bool) (bool, error) {
		if resume && told && busy() != nil {
			return told, hubedge.ErrBusy
		}
		if resume && !c.Matches(ctx, dir, control, slot, build, self) {
			return told, nil
		}
		if !told {
			if confirmed == nil {
				return told, nil
			}
			confirmed()
		}
		return true, refresh(ctx, control)
	}
}
