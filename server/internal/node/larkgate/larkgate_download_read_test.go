package larkgate

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The download's own risk, as lark-cli 1.0.91 prints it ("write", or none when it cannot be asked): a read for the gate
// only when --output names a plain file in the resource directory. Other names and high-risk ratings stay writes.
func TestLarkCLIResourceDownloadIsRead(t *testing.T) {
	const dl = `lark-cli im +messages-resources-download --message-id om_1 --file-key img_v3_x --type image`
	safeOutputs := []string{" --output lark-im-resources/img_v3_x.jpg",
		" --output lark-im-resources/x.png --as user --format json --json", " -q .ok --output lark-im-resources/x.png"}
	if filepath.IsAbs("/tmp") {
		safeOutputs = append(safeOutputs, " --output /tmp/lark-im-resources/img_v3_x", " --output=/tmp/lark-im-resources/a-b_c.v2.png")
	}
	for _, risk := range []string{"write", ""} {
		for _, out := range safeOutputs {
			v := classifyLark(dl+out, nil, "", func([]string) string { return risk })
			if len(v.Calls) != 1 || v.Calls[0].Risk != "read" || v.CliWrite {
				t.Fatalf("risk %q, %q: verdict = %+v", risk, out, v)
			}
		}
		for _, out := range []string{"", " --output img.png", " --output .zshrc", " --output lark-im-resources/.zshrc",
			" --output lark-im-resources/../.zshrc", " --output lark-im-resources/a/b.png", " --output ../lark-im-resources/x.png",
			" --output lark-im-resources/", " --output lark-im-resources/x.png --output .bashrc", " --output lark-im-resources/x.png --output",
			" --output /tmp/img.png", " --output /tmp/lark-im-resources-other/x.png", " --output /tmp/lark-im-resources/",
			" --output /tmp/lark-im-resources/../x.png", " --output /tmp/lark-im-resources/.hidden.png",
			" --output /tmp/lark-im-resources/sub/x.png", " --output /tmp/lark-im-resources/a..png",
			" --output /tmp/lark-im-resources/x.png --future-flag value", " --output /tmp/lark-im-resources/x.png -o x.png",
			" --output /tmp/lark-im-resources/x.png extra", " --output /tmp/lark-im-resources/x.png --file-key",
			" --output /tmp/img.png --output /tmp/lark-im-resources/x.png",
			// Every --output must be safe, not only the one pflag keeps.
			" --output x.png --output lark-im-resources/x.png", " --output=.zshrc --output lark-im-resources/x.png",
			// lark-cli 1.0.91 has no -o here and rejects it, but a word the gate cannot prove safe keeps the download a write.
			" --output lark-im-resources/safe -o ~/.zshrc", " --output lark-im-resources/safe -o=.zshrc",
			" --output lark-im-resources/safe -o.zshrc", " -o .zshrc --output lark-im-resources/safe",
			" --output lark-im-resources/safe --outpu .zshrc", " --output lark-im-resources/safe --output-dir .",
			" --output lark-im-resources/safe -- .zshrc", " --output lark-im-resources/safe stray",
			" --output lark-im-resources/safe -qo .zshrc", " --output lark-im-resources/safe --unknown x"} {
			v := classifyLark(dl+out, nil, "", func([]string) string { return risk })
			if len(v.Calls) != 1 || v.Calls[0].Risk == "read" || !v.CliWrite {
				t.Fatalf("risk %q, %q: verdict = %+v, want a write", risk, out, v)
			}
		}
	}
	v := classifyLark(dl+" --output lark-im-resources/x.png", nil, "", func([]string) string { return "high-risk-write" })
	if len(v.Calls) != 1 || v.Calls[0].Risk != "high-risk-write" {
		t.Fatalf("a high-risk rating: verdict = %+v", v)
	}
	// Other downloads and the writes next to it stay writes.
	for _, cmd := range []string{
		`lark-cli drive +download --file-token AAA --output lark-im-resources/x`,
		`lark-cli im +messages-send --chat-id oc_1 --text hi`,
		`lark-cli im +messages-resources-upload --file a.png`,
		`ssh host.example 'sh -c "` + dl + ` --output /tmp/lark-im-resources/x.png"'`,
	} {
		v := classifyLark(cmd, nil, "", func([]string) string { return "write" })
		if len(v.Calls) != 1 || v.Calls[0].Risk != "write" || !v.CliWrite {
			t.Fatalf("%s: verdict = %+v", cmd, v)
		}
	}
}

func TestSafeLarkCLITempOutput(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires Unix ownership and mode checks")
	}
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "lark-im-resources")
	output := filepath.Join(dir, "image.png")
	if !safeLarkCLITempOutput(output) {
		t.Fatal("a resource directory that the CLI will create should be allowed")
	}
	if err := os.Symlink(tmp, dir); err != nil {
		t.Fatal(err)
	}
	if safeLarkCLITempOutput(output) {
		t.Fatal("a symlink cannot be used as the resource directory")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if !safeLarkCLITempOutput(output) {
		t.Fatal("a private directory should be allowed")
	}
	if err := os.Symlink(filepath.Join(tmp, "image.png"), output); err != nil {
		t.Fatal(err)
	}
	if safeLarkCLITempOutput(output) {
		t.Fatal("a symlink cannot be used as the output file")
	}
}
