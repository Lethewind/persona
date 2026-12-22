package main

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The dedicated feed tag is a constant for this official gateway feed. It is
// used by the non-personal setup status item and by every real projection row
// (including later revisions), so one inbox_policies chat policy covers the
// whole feed. The tag is not derived from a person, record, excerpt or secret.
var (
	officialFeedTagValue = "rayneo-official-" + hashID("rayneo/official/feed/tag/v1")
	officialSetupThread  = "rng-setup-" + hashID("official/tag-setup/v1")
	officialSetupLast    = hashID("official/tag-setup/last/v1")
)

const (
	tagSetupFile      = "gateway-tag-setup-v1.json"
	tagContextFile    = "gateway-tagged-context-v1.json"
	legacyContextFile = "gateway-context-v1.json"

	tagSetupKind     = "rayneo_setup"
	tagSetupLabel    = "接入检查"
	tagSetupTitle    = "雷鸟智记接入检查"
	tagSetupPreview  = tagSetupTitle
	tagSetupContext  = "此卡仅用于设置收件箱规则，不含智记原文。传送状态见插件设置。"
	tagSetupWhy      = "接入检查状态；此卡仅用于设置收件箱规则"
	officialFeedName = "雷鸟智记官方日志"
)

// tagSetupIndex is private activation metadata, never content. Setup, release
// and the tagged context consent are separate, ordered stages. A fresh file
// starts with release inactive even if the release switch is already on, so a
// first enable of several switches at once cannot skip the setup stage or the
// external supervisor readback. Turning a required switch off clears the
// release and context activation; turning it back on requires a new explicit
// release transition and creates a new activation boundary.
type tagSetupIndex struct {
	Epoch          int64  `json:"epoch"`
	Consent        string `json:"consent"`
	Tag            string `json:"tag"`
	ReleaseEpoch   int64  `json:"release_epoch,omitempty"`
	ReleaseConsent string `json:"release_consent,omitempty"`
	ReleaseSeen    bool   `json:"release_seen,omitempty"`
}

type tagSetupFeed struct {
	mu             sync.RWMutex
	active         bool
	epoch          int64
	consent        string
	tag            string
	releaseEpoch   int64
	releaseConsent string
	releaseSeen    bool
}

func (f *tagSetupFeed) clear() {
	f.mu.Lock()
	f.active, f.epoch, f.consent, f.tag = false, 0, "", ""
	f.releaseEpoch, f.releaseConsent, f.releaseSeen = 0, "", false
	f.mu.Unlock()
}

func (f *tagSetupFeed) set(idx tagSetupIndex) {
	f.mu.Lock()
	f.active = true
	f.epoch, f.consent, f.tag = idx.Epoch, idx.Consent, idx.Tag
	f.releaseEpoch, f.releaseConsent, f.releaseSeen = idx.ReleaseEpoch, idx.ReleaseConsent, idx.ReleaseSeen
	f.mu.Unlock()
}

func (s *importer) tagSetupPath() string { return filepath.Join(s.dir, tagSetupFile) }

func (s *importer) resetTagSetup() *ext.Error {
	s.tagSetup.clear()
	if s.gatewayBase() != "" {
		if e := os.Remove(s.tagSetupPath()); e != nil && !errors.Is(e, os.ErrNotExist) {
			return storageFault()
		}
	}
	return nil
}

func validTagSetupIndex(idx tagSetupIndex, now time.Time) bool {
	if idx.Epoch <= 0 || idx.Epoch > now.UnixMilli() || !hexKey.MatchString(idx.Consent) || idx.Tag != officialFeedTagValue {
		return false
	}
	if idx.ReleaseEpoch < 0 || idx.ReleaseEpoch > now.UnixMilli() {
		return false
	}
	if idx.ReleaseEpoch == 0 {
		return idx.ReleaseConsent == ""
	}
	return idx.ReleaseSeen && idx.ReleaseEpoch >= idx.Epoch && hexKey.MatchString(idx.ReleaseConsent)
}

// startTagSetup runs from startOfficial (initialize and the explicit gateway
// check recovery path). It creates or restores the private setup state and
// records a release only on a false->true transition while setup is already
// established and the independent tagged consent is on. It never reads inbox
// policies and never touches the network, model or device.
func (s *importer) startTagSetup(now time.Time) *ext.Error {
	if e := s.guardLegacyContext(); e != nil {
		s.tagSetup.clear()
		s.contextClear()
		return e
	}
	if !s.cfg.GatewayTagSetup {
		return s.resetTagSetup()
	}
	fail := func() *ext.Error {
		s.tagSetup.clear()
		s.contextClear()
		return storageFault()
	}
	if s.gatewayBase() == "" || now.UnixMilli() <= 0 {
		return fail()
	}
	path := s.tagSetupPath()
	var idx tagSetupIndex
	fresh := false
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		consent, e := newContextConsent()
		if e != nil {
			return fail()
		}
		// A release switch already on at first setup is recorded as seen but
		// not active: it cannot release before a prior setup stage exists.
		idx = tagSetupIndex{Epoch: now.UnixMilli(), Consent: consent, Tag: officialFeedTagValue, ReleaseSeen: s.cfg.GatewayTagRelease}
		fresh = true
	case err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || !readPrivate(path, &idx) || !validTagSetupIndex(idx, now):
		return fail()
	}
	changed := false
	if !s.cfg.GatewayTaggedInbox && idx.ReleaseEpoch != 0 {
		idx.ReleaseEpoch = 0
		idx.ReleaseConsent = ""
		idx.ReleaseSeen = s.cfg.GatewayTagRelease
		changed = true
	}
	if !s.cfg.GatewayTagRelease {
		if idx.ReleaseEpoch != 0 || idx.ReleaseSeen {
			idx.ReleaseEpoch = 0
			idx.ReleaseConsent = ""
			idx.ReleaseSeen = false
			changed = true
		}
	} else if !idx.ReleaseSeen {
		// Distinct prior setup state existed before this transition. Require
		// the independent tagged consent at release time; without it the
		// transition is consumed and does not auto-release later.
		if s.cfg.GatewayTaggedInbox {
			rc, e := newContextConsent()
			if e != nil {
				return fail()
			}
			idx.ReleaseEpoch = now.UnixMilli()
			idx.ReleaseConsent = rc
		}
		idx.ReleaseSeen = true
		changed = true
	}
	if fresh || changed {
		if writePrivate(path, idx) != nil {
			return fail()
		}
	}
	s.tagSetup.set(idx)
	return nil
}

// guardLegacyContext keeps the retained r1 gateway_context_inbox switch inert
// on this version. When it is on, the old r1 state file is left unreadable to
// r1 (invalid permissions) so a rollback to r1 fails closed instead of
// resuming untagged emission. When it is off, a stale legacy index is removed.
func (s *importer) guardLegacyContext() *ext.Error {
	if s.gatewayBase() == "" {
		if s.cfg.GatewayContextInbox {
			return storageFault()
		}
		return nil
	}
	path := filepath.Join(s.dir, legacyContextFile)
	if !s.cfg.GatewayContextInbox {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			if info, lerr := os.Lstat(path); lerr == nil && info.IsDir() {
				return nil
			}
			return storageFault()
		}
		return nil
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode().IsRegular() && info.Mode().Perm()&0077 != 0 {
			return nil
		}
		if os.Remove(path) != nil {
			return storageFault()
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return storageFault()
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return storageFault()
	}
	_, werr := f.WriteString(`{"locked":"gateway_context_inbox is inert in this version; use gateway_tag_setup, external supervisor policy readback, gateway_tag_release and gateway_tagged_inbox"}`)
	cerr := f.Close()
	if werr != nil || cerr != nil || os.Chmod(path, 0644) != nil {
		return storageFault()
	}
	return nil
}

func (s *importer) tagSetupActive() bool {
	f := &s.tagSetup
	f.mu.RLock()
	defer f.mu.RUnlock()
	return s.cfg.GatewayTagSetup && f.active && f.epoch > 0 && f.tag == officialFeedTagValue
}

// tagContextReady requires all three explicit switches and a persisted,
// fresh release activation. Gateway connectivity prerequisites are checked by
// contextEnabled.
func (s *importer) tagContextReady() bool {
	f := &s.tagSetup
	f.mu.RLock()
	defer f.mu.RUnlock()
	return s.cfg.GatewayTagSetup && s.cfg.GatewayTagRelease && s.cfg.GatewayTaggedInbox &&
		f.active && f.epoch > 0 && f.tag == officialFeedTagValue &&
		f.releaseEpoch > 0 && f.releaseConsent != "" && f.releaseSeen
}

func officialFeedTags() []wire.ConnectorTag {
	return []wire.ConnectorTag{{Key: wire.ConnectorTagKeyChat, Value: officialFeedTagValue, Name: officialFeedName}}
}

// collectTagSetup returns the fixed non-personal setup status only while the
// explicit setup stage is active. It carries no record, excerpt, time from a
// transcript, URL, reply target or ownership claim.
func (s *importer) collectTagSetup(now time.Time) (wire.ConnectorInboxThing, bool) {
	if !s.tagSetupActive() {
		return wire.ConnectorInboxThing{}, false
	}
	f := &s.tagSetup
	f.mu.RLock()
	epoch := f.epoch
	f.mu.RUnlock()
	at := time.UnixMilli(epoch).UTC()
	if at.IsZero() || at.After(now) {
		return wire.ConnectorInboxThing{}, false
	}
	return wire.ConnectorInboxThing{
		Thread: officialSetupThread, Kind: tagSetupKind, Label: tagSetupLabel,
		Title: tagSetupTitle, Preview: tagSetupPreview, Context: tagSetupContext,
		At: at, Last: officialSetupLast, Tier: wire.ConnectorTierFyi, Why: tagSetupWhy,
		Tags: officialFeedTags(),
	}, true
}
