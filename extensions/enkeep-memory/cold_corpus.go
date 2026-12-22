package main

import (
	"fmt"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// holdColdCorpus brings a committed cold tier into memory for a tool that reads the whole corpus (every entry and
// digest body: acceptance readings, the offline export, the secrets audit), so it never works on the hot subset only.
// Without a cold tier it does nothing. The returned release is for the path that saves the state: the outermost
// release re-tiers (writes the cold generation of what is cold now and saves the smaller state.json) and reports its
// error. A tool that never saves leaves it uncalled and writes nothing.
func holdColdCorpus(st *store.Store) (func() error, error) {
	none := func() error { return nil }
	if st == nil || !st.HasColdTier() {
		return none, nil
	}
	st.Lock()
	rel, err := st.AcquireCold()
	st.Unlock()
	if err != nil {
		return none, fmt.Errorf("cold tier: %w", err)
	}
	released := false
	return func() error {
		if released {
			return nil
		}
		released = true
		st.Lock()
		defer st.Unlock()
		rel()
		if err := st.ColdErr(); err != nil {
			return fmt.Errorf("cold tier: re-tier: %w", err)
		}
		return nil
	}, nil
}
