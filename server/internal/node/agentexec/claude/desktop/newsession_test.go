package desktop

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func decodeUserPermissionModes(t interface {
	Helper()
	Fatalf(string, ...any)
}, body []byte) []string {
	t.Helper()
	var modes []string
	for _, line := range bytes.Split(body, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var row struct {
			Type           string  `json:"type"`
			PermissionMode *string `json:"permissionMode"`
		}
		if err := json.Unmarshal(trimmed, &row); err != nil {
			t.Fatalf("invalid JSON line %q: %v", string(trimmed), err)
		}
		if row.Type == "user" {
			if row.PermissionMode == nil {
				modes = append(modes, "<nil>")
			} else {
				modes = append(modes, *row.PermissionMode)
			}
		}
	}
	return modes
}

func TestStampModeBytesNullEmptyAndIndentedLines(t *testing.T) {
	t.Parallel()

	t.Run("explicit null permissionMode is replaced without duplicate keys", func(t *testing.T) {
		in := []byte("{\"type\":\"user\",\"permissionMode\":null,\"text\":\"hi\"}\n")
		out, stamped, lastMode, err := stampModeBytes(in, proto.ModePlan)
		if err != nil {
			t.Fatalf("stampModeBytes returned error: %v", err)
		}
		if !stamped || lastMode != proto.ModePlan {
			t.Fatalf("stamped=%v lastMode=%q, want true %q", stamped, lastMode, proto.ModePlan)
		}
		if count := bytes.Count(out, []byte(`"permissionMode"`)); count != 1 {
			t.Fatalf("expected single permissionMode key, got %d in %q", count, string(out))
		}
		modes := decodeUserPermissionModes(t, out)
		if len(modes) != 1 || modes[0] != proto.ModePlan {
			t.Fatalf("decoded permissionModes = %v, want [%q] (out=%q)", modes, proto.ModePlan, string(out))
		}
	})

	t.Run("explicit empty permissionMode is stamped instead of failing", func(t *testing.T) {
		in := []byte("{\"type\":\"user\",\"permissionMode\":\"\",\"text\":\"hi\"}\n")
		out, stamped, lastMode, err := stampModeBytes(in, "auto")
		if err != nil {
			t.Fatalf("stampModeBytes returned error: %v", err)
		}
		if !stamped || lastMode != "auto" {
			t.Fatalf("stamped=%v lastMode=%q, want true \"auto\"", stamped, lastMode)
		}
		if count := bytes.Count(out, []byte(`"permissionMode"`)); count != 1 {
			t.Fatalf("expected single permissionMode key, got %d in %q", count, string(out))
		}
		modes := decodeUserPermissionModes(t, out)
		if len(modes) != 1 || modes[0] != "auto" {
			t.Fatalf("decoded permissionModes = %v, want [\"auto\"] (out=%q)", modes, string(out))
		}
	})

	t.Run("indented user lines are stamped and tracked for plan-mode safety", func(t *testing.T) {
		in := []byte("  {\"type\":\"user\",\"text\":\"first\"}\r\n")
		out, stamped, lastMode, err := stampModeBytes(in, proto.ModePlan)
		if err != nil || !stamped || lastMode != proto.ModePlan {
			t.Fatalf("indented stamp: stamped=%v lastMode=%q err=%v", stamped, lastMode, err)
		}
		if !bytes.HasSuffix(out, []byte("\r\n")) {
			t.Fatalf("CRLF line ending not preserved: %q", string(out))
		}
		modes := decodeUserPermissionModes(t, out)
		if len(modes) != 1 || modes[0] != proto.ModePlan {
			t.Fatalf("decoded permissionModes = %v, want [%q]", modes, proto.ModePlan)
		}

		// A trailing indented user line with another explicit mode must reject plan mode.
		mixed := []byte("{\"type\":\"user\",\"text\":\"first\"}\n  {\"type\":\"user\",\"permissionMode\":\"default\"}\n")
		if _, _, _, err := stampModeBytes(mixed, proto.ModePlan); err == nil {
			t.Fatalf("expected plan-mode error when trailing indented user line has default mode")
		}
	})

	t.Run("non-user lines and existing non-empty user modes stay byte-for-byte intact", func(t *testing.T) {
		in := []byte("{\"type\":\"assistant\",\"text\":\"ok\"}\n{\"type\":\"user\",\"permissionMode\":\"acceptEdits\",\"raw\":1}\n")
		out, stamped, lastMode, err := stampModeBytes(in, "auto")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if stamped || lastMode != "acceptEdits" {
			t.Fatalf("stamped=%v lastMode=%q, want false \"acceptEdits\"", stamped, lastMode)
		}
		if !bytes.Equal(out, in) {
			t.Fatalf("expected byte-for-byte equality:\ngot:  %q\nwant: %q", string(out), string(in))
		}
	})
}

func TestSeedEnvWindowsCaseInsensitiveExtraDrop(t *testing.T) {
	t.Parallel()

	env := []string{
		"PATH=/usr/bin",
		"claude_config_dir=/tmp/c",
		"Persona_Extra_Flag=1",
		"MIXED_KEY=secret",
		"KEEP_ME=ok",
	}
	extraDrop := []string{"persona_extra_flag", "Mixed_Key"}

	gotWin := seedEnv(env, extraDrop, true)
	for _, kv := range gotWin {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "CLAUDE_CONFIG_DIR", "PERSONA_EXTRA_FLAG", "MIXED_KEY":
			t.Fatalf("Windows seedEnv kept dropped var %q in %v", kv, gotWin)
		}
	}
	if len(gotWin) != 2 || gotWin[0] != "PATH=/usr/bin" || gotWin[1] != "KEEP_ME=ok" {
		t.Fatalf("Windows seedEnv = %v, want [PATH=/usr/bin KEEP_ME=ok]", gotWin)
	}

	// POSIX remains case-sensitive.
	gotPosix := seedEnv(env, extraDrop, false)
	if len(gotPosix) != len(env) {
		t.Fatalf("POSIX seedEnv dropped mismatched-case vars: got %v", gotPosix)
	}
}

func TestRapidStampModeBytesRoundTrip(t *testing.T) {
	t.Parallel()

	modes := []string{proto.ModeDefault, "acceptEdits", "auto", proto.ModePlan}
	rapid.Check(t, func(rt *rapid.T) {
		targetMode := rapid.SampledFrom(modes).Draw(rt, "targetMode")
		nLines := rapid.IntRange(1, 5).Draw(rt, "nLines")
		var buf bytes.Buffer
		expectedLast := ""
		expectedAnyStamped := false
		for i := 0; i < nLines; i++ {
			kind := rapid.IntRange(0, 4).Draw(rt, "kind")
			indent := rapid.SampledFrom([]string{"", "  ", "\t"}).Draw(rt, "indent")
			eol := rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(rt, "eol")
			switch kind {
			case 0: // assistant line
				buf.WriteString(indent + `{"type":"assistant","text":"a"}` + eol)
			case 1: // user without permissionMode
				buf.WriteString(indent + `{"type":"user","text":"u"}` + eol)
				expectedLast = targetMode
				expectedAnyStamped = true
			case 2: // user with null permissionMode
				buf.WriteString(indent + `{"type":"user","permissionMode":null,"text":"u"}` + eol)
				expectedLast = targetMode
				expectedAnyStamped = true
			case 3: // user with empty permissionMode
				buf.WriteString(indent + `{"type":"user","permissionMode":"","text":"u"}` + eol)
				expectedLast = targetMode
				expectedAnyStamped = true
			case 4: // user with explicit non-empty permissionMode
				existing := rapid.SampledFrom(modes).Draw(rt, "existing")
				buf.WriteString(indent + `{"type":"user","permissionMode":"` + existing + `","text":"u"}` + eol)
				expectedLast = existing
			}
		}

		out, stamped, lastMode, err := stampModeBytes(buf.Bytes(), targetMode)
		if targetMode == proto.ModePlan && expectedLast != proto.ModePlan {
			if err == nil {
				rt.Fatalf("expected plan-mode error when expectedLast=%q", expectedLast)
			}
			return
		}
		if err != nil {
			rt.Fatalf("unexpected error: %v", err)
		}
		if stamped != expectedAnyStamped {
			rt.Fatalf("stamped=%v, want %v", stamped, expectedAnyStamped)
		}
		if lastMode != expectedLast {
			rt.Fatalf("lastMode=%q, want %q", lastMode, expectedLast)
		}
		if expectedLast != "" {
			decoded := decodeUserPermissionModes(rt, out)
			if len(decoded) == 0 || decoded[len(decoded)-1] != expectedLast {
				rt.Fatalf("decoded modes = %v, want trailing %q", decoded, expectedLast)
			}
			for _, m := range decoded {
				if m == "<nil>" || m == "" {
					rt.Fatalf("left unset permissionMode %q in output %q", m, string(out))
				}
			}
		}
	})
}

// StampMode puts the mode on the user lines that name none and keeps every other byte of the transcript.
func TestStampDesktopModeKeepsTheRestOfTheTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	before := `{"type":"custom-title","customTitle":"周报 <整理> & co"}` + "\n" +
		`{"type":"user","message":{"role":"user","content":"<command-name>/rename</command-name>"}}` + "\n" +
		`{"type":"user","permissionMode":"acceptEdits","message":{"role":"user","content":"kept"}}` + "\r\n" +
		`not json` + "\n" +
		`{"type":"system","content":"<local-command-stdout>x</local-command-stdout>"}` + "\n" +
		`{"type":"user","message":{"role":"user","content":"last, no newline"}}`
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	beforeStat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := StampMode(path, "auto"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	want := strings.Replace(strings.Replace(before,
		`{"type":"user","message":{"role":"user","content":"<command`, `{"permissionMode":"auto","type":"user","message":{"role":"user","content":"<command`, 1),
		`{"type":"user","message":{"role":"user","content":"last`, `{"permissionMode":"auto","type":"user","message":{"role":"user","content":"last`, 1)
	if string(b) != want {
		t.Fatalf("stamped:\n%s\nwant:\n%s", b, want)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != beforeStat.Mode().Perm() {
		t.Errorf("mode %v, want original %v", st.Mode().Perm(), beforeStat.Mode().Perm())
	}

	if err := os.WriteFile(path, []byte(`{"type":"custom-title","customTitle":"x"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := StampMode(path, "auto"); err == nil {
		t.Fatal("a transcript with no user line was stamped")
	}
}
