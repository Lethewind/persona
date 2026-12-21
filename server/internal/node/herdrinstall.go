package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	herdr "github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
)

// The node installs a pinned herdr release into ~/.local/bin (no sudo) on request or at start when hub.json machines[].herdr_autoinstall is on (#2847).
// Download/checksum/install mechanics are in agentexec/termhost; this file keeps release config, the single-flight Installer binding and start-after-install orchestration.
// A slow download runs in the background; Start waits herdrInstallWait then reports errHerdrInstalling while the install finishes and starts herdr itself.

// herdrRelease is the pinned release: version, per-target binary URL and sha256 digests (from release assets); tests replace it.
var herdrRelease = struct {
	Version string
	URL     func(version, target string) string
	SHA256  map[string]string // target (linux-x86_64, macos-aarch64, …) → hex sha256
}{
	Version: "0.8.0",
	URL: func(version, target string) string {
		return "https://github.com/herdrdev/herdr/releases/download/v" + version + "/herdr-" + target
	},
	SHA256: map[string]string{
		"linux-x86_64":  "b872ea7e40fa2cb17e857ac9b62b1bf26db7b403c622f5d2f3f5b35f6e9acd28",
		"linux-aarch64": "f647ac66468d9efbc642fe534fb284468f0aea60641606fc008dfc0d82a3ca87",
		"macos-x86_64":  "77cb5afd6c8fcaaaf3bc28e474ec01c209331ad08094e20d7f8aa9b0bb78d649",
		"macos-aarch64": "d53a9f93fccfdfcc55632927bf51002f5add0aa7990bcdf508ffbd84ac658178",
	},
}

// herdrInstallWait bounds how long Start waits for a background install; herdrInstallTimeout bounds one download (core uses the same 15-minute job bound).
var (
	herdrInstallWait    = 15 * time.Second
	herdrInstallTimeout = 15 * time.Minute
)

// herdrInstallDir is the install target; tests replace it.
var herdrInstallDir = func() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "bin"), nil
}

// errHerdrInstalling: "Start" waited and the download still runs; the node starts herdr when it finishes.
var errHerdrInstalling = errors.New("正在安装 herdr " + herdrRelease.Version + "（从 GitHub 下载），装好后会自动启动，稍等一会儿再看")

// herdrInstaller is the single-flight install state machine (termhost/herdr/installer.go); the node keeps release config and install/start callbacks.
type herdrInstaller = herdr.Installer

// setHerdrAutoinstall is the hub's word (node.configure herdr_autoinstall).
func (n *Node) setHerdrAutoinstall(on bool) { n.hinstall.SetAuto(on) }

// herdrInstalling says whether an install runs now and why the last one failed ("" when it did not): herdr.server.status.
func (n *Node) herdrInstalling() (bool, string) {
	running, err := n.hinstall.Status()
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	return running, msg
}

// startOrInstallHerdr is startHerdr; when herdr is absent and install is allowed, install it then start it.
func (n *Node) startOrInstallHerdr(ctx context.Context, h *herdrHost, why string, install bool) error {
	err := n.startHerdr(ctx, h, why)
	if !install || !errors.Is(err, errHerdrNotInstalled) {
		return err
	}
	if err := n.installHerdrFor(ctx, h); err != nil {
		return err
	}
	return n.startHerdr(ctx, h, why)
}

// installHerdrFor installs unless present, waiting at most herdrInstallWait (errHerdrInstalling if still running); the install continues in the background and starts h's server when done.
func (n *Node) installHerdrFor(ctx context.Context, h *herdrHost) error {
	if findHerdr(ctx, h.Client().Bin) != "" {
		return nil
	}
	started := time.Now()
	err := n.hinstall.Ensure(ctx, herdrInstallWait, func(jobCtx context.Context) error {
		n.logf("herdr: not installed, installing herdr %s", herdrRelease.Version)
		path, err := installHerdr(jobCtx)
		if err == nil && findHerdr(jobCtx, h.Client().Bin) == "" {
			err = fmt.Errorf("装好了 %s，可这台电脑上的 Persona 还是找不到 herdr 命令", path)
		}
		if err != nil {
			n.logf("herdr: install failed: %v", err)
		} else {
			n.logf("herdr: installed %s to %s in %s", herdrRelease.Version, path, time.Since(started).Round(time.Second))
		}
		return err
	}, func(afterCtx context.Context) {
		// The install finished; start the server for an asker that stopped waiting.
		if err := n.startHerdr(afterCtx, h, "herdr was just installed"); err != nil {
			n.logf("herdr: installed but not started: %v", err)
		}
	})
	if errors.Is(err, herdr.ErrInstalling) {
		return errHerdrInstalling
	}
	return err
}

// herdrTarget/installHerdr delegate to the execution-domain mechanics; these wrappers supply node release config and test seams.
func herdrTarget(goos, goarch string) (string, bool) { return termhost.HerdrTarget(goos, goarch) }

func installHerdr(ctx context.Context) (string, error) {
	return termhost.InstallHerdr(ctx, herdrRelease.Version, herdrRelease.SHA256, herdrRelease.URL,
		herdrInstallDir, herdrInstallTimeout)
}
