package store

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"strconv"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

const streamEncodeMaxBufCap = 256 * 1024

// streamEncoder writes JSON directly to a bufio.Writer using a single small reused scratch buffer
// for per-element marshaling so encoding a multi-hundred-MB State never allocates a monolithic buffer.
type streamEncoder struct {
	bw     *bufio.Writer
	buf    bytes.Buffer
	enc    *json.Encoder
	tmpStr string
	tmpRaw json.RawMessage
}

func newStreamEncoder(bw *bufio.Writer) *streamEncoder {
	se := &streamEncoder{bw: bw}
	se.buf.Grow(4096)
	se.enc = json.NewEncoder(&se.buf)
	se.enc.SetEscapeHTML(false)
	return se
}

func (e *streamEncoder) writeKey(comma *bool, name string) error {
	if *comma {
		if err := e.bw.WriteByte(','); err != nil {
			return err
		}
	}
	*comma = true
	if err := e.writeString(name); err != nil {
		return err
	}
	return e.bw.WriteByte(':')
}

// writeString writes a JSON-encoded string matching encoding/json with SetEscapeHTML(false).
// Common ASCII keys without quotes or backslashes bypass json.Encoder completely with zero allocations.
func (e *streamEncoder) writeString(s string) error {
	simple := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c >= 0x7f || c == '"' || c == '\\' {
			simple = false
			break
		}
	}
	if simple {
		if err := e.bw.WriteByte('"'); err != nil {
			return err
		}
		if _, err := e.bw.WriteString(s); err != nil {
			return err
		}
		return e.bw.WriteByte('"')
	}
	e.tmpStr = s
	return e.writeValue(&e.tmpStr)
}

func (e *streamEncoder) writeInt(v int) error {
	var scratch [24]byte
	_, err := e.bw.Write(strconv.AppendInt(scratch[:0], int64(v), 10))
	return err
}

func (e *streamEncoder) writeUint64(v uint64) error {
	var scratch [24]byte
	_, err := e.bw.Write(strconv.AppendUint(scratch[:0], v, 10))
	return err
}

func (e *streamEncoder) writeValue(v any) error {
	e.buf.Reset()
	if err := e.enc.Encode(v); err != nil {
		return err
	}
	b := e.buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	_, err := e.bw.Write(b)
	// Release unusually large scratch buffers (e.g. a single large run report) back to GC immediately.
	if e.buf.Cap() > streamEncodeMaxBufCap {
		e.buf = bytes.Buffer{}
		e.buf.Grow(4096)
		e.enc = json.NewEncoder(&e.buf)
		e.enc.SetEscapeHTML(false)
	}
	return err
}

func writeIntField(e *streamEncoder, comma *bool, name string, v int, omitEmpty bool) error {
	if omitEmpty && v == 0 {
		return nil
	}
	if err := e.writeKey(comma, name); err != nil {
		return err
	}
	return e.writeInt(v)
}

func writeUint64Field(e *streamEncoder, comma *bool, name string, v uint64, omitEmpty bool) error {
	if omitEmpty && v == 0 {
		return nil
	}
	if err := e.writeKey(comma, name); err != nil {
		return err
	}
	return e.writeUint64(v)
}

func writeStringField(e *streamEncoder, comma *bool, name string, v string, omitEmpty bool) error {
	if omitEmpty && v == "" {
		return nil
	}
	if err := e.writeKey(comma, name); err != nil {
		return err
	}
	return e.writeString(v)
}

func writePtrField[T any](e *streamEncoder, comma *bool, name string, v *T, omitEmpty bool) error {
	if v == nil {
		if omitEmpty {
			return nil
		}
		if err := e.writeKey(comma, name); err != nil {
			return err
		}
		_, err := e.bw.WriteString("null")
		return err
	}
	if err := e.writeKey(comma, name); err != nil {
		return err
	}
	return e.writeValue(v)
}

func writeRawField(e *streamEncoder, comma *bool, name string, v json.RawMessage, omitEmpty bool) error {
	if omitEmpty && len(v) == 0 {
		return nil
	}
	if err := e.writeKey(comma, name); err != nil {
		return err
	}
	if len(v) == 0 {
		_, err := e.bw.WriteString("null")
		return err
	}
	e.tmpRaw = v
	return e.writeValue(&e.tmpRaw)
}

func writeMapStreaming[K ~string, V any](e *streamEncoder, m map[K]V) error {
	if m == nil {
		_, err := e.bw.WriteString("null")
		return err
	}
	if err := e.bw.WriteByte('{'); err != nil {
		return err
	}
	first := true
	var val V
	for k, v := range m {
		if !first {
			if err := e.bw.WriteByte(','); err != nil {
				return err
			}
		}
		first = false
		if err := e.writeString(string(k)); err != nil {
			return err
		}
		if err := e.bw.WriteByte(':'); err != nil {
			return err
		}
		val = v
		if err := e.writeValue(&val); err != nil {
			return err
		}
	}
	return e.bw.WriteByte('}')
}

func writeMapField[K ~string, V any](e *streamEncoder, comma *bool, name string, m map[K]V, omitEmpty bool) error {
	if omitEmpty && len(m) == 0 {
		return nil
	}
	if err := e.writeKey(comma, name); err != nil {
		return err
	}
	return writeMapStreaming(e, m)
}

func writeStringMapField(e *streamEncoder, comma *bool, name string, m map[string]string, omitEmpty bool) error {
	if omitEmpty && len(m) == 0 {
		return nil
	}
	if err := e.writeKey(comma, name); err != nil {
		return err
	}
	if m == nil {
		_, err := e.bw.WriteString("null")
		return err
	}
	if err := e.bw.WriteByte('{'); err != nil {
		return err
	}
	first := true
	for k, v := range m {
		if !first {
			if err := e.bw.WriteByte(','); err != nil {
				return err
			}
		}
		first = false
		if err := e.writeString(k); err != nil {
			return err
		}
		if err := e.bw.WriteByte(':'); err != nil {
			return err
		}
		if err := e.writeString(v); err != nil {
			return err
		}
	}
	return e.bw.WriteByte('}')
}

func writeIntMapField(e *streamEncoder, comma *bool, name string, m map[string]int, omitEmpty bool) error {
	if omitEmpty && len(m) == 0 {
		return nil
	}
	if err := e.writeKey(comma, name); err != nil {
		return err
	}
	if m == nil {
		_, err := e.bw.WriteString("null")
		return err
	}
	if err := e.bw.WriteByte('{'); err != nil {
		return err
	}
	first := true
	for k, v := range m {
		if !first {
			if err := e.bw.WriteByte(','); err != nil {
				return err
			}
		}
		first = false
		if err := e.writeString(k); err != nil {
			return err
		}
		if err := e.bw.WriteByte(':'); err != nil {
			return err
		}
		if err := e.writeInt(v); err != nil {
			return err
		}
	}
	return e.bw.WriteByte('}')
}

func writeSliceField[T any](e *streamEncoder, comma *bool, name string, s []T, omitEmpty bool) error {
	if omitEmpty && len(s) == 0 {
		return nil
	}
	if err := e.writeKey(comma, name); err != nil {
		return err
	}
	if s == nil {
		_, err := e.bw.WriteString("null")
		return err
	}
	if err := e.bw.WriteByte('['); err != nil {
		return err
	}
	for i := range s {
		if i > 0 {
			if err := e.bw.WriteByte(','); err != nil {
				return err
			}
		}
		if err := e.writeValue(&s[i]); err != nil {
			return err
		}
	}
	return e.bw.WriteByte(']')
}

func writeStringSliceField(e *streamEncoder, comma *bool, name string, s []string, omitEmpty bool) error {
	if omitEmpty && len(s) == 0 {
		return nil
	}
	if err := e.writeKey(comma, name); err != nil {
		return err
	}
	if s == nil {
		_, err := e.bw.WriteString("null")
		return err
	}
	if err := e.bw.WriteByte('['); err != nil {
		return err
	}
	for i, v := range s {
		if i > 0 {
			if err := e.bw.WriteByte(','); err != nil {
				return err
			}
		}
		if err := e.writeString(v); err != nil {
			return err
		}
	}
	return e.bw.WriteByte(']')
}

func encodeGraphStreaming(e *streamEncoder, g *Graph) error {
	if g == nil {
		_, err := e.bw.WriteString("null")
		return err
	}
	if err := e.bw.WriteByte('{'); err != nil {
		return err
	}
	comma := false
	if err := writeMapField(e, &comma, "nodes", g.Nodes, false); err != nil {
		return err
	}
	if err := writeMapField(e, &comma, "assertions", g.Assertions, false); err != nil {
		return err
	}
	if err := writeSliceField(e, &comma, "merges", g.Merges, false); err != nil {
		return err
	}
	if err := writeIntField(e, &comma, "next_node", g.NextNode, false); err != nil {
		return err
	}
	return e.bw.WriteByte('}')
}

// encodeStateStreaming streams s into bw field-by-field and element-by-element using a single small reused
// buffer, matching encoding/json struct tag names, omitempty rules, and nil/empty container semantics while
// keeping extra heap allocations strictly O(1) (< 1 MiB even for 200+ MB states).
func encodeStateStreaming(bw *bufio.Writer, s *State) error {
	return encodeStateStreamingWith(bw, s, nil, nil)
}

// encodeStateStreamingWith is encodeStateStreaming with two optional hooks for the split layout: view replaces the
// value written for each entry (persistEntryView keeps a representative evidence row and the sidecar marks), and
// mark, when not nil, is written as the last top-level key (splitCoreMarkKey).
func encodeStateStreamingWith(bw *bufio.Writer, s *State, view func(*entry.Entry) any, mark *splitCoreMark) error {
	return encodeStateStreamingCtx(nil, bw, s, view, mark)
}

// encodeStateStreamingCtx is encodeStateStreamingWith with cooperative context cancellation checked every 256 entries.
func encodeStateStreamingCtx(ctx context.Context, bw *bufio.Writer, s *State, view func(*entry.Entry) any, mark *splitCoreMark) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if s == nil {
		_, err := bw.WriteString("null\n")
		return err
	}
	e := newStreamEncoder(bw)
	if err := bw.WriteByte('{'); err != nil {
		return err
	}
	comma := false
	if err := encodeStateHead(e, &comma, s, mark != nil); err != nil {
		return err
	}
	if err := encodeStateEntriesCtx(ctx, e, &comma, s.Entries, view); err != nil {
		return err
	}
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if err := encodeStateTail(e, &comma, s); err != nil {
		return err
	}
	return encodeStateClose(e, &comma, mark)
}

// encodeStateEntries writes the "entries" field (omitted when empty), each value through view when it is set.
// When view is non-nil (split core writes), entry IDs are written in ascending order so streaming verification
// can merge-join against the sorted evidence sidecar in O(1) extra memory.
func encodeStateEntries(e *streamEncoder, comma *bool, m map[string]*entry.Entry, view func(*entry.Entry) any) error {
	return encodeStateEntriesCtx(nil, e, comma, m, view)
}

func encodeStateEntriesCtx(ctx context.Context, e *streamEncoder, comma *bool, m map[string]*entry.Entry, view func(*entry.Entry) any) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if view == nil {
		return writeMapField(e, comma, "entries", m, true)
	}
	if len(m) == 0 {
		return nil
	}
	if err := e.writeKey(comma, "entries"); err != nil {
		return err
	}
	if err := e.bw.WriteByte('{'); err != nil {
		return err
	}
	ids := make([]string, 0, len(m))
	for k := range m {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	for i, k := range ids {
		if i&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				return err
			}
		}
		if i > 0 {
			if err := e.bw.WriteByte(','); err != nil {
				return err
			}
		}
		if err := e.writeString(k); err != nil {
			return err
		}
		if err := e.bw.WriteByte(':'); err != nil {
			return err
		}
		if err := e.writeValue(view(m[k])); err != nil {
			return err
		}
	}
	return e.bw.WriteByte('}')
}

// encodeStateClose writes the optional split mark and closes the top-level object.
func encodeStateClose(e *streamEncoder, comma *bool, mark *splitCoreMark) error {
	if mark != nil {
		if err := e.writeKey(comma, splitCoreMarkKey); err != nil {
			return err
		}
		if err := e.writeValue(mark); err != nil {
			return err
		}
	}
	if err := e.bw.WriteByte('}'); err != nil {
		return err
	}
	return e.bw.WriteByte('\n')
}

// encodeStateHead writes the top-level fields that come before "entries" (it always writes "version" first, so
// the caller's comma is set on return). A split core (split) omits the ledger fields it does not hold instead of
// writing them as null; a single-file state keeps encoding/json's output byte for byte.
func encodeStateHead(e *streamEncoder, comma *bool, s *State, split bool) error {
	if err := writeIntField(e, comma, "version", s.Version, false); err != nil {
		return err
	}
	if err := writeIntField(e, comma, "min_reader_version", s.MinReaderVersion, true); err != nil {
		return err
	}
	if err := writePtrField(e, comma, "source_clean", s.SourceClean, true); err != nil {
		return err
	}
	if err := writeStringField(e, comma, "installed", s.Installed, false); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "done", s.Done, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "items", s.Items, true); err != nil {
		return err
	}
	if err := writeSliceField(e, comma, "rejections", s.Rejections, split && s.Rejections == nil); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "digests", s.Digests, split && s.Digests == nil); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "triage", s.Triage, split && s.Triage == nil); err != nil {
		return err
	}
	if err := writeSliceField(e, comma, "proposals", s.Proposals, split && s.Proposals == nil); err != nil {
		return err
	}
	if err := writeSliceField(e, comma, "applied", s.Applied, split && s.Applied == nil); err != nil {
		return err
	}
	if err := writeSliceField(e, comma, "runs", s.Runs, split && s.Runs == nil); err != nil {
		return err
	}
	if err := writeSliceField(e, comma, "usage", s.Usage, split && s.Usage == nil); err != nil {
		return err
	}
	if !split || s.Graph != nil {
		if err := e.writeKey(comma, "graph"); err != nil {
			return err
		}
		if err := encodeGraphStreaming(e, s.Graph); err != nil {
			return err
		}
	}
	if err := writeMapField(e, comma, "funnel", s.Funnel, split && s.Funnel == nil); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "samples", s.Samples, split && s.Samples == nil); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "judgements", s.Judgements, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "rules", s.Rules, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "patterns", s.Patterns, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "traits", s.Traits, true); err != nil {
		return err
	}
	if err := writeStringField(e, comma, "seeds_hash", s.SeedsHash, true); err != nil {
		return err
	}
	if err := writeIntField(e, comma, "next_pattern", s.NextPattern, true); err != nil {
		return err
	}
	if err := writeIntField(e, comma, "next_trait", s.NextTrait, true); err != nil {
		return err
	}
	if err := writeRawField(e, comma, "memory", s.LegacyMemory, true); err != nil {
		return err
	}
	if err := writeIntField(e, comma, "next_proposal", s.NextProp, false); err != nil {
		return err
	}
	if err := writeIntField(e, comma, "next_applied", s.NextApplied, false); err != nil {
		return err
	}
	if err := writeStringSliceField(e, comma, "reruns", s.Reruns, true); err != nil {
		return err
	}
	if err := writeStringSliceField(e, comma, "rerun_queue", s.RerunQueue, true); err != nil {
		return err
	}
	if err := writeStringSliceField(e, comma, "force_reruns", s.ForceReruns, true); err != nil {
		return err
	}
	if err := writePtrField(e, comma, "rerun_base", s.RerunBase, true); err != nil {
		return err
	}
	if err := writeSliceField(e, comma, "seed_imports", s.SeedImports, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "admitted", s.Admitted, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "seen_sessions", s.SeenSessions, true); err != nil {
		return err
	}
	if err := writeIntMapField(e, comma, "fast_seen", s.FastSeen, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "fast_cue_telemetry", s.FastCueTelemetry, true); err != nil {
		return err
	}
	if err := writeStringMapField(e, comma, "applied_live_delta", s.AppliedLiveDelta, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "session_history", s.SessionHistory, true); err != nil {
		return err
	}
	return writeMapField(e, comma, "recall", s.Recall, true)
}

// encodeStateTail writes the top-level fields that come after "entries" (without the closing brace).
func encodeStateTail(e *streamEncoder, comma *bool, s *State) error {
	if err := writeSliceField(e, comma, "tombstones", s.Tombstones, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "types", s.Types, true); err != nil {
		return err
	}
	if err := writeStringField(e, comma, "rules_merged", s.RulesMerged, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "contacts", s.Contacts, true); err != nil {
		return err
	}
	if err := writeSliceField(e, comma, "person_merges", s.PersonMerges, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "rhythm", s.Rhythm, true); err != nil {
		return err
	}
	if err := writeSliceField(e, comma, "corrections", s.Corrections, true); err != nil {
		return err
	}
	if err := writeSliceField(e, comma, "digs", s.Digs, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "sources", s.Sources, true); err != nil {
		return err
	}
	if err := writeSliceField(e, comma, "speaker_checks", s.SpeakerChecks, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "switches", s.Switches, true); err != nil {
		return err
	}
	if err := writePtrField(e, comma, "onboarding", s.Onboarding, true); err != nil {
		return err
	}
	if err := writePtrField(e, comma, "exits", s.Exits, true); err != nil {
		return err
	}
	if err := writeSliceField(e, comma, "readings", s.Readings, true); err != nil {
		return err
	}
	if err := writeStringSliceField(e, comma, "active_days", s.ActiveDays, true); err != nil {
		return err
	}
	if err := writeStringMapField(e, comma, "cursors", s.Cursors, true); err != nil {
		return err
	}
	if err := writeStringMapField(e, comma, "dirty_recordings", s.DirtyRecordings, true); err != nil {
		return err
	}
	if err := writeStringMapField(e, comma, "merge_group_sigs", s.MergeGroupSigs, true); err != nil {
		return err
	}
	if err := writePtrField(e, comma, "backfill", s.Backfill, true); err != nil {
		return err
	}
	if err := writePtrField(e, comma, "model_pause", s.ModelPause, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "claims_reread", s.ClaimsReread, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "claims_reread_backups", s.ClaimsRereadBackups, true); err != nil {
		return err
	}
	if err := writeUint64Field(e, comma, "forget_epoch", s.ForgetEpoch, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "forgotten_sources", s.ForgottenSources, true); err != nil {
		return err
	}
	if err := writeMapField(e, comma, "authoritative_read_epochs", s.AuthoritativeReadEpochs, true); err != nil {
		return err
	}
	if err := writeIntField(e, comma, "session_backfill_version", s.SessionBackfillVersion, true); err != nil {
		return err
	}
	return writeIntField(e, comma, "provenance_cache_version", s.ProvenanceCacheVersion, true)
}

// encodeItemsMapStreaming streams a v3 Items map into bw element-by-element without allocating a full JSON buffer.
func encodeItemsMapStreaming(bw *bufio.Writer, items map[string]*Item) error {
	e := newStreamEncoder(bw)
	if items == nil {
		items = map[string]*Item{}
	}
	if err := writeMapStreaming(e, items); err != nil {
		return err
	}
	return bw.WriteByte('\n')
}
