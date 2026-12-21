package node

import (
	"context"
	"io"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/machineops/doctor"
)

// The diagnostic check orchestration, report aggregation, localization and the
// pure check rules live in machineops/doctor. The node root keeps the machine
// wiring: the local generator, the resident-node probes, LaunchAgent repair and
// the *Node state. These aliases keep every node-root caller and white-box test
// spelling (node.DoctorCheck, node.RunDoctor, ...) unchanged.

// DoctorCheck is one line of the report; the names are stable for scripts.
type DoctorCheck = doctor.Check

// DoctorReport is what `node doctor` prints (--json: as it is).
type DoctorReport = doctor.Report

// DoctorOptions says where to look; DefaultDoctorOptions fills them in for this machine.
type DoctorOptions = doctor.Options

// Check statuses.
const (
	DoctorOK   = doctor.DoctorOK
	DoctorWarn = doctor.DoctorWarn
	DoctorFail = doctor.DoctorFail
)

// ClaudeVersionUnanswered is the claude-version check's state when no version was
// read but the shell did find claude; the hub readiness matches the literal.
const ClaudeVersionUnanswered = doctor.ClaudeVersionUnanswered

// RunDoctor runs the checks. With opts.Fix it repairs what it may and checks again.
func RunDoctor(ctx context.Context, opts DoctorOptions) DoctorReport {
	ensureDoctorPorts(&opts)
	return doctor.Run(ctx, opts)
}

// PrintDoctor writes the legacy zh-Hans text report.
func PrintDoctor(out io.Writer, rep DoctorReport) {
	doctor.Print(out, rep)
}

// PrintDoctorIn writes rep in the requested language.
func PrintDoctorIn(out io.Writer, rep DoctorReport, lang i18n.Lang) {
	doctor.PrintIn(out, rep, lang)
}

// DoctorCommand is `personad node doctor [--json] [--fix]`.
func DoctorCommand(ctx context.Context, args []string, out io.Writer) (failed bool, err error) {
	return doctor.RunCommand(ctx, args, out, DefaultDoctorOptions, preflightChild)
}

// doctorCommand is the test-injectable CLI entry point.
func doctorCommand(ctx context.Context, args []string, out io.Writer, defaults func() (DoctorOptions, error)) (failed bool, err error) {
	return doctor.RunCommand(ctx, args, out, func() (doctor.Options, error) {
		opts, err := defaults()
		if err != nil {
			return doctor.Options{}, err
		}
		ensureDoctorPorts(&opts)
		return opts, nil
	}, preflightChild)
}
