package main

// The daily-status subcommand is the cutover probe: it reads the daily passes' checkpoints without any lock and
// without opening the state, so it can run beside a serving extension.
//
//	enkeep-memory daily-status -state DIR [-json]
//
// safe_to_cutover is false only while a pass is inside its commit (the one state.json write); otherwise a stop costs
// at most estimated_drain_ms and the next start resumes from the checkpoint.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
)

func dailyStatusCmd(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("daily-status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state", "", "state directory")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		return errors.New("-state is required")
	}
	if fi, err := os.Stat(*stateDir); err != nil {
		return err
	} else if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", *stateDir)
	}
	probe := curate.ReadDailyProbe(*stateDir)
	if probe.Days == nil {
		probe.Days = []curate.DailyCheckpointStatus{}
	}
	if *asJSON {
		b, err := json.MarshalIndent(probe, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, string(b))
		return err
	}
	fmt.Fprintf(out, "safe_to_cutover=%t estimated_drain_ms=%d state_file_bytes=%d\n", probe.SafeToCutover, probe.EstimatedDrainMS, probe.StateFileBytes)
	if len(probe.Days) == 0 {
		fmt.Fprintln(out, "no daily checkpoint")
		return nil
	}
	for _, d := range probe.Days {
		running := d.RunningKind
		if running == "" {
			running = "-"
		}
		line := fmt.Sprintf("%s running=%s stage=%s completed=[%s] units=%d/%d pending=%t graceful_stop=%t committing=%t checkpoint_bytes=%d updated=%s",
			d.Day, running, d.Stage, strings.Join(d.CompletedStages, ","), d.Done, d.Total, d.Pending, d.GracefulStop, d.Committing, d.CheckpointBytes, d.LastCheckpointAt)
		if recSummary := curate.FormatRecordingKindStats(d.RecordingByKind); recSummary != "" {
			line += " recordings=[" + recSummary + "]"
		}
		fmt.Fprintln(out, line)
	}
	return nil
}
