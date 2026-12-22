package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGatewayOversizeRecordIsolationAndRetry(t *testing.T) {
	s, h, at := gateSetup(t)
	page := []json.RawMessage{}
	for i := 0; i < 9; i++ {
		page = append(page, syntheticItem("rec-big", fmt.Sprint(i), strings.Repeat("a", maxText), at))
	}
	page = append(page, syntheticItem("rec-good", "g0", "synthetic good record", at))
	installPages(t, s, syntheticPage("", page...))
	st := gateRun(t, s)
	if st.Records != 1 || st.Clips != 1 || st.Oversized != 1 || len(h.docs) != 1 {
		t.Fatalf("oversize isolation: %+v docs=%d", st, len(h.docs))
	}
	bigID := hashID("rayneo/lifelog/v1/rec-big")
	goodID := hashID("rayneo/lifelog/v1/rec-good")
	base := s.gatewayBase()
	if _, err := os.Stat(filepath.Join(base, bigID+".pending")); !os.IsNotExist(err) {
		t.Fatal("oversized pending created")
	}
	if _, err := os.Stat(filepath.Join(base, bigID+".json")); !os.IsNotExist(err) {
		t.Fatal("oversized record committed")
	}
	if _, err := os.Stat(filepath.Join(base, goodID+".json")); err != nil {
		t.Fatal("good record not committed")
	}
	for _, d := range h.docs {
		if !strings.Contains(d.Body, "synthetic good record") || strings.Contains(d.Body, strings.Repeat("a", 64)) {
			t.Fatalf("unexpected document: %s", d.ID)
		}
	}
	// The oversized record is isolated for this poll only; the next poll retries it.
	installPages(t, s, syntheticPage("", syntheticItem("rec-big", "0", "synthetic recovered record", at)))
	st = gateRun(t, s)
	if st.Oversized != 0 || st.Records != 1 || len(h.docs) != 2 {
		t.Fatalf("oversize retry: %+v docs=%d", st, len(h.docs))
	}
	if _, err := os.Stat(filepath.Join(base, bigID+".json")); err != nil {
		t.Fatal("recovered record not committed")
	}
}

func TestGatewayOversizeUpdateKeepsCommittedCopy(t *testing.T) {
	s, h, at := gateSetup(t)
	installPages(t, s, syntheticPage("", syntheticItem("rec-keep", "c0", "synthetic original record", at)))
	if st := gateRun(t, s); st.Records != 1 || st.Oversized != 0 || len(h.docs) != 1 {
		t.Fatalf("initial record: %+v docs=%d", st, len(h.docs))
	}
	id := hashID("rayneo/lifelog/v1/rec-keep")
	committed := filepath.Join(s.gatewayBase(), id+".json")
	before, err := os.ReadFile(committed)
	if err != nil {
		t.Fatal(err)
	}
	page := []json.RawMessage{syntheticItem("rec-keep", "c0", "synthetic original record", at)}
	for i := 1; i <= 8; i++ {
		page = append(page, syntheticItem("rec-keep", fmt.Sprint(i), strings.Repeat("b", maxText), at))
	}
	installPages(t, s, syntheticPage("", page...))
	st := gateRun(t, s)
	if st.Oversized != 1 || st.Records != 0 || len(h.docs) != 1 {
		t.Fatalf("oversize update: %+v docs=%d", st, len(h.docs))
	}
	after, err := os.ReadFile(committed)
	if err != nil || string(after) != string(before) {
		t.Fatal("committed copy changed")
	}
	if _, err := os.Stat(filepath.Join(s.gatewayBase(), id+".pending")); !os.IsNotExist(err) {
		t.Fatal("pending created for oversized update")
	}
}
