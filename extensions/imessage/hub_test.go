package main

// hub_test.go exercises the E2 default command (the hub connector program) through the real built binary over the
// extension JSON-lines protocol, the same way node_test.go exercises `imessage node`. With no machines configured
// the hub program must answer connector.status with the built-in's no-Mac state and Chinese setup sentence, make no
// nodes.call, write nothing to stderr and exit cleanly when stdin closes. The `manifest` subcommand is checked too.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const wantNoMacText = "没有设置「信息」：在 设置 › 扩展 › 信息 选一台 Mac"

// startHub starts the binary with no arguments (the hub runtime command) and returns a minimal frame session.
func startHub(t *testing.T, bin string) *protoSession {
	t.Helper()
	cmd := exec.Command(bin)
	cmd.Dir = packageDir(t)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start hub binary: %v", err)
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 64*1024*1024)
	s := &protoSession{cmd: cmd, stdin: stdin.(*os.File), scanner: scanner, stderr: stderr}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return s
}

func TestHubProgramProtocolNoMac(t *testing.T) {
	bin := buildNodeBinary(t)
	s := startHub(t, bin)

	// The handshake: protocol 1 and the embedded manifest's id/version.
	init := s.call(t, "1", "initialize", map[string]any{
		"protocol": 1,
		"hub":      map[string]any{"timezone": "UTC"},
		"config":   json.RawMessage(`{"machines":[]}`),
	})
	if init.Error != nil {
		t.Fatalf("initialize error: %+v; stderr: %s", init.Error, s.stderr.String())
	}
	var initResult struct {
		Protocol int    `json:"protocol"`
		ID       string `json:"id"`
		Version  string `json:"version"`
	}
	if err := json.Unmarshal(init.Result, &initResult); err != nil {
		t.Fatal(err)
	}
	if initResult.Protocol != 1 || initResult.ID != "imessage" || initResult.Version != "1.0.0" {
		t.Fatalf("initialize result = %+v", initResult)
	}

	// No picked Mac: the exact setup state and words, without reaching any Mac.
	st := s.call(t, "2", "connector.status", map[string]any{"contribution": "imessage"})
	if st.Error != nil {
		t.Fatalf("connector.status error: %+v; stderr: %s", st.Error, s.stderr.String())
	}
	var status struct {
		State string `json:"state"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(st.Result, &status); err != nil {
		t.Fatalf("decode status %s: %v", st.Result, err)
	}
	if status.State != "not_configured" || status.Error != wantNoMacText {
		t.Fatalf("status = %+v, want not_configured + %q", status, wantNoMacText)
	}
	// With no Mac the name is empty; the response must omit account/via rather than render the malformed
	// " 上的「信息」" suffix the unconditional name append produced.
	var rawStatus map[string]json.RawMessage
	if err := json.Unmarshal(st.Result, &rawStatus); err != nil {
		t.Fatalf("decode raw status %s: %v", st.Result, err)
	}
	if _, ok := rawStatus["account"]; ok {
		t.Errorf("connector.status %s carries account with no Mac picked; want it omitted", st.Result)
	}
	if _, ok := rawStatus["via"]; ok {
		t.Errorf("connector.status %s carries via with no Mac picked; want it omitted", st.Result)
	}

	// E4: the subscription catalog and the read-tool list are declarations served without a picked Mac (they make
	// no nodes.call). The catalog has the one imessage source with the four read-only short tools; tools.list has
	// the three full-named assistant tools, byte-shaped from the embedded parity list.
	catalog := s.call(t, "3", "connector.catalog.list", map[string]any{"contribution": "imessage"})
	if catalog.Error != nil {
		t.Fatalf("connector.catalog.list error: %+v; stderr: %s", catalog.Error, s.stderr.String())
	}
	var cat struct {
		Sources []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Tools []struct {
				Name     string `json:"name"`
				ReadOnly bool   `json:"read_only"`
			} `json:"tools"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(catalog.Result, &cat); err != nil {
		t.Fatalf("decode catalog %s: %v", catalog.Result, err)
	}
	if len(cat.Sources) != 1 || cat.Sources[0].ID != "imessage" || cat.Sources[0].Name != "信息" {
		t.Fatalf("catalog sources = %+v", cat.Sources)
	}
	var catalogNames []string
	for _, tool := range cat.Sources[0].Tools {
		catalogNames = append(catalogNames, tool.Name)
		if !tool.ReadOnly {
			t.Errorf("catalog tool %q is not read_only", tool.Name)
		}
	}
	if got := strings.Join(catalogNames, ","); got != "chats,read,search,inbox_things" {
		t.Fatalf("catalog tools = %q, want chats,read,search,inbox_things", got)
	}

	tools := s.call(t, "4", "connector.tools.list", map[string]any{"contribution": "imessage"})
	if tools.Error != nil {
		t.Fatalf("connector.tools.list error: %+v; stderr: %s", tools.Error, s.stderr.String())
	}
	var toolList struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(tools.Result, &toolList); err != nil {
		t.Fatalf("decode tools %s: %v", tools.Result, err)
	}
	var toolNames []string
	for _, tool := range toolList.Tools {
		toolNames = append(toolNames, tool.Name)
	}
	if got := strings.Join(toolNames, ","); got != "imessage_chats,imessage_read,imessage_search" {
		t.Fatalf("tools.list names = %q", got)
	}

	s.closeAndWait(t)
	if got := strings.TrimSpace(s.stderr.String()); got != "" {
		t.Fatalf("hub program wrote to stderr:\n%s", s.stderr.String())
	}
}

func TestManifestSubcommandPrintsE2Manifest(t *testing.T) {
	bin := buildNodeBinary(t)
	cmd := exec.Command(bin, "manifest")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("manifest subcommand: %v; stderr: %s", err, stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("manifest subcommand did not exit")
	}
	var m struct {
		ID      string `json:"id"`
		Runtime struct {
			Command map[string]string `json:"command"`
		} `json:"runtime"`
		Contributes struct {
			Connectors []struct {
				ID           string   `json:"id"`
				Capabilities []string `json:"capabilities"`
			} `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &m); err != nil {
		t.Fatalf("decode manifest output: %v; stdout: %s", err, stdout.String())
	}
	if m.ID != "imessage" {
		t.Fatalf("manifest id = %q", m.ID)
	}
	if m.Runtime.Command["linux-amd64"] != "bin/imessage-linux-amd64" ||
		m.Runtime.Command["darwin-arm64"] != "bin/imessage-darwin-arm64" {
		t.Fatalf("runtime command map = %+v", m.Runtime.Command)
	}
	if len(m.Contributes.Connectors) != 1 || m.Contributes.Connectors[0].ID != "imessage" {
		t.Fatalf("connectors = %+v", m.Contributes.Connectors)
	}
}
