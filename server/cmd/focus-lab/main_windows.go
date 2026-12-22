//go:build windows && focuslab

// Local prototype. No network API and no automatic worker.
//
//persona:layer application
package main

import (
	"fmt"
	"os"

	"github.com/nwverse/persona/server/internal/agentexec/codex/focusbox"
)

func usage() {
	fmt.Fprintln(os.Stderr, "focus-lab DIRECTORY init SESSION HOME THREAD | status | cancel ID")
	os.Exit(2)
}
func main() {
	a := os.Args
	if len(a) < 3 {
		usage()
	}
	st := focusbox.Open(a[1])
	var err error
	switch a[2] {
	case "init":
		if len(a) != 6 {
			usage()
		}
		err = st.Init(focusbox.Target{Session: a[3], Home: a[4], Thread: a[5]})
	case "status":
		if len(a) != 3 {
			usage()
		}
		var b focusbox.Box
		b, err = st.Read()
		if err == nil {
			fmt.Printf("Target %q\n", b.Target.Thread)
			for _, m := range b.Rows {
				fmt.Printf("%q %s\n", m.ID, m.State)
			}
		}
	case "cancel":
		if len(a) != 4 {
			usage()
		}
		_, err = st.Act(a[3], "cancel", nil)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Action incomplete. Inspect status. Do not resubmit an unknown message.")
		os.Exit(1)
	}
}
