package personaltodos

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

type revisionProbePort struct {
	modapi.PersonalTodoPort
	mu          sync.Mutex
	items       []modapi.PersonalTodo
	extItems    []modapi.PersonalTodo
	loc         *time.Location
	rev         string
	extHasRev   bool
	extErr      error
	listCalls   atomic.Int32
	midListBump bool
	nextID      int
}

func (p *revisionProbePort) List(ctx context.Context) ([]modapi.PersonalTodo, error) {
	p.listCalls.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.midListBump {
		p.midListBump = false
		p.rev += ".mid"
	}
	if modapi.PersonalTodoExtensionScope(ctx) {
		if p.extErr != nil {
			return nil, p.extErr
		}
		if p.extItems != nil {
			out := make([]modapi.PersonalTodo, len(p.extItems))
			copy(out, p.extItems)
			return out, nil
		}
	}
	out := make([]modapi.PersonalTodo, len(p.items))
	copy(out, p.items)
	return out, nil
}

func (p *revisionProbePort) ListRevision(ctx context.Context) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if modapi.PersonalTodoExtensionScope(ctx) && !p.extHasRev {
		return "", false
	}
	if p.rev == "" {
		return "", false
	}
	return p.rev, true
}

func (p *revisionProbePort) Location(context.Context) *time.Location {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loc == nil {
		return time.UTC
	}
	return p.loc
}

func (p *revisionProbePort) Create(_ context.Context, title, notes string, _ modapi.PersonalTodoPlan) (modapi.PersonalTodo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nextID++
	item := modapi.PersonalTodo{
		ID:        modapi.PersonalTodoID("pt_" + string(rune('a'+p.nextID))),
		Title:     title,
		Notes:     notes,
		CreatedAt: time.Date(2026, 12, 8, 10, p.nextID, 0, 0, time.UTC),
	}
	p.items = append(p.items, item)
	p.rev += ".c"
	return item, nil
}

func (p *revisionProbePort) Edit(_ context.Context, id modapi.PersonalTodoID, edit modapi.PersonalTodoEdit) (modapi.PersonalTodo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID == id {
			if edit.Title != nil {
				p.items[i].Title = *edit.Title
			}
			p.rev += ".e"
			return p.items[i], nil
		}
	}
	return modapi.PersonalTodo{}, modapi.ErrPersonalTodoNotFound
}

func (p *revisionProbePort) Delete(_ context.Context, id modapi.PersonalTodoID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID == id {
			p.items = append(p.items[:i], p.items[i+1:]...)
			p.rev += ".d"
			return nil
		}
	}
	return modapi.ErrPersonalTodoNotFound
}

func getItemsWithHeaders(t *testing.T, h http.Handler, role, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, modapi.PersonalTodosPath+"/items", nil)
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func newControlledService(port modapi.PersonalTodoPort, clock *time.Time, mu *sync.Mutex) (*http.ServeMux, service) {
	s := service{
		port:  port,
		logf:  func(string, ...any) {},
		etags: newListETagState(),
		now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return *clock
		},
	}
	s.rev, _ = port.(personalTodoListRevision)
	mux := http.NewServeMux()
	const items = modapi.PersonalTodosPath + "/items"
	mux.HandleFunc("GET "+items, s.readRoute(s.list))
	mux.HandleFunc("POST "+items, s.writeRoute(s.create))
	mux.HandleFunc("PATCH "+items+"/{id}", s.writeRoute(s.edit))
	mux.HandleFunc("DELETE "+items+"/{id}", s.ownerRoute(s.delete))
	return mux, s
}

func TestListETag304HitSkipsHydrationAndSerialization(t *testing.T) {
	var mu sync.Mutex
	now := parseTime(t, "2026-12-08T10:00:00Z")
	due := parseTime(t, "2026-12-08T18:00:00Z")
	port := &revisionProbePort{
		loc: time.UTC,
		rev: "inst.1.0.1.1.UTC.sr1",
		items: []modapi.PersonalTodo{
			{ID: "t1", Title: "Groceries", CreatedAt: now, DueAt: modapi.PersonalTodoTimeOf(&due)},
		},
	}
	mux, _ := newControlledService(port, &now, &mu)

	first := getItemsWithHeaders(t, mux, "full", "")
	if first.Code != http.StatusOK {
		t.Fatalf("first status=%d body=%s", first.Code, first.Body.String())
	}
	tag := first.Header().Get("ETag")
	if tag == "" {
		t.Fatal("missing ETag header on 200 response")
	}
	if got := first.Header().Get("Cache-Control"); got != "private, no-cache" {
		t.Fatalf("Cache-Control=%q, want private, no-cache", got)
	}
	if calls := port.listCalls.Load(); calls != 1 {
		t.Fatalf("listCalls after cold read = %d, want 1", calls)
	}

	// Matching If-None-Match hits 304 without calling port.List or serializing JSON.
	second := getItemsWithHeaders(t, mux, "full", tag)
	if second.Code != http.StatusNotModified {
		t.Fatalf("second status=%d body=%s, want 304", second.Code, second.Body.String())
	}
	if second.Body.Len() != 0 {
		t.Fatalf("304 response wrote body: %q", second.Body.String())
	}
	if got := second.Header().Get("ETag"); got != tag {
		t.Fatalf("304 ETag=%q, want %q", got, tag)
	}
	if calls := port.listCalls.Load(); calls != 1 {
		t.Fatalf("listCalls after 304 hit = %d, want 1 (must skip hydration)", calls)
	}

	// Concurrent 304 hits stay race-free and never re-hydrate.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := getItemsWithHeaders(t, mux, "full", `"other", `+tag)
			if rec.Code != http.StatusNotModified {
				t.Errorf("concurrent 304 status=%d, want 304", rec.Code)
			}
		}()
	}
	wg.Wait()
	if calls := port.listCalls.Load(); calls != 1 {
		t.Fatalf("listCalls after concurrent 304s = %d, want 1", calls)
	}
}

func TestListETagWriteInvalidation(t *testing.T) {
	var mu sync.Mutex
	now := parseTime(t, "2026-12-08T10:00:00Z")
	port := &revisionProbePort{
		loc:   time.UTC,
		rev:   "inst.1",
		items: []modapi.PersonalTodo{{ID: "t1", Title: "One", CreatedAt: now}},
	}
	mux, _ := newControlledService(port, &now, &mu)

	r1 := getItemsWithHeaders(t, mux, "full", "")
	tag1 := r1.Header().Get("ETag")
	if tag1 == "" {
		t.Fatal("missing initial ETag")
	}

	// Write through HTTP POST invalidates the ETag even before checking portRev.
	req := httptest.NewRequest(http.MethodPost, modapi.PersonalTodosPath+"/items", strings.NewReader(`{"title":"Two"}`))
	req.Header.Set(assistantwire.RoleHeader, "full")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}

	r2 := getItemsWithHeaders(t, mux, "full", tag1)
	if r2.Code != http.StatusOK {
		t.Fatalf("after create status=%d, want 200", r2.Code)
	}
	tag2 := r2.Header().Get("ETag")
	if tag2 == "" || tag2 == tag1 {
		t.Fatalf("ETag did not change after create: %q vs %q", tag2, tag1)
	}
	var body listResponse
	if err := json.Unmarshal(r2.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != 2 {
		t.Fatalf("items=%d, want 2", len(body.Items))
	}

	// Out-of-band port revision bump also invalidates cached ETag.
	port.mu.Lock()
	port.rev = "inst.99"
	port.mu.Unlock()

	r3 := getItemsWithHeaders(t, mux, "full", tag2)
	if r3.Code != http.StatusOK {
		t.Fatalf("after out-of-band rev bump status=%d, want 200", r3.Code)
	}
	if r3.Header().Get("ETag") == tag2 {
		t.Fatalf("ETag stayed %q after revision bump", tag2)
	}
}

func TestListETagExtensionVsFullScopeIsolation(t *testing.T) {
	var mu sync.Mutex
	now := parseTime(t, "2026-12-08T10:00:00Z")
	port := &revisionProbePort{
		loc:       time.UTC,
		rev:       "inst.1",
		extHasRev: true,
		items: []modapi.PersonalTodo{
			{ID: "public", Title: "Public", CreatedAt: now},
			{ID: "secret", Title: "Hidden from extensions", CreatedAt: now.Add(-time.Minute)},
		},
		extItems: []modapi.PersonalTodo{
			{ID: "public", Title: "Public", CreatedAt: now},
		},
	}
	mux, _ := newControlledService(port, &now, &mu)

	fullResp := getItemsWithHeaders(t, mux, "full", "")
	extResp := getItemsWithHeaders(t, mux, "extension", "")
	fullTag := fullResp.Header().Get("ETag")
	extTag := extResp.Header().Get("ETag")
	if fullTag == "" || extTag == "" {
		t.Fatalf("missing ETags: full=%q ext=%q", fullTag, extTag)
	}
	if fullTag == extTag {
		t.Fatalf("full and extension ETags collided: %q", fullTag)
	}

	// Extension sending full's ETag must never receive 304.
	cross1 := getItemsWithHeaders(t, mux, "extension", fullTag)
	if cross1.Code != http.StatusOK {
		t.Fatalf("extension with full ETag got %d, want 200", cross1.Code)
	}
	if strings.Contains(cross1.Body.String(), "secret") {
		t.Fatalf("extension leaked hidden item: %s", cross1.Body.String())
	}

	// Full sending extension's ETag must never receive 304.
	cross2 := getItemsWithHeaders(t, mux, "full", extTag)
	if cross2.Code != http.StatusOK {
		t.Fatalf("full with extension ETag got %d, want 200", cross2.Code)
	}
	if !strings.Contains(cross2.Body.String(), "secret") {
		t.Fatalf("full missed owner item: %s", cross2.Body.String())
	}

	// Each scope still hits 304 with its own ETag.
	if rec := getItemsWithHeaders(t, mux, "full", fullTag); rec.Code != http.StatusNotModified {
		t.Fatalf("full own ETag status=%d, want 304", rec.Code)
	}
	if rec := getItemsWithHeaders(t, mux, "extension", extTag); rec.Code != http.StatusNotModified {
		t.Fatalf("extension own ETag status=%d, want 304", rec.Code)
	}

	// When extension has no pre-hydration revision (mirroring personalTodoPort fail-closed),
	// extension still gets 304 on unchanged payload and fails closed with 503 if store errors.
	port.mu.Lock()
	port.extHasRev = false
	port.mu.Unlock()

	extLive := getItemsWithHeaders(t, mux, "extension", "")
	extLiveTag := extLive.Header().Get("ETag")
	if extLive.Code != http.StatusOK || extLiveTag == "" || extLiveTag == fullTag {
		t.Fatalf("extension live read: status=%d tag=%q fullTag=%q", extLive.Code, extLiveTag, fullTag)
	}
	if rec := getItemsWithHeaders(t, mux, "extension", extLiveTag); rec.Code != http.StatusNotModified {
		t.Fatalf("extension live 304 status=%d, want 304", rec.Code)
	}
	port.mu.Lock()
	port.extErr = modapi.ErrPersonalTodoUnavailable
	port.mu.Unlock()
	if rec := getItemsWithHeaders(t, mux, "extension", extLiveTag); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("extension fail-closed status=%d, want 503", rec.Code)
	}
}

func TestListETagDayTimezoneAndDueBoundaryRollover(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no tzdata for America/New_York:", err)
	}

	var mu sync.Mutex
	now := parseTime(t, "2026-12-08T13:59:59Z")
	snoozeUntil := parseTime(t, "2026-12-08T14:00:00Z")
	dueAt := parseTime(t, "2026-12-08T18:00:00Z")
	port := &revisionProbePort{
		loc: time.UTC,
		rev: "inst.1",
		items: []modapi.PersonalTodo{
			{ID: "snoozed", Title: "Wake", CreatedAt: now, DueDate: "2026-12-08", SomedayUntil: modapi.PersonalTodoTimeOf(&snoozeUntil)},
			{ID: "timed", Title: "Evening", CreatedAt: now.Add(-time.Minute), DueAt: modapi.PersonalTodoTimeOf(&dueAt)},
		},
	}
	mux, _ := newControlledService(port, &now, &mu)

	r1 := getItemsWithHeaders(t, mux, "full", "")
	tag1 := r1.Header().Get("ETag")
	if r1.Code != http.StatusOK || tag1 == "" {
		t.Fatalf("r1 status=%d tag=%q", r1.Code, tag1)
	}

	// Same second before SomedayUntil boundary -> 304 without hydration.
	if rec := getItemsWithHeaders(t, mux, "full", tag1); rec.Code != http.StatusNotModified {
		t.Fatalf("before someday boundary status=%d, want 304", rec.Code)
	}

	// Cross SomedayUntil boundary (within same day and timezone) -> 200 with updated due groups.
	mu.Lock()
	now = parseTime(t, "2026-12-08T14:00:00Z")
	mu.Unlock()
	r2 := getItemsWithHeaders(t, mux, "full", tag1)
	if r2.Code != http.StatusOK {
		t.Fatalf("at someday boundary status=%d, want 200", r2.Code)
	}
	tag2 := r2.Header().Get("ETag")
	if tag2 == tag1 {
		t.Fatalf("ETag did not change at SomedayUntil boundary: %q", tag2)
	}

	// Cross DueAt boundary (still same day and timezone) -> 200 and item moves to overdue.
	mu.Lock()
	now = parseTime(t, "2026-12-08T18:00:00Z")
	mu.Unlock()
	r3 := getItemsWithHeaders(t, mux, "full", tag2)
	if r3.Code != http.StatusOK {
		t.Fatalf("at due_at boundary status=%d, want 200", r3.Code)
	}
	tag3 := r3.Header().Get("ETag")
	if tag3 == tag2 {
		t.Fatalf("ETag did not change at DueAt boundary: %q", tag3)
	}
	var body3 listResponse
	if err := json.Unmarshal(r3.Body.Bytes(), &body3); err != nil {
		t.Fatal(err)
	}
	if len(body3.Due.Groups[0].TodoIds) != 1 || body3.Due.Groups[0].TodoIds[0] != "timed" {
		t.Fatalf("overdue=%v, want [timed]", body3.Due.Groups[0].TodoIds)
	}

	// Switch timezone (UTC -> America/New_York) at the same instant -> 200 with new zone and ETag.
	port.mu.Lock()
	port.loc = ny
	port.mu.Unlock()
	r4 := getItemsWithHeaders(t, mux, "full", tag3)
	if r4.Code != http.StatusOK {
		t.Fatalf("after timezone change status=%d, want 200", r4.Code)
	}
	tag4 := r4.Header().Get("ETag")
	if tag4 == tag3 {
		t.Fatalf("ETag did not change after timezone switch: %q", tag4)
	}
	var body4 listResponse
	if err := json.Unmarshal(r4.Body.Bytes(), &body4); err != nil {
		t.Fatal(err)
	}
	if body4.Due.Zone != "America/New_York" {
		t.Fatalf("due.zone=%q, want America/New_York", body4.Due.Zone)
	}

	// Roll over calendar day in America/New_York -> 200 with new ETag.
	mu.Lock()
	now = parseTime(t, "2026-12-09T05:00:01Z") // 00:00:01 EST on Dec 9
	mu.Unlock()
	r5 := getItemsWithHeaders(t, mux, "full", tag4)
	if r5.Code != http.StatusOK {
		t.Fatalf("after day rollover status=%d, want 200", r5.Code)
	}
	if r5.Header().Get("ETag") == tag4 {
		t.Fatalf("ETag did not change after day rollover: %q", tag4)
	}
}

func TestListETagDoesNotCacheConcurrentRevisionRace(t *testing.T) {
	var mu sync.Mutex
	now := parseTime(t, "2026-12-08T10:00:00Z")
	port := &revisionProbePort{
		loc:         time.UTC,
		rev:         "inst.1",
		midListBump: true,
		items:       []modapi.PersonalTodo{{ID: "t1", Title: "One", CreatedAt: now}},
	}
	mux, _ := newControlledService(port, &now, &mu)

	r1 := getItemsWithHeaders(t, mux, "full", "")
	if r1.Code != http.StatusOK {
		t.Fatalf("r1 status=%d", r1.Code)
	}
	tag1 := r1.Header().Get("ETag")
	// Because rev changed mid-List, the racing snapshot was not cached under the old rev;
	// the next read re-hydrates at the settled rev and emits a fresh revision ETag.
	r2 := getItemsWithHeaders(t, mux, "full", tag1)
	if r2.Code != http.StatusOK {
		t.Fatalf("r2 status=%d, want 200 after mid-list revision race", r2.Code)
	}
	if port.listCalls.Load() != 2 {
		t.Fatalf("listCalls=%d, want 2", port.listCalls.Load())
	}
}

func TestListDayBucketNilLocationUsesUTC(t *testing.T) {
	now := time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC)
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no tzdata for America/New_York:", err)
	}

	const want = "2026-12-31|UTC|0"
	if got := listDayBucket(now, nil); got != want {
		t.Fatalf("listDayBucket(now, nil) = %q, want %q", got, want)
	}
	if got := listDayBucket(now.In(ny), nil); got != want {
		t.Fatalf("listDayBucket(now.In(ny), nil) = %q, want %q", got, want)
	}
	if got, utcGot := listDayBucket(now.In(ny), nil), listDayBucket(now, time.UTC); got != utcGot {
		t.Fatalf("listDayBucket(now.In(ny), nil) = %q, want %q", got, utcGot)
	}
}
