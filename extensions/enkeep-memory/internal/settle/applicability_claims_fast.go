package settle

import (
	"crypto/sha256"
	"hash"
	"slices"
	"strconv"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

const (
	fnvOffset64 uint64 = 14695981039346656037
	fnvPrime64  uint64 = 1099511628211
)

var emptyClaimsCorrectionsHash = sha256.Sum256(nil)

// SupersedeEnabled reports whether r was built with ClaimsSupersession enabled.
func (r ClaimsReading) SupersedeEnabled() bool {
	return r.supersede
}

// streamHasher writes canonical length-prefixed key fields into a stack-backed
// scratch buffer flushed into a streaming hash.Hash (SHA-256), eliminating
// intermediate multi-kilobyte strings.Builder allocations.
type streamHasher struct {
	h   hash.Hash
	buf [512]byte
	n   int
}

func (w *streamHasher) init(h hash.Hash) {
	w.h = h
	w.n = 0
}

func (w *streamHasher) flush() {
	if w.n > 0 {
		_, _ = w.h.Write(w.buf[:w.n])
		w.n = 0
	}
}

func (w *streamHasher) writeByte(b byte) {
	if w.n == len(w.buf) {
		w.flush()
	}
	w.buf[w.n] = b
	w.n++
}

func (w *streamHasher) writeStringRaw(s string) {
	for len(s) > 0 {
		avail := len(w.buf) - w.n
		if avail == 0 {
			w.flush()
			avail = len(w.buf)
		}
		cp := copy(w.buf[w.n:], s)
		w.n += cp
		s = s[cp:]
	}
}

func (w *streamHasher) writeInt(v int) {
	if len(w.buf)-w.n < 24 {
		w.flush()
	}
	b := strconv.AppendInt(w.buf[w.n:w.n], int64(v), 10)
	w.n += len(b)
	w.writeByte(';')
}

func (w *streamHasher) writeBool(v bool) {
	if len(w.buf)-w.n < 2 {
		w.flush()
	}
	if v {
		w.buf[w.n] = '1'
	} else {
		w.buf[w.n] = '0'
	}
	w.buf[w.n+1] = ';'
	w.n += 2
}

func (w *streamHasher) writeStr(s string) {
	if len(w.buf)-w.n < 24 {
		w.flush()
	}
	b := strconv.AppendInt(w.buf[w.n:w.n], int64(len(s)), 10)
	w.n += len(b)
	w.writeByte(':')
	w.writeStringRaw(s)
	w.writeByte(';')
}

func (w *streamHasher) writePlace(p Place) {
	w.writeStr(p.System)
	w.writeStr(p.Space)
	w.writeStr(p.Project)
	w.writeStr(p.Task)
}

func (w *streamHasher) writePlaces(ps []Place) {
	w.writeInt(len(ps))
	for i := range ps {
		w.writePlace(ps[i])
	}
}

func (w *streamHasher) writeStrings(ss []string) {
	w.writeInt(len(ss))
	for i := range ss {
		w.writeStr(ss[i])
	}
}

func (w *streamHasher) writeRoles(rs []ActorRole) {
	w.writeInt(len(rs))
	for i := range rs {
		w.writeStr(string(rs[i]))
	}
}

func (w *streamHasher) writeClaimGroupReading(g *ClaimGroupReading) {
	// Group (entry.ClaimGroup).
	w.writeStr(g.Group.ID)
	w.writeInt(len(g.Group.K.Sc))
	for i := range g.Group.K.Sc {
		w.writeStr(g.Group.K.Sc[i].K)
		w.writeStr(g.Group.K.Sc[i].N)
	}
	w.writeStr(g.Group.K.Ss)
	w.writeBool(g.Group.K.D)
	w.writeStr(g.Group.K.B)
	w.writeStr(g.Group.K.R)
	w.writeStrings(g.Group.K.To)
	w.writeBool(g.Group.K.T != nil)
	if g.Group.K.T != nil {
		w.writeStr(g.Group.K.T.F)
		w.writeStr(g.Group.K.T.U)
		w.writeStr(g.Group.K.T.Todo)
		w.writeBool(g.Group.K.T.Lt)
		w.writeStr(g.Group.K.T.H)
	}
	w.writeStr(g.Group.K.C)
	w.writeStrings(g.Group.SN)
	w.writeStr(g.Group.Sit)
	w.writeStr(g.Group.Exc)
	w.writeInt(len(g.Group.P))
	for i := range g.Group.P {
		p := &g.Group.P[i]
		w.writeStr(p.S)
		w.writeStr(p.RK)
		w.writeStr(p.T)
		w.writeStr(p.Sp)
		w.writeStr(p.Ws)
		w.writeStr(p.Cls)
		w.writeStr(p.Au)
		w.writeStr(p.Ro)
		w.writeStr(p.Era)
	}
	w.writeInt(len(g.Group.U))
	for i := range g.Group.U {
		u := &g.Group.U[i]
		w.writeStr(u.R)
		w.writeInt(len(u.X))
		for j := range u.X {
			w.writeInt(u.X[j].I)
			w.writeStr(u.X[j].D)
		}
		w.writeStr(u.C)
	}
	w.writeInt(g.Group.Tr)
	w.writeBool(g.Group.Dg)

	// App (Applicability).
	w.writeStr(g.App.ID)
	w.writeStr(string(g.App.Place.Value))
	w.writePlaces(g.App.Place.LimitedTo)
	w.writePlaces(g.App.Place.UsedAt)
	w.writeStrings(g.App.Place.MainRootSystems)
	w.writePlaces(g.App.Place.NotApplicableAt)
	w.writePlaces(g.App.Place.WidenedTo)
	w.writeBool(g.App.Place.ExcludeAll)
	w.writeBool(g.App.Place.SystemUnknown)
	w.writeStrings(g.App.Place.Basis)

	w.writeStr(string(g.App.Actor.Value))
	w.writeRoles(g.App.Actor.LimitedTo)
	w.writeRoles(g.App.Actor.SeenAt)
	w.writeRoles(g.App.Actor.Excluded)
	w.writeRoles(g.App.Actor.WidenedTo)
	w.writeBool(g.App.Actor.ExcludeAll)
	w.writeStrings(g.App.Actor.Basis)

	w.writeStr(string(g.App.Time.Value))
	w.writeBool(g.App.Time.Vt != nil)
	if g.App.Time.Vt != nil {
		w.writeStr(g.App.Time.Vt.F)
		w.writeStr(g.App.Time.Vt.T)
		w.writeStr(g.App.Time.Vt.P)
		w.writeStr(g.App.Time.Vt.B)
	}
	w.writeBool(g.App.Time.TodoEnd != nil)
	if g.App.Time.TodoEnd != nil {
		w.writeStr(g.App.Time.TodoEnd.TodoID)
		w.writeStr(g.App.Time.TodoEnd.ResolvedAt)
	}
	w.writeStr(g.App.Time.RoughHorizon)
	w.writeStr(g.App.Time.SeedExpiring)
	w.writeStrings(g.App.Time.Basis)

	w.writeInt(len(g.App.Citations))
	for i := range g.App.Citations {
		c := &g.App.Citations[i]
		w.writeStr(c.System)
		w.writePlace(c.Place)
		w.writeStr(c.Day)
		w.writeStr(c.Source)
		w.writeStr(c.Ref)
		w.writeInt(c.N)
	}

	// Input fields consumed by claims reading and folding.
	w.writeBool(g.Input.PersonFact)
	w.writeStrings(g.Input.MainSpaceNames)
}

// ClaimsReadingFoldHash returns SHA-256 of the exact canonical byte stream
// produced by ClaimsReadingFoldDigest(r) without allocating intermediate
// strings.Builder buffers.
func ClaimsReadingFoldHash(r ClaimsReading) [32]byte {
	var w streamHasher
	w.init(sha256.New())
	w.writeStr(r.ID)
	w.writeStr(r.NoGroupReason)
	w.writeStr(r.Fallback)
	w.writeBool(r.supersede)
	w.writeInt(len(r.Groups))
	for i := range r.Groups {
		w.writeClaimGroupReading(&r.Groups[i])
	}
	w.flush()
	var sum [32]byte
	w.h.Sum(sum[:0])
	return sum
}

// ClaimsCorrectionsHash returns SHA-256 of the exact canonical byte stream
// produced by ClaimsCorrectionsDigest(cs) without heap string allocations.
func ClaimsCorrectionsHash(cs []ClaimsCorrection) [32]byte {
	if len(cs) == 0 {
		return emptyClaimsCorrectionsHash
	}
	var w streamHasher
	w.init(sha256.New())
	w.writeInt(len(cs))
	for i := range cs {
		c := &cs[i]
		w.writeBool(c.Reading)
		w.writeStr(c.Event.ID)
		w.writeStr(c.Event.At)
		w.writeStr(string(c.Event.Type))
		w.writeStr(string(c.Event.Dimension))
		w.writeStr(c.Event.Revokes)
		w.writeBool(c.Event.All)
		w.writeBool(c.Event.DirectUser)
		w.writeBool(c.Event.Place != nil)
		if c.Event.Place != nil {
			w.writePlace(*c.Event.Place)
		}
		w.writeStr(string(c.Event.Actor))
	}
	w.flush()
	var sum [32]byte
	w.h.Sum(sum[:0])
	return sum
}

// fnvHasher computes a zero-allocation streaming FNV-1a 64-bit hash for
// bucketing ClaimGroupReading values before exact structural equality checks.
type fnvHasher struct {
	h uint64
}

func (f *fnvHasher) writeByte(b byte) {
	f.h ^= uint64(b)
	f.h *= fnvPrime64
}

func (f *fnvHasher) writeBool(v bool) {
	if v {
		f.writeByte(1)
	} else {
		f.writeByte(0)
	}
}

func (f *fnvHasher) writeInt(v int) {
	u := uint64(v)
	for i := 0; i < 8; i++ {
		f.writeByte(byte(u))
		u >>= 8
	}
}

func (f *fnvHasher) writeStr(s string) {
	f.writeInt(len(s))
	for i := 0; i < len(s); i++ {
		f.h ^= uint64(s[i])
		f.h *= fnvPrime64
	}
	f.writeByte(0xff)
}

func (f *fnvHasher) writePlace(p Place) {
	f.writeStr(p.System)
	f.writeStr(p.Space)
	f.writeStr(p.Project)
	f.writeStr(p.Task)
}

func (f *fnvHasher) writePlaces(ps []Place) {
	f.writeInt(len(ps))
	for i := range ps {
		f.writePlace(ps[i])
	}
}

func (f *fnvHasher) writeStrings(ss []string) {
	f.writeInt(len(ss))
	for i := range ss {
		f.writeStr(ss[i])
	}
}

func (f *fnvHasher) writeRoles(rs []ActorRole) {
	f.writeInt(len(rs))
	for i := range rs {
		f.writeStr(string(rs[i]))
	}
}

func hashClaimGroupReading(g ClaimGroupReading) uint64 {
	f := fnvHasher{h: fnvOffset64}

	// Group (entry.ClaimGroup).
	f.writeStr(g.Group.ID)
	f.writeInt(len(g.Group.K.Sc))
	for i := range g.Group.K.Sc {
		f.writeStr(g.Group.K.Sc[i].K)
		f.writeStr(g.Group.K.Sc[i].N)
	}
	f.writeStr(g.Group.K.Ss)
	f.writeBool(g.Group.K.D)
	f.writeStr(g.Group.K.B)
	f.writeStr(g.Group.K.R)
	f.writeStrings(g.Group.K.To)
	f.writeBool(g.Group.K.T != nil)
	if g.Group.K.T != nil {
		f.writeStr(g.Group.K.T.F)
		f.writeStr(g.Group.K.T.U)
		f.writeStr(g.Group.K.T.Todo)
		f.writeBool(g.Group.K.T.Lt)
		f.writeStr(g.Group.K.T.H)
	}
	f.writeStr(g.Group.K.C)
	f.writeStrings(g.Group.SN)
	f.writeStr(g.Group.Sit)
	f.writeStr(g.Group.Exc)
	f.writeInt(len(g.Group.P))
	for i := range g.Group.P {
		p := &g.Group.P[i]
		f.writeStr(p.S)
		f.writeStr(p.RK)
		f.writeStr(p.T)
		f.writeStr(p.Sp)
		f.writeStr(p.Ws)
		f.writeStr(p.Cls)
		f.writeStr(p.Au)
		f.writeStr(p.Ro)
		f.writeStr(p.Era)
	}
	f.writeInt(len(g.Group.U))
	for i := range g.Group.U {
		u := &g.Group.U[i]
		f.writeStr(u.R)
		f.writeInt(len(u.X))
		for j := range u.X {
			f.writeInt(u.X[j].I)
			f.writeStr(u.X[j].D)
		}
		f.writeStr(u.C)
	}
	f.writeInt(g.Group.Tr)
	f.writeBool(g.Group.Dg)

	// App (Applicability).
	f.writeStr(g.App.ID)
	f.writeStr(string(g.App.Place.Value))
	f.writePlaces(g.App.Place.LimitedTo)
	f.writePlaces(g.App.Place.UsedAt)
	f.writeStrings(g.App.Place.MainRootSystems)
	f.writePlaces(g.App.Place.NotApplicableAt)
	f.writePlaces(g.App.Place.WidenedTo)
	f.writeBool(g.App.Place.ExcludeAll)
	f.writeBool(g.App.Place.SystemUnknown)
	f.writeStrings(g.App.Place.Basis)

	f.writeStr(string(g.App.Actor.Value))
	f.writeRoles(g.App.Actor.LimitedTo)
	f.writeRoles(g.App.Actor.SeenAt)
	f.writeRoles(g.App.Actor.Excluded)
	f.writeRoles(g.App.Actor.WidenedTo)
	f.writeBool(g.App.Actor.ExcludeAll)
	f.writeStrings(g.App.Actor.Basis)

	f.writeStr(string(g.App.Time.Value))
	f.writeBool(g.App.Time.Vt != nil)
	if g.App.Time.Vt != nil {
		f.writeStr(g.App.Time.Vt.F)
		f.writeStr(g.App.Time.Vt.T)
		f.writeStr(g.App.Time.Vt.P)
		f.writeStr(g.App.Time.Vt.B)
	}
	f.writeBool(g.App.Time.TodoEnd != nil)
	if g.App.Time.TodoEnd != nil {
		f.writeStr(g.App.Time.TodoEnd.TodoID)
		f.writeStr(g.App.Time.TodoEnd.ResolvedAt)
	}
	f.writeStr(g.App.Time.RoughHorizon)
	f.writeStr(g.App.Time.SeedExpiring)
	f.writeStrings(g.App.Time.Basis)

	f.writeInt(len(g.App.Citations))
	for i := range g.App.Citations {
		c := &g.App.Citations[i]
		f.writeStr(c.System)
		f.writePlace(c.Place)
		f.writeStr(c.Day)
		f.writeStr(c.Source)
		f.writeStr(c.Ref)
		f.writeInt(c.N)
	}

	// Input fields consumed by claims reading and folding.
	f.writeBool(g.Input.PersonFact)
	f.writeStrings(g.Input.MainSpaceNames)
	return f.h
}

func claimTimePtrEqual(a, b *entry.ClaimTime) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func validTimePtrEqual(a, b *entry.ValidTime) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func todoEndPtrEqual(a, b *TodoEndRef) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.TodoID == b.TodoID && a.ResolvedAt == b.ResolvedAt
}

func claimUnitsEqual(a, b []entry.ClaimUnit) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].R != b[i].R || a[i].C != b[i].C || !slices.Equal(a[i].X, b[i].X) {
			return false
		}
	}
	return true
}

// claimGroupReadingsEqual performs exact, zero-allocation structural equality
// across every field covered by writeClaimGroupReadingKey.
func claimGroupReadingsEqual(a, b ClaimGroupReading) bool {
	// Group (entry.ClaimGroup).
	if a.Group.ID != b.Group.ID ||
		a.Group.K.Ss != b.Group.K.Ss ||
		a.Group.K.D != b.Group.K.D ||
		a.Group.K.B != b.Group.K.B ||
		a.Group.K.R != b.Group.K.R ||
		a.Group.K.C != b.Group.K.C ||
		a.Group.Sit != b.Group.Sit ||
		a.Group.Exc != b.Group.Exc ||
		a.Group.Tr != b.Group.Tr ||
		a.Group.Dg != b.Group.Dg ||
		!slices.Equal(a.Group.K.Sc, b.Group.K.Sc) ||
		!slices.Equal(a.Group.K.To, b.Group.K.To) ||
		!claimTimePtrEqual(a.Group.K.T, b.Group.K.T) ||
		!slices.Equal(a.Group.SN, b.Group.SN) ||
		!slices.Equal(a.Group.P, b.Group.P) ||
		!claimUnitsEqual(a.Group.U, b.Group.U) {
		return false
	}

	// App (Applicability).
	if a.App.ID != b.App.ID ||
		a.App.Place.Value != b.App.Place.Value ||
		a.App.Place.ExcludeAll != b.App.Place.ExcludeAll ||
		a.App.Place.SystemUnknown != b.App.Place.SystemUnknown ||
		a.App.Actor.Value != b.App.Actor.Value ||
		a.App.Actor.ExcludeAll != b.App.Actor.ExcludeAll ||
		a.App.Time.Value != b.App.Time.Value ||
		a.App.Time.RoughHorizon != b.App.Time.RoughHorizon ||
		a.App.Time.SeedExpiring != b.App.Time.SeedExpiring ||
		!validTimePtrEqual(a.App.Time.Vt, b.App.Time.Vt) ||
		!todoEndPtrEqual(a.App.Time.TodoEnd, b.App.Time.TodoEnd) ||
		!slices.Equal(a.App.Place.LimitedTo, b.App.Place.LimitedTo) ||
		!slices.Equal(a.App.Place.UsedAt, b.App.Place.UsedAt) ||
		!slices.Equal(a.App.Place.MainRootSystems, b.App.Place.MainRootSystems) ||
		!slices.Equal(a.App.Place.NotApplicableAt, b.App.Place.NotApplicableAt) ||
		!slices.Equal(a.App.Place.WidenedTo, b.App.Place.WidenedTo) ||
		!slices.Equal(a.App.Place.Basis, b.App.Place.Basis) ||
		!slices.Equal(a.App.Actor.LimitedTo, b.App.Actor.LimitedTo) ||
		!slices.Equal(a.App.Actor.SeenAt, b.App.Actor.SeenAt) ||
		!slices.Equal(a.App.Actor.Excluded, b.App.Actor.Excluded) ||
		!slices.Equal(a.App.Actor.WidenedTo, b.App.Actor.WidenedTo) ||
		!slices.Equal(a.App.Actor.Basis, b.App.Actor.Basis) ||
		!slices.Equal(a.App.Time.Basis, b.App.Time.Basis) ||
		!slices.Equal(a.App.Citations, b.App.Citations) {
		return false
	}

	// Input fields consumed by claims reading and folding.
	return a.Input.PersonFact == b.Input.PersonFact &&
		slices.Equal(a.Input.MainSpaceNames, b.Input.MainSpaceNames)
}

func dedupClaimGroupReadingsWithHash(groups []ClaimGroupReading, hashFn func(ClaimGroupReading) uint64) []ClaimGroupReading {
	if len(groups) < 2 {
		return groups
	}
	// Small containers: direct structural comparison avoids allocating a bucket map.
	if len(groups) <= 8 {
		out := make([]ClaimGroupReading, 0, len(groups))
		for i := range groups {
			g := groups[i]
			dup := false
			for j := range out {
				if claimGroupReadingsEqual(out[j], g) {
					dup = true
					break
				}
			}
			if !dup {
				out = append(out, g)
			}
		}
		return out
	}

	out := make([]ClaimGroupReading, 0, len(groups))
	buckets := make(map[uint64]int, len(groups))
	var overflow map[uint64][]int
	for i := range groups {
		g := groups[i]
		h := hashFn(g)
		if firstIdx, ok := buckets[h]; ok {
			if claimGroupReadingsEqual(out[firstIdx], g) {
				continue
			}
			dup := false
			for _, idx := range overflow[h] {
				if claimGroupReadingsEqual(out[idx], g) {
					dup = true
					break
				}
			}
			if dup {
				continue
			}
			if overflow == nil {
				overflow = make(map[uint64][]int, 2)
			}
			overflow[h] = append(overflow[h], len(out))
			out = append(out, g)
			continue
		}
		buckets[h] = len(out)
		out = append(out, g)
	}
	return out
}
