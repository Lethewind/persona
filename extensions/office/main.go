// Command office writes Word, PowerPoint and Excel files from Markdown, JSON and CSV, and reads Office files back: the
// program the persona-office skill runs (skills/persona-office/SKILL.md). It is the generator of `personad office`,
// ported unchanged (port.json names the Persona commit), and needs no Office, Python or Node on the machine.
package main

import (
	"os"

	"github.com/nwverse/persona-extensions/extensions/office/internal/office"
)

func main() { os.Exit(office.Main(os.Args[1:], os.Stdout, os.Stderr)) }
