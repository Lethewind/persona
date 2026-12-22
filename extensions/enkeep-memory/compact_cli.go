package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unique"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type compactEventsReport struct {
	StateDir        string `json:"state_dir"`
	DryRun          bool   `json:"dry_run"`
	KeepOrphanRuns  bool   `json:"keep_orphan_runs"`
	OrigBytes       int64  `json:"orig_bytes"`
	OrigLines       int    `json:"orig_lines"`
	ValidLines      int    `json:"valid_lines"`
	OrphanLines     int    `json:"orphan_lines"`
	OrphanBytes     int64  `json:"orphan_bytes"`
	OrphanArchive   string `json:"orphan_archive,omitempty"`
	ActiveBytes     int64  `json:"active_bytes"`
	ActiveLines     int    `json:"active_lines"`
	ArchiveSegments int    `json:"archive_segments"`
	ArchiveGzBytes  int64  `json:"archive_gz_bytes"`
	BackupDir       string `json:"backup_dir,omitempty"`
	EntriesTracked  int    `json:"entries_tracked"`
	EntriesReplayed int    `json:"entries_replayed"`
	Verified        bool   `json:"verified"`
}

type compactStateCLIReport struct {
	StateDir             string                    `json:"state_dir"`
	DryRun               bool                      `json:"dry_run"`
	OrigBytes            int64                     `json:"orig_bytes"`
	NewBytes             int64                     `json:"new_bytes"`
	RunsBefore           int                       `json:"runs_before"`
	RunsAfter            int                       `json:"runs_after"`
	LiveEntriesBefore    int                       `json:"live_entries_before"`
	LiveEntriesAfter     int                       `json:"live_entries_after"`
	LiveEntriesHashMatch bool                      `json:"live_entries_hash_match"`
	BackupDir            string                    `json:"backup_dir,omitempty"`
	Tiering              *store.CompactStateReport `json:"tiering"`
}

func compactEventsCmd(args []string) error {
	fs := flag.NewFlagSet("compact-events", flag.ContinueOnError)
	stateDir := fs.String("state", "", "data directory holding state.json and events.jsonl")
	dry := fs.Bool("dry", false, "preview compaction without modifying files")
	keepOrphan := fs.Bool("keep-orphan-runs", false, "keep uncommitted orphan weekly-* run events in the active/archived stream")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*stateDir) == "" {
		return errors.New("-state DIR is required")
	}
	if err := refuseSplitLayout(*stateDir, "compact-events"); err != nil {
		return err
	}
	rep, err := compactEvents(*stateDir, *dry, *keepOrphan)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

func compactStateCmd(args []string) error {
	fs := flag.NewFlagSet("compact-state", flag.ContinueOnError)
	stateDir := fs.String("state", "", "data directory holding state.json")
	dry := fs.Bool("dry", false, "preview hot/cold tiering without modifying files")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*stateDir) == "" {
		return errors.New("-state DIR is required")
	}
	if err := refuseSplitLayout(*stateDir, "compact-state"); err != nil {
		return err
	}
	rep, err := compactState(*stateDir, *dry)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

// loadCompletedRunsStreaming reads only the top-level "runs" array from state.json in O(runs) memory (< 2 MiB)
// without loading entries, digests, or done into RAM.
func loadCompletedRunsStreaming(statePath string) (map[string]bool, bool, error) {
	f, err := os.Open(statePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	dec := json.NewDecoder(bufio.NewReaderSize(f, 64*1024))
	tok, err := dec.Token()
	if err != nil {
		return nil, false, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, false, errors.New("state.json is not a JSON object")
	}
	completed := map[string]bool{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, false, err
		}
		key, _ := keyTok.(string)
		if key == "runs" {
			var runs []struct {
				ID       string `json:"id"`
				Finished string `json:"finished"`
			}
			if err := dec.Decode(&runs); err != nil {
				return nil, false, err
			}
			for _, r := range runs {
				if r.ID != "" && r.Finished != "" {
					completed[r.ID] = true
				}
			}
			continue
		}
		if err := skipJSONValue(dec); err != nil {
			return nil, false, err
		}
	}
	return completed, true, nil
}

func skipJSONValue(dec *json.Decoder) error {
	return skipJSONValueWithObserver(dec, nil, nil)
}

func skipJSONValueWithObserver(dec *json.Decoder, beforeToken func(int64), afterToken func(int64) error) error {
	start := dec.InputOffset()
	if beforeToken != nil {
		beforeToken(start)
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if afterToken != nil {
		if err := afterToken(start); err != nil {
			return err
		}
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	var end json.Delim
	switch d {
	case '{':
		end = '}'
	case '[':
		end = ']'
	default:
		return nil
	}
	depth := 1
	for depth > 0 {
		tStart := dec.InputOffset()
		if beforeToken != nil {
			beforeToken(tStart)
		}
		t, err := dec.Token()
		if err != nil {
			return err
		}
		if afterToken != nil {
			if err := afterToken(tStart); err != nil {
				return err
			}
		}
		if dd, ok := t.(json.Delim); ok {
			switch dd {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 && dd != end {
					return errors.New("mismatched JSON delimiter")
				}
			}
		}
	}
	return nil
}

func isOrphanWeeklyRun(runID string, completed map[string]bool, hasState bool) bool {
	if !hasState || runID == "" {
		return false
	}
	return strings.HasPrefix(runID, "weekly-") && !completed[runID]
}

func compactIntern(s string) string {
	if s == "" {
		return ""
	}
	return unique.Make(s).Value()
}

func compactClipStrings(src []string) []string {
	if len(src) == 0 {
		return nil
	}
	out := make([]string, len(src))
	for i, s := range src {
		if len(s) <= 64 {
			out[i] = compactIntern(s)
		} else {
			out[i] = s
		}
	}
	return out
}

func dedupSortedUint64(in []uint64) []uint64 {
	if len(in) == 0 {
		return nil
	}
	slices.Sort(in)
	in = slices.Compact(in)
	if cap(in) > len(in) {
		out := make([]uint64, len(in))
		copy(out, in)
		return out
	}
	return in
}

func hasUint64Sorted(keys []uint64, target uint64) bool {
	if len(keys) <= 8 {
		for _, k := range keys {
			if k == target {
				return true
			}
		}
		return false
	}
	_, ok := slices.BinarySearch(keys, target)
	return ok
}

// compactEntryDigest stores a compact state fingerprint per entry ID so v1->v2 streaming conversion
// computes minimal EventPatch deltas in O(entries) RAM while guaranteeing 100% lossless fallback on complex changes.
type compactEntryDigest struct {
	Status       entry.Status
	StatusAt     string
	Parent       string
	MergedInto   string
	ValidFrom    string
	ValidTo      string
	LedgerRef    string
	Clock        entry.ClockKind
	Deleted      bool
	Pinned       bool
	ReportedOnly bool
	Domain       string
	SingleSource bool
	Tagged       bool
	Sensitive    string
	OriginSpace  string
	First        string
	Last         string
	Count        int
	Type         string
	TextHash     [16]byte
	SitHash      [16]byte
	DefaultHash  [16]byte
	RestHash     [16]byte
	ScopesHash   [16]byte
	CatsHash     [16]byte
	LevHash      [16]byte
	Impact       entry.Impact
	Flags        []string
	Members      []string
	Counters     []string
	Situations   []string
	EvKeys       []uint64
	EvCount      int
	Updated      string
	Live         bool
}

// compactVerifyState holds the lightweight verification projection per entry used during Pass 2 streaming replay
// so verification never materializes all full *entry.Entry structs in RAM simultaneously.
type compactVerifyState struct {
	Status     entry.Status
	Deleted    bool
	MergedInto string
	ValidTo    string
	Parent     string
	Pinned     bool
	LedgerRef  string
	Clock      entry.ClockKind
	Type       string
	Live       bool
	TextHash   [16]byte
}

func (d *compactEntryDigest) verifyState() compactVerifyState {
	return compactVerifyState{
		Status:     d.Status,
		Deleted:    d.Deleted,
		MergedInto: d.MergedInto,
		ValidTo:    d.ValidTo,
		Parent:     d.Parent,
		Pinned:     d.Pinned,
		LedgerRef:  d.LedgerRef,
		Clock:      d.Clock,
		Type:       d.Type,
		Live:       d.Live,
		TextHash:   d.TextHash,
	}
}

func verifyStateOfEntry(e *entry.Entry) compactVerifyState {
	return compactVerifyState{
		Status:     entry.Status(compactIntern(string(e.Status))),
		Deleted:    e.Deleted,
		MergedInto: e.MergedInto,
		ValidTo:    compactIntern(e.ValidTo),
		Parent:     e.Parent,
		Pinned:     e.Pinned,
		LedgerRef:  compactIntern(e.LedgerRef),
		Clock:      entry.ClockKind(compactIntern(string(e.Clock))),
		Type:       compactIntern(e.Type),
		Live:       e.Live(),
		TextHash:   hash16(e.Text),
	}
}

func applyPatchToVerifyState(st *compactVerifyState, ev *entry.Event, p *entry.EventPatch) {
	if p.Parent != nil {
		st.Parent = *p.Parent
	}
	if p.MergedInto != nil {
		st.MergedInto = *p.MergedInto
	}
	if p.ValidTo != nil {
		st.ValidTo = compactIntern(*p.ValidTo)
	}
	if p.Deleted != nil {
		st.Deleted = *p.Deleted
	}
	if p.Pinned != nil {
		st.Pinned = *p.Pinned
	}
	if p.LedgerRef != nil {
		st.LedgerRef = compactIntern(*p.LedgerRef)
	}
	if p.Clock != nil {
		st.Clock = entry.ClockKind(compactIntern(string(*p.Clock)))
	}
	if p.Type != nil {
		st.Type = compactIntern(*p.Type)
	}
	if p.Text != nil {
		st.TextHash = hash16(*p.Text)
	}
	if ev.Kind == entry.EvStatus && ev.To != "" && p.Status == nil {
		st.Status = entry.Status(compactIntern(ev.To))
	}
	if p.Status != nil {
		st.Status = entry.Status(compactIntern(string(*p.Status)))
	}
	st.Live = !st.Deleted && st.Status != entry.Retired && st.MergedInto == "" && st.ValidTo == ""
}

func fingerprintVerifyState(st compactVerifyState) [32]byte {
	h := sha256.New()
	writeStr := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	writeBool := func(b bool) {
		if b {
			_, _ = h.Write([]byte{'1', 0})
		} else {
			_, _ = h.Write([]byte{'0', 0})
		}
	}
	writeStr(string(st.Status))
	writeBool(st.Deleted)
	writeStr(st.MergedInto)
	writeStr(st.ValidTo)
	writeStr(st.Parent)
	writeBool(st.Pinned)
	writeStr(st.LedgerRef)
	writeStr(string(st.Clock))
	writeStr(st.Type)
	writeBool(st.Live)
	_, _ = h.Write(st.TextHash[:])
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func hash16(parts ...string) [16]byte {
	h := sha256.New()
	for _, p := range parts {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
	}
	var out [16]byte
	copy(out[:], h.Sum(nil)[:16])
	return out
}

func hashJSON16(v any) [16]byte {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	var out [16]byte
	copy(out[:], sum[:16])
	return out
}

func evidenceKeyHash(ev entry.Evidence) uint64 {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00%d\x00%d\x00%s\x00%s\x00%s\x00%s\x00%d",
		ev.Source, ev.Ref, ev.Day, ev.N, ev.Seq, ev.Speaker, ev.Who, ev.Quote, ev.SourceRev, ev.MinutesVersion)
	return h.Sum64()
}

func restFieldHash(e *entry.Entry) [16]byte {
	type rest struct {
		Facet              entry.Facet
		Grain              entry.Grain
		Choice             string
		Rejected           string
		Why                string
		Exception          string
		Object             string
		Pitfall            string
		Fix                string
		Person             string
		Part               string
		Commitment         *entry.Commitment
		Subject            string
		Predicate          string
		Target             string
		Inferred           bool
		CatsRemoved        []string
		Effective          string
		Origin             entry.Origin
		OriginVersion      string
		MemoryClass        entry.MemoryClass
		MemoryClassV06     entry.MemoryClass
		ObservedSceneTypes []string
		ObservedUserWeeks  []string
		Seed               *entry.SeedInfo
		User               *entry.UserEdit
		Verdicts           []entry.Verdict
		Export             *entry.ExportText
		GuardrailExempt    bool
		TrustLevel         string
		Claims             *entry.Claims
	}
	return hashJSON16(rest{
		Facet: e.Facet, Grain: e.Grain, Choice: e.Choice, Rejected: e.Rejected, Why: e.Why,
		Exception: e.Exception, Object: e.Object, Pitfall: e.Pitfall, Fix: e.Fix,
		Person: e.Person, Part: e.Part, Commitment: e.Commitment,
		Subject: e.Subject, Predicate: e.Predicate, Target: e.Target,
		Inferred: e.Inferred, CatsRemoved: e.CatsRemoved, Effective: e.Effective,
		Origin: e.Origin, OriginVersion: e.OriginVersion, MemoryClass: e.MemoryClass,
		MemoryClassV06: e.MemoryClassV06, ObservedSceneTypes: e.ObservedSceneTypes, ObservedUserWeeks: e.ObservedUserWeeks,
		Seed: e.Seed, User: e.User, Verdicts: e.Verdicts, Export: e.Export,
		GuardrailExempt: e.GuardrailExempt, TrustLevel: e.TrustLevel, Claims: e.Claims,
	})
}

func digestOfEntry(e *entry.Entry) *compactEntryDigest {
	var evKeys []uint64
	if len(e.Evidence) > 0 {
		evKeys = make([]uint64, len(e.Evidence))
		for i, ev := range e.Evidence {
			evKeys[i] = evidenceKeyHash(ev)
		}
		evKeys = dedupSortedUint64(evKeys)
	}
	imp := e.Impact
	imp.Moment = compactIntern(imp.Moment)
	imp.Object = compactIntern(imp.Object)
	return &compactEntryDigest{
		Status:       entry.Status(compactIntern(string(e.Status))),
		StatusAt:     compactIntern(e.StatusAt),
		Parent:       e.Parent,
		MergedInto:   e.MergedInto,
		ValidFrom:    compactIntern(e.ValidFrom),
		ValidTo:      compactIntern(e.ValidTo),
		LedgerRef:    compactIntern(e.LedgerRef),
		Clock:        entry.ClockKind(compactIntern(string(e.Clock))),
		Deleted:      e.Deleted,
		Pinned:       e.Pinned,
		ReportedOnly: e.ReportedOnly,
		Domain:       compactIntern(e.Domain),
		SingleSource: e.SingleSource,
		Tagged:       e.Tagged,
		Sensitive:    compactIntern(e.Sensitive),
		OriginSpace:  compactIntern(e.OriginSpace),
		First:        compactIntern(e.First),
		Last:         compactIntern(e.Last),
		Count:        e.Count,
		Type:         compactIntern(e.Type),
		TextHash:     hash16(e.Text),
		SitHash:      hash16(e.Situation),
		DefaultHash:  hash16(e.Default),
		RestHash:     restFieldHash(e),
		ScopesHash:   hashJSON16(e.Scopes),
		CatsHash:     hashJSON16(e.Categories),
		LevHash:      hashJSON16(e.Leverage),
		Impact:       imp,
		Flags:        compactClipStrings(e.Flags),
		Members:      compactClipStrings(e.Members),
		Counters:     compactClipStrings(e.Counters),
		Situations:   compactClipStrings(e.Situations),
		EvKeys:       evKeys,
		EvCount:      len(e.Evidence),
		Updated:      compactIntern(e.Updated),
		Live:         e.Live(),
	}
}

func diffStringSlice(prev, cur []string) (add, del []string) {
	for _, x := range cur {
		if !slices.Contains(prev, x) {
			add = append(add, x)
		}
	}
	for _, x := range prev {
		if !slices.Contains(cur, x) {
			del = append(del, x)
		}
	}
	return add, del
}

// convertEventToV2 converts a v1 (or already v2) event into minimal lossless v2 representation while updating tracker.
func convertEventToV2(ev *entry.Event, tracker map[string]*compactEntryDigest) (entry.Event, error) {
	if ev.V >= entry.EventVersionV2 {
		// Already v2: keep as-is and refresh tracker if it carries a full Entry or status/field delta.
		if ev.Kind == entry.EvExport {
			return *ev, nil
		}
		if len(ev.Patch) > 0 {
			var p entry.EventPatch
			if json.Unmarshal(ev.Patch, &p) == nil {
				if p.Entry != nil && p.Entry.ID != "" {
					tracker[p.Entry.ID] = digestOfEntry(p.Entry)
				} else if tr := tracker[ev.Entry]; tr != nil {
					updateDigestFromPatch(tr, ev, &p)
				}
			}
		} else if ev.Kind == entry.EvStatus && ev.To != "" {
			if tr := tracker[ev.Entry]; tr != nil {
				tr.Status = entry.Status(compactIntern(ev.To))
				tr.StatusAt = compactIntern(ev.At)
				tr.Updated = compactIntern(ev.At)
				tr.Live = !tr.Deleted && tr.Status != entry.Retired && tr.MergedInto == "" && tr.ValidTo == ""
			}
		}
		return *ev, nil
	}

	out := entry.Event{
		V:      entry.EventVersionV2,
		At:     ev.At,
		Run:    ev.Run,
		Kind:   ev.Kind,
		Entry:  ev.Entry,
		Other:  ev.Other,
		From:   ev.From,
		To:     ev.To,
		Detail: ev.Detail,
	}
	if len(ev.Data) == 0 {
		return out, nil
	}

	var e entry.Entry
	if err := json.Unmarshal(ev.Data, &e); err != nil {
		return out, err
	}
	if e.ID == "" {
		// Non-entry v1 payload (e.g. person_merge JSON array / contact map): preserve as raw UTF-8 JSON without base64.
		if json.Valid(ev.Data) {
			out.Patch = json.RawMessage(bytes.TrimSpace(ev.Data))
		}
		return out, nil
	}

	prev := tracker[e.ID]
	next := digestOfEntry(&e)
	tracker[e.ID] = next

	// Genesis, initial observe, user edits, or any non-delta/clearing field mutation: emit full raw UTF-8 Entry (no base64).
	if prev == nil || ev.Kind == entry.EvCreate || ev.Kind == entry.EvUser || next.RestHash != prev.RestHash ||
		(next.LevHash != prev.LevHash && e.Leverage == nil) ||
		(!slices.Equal(prev.Situations, e.Situations) && len(e.Situations) == 0) {
		out.Patch = entry.MarshalPatch(&entry.EventPatch{Entry: &e})
		return out, nil
	}

	p := &entry.EventPatch{}
	needRecount := false

	// Check evidence changes.
	evRemoved := len(e.Evidence) < prev.EvCount
	if !evRemoved {
		for _, k := range prev.EvKeys {
			if !hasUint64Sorted(next.EvKeys, k) {
				evRemoved = true
				break
			}
		}
	}
	if evRemoved {
		if len(e.Evidence) == 0 {
			p.EvClear = true
		} else {
			p.EvSet = e.Evidence
		}
		needRecount = true
	} else if len(e.Evidence) > prev.EvCount {
		var added []entry.Evidence
		for _, x := range e.Evidence {
			if !hasUint64Sorted(prev.EvKeys, evidenceKeyHash(x)) {
				added = append(added, x)
			}
		}
		if len(added) > 0 {
			p.EvAdd = added
			needRecount = true
		} else {
			p.EvSet = e.Evidence
			needRecount = true
		}
	}
	if e.Parent != prev.Parent {
		p.Parent = entry.StrPtr(e.Parent)
	}
	if e.MergedInto != prev.MergedInto {
		p.MergedInto = entry.StrPtr(e.MergedInto)
		if e.MergedInto != "" && prev.Status != "" {
			p.PrevStatus = string(prev.Status)
		}
	}
	if e.ValidFrom != prev.ValidFrom {
		p.ValidFrom = entry.StrPtr(e.ValidFrom)
	}
	if e.ValidTo != prev.ValidTo {
		p.ValidTo = entry.StrPtr(e.ValidTo)
	}
	if e.LedgerRef != prev.LedgerRef {
		p.LedgerRef = entry.StrPtr(e.LedgerRef)
	}
	if e.Clock != prev.Clock {
		p.Clock = entry.ClockPtr(e.Clock)
	}
	if e.Deleted != prev.Deleted {
		p.Deleted = entry.BoolPtr(e.Deleted)
	}
	if e.Pinned != prev.Pinned {
		p.Pinned = entry.BoolPtr(e.Pinned)
	}
	if e.ReportedOnly != prev.ReportedOnly {
		p.ReportedOnly = entry.BoolPtr(e.ReportedOnly)
	}
	if e.Domain != prev.Domain {
		p.Domain = entry.StrPtr(e.Domain)
	}
	if e.SingleSource != prev.SingleSource {
		p.SingleSource = entry.BoolPtr(e.SingleSource)
	}
	if e.Tagged != prev.Tagged {
		p.Tagged = entry.BoolPtr(e.Tagged)
	}
	if e.Sensitive != prev.Sensitive {
		p.Sensitive = entry.StrPtr(e.Sensitive)
	}
	if e.OriginSpace != prev.OriginSpace {
		p.OriginSpace = entry.StrPtr(e.OriginSpace)
	}
	if e.Type != prev.Type {
		p.Type = entry.StrPtr(e.Type)
	}
	if next.TextHash != prev.TextHash {
		p.Text = entry.StrPtr(e.Text)
	}
	if next.SitHash != prev.SitHash {
		p.Situation = entry.StrPtr(e.Situation)
	}
	if next.DefaultHash != prev.DefaultHash {
		p.Default = entry.StrPtr(e.Default)
	}
	if next.ScopesHash != prev.ScopesHash {
		if len(e.Scopes) == 0 {
			p.ScopesClear = true
		} else {
			p.ScopesSet = e.Scopes
		}
	}
	if next.CatsHash != prev.CatsHash {
		if len(e.Categories) == 0 {
			p.CatsClear = true
		} else {
			p.CatsSet = e.Categories
		}
	}
	if next.LevHash != prev.LevHash && e.Leverage != nil {
		lv := *e.Leverage
		p.Leverage = &lv
	}
	if e.Impact != prev.Impact {
		imp := e.Impact
		p.Impact = &imp
	}
	if addF, delF := diffStringSlice(prev.Flags, e.Flags); len(addF) > 0 || len(delF) > 0 {
		p.FlagsAdd, p.FlagsDel = addF, delF
	}
	if addM, delM := diffStringSlice(prev.Members, e.Members); len(addM) > 0 || len(delM) > 0 {
		p.MembersAdd, p.MembersDel = addM, delM
		needRecount = true
	}
	if addC, delC := diffStringSlice(prev.Counters, e.Counters); len(addC) > 0 || len(delC) > 0 {
		p.CountersAdd, p.CountersDel = addC, delC
		needRecount = true
	}
	if !slices.Equal(prev.Situations, e.Situations) {
		p.SituationsSet = e.Situations
	}
	if e.First != prev.First {
		p.First = entry.StrPtr(e.First)
	}
	if e.Last != prev.Last {
		p.Last = entry.StrPtr(e.Last)
	}
	if e.Count != prev.Count {
		p.Count = entry.IntPtr(e.Count)
	}
	if needRecount {
		p.Recount = true
	}

	// Status & StatusAt handling: keep pure EvStatus transitions patchless (nil) whenever possible.
	if ev.Kind == entry.EvStatus && ev.To != "" && entry.Status(ev.To) == e.Status {
		wantStatusAt := prev.StatusAt
		if prev.Status != e.Status {
			wantStatusAt = ev.At
		}
		if e.StatusAt != wantStatusAt {
			p.StatusAt = entry.StrPtr(e.StatusAt)
		}
	} else {
		if e.Status != prev.Status {
			p.Status = entry.StatusPtr(e.Status)
		}
		if e.StatusAt != prev.StatusAt {
			p.StatusAt = entry.StrPtr(e.StatusAt)
		}
	}
	if e.Updated != ev.At {
		if e.Updated == prev.Updated {
			// Avoid writing KeepUpdated on pure status events unless other patch fields exist.
			if !p.IsEmpty() || ev.Kind != entry.EvStatus {
				p.KeepUpdated = true
			}
		} else if e.Updated != "" {
			p.Updated = e.Updated
		}
	}
	out.Patch = entry.MarshalPatch(p)
	return out, nil
}

func updateDigestFromPatch(tr *compactEntryDigest, ev *entry.Event, p *entry.EventPatch) {
	if p.Parent != nil {
		tr.Parent = *p.Parent
	}
	if p.MergedInto != nil {
		tr.MergedInto = *p.MergedInto
	}
	if p.ValidTo != nil {
		tr.ValidTo = compactIntern(*p.ValidTo)
	}
	if p.Deleted != nil {
		tr.Deleted = *p.Deleted
	}
	if p.Pinned != nil {
		tr.Pinned = *p.Pinned
	}
	if p.LedgerRef != nil {
		tr.LedgerRef = compactIntern(*p.LedgerRef)
	}
	if p.Clock != nil {
		tr.Clock = entry.ClockKind(compactIntern(string(*p.Clock)))
	}
	if p.Type != nil {
		tr.Type = compactIntern(*p.Type)
	}
	if p.Text != nil {
		tr.TextHash = hash16(*p.Text)
	}
	if p.Situation != nil {
		tr.SitHash = hash16(*p.Situation)
	}
	if p.Default != nil {
		tr.DefaultHash = hash16(*p.Default)
	}
	if ev.Kind == entry.EvStatus && ev.To != "" && p.Status == nil {
		tr.Status = entry.Status(compactIntern(ev.To))
		tr.StatusAt = compactIntern(ev.At)
	}
	if p.Status != nil {
		tr.Status = entry.Status(compactIntern(string(*p.Status)))
	}
	if p.StatusAt != nil {
		tr.StatusAt = compactIntern(*p.StatusAt)
	}
	if p.Updated != "" {
		tr.Updated = compactIntern(p.Updated)
	} else if !p.KeepUpdated && ev.At != "" {
		tr.Updated = compactIntern(ev.At)
	}
	// Any claims patch forces RestHash to diverge from the full entry's restFieldHash,
	// conservatively emitting a full entry snapshot during compaction so Claims are never dropped.
	if p.ClSet != nil || len(p.ClObs) > 0 || len(p.ClForget) > 0 {
		tr.RestHash = hashJSON16(p)
	}
	tr.Live = !tr.Deleted && tr.Status != entry.Retired && tr.MergedInto == "" && tr.ValidTo == ""
}

func compactEvents(dir string, dry, keepOrphanRuns bool) (*compactEventsReport, error) {
	rep := &compactEventsReport{
		StateDir:       dir,
		DryRun:         dry,
		KeepOrphanRuns: keepOrphanRuns,
	}
	eventsPath := filepath.Join(dir, "events.jsonl")
	existingSegs, err := (&store.Store{Dir: dir, Now: time.Now}).EventArchiveSegments()
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(eventsPath)
	hasActive := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if !hasActive && len(existingSegs) == 0 {
		rep.Verified = true
		return rep, nil
	}
	if hasActive {
		rep.OrigBytes += fi.Size()
	}
	for _, seg := range existingSegs {
		if sfi, serr := os.Stat(seg); serr == nil {
			rep.OrigBytes += sfi.Size()
		}
	}

	completedRuns, hasState, err := loadCompletedRunsStreaming(filepath.Join(dir, "state.json"))
	if err != nil {
		return nil, fmt.Errorf("read completed runs from state.json: %w", err)
	}

	ts := time.Now().UTC().Format("20060102T150405Z")
	var backupDir string
	if !dry {
		backupDir = filepath.Join(dir, "backups", "pre-v052-compact-"+ts)
		if err := os.MkdirAll(backupDir, 0o700); err != nil {
			return nil, fmt.Errorf("create backup dir: %w", err)
		}
		if err := backupEventsStreaming(eventsPath, hasActive, existingSegs, backupDir); err != nil {
			return nil, fmt.Errorf("pre-compaction backup: %w", err)
		}
		rep.BackupDir = backupDir
	}

	stagingDir := ""
	if !dry {
		stagingDir = filepath.Join(dir, ".compact-events-staging-"+ts)
		if err := os.MkdirAll(filepath.Join(stagingDir, "events-archive"), 0o700); err != nil {
			return nil, err
		}
		defer os.RemoveAll(stagingDir)
	}

	// Open lazy orphan archive writer (only created when orphan weekly events exist).
	var orphanFile *os.File
	var orphanBW *bufio.Writer
	var orphanGZ *gzip.Writer
	orphanPath := ""
	writeOrphan := func(rawLine []byte) error {
		if dry {
			return nil
		}
		if orphanFile == nil {
			orphanPath = filepath.Join(backupDir, "orphan-weekly-events.jsonl.gz")
			f, err := os.OpenFile(orphanPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			orphanFile = f
			orphanBW = bufio.NewWriterSize(f, 64*1024)
			gz, err := gzip.NewWriterLevel(orphanBW, gzip.BestSpeed)
			if err != nil {
				f.Close()
				return err
			}
			orphanGZ = gz
		}
		if _, err := orphanGZ.Write(rawLine); err != nil {
			return err
		}
		if len(rawLine) == 0 || rawLine[len(rawLine)-1] != '\n' {
			if _, err := orphanGZ.Write([]byte{'\n'}); err != nil {
				return err
			}
		}
		return nil
	}
	closeOrphan := func() error {
		if orphanFile == nil {
			return nil
		}
		err1 := orphanGZ.Close()
		err2 := orphanBW.Flush()
		err3 := orphanFile.Sync()
		err4 := orphanFile.Close()
		orphanFile = nil
		return errors.Join(err1, err2, err3, err4)
	}
	defer func() { _ = closeOrphan() }()

	type monthWriter struct {
		path  string
		f     *os.File
		bw    *bufio.Writer
		enc   *json.Encoder
		bytes int64
		lines int
	}
	months := map[string]*monthWriter{}
	closeMonths := func() error {
		var cerr error
		for _, mw := range months {
			if mw.f != nil {
				cerr = errors.Join(cerr, mw.bw.Flush(), mw.f.Close())
				mw.f = nil
			}
		}
		return cerr
	}
	defer func() { _ = closeMonths() }()

	getMonth := func(m string) (*monthWriter, error) {
		if m == "" {
			m = "0000-00"
		}
		if mw, ok := months[m]; ok {
			return mw, nil
		}
		mw := &monthWriter{}
		if !dry {
			mw.path = filepath.Join(stagingDir, "month-"+m+".jsonl")
			f, err := os.OpenFile(mw.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				return nil, err
			}
			mw.f = f
			mw.bw = bufio.NewWriterSize(f, 64*1024)
			mw.enc = json.NewEncoder(mw.bw)
			mw.enc.SetEscapeHTML(false)
		}
		months[m] = mw
		return mw, nil
	}

	tracker := map[string]*compactEntryDigest{}
	expectedUserEvents := 0
	expectedExportEvents := 0
	var lineBuf bytes.Buffer
	lineEnc := json.NewEncoder(&lineBuf)
	lineEnc.SetEscapeHTML(false)

	processReader := func(r io.Reader) error {
		br := bufio.NewReaderSize(r, 64*1024)
		for {
			line, err := store.ReadLineBounded(br, store.EventMaxLineBytes)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("read line %d: %w", rep.OrigLines+1, err)
			}
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			rep.OrigLines++
			var ev entry.Event
			if err := json.Unmarshal(trimmed, &ev); err != nil {
				return fmt.Errorf("parse line %d: %w", rep.OrigLines, err)
			}
			if !keepOrphanRuns && isOrphanWeeklyRun(ev.Run, completedRuns, hasState) {
				rep.OrphanLines++
				rep.OrphanBytes += int64(len(line))
				if err := writeOrphan(trimmed); err != nil {
					return fmt.Errorf("write orphan archive: %w", err)
				}
				continue
			}

			v2ev, err := convertEventToV2(&ev, tracker)
			if err != nil {
				return fmt.Errorf("convert line %d: %w", rep.OrigLines, err)
			}
			rep.ValidLines++
			if v2ev.Kind == entry.EvUser {
				expectedUserEvents++
			} else if v2ev.Kind == entry.EvExport {
				expectedExportEvents++
			}

			m := ""
			if len(v2ev.At) >= 7 && v2ev.At[4] == '-' {
				m = v2ev.At[:7]
			}
			mw, err := getMonth(m)
			if err != nil {
				return err
			}
			lineBuf.Reset()
			if err := lineEnc.Encode(v2ev); err != nil {
				return err
			}
			mw.lines++
			mw.bytes += int64(lineBuf.Len())
			if !dry {
				if _, err := mw.bw.Write(lineBuf.Bytes()); err != nil {
					return err
				}
			}
		}
	}

	for _, seg := range existingSegs {
		sf, err := os.Open(seg)
		if err != nil {
			return nil, err
		}
		gz, err := gzip.NewReader(sf)
		if err != nil {
			sf.Close()
			return nil, fmt.Errorf("open archive %s: %w", filepath.Base(seg), err)
		}
		perr := processReader(gz)
		_ = gz.Close()
		_ = sf.Close()
		if perr != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(seg), perr)
		}
	}
	if hasActive {
		in, err := os.Open(eventsPath)
		if err != nil {
			return nil, err
		}
		perr := processReader(in)
		cerr := in.Close()
		if perr != nil {
			return nil, perr
		}
		if cerr != nil {
			return nil, cerr
		}
	}
	if err := closeOrphan(); err != nil {
		return nil, err
	}
	if err := closeMonths(); err != nil {
		return nil, err
	}
	if orphanPath != "" {
		rep.OrphanArchive = orphanPath
	}

	if rep.ValidLines+rep.OrphanLines != rep.OrigLines {
		return nil, fmt.Errorf("line conservation failed: valid=%d orphan=%d orig=%d", rep.ValidLines, rep.OrphanLines, rep.OrigLines)
	}
	rep.EntriesTracked = len(tracker)

	monthKeys := make([]string, 0, len(months))
	for m := range months {
		monthKeys = append(monthKeys, m)
	}
	sort.Strings(monthKeys)

	if dry {
		// Estimate active vs archived layout in dry mode.
		for i, m := range monthKeys {
			mw := months[m]
			isLast := i == len(monthKeys)-1
			if !isLast {
				segs := int((mw.bytes + store.EventRotateBytes - 1) / store.EventRotateBytes)
				if segs == 0 && mw.lines > 0 {
					segs = 1
				}
				rep.ArchiveSegments += segs
			} else {
				if mw.bytes <= store.EventRotateBytes {
					rep.ActiveBytes = mw.bytes
					rep.ActiveLines = mw.lines
				} else {
					segs := int(mw.bytes / store.EventRotateBytes)
					rep.ArchiveSegments += segs
					rep.ActiveBytes = mw.bytes % store.EventRotateBytes
				}
			}
		}
		rep.Verified = true
		return rep, nil
	}

	// Stage final archive segments (<= 16 MiB raw per segment) and active events.jsonl (<= 16 MiB).
	stagedArchDir := filepath.Join(stagingDir, "events-archive")
	stagedActivePath := filepath.Join(stagingDir, "events.jsonl")

	for i, m := range monthKeys {
		mw := months[m]
		isLast := i == len(monthKeys)-1
		if !isLast {
			if err := archiveMonthInChunks(mw.path, stagedArchDir, store.EventRotateBytes, rep); err != nil {
				return nil, err
			}
			_ = os.Remove(mw.path)
			continue
		}
		// Active (latest) month: archive any leading 16 MiB chunks, keep final tail <= 16 MiB active.
		if mw.bytes <= store.EventRotateBytes {
			if err := os.Rename(mw.path, stagedActivePath); err != nil {
				return nil, err
			}
			rep.ActiveBytes = mw.bytes
			rep.ActiveLines = mw.lines
		} else {
			if err := splitActiveMonthTail(mw.path, stagedArchDir, stagedActivePath, store.EventRotateBytes, rep); err != nil {
				return nil, err
			}
			_ = os.Remove(mw.path)
		}
	}
	if len(monthKeys) == 0 {
		// All events were orphan weekly runs; write an empty active events.jsonl.
		if err := os.WriteFile(stagedActivePath, nil, 0o600); err != nil {
			return nil, err
		}
	}

	// Shrink Pass 1 tracker into a compact id -> [32]byte fingerprint map
	// and release all Pass 1 structures before Pass 2 streaming verification so the two never overlap in heap.
	wantFP := make(map[string][32]byte, len(tracker))
	for id, tr := range tracker {
		wantFP[id] = fingerprintVerifyState(tr.verifyState())
	}
	tracker = nil
	completedRuns = nil
	months = nil
	monthKeys = nil
	runtime.GC()
	debug.FreeOSMemory()

	// Mandatory verification gate: stream-replay the entire staged log (archives + active) into compact
	// per-entry verification projections (never materializing full *entry.Entry structs simultaneously).
	stagedStore := &store.Store{Dir: stagingDir, Now: time.Now}
	replayedLines := 0
	replayedUser := 0
	replayedExport := 0
	replayed := make(map[string]compactVerifyState, len(wantFP))
	err = stagedStore.StreamEvents(func(ev *entry.Event) error {
		idx := replayedLines
		replayedLines++
		if ev.V < entry.EventVersionV2 || len(ev.Data) != 0 {
			return fmt.Errorf("event %d (%s %s): not clean v2 (v=%d data=%d)", idx, ev.Kind, ev.Entry, ev.V, len(ev.Data))
		}
		if ev.Kind == entry.EvUser {
			replayedUser++
		} else if ev.Kind == entry.EvExport {
			replayedExport++
			return nil
		}
		if len(ev.Patch) == 0 {
			if ev.Kind == entry.EvStatus && ev.To != "" {
				if st, ok := replayed[ev.Entry]; ok {
					st.Status = entry.Status(compactIntern(ev.To))
					st.Live = !st.Deleted && st.Status != entry.Retired && st.MergedInto == "" && st.ValidTo == ""
					replayed[ev.Entry] = st
				}
			}
			return nil
		}
		var p entry.EventPatch
		if err := json.Unmarshal(ev.Patch, &p); err != nil {
			// Non-entry v2 user events (e.g. person_merge array payload) are not EventPatch objects; ignore cleanly.
			if ev.Kind == entry.EvUser {
				return nil
			}
			return fmt.Errorf("event %d (%s %s): %w", idx, ev.Kind, ev.Entry, err)
		}
		if p.Entry != nil {
			if p.Entry.ID != "" {
				replayed[p.Entry.ID] = verifyStateOfEntry(p.Entry)
			}
			return nil
		}
		if st, ok := replayed[ev.Entry]; ok {
			applyPatchToVerifyState(&st, ev, &p)
			replayed[ev.Entry] = st
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("verification replay failed: %w", err)
	}
	if replayedLines != rep.ValidLines {
		return nil, fmt.Errorf("verification line mismatch: replayed=%d want=%d", replayedLines, rep.ValidLines)
	}
	if replayedUser != expectedUserEvents || replayedExport != expectedExportEvents {
		return nil, fmt.Errorf("verification kind counts mismatch: user=%d/%d export=%d/%d",
			replayedUser, expectedUserEvents, replayedExport, expectedExportEvents)
	}
	rep.EntriesReplayed = len(replayed)
	if len(replayed) != len(wantFP) {
		return nil, fmt.Errorf("verification entry count mismatch: replayed=%d want=%d", len(replayed), len(wantFP))
	}
	for id, wantSum := range wantFP {
		got, ok := replayed[id]
		if !ok {
			return nil, fmt.Errorf("verification missing entry %s after replay", id)
		}
		if gotSum := fingerprintVerifyState(got); gotSum != wantSum {
			return nil, fmt.Errorf("verification state hash mismatch on %s: got=%s want=%s (status=%s del=%v merged=%s validTo=%s parent=%s)",
				id, hex.EncodeToString(gotSum[:8]), hex.EncodeToString(wantSum[:8]),
				got.Status, got.Deleted, got.MergedInto, got.ValidTo, got.Parent)
		}
	}
	replayed = nil
	wantFP = nil

	// Verification passed: atomically replace events-archive/ and swap active events.jsonl.
	destArchDir := filepath.Join(dir, "events-archive")
	oldArchDir := filepath.Join(dir, ".events-archive-old-"+ts)
	movedOldArch := false
	if _, err := os.Stat(destArchDir); err == nil {
		if err := os.Rename(destArchDir, oldArchDir); err != nil {
			return nil, fmt.Errorf("move previous events-archive aside: %w", err)
		}
		movedOldArch = true
	}
	if err := os.Rename(stagedArchDir, destArchDir); err != nil {
		if movedOldArch {
			_ = os.Rename(oldArchDir, destArchDir)
		}
		return nil, fmt.Errorf("install staged events-archive: %w", err)
	}
	_ = store.SyncDir(destArchDir)
	if f, err := os.OpenFile(stagedActivePath, os.O_RDWR, 0o600); err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
	if err := os.Rename(stagedActivePath, eventsPath); err != nil {
		return nil, err
	}
	if movedOldArch {
		_ = os.RemoveAll(oldArchDir)
	}
	_ = store.SyncDir(dir)

	rep.Verified = true
	memguard.Reclaim("compact")
	return rep, nil
}

func backupEventsStreaming(eventsPath string, hasActive bool, existingSegs []string, backupDir string) error {
	var sumLines []string
	if hasActive {
		in, err := os.Open(eventsPath)
		if err != nil {
			return err
		}
		defer in.Close()

		gzPath := filepath.Join(backupDir, "events.jsonl.v1.raw.gz")
		out, err := os.OpenFile(gzPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		gzHash := sha256.New()
		rawHash := sha256.New()
		bw := bufio.NewWriterSize(io.MultiWriter(out, gzHash), 64*1024)
		gz, err := gzip.NewWriterLevel(bw, gzip.BestSpeed)
		if err != nil {
			out.Close()
			return err
		}
		if _, err := io.Copy(io.MultiWriter(gz, rawHash), bufio.NewReaderSize(in, 64*1024)); err != nil {
			gz.Close()
			out.Close()
			return err
		}
		if err := gz.Close(); err != nil {
			out.Close()
			return err
		}
		if err := bw.Flush(); err != nil {
			out.Close()
			return err
		}
		if err := out.Sync(); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		sumLines = append(sumLines,
			fmt.Sprintf("%s  events.jsonl", hex.EncodeToString(rawHash.Sum(nil))),
			fmt.Sprintf("%s  events.jsonl.v1.raw.gz", hex.EncodeToString(gzHash.Sum(nil))),
		)
	}
	if len(existingSegs) > 0 {
		archBk := filepath.Join(backupDir, "events-archive")
		if err := os.MkdirAll(archBk, 0o700); err != nil {
			return err
		}
		for _, seg := range existingSegs {
			base := filepath.Base(seg)
			dst := filepath.Join(archBk, base)
			sum, err := copyCompactFileSHA256(seg, dst)
			if err != nil {
				return err
			}
			sumLines = append(sumLines, fmt.Sprintf("%s  events-archive/%s", sum, base))
		}
		_ = store.SyncDir(archBk)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "SHA256SUMS"), []byte(strings.Join(sumLines, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	_ = store.SyncDir(backupDir)
	return nil
}

func copyCompactFileSHA256(srcPath, dstPath string) (string, error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	bw := bufio.NewWriterSize(out, 64*1024)
	if _, err := io.Copy(io.MultiWriter(bw, h), bufio.NewReaderSize(in, 64*1024)); err != nil {
		out.Close()
		return "", err
	}
	if err := bw.Flush(); err != nil {
		out.Close()
		return "", err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func archiveMonthInChunks(monthPath, archDir string, chunkLimit int64, rep *compactEventsReport) error {
	fi, err := os.Stat(monthPath)
	if err != nil {
		return err
	}
	if fi.Size() <= chunkLimit {
		_, meta, err := store.WriteEventArchiveFromFile(archDir, monthPath)
		if err != nil {
			return err
		}
		rep.ArchiveSegments++
		rep.ArchiveGzBytes += meta.GzBytes
		return nil
	}
	in, err := os.Open(monthPath)
	if err != nil {
		return err
	}
	defer in.Close()
	br := bufio.NewReaderSize(in, 64*1024)

	flushChunk := func(tmpPath string) error {
		_, meta, err := store.WriteEventArchiveFromFile(archDir, tmpPath)
		_ = os.Remove(tmpPath)
		if err != nil {
			return err
		}
		rep.ArchiveSegments++
		rep.ArchiveGzBytes += meta.GzBytes
		return nil
	}

	var curFile *os.File
	var curBW *bufio.Writer
	var curPath string
	var curBytes int64
	openNext := func() error {
		tmp, err := os.CreateTemp(filepath.Dir(monthPath), ".chunk-*")
		if err != nil {
			return err
		}
		curFile = tmp
		curPath = tmp.Name()
		curBW = bufio.NewWriterSize(tmp, 64*1024)
		curBytes = 0
		return nil
	}
	if err := openNext(); err != nil {
		return err
	}
	for {
		line, err := store.ReadLineBounded(br, store.EventMaxLineBytes)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			curFile.Close()
			_ = os.Remove(curPath)
			return err
		}
		if curBytes > 0 && curBytes+int64(len(line)) > chunkLimit {
			if err := errors.Join(curBW.Flush(), curFile.Close()); err != nil {
				_ = os.Remove(curPath)
				return err
			}
			if err := flushChunk(curPath); err != nil {
				return err
			}
			if err := openNext(); err != nil {
				return err
			}
		}
		if _, err := curBW.Write(line); err != nil {
			curFile.Close()
			_ = os.Remove(curPath)
			return err
		}
		curBytes += int64(len(line))
	}
	if err := errors.Join(curBW.Flush(), curFile.Close()); err != nil {
		_ = os.Remove(curPath)
		return err
	}
	if curBytes > 0 {
		return flushChunk(curPath)
	}
	_ = os.Remove(curPath)
	return nil
}

func splitActiveMonthTail(monthPath, archDir, activeDest string, chunkLimit int64, rep *compactEventsReport) error {
	in, err := os.Open(monthPath)
	if err != nil {
		return err
	}
	defer in.Close()
	br := bufio.NewReaderSize(in, 64*1024)

	type chunkInfo struct {
		path  string
		bytes int64
		lines int
	}
	var chunks []chunkInfo
	var curFile *os.File
	var curBW *bufio.Writer
	var cur chunkInfo
	openNext := func() error {
		tmp, err := os.CreateTemp(filepath.Dir(monthPath), ".active-chunk-*")
		if err != nil {
			return err
		}
		curFile = tmp
		cur = chunkInfo{path: tmp.Name()}
		curBW = bufio.NewWriterSize(tmp, 64*1024)
		return nil
	}
	if err := openNext(); err != nil {
		return err
	}
	for {
		line, err := store.ReadLineBounded(br, store.EventMaxLineBytes)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			curFile.Close()
			_ = os.Remove(cur.path)
			return err
		}
		if cur.bytes > 0 && cur.bytes+int64(len(line)) > chunkLimit {
			if err := errors.Join(curBW.Flush(), curFile.Close()); err != nil {
				return err
			}
			chunks = append(chunks, cur)
			if err := openNext(); err != nil {
				return err
			}
		}
		if _, err := curBW.Write(line); err != nil {
			curFile.Close()
			return err
		}
		cur.bytes += int64(len(line))
		cur.lines++
	}
	if err := errors.Join(curBW.Flush(), curFile.Close()); err != nil {
		return err
	}
	if cur.bytes > 0 {
		chunks = append(chunks, cur)
	} else {
		_ = os.Remove(cur.path)
	}
	if len(chunks) == 0 {
		return os.WriteFile(activeDest, nil, 0o600)
	}
	// Archive all chunks except the final <= 16 MiB tail chunk.
	for i := 0; i < len(chunks)-1; i++ {
		_, meta, err := store.WriteEventArchiveFromFile(archDir, chunks[i].path)
		_ = os.Remove(chunks[i].path)
		if err != nil {
			return err
		}
		rep.ArchiveSegments++
		rep.ArchiveGzBytes += meta.GzBytes
	}
	tail := chunks[len(chunks)-1]
	if err := os.Rename(tail.path, activeDest); err != nil {
		return err
	}
	rep.ActiveBytes = tail.bytes
	rep.ActiveLines = tail.lines
	return nil
}

// ---- compact-state (true token-streaming, zero store.Open) ----

type entryFP struct {
	id  string
	sum [32]byte
}

type compactJSONWriter struct {
	bw  *bufio.Writer
	buf bytes.Buffer
	enc *json.Encoder
}

func newCompactJSONWriter(bw *bufio.Writer) *compactJSONWriter {
	cw := &compactJSONWriter{bw: bw}
	cw.buf.Grow(4096)
	cw.enc = json.NewEncoder(&cw.buf)
	cw.enc.SetEscapeHTML(false)
	return cw
}

func (cw *compactJSONWriter) resetBuf() {
	if cw.buf.Cap() > 256*1024 {
		cw.buf = bytes.Buffer{}
		cw.buf.Grow(4096)
		cw.enc = json.NewEncoder(&cw.buf)
		cw.enc.SetEscapeHTML(false)
	} else {
		cw.buf.Reset()
	}
}

func (cw *compactJSONWriter) encodeBytes(v any) ([]byte, error) {
	cw.resetBuf()
	if err := cw.enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(cw.buf.Bytes(), []byte{'\n'}), nil
}

func (cw *compactJSONWriter) writeValue(v any) error {
	b, err := cw.encodeBytes(v)
	if err != nil {
		return err
	}
	_, err = cw.bw.Write(b)
	return err
}

func (cw *compactJSONWriter) writeString(s string) error {
	clean := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == '"' || c == '\\' || c >= 0x80 {
			clean = false
			break
		}
	}
	if clean {
		if err := cw.bw.WriteByte('"'); err != nil {
			return err
		}
		if _, err := cw.bw.WriteString(s); err != nil {
			return err
		}
		return cw.bw.WriteByte('"')
	}
	return cw.writeValue(s)
}

func (cw *compactJSONWriter) hashValue(v any) ([32]byte, error) {
	b, err := cw.encodeBytes(v)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(b), nil
}

func writeJSONScalarToken(cw *compactJSONWriter, tok json.Token) error {
	switch v := tok.(type) {
	case nil:
		_, err := cw.bw.WriteString("null")
		return err
	case bool:
		if v {
			_, err := cw.bw.WriteString("true")
			return err
		}
		_, err := cw.bw.WriteString("false")
		return err
	case json.Number:
		_, err := cw.bw.WriteString(string(v))
		return err
	case float64:
		_, err := cw.bw.WriteString(strconv.FormatFloat(v, 'g', -1, 64))
		return err
	case string:
		return cw.writeString(v)
	default:
		return fmt.Errorf("unexpected JSON token %T", tok)
	}
}

// streamCopyJSONValue copies one complete JSON value from dec to cw in O(depth) memory.
// Caller must configure dec.UseNumber() so numeric literals are preserved verbatim.
func streamCopyJSONValue(dec *json.Decoder, cw *compactJSONWriter) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return writeJSONScalarToken(cw, tok)
	}
	if d != '{' && d != '[' {
		return fmt.Errorf("unexpected JSON delimiter %q", d)
	}
	if err := cw.bw.WriteByte(byte(d)); err != nil {
		return err
	}
	type copyFrame struct {
		delim   json.Delim
		count   int
		wantVal bool
	}
	stack := make([]copyFrame, 1, 16)
	stack[0] = copyFrame{delim: d}

	for len(stack) > 0 {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		if dd, isDelim := t.(json.Delim); isDelim && (dd == '}' || dd == ']') {
			top := stack[len(stack)-1]
			if (top.delim == '{' && dd != '}') || (top.delim == '[' && dd != ']') {
				return errors.New("mismatched JSON delimiter")
			}
			if err := cw.bw.WriteByte(byte(dd)); err != nil {
				return err
			}
			stack = stack[:len(stack)-1]
			if len(stack) > 0 && stack[len(stack)-1].delim == '{' && stack[len(stack)-1].wantVal {
				stack[len(stack)-1].wantVal = false
			}
			continue
		}
		top := &stack[len(stack)-1]
		if top.delim == '{' {
			if !top.wantVal {
				key, ok := t.(string)
				if !ok {
					return fmt.Errorf("expected object key string, got %T", t)
				}
				if top.count > 0 {
					if err := cw.bw.WriteByte(','); err != nil {
						return err
					}
				}
				if err := cw.writeString(key); err != nil {
					return err
				}
				if err := cw.bw.WriteByte(':'); err != nil {
					return err
				}
				top.count++
				top.wantVal = true
				continue
			}
			if dd, isDelim := t.(json.Delim); isDelim {
				if dd != '{' && dd != '[' {
					return fmt.Errorf("unexpected JSON delimiter %q", dd)
				}
				if err := cw.bw.WriteByte(byte(dd)); err != nil {
					return err
				}
				stack = append(stack, copyFrame{delim: dd})
				continue
			}
			if err := writeJSONScalarToken(cw, t); err != nil {
				return err
			}
			top.wantVal = false
			continue
		}
		// Array frame.
		if top.count > 0 {
			if err := cw.bw.WriteByte(','); err != nil {
				return err
			}
		}
		top.count++
		if dd, isDelim := t.(json.Delim); isDelim {
			if dd != '{' && dd != '[' {
				return fmt.Errorf("unexpected JSON delimiter %q", dd)
			}
			if err := cw.bw.WriteByte(byte(dd)); err != nil {
				return err
			}
			stack = append(stack, copyFrame{delim: dd})
			continue
		}
		if err := writeJSONScalarToken(cw, t); err != nil {
			return err
		}
	}
	return nil
}

// plainJSONLAppender streams newly archived records into an atomic temp file prefixed with any existing lines.
type plainJSONLAppender struct {
	dest    string
	tmpPath string
	f       *os.File
	bw      *bufio.Writer
	cw      *compactJSONWriter
}

func (a *plainJSONLAppender) ensureOpen() error {
	if a.f != nil {
		return nil
	}
	dir := filepath.Dir(a.dest)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-jsonl-*")
	if err != nil {
		return err
	}
	a.f = tmp
	a.tmpPath = tmp.Name()
	a.bw = bufio.NewWriterSize(tmp, 64*1024)
	a.cw = newCompactJSONWriter(a.bw)

	// Copy any existing lines verbatim in O(1) RAM.
	if in, err := os.Open(a.dest); err == nil {
		br := bufio.NewReaderSize(in, 64*1024)
		for {
			line, rerr := store.ReadLineBounded(br, store.EventMaxLineBytes)
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				in.Close()
				a.Abort()
				return rerr
			}
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			if _, werr := a.bw.Write(trimmed); werr != nil {
				in.Close()
				a.Abort()
				return werr
			}
			if werr := a.bw.WriteByte('\n'); werr != nil {
				in.Close()
				a.Abort()
				return werr
			}
		}
		_ = in.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		a.Abort()
		return err
	}
	return nil
}

func (a *plainJSONLAppender) Write(v any) error {
	if err := a.ensureOpen(); err != nil {
		return err
	}
	if err := a.cw.writeValue(v); err != nil {
		return err
	}
	return a.bw.WriteByte('\n')
}

func (a *plainJSONLAppender) Close() error {
	if a.f == nil {
		return nil
	}
	err := errors.Join(a.bw.Flush(), a.f.Sync(), a.f.Close())
	a.f = nil
	if err != nil {
		_ = os.Remove(a.tmpPath)
		return err
	}
	if err := os.Rename(a.tmpPath, a.dest); err != nil {
		_ = os.Remove(a.tmpPath)
		return err
	}
	_ = store.SyncDir(filepath.Dir(a.dest))
	return nil
}

func (a *plainJSONLAppender) Abort() {
	if a.f != nil {
		_ = a.f.Close()
		a.f = nil
	}
	if a.tmpPath != "" {
		_ = os.Remove(a.tmpPath)
		a.tmpPath = ""
	}
}

// singleGzipAppender streams newly archived records into an atomic gzipped JSONL temp file, preserving existing lines.
type singleGzipAppender struct {
	dest    string
	tmpPath string
	f       *os.File
	bw      *bufio.Writer
	gz      *gzip.Writer
	buf     bytes.Buffer
	enc     *json.Encoder
}

func openSingleGzipAppender(dest string) (*singleGzipAppender, error) {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*.jsonl.gz")
	if err != nil {
		return nil, err
	}
	bw := bufio.NewWriterSize(tmp, 64*1024)
	gz, err := gzip.NewWriterLevel(bw, gzip.BestSpeed)
	if err != nil {
		tmp.Close()
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	a := &singleGzipAppender{
		dest:    dest,
		tmpPath: tmp.Name(),
		f:       tmp,
		bw:      bw,
		gz:      gz,
	}
	a.buf.Grow(4096)
	a.enc = json.NewEncoder(&a.buf)
	a.enc.SetEscapeHTML(false)

	// Copy any existing gzipped lines verbatim in O(1) RAM.
	if in, err := os.Open(dest); err == nil {
		if gzr, gerr := gzip.NewReader(in); gerr == nil {
			br := bufio.NewReaderSize(gzr, 64*1024)
			for {
				line, rerr := store.ReadLineBounded(br, store.EventMaxLineBytes)
				if errors.Is(rerr, io.EOF) {
					break
				}
				if rerr != nil {
					_ = gzr.Close()
					_ = in.Close()
					a.Abort()
					return nil, rerr
				}
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) == 0 {
					continue
				}
				if _, werr := a.gz.Write(trimmed); werr != nil {
					_ = gzr.Close()
					_ = in.Close()
					a.Abort()
					return nil, werr
				}
				if _, werr := a.gz.Write([]byte{'\n'}); werr != nil {
					_ = gzr.Close()
					_ = in.Close()
					a.Abort()
					return nil, werr
				}
			}
			_ = gzr.Close()
		} else {
			_ = in.Close()
			a.Abort()
			return nil, gerr
		}
		_ = in.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		a.Abort()
		return nil, err
	}
	return a, nil
}

func (a *singleGzipAppender) Write(v any) error {
	if a.buf.Cap() > 256*1024 {
		a.buf = bytes.Buffer{}
		a.buf.Grow(4096)
		a.enc = json.NewEncoder(&a.buf)
		a.enc.SetEscapeHTML(false)
	} else {
		a.buf.Reset()
	}
	if err := a.enc.Encode(v); err != nil {
		return err
	}
	_, err := a.gz.Write(a.buf.Bytes())
	return err
}

func (a *singleGzipAppender) Close() error {
	if a.f == nil {
		return nil
	}
	err := errors.Join(a.gz.Close(), a.bw.Flush(), a.f.Sync(), a.f.Close())
	a.f = nil
	if err != nil {
		_ = os.Remove(a.tmpPath)
		return err
	}
	if err := os.Rename(a.tmpPath, a.dest); err != nil {
		_ = os.Remove(a.tmpPath)
		return err
	}
	_ = store.SyncDir(filepath.Dir(a.dest))
	return nil
}

func (a *singleGzipAppender) Abort() {
	if a.gz != nil {
		_ = a.gz.Close()
		a.gz = nil
	}
	if a.f != nil {
		_ = a.f.Close()
		a.f = nil
	}
	if a.tmpPath != "" {
		_ = os.Remove(a.tmpPath)
		a.tmpPath = ""
	}
}

// monthGzipAppenderSet manages monthly gzip archive writers for a single domain, closing all writers
// immediately once that top-level key finishes so gzip buffers never accumulate across domains.
type monthGzipAppenderSet struct {
	archDir string
	prefix  string
	writers map[string]*singleGzipAppender
}

func newMonthGzipAppenderSet(archDir, prefix string) *monthGzipAppenderSet {
	return &monthGzipAppenderSet{archDir: archDir, prefix: prefix, writers: map[string]*singleGzipAppender{}}
}

func (s *monthGzipAppenderSet) Write(month string, v any) error {
	w, ok := s.writers[month]
	if !ok {
		dest := filepath.Join(s.archDir, s.prefix+"-"+month+".jsonl.gz")
		var err error
		w, err = openSingleGzipAppender(dest)
		if err != nil {
			return err
		}
		s.writers[month] = w
	}
	return w.Write(v)
}

func (s *monthGzipAppenderSet) CloseAll() error {
	var cerr error
	for m, w := range s.writers {
		cerr = errors.Join(cerr, w.Close())
		delete(s.writers, m)
	}
	return cerr
}

func (s *monthGzipAppenderSet) AbortAll() {
	for m, w := range s.writers {
		w.Abort()
		delete(s.writers, m)
	}
}

// atomicJSONLFile stages a replacement plain JSONL file (done-index.jsonl or quotes-v3.jsonl).
type atomicJSONLFile struct {
	dir     string
	prefix  string
	tmpPath string
	f       *os.File
	bw      *bufio.Writer
	cw      *compactJSONWriter
	closed  bool
}

func (a *atomicJSONLFile) ensureOpen() error {
	if a.f != nil {
		return nil
	}
	pat := a.prefix
	if pat == "" {
		pat = ".done-index-tmp-*"
	}
	tmp, err := os.CreateTemp(a.dir, pat)
	if err != nil {
		return err
	}
	a.f = tmp
	a.tmpPath = tmp.Name()
	a.bw = bufio.NewWriterSize(tmp, 64*1024)
	a.cw = newCompactJSONWriter(a.bw)
	return nil
}

func (a *atomicJSONLFile) Write(v any) error {
	if err := a.ensureOpen(); err != nil {
		return err
	}
	if err := a.cw.writeValue(v); err != nil {
		return err
	}
	return a.bw.WriteByte('\n')
}

func (a *atomicJSONLFile) WriteRawLine(line []byte) error {
	if err := a.ensureOpen(); err != nil {
		return err
	}
	if _, err := a.bw.Write(line); err != nil {
		return err
	}
	return a.bw.WriteByte('\n')
}

func (a *atomicJSONLFile) Finalize() error {
	if a.closed {
		return nil
	}
	if err := a.ensureOpen(); err != nil {
		return err
	}
	err := errors.Join(a.bw.Flush(), a.f.Sync(), a.f.Close())
	a.f = nil
	a.closed = true
	if err != nil {
		_ = os.Remove(a.tmpPath)
		a.tmpPath = ""
	}
	return err
}

func (a *atomicJSONLFile) Install(dest string) error {
	if a.tmpPath == "" {
		return nil
	}
	if err := os.Rename(a.tmpPath, dest); err != nil {
		return err
	}
	a.tmpPath = ""
	return nil
}

func (a *atomicJSONLFile) Abort() {
	if a.f != nil {
		_ = a.f.Close()
		a.f = nil
	}
	if a.tmpPath != "" {
		_ = os.Remove(a.tmpPath)
		a.tmpPath = ""
	}
}

// atomicJSONObjectFile stages a replacement JSON object file (items-v3.json).
type atomicJSONObjectFile struct {
	dir     string
	tmpPath string
	f       *os.File
	bw      *bufio.Writer
	cw      *compactJSONWriter
	count   int
	closed  bool
}

func (a *atomicJSONObjectFile) ensureOpen() error {
	if a.f != nil {
		return nil
	}
	tmp, err := os.CreateTemp(a.dir, ".items-v3-tmp-*")
	if err != nil {
		return err
	}
	a.f = tmp
	a.tmpPath = tmp.Name()
	a.bw = bufio.NewWriterSize(tmp, 64*1024)
	a.cw = newCompactJSONWriter(a.bw)
	if err := a.bw.WriteByte('{'); err != nil {
		a.Abort()
		return err
	}
	return nil
}

func (a *atomicJSONObjectFile) WriteKV(k string, v any) error {
	if err := a.ensureOpen(); err != nil {
		return err
	}
	if a.count > 0 {
		if err := a.bw.WriteByte(','); err != nil {
			return err
		}
	}
	if err := a.cw.writeString(k); err != nil {
		return err
	}
	if err := a.bw.WriteByte(':'); err != nil {
		return err
	}
	if err := a.cw.writeValue(v); err != nil {
		return err
	}
	a.count++
	return nil
}

func (a *atomicJSONObjectFile) Finalize() error {
	if a.closed {
		return nil
	}
	if err := a.ensureOpen(); err != nil {
		return err
	}
	_, werr := a.bw.WriteString("}\n")
	err := errors.Join(werr, a.bw.Flush(), a.f.Sync(), a.f.Close())
	a.f = nil
	a.closed = true
	if err != nil {
		_ = os.Remove(a.tmpPath)
		a.tmpPath = ""
	}
	return err
}

func (a *atomicJSONObjectFile) Install(dest string) error {
	if a.tmpPath == "" {
		return nil
	}
	if err := os.Rename(a.tmpPath, dest); err != nil {
		return err
	}
	a.tmpPath = ""
	return nil
}

func (a *atomicJSONObjectFile) Abort() {
	if a.f != nil {
		_ = a.f.Close()
		a.f = nil
	}
	if a.tmpPath != "" {
		_ = os.Remove(a.tmpPath)
		a.tmpPath = ""
	}
}

func writeAtomicBytes(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	_ = store.SyncDir(dir)
	return nil
}

func writeGzipAtomicBytes(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*.gz")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, 64*1024)
	gz, err := gzip.NewWriterLevel(bw, gzip.BestSpeed)
	if err != nil {
		tmp.Close()
		return err
	}
	if _, err := gz.Write(data); err != nil {
		gz.Close()
		tmp.Close()
		return err
	}
	if err := errors.Join(gz.Close(), bw.Flush(), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	_ = store.SyncDir(dir)
	return nil
}

func compactAddDaysStr(day string, delta int) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, delta).Format("2006-01-02")
}

func compactMonthOfDay(day string) string {
	if len(day) >= 7 && day[4] == '-' {
		return day[:7]
	}
	return "unknown"
}

func compactFirstDay(fields ...string) string {
	for _, s := range fields {
		if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
			return s[:10]
		}
	}
	return ""
}

func compactIsMarkedWrong(verdicts []entry.Verdict) bool {
	if len(verdicts) == 0 {
		return false
	}
	return verdicts[len(verdicts)-1].Mark == "wrong"
}

func compactProposalHot(p *store.Proposal) bool {
	return p.Status == "pending" || p.Status == "later" || p.Status == "blocked" || p.Status == "held" ||
		(p.Status == "auto" && !p.Acked)
}

func compactItemCold(it *store.Item, itemColdCut string) bool {
	switch it.Status {
	case "merged", "rejected", "superseded", "stale":
		return it.LastSeen != "" && it.LastSeen < itemColdCut && !it.Pinned
	default:
		return false
	}
}

// scanStateMetaStreaming performs a lightweight O(1)-memory token scan of state.json to determine
// asOf (max active_days), total run count, and whether entries exist before Pass 2/3.
func scanStateMetaStreaming(statePath string) (asOf string, runsTotal int, hasEntries bool, err error) {
	f, err := os.Open(statePath)
	if err != nil {
		return "", 0, false, err
	}
	defer f.Close()

	dec := json.NewDecoder(bufio.NewReaderSize(f, 64*1024))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return "", 0, false, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return "", 0, false, errors.New("state.json is not a JSON object")
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return "", 0, false, err
		}
		key, _ := keyTok.(string)
		switch key {
		case "active_days":
			var days []string
			if err := dec.Decode(&days); err != nil {
				return "", 0, false, err
			}
			for _, d := range days {
				if d > asOf {
					asOf = d
				}
			}
		case "runs":
			t, err := dec.Token()
			if err != nil {
				return "", 0, false, err
			}
			if t == nil {
				continue
			}
			if d, ok := t.(json.Delim); !ok || d != '[' {
				return "", 0, false, errors.New("state.json runs is not an array")
			}
			for dec.More() {
				if err := skipJSONValue(dec); err != nil {
					return "", 0, false, err
				}
				runsTotal++
			}
			if _, err := dec.Token(); err != nil {
				return "", 0, false, err
			}
		case "entries":
			t, err := dec.Token()
			if err != nil {
				return "", 0, false, err
			}
			if t == nil {
				continue
			}
			if d, ok := t.(json.Delim); !ok || d != '{' {
				return "", 0, false, errors.New("state.json entries is not an object")
			}
			for dec.More() {
				if _, err := dec.Token(); err != nil {
					return "", 0, false, err
				}
				hasEntries = true
				if err := skipJSONValue(dec); err != nil {
					return "", 0, false, err
				}
			}
			if _, err := dec.Token(); err != nil {
				return "", 0, false, err
			}
		default:
			if err := skipJSONValue(dec); err != nil {
				return "", 0, false, err
			}
		}
	}
	if asOf == "" {
		asOf = time.Now().UTC().Format("2006-01-02")
	}
	return asOf, runsTotal, hasEntries, nil
}

// collectReferencedEntryIDsStreaming scans only the "entries" object using a minimal ref stub
// to find every Parent/Member/Counter ID referenced by hot root entries (Live, Deleted, or marked-wrong)
// without materializing full entries.
func collectReferencedEntryIDsStreaming(statePath string) (map[string]struct{}, error) {
	f, err := os.Open(statePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	dec := json.NewDecoder(bufio.NewReaderSize(f, 64*1024))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("state.json is not a JSON object")
	}

	type entryRefStub struct {
		Status     entry.Status    `json:"status"`
		Deleted    bool            `json:"deleted"`
		MergedInto string          `json:"merged_into"`
		ValidTo    string          `json:"valid_to"`
		Parent     string          `json:"parent"`
		Members    []string        `json:"members"`
		Counters   []string        `json:"counters"`
		Verdicts   []entry.Verdict `json:"verdicts"`
	}

	referenced := map[string]struct{}{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := keyTok.(string)
		if key != "entries" {
			if err := skipJSONValue(dec); err != nil {
				return nil, err
			}
			continue
		}
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if t == nil {
			return referenced, nil
		}
		if d, ok := t.(json.Delim); !ok || d != '{' {
			return nil, errors.New("state.json entries is not an object")
		}
		for dec.More() {
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			var stub entryRefStub
			if err := dec.Decode(&stub); err != nil {
				return nil, err
			}
			live := !stub.Deleted && stub.Status != entry.Retired && stub.MergedInto == "" && stub.ValidTo == ""
			if live || stub.Deleted || compactIsMarkedWrong(stub.Verdicts) {
				if stub.Parent != "" {
					referenced[stub.Parent] = struct{}{}
				}
				for _, mid := range stub.Members {
					referenced[mid] = struct{}{}
				}
				for _, cid := range stub.Counters {
					referenced[cid] = struct{}{}
				}
			}
		}
		return referenced, nil
	}
	return referenced, nil
}

// canonicalizeEntryQuotesForHash returns an Entry view with any externalized QuoteRef restored inline
// from qs and QuoteRef cleared, so SHA-256 verification proves 100% lossless quote preservation.
func canonicalizeEntryQuotesForHash(e *entry.Entry, qs *store.QuoteSidecar) (*entry.Entry, error) {
	if e == nil || len(e.Evidence) == 0 {
		return e, nil
	}
	needsResolve := false
	for i := range e.Evidence {
		if e.Evidence[i].QuoteRef != "" {
			needsResolve = true
			break
		}
	}
	if !needsResolve {
		return e, nil
	}
	cp := *e
	cp.Evidence = slices.Clone(e.Evidence)
	for i := range cp.Evidence {
		ref := cp.Evidence[i].QuoteRef
		if ref == "" {
			continue
		}
		if cp.Evidence[i].Quote == "" {
			if qs == nil {
				return nil, fmt.Errorf("entry %s has externalized quote_ref %q but quotes-v3.jsonl is absent", e.ID, ref)
			}
			q, ok, err := qs.Lookup(ref)
			if err != nil {
				return nil, fmt.Errorf("lookup quote_ref %q for entry %s: %w", ref, e.ID, err)
			}
			if !ok {
				return nil, fmt.Errorf("missing quote_ref %q in quotes-v3.jsonl for entry %s", ref, e.ID)
			}
			cp.Evidence[i].Quote = q
		}
		cp.Evidence[i].QuoteRef = ""
	}
	return &cp, nil
}

// verifyCompactedStateStreaming streams a compacted state.json to collect Live Entry SHA-256 fingerprints
// (with externalized quotes restored from qs) and run header count in O(live entries * 48 B) memory.
func verifyCompactedStateStreaming(path string, qs *store.QuoteSidecar) ([]entryFP, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()

	dec := json.NewDecoder(bufio.NewReaderSize(f, 64*1024))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, 0, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, 0, errors.New("compacted state.json is not a JSON object")
	}

	hasher := newCompactJSONWriter(nil)
	var fps []entryFP
	runsCount := 0

	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, 0, err
		}
		key, _ := keyTok.(string)
		switch key {
		case "entries":
			t, err := dec.Token()
			if err != nil {
				return nil, 0, err
			}
			if t == nil {
				continue
			}
			if d, ok := t.(json.Delim); !ok || d != '{' {
				return nil, 0, errors.New("compacted entries is not an object")
			}
			for dec.More() {
				idTok, err := dec.Token()
				if err != nil {
					return nil, 0, err
				}
				id, _ := idTok.(string)
				var e *entry.Entry
				if err := dec.Decode(&e); err != nil {
					return nil, 0, err
				}
				if e != nil && e.Live() {
					canon, cerr := canonicalizeEntryQuotesForHash(e, qs)
					if cerr != nil {
						return nil, 0, cerr
					}
					sum, err := hasher.hashValue(canon)
					if err != nil {
						return nil, 0, err
					}
					fps = append(fps, entryFP{id: id, sum: sum})
				}
			}
			if _, err := dec.Token(); err != nil {
				return nil, 0, err
			}
		case "runs":
			t, err := dec.Token()
			if err != nil {
				return nil, 0, err
			}
			if t == nil {
				continue
			}
			if d, ok := t.(json.Delim); !ok || d != '[' {
				return nil, 0, errors.New("compacted runs is not an array")
			}
			for dec.More() {
				if err := skipJSONValue(dec); err != nil {
					return nil, 0, err
				}
				runsCount++
			}
			if _, err := dec.Token(); err != nil {
				return nil, 0, err
			}
		default:
			if err := skipJSONValue(dec); err != nil {
				return nil, 0, err
			}
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, 0, err
	}
	return fps, runsCount, nil
}

func compactState(dir string, dry bool) (*compactStateCLIReport, error) {
	rep := &compactStateCLIReport{
		StateDir: dir,
		DryRun:   dry,
	}
	statePath := filepath.Join(dir, "state.json")
	fi, err := os.Stat(statePath)
	if err != nil {
		return nil, fmt.Errorf("stat state.json: %w", err)
	}
	rep.OrigBytes = fi.Size()

	if !dry {
		ts := time.Now().UTC().Format("20060102T150405Z")
		backupDir := filepath.Join(dir, "backups", "pre-v052-compact-state-"+ts)
		if err := os.MkdirAll(backupDir, 0o700); err != nil {
			return nil, fmt.Errorf("create backup dir: %w", err)
		}
		if err := backupFileWithChecksum(statePath, filepath.Join(backupDir, "state.json"), filepath.Join(backupDir, "SHA256SUMS")); err != nil {
			return nil, fmt.Errorf("pre-compaction state backup: %w", err)
		}
		rep.BackupDir = backupDir
	}

	// Pass 1: lightweight metadata scan (asOf, total runs, hasEntries) in O(1) memory.
	asOf, runsTotal, hasEntries, err := scanStateMetaStreaming(statePath)
	if err != nil {
		return nil, fmt.Errorf("scan state metadata: %w", err)
	}
	rep.RunsBefore = runsTotal

	digestCut := compactAddDaysStr(asOf, -store.HotDigestsDays)
	rejCut := compactAddDaysStr(asOf, -store.HotRejectionsDays)
	digSkipCut := compactAddDaysStr(asOf, -store.HotDigsSkipDays)
	doneShownCut := compactAddDaysStr(asOf, -store.HotDoneShownDays)
	doneArchCut := compactAddDaysStr(asOf, -store.HotDoneIndexDays)
	propCut := compactAddDaysStr(asOf, -store.HotProposalsDecidedDays)
	itemColdCut := compactAddDaysStr(asOf, -store.HotInactiveItemDays)
	inlineRunsFrom := max(0, runsTotal-store.HotRunReportsKeep)

	// Pass 2: collect entry IDs referenced by hot entries (IDs only, not full entry payloads).
	var referenced map[string]struct{}
	if hasEntries {
		referenced, err = collectReferencedEntryIDsStreaming(statePath)
		if err != nil {
			return nil, fmt.Errorf("collect referenced entry ids: %w", err)
		}
	}

	tierRep := &store.CompactStateReport{
		AsOf:   asOf,
		DryRun: dry,
	}
	rep.Tiering = tierRep

	archDir := filepath.Join(dir, "archive")
	runReportsDir := filepath.Join(archDir, "run-reports")
	doneIndexPath := filepath.Join(dir, "done-index.jsonl")
	itemsSidecarPath := filepath.Join(dir, "items-v3.json")
	quotesSidecarPath := filepath.Join(dir, "quotes-v3.jsonl")
	legacyBackupPath := filepath.Join(dir, "backups", "legacy-memory-v3.json.gz")

	_, doneStatErr := os.Stat(doneIndexPath)
	doneExisted := doneStatErr == nil
	_, itemsStatErr := os.Stat(itemsSidecarPath)
	itemsExisted := itemsStatErr == nil
	_, quotesStatErr := os.Stat(quotesSidecarPath)
	quotesExisted := quotesStatErr == nil
	var existingQuotes *store.QuoteSidecar
	if quotesExisted {
		existingQuotes = store.NewQuoteSidecar(quotesSidecarPath)
	}

	var tmpStateFile *os.File
	var tmpStatePath string
	var outBW *bufio.Writer
	var outCW *compactJSONWriter
	var wroteTopField bool

	doneStage := &atomicJSONLFile{dir: dir}
	itemsStage := &atomicJSONObjectFile{dir: dir}
	quotesStage := &atomicJSONLFile{dir: dir, prefix: ".tmp-quotes-*"}
	defer func() {
		if tmpStateFile != nil {
			_ = tmpStateFile.Close()
		}
		if tmpStatePath != "" {
			_ = os.Remove(tmpStatePath)
		}
		doneStage.Abort()
		itemsStage.Abort()
		quotesStage.Abort()
	}()

	if !dry {
		if err := os.MkdirAll(archDir, 0o700); err != nil {
			return nil, err
		}
		tmpStateFile, err = os.CreateTemp(dir, ".state-compact-*")
		if err != nil {
			return nil, err
		}
		tmpStatePath = tmpStateFile.Name()
		outBW = bufio.NewWriterSize(tmpStateFile, 64*1024)
		outCW = newCompactJSONWriter(outBW)
		if err := outBW.WriteByte('{'); err != nil {
			return nil, err
		}
	}

	writeTopKey := func(k string) error {
		if wroteTopField {
			if err := outBW.WriteByte(','); err != nil {
				return err
			}
		}
		wroteTopField = true
		if err := outCW.writeString(k); err != nil {
			return err
		}
		return outBW.WriteByte(':')
	}

	// Pass 3: single-pass top-level streaming compaction of state.json.
	inFile, err := os.Open(statePath)
	if err != nil {
		return nil, err
	}
	defer inFile.Close()

	dec := json.NewDecoder(bufio.NewReaderSize(inFile, 64*1024))
	dec.UseNumber()
	openTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := openTok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("state.json is not a JSON object")
	}

	hasher := newCompactJSONWriter(nil)
	var beforeFPs []entryFP
	var inlineDoneKeys map[string]struct{}
	var inlineItemKeys map[string]struct{}
	var seenQuoteRefs map[string]struct{}
	sawInlineDone := false
	sawInlineItems := false
	sawInlineQuotes := false

	doneGzip := newMonthGzipAppenderSet(archDir, "done")
	defer doneGzip.AbortAll()
	var itemsColdGzip *singleGzipAppender
	defer func() {
		if itemsColdGzip != nil {
			itemsColdGzip.Abort()
		}
	}()

	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := keyTok.(string)

		switch key {
		case "entries":
			t, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if t == nil {
				if !dry {
					if err := writeTopKey("entries"); err != nil {
						return nil, err
					}
					if _, err := outBW.WriteString("{}"); err != nil {
						return nil, err
					}
				}
				continue
			}
			if d, ok := t.(json.Delim); !ok || d != '{' {
				return nil, errors.New("state.json entries is not an object")
			}
			coldWriter := &plainJSONLAppender{dest: filepath.Join(archDir, "entries-cold.jsonl")}
			if !dry {
				if err := writeTopKey("entries"); err != nil {
					return nil, err
				}
				if err := outBW.WriteByte('{'); err != nil {
					return nil, err
				}
			}
			hotCount := 0
			for dec.More() {
				idTok, err := dec.Token()
				if err != nil {
					coldWriter.Abort()
					return nil, err
				}
				id, _ := idTok.(string)
				var e *entry.Entry
				if err := dec.Decode(&e); err != nil {
					coldWriter.Abort()
					return nil, err
				}
				if e == nil {
					continue
				}
				live := e.Live()
				if live {
					tierRep.LiveEntriesBefore++
					if !dry {
						canon, cerr := canonicalizeEntryQuotesForHash(e, existingQuotes)
						if cerr != nil {
							coldWriter.Abort()
							return nil, cerr
						}
						sum, err := hasher.hashValue(canon)
						if err != nil {
							coldWriter.Abort()
							return nil, err
						}
						beforeFPs = append(beforeFPs, entryFP{id: id, sum: sum})
					}
				}
				_, isRef := referenced[id]
				isCold := !live && !e.Deleted && !compactIsMarkedWrong(e.Verdicts) && !isRef &&
					(e.Status == entry.Retired || e.MergedInto != "" || e.ValidTo != "")
				if isCold {
					tierRep.ColdEntriesArchived++
					if !dry {
						if err := coldWriter.Write(e); err != nil {
							coldWriter.Abort()
							return nil, fmt.Errorf("archive cold entry %s: %w", id, err)
						}
					}
					continue
				}
				for i := range e.Evidence {
					if q := e.Evidence[i].Quote; q != "" {
						sawInlineQuotes = true
						ref := entry.QuoteRefFor(q)
						tierRep.QuotesExternalized++
						if !dry {
							if seenQuoteRefs == nil {
								seenQuoteRefs = map[string]struct{}{}
							}
							if _, dup := seenQuoteRefs[ref]; !dup {
								seenQuoteRefs[ref] = struct{}{}
								if err := quotesStage.Write(&store.QuoteRecord{K: ref, Q: q}); err != nil {
									coldWriter.Abort()
									return nil, fmt.Errorf("stage quote %s: %w", ref, err)
								}
							}
						}
						e.Evidence[i].QuoteRef = ref
						e.Evidence[i].Quote = ""
					}
				}
				if !dry {
					if hotCount > 0 {
						if err := outBW.WriteByte(','); err != nil {
							coldWriter.Abort()
							return nil, err
						}
					}
					if err := outCW.writeString(id); err != nil {
						coldWriter.Abort()
						return nil, err
					}
					if err := outBW.WriteByte(':'); err != nil {
						coldWriter.Abort()
						return nil, err
					}
					if err := outCW.writeValue(e); err != nil {
						coldWriter.Abort()
						return nil, err
					}
					hotCount++
				}
			}
			if _, err := dec.Token(); err != nil {
				coldWriter.Abort()
				return nil, err
			}
			if !dry {
				if err := outBW.WriteByte('}'); err != nil {
					coldWriter.Abort()
					return nil, err
				}
				if err := coldWriter.Close(); err != nil {
					return nil, fmt.Errorf("close entries-cold.jsonl: %w", err)
				}
			}

		case "done":
			t, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if t == nil {
				continue
			}
			if d, ok := t.(json.Delim); !ok || d != '{' {
				return nil, errors.New("state.json done is not an object")
			}
			for dec.More() {
				kTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, _ := kTok.(string)
				var d *store.Done
				if err := dec.Decode(&d); err != nil {
					return nil, err
				}
				if d == nil {
					continue
				}
				sawInlineDone = true
				if doneExisted {
					if inlineDoneKeys == nil {
						inlineDoneKeys = map[string]struct{}{}
					}
					inlineDoneKeys[k] = struct{}{}
				}
				if d.Day != "" && d.Day < doneShownCut && len(d.Shown) > 0 {
					d.Shown = nil
					tierRep.DoneShownStripped++
				}
				tierRep.DoneMoved++
				if d.Day != "" && d.Day < doneArchCut {
					tierRep.DoneArchived++
					if !dry {
						if err := doneGzip.Write(compactMonthOfDay(d.Day), d); err != nil {
							return nil, fmt.Errorf("archive done %s: %w", k, err)
						}
					}
				} else if !dry {
					if err := doneStage.Write(d); err != nil {
						return nil, fmt.Errorf("stage done-index %s: %w", k, err)
					}
				}
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}

		case "items":
			t, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if t == nil {
				continue
			}
			if d, ok := t.(json.Delim); !ok || d != '{' {
				return nil, errors.New("state.json items is not an object")
			}
			for dec.More() {
				idTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				id, _ := idTok.(string)
				var it *store.Item
				if err := dec.Decode(&it); err != nil {
					return nil, err
				}
				if it == nil {
					continue
				}
				sawInlineItems = true
				if itemsExisted {
					if inlineItemKeys == nil {
						inlineItemKeys = map[string]struct{}{}
					}
					inlineItemKeys[id] = struct{}{}
				}
				if compactItemCold(it, itemColdCut) {
					tierRep.ItemsArchived++
					if !dry {
						if itemsColdGzip == nil {
							itemsColdGzip, err = openSingleGzipAppender(filepath.Join(archDir, "items-cold.jsonl.gz"))
							if err != nil {
								return nil, err
							}
						}
						if err := itemsColdGzip.Write(it); err != nil {
							return nil, fmt.Errorf("archive cold item %s: %w", id, err)
						}
					}
				} else {
					tierRep.ItemsMoved++
					if !dry {
						if err := itemsStage.WriteKV(id, it); err != nil {
							return nil, fmt.Errorf("stage items-v3 %s: %w", id, err)
						}
					}
				}
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}

		case "digests":
			t, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if t == nil {
				if !dry {
					if err := writeTopKey("digests"); err != nil {
						return nil, err
					}
					if _, err := outBW.WriteString("{}"); err != nil {
						return nil, err
					}
				}
				continue
			}
			if d, ok := t.(json.Delim); !ok || d != '{' {
				return nil, errors.New("state.json digests is not an object")
			}
			digGzip := newMonthGzipAppenderSet(archDir, "digests")
			if !dry {
				if err := writeTopKey("digests"); err != nil {
					return nil, err
				}
				if err := outBW.WriteByte('{'); err != nil {
					return nil, err
				}
			}
			hotCount := 0
			for dec.More() {
				kTok, err := dec.Token()
				if err != nil {
					digGzip.AbortAll()
					return nil, err
				}
				k, _ := kTok.(string)
				var dg *store.Digest
				if err := dec.Decode(&dg); err != nil {
					digGzip.AbortAll()
					return nil, err
				}
				if dg == nil {
					continue
				}
				if dg.Day != "" && dg.Day < digestCut {
					tierRep.DigestsArchived++
					if !dry {
						if err := digGzip.Write(compactMonthOfDay(dg.Day), store.ArchivedDigest{Key: k, Digest: dg}); err != nil {
							digGzip.AbortAll()
							return nil, fmt.Errorf("archive digest %s: %w", k, err)
						}
					}
					continue
				}
				if !dry {
					if hotCount > 0 {
						if err := outBW.WriteByte(','); err != nil {
							digGzip.AbortAll()
							return nil, err
						}
					}
					if err := outCW.writeString(k); err != nil {
						digGzip.AbortAll()
						return nil, err
					}
					if err := outBW.WriteByte(':'); err != nil {
						digGzip.AbortAll()
						return nil, err
					}
					if err := outCW.writeValue(dg); err != nil {
						digGzip.AbortAll()
						return nil, err
					}
					hotCount++
				}
			}
			if _, err := dec.Token(); err != nil {
				digGzip.AbortAll()
				return nil, err
			}
			if !dry {
				if err := outBW.WriteByte('}'); err != nil {
					digGzip.AbortAll()
					return nil, err
				}
				if err := digGzip.CloseAll(); err != nil {
					return nil, fmt.Errorf("close digests archive: %w", err)
				}
			}

		case "rejections":
			t, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if t == nil {
				continue
			}
			if d, ok := t.(json.Delim); !ok || d != '[' {
				return nil, errors.New("state.json rejections is not an array")
			}
			rejGzip := newMonthGzipAppenderSet(archDir, "rejections")
			hotCount := 0
			for dec.More() {
				var r store.Rejection
				if err := dec.Decode(&r); err != nil {
					rejGzip.AbortAll()
					return nil, err
				}
				if r.Day != "" && r.Day < rejCut {
					tierRep.RejectionsArchived++
					if !dry {
						if err := rejGzip.Write(compactMonthOfDay(r.Day), r); err != nil {
							rejGzip.AbortAll()
							return nil, fmt.Errorf("archive rejection: %w", err)
						}
					}
					continue
				}
				if !dry {
					if hotCount == 0 {
						if err := writeTopKey("rejections"); err != nil {
							rejGzip.AbortAll()
							return nil, err
						}
						if err := outBW.WriteByte('['); err != nil {
							rejGzip.AbortAll()
							return nil, err
						}
					} else {
						if err := outBW.WriteByte(','); err != nil {
							rejGzip.AbortAll()
							return nil, err
						}
					}
					if err := outCW.writeValue(&r); err != nil {
						rejGzip.AbortAll()
						return nil, err
					}
					hotCount++
				}
			}
			if _, err := dec.Token(); err != nil {
				rejGzip.AbortAll()
				return nil, err
			}
			if !dry {
				if hotCount > 0 {
					if err := outBW.WriteByte(']'); err != nil {
						rejGzip.AbortAll()
						return nil, err
					}
				}
				if err := rejGzip.CloseAll(); err != nil {
					return nil, fmt.Errorf("close rejections archive: %w", err)
				}
			}

		case "digs":
			t, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if t == nil {
				continue
			}
			if d, ok := t.(json.Delim); !ok || d != '[' {
				return nil, errors.New("state.json digs is not an array")
			}
			digsGzip := newMonthGzipAppenderSet(archDir, "digs")
			hotCount := 0
			for dec.More() {
				var dg entry.Dig
				if err := dec.Decode(&dg); err != nil {
					digsGzip.AbortAll()
					return nil, err
				}
				if dg.Decision == "skip" && dg.Day != "" && dg.Day < digSkipCut {
					tierRep.DigsArchived++
					if !dry {
						if err := digsGzip.Write(compactMonthOfDay(dg.Day), dg); err != nil {
							digsGzip.AbortAll()
							return nil, fmt.Errorf("archive dig: %w", err)
						}
					}
					continue
				}
				if !dry {
					if hotCount == 0 {
						if err := writeTopKey("digs"); err != nil {
							digsGzip.AbortAll()
							return nil, err
						}
						if err := outBW.WriteByte('['); err != nil {
							digsGzip.AbortAll()
							return nil, err
						}
					} else {
						if err := outBW.WriteByte(','); err != nil {
							digsGzip.AbortAll()
							return nil, err
						}
					}
					if err := outCW.writeValue(&dg); err != nil {
						digsGzip.AbortAll()
						return nil, err
					}
					hotCount++
				}
			}
			if _, err := dec.Token(); err != nil {
				digsGzip.AbortAll()
				return nil, err
			}
			if !dry {
				if hotCount > 0 {
					if err := outBW.WriteByte(']'); err != nil {
						digsGzip.AbortAll()
						return nil, err
					}
				}
				if err := digsGzip.CloseAll(); err != nil {
					return nil, fmt.Errorf("close digs archive: %w", err)
				}
			}

		case "runs":
			t, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if t == nil {
				continue
			}
			if d, ok := t.(json.Delim); !ok || d != '[' {
				return nil, errors.New("state.json runs is not an array")
			}
			idx := 0
			wroteRuns := 0
			for dec.More() {
				var r *store.Run
				if err := dec.Decode(&r); err != nil {
					return nil, err
				}
				if idx < inlineRunsFrom && r != nil && r.ID != "" && r.Report != "" {
					tierRep.RunReportsArchived++
					if !dry {
						rp := filepath.Join(runReportsDir, filepath.Base(r.ID)+".md")
						if err := writeAtomicBytes(rp, []byte(r.Report)); err != nil {
							return nil, fmt.Errorf("archive run report %s: %w", r.ID, err)
						}
					}
					r.Report = ""
				}
				if !dry {
					if wroteRuns == 0 {
						if err := writeTopKey("runs"); err != nil {
							return nil, err
						}
						if err := outBW.WriteByte('['); err != nil {
							return nil, err
						}
					} else {
						if err := outBW.WriteByte(','); err != nil {
							return nil, err
						}
					}
					if err := outCW.writeValue(r); err != nil {
						return nil, err
					}
					wroteRuns++
				}
				idx++
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			if !dry && wroteRuns > 0 {
				if err := outBW.WriteByte(']'); err != nil {
					return nil, err
				}
			}

		case "proposals":
			t, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if t == nil {
				continue
			}
			if d, ok := t.(json.Delim); !ok || d != '[' {
				return nil, errors.New("state.json proposals is not an array")
			}
			propGzip := newMonthGzipAppenderSet(archDir, "proposals")
			hotCount := 0
			for dec.More() {
				var p *store.Proposal
				if err := dec.Decode(&p); err != nil {
					propGzip.AbortAll()
					return nil, err
				}
				if p == nil {
					continue
				}
				day := compactFirstDay(p.Decided, p.Created)
				if !compactProposalHot(p) && day != "" && day < propCut {
					tierRep.ProposalsArchived++
					if !dry {
						if err := propGzip.Write(compactMonthOfDay(day), p); err != nil {
							propGzip.AbortAll()
							return nil, fmt.Errorf("archive proposal %s: %w", p.ID, err)
						}
					}
					continue
				}
				if !dry {
					if hotCount == 0 {
						if err := writeTopKey("proposals"); err != nil {
							propGzip.AbortAll()
							return nil, err
						}
						if err := outBW.WriteByte('['); err != nil {
							propGzip.AbortAll()
							return nil, err
						}
					} else {
						if err := outBW.WriteByte(','); err != nil {
							propGzip.AbortAll()
							return nil, err
						}
					}
					if err := outCW.writeValue(p); err != nil {
						propGzip.AbortAll()
						return nil, err
					}
					hotCount++
				}
			}
			if _, err := dec.Token(); err != nil {
				propGzip.AbortAll()
				return nil, err
			}
			if !dry {
				if hotCount > 0 {
					if err := outBW.WriteByte(']'); err != nil {
						propGzip.AbortAll()
						return nil, err
					}
				}
				if err := propGzip.CloseAll(); err != nil {
					return nil, fmt.Errorf("close proposals archive: %w", err)
				}
			}

		case "memory":
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return nil, err
			}
			trimmed := bytes.TrimSpace(raw)
			nonEmpty := len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
			if nonEmpty && hasEntries {
				tierRep.LegacyMemoryArchived = true
				if !dry {
					if err := writeGzipAtomicBytes(legacyBackupPath, trimmed); err != nil {
						return nil, fmt.Errorf("archive legacy memory: %w", err)
					}
				}
			} else if nonEmpty && !dry {
				if err := writeTopKey("memory"); err != nil {
					return nil, err
				}
				if _, err := outBW.Write(trimmed); err != nil {
					return nil, err
				}
			}

		default:
			if dry {
				if err := skipJSONValue(dec); err != nil {
					return nil, err
				}
				continue
			}
			if err := writeTopKey(key); err != nil {
				return nil, err
			}
			if err := streamCopyJSONValue(dec, outCW); err != nil {
				return nil, fmt.Errorf("copy field %q: %w", key, err)
			}
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	_ = inFile.Close()

	// Process any pre-existing done-index.jsonl so subsequent runs remain idempotent and age older records cleanly.
	doneSidecarChanged := false
	if doneExisted {
		df, derr := os.Open(doneIndexPath)
		if derr != nil {
			return nil, fmt.Errorf("open existing done-index.jsonl: %w", derr)
		}
		br := bufio.NewReaderSize(df, 64*1024)
		for {
			line, rerr := store.ReadLineBounded(br, store.EventMaxLineBytes)
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				df.Close()
				return nil, fmt.Errorf("read existing done-index.jsonl: %w", rerr)
			}
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			var d store.Done
			if err := json.Unmarshal(trimmed, &d); err != nil {
				df.Close()
				return nil, fmt.Errorf("parse existing done-index.jsonl: %w", err)
			}
			if inlineDoneKeys != nil {
				if _, dup := inlineDoneKeys[d.Key]; dup {
					doneSidecarChanged = true
					continue
				}
			}
			if d.Day != "" && d.Day < doneShownCut && len(d.Shown) > 0 {
				d.Shown = nil
				tierRep.DoneShownStripped++
				doneSidecarChanged = true
			}
			if d.Day != "" && d.Day < doneArchCut {
				tierRep.DoneArchived++
				doneSidecarChanged = true
				if !dry {
					if err := doneGzip.Write(compactMonthOfDay(d.Day), &d); err != nil {
						df.Close()
						return nil, fmt.Errorf("archive existing done %s: %w", d.Key, err)
					}
				}
				continue
			}
			if !dry {
				if err := doneStage.Write(&d); err != nil {
					df.Close()
					return nil, err
				}
			}
		}
		_ = df.Close()
	}

	// Process any pre-existing items-v3.json so subsequent runs remain idempotent and age terminal items cleanly.
	itemsSidecarChanged := false
	if itemsExisted {
		itf, ierr := os.Open(itemsSidecarPath)
		if ierr != nil {
			return nil, fmt.Errorf("open existing items-v3.json: %w", ierr)
		}
		idec := json.NewDecoder(bufio.NewReaderSize(itf, 64*1024))
		if tok, err := idec.Token(); err == nil && tok != nil {
			if d, ok := tok.(json.Delim); ok && d == '{' {
				for idec.More() {
					kTok, err := idec.Token()
					if err != nil {
						itf.Close()
						return nil, fmt.Errorf("read existing items-v3.json: %w", err)
					}
					id, _ := kTok.(string)
					var it *store.Item
					if err := idec.Decode(&it); err != nil {
						itf.Close()
						return nil, fmt.Errorf("decode existing items-v3.json %s: %w", id, err)
					}
					if it == nil {
						continue
					}
					if inlineItemKeys != nil {
						if _, dup := inlineItemKeys[id]; dup {
							itemsSidecarChanged = true
							continue
						}
					}
					if compactItemCold(it, itemColdCut) {
						tierRep.ItemsArchived++
						itemsSidecarChanged = true
						if !dry {
							if itemsColdGzip == nil {
								itemsColdGzip, err = openSingleGzipAppender(filepath.Join(archDir, "items-cold.jsonl.gz"))
								if err != nil {
									itf.Close()
									return nil, err
								}
							}
							if err := itemsColdGzip.Write(it); err != nil {
								itf.Close()
								return nil, err
							}
						}
						continue
					}
					if !dry {
						if err := itemsStage.WriteKV(id, it); err != nil {
							itf.Close()
							return nil, err
						}
					}
				}
				_, _ = idec.Token()
			}
		}
		_ = itf.Close()
	}

	// Merge any pre-existing quotes-v3.jsonl lines when new inline quotes were staged so nothing is lost.
	if !dry && quotesExisted && sawInlineQuotes {
		qf, qerr := os.Open(quotesSidecarPath)
		if qerr != nil {
			return nil, fmt.Errorf("open existing quotes-v3.jsonl: %w", qerr)
		}
		br := bufio.NewReaderSize(qf, 64*1024)
		for {
			line, rerr := store.ReadLineBounded(br, store.EventMaxLineBytes)
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				qf.Close()
				return nil, fmt.Errorf("read existing quotes-v3.jsonl: %w", rerr)
			}
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			var rec store.QuoteRecord
			if json.Unmarshal(trimmed, &rec) == nil && rec.K != "" {
				if _, dup := seenQuoteRefs[rec.K]; dup {
					continue
				}
				if seenQuoteRefs == nil {
					seenQuoteRefs = map[string]struct{}{}
				}
				seenQuoteRefs[rec.K] = struct{}{}
			}
			if err := quotesStage.WriteRawLine(trimmed); err != nil {
				qf.Close()
				return nil, fmt.Errorf("copy existing quote: %w", err)
			}
		}
		_ = qf.Close()
	}

	tierRep.LiveEntriesAfter = tierRep.LiveEntriesBefore
	rep.LiveEntriesBefore = tierRep.LiveEntriesBefore

	if dry {
		rep.LiveEntriesAfter = tierRep.LiveEntriesAfter
		rep.RunsAfter = rep.RunsBefore
		rep.LiveEntriesHashMatch = true
		rep.NewBytes = rep.OrigBytes
		return rep, nil
	}

	if err := doneGzip.CloseAll(); err != nil {
		return nil, fmt.Errorf("close done archive: %w", err)
	}
	if itemsColdGzip != nil {
		if err := itemsColdGzip.Close(); err != nil {
			return nil, fmt.Errorf("close items-cold archive: %w", err)
		}
		itemsColdGzip = nil
	}
	installDone := !doneExisted || sawInlineDone || doneSidecarChanged
	if installDone {
		if err := doneStage.Finalize(); err != nil {
			return nil, fmt.Errorf("finalize done-index.jsonl: %w", err)
		}
	} else {
		doneStage.Abort()
	}
	installItems := !itemsExisted || sawInlineItems || itemsSidecarChanged
	if installItems {
		if err := itemsStage.Finalize(); err != nil {
			return nil, fmt.Errorf("finalize items-v3.json: %w", err)
		}
	} else {
		itemsStage.Abort()
	}
	installQuotes := !quotesExisted || sawInlineQuotes
	if installQuotes {
		if err := quotesStage.Finalize(); err != nil {
			return nil, fmt.Errorf("finalize quotes-v3.jsonl: %w", err)
		}
	} else {
		quotesStage.Abort()
	}

	if _, err := outBW.WriteString("}\n"); err != nil {
		return nil, err
	}
	if err := errors.Join(outBW.Flush(), tmpStateFile.Sync(), tmpStateFile.Close()); err != nil {
		tmpStateFile = nil
		return nil, err
	}
	tmpStateFile = nil

	// Release Pass 2/3 maps before Pass 4 streaming verification.
	referenced = nil
	inlineDoneKeys = nil
	inlineItemKeys = nil
	seenQuoteRefs = nil
	existingQuotes = nil
	runtime.GC()
	debug.FreeOSMemory()

	// Pass 4: stream-verify staged state.json (with externalized quotes restored) before atomic install.
	var verifyQuotes *store.QuoteSidecar
	if installQuotes {
		verifyQuotes = store.NewQuoteSidecar(quotesStage.tmpPath)
	} else if quotesExisted {
		verifyQuotes = store.NewQuoteSidecar(quotesSidecarPath)
	}
	afterFPs, runsAfter, err := verifyCompactedStateStreaming(tmpStatePath, verifyQuotes)
	if err != nil {
		return nil, fmt.Errorf("verify compacted state: %w", err)
	}
	sort.Slice(beforeFPs, func(i, j int) bool { return beforeFPs[i].id < beforeFPs[j].id })
	sort.Slice(afterFPs, func(i, j int) bool { return afterFPs[i].id < afterFPs[j].id })

	rep.LiveEntriesAfter = len(afterFPs)
	tierRep.LiveEntriesAfter = len(afterFPs)
	rep.RunsAfter = runsAfter

	match := len(beforeFPs) == len(afterFPs)
	var diffDetail string
	if match {
		for i := range beforeFPs {
			if beforeFPs[i].id != afterFPs[i].id || beforeFPs[i].sum != afterFPs[i].sum {
				match = false
				diffDetail = fmt.Sprintf("first diff at %s/%s", beforeFPs[i].id, afterFPs[i].id)
				break
			}
		}
	} else {
		diffDetail = fmt.Sprintf("count before=%d after=%d", len(beforeFPs), len(afterFPs))
	}
	rep.LiveEntriesHashMatch = match
	if !match {
		return nil, fmt.Errorf("verification failed: live entries changed (%s)", diffDetail)
	}
	if rep.RunsAfter != rep.RunsBefore {
		return nil, fmt.Errorf("verification failed: runs header count changed before=%d after=%d", rep.RunsBefore, rep.RunsAfter)
	}

	if installDone {
		if err := doneStage.Install(doneIndexPath); err != nil {
			return nil, fmt.Errorf("install done-index.jsonl: %w", err)
		}
	}
	if installItems {
		if err := itemsStage.Install(itemsSidecarPath); err != nil {
			return nil, fmt.Errorf("install items-v3.json: %w", err)
		}
	}
	if installQuotes {
		if err := quotesStage.Install(quotesSidecarPath); err != nil {
			return nil, fmt.Errorf("install quotes-v3.jsonl: %w", err)
		}
	}
	if err := os.Rename(tmpStatePath, statePath); err != nil {
		return nil, fmt.Errorf("install compacted state.json: %w", err)
	}
	tmpStatePath = ""
	_ = store.SyncDir(dir)

	if fi2, err := os.Stat(statePath); err == nil {
		rep.NewBytes = fi2.Size()
	}
	beforeFPs = nil
	afterFPs = nil
	memguard.Reclaim("compact")
	return rep, nil
}

func backupFileWithChecksum(srcPath, dstPath, sumsPath string) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	bw := bufio.NewWriterSize(out, 256*1024)
	if _, err := io.Copy(io.MultiWriter(bw, h), bufio.NewReaderSize(in, 256*1024)); err != nil {
		out.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	sumLine := fmt.Sprintf("%s  %s\n", hex.EncodeToString(h.Sum(nil)), filepath.Base(dstPath))
	if err := os.WriteFile(sumsPath, []byte(sumLine), 0o600); err != nil {
		return err
	}
	_ = store.SyncDir(filepath.Dir(dstPath))
	return nil
}
