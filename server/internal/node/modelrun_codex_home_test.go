//go:build !node_shard || node_runtime

package node

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestModelRunCodexHomeIsNotRemembered(t *testing.T) {
	isolateModelRunCodexEnv(t)
	node := remoteTestNode(t)
	home, err := node.codexRunHome(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	profile := t.TempDir()
	node.codices.scan = func() []codexProcess { return []codexProcess{{home: home}, {home: profile}} }
	node.discoverCodex()
	homes := node.codexInventory().Homes
	if slices.Contains(homes, evalPath(home)) || !slices.Contains(homes, evalPath(profile)) {
		t.Fatalf("discovery should retain only persistent homes: %v", homes)
	}
}

func evalPath(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for dir := path; ; dir = filepath.Dir(dir) {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest)
		}
		if filepath.Dir(dir) == dir {
			return path
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}
