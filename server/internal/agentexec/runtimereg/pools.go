package runtimereg

import "strings"

// Worker-pool report validation and bounded retention (#23413). A runtime that
// runs its sessions in a bounded worker pool pushes runtime.pools; the node keeps
// the last report per connection and reports every pool with its launchers in
// the metrics sample so the hub's admission gate can hold a start back while
// the pool is full. The validation and trim rule lives here, free of the
// connection kernel: a report keeps only well-formed pools and at most
// MaxPoolReports of them.

// MaxPoolReports bounds one runtime's report; a runtime has one or two pools.
const MaxPoolReports = 8

// MaxPoolNameLength bounds a pool name; longer names are not well formed.
const MaxPoolNameLength = 64

// PoolReport is one pool as a runtime reports it. The node wire DTO is an alias
// of this record so JSON decoding and the registry share the same shape.
type poolReport struct {
	Name    string `json:"name"`
	Limit   int    `json:"limit"`
	Busy    int    `json:"busy"`
	Waiting int    `json:"waiting"`
}

// PoolReport is the exported name of the pool report record.
type PoolReport = poolReport

// CleanPoolReports keeps the well-formed pools of a report: a name, a positive
// limit and no negative count. Names are trimmed, and the first
// MaxPoolReports well-formed pools in report order are kept.
func CleanPoolReports(in []PoolReport) []PoolReport {
	var out []PoolReport
	for _, p := range in {
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" || len(p.Name) > MaxPoolNameLength || p.Limit <= 0 || p.Busy < 0 || p.Waiting < 0 {
			continue
		}
		out = append(out, p)
		if len(out) == MaxPoolReports {
			break
		}
	}
	return out
}
