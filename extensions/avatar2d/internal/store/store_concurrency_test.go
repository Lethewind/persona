package store

import (
	"sync"
	"testing"
)

func TestConcurrentStoreAccess(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureVersion(t, s, "alpha", 1, map[string]any{"label": "A"})
	writeFixtureVersion(t, s, "beta", 1, map[string]any{"label": "B"})
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				_ = s.Packs(true)
				_ = s.Usage()
				_, _, _ = s.Active()
				if g%2 == 0 {
					_, _ = s.SetActive("alpha", 1, "")
				} else {
					_, _ = s.SetActive("beta", 1, "")
				}
				_, _ = s.Pack("alpha", 0)
			}
		}(g)
	}
	wg.Wait()
}
