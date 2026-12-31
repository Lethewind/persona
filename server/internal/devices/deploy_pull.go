package devices

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
)

// nodeUpdatePullCallTimeout bounds a single node.update.pull RPC call (overridden in tests).
// It exceeds nodeupdate.PullMaxTimeout (30m) so the node's own ceiling normally fires first
// and releases its pulling state cleanly before the hub cancels the RPC and falls back.
var nodeUpdatePullCallTimeout = nodeupdate.PullMaxTimeout() + time.Minute

func nodeUpdatePullTimeout() time.Duration {
	if nodeUpdatePullCallTimeout > 0 {
		return nodeUpdatePullCallTimeout
	}
	return nodeupdate.PullMaxTimeout() + time.Minute
}

func isHexSHA256(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != sha256.Size*2 {
		return false
	}
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size
}

// nodeUpdatePullParams builds node.update.pull parameters when pkg is a remote gzipped
// release artifact served from public HTTPS URLs with complete archive and binary hashes.
// Returns (params, skipReason, ok); skipReason is non-empty when a remote package was
// ineligible due to an unsafe/non-HTTPS URL so callers can log why direct pull was skipped.
func nodeUpdatePullParams(pkg nodePackage) (proto.NodeUpdatePullParams, string, bool) {
	if pkg.development != nil || pkg.path != "" {
		return proto.NodeUpdatePullParams{}, "", false
	}
	base := strings.TrimRight(strings.TrimSpace(pkg.base), "/")
	if base == "" {
		return proto.NodeUpdatePullParams{}, "", false
	}
	version := strings.TrimSpace(pkg.Version)
	if version == "" || !strings.HasSuffix(pkg.file.Name, ".gz") {
		return proto.NodeUpdatePullParams{}, "", false
	}
	if pkg.file.Size <= 0 || pkg.file.Size > nodeupdate.MaxSize {
		return proto.NodeUpdatePullParams{}, "", false
	}
	if !isHexSHA256(pkg.file.SHA256) || !isHexSHA256(pkg.file.BinarySHA256) {
		return proto.NodeUpdatePullParams{}, "", false
	}
	remote := pkg.file.Remote()
	if remote == "" {
		return proto.NodeUpdatePullParams{}, "", false
	}
	var candidates []string
	if pkg.flat {
		if pinned := strings.TrimRight(update.ReleaseBase(base, version), "/"); pinned != "" {
			candidates = append(candidates, pinned+"/"+url.PathEscape(remote))
		} else if safeVersion.MatchString(pkg.dir) {
			candidates = append(candidates, base+"/"+url.PathEscape(pkg.dir)+"/"+url.PathEscape(remote))
		}
		candidates = append(candidates, base+"/"+url.PathEscape(remote))
	} else {
		if !safeVersion.MatchString(pkg.dir) {
			return proto.NodeUpdatePullParams{}, "", false
		}
		candidates = append(candidates, base+"/"+url.PathEscape(pkg.dir)+"/"+url.PathEscape(remote))
	}
	urls := make([]string, 0, len(candidates))
	for _, raw := range candidates {
		if _, err := nodeupdate.ValidatePullURL(raw); err != nil {
			return proto.NodeUpdatePullParams{}, err.Error(), false
		}
		urls = append(urls, raw)
	}
	return proto.NodeUpdatePullParams{
		Version:      version,
		URLs:         urls,
		Size:         pkg.file.Size,
		SHA256:       strings.ToLower(strings.TrimSpace(pkg.file.SHA256)),
		BinarySHA256: strings.ToLower(strings.TrimSpace(pkg.file.BinarySHA256)),
	}, "", true
}

func (m *Machine) canPullDeployment(pkg nodePackage, record nodeDeployRecord) bool {
	if record.Target == "" || pkg.Version == "" || pkg.Version != record.Target {
		return false
	}
	m.mu.Lock()
	capable := nodeHas(m.info, nodeproto.NodeUpdatePull)
	m.mu.Unlock()
	if !capable {
		return false
	}
	_, _, ok := nodeUpdatePullParams(pkg)
	return ok
}

// uploadOrPullNodeUpdate attempts a direct HTTPS pull first when the node advertises
// node_update_pull_v1 and pkg is eligible. On any pull failure (except context cancellation
// or already-running target), it logs the reason and falls back transparently to
// fetchDeployment + node.update.begin/chunk (using gzip when negotiated).
func (m *Machine) uploadOrPullNodeUpdate(
	ctx context.Context,
	pkg nodePackage,
	bin string,
	record *nodeDeployRecord,
	pullAttempted *bool,
	prepareLocked func(),
) (*rpc.Peer, string, string, func(), error) {
	if bin == "" && (pullAttempted == nil || !*pullAttempted) {
		m.mu.Lock()
		capable := nodeHas(m.info, nodeproto.NodeUpdatePull)
		m.mu.Unlock()
		if capable {
			params, skipReason, ok := nodeUpdatePullParams(pkg)
			if !ok {
				if skipReason != "" {
					m.d.logf("[%s] node update direct pull %s skipped (%s); using hub RPC transfer", m.cfg.ID, record.Target, skipReason)
				}
			} else {
				if pullAttempted != nil {
					*pullAttempted = true
				}
				peer, preVersion, txID, abort, pullErr := m.pullNodeUpdate(ctx, params, record, prepareLocked)
				if pullErr == nil {
					return peer, preVersion, txID, abort, nil
				}
				var alreadyTarget *alreadyRunsTargetError
				if ctx.Err() != nil || errors.As(pullErr, &alreadyTarget) {
					return nil, "", "", nil, pullErr
				}
				m.d.logf("[%s] node update direct pull %s failed (%v); falling back to hub RPC transfer", m.cfg.ID, record.Target, pullErr)
			}
		}
	}
	if bin == "" {
		if err := m.deploymentPhase(ctx, record, "transferring"); err != nil {
			return nil, "", "", nil, err
		}
		fetched, err := m.fetchDeployment(ctx, pkg)
		if err != nil {
			return nil, "", "", nil, err
		}
		m.mu.Lock()
		record.Source = m.deploySource
		curInfo := m.info
		curOnline := m.online
		curPeer := m.peer
		m.mu.Unlock()
		if canAutoConvergeWithoutInstall(curOnline, curPeer, curInfo, *record, false) {
			return nil, "", "", nil, &alreadyRunsTargetError{
				peer:  curPeer,
				cause: errors.New(nodeupdate.AlreadyRunsTargetMessage),
			}
		}
		if fetched != "" && record.Auto {
			if realSize := fileSize(fetched); realSize > 0 {
				if cliff, blocked := m.queuedRecordBlockedBySizeCliffState(curInfo, *record, realSize); blocked {
					return nil, "", "", nil, m.failAutoBootstrapSizeCliff(record, cliff, realSize)
				} else if record.BootstrapSizeCliff {
					record.clearBootstrapSizeCliff()
				}
			}
		}
		bin = fetched
	}
	return m.uploadNodeUpdateBinary(ctx, bin, record, prepareLocked)
}

func (m *Machine) pullNodeUpdate(
	ctx context.Context,
	params proto.NodeUpdatePullParams,
	record *nodeDeployRecord,
	prepareLocked func(),
) (*rpc.Peer, string, string, func(), error) {
	m.mu.Lock()
	peer := m.peer
	online := m.online
	curInfo := m.info
	preVersion := curInfo.Version
	var preInstance proto.NodeInstanceID
	if curInfo.Instance.Valid() {
		preInstance = curInfo.Instance.ID
	}
	if record.baselineInstance == "" {
		record.baselineInstance = record.PreviousInstance
	}
	autoAlreadyOnTarget := canAutoConvergeWithoutInstall(online, peer, curInfo, *record, false)
	if !autoAlreadyOnTarget {
		record.PreviousInstance = preInstance
		if prepareLocked != nil {
			prepareLocked()
		}
	}
	m.mu.Unlock()
	if autoAlreadyOnTarget {
		return nil, "", "", nil, &alreadyRunsTargetError{
			peer:  peer,
			cause: errors.New(nodeupdate.AlreadyRunsTargetMessage),
		}
	}
	if err := m.deploymentPhase(ctx, record, "transferring"); err != nil {
		return nil, "", "", nil, err
	}
	if peer == nil {
		return nil, "", "", nil, errOffline
	}
	m.d.logf("[%s] node update direct pull %s: compressed=%d urls=%d",
		m.cfg.ID, record.Target, params.Size, len(params.URLs))
	pullCtx, cancelPull := context.WithTimeout(ctx, nodeUpdatePullTimeout())
	res, err := buswire.Call(pullCtx, peer, devicewire.NodeUpdatePullMethod, params)
	cancelPull()
	if err != nil {
		if record.Auto && nodeupdate.IsAlreadyRunsTarget(err) {
			return nil, "", "", nil, &alreadyRunsTargetError{
				peer:  peer,
				cause: err,
			}
		}
		return nil, "", "", nil, err
	}
	id := string(res.ID)
	if id == "" {
		return nil, "", "", nil, i18n.Err("devices-deploy.bad_transaction")
	}
	abort := func() {
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = buswire.Call(actx, peer, devicewire.NodeUpdateAbortMethod, proto.NodeUpdateAbortParams{ID: id})
	}
	if res.Offset <= 0 || res.Offset > nodeupdate.MaxSize {
		abort()
		return nil, "", "", nil, i18n.Err("devices-deploy.bad_offset")
	}
	if err := m.d.CheckDevelopmentTarget(ctx, record.Development); err != nil {
		abort()
		return nil, "", "", nil, err
	}
	record.beginSent = true
	record.TransactionID = id
	if record.BootstrapSizeCliff {
		record.clearBootstrapSizeCliff()
	}
	return peer, preVersion, id, abort, nil
}
