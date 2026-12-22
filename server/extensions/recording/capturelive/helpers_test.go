package capturelive

import (
	"os"
	"path/filepath"
	"strings"
)

// findProdGoFiles lists non-test .go files in the package directory.
func findProdGoFiles() ([]string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			out = append(out, filepath.Join(dir, name))
		}
	}
	return out, nil
}

func readFile(path string) ([]byte, error) { return os.ReadFile(path) }
