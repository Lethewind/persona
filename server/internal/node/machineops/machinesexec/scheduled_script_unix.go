//go:build !windows

package machinesexec

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RunScheduledScript decodes and executes one owner-approved scheduled script
// on this POSIX node. It validates the authenticated machine identity, rejects
// unknown/duplicate JSON fields, enforces a canonical working directory,
// isolates stdout/stderr and strips inherited credentials from the environment.
func RunScheduledScript(ctx context.Context, raw json.RawMessage, machine string) (proto.ScheduledScriptResult, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return proto.ScheduledScriptResult{}, &rpc.Error{Code: "invalid_params", Message: "params are required"}
	}
	var script proto.ScheduledScript
	if err := jsonv2.Unmarshal(raw, &script, jsonv2.RejectUnknownMembers(true)); err != nil {
		return proto.ScheduledScriptResult{}, &rpc.Error{Code: "invalid_params", Message: "invalid scheduled script params"}
	}
	return runScheduledScript(ctx, machine, script)
}

func runScheduledScript(ctx context.Context, machine string, s proto.ScheduledScript) (proto.ScheduledScriptResult, error) {
	var result proto.ScheduledScriptResult
	if machine == "" || !s.Valid() || string(s.MachineID) != machine {
		return result, &rpc.Error{Code: "invalid_params", Message: "invalid scheduled script target"}
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	dir, err := filepath.EvalSymlinks(s.Directory)
	if err != nil || dir != s.Directory {
		return result, &rpc.Error{Code: "invalid_cwd", Message: "scheduled script directory changed"}
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return result, &rpc.Error{Code: "invalid_cwd", Message: "scheduled script directory unavailable"}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.TimeoutSeconds)*time.Second)
	defer cancel()
	// The shell reads the source from a descriptor of its own. On stdin, a command that reads its input would take the
	// lines after it, and the steps lost that way would still end in exit code 0.
	source, feed, err := os.Pipe()
	if err != nil {
		return result, &rpc.Error{Code: "exec_failed", Message: "scheduled script could not start"}
	}
	defer feed.Close() // also ends the write below when the shell exits before the end of the source
	args := append([]string{"/dev/fd/3"}, s.Args...)
	cmd := exec.CommandContext(ctx, s.Interpreter, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.Dir = dir
	cmd.ExtraFiles = []*os.File{source} // descriptor 3; stdin is the null device
	setProcGroup(cmd)
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			killProcGroup(cmd.Process.Pid)
		}
		return nil
	}
	cmd.WaitDelay = time.Second
	output := &limitedWriter{limit: proto.ScriptOutputLimit}
	diagnostic := &limitedWriter{limit: 1}
	cmd.Stdout = io.Discard
	if s.Output == proto.ScriptJSON {
		cmd.Stdout = output
	}
	cmd.Stderr = diagnostic
	err = cmd.Start()
	source.Close()
	if err != nil {
		return result, &rpc.Error{Code: "exec_failed", Message: "scheduled script could not start"}
	}
	go func() {
		_, _ = io.WriteString(feed, s.Source)
		feed.Close()
	}()
	err = cmd.Wait()
	if cmd.Process != nil {
		killProcGroup(cmd.Process.Pid)
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return result, errors.New("scheduled script completion unknown")
	}
	result.Completed = true
	code := cmd.ProcessState.ExitCode()
	result.ExitCode = &code
	diagnostic.mu.Lock()
	result.HadDiagnostics = diagnostic.buf.Len() > 0
	diagnostic.mu.Unlock()
	output.mu.Lock()
	result.Overflow = output.truncated
	var rawOut []byte
	if code == 0 && !result.Overflow && s.Output == proto.ScriptJSON {
		rawOut = bytes.Clone(output.buf.Bytes())
	}
	output.mu.Unlock()
	if code == 0 && !result.Overflow && s.Output == proto.ScriptJSON {
		if !utf8.Valid(rawOut) {
			return proto.ScheduledScriptResult{}, errors.New("invalid scheduled script output encoding")
		}
		result.Stdout = rawOut
	}
	return result, nil
}
