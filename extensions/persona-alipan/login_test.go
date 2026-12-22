package main

import "testing"

func TestStatusConstantsStable(t *testing.T) {
	if loginWaiting != "waiting_scan" || loginSuccess != "success" || loginExpired != "expired" {
		t.Fatal("status constants changed unexpectedly")
	}
}

func TestRandomShareCode(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		c, err := randomShareCode()
		if err != nil {
			t.Fatal(err)
		}
		if !passwordRe.MatchString(c) {
			t.Fatalf("bad code %q", c)
		}
		seen[c] = true
	}
	if len(seen) < 30 {
		t.Fatalf("codes not random enough: %d unique", len(seen))
	}
}
