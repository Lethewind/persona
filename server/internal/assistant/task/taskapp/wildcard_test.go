package taskapp

import "testing"

func TestWildcardTracked(t *testing.T) {
	if !WildcardTracked("conv1", false) {
		t.Fatal("a task with an origin stays tracked")
	}
	if WildcardTracked("", false) {
		t.Fatal("an origin-less personal note stays out of the wildcard supervision sweep")
	}
	if !WildcardTracked("", true) {
		t.Fatal("an origin-less task carrying supervision must stay tracked")
	}
}
