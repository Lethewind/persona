package appdb

import (
	"path/filepath"
	"strconv"
	"strings"
)

// StateDBPath returns the newest state_<n>.sqlite file under home by numeric
// suffix (state_12 beats state_5; non-numeric names are ignored). "" when no
// numbered state database exists. The glob is injected so callers can count
// or replace filesystem listing.
func StateDBPath(home string, glob func(string) ([]string, error)) string {
	paths, _ := glob(filepath.Join(home, "state_*.sqlite"))
	best, bestN := "", -1
	for _, p := range paths {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "state_"), ".sqlite"))
		if err == nil && n > bestN {
			best, bestN = p, n
		}
	}
	return best
}
