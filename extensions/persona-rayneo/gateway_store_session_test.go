package main

import (
	"strings"
	"testing"
)

func TestGatewaySessionSegmentsOneCardPerSession(t *testing.T) {
	rows := []line{
		{Key: strings.Repeat("1", 64), Session: "bbbbbbbb", At: 3000, End: 3500, Text: "second"},
		{Key: strings.Repeat("2", 64), Session: "aaaaaaaa", At: 1000, End: 1500, Text: "first"},
		{Key: strings.Repeat("3", 64), Session: "bbbbbbbb", At: 10000, End: 11000, Text: "same session"},
	}
	got := gatewaySessionSegments(rows)
	if len(got) != 2 {
		t.Fatalf("got %d cards, want 2", len(got))
	}
	if got[0].Key != "aaaaaaaa" || got[0].From != 1000 || len(got[0].Lines) != 1 {
		t.Fatalf("first card = %#v", got[0])
	}
	if got[1].Key != "bbbbbbbb" || got[1].From != 3000 || got[1].To != 11000 || len(got[1].Lines) != 2 {
		t.Fatalf("second card = %#v", got[1])
	}
	if got[1].Source == "" {
		t.Fatal("missing provenance marker")
	}
}
