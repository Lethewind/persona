package hub

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/errreport"
)

// The categories an error bucket can name, the "category" of its view; errorBucketOf picks one of them.
const (
	errorHTTP5xx = "http_5xx"
	errorPanic   = "panic"
	errorRelay   = "relay"
	errorBus     = "bus"
	errorOther   = "other"

	hubErrorBucketLimit = 30
)

// Only a known category, a registered route template and a status can be retained from a log message.
type errorBucketKey struct {
	category string
	route    string
	status   int
}

type errorBucketWindow struct {
	lastAt time.Time
	hours  [hubErrorHours]errorBucketHour
}

type errorBucketHour struct {
	lastAt time.Time
	count  int
}

type errorSummaryView struct {
	Errors      int               `json:"errors"`
	ErrorsHours int               `json:"errors_hours"`
	Buckets     []errorBucketView `json:"buckets"`
}

type errorBucketView struct {
	Category string    `json:"category"`
	Route    string    `json:"route"`
	Status   int       `json:"status,omitempty"`
	Count    int       `json:"count"`
	LastAt   time.Time `json:"last_at"`
}

// addBucket records a group under the same lock and hour as the total. Even when all the
// group slots are occupied, every error is counted in the total.
func (c *errorCount) addBucket(now time.Time, hour int64, key errorBucketKey) {
	bucket := c.buckets[key]
	if bucket == nil {
		if len(c.buckets) == hubErrorBucketLimit {
			c.pruneBuckets(hour)
			if len(c.buckets) == hubErrorBucketLimit {
				return
			}
		}
		if c.buckets == nil {
			c.buckets = make(map[errorBucketKey]*errorBucketWindow)
		}
		bucket = &errorBucketWindow{}
		c.buckets[key] = bucket
	}
	slot := &bucket.hours[hour%hubErrorHours]
	if errorHourAt(slot.lastAt) != hour {
		*slot = errorBucketHour{}
	}
	slot.count++
	if now.After(slot.lastAt) {
		slot.lastAt = now
	}
	if now.After(bucket.lastAt) {
		bucket.lastAt = now
	}
}

func (c *errorCount) pruneBuckets(hour int64) {
	for key, bucket := range c.buckets {
		if errorHourAt(bucket.lastAt) <= hour-hubErrorHours {
			delete(c.buckets, key)
		}
	}
}

func (c *errorCount) summary(now time.Time) errorSummaryView {
	hour := errorHourAt(now)
	buckets := make([]errorBucketView, 0, hubErrorBucketLimit)
	c.mu.Lock()
	total := c.total(hour)
	c.pruneBuckets(hour)
	for key, window := range c.buckets {
		bucket := errorBucketView{Category: key.category, Route: key.route, Status: key.status}
		for _, slot := range window.hours {
			if slot.count > 0 && inErrorWindow(errorHourAt(slot.lastAt), hour) {
				bucket.Count += slot.count
				if slot.lastAt.After(bucket.LastAt) {
					bucket.LastAt = slot.lastAt
				}
			}
		}
		if bucket.Count > 0 {
			bucket.LastAt = bucket.LastAt.UTC()
			buckets = append(buckets, bucket)
		}
	}
	c.mu.Unlock()
	slices.SortFunc(buckets, func(a, b errorBucketView) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), b.LastAt.Compare(a.LastAt),
			cmp.Compare(a.Category, b.Category), cmp.Compare(a.Route, b.Route), cmp.Compare(a.Status, b.Status))
	})
	return errorSummaryView{Errors: total, ErrorsHours: hubErrorHours, Buckets: buckets}
}

func (h *Hub) hubErrorSummary(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, h.errs.count.summary(time.Now()))
}

func (h *Hub) errorBucketOf(message string) errorBucketKey {
	if method, path, status := errreport.RequestLog(message); status >= 500 {
		return errorBucketKey{category: errorHTTP5xx, route: h.errorRoute(method, path), status: status}
	}
	if rest, ok := strings.CutPrefix(message, errreport.Reported+" handler "); ok {
		where, _, _ := strings.Cut(rest, ": ")
		method, path, _ := strings.Cut(where, " ")
		return errorBucketKey{category: errorPanic, route: h.errorRoute(method, path)}
	}
	if path, ok := strings.CutPrefix(message, "sharing handler failed on "); ok {
		return errorBucketKey{category: errorPanic, route: h.errorRoute(http.MethodGet, path)}
	}
	switch {
	case strings.HasPrefix(message, "bus: "), strings.Contains(message, "component=bus"):
		return errorBucketKey{category: errorBus}
	case strings.HasPrefix(message, "relay: "), strings.HasPrefix(message, "relay "):
		return errorBucketKey{category: errorRelay}
	default:
		return errorBucketKey{category: errorOther}
	}
}

// errorRoute uses the same credential-bearing prefixes as requestLogPath. For the API it
// returns only a method-qualified ServeMux registration. An unknown path has no template.
func (h *Hub) errorRoute(method, path string) string {
	path, _, _ = strings.Cut(path, "?")
	switch {
	case strings.HasPrefix(path, "/share/"):
		return "GET /share/{capability}"
	case strings.HasPrefix(path, publicSharePrefix):
		return "GET " + publicSharePrefix + "{capability}"
	case path == installScriptPath+"<code>/docker":
		return "GET " + installScriptPath + "{code}/docker"
	case strings.HasPrefix(path, installScriptPath):
		return "GET " + installScriptPath + "{code}"
	}
	if h.apiMux == nil || !strings.HasPrefix(path, "/api/v1/") {
		return ""
	}
	u, err := url.ParseRequestURI(path)
	if err != nil {
		return ""
	}
	_, pattern := h.apiMux.Handler(&http.Request{Method: method, URL: u})
	verb, template, ok := strings.Cut(pattern, " ")
	// A redirect can give Handler an input-derived path. A route must start with
	// the registered method, or GET when net/http matches HEAD using GET.
	if !ok || !strings.HasPrefix(template, "/api/v1/") || (verb != method && !(method == http.MethodHead && verb == http.MethodGet)) {
		return ""
	}
	return pattern
}
