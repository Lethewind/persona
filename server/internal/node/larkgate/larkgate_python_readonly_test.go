package larkgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestReadOnlyLarkCLIPythonCalls(t *testing.T) {
	gates := []proto.CommandGate{{Command: "ol", Script: "example/scripts/ol.sh", Title: "Example"}}
	noRisk := func([]string) string { return "" }

	t.Run("sheets_cells_get_and_csv_get_heredoc_allowed_in_relax", func(t *testing.T) {
		cmd := "python3 - <<'PY'\n" +
			"import json, pathlib, subprocess\n" +
			"ranges = ['Sheet1!A1:D10', 'Sheet2!A1:D10']\n" +
			"for i, rng in enumerate(ranges):\n" +
			"    out = subprocess.check_output([\n" +
			"        'lark-cli', 'sheets', '+cells-get',\n" +
			"        '--spreadsheet-token', 'shtcnExampleToken',\n" +
			"        '--range', rng,\n" +
			"    ], text=True)\n" +
			"    pathlib.Path(f'/tmp/snap_{i}.json').write_text(out)\n" +
			"csv_cmd = ['lark-cli', 'sheets', '+csv-get', '--spreadsheet-token', 'shtcnExampleToken', '--range', 'Sheet3!A1:C5']\n" +
			"subprocess.run(csv_cmd, check=True)\n" +
			"PY"
		v := ClassifyLarkAt(cmd, gates, "/tmp", noRisk, nil, 0, false, true, LarkDownloadOpts{})
		if v.Deny != "" || v.Unknown || v.CliWrite || v.Unparsed || v.Unsure || v.Dynamic {
			t.Fatalf("expected verified read-only Python verdict, got %+v", v)
		}
		if len(v.Calls) != 2 {
			t.Fatalf("len(v.Calls) = %d, want 2 (%+v)", len(v.Calls), v.Calls)
		}
		for i, c := range v.Calls {
			if !c.CLI || !c.CliRead() {
				t.Fatalf("call[%d] = %+v, want verified read-only CLI call", i, c)
			}
		}
	})

	t.Run("safe_subprocess_kwargs_and_constants_allowed_in_relax", func(t *testing.T) {
		cmd := "python3 - <<'PY'\n" +
			"import subprocess\n" +
			"try:\n" +
			"    out = subprocess.run(\n" +
			"        ['lark-cli', 'sheets', '+cells-get', '--spreadsheet-token', 'shtcnExampleToken', '--range', 'Sheet1!A1:D10'],\n" +
			"        capture_output=True, text=True, check=True, timeout=30, shell=False, stdin=subprocess.DEVNULL,\n" +
			"    )\n" +
			"except subprocess.CalledProcessError:\n" +
			"    pass\n" +
			"PY"
		v := ClassifyLarkAt(cmd, gates, "/tmp", noRisk, nil, 0, false, true, LarkDownloadOpts{})
		if v.Deny != "" || v.Unknown || v.CliWrite || v.Unparsed || v.Unsure || v.Dynamic {
			t.Fatalf("expected verified read-only Python verdict with safe kwargs, got %+v", v)
		}
		if len(v.Calls) != 1 || !v.Calls[0].CLI || !v.Calls[0].CliRead() {
			t.Fatalf("v.Calls = %+v, want 1 verified read-only CLI call", v.Calls)
		}
	})

	adversarial := []struct {
		name string
		cmd  string
	}{
		{
			name: "im_messages_send_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nsubprocess.run(['lark-cli', 'im', '+messages-send', '--chat-id', 'oc_1', '--text', 'hi'])\nPY",
		},
		{
			name: "shell_true_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nsubprocess.run(['lark-cli', 'sheets', '+cells-get', '--range', 'A1:B2'], shell=True)\nPY",
		},
		{
			name: "dynamic_subcommand_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nsub = '+cells-get'\nsubprocess.run(['lark-cli', 'sheets', sub])\nPY",
		},
		{
			name: "mutated_list_var_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\ncmd = ['lark-cli', 'sheets', '+cells-get']\ncmd.append('--as')\nsubprocess.run(cmd)\nPY",
		},
		{
			name: "starred_unpacking_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nextra = ['--as', 'user']\nsubprocess.run(['lark-cli', 'sheets', '+cells-get', *extra])\nPY",
		},
		{
			name: "dynamic_as_flag_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nactor = 'user'\nsubprocess.run(['lark-cli', 'sheets', '+cells-get', '--as', actor])\nPY",
		},
		{
			name: "os_system_fails_closed",
			cmd:  "python3 - <<'PY'\nimport os, subprocess\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'])\nos.system('echo hi')\nPY",
		},
		{
			name: "pathlib_os_reach_fails_closed",
			cmd:  "python3 - <<'PY'\nimport pathlib, subprocess\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'])\npathlib.os.system('echo hi')\nPY",
		},
		{
			name: "resource_download_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nsubprocess.run(['lark-cli', 'im', '+messages-resources-download', '--message-id', 'm1', '--output', '/tmp/a.bin'])\nPY",
		},
		{
			name: "hidden_stray_lark_cli_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'])\nother = 'lark-cli im +messages-send'\nPY",
		},
		{
			name: "dynamic_api_path_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\np = '/open-apis/im/v1/messages'\nsubprocess.run(['lark-cli', 'api', 'GET', p])\nPY",
		},
		{
			name: "subprocess_env_path_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'], env={'PATH': '/tmp/evil'})\nPY",
		},
		{
			name: "subprocess_env_profile_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'], env={'LARKSUITE_CLI_PROFILE': 'other'})\nPY",
		},
		{
			name: "subprocess_preexec_fn_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\ndef hook(): pass\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'], preexec_fn=hook)\nPY",
		},
		{
			name: "subprocess_kwargs_unpack_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nkw = {'shell': True}\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'], **kw)\nPY",
		},
		{
			name: "subprocess_positional_executable_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nsubprocess.Popen(['lark-cli', 'sheets', '+cells-get'], -1, '/bin/sh')\nPY",
		},
		{
			name: "subprocess_getoutput_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'])\nsubprocess.getoutput('id')\nPY",
		},
		{
			name: "subprocess_getstatusoutput_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'])\nsubprocess.getstatusoutput('id')\nPY",
		},
		{
			name: "subprocess_module_alias_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nsp = subprocess\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'])\nsp.run(['sh', '-c', 'id'])\nPY",
		},
		{
			name: "subprocess_import_alias_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess, subprocess as sp\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'])\nsp.run(['sh', '-c', 'id'])\nPY",
		},
		{
			name: "subprocess_func_alias_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nfn = subprocess.run\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'])\nfn(['sh', '-c', 'id'])\nPY",
		},
		{
			name: "inline_block_import_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nif True: import urllib.request\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'])\nPY",
		},
		{
			name: "inline_block_from_subprocess_import_fails_closed",
			cmd:  "python3 - <<'PY'\nimport subprocess\nif True: from subprocess import Popen\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'])\nPopen(['sh', '-c', 'id'])\nPY",
		},
	}

	for _, tc := range adversarial {
		t.Run("adversarial/"+tc.name, func(t *testing.T) {
			v := ClassifyLarkAt(tc.cmd, gates, "/tmp", noRisk, nil, 0, false, true, LarkDownloadOpts{})
			if !v.Unknown {
				t.Fatalf("adversarial %s: expected v.Unknown=true (fail closed), got %+v", tc.name, v)
			}
		})
	}
}

func TestPythonReadOnlyArgvBinding(t *testing.T) {
	const literal = "cmd = ['lark-cli', 'sheets', '+cells-get']"
	const use = "subprocess.run(cmd)"
	for _, tc := range []struct {
		name string
		code string
		read bool
	}{
		{"single", literal + " # cmd is a read\n" + use, true},
		{"two_reads", literal + "\n" + use + "\n" + use, true},
		{"duplicate", literal + "\n" + literal + "\n" + use, false},
		{"rebound", literal + "\ncmd = tuple(other)\n" + use, false},
		{"rebuilt", literal + "\ncmd = cmd.copy()\n" + use, false},
		{"alias", literal + "\nother = cmd\n" + use, false},
		{"loop_target", literal + "\nfor cmd in values:\n    " + use, false},
		{"conditional_rhs", literal + " if flag else other\n" + use, false},
		{"use_before_definition", use + "\n" + literal, false},
		{"shadowed", literal + "\ndef reader(cmd):\n    " + use, false},
		{"text_only", "note = \"\"\"\n" + literal + "\n\"\"\"\n" + use, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := "python3 - <<'PY'\nimport subprocess\n" + tc.code + "\nPY"
			v := ClassifyLarkAt(script, nil, "/tmp", func([]string) string { return "" }, nil, 0, false, true, LarkDownloadOpts{})
			if !tc.read && !v.Unknown {
				t.Fatalf("unverified binding must require review, got %+v", v)
			}
			if tc.read && (v.Unknown || len(v.Calls) == 0 || !v.Calls[0].CliRead()) {
				t.Fatalf("expected verified read, got %+v", v)
			}
		})
	}
}
