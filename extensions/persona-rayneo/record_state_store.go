package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Private, atomic, bounded persistence for recordStateStore.
//
// The on-disk state contains only scheduling metadata, SHA-256 line
// fingerprints (never raw Text), change generations, the current digest per
// record, bounded reclaim tombstones (key + last digested version, no content)
// and the single in-flight claim marker. Writes use a same-directory 0600 temp
// file, fsync, close and atomic rename; the directory must be private (0700).
// Reads and writes are bounded by MaxStateBytes/MaxRecords/MaxLinesPerRecord/
// MaxTombstones and validation fails closed.

type recordStatePersistLine struct {
	ID       string `json:"id"`
	At       int64  `json:"at"`
	End      int64  `json:"end"`
	TextHash string `json:"text_hash"`
}

type recordStatePersistRecord struct {
	Key        string                   `json:"key"`
	Version    string                   `json:"version"`
	Generation int64                    `json:"generation"`
	Lines      []recordStatePersistLine `json:"lines"`
	ChangedAt  int64                    `json:"changed_at"`
	Since      int64                    `json:"since"`
	Attempts   int                      `json:"attempts"`
	RetryAt    int64                    `json:"retry_at,omitempty"`
	Exhausted  bool                     `json:"exhausted,omitempty"`
	Digest     *recordDigest            `json:"digest,omitempty"`
	DigestAt   int64                    `json:"digest_at,omitempty"`
}

type recordStatePersistTombstone struct {
	Key         string `json:"key"`
	Version     string `json:"version"`
	ReclaimedAt int64  `json:"reclaimed_at"`
}

type recordStatePersistInflight struct {
	Token      string `json:"token"`
	RecordKey  string `json:"record_key"`
	Version    string `json:"version"`
	Generation int64  `json:"generation"`
	Epoch      int64  `json:"epoch"`
	Attempt    int    `json:"attempt"`
	ClaimedAt  int64  `json:"claimed_at"`
}

type recordStatePersistState struct {
	Magic         string                        `json:"magic"`
	Epoch         int64                         `json:"epoch"`
	LastEpoch     int64                         `json:"last_epoch"`
	ActivatedAt   int64                         `json:"activated_at,omitempty"`
	Seq           int64                         `json:"seq"`
	GenerationSeq int64                         `json:"generation_seq,omitempty"`
	Records       []recordStatePersistRecord    `json:"records"`
	Tombstones    []recordStatePersistTombstone `json:"tombstones,omitempty"`
	Inflight      *recordStatePersistInflight   `json:"inflight,omitempty"`
}

// newRecordStateStore opens or creates the private state directory and loads
// any persisted state. now is the injected clock (nil means time.Now).
// At most one optional recordStateConfig overrides the defaults.
func newRecordStateStore(dir string, now func() time.Time, cfgs ...recordStateConfig) (*recordStateStore, error) {
	if len(cfgs) > 1 {
		return nil, fmt.Errorf("%w: at most one config", errRecordStateInvalid)
	}
	cfg := defaultRecordStateConfig()
	if len(cfgs) == 1 {
		normalized, err := normalizeRecordStateConfig(cfgs[0])
		if err != nil {
			return nil, err
		}
		cfg = normalized
	}
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("%w: data dir must be absolute", errRecordStateInvalid)
	}
	if now == nil {
		now = time.Now
	}
	clean := filepath.Clean(dir)
	s := &recordStateStore{
		dir:        clean,
		path:       filepath.Join(clean, recordStateFileName),
		now:        now,
		cfg:        cfg,
		records:    map[string]*recordStateRecord{},
		tombstones: map[string]recordStateTombstone{},
	}
	if err := s.prepareDir(); err != nil {
		return nil, err
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *recordStateStore) prepareDir() error {
	info, err := os.Lstat(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(s.dir, 0700); err != nil {
			return fmt.Errorf("%w: create data dir", errRecordStateStorage)
		}
		info, err = os.Lstat(s.dir)
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("%w: data dir must be a private directory", errRecordStateStorage)
	}
	return nil
}

func recordStateWritePrivate(dir, path string, raw []byte) error {
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("%w: data dir is not private", errRecordStateStorage)
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return fmt.Errorf("%w: existing state file is not private regular", errRecordStateStorage)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: stat state file", errRecordStateStorage)
	}
	f, err := os.CreateTemp(dir, ".record-digest-")
	if err != nil {
		return fmt.Errorf("%w: create temp state", errRecordStateStorage)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return fmt.Errorf("%w: write temp state", errRecordStateStorage)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("%w: sync temp state", errRecordStateStorage)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("%w: close temp state", errRecordStateStorage)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("%w: rename state", errRecordStateStorage)
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func (s *recordStateStore) encodeLocked() ([]byte, error) {
	ps := recordStatePersistState{
		Magic:         recordStateMagic,
		Epoch:         s.epoch,
		LastEpoch:     s.lastEpoch,
		ActivatedAt:   s.activatedAt,
		Seq:           s.seq,
		GenerationSeq: s.generationSeq,
		Records:       make([]recordStatePersistRecord, 0, len(s.records)),
	}
	keys := make([]string, 0, len(s.records))
	for key := range s.records {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		rec := s.records[key]
		if rec == nil {
			return nil, fmt.Errorf("%w: nil record", errRecordStateStorage)
		}
		ids := make([]string, 0, len(rec.lines))
		for id := range rec.lines {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		pr := recordStatePersistRecord{
			Key:        rec.key,
			Version:    rec.version,
			Generation: rec.generation,
			Lines:      make([]recordStatePersistLine, 0, len(ids)),
			ChangedAt:  rec.changedAt,
			Since:      rec.since,
			Attempts:   rec.attempts,
			RetryAt:    rec.retryAt,
			Exhausted:  rec.exhausted,
			Digest:     recordStateCloneDigest(rec.digest),
			DigestAt:   rec.digestAt,
		}
		for _, id := range ids {
			fp := rec.lines[id]
			pr.Lines = append(pr.Lines, recordStatePersistLine{
				ID:       id,
				At:       fp.At,
				End:      fp.End,
				TextHash: fp.TextHash,
			})
		}
		ps.Records = append(ps.Records, pr)
	}
	if len(s.tombstones) > 0 {
		tkeys := make([]string, 0, len(s.tombstones))
		for key := range s.tombstones {
			tkeys = append(tkeys, key)
		}
		slices.Sort(tkeys)
		ps.Tombstones = make([]recordStatePersistTombstone, 0, len(tkeys))
		for _, key := range tkeys {
			t := s.tombstones[key]
			ps.Tombstones = append(ps.Tombstones, recordStatePersistTombstone{
				Key:         t.key,
				Version:     t.version,
				ReclaimedAt: t.reclaimedAt,
			})
		}
	}
	if s.inflight != nil {
		ps.Inflight = &recordStatePersistInflight{
			Token:      s.inflight.token,
			RecordKey:  s.inflight.recordKey,
			Version:    s.inflight.version,
			Generation: s.inflight.generation,
			Epoch:      s.inflight.epoch,
			Attempt:    s.inflight.attempt,
			ClaimedAt:  s.inflight.claimedAt,
		}
	}
	raw, err := json.Marshal(ps)
	if err != nil {
		return nil, fmt.Errorf("%w: encode state", errRecordStateStorage)
	}
	if len(raw) > s.cfg.MaxStateBytes {
		return nil, fmt.Errorf("%w: state bytes %d exceed %d", errRecordStateCapacity, len(raw), s.cfg.MaxStateBytes)
	}
	return raw, nil
}

func (s *recordStateStore) persistLocked() error {
	raw, err := s.encodeLocked()
	if err != nil {
		return err
	}
	return recordStateWritePrivate(s.dir, s.path, raw)
}

func validateRecordStatePersistState(ps recordStatePersistState, cfg recordStateConfig) error {
	corrupt := func(msg string) error {
		return fmt.Errorf("%w: %s", errRecordStateCorrupt, msg)
	}
	if ps.Magic != recordStateMagic {
		return corrupt("magic")
	}
	if ps.LastEpoch < 0 || ps.Epoch < 0 || ps.Epoch > ps.LastEpoch {
		return corrupt("epoch")
	}
	if ps.GenerationSeq < 0 {
		return corrupt("generation sequence")
	}
	if ps.Epoch == 0 {
		if ps.ActivatedAt != 0 || ps.Seq != 0 || len(ps.Records) != 0 || len(ps.Tombstones) != 0 || ps.Inflight != nil {
			return corrupt("inactive state carries records")
		}
		return nil
	}
	if ps.ActivatedAt <= 0 || ps.ActivatedAt > recordStateMaxMillis {
		return corrupt("activation time")
	}
	if ps.Seq < 0 {
		return corrupt("seq")
	}
	if len(ps.Records) > cfg.MaxRecords {
		return corrupt("record bound")
	}
	byKey := make(map[string]*recordStatePersistRecord, len(ps.Records))
	for i := range ps.Records {
		pr := &ps.Records[i]
		if !recordStateValidOpaque(pr.Key, recordStateMaxKeyBytes) {
			return corrupt("record key")
		}
		if _, dup := byKey[pr.Key]; dup {
			return corrupt("duplicate record key")
		}
		byKey[pr.Key] = pr
		if !recordStateIsHex64(pr.Version) || pr.Generation < 1 || pr.Generation > ps.GenerationSeq {
			return corrupt("record version or generation")
		}
		if len(pr.Lines) == 0 || len(pr.Lines) > cfg.MaxLinesPerRecord {
			return corrupt("line count")
		}
		lines := make(map[string]recordStateFingerprint, len(pr.Lines))
		for _, pl := range pr.Lines {
			if !recordStateValidLineID(pl.ID) {
				return corrupt("line id")
			}
			if _, dup := lines[pl.ID]; dup {
				return corrupt("duplicate line id")
			}
			if pl.At <= 0 || pl.End < pl.At || pl.End > recordStateMaxMillis || !recordStateIsHex64(pl.TextHash) {
				return corrupt("line fields")
			}
			lines[pl.ID] = recordStateFingerprint{At: pl.At, End: pl.End, TextHash: pl.TextHash}
		}
		if recordStateVersionOf(pr.Key, lines) != pr.Version {
			return corrupt("version mismatch")
		}
		if pr.ChangedAt <= 0 || pr.ChangedAt > recordStateMaxMillis || pr.Since <= 0 || pr.Since > recordStateMaxMillis || pr.Since > pr.ChangedAt {
			return corrupt("schedule times")
		}
		if pr.Attempts < 0 || pr.Attempts > cfg.MaxAttempts {
			return corrupt("attempts")
		}
		if pr.RetryAt < 0 || pr.RetryAt > recordStateMaxMillis {
			return corrupt("retry time")
		}
		if pr.Digest != nil {
			if pr.DigestAt <= 0 || pr.DigestAt > recordStateMaxMillis || pr.Attempts != 0 || pr.Exhausted || pr.RetryAt != 0 {
				return corrupt("digest invariants")
			}
			if err := recordStateValidateDigest(*pr.Digest, lines, cfg.MaxDigestBytes); err != nil {
				return corrupt("digest content")
			}
		} else if pr.DigestAt != 0 {
			return corrupt("digest time without digest")
		}
		if pr.Exhausted && (pr.RetryAt != 0 || pr.Digest != nil || pr.Attempts < cfg.MaxAttempts) {
			return corrupt("exhausted invariants")
		}
		if pr.Attempts > 0 && pr.RetryAt == 0 && pr.Digest == nil && !pr.Exhausted {
			if ps.Inflight == nil || ps.Inflight.RecordKey != pr.Key || ps.Inflight.Version != pr.Version || ps.Inflight.Generation != pr.Generation {
				return corrupt("missing retry time")
			}
		}
	}
	if len(ps.Tombstones) > cfg.MaxTombstones {
		return corrupt("tombstone bound")
	}
	seenTombstones := make(map[string]bool, len(ps.Tombstones))
	for _, tb := range ps.Tombstones {
		if !recordStateValidOpaque(tb.Key, recordStateMaxKeyBytes) || seenTombstones[tb.Key] {
			return corrupt("tombstone key")
		}
		if _, active := byKey[tb.Key]; active {
			return corrupt("tombstone shadows active record")
		}
		if !recordStateIsHex64(tb.Version) || tb.ReclaimedAt <= 0 || tb.ReclaimedAt > recordStateMaxMillis {
			return corrupt("tombstone fields")
		}
		seenTombstones[tb.Key] = true
	}
	if ps.Inflight != nil {
		inf := ps.Inflight
		if !recordStateIsHex64(inf.Token) || !recordStateValidOpaque(inf.RecordKey, recordStateMaxKeyBytes) || !recordStateIsHex64(inf.Version) || inf.Generation < 1 || inf.Generation > ps.GenerationSeq {
			return corrupt("inflight fields")
		}
		if inf.Epoch != ps.Epoch || inf.Attempt < 1 || inf.Attempt > cfg.MaxAttempts || inf.ClaimedAt <= 0 || inf.ClaimedAt > recordStateMaxMillis {
			return corrupt("inflight metadata")
		}
		if pr, ok := byKey[inf.RecordKey]; ok {
			if pr.Generation == inf.Generation {
				if pr.Version != inf.Version || pr.Attempts != inf.Attempt || pr.Digest != nil || pr.Exhausted || pr.RetryAt != 0 {
					return corrupt("inflight record state")
				}
			} else if pr.Digest != nil || pr.Attempts != 0 || pr.Exhausted || pr.RetryAt != 0 {
				return corrupt("stale inflight replacement state")
			}
		}
	}
	return nil
}

func (s *recordStateStore) load() error {
	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: stat state file", errRecordStateStorage)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("%w: state file must be a private regular file", errRecordStateStorage)
	}
	if info.Size() > int64(s.cfg.MaxStateBytes) {
		return fmt.Errorf("%w: state file exceeds bound", errRecordStateCorrupt)
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return fmt.Errorf("%w: read state file", errRecordStateStorage)
	}
	if len(raw) > s.cfg.MaxStateBytes {
		return fmt.Errorf("%w: state file exceeds bound", errRecordStateCorrupt)
	}
	var ps recordStatePersistState
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ps); err != nil {
		return fmt.Errorf("%w: decode state file", errRecordStateCorrupt)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("%w: trailing state data", errRecordStateCorrupt)
	}
	if err := validateRecordStatePersistState(ps, s.cfg); err != nil {
		return err
	}
	s.epoch = ps.Epoch
	s.lastEpoch = ps.LastEpoch
	s.activatedAt = ps.ActivatedAt
	s.seq = ps.Seq
	s.generationSeq = ps.GenerationSeq
	s.records = make(map[string]*recordStateRecord, len(ps.Records))
	for _, pr := range ps.Records {
		lines := make(map[string]recordStateFingerprint, len(pr.Lines))
		for _, pl := range pr.Lines {
			lines[pl.ID] = recordStateFingerprint{At: pl.At, End: pl.End, TextHash: pl.TextHash}
		}
		rec := &recordStateRecord{
			key:        pr.Key,
			lines:      lines,
			version:    pr.Version,
			generation: pr.Generation,
			changedAt:  pr.ChangedAt,
			since:      pr.Since,
			attempts:   pr.Attempts,
			retryAt:    pr.RetryAt,
			exhausted:  pr.Exhausted,
			digest:     recordStateCloneDigest(pr.Digest),
			digestAt:   pr.DigestAt,
		}
		s.records[pr.Key] = rec
	}
	s.tombstones = make(map[string]recordStateTombstone, len(ps.Tombstones))
	for _, tb := range ps.Tombstones {
		s.tombstones[tb.Key] = recordStateTombstone{key: tb.Key, version: tb.Version, reclaimedAt: tb.ReclaimedAt}
	}
	if ps.Inflight != nil {
		inf := &recordStateInflight{
			token:      ps.Inflight.Token,
			recordKey:  ps.Inflight.RecordKey,
			version:    ps.Inflight.Version,
			generation: ps.Inflight.Generation,
			epoch:      ps.Inflight.Epoch,
			attempt:    ps.Inflight.Attempt,
			claimedAt:  ps.Inflight.ClaimedAt,
		}
		now, err := s.nowMillis()
		if err != nil {
			return err
		}
		// A process restart loses the worker that owned the claim. Release it
		// without double-counting: the attempt was persisted at Claim time.
		// Only the same content generation is penalized; stale in-flight claims
		// from older generations are simply discarded.
		s.inflight = nil
		rec := s.records[inf.recordKey]
		if rec != nil && rec.generation == inf.generation && rec.version == inf.version && rec.digest == nil && !rec.exhausted {
			if rec.attempts >= s.cfg.MaxAttempts {
				rec.exhausted = true
				rec.retryAt = 0
			} else {
				rec.retryAt = now
			}
		}
		if err := s.persistLocked(); err != nil {
			return err
		}
	}
	return nil
}
