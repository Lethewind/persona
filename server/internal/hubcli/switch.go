package hubcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hubedge"
)

// exitNoEdge: nothing to switch on (no edge answers, one older than this binary's protocol, or an edge predating a
// requested switch override): the caller restarts the hub's service instead (scripts/deploy/hub-systemd.sh).
const exitNoEdge = 3

type exitNoEdgeError struct{ msg string }

func (e exitNoEdgeError) Error() string { return e.msg }

// runHubSwitch is `personad hub switch`: the running edge starts a binary next to the hub serving and switches to it
// once it is up (docs/operations/hub-restart.md "Blue-green switching: the hub's edge"). One line per phase, then one with the outcome.
func runHubSwitch(args []string) error {
	err := runHubSwitchWith(args, hub.SyncLocalNode)
	var ne exitNoEdgeError
	if errors.As(err, &ne) {
		fmt.Println(ne)
		os.Exit(exitNoEdge)
	}
	return err
}

func runHubSwitchWith(args []string, syncNode func(context.Context, string, int64) error) error {
	fs := flag.NewFlagSet("hub switch", flag.ContinueOnError)
	binary := fs.String("binary", "", "the binary to switch to (default: the program the hub runs now; with nothing serving, personad)")
	prev := fs.String("prev", "", "the binary to go back to if the new one fails while taking over")
	to := fs.String("to", "", "activate a registered external standby slot by name (Docker blue-green)")
	hold := fs.Bool("hold", false, "hold new connections on the edge before stopping the active external slot")
	unhold := fs.Bool("unhold", false, "resume routing to the active slot if an external switch aborts before stop")
	status := fs.Bool("status", false, "only say what serves now")
	hubOnly := fs.Bool("hub-only", false, "skip the local resident node's idle reload")
	allowClientIncompat := fs.Bool("allow-client-incompat", false, "allow switching even when registered devices run apps too old for this build")
	within := fs.Duration("timeout", 8*time.Minute, "give up waiting after this long (the edge finishes the switch by itself)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("hub switch takes no positional arguments")
	}
	if *status { // it only says what serves now: a switch's flags with it would be dropped without a word
		var err error
		fs.Visit(func(f *flag.Flag) {
			if f.Name != "status" && err == nil {
				err = fmt.Errorf("hub switch --status only says what serves now: it takes no --%s", f.Name)
			}
		})
		if err != nil {
			return err
		}
	}
	if *hold || *unhold {
		mode := "hold"
		if *unhold {
			mode = "unhold"
		}
		var err error
		fs.Visit(func(f *flag.Flag) {
			if f.Name != mode && err == nil {
				err = fmt.Errorf("hub switch --%s cannot be combined with --%s", mode, f.Name)
			}
		})
		if err != nil {
			return err
		}
	}
	if *to != "" && (*binary != "" || *prev != "" || *allowClientIncompat) {
		return errors.New("hub switch --to cannot be combined with --binary, --prev or --allow-client-incompat")
	}
	st, err := hubedge.Status(hub.ControlPath())
	if err != nil {
		return exitNoEdgeError{fmt.Sprintf("hub switch: no edge here (%v)", err)}
	}
	if *status {
		if st.Slot == "" && st.ExternalSlots {
			fmt.Printf("edge %s (protocol %d); no active slot\n", st.Edge, st.Proto)
		} else {
			fmt.Printf("edge %s (protocol %d); slot %s serving %s, build %d, pid %d (%s)\n", st.Edge, st.Proto, st.Slot, st.Version, st.Build, st.PID, st.Binary)
		}
		if st.ExternalSlots {
			fmt.Printf("external_slots=true held=%t standby=%s\n", st.Held, formatStandbySlots(st.StandbySlots))
		}
		return nil
	}
	if st.Proto < hubedge.Proto {
		return exitNoEdgeError{fmt.Sprintf("hub switch: the edge speaks protocol %d, this binary %d: restart the hub's service instead", st.Proto, hubedge.Proto)}
	}
	if *hold {
		done, err := hubedge.Hold(hub.ControlPath())
		if err != nil {
			return fmt.Errorf("hub switch --hold: %w", err)
		}
		fmt.Printf("hub switch: holding connections (slot %s, %s build %d)\n", done.Slot, done.Version, done.Build)
		return nil
	}
	if *unhold {
		done, err := hubedge.Unhold(hub.ControlPath())
		if err != nil {
			return fmt.Errorf("hub switch --unhold: %w", err)
		}
		fmt.Printf("hub switch: resumed routing to slot %s (%s build %d)\n", done.Slot, done.Version, done.Build)
		return nil
	}
	if *to != "" {
		done, err := hubedge.SwitchSlot(hub.ControlPath(), *to, *within, func(phase string) { fmt.Printf("hub switch: %s\n", phase) })
		if err != nil {
			return fmt.Errorf("hub switch: %w (serving: %s, build %d)", err, done.Version, done.Build)
		}
		fmt.Printf("hub switch: done, slot %s serving %s (build %d)\n", done.Slot, done.Version, done.Build)
		if !*hubOnly {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := syncNode(ctx, done.Version, done.Build); err != nil {
				fmt.Fprintf(os.Stderr, "hub switch: local node reload: %v\n", err)
			}
		}
		return nil
	}
	if *binary == "" {
		p, err := slotProgram(st.Binary)
		if err != nil {
			return err
		}
		*binary = p
	}
	for _, p := range []*string{binary, prev} {
		if *p != "" {
			abs, err := filepath.Abs(*p)
			if err != nil {
				return err
			}
			*p = abs
		}
	}
	if err := hub.AdmitDirectSwitch(context.Background(), *binary, *allowClientIncompat); err != nil {
		return fmt.Errorf("hub switch: %w", err)
	}
	if *allowClientIncompat && st.RecoveryGate && !st.ClientCompatOverride {
		return exitNoEdgeError{"hub switch: the running edge predates --allow-client-incompat: restart the hub's service instead"}
	}
	done, err := hubedge.SwitchDeploy(hub.ControlPath(), *binary, *prev, *allowClientIncompat, *within, func(phase string) { fmt.Printf("hub switch: %s\n", phase) })
	if err != nil {
		return fmt.Errorf("hub switch: %w (serving: %s, build %d)", err, done.Version, done.Build)
	}
	fmt.Printf("hub switch: done, serving %s (build %d)\n", done.Version, done.Build)
	if !*hubOnly {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := syncNode(ctx, done.Version, done.Build); err != nil {
			fmt.Fprintf(os.Stderr, "hub switch: local node reload: %v\n", err)
		}
	}
	return nil
}

// slotProgram is the program the edge's active slot runs, what `hub switch` goes on with unless given another: a
// switch never moves the hub from personad to persona-hub or back (docs/operations/hub-restart.md "Blue-green
// switch"). A slot that went back to <program>.prev after a switch that failed runs that program. With nothing serving
// it is the server binary. The edge refuses any switch while it backs off a failing slot, so this only reaches a switch
// it takes once a slot is up again; on a hub that runs persona-hub that moves it to personad until its service
// restarts, so give --binary there.
func slotProgram(slot string) (string, error) {
	if slot == "" {
		return hub.ServerBinary()
	}
	if p, ok := strings.CutSuffix(slot, ".prev"); ok {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return slot, nil
}

func formatStandbySlots(standbys map[string]string) string {
	if len(standbys) == 0 {
		return "none"
	}
	names := make([]string, 0, len(standbys))
	for name := range standbys {
		names = append(names, name)
	}
	slices.Sort(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name+"="+standbys[name])
	}
	return strings.Join(parts, ",")
}
