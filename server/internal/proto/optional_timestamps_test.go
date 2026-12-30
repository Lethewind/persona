package proto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestOptionalTimestampsOmitZeroAndRoundTrip(t *testing.T) {
	ts := time.Date(2026, 12, 8, 10, 30, 0, 0, time.UTC)
	const tsRFC3339 = `"2026-12-08T10:30:00Z"`

	cases := []struct {
		name     string
		zero     any
		nonZero  any
		omitKeys []string
		checkRT  func(t *testing.T, rawZero, rawNonZero []byte)
	}{
		{
			name:     "Machine.LastSeen",
			zero:     Machine{ID: "m1", Name: "M1", Kind: "ssh", Icon: "laptop", Engine: "herdr", Engines: []Engine{}, EngineHosts: []string{"herdr"}, EngineDefault: "herdr"},
			nonZero:  Machine{ID: "m1", Name: "M1", Kind: "ssh", Icon: "laptop", LastSeen: ts, Engine: "herdr", Engines: []Engine{}, EngineHosts: []string{"herdr"}, EngineDefault: "herdr"},
			omitKeys: []string{"last_seen"},
			checkRT: func(t *testing.T, rawZero, rawNonZero []byte) {
				var z, nz Machine
				if err := json.Unmarshal(rawZero, &z); err != nil {
					t.Fatal(err)
				}
				if !z.LastSeen.IsZero() {
					t.Fatalf("zero Machine.LastSeen = %v, want zero", z.LastSeen)
				}
				if err := json.Unmarshal(rawNonZero, &nz); err != nil {
					t.Fatal(err)
				}
				if !nz.LastSeen.Equal(ts) {
					t.Fatalf("non-zero Machine.LastSeen = %v, want %v", nz.LastSeen, ts)
				}
			},
		},
		{
			name:     "ExecutionPoolConfig.Updated",
			zero:     ExecutionPoolConfig{ID: "pool-1"},
			nonZero:  ExecutionPoolConfig{ID: "pool-1", Updated: ts},
			omitKeys: []string{"updated"},
			checkRT: func(t *testing.T, rawZero, rawNonZero []byte) {
				var z, nz ExecutionPoolConfig
				if err := json.Unmarshal(rawZero, &z); err != nil {
					t.Fatal(err)
				}
				if !z.Updated.IsZero() {
					t.Fatalf("zero ExecutionPoolConfig.Updated = %v, want zero", z.Updated)
				}
				if err := json.Unmarshal(rawNonZero, &nz); err != nil {
					t.Fatal(err)
				}
				if !nz.Updated.Equal(ts) {
					t.Fatalf("non-zero ExecutionPoolConfig.Updated = %v, want %v", nz.Updated, ts)
				}
			},
		},
		{
			name:     "IPhone.Checked",
			zero:     IPhone{Enabled: true, Devices: []IPhoneDevice{}},
			nonZero:  IPhone{Enabled: true, Devices: []IPhoneDevice{}, Checked: ts},
			omitKeys: []string{"checked"},
			checkRT: func(t *testing.T, rawZero, rawNonZero []byte) {
				var z, nz IPhone
				if err := json.Unmarshal(rawZero, &z); err != nil {
					t.Fatal(err)
				}
				if !z.Checked.IsZero() {
					t.Fatalf("zero IPhone.Checked = %v, want zero", z.Checked)
				}
				if err := json.Unmarshal(rawNonZero, &nz); err != nil {
					t.Fatal(err)
				}
				if !nz.Checked.Equal(ts) {
					t.Fatalf("non-zero IPhone.Checked = %v, want %v", nz.Checked, ts)
				}
			},
		},
		{
			name:     "GoalInfo.UpdatedAt",
			zero:     GoalInfo{Objective: "ship", Status: GoalActive},
			nonZero:  GoalInfo{Objective: "ship", Status: GoalActive, UpdatedAt: ts},
			omitKeys: []string{"updated_at"},
			checkRT: func(t *testing.T, rawZero, rawNonZero []byte) {
				var z, nz GoalInfo
				if err := json.Unmarshal(rawZero, &z); err != nil {
					t.Fatal(err)
				}
				if !z.UpdatedAt.IsZero() {
					t.Fatalf("zero GoalInfo.UpdatedAt = %v, want zero", z.UpdatedAt)
				}
				if err := json.Unmarshal(rawNonZero, &nz); err != nil {
					t.Fatal(err)
				}
				if !nz.UpdatedAt.Equal(ts) {
					t.Fatalf("non-zero GoalInfo.UpdatedAt = %v, want %v", nz.UpdatedAt, ts)
				}
			},
		},
		{
			name:     "LoopInfo.NextAt",
			zero:     LoopInfo{Kind: "cron"},
			nonZero:  LoopInfo{Kind: "wakeup", NextAt: ts},
			omitKeys: []string{"next_at"},
			checkRT: func(t *testing.T, rawZero, rawNonZero []byte) {
				var z, nz LoopInfo
				if err := json.Unmarshal(rawZero, &z); err != nil {
					t.Fatal(err)
				}
				if !z.NextAt.IsZero() {
					t.Fatalf("zero LoopInfo.NextAt = %v, want zero", z.NextAt)
				}
				if err := json.Unmarshal(rawNonZero, &nz); err != nil {
					t.Fatal(err)
				}
				if !nz.NextAt.Equal(ts) {
					t.Fatalf("non-zero LoopInfo.NextAt = %v, want %v", nz.NextAt, ts)
				}
			},
		},
		{
			name:     "ResourceEntity.Updated",
			zero:     ResourceEntity{ID: "res-1", Kind: ResourceEntityDoc, Title: "Doc"},
			nonZero:  ResourceEntity{ID: "res-1", Kind: ResourceEntityDoc, Title: "Doc", Updated: ts},
			omitKeys: []string{"updated"},
			checkRT: func(t *testing.T, rawZero, rawNonZero []byte) {
				var z, nz ResourceEntity
				if err := json.Unmarshal(rawZero, &z); err != nil {
					t.Fatal(err)
				}
				if !z.Updated.IsZero() {
					t.Fatalf("zero ResourceEntity.Updated = %v, want zero", z.Updated)
				}
				if err := json.Unmarshal(rawNonZero, &nz); err != nil {
					t.Fatal(err)
				}
				if !nz.Updated.Equal(ts) {
					t.Fatalf("non-zero ResourceEntity.Updated = %v, want %v", nz.Updated, ts)
				}
			},
		},
		{
			name:     "EntityLink.CreatedAndUpdated",
			zero:     EntityLink{ID: "link-1", From: "session:m1/s1", To: "resource:res-1", Relation: EntityLinkRelates},
			nonZero:  EntityLink{ID: "link-1", From: "session:m1/s1", To: "resource:res-1", Relation: EntityLinkRelates, Created: ts, Updated: ts},
			omitKeys: []string{"created", "updated"},
			checkRT: func(t *testing.T, rawZero, rawNonZero []byte) {
				var z, nz EntityLink
				if err := json.Unmarshal(rawZero, &z); err != nil {
					t.Fatal(err)
				}
				if !z.Created.IsZero() || !z.Updated.IsZero() {
					t.Fatalf("zero EntityLink timestamps = (%v, %v), want zero", z.Created, z.Updated)
				}
				if err := json.Unmarshal(rawNonZero, &nz); err != nil {
					t.Fatal(err)
				}
				if !nz.Created.Equal(ts) || !nz.Updated.Equal(ts) {
					t.Fatalf("non-zero EntityLink timestamps = (%v, %v), want %v", nz.Created, nz.Updated, ts)
				}
			},
		},
		{
			name:     "Computer.Checked",
			zero:     Computer{Enabled: true},
			nonZero:  Computer{Enabled: true, Checked: ts},
			omitKeys: []string{"checked"},
			checkRT: func(t *testing.T, rawZero, rawNonZero []byte) {
				var z, nz Computer
				if err := json.Unmarshal(rawZero, &z); err != nil {
					t.Fatal(err)
				}
				if !z.Checked.IsZero() {
					t.Fatalf("zero Computer.Checked = %v, want zero", z.Checked)
				}
				if err := json.Unmarshal(rawNonZero, &nz); err != nil {
					t.Fatal(err)
				}
				if !nz.Checked.Equal(ts) {
					t.Fatalf("non-zero Computer.Checked = %v, want %v", nz.Checked, ts)
				}
			},
		},
		{
			name:     "Browser.Checked",
			zero:     Browser{Enabled: true},
			nonZero:  Browser{Enabled: true, Checked: ts},
			omitKeys: []string{"checked"},
			checkRT: func(t *testing.T, rawZero, rawNonZero []byte) {
				var z, nz Browser
				if err := json.Unmarshal(rawZero, &z); err != nil {
					t.Fatal(err)
				}
				if !z.Checked.IsZero() {
					t.Fatalf("zero Browser.Checked = %v, want zero", z.Checked)
				}
				if err := json.Unmarshal(rawNonZero, &nz); err != nil {
					t.Fatal(err)
				}
				if !nz.Checked.Equal(ts) {
					t.Fatalf("non-zero Browser.Checked = %v, want %v", nz.Checked, ts)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rawZero, err := json.Marshal(tc.zero)
			if err != nil {
				t.Fatalf("Marshal zero: %v", err)
			}
			if strings.Contains(string(rawZero), "0001-01-01") {
				t.Fatalf("zero timestamp leaked year-1 date: %s", rawZero)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(rawZero, &fields); err != nil {
				t.Fatalf("Unmarshal zero map: %v", err)
			}
			for _, key := range tc.omitKeys {
				if _, ok := fields[key]; ok {
					t.Fatalf("key %q present in zero JSON: %s", key, rawZero)
				}
			}

			rawNonZero, err := json.Marshal(tc.nonZero)
			if err != nil {
				t.Fatalf("Marshal non-zero: %v", err)
			}
			var nzFields map[string]json.RawMessage
			if err := json.Unmarshal(rawNonZero, &nzFields); err != nil {
				t.Fatalf("Unmarshal non-zero map: %v", err)
			}
			for _, key := range tc.omitKeys {
				if got := string(nzFields[key]); got != tsRFC3339 {
					t.Fatalf("key %q = %s, want %s", key, got, tsRFC3339)
				}
			}

			tc.checkRT(t, rawZero, rawNonZero)
		})
	}
}
