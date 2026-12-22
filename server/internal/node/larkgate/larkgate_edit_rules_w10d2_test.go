package larkgate

import (
	"bytes"
	"errors"
	"github.com/nwverse/persona/server/internal/proto"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEditableTextFieldsRejectsAmbiguousJSON(t *testing.T) {
	valid := `{"text":"hello","large":9007199254740993,"mention":{"id":"ou_example"}}`
	fields, text, ok := editableTextFields(valid)
	if !ok || text != "hello" || string(fields["large"]) != "9007199254740993" {
		t.Fatalf("valid body = %#v, %q, %v", fields, text, ok)
	}
	for _, body := range []string{
		`{"text":"one","text":"two"}`,
		`{"text":"one","mentions":[],"mentions":[]}`,
		`["text"]`,
		`{"text":"one"} {"text":"two"}`,
		`{"text":"hi"}}`,
		`{"text":"hi"}]`,
		`{"text":null}`,
		`{"text":" "}`,
		`{"content":{"text":"nested"}}`,
		`{"text":"unterminated}`,
	} {
		if _, _, ok := editableTextFields(body); ok {
			t.Errorf("ambiguous or non-text body accepted: %s", body)
		}
	}
}

func TestWrapEditedCommandWithErrorNoticeShellExecution(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell execution test")
	}
	shells := []string{"sh"}
	for _, candidate := range []string{"bash", "zsh"} {
		if _, err := exec.LookPath(candidate); err == nil {
			shells = append(shells, candidate)
		}
	}
	marker := filepath.Join(t.TempDir(), "should-not-exist")
	edited := "Owner edit with 'quotes' \"dbl\" $HOME `touch " + marker + "` $(touch " + marker + ") \\n %s\n第二行"
	wantNotice := proto.EditedExecutionErrorNotice(edited)

	for _, shName := range shells {
		t.Run(shName, func(t *testing.T) {
			run := func(wrapped string) (stdout, stderr string, code int) {
				t.Helper()
				cmd := exec.Command(shName, "-c", wrapped)
				var outBuf, errBuf bytes.Buffer
				cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
				err := cmd.Run()
				if err != nil {
					var exitErr *exec.ExitError
					if !errors.As(err, &exitErr) {
						t.Fatalf("%s failed to run: %v", shName, err)
					}
					code = exitErr.ExitCode()
				}
				return outBuf.String(), errBuf.String(), code
			}

			// Exit 0: completely untouched stdout/stderr.
			stdout, stderr, code := run(wrapEditedCommandWithErrorNotice(`printf '{"ok":true}'`, edited))
			if code != 0 || stdout != `{"ok":true}` || stderr != "" {
				t.Fatalf("exit 0: code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}

			// Exit 1 and exit 22 (including trailing comment): exact exit code and literal edited_text notice on stderr.
			for _, tc := range []struct {
				name     string
				cmd      string
				wantCode int
			}{
				{name: "exit_1", cmd: `printf '{"error":"bad"}' && false`, wantCode: 1},
				{name: "exit_22_with_comment", cmd: `printf '{"error":"http 400"}'; (exit 22) # trailing comment`, wantCode: 22},
			} {
				stdout, stderr, code := run(wrapEditedCommandWithErrorNotice(tc.cmd, edited))
				if code != tc.wantCode {
					t.Fatalf("%s: exit code = %d, want %d", tc.name, code, tc.wantCode)
				}
				if !strings.Contains(stdout, `"error"`) {
					t.Fatalf("%s: stdout lost = %q", tc.name, stdout)
				}
				if stderr != "\n"+wantNotice+"\n" {
					t.Fatalf("%s: stderr =\n%q\nwant:\n%q", tc.name, stderr, "\n"+wantNotice+"\n")
				}
				if _, err := os.Stat(marker); err == nil {
					t.Fatalf("%s: command substitution created marker file %s", tc.name, marker)
				}
			}
		})
	}
}
