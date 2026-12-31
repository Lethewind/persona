package inboxread_test

import (
	"fmt"
	"maps"
	"math"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
)

// referenceClone is the plain kernel Clone started from: it rebuilds every exported field through reflection and has no
// plan to get wrong. Clone must give the same copy.
func referenceClone[T any](in T) T {
	v := reflect.ValueOf(in)
	if !v.IsValid() {
		return in
	}
	return referenceCopy(v).Interface().(T)
}

func referenceCopy(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		cp := reflect.New(v.Elem().Type())
		cp.Elem().Set(referenceCopy(v.Elem()))
		return cp
	case reflect.Interface:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		cp := reflect.New(v.Type()).Elem()
		cp.Set(referenceCopy(v.Elem()))
		return cp
	case reflect.Struct:
		cp := reflect.New(v.Type()).Elem()
		cp.Set(v)
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				cp.Field(i).Set(referenceCopy(v.Field(i)))
			}
		}
		return cp
	case reflect.Slice:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		cp := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			cp.Index(i).Set(referenceCopy(v.Index(i)))
		}
		return cp
	case reflect.Map:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		cp := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			cp.SetMapIndex(referenceCopy(it.Key()), referenceCopy(it.Value()))
		}
		return cp
	case reflect.Array:
		cp := reflect.New(v.Type()).Elem()
		for i := range v.Len() {
			cp.Index(i).Set(referenceCopy(v.Index(i)))
		}
		return cp
	default:
		return v
	}
}

// picture writes a value out in full: types, nil or empty, length, capacity, content, unexported fields, and where each
// reference points. Two copies of one source are the same copy when their pictures are.
type picture struct {
	source  map[uintptr]bool // what the source reaches; nil while the source itself is drawn
	reached map[uintptr]int
	kinds   map[string]int // how often each case came up, so that a test can tell it was not vacuous
}

// drawSource draws a source with its real addresses, so a second drawing shows any write to it.
func drawSource(v reflect.Value) (string, map[uintptr]bool) {
	p := &picture{reached: map[uintptr]int{}, kinds: map[string]int{}}
	text := p.draw(v)
	reached := map[uintptr]bool{}
	for addr := range p.reached {
		reached[addr] = true
	}
	return text, reached
}

// drawCopy draws a copy against its source: memory still shared shows its address, memory of its own only that it is.
func drawCopy(v reflect.Value, source map[uintptr]bool) (string, map[string]int) {
	p := &picture{source: source, reached: map[uintptr]int{}, kinds: map[string]int{}}
	text := p.draw(v)
	twice := 0 // the source may point at one thing twice; a copy never does
	for addr, n := range p.reached {
		if !source[addr] && n > 1 {
			twice++
		}
	}
	return fmt.Sprintf("%s\nreached twice: %d", text, twice), p.kinds
}

func (p *picture) draw(v reflect.Value) string {
	var b strings.Builder
	b.WriteString(v.Type().String())
	switch v.Kind() {
	case reflect.Pointer:
		if p.ref(&b, v, v.Type().Elem().Size()) {
			b.WriteString(p.draw(v.Elem()))
		}
	case reflect.Interface:
		if v.IsNil() {
			b.WriteString("=nil")
		} else {
			b.WriteString("=" + p.draw(v.Elem()))
		}
	case reflect.Slice:
		if p.ref(&b, v, uintptr(v.Cap())*v.Type().Elem().Size()) {
			fmt.Fprintf(&b, " len %d cap %d", v.Len(), v.Cap())
			p.kinds[fmt.Sprintf("slice empty=%v", v.Len() == 0)]++
			for i := range v.Len() {
				b.WriteString("\n" + p.draw(v.Index(i)))
			}
		}
	case reflect.Map:
		if p.ref(&b, v, 1) {
			p.kinds[fmt.Sprintf("map empty=%v", v.Len() == 0)]++
			var entries []string
			for it := v.MapRange(); it.Next(); {
				entries = append(entries, "\n"+p.draw(it.Key())+" -> "+p.draw(it.Value()))
			}
			slices.Sort(entries)
			fmt.Fprintf(&b, " len %d%s", v.Len(), strings.Join(entries, ""))
		}
	case reflect.Array:
		for i := range v.Len() {
			b.WriteString("\n" + p.draw(v.Index(i)))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			b.WriteString("\n." + v.Type().Field(i).Name + " " + p.draw(v.Field(i)))
		}
	case reflect.Chan, reflect.Func:
		fmt.Fprintf(&b, "@%#x", v.Pointer())
	default:
		fmt.Fprintf(&b, "=%q", fmt.Sprint(v))
	}
	return b.String()
}

// ref draws where v points, to size bytes, and says whether what is there still has to be drawn.
func (p *picture) ref(b *strings.Builder, v reflect.Value, size uintptr) bool {
	kind := v.Kind().String()
	if v.IsNil() {
		p.kinds[kind+" nil"]++
		b.WriteString("=nil")
		return false
	}
	if size == 0 { // all such references may point at the same place
		b.WriteString("@none")
		return true
	}
	addr := v.Pointer()
	p.reached[addr]++
	if p.source == nil || p.source[addr] {
		p.kinds[kind+" shared"]++
		fmt.Fprintf(b, "@%#x", addr)
		return p.source == nil
	}
	p.kinds[kind+" own"]++
	b.WriteString("@own")
	return true
}

// filler sets every field of a value at random, the unexported ones too.
type filler struct {
	r       *rand.Rand
	deepest int // references further down stay nil
	made    map[reflect.Type][]reflect.Value
}

func newFiller(seed int64, deepest int) *filler {
	return &filler{r: rand.New(rand.NewSource(seed)), deepest: deepest, made: map[reflect.Type][]reflect.Value{}}
}

func (f *filler) fill(v reflect.Value, depth int) {
	switch at := v.Addr().Interface().(type) {
	case *time.Time:
		*at = time.Unix(f.r.Int63n(2e9), f.r.Int63n(1e9))
		if zone := f.zone(); zone != nil {
			*at = at.In(zone)
		}
		return
	case **time.Location:
		*at = f.zone()
		return
	case *func():
		if f.r.Intn(2) == 0 {
			*at = func() {}
		}
		return
	}
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(f.r.Intn(2) == 0)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(f.r.Int63n(100))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		v.SetUint(uint64(f.r.Intn(100)))
	case reflect.Float32, reflect.Float64:
		v.SetFloat([]float64{0, math.Copysign(0, -1), math.NaN(), 1.5, -3}[f.r.Intn(5)])
	case reflect.String:
		v.SetString(strings.Repeat(string(rune('a'+f.r.Intn(4))), f.r.Intn(3)))
	case reflect.Chan:
		v.Set(reflect.MakeChan(v.Type(), 1))
	case reflect.Pointer:
		if made := f.made[v.Type()]; len(made) > 0 && f.r.Intn(6) == 0 {
			v.Set(made[f.r.Intn(len(made))])
		} else if depth < f.deepest && f.r.Intn(4) > 0 {
			to := reflect.New(v.Type().Elem())
			f.fill(to.Elem(), depth+1)
			v.Set(to)
			f.made[v.Type()] = append(f.made[v.Type()], to.Convert(v.Type()))
		}
	case reflect.Interface:
		if depth >= f.deepest || f.r.Intn(5) == 0 {
			return
		}
		if held := reflect.New(heldTypes[f.r.Intn(len(heldTypes))]).Elem(); held.Type().Implements(v.Type()) {
			f.fill(held, depth+1)
			v.Set(held)
		}
	case reflect.Slice:
		n := f.r.Intn(5) - 1
		if n == 3 && f.r.Intn(8) == 0 {
			n = 12 // a long one now and then: every element has to be visited
		}
		if n >= 0 && depth < f.deepest {
			v.Set(reflect.MakeSlice(v.Type(), n, n+f.r.Intn(3)))
			for i := range n {
				f.fill(v.Index(i), depth+1)
			}
		}
	case reflect.Map:
		if n := f.r.Intn(5) - 1; n >= 0 && depth < f.deepest {
			v.Set(reflect.MakeMap(v.Type()))
			for range n {
				key, held := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
				f.fill(key, depth+1)
				f.fill(held, depth+1)
				if key.Comparable() {
					v.SetMapIndex(key, held)
				}
			}
		}
	case reflect.Array:
		for i := range v.Len() {
			f.fill(v.Index(i), depth+1)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			field := v.Field(i)
			f.fill(reflect.NewAt(field.Type(), field.Addr().UnsafePointer()).Elem(), depth+1)
		}
	}
}

func (f *filler) zone() *time.Location {
	return []*time.Location{nil, time.UTC, time.FixedZone("east", 8*3600)}[f.r.Intn(3)]
}

type (
	leaf struct {
		N    int
		Tags []string
	}
	namedPointer *leaf
	namedSlice   []*leaf
	namedMap     map[string]namedSlice
	stringMap    map[string]string

	// tree and forest contain themselves.
	tree struct {
		Name   string
		Next   *tree
		Kids   []tree
		Pairs  *[2]tree
		ByName map[string]*tree
		Any    any
		up     *tree
	}
	forest []forest

	hiddenBase struct {
		Items []int
		Leaf  *leaf
	}
	hiddenPointerBase struct{ Items []int }
	OpenBase          struct{ Items []int }
	OpenPointerBase   struct{ Items []int }
	// embeds has the same field, Items, behind embedded types a copy follows and embedded types it does not.
	embeds struct {
		hiddenBase
		*hiddenPointerBase
		OpenBase
		*OpenPointerBase
		plain hiddenBase
		array [2]*leaf
		Open  hiddenBase
	}

	// opaque has references, none of which a copy follows.
	opaque struct {
		N     int
		tags  []string
		leaf  *leaf
		boxed any
	}

	named struct {
		Pointer namedPointer
		Slice   namedSlice
		Map     namedMap
		Strings stringMap
		Any     any
		Text    fmt.Stringer
	}

	keyed struct {
		ByPointer map[*leaf]string
		ByNamed   map[namedPointer]*leaf
		ByAny     map[any]any
		ByArray   map[[2]*leaf]leaf
		ByStruct  map[struct{ To *leaf }][]int
		ByFloat   map[float64]*leaf
	}

	odd struct {
		Zero      *struct{}
		Zeros     []struct{}
		Set       map[string]struct{}
		ByZero    map[*struct{}]int
		None      [0]*leaf
		Fixed     [3]int
		Leaves    [2]*leaf
		Nested    [2][2]leaf
		Slices    [2][]int
		PP        **leaf
		Of        []*[]*leaf
		Opaque    opaque
		Opaques   []opaque
		OpaqueRef *opaque
		Chan      chan int
		Func      func()
		At        time.Time
		AtRef     *time.Time
		Times     []time.Time
		Zone      *time.Location
		_         int
	}
)

func (l *leaf) String() string { return fmt.Sprint(l.N) }

func (o opaque) String() string { return fmt.Sprint(o.N) }

// heldTypes are what an interface may hold.
var heldTypes = []reflect.Type{
	reflect.TypeFor[int](), reflect.TypeFor[string](), reflect.TypeFor[struct{}](), reflect.TypeFor[*struct{}](),
	reflect.TypeFor[leaf](), reflect.TypeFor[*leaf](), reflect.TypeFor[**leaf](), reflect.TypeFor[[2]*leaf](), reflect.TypeFor[[2]int](),
	reflect.TypeFor[namedPointer](), reflect.TypeFor[namedSlice](), reflect.TypeFor[namedMap](), reflect.TypeFor[[]any](),
	reflect.TypeFor[opaque](), reflect.TypeFor[*opaque](), reflect.TypeFor[time.Time](), reflect.TypeFor[*tree](),
}

// checkClone compares Clone with the reference on random values of T, returning how often each case came up.
func checkClone[T any](t *testing.T, seeds int64, deepest int) map[string]int {
	t.Helper()
	kinds := map[string]int{}
	for seed := range seeds {
		var src T
		newFiller(seed, deepest).fill(reflect.ValueOf(&src).Elem(), 0)
		before, source := drawSource(reflect.ValueOf(&src).Elem())
		want, got := referenceClone(src), inboxread.Clone(src)
		wantText, _ := drawCopy(reflect.ValueOf(&want).Elem(), source)
		gotText, seen := drawCopy(reflect.ValueOf(&got).Elem(), source)
		if gotText != wantText {
			t.Fatalf("%T, seed %d: %s", src, seed, firstDifference(wantText, gotText))
		}
		if after, _ := drawSource(reflect.ValueOf(&src).Elem()); after != before {
			t.Fatalf("%T, seed %d: the source changed: %s", src, seed, firstDifference(before, after))
		}
		for kind, n := range seen {
			kinds[kind] += n
		}
	}
	return kinds
}

func firstDifference(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := range min(len(w), len(g)) {
		if w[i] != g[i] {
			return fmt.Sprintf("line %d is\n\t%s\nwant\n\t%s", i+1, g[i], w[i])
		}
	}
	return fmt.Sprintf("%d lines, want %d", len(g), len(w))
}

func needKinds(t *testing.T, kinds map[string]int, want ...string) {
	t.Helper()
	for _, kind := range want {
		if kinds[kind] == 0 {
			t.Errorf("no value had %q, so the comparison shows nothing about it; it had %v", kind, slices.Sorted(maps.Keys(kinds)))
		}
	}
}

// itemDepth reaches the mentions of an attempt's proposal, the deepest part of an item.
const itemDepth = 9

func TestCloneMatchesReferenceOnInboxItem(t *testing.T) {
	needKinds(t, checkClone[record.InboxItem](t, 150, itemDepth),
		"ptr nil", "ptr own", "ptr shared", "slice nil", "slice own", "slice shared", "slice empty=true", "slice empty=false",
		"map nil", "map own", "map empty=true", "map empty=false")
	checkClone[*record.InboxSuggestion](t, 60, itemDepth)
	checkClone[record.InboxSuggestionAttempt](t, 60, itemDepth)
}

// A named pointer type is not among the static types: the reference panics on it, as it makes an unnamed pointer. Held by a
// field, a map or an interface it is covered.
func TestCloneMatchesReferenceOnSmallTypes(t *testing.T) {
	const seeds, deepest, deepestTree = 400, 6, 4 // a tree grows about fivefold with every two levels
	for name, check := range map[string]func(*testing.T, int64, int) map[string]int{
		"tree": checkClone[tree], "tree pointer": checkClone[*tree], "forest": checkClone[forest],
		"embeds": checkClone[embeds], "opaque": checkClone[opaque], "opaque pointer": checkClone[*opaque],
		"named": checkClone[named], "named slice": checkClone[namedSlice], "named map": checkClone[namedMap],
		"keyed": checkClone[keyed], "odd": checkClone[odd], "array": checkClone[[3]*leaf], "plain array": checkClone[[3]int],
		"any": checkClone[any], "interface": checkClone[fmt.Stringer], "any map": checkClone[map[any]any],
		"time": checkClone[time.Time], "location": checkClone[*time.Location], "string": checkClone[string],
		"empty struct": checkClone[struct{}],
	} {
		t.Run(name, func(t *testing.T) {
			if strings.HasPrefix(name, "tree") {
				check(t, seeds, deepestTree)
			} else {
				check(t, seeds, deepest)
			}
		})
	}
}

func TestCloneOfInterfaceKeepsWhatItHolds(t *testing.T) {
	if got := inboxread.Clone[any](nil); got != nil {
		t.Errorf("nil any = %#v", got)
	}
	if got := inboxread.Clone[fmt.Stringer](nil); got != nil {
		t.Errorf("nil interface = %#v", got)
	}
	if got, ok := inboxread.Clone[fmt.Stringer]((*leaf)(nil)).(*leaf); !ok || got != nil {
		t.Errorf("typed nil in an interface = %#v, %v", got, ok)
	}
	src := map[string]any{"none": nil, "nil": (*leaf)(nil), "leaf": &leaf{N: 1}}
	got := inboxread.Clone(src)
	if none, ok := got["none"]; len(got) != 3 || !ok || none != nil {
		t.Errorf("a nil entry was lost: %#v", got)
	}
	if typed, ok := got["nil"].(*leaf); !ok || typed != nil {
		t.Errorf("typed nil entry = %#v", got["nil"])
	}
	if got["leaf"] == src["leaf"] {
		t.Error("the map's leaf is shared")
	}
}

// Many readers clone one item while each writes to its own copy, and all meet types nobody has cloned before.
func TestCloneConcurrently(t *testing.T) {
	var item record.InboxItem
	newFiller(7, itemDepth).fill(reflect.ValueOf(&item).Elem(), 0)
	before, source := drawSource(reflect.ValueOf(&item).Elem())
	want, _ := drawCopy(reflect.ValueOf(new(referenceClone(item))).Elem(), source)

	fresh := make([]any, 60)
	for i := range fresh {
		inner := reflect.StructOf([]reflect.StructField{{Name: fmt.Sprintf("Inner%d", i), Type: reflect.TypeFor[[]int]()}})
		v := reflect.New(reflect.StructOf([]reflect.StructField{
			{Name: fmt.Sprintf("N%d", i), Type: reflect.TypeFor[int]()}, {Name: "In", Type: inner}, {Name: "All", Type: reflect.SliceOf(inner)}})).Elem()
		v.Field(1).Field(0).Set(reflect.ValueOf([]int{i}))
		v.Field(2).Set(reflect.MakeSlice(v.Field(2).Type(), 1, 1))
		v.Field(2).Index(0).Field(0).Set(reflect.ValueOf([]int{i}))
		fresh[i] = v.Interface()
	}

	const readers = 8
	start, texts := make(chan struct{}), make([]string, readers)
	var wg sync.WaitGroup
	for reader := range readers {
		wg.Go(func() {
			<-start
			for _, src := range fresh {
				cp := reflect.ValueOf(inboxread.Clone(src))
				cp.Field(1).Field(0).Index(0).SetInt(-1)
				cp.Field(2).Index(0).Field(0).Index(0).SetInt(-1)
			}
			cp := inboxread.Clone(item)
			texts[reader], _ = drawCopy(reflect.ValueOf(&cp).Elem(), source)
			scribble(reflect.ValueOf(&cp).Elem())
		})
	}
	close(start)
	wg.Wait()

	for reader, got := range texts {
		if got != want {
			t.Errorf("reader %d: %s", reader, firstDifference(want, got))
		}
	}
	if after, _ := drawSource(reflect.ValueOf(&item).Elem()); after != before {
		t.Errorf("the item changed: %s", firstDifference(before, after))
	}
	for i, src := range fresh {
		if v := reflect.ValueOf(src); v.Field(1).Field(0).Index(0).Int() != int64(i) || v.Field(2).Index(0).Field(0).Index(0).Int() != int64(i) {
			t.Errorf("value %d changed: %v", i, src)
		}
	}
}

// scribble overwrites every number and text a copy reaches through exported fields.
func scribble(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString("scribbled")
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(-1)
	case reflect.Pointer:
		if !v.IsNil() {
			scribble(v.Elem())
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			scribble(v.Index(i))
		}
	case reflect.Map:
		for _, key := range v.MapKeys() {
			held := reflect.New(v.Type().Elem()).Elem()
			held.Set(v.MapIndex(key))
			scribble(held)
			v.SetMapIndex(key, held)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				scribble(v.Field(i))
			}
		}
	}
}
