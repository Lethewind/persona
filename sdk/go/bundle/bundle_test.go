package bundle_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"testing"

	"github.com/nwverse/persona/sdk/go"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Check the actual archive distributed by extension new, including the SDK-only lifecycle vocabulary.
func TestEmbeddedDrainContract(t *testing.T) {
	gz, err := gzip.NewReader(bytes.NewReader(sdk.Bundle))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	archive := tar.NewReader(gz)
	for {
		entry, err := archive.Next()
		if err == io.EOF {
			t.Fatal("missing TypeScript wire definitions")
		}
		if err != nil {
			t.Fatal(err)
		}
		if entry.Name != "ts/src/wire.ts" {
			continue
		}
		data, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range []string{wire.HubCapabilityExtensionDrain, wire.MethodDrain, string(wire.DrainActionResume), "DrainParams", "DrainResult", "safe_to_cutover"} {
			if !bytes.Contains(data, []byte(value)) {
				t.Errorf("missing %q from bundled wire contract", value)
			}
		}
		return
	}
}
